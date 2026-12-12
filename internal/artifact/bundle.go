package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/commitguard"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

const (
	bundleStatePrepared   = "prepared"
	bundleStateCommitted  = "committed"
	maxBundleJournalBytes = 1024 * 1024
	bundleOwnerFile       = ".tadx-bundle-owner"
)

var errBundleInstalled = errors.New("workbook bundle installed but commit journal sync failed")

// WorkbookBundlePull describes one workbook and all direct published
// datasource siblings that must become visible as one local operation.
type WorkbookBundlePull struct {
	Workbook    WorkbookPull
	Datasources []DatasourcePull
}

// WorkbookBundlePullResult reports a committed workbook bundle.
type WorkbookBundlePullResult struct {
	Workbook    WorkbookPullResult
	Datasources []DatasourcePullResult
}

// WorkbookBundleManager owns atomic local persistence for a workbook and its
// acquired direct published datasource dependencies.
type WorkbookBundleManager struct {
	now        func() time.Time
	operations directoryOperations
}

// NewWorkbookBundleManager creates a workbook bundle manager.
func NewWorkbookBundleManager(now func() time.Time) *WorkbookBundleManager {
	if now == nil {
		now = time.Now
	}
	return &WorkbookBundleManager{now: now, operations: defaultDirectoryOperations()}
}

type preparedDirectory struct {
	target       string
	staging      string
	backupPrefix string
	original     string
}

type bundleJournal struct {
	State   string               `json:"state"`
	Entries []bundleJournalEntry `json:"entries"`
}

type bundleJournalEntry struct {
	Target              string `json:"target"`
	Staging             string `json:"staging,omitempty"`
	Backup              string `json:"backup,omitempty"`
	HadTarget           bool   `json:"had_target"`
	Owner               string `json:"owner,omitempty"`
	Fingerprint         string `json:"fingerprint,omitempty"`
	OriginalFingerprint string `json:"original_fingerprint,omitempty"`
}

// Pull preflights and stages every artifact before installing any artifact.
// Before commit, Pull rolls back failed installations in reverse order.
// After commit, a sync failure returns the installed bundle alongside the error.
func (m *WorkbookBundleManager) Pull(ctx context.Context, input WorkbookBundlePull) (_ WorkbookBundlePullResult, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, bundleWorkspaces(input)...) }()
	if err := ctx.Err(); err != nil {
		return WorkbookBundlePullResult{}, err
	}
	if len(input.Datasources) == 0 {
		return WorkbookBundlePullResult{}, errors.New("workbook bundle requires at least one datasource dependency")
	}
	workspace, err := filepath.Abs(input.Workbook.Workspace)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	if _, err := os.Stat(filepath.Join(workspace, "tadx.yaml")); err != nil {
		return WorkbookBundlePullResult{}, fmt.Errorf("workspace %q does not contain tadx.yaml", workspace)
	}
	handle, err := lockWorkspace(ctx, workspace, m.operations)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	defer func() { _ = handle.Release() }()
	workspace = handle.Root()
	input.Workbook.Workspace = workspace
	workbookRoot, err := ensureWorkbookRoot(workspace)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	datasourceRoot, err := ensureDatasourceRoot(workspace)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	operations := m.operations.withDefaults()
	workbookRecoveryWarnings, err := recoverWorkbookRoot(workbookRoot, operations)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	datasourceRecoveryWarnings, err := recoverDatasourceRoot(datasourceRoot, operations)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}

	prepared := make([]preparedDirectory, 0, len(input.Datasources)+1)
	defer func() {
		// Once durable, the journal owns its staging and backups until recovery
		// finishes. A failed rollback must keep that evidence intact.
		for _, path := range []string{bundleJournalPath(workspace), bundleCommittedPath(workspace)} {
			if _, statErr := operations.stat(path); !errors.Is(statErr, os.ErrNotExist) {
				return
			}
		}
		for _, item := range prepared {
			_ = operations.removeAll(item.staging)
		}
	}()

	datasourceResults := make([]DatasourcePullResult, 0, len(input.Datasources))
	pathsByLUID := make(map[string]string, len(input.Datasources))
	lookup := newDatasourceLookup()
	for _, datasource := range input.Datasources {
		lookup.requested[datasource.Metadata.TableauID] = true
	}
	for _, datasource := range input.Datasources {
		if datasource.Overwrite {
			return WorkbookBundlePullResult{}, fmt.Errorf("datasource dependency %q cannot inherit workbook overwrite authorization", datasource.Metadata.TableauID)
		}
		datasourceWorkspace, absErr := filepath.Abs(datasource.Workspace)
		if absErr != nil {
			return WorkbookBundlePullResult{}, absErr
		}
		if !sameFilesystemPath(datasourceWorkspace, workspace) {
			return WorkbookBundlePullResult{}, errors.New("workbook bundle artifacts must use one workspace")
		}
		item, result, prepareErr := m.prepareDatasource(ctx, workspace, datasourceRoot, datasource, lookup, operations)
		if prepareErr != nil {
			return WorkbookBundlePullResult{}, prepareErr
		}
		prepared = append(prepared, item)
		luid := strings.TrimSpace(datasource.Metadata.TableauID)
		if _, exists := pathsByLUID[luid]; exists {
			return WorkbookBundlePullResult{}, fmt.Errorf("workbook bundle contains duplicate datasource LUID %q", luid)
		}
		datasourceResults = append(datasourceResults, result)
		pathsByLUID[luid] = result.WorkspaceRelativePath
	}
	if len(datasourceRecoveryWarnings) > 0 {
		datasourceResults[0].Warnings = append(datasourceRecoveryWarnings, datasourceResults[0].Warnings...)
	}

	references := make([]PublishedDatasourceRef, len(input.Workbook.Metadata.PublishedDatasources))
	copy(references, input.Workbook.Metadata.PublishedDatasources)
	seenReferences := make(map[string]struct{}, len(references))
	for index := range references {
		luid := strings.TrimSpace(references[index].LUID)
		if _, exists := seenReferences[luid]; exists {
			return WorkbookBundlePullResult{}, fmt.Errorf("workbook bundle contains duplicate published datasource reference %q", luid)
		}
		path, exists := pathsByLUID[luid]
		if !exists {
			return WorkbookBundlePullResult{}, fmt.Errorf("workbook bundle is missing datasource artifact %q", luid)
		}
		seenReferences[luid] = struct{}{}
		references[index].LocalArtifactPath = path
	}
	if len(seenReferences) != len(pathsByLUID) {
		return WorkbookBundlePullResult{}, errors.New("workbook bundle contains an unreferenced datasource artifact")
	}
	input.Workbook.Metadata.PublishedDatasources = references
	input.Workbook.Metadata.DependenciesAcquired = true
	workbookPrepared, workbookResult, err := m.prepareWorkbook(ctx, workspace, workbookRoot, input.Workbook, operations)
	if err != nil {
		return WorkbookBundlePullResult{}, err
	}
	prepared = append(prepared, workbookPrepared)
	workbookResult.Warnings = append(workbookRecoveryWarnings, workbookResult.Warnings...)

	if _, err := commitguard.Admit(ctx); err != nil {
		return WorkbookBundlePullResult{}, err
	}
	commitWarnings, err := commitPreparedDirectories(workspace, prepared, operations)
	if err != nil && !errors.Is(err, errBundleInstalled) {
		return WorkbookBundlePullResult{}, err
	}
	workbookResult.Warnings = append(workbookResult.Warnings, commitWarnings...)
	return WorkbookBundlePullResult{Workbook: workbookResult, Datasources: datasourceResults}, err
}

func (m *WorkbookBundleManager) prepareDatasource(ctx context.Context, workspace, root string, input DatasourcePull, lookup *datasourceLookup, operations directoryOperations) (preparedDirectory, DatasourcePullResult, error) {
	if strings.TrimSpace(input.Metadata.TableauID) == "" || strings.TrimSpace(input.Metadata.Name) == "" {
		return preparedDirectory{}, DatasourcePullResult{}, errors.New("datasource artifact requires Tableau ID and name")
	}
	origin, err := NormalizeServerOrigin(input.Metadata.SourceServerOrigin)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, errors.New(strings.NewReplacer("workbook artifact", "datasource artifact").Replace(err.Error()))
	}
	input.Metadata.SourceServerOrigin = origin
	input.Metadata.SourceSiteLUID = strings.TrimSpace(input.Metadata.SourceSiteLUID)
	if input.Metadata.SourceSiteLUID == "" {
		return preparedDirectory{}, DatasourcePullResult{}, errors.New("datasource artifact metadata requires source_site_luid")
	}
	nativeName := filepath.Base(input.Filename)
	nativeExtension := filepath.Ext(nativeName)
	extension := strings.ToLower(nativeExtension)
	if extension != ".tds" && extension != ".tdsx" {
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("unsupported datasource artifact filename %q", input.Filename)
	}
	filename := portableComponent(strings.TrimSuffix(nativeName, nativeExtension), "datasource", maxPortableComponentBytes-len(nativeExtension)) + nativeExtension
	match, err := lookup.find(ctx, root, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	target := match.path
	if target == "" {
		target = filepath.Join(root, datasourceIdentityComponent(input.Metadata.Name, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID))
	}
	// Staging previous dependencies can take time. Recheck this destination's
	// identity and managed files before using its baseline.
	existing, err := inspectDatasourceTarget(root, target, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	if existing == nil && match.path != "" {
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("datasource artifact %q disappeared during bundle preparation", target)
	}
	var warnings []string
	var original string
	if existing != nil {
		canonical, pathErr := canonicalDatasourcePath(target, existing.CanonicalPayload)
		if pathErr != nil {
			return preparedDirectory{}, DatasourcePullResult{}, pathErr
		}
		var dirty bool
		original, dirty, err = pullSnapshot(ctx, canonical, existing.LineageSidecar, existing.LocalBaselineFingerprint)
		if err != nil {
			return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("snapshot existing datasource artifact: %w", err)
		}
		if dirty {
			return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("datasource artifact %q is dirty; dependency overwrite requires separate explicit authorization", target)
		}
		warnings = append(warnings, "clean datasource artifact refreshed from Tableau")
	}
	baseline, err := fingerprintFile(ctx, input.PayloadPath)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("fingerprint downloaded datasource: %w", err)
	}
	definition, err := readDatasourceFile(ctx, filename, input.PayloadPath)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("read downloaded datasource: %w", err)
	}
	metadata := input.Metadata
	metadata.Kind = "datasource"
	metadata.PulledAt = m.now().UTC().Format(time.RFC3339Nano)
	metadata.CanonicalPayload = filename
	metadata.LocalBaselineFingerprint = baseline
	metadata.CompositionStatus, metadata.ParentDataSourceURLs = definition.CompositionStatus, definition.ParentDataSourceURLs
	metadata.sourceSitePresent = true
	if err := validateDatasourceMetadata(metadata); err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	metadataBytes, err := encodeDatasourceMetadata(metadata)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	staging, err := os.MkdirTemp(root, datasourceStagePrefix)
	if err != nil {
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("create datasource artifact staging directory: %w", err)
	}
	if err := stagePayload(staging, filename, input.PayloadPath, operations); err != nil {
		_ = operations.removeAll(staging)
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	if err := writeStagedArtifact(staging, map[string][]byte{"metadata.json": metadataBytes, "view.md": []byte(datasourceView(metadata))}, operations); err != nil {
		_ = operations.removeAll(staging)
		return preparedDirectory{}, DatasourcePullResult{}, err
	}
	relative, err := filepath.Rel(workspace, target)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		_ = operations.removeAll(staging)
		return preparedDirectory{}, DatasourcePullResult{}, fmt.Errorf("datasource artifact path %q escapes workspace %q", target, workspace)
	}
	return preparedDirectory{target: target, staging: staging, backupPrefix: datasourceBackupPrefix, original: original}, DatasourcePullResult{
		ArtifactPath: target, CanonicalPath: filepath.Join(target, filename), WorkspaceRelativePath: filepath.ToSlash(relative),
		BaselineFingerprint: baseline, Warnings: warnings, CompositionStatus: metadata.CompositionStatus,
		ParentDataSourceURLs: append([]string(nil), metadata.ParentDataSourceURLs...),
	}, nil
}

func inspectDatasourceTarget(root, target, origin, siteLUID, tableauID string) (*DatasourceMetadata, error) {
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := validateDatasourceContainedPath(root, target); err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("artifact path %q is not a managed datasource directory", target)
	}
	metadata, err := readDatasourceMetadata(target)
	if err != nil {
		return nil, fmt.Errorf("artifact path %q is not a managed datasource artifact: %w", target, err)
	}
	if !sameDatasourceSourceIdentity(metadata, origin, siteLUID, tableauID) {
		return nil, fmt.Errorf("artifact path %q belongs to a different Tableau source identity", target)
	}
	if err := validateManagedDatasource(target, metadata); err != nil {
		return nil, fmt.Errorf("artifact path %q is not a managed datasource artifact: %w", target, err)
	}
	return &metadata, nil
}

func (m *WorkbookBundleManager) prepareWorkbook(ctx context.Context, workspace, root string, input WorkbookPull, operations directoryOperations) (preparedDirectory, WorkbookPullResult, error) {
	if strings.TrimSpace(input.Metadata.TableauID) == "" || strings.TrimSpace(input.Metadata.Name) == "" {
		return preparedDirectory{}, WorkbookPullResult{}, errors.New("workbook artifact requires Tableau ID and name")
	}
	origin, err := NormalizeServerOrigin(input.Metadata.SourceServerOrigin)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	input.Metadata.SourceServerOrigin = origin
	input.Metadata.SourceSiteLUID = strings.TrimSpace(input.Metadata.SourceSiteLUID)
	if input.Metadata.SourceSiteLUID == "" {
		return preparedDirectory{}, WorkbookPullResult{}, errors.New("workbook artifact metadata requires source_site_luid")
	}
	nativeName := filepath.Base(input.Filename)
	nativeExtension := filepath.Ext(nativeName)
	extension := strings.ToLower(nativeExtension)
	if extension != ".twb" && extension != ".twbx" {
		return preparedDirectory{}, WorkbookPullResult{}, fmt.Errorf("unsupported workbook artifact filename %q", input.Filename)
	}
	filename := portableComponent(strings.TrimSuffix(nativeName, nativeExtension), "workbook", maxPortableComponentBytes-len(nativeExtension)) + nativeExtension
	target, existing, err := findBySourceIdentity(root, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	if target == "" {
		target = filepath.Join(root, identityComponent(input.Metadata.Name, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID))
		existing, err = inspectWorkbookTarget(root, target, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID)
		if err != nil {
			return preparedDirectory{}, WorkbookPullResult{}, err
		}
	}
	var warnings []string
	var original string
	if existing != nil {
		canonical, pathErr := canonicalWorkbookPath(target, existing.CanonicalPayload)
		if pathErr != nil {
			return preparedDirectory{}, WorkbookPullResult{}, pathErr
		}
		var dirty bool
		original, dirty, err = pullSnapshot(ctx, canonical, existing.LineageSidecar, existing.LocalBaselineFingerprint)
		if err != nil {
			return preparedDirectory{}, WorkbookPullResult{}, fmt.Errorf("snapshot existing workbook artifact: %w", err)
		}
		if dirty && !input.Overwrite {
			return preparedDirectory{}, WorkbookPullResult{}, fmt.Errorf("workbook artifact %q is dirty; use --overwrite to replace local edits", target)
		}
		if dirty {
			warnings = append(warnings, "dirty workbook artifact replaced because --overwrite was provided")
		} else {
			warnings = append(warnings, "clean workbook artifact refreshed from Tableau")
		}
	}
	baseline, err := fingerprintFile(ctx, input.PayloadPath)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, fmt.Errorf("fingerprint downloaded workbook: %w", err)
	}
	metadata := input.Metadata
	metadata.Kind = "workbook"
	metadata.PulledAt = m.now().UTC().Format(time.RFC3339Nano)
	metadata.CanonicalPayload = filename
	metadata.LocalBaselineFingerprint = baseline
	metadata.sourceSitePresent = true
	lineage, err := applyWorkbookLineageMetadata(&metadata, input.Lineage, input.LineageCountsKnown)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	if err := validateWorkbookMetadata(metadata); err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	metadataBytes, err := encodeWorkbookMetadata(metadata)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	lineageBytes, err := encodeWorkbookLineage(lineage)
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	staging, err := os.MkdirTemp(root, ".tadx-workbook-stage-")
	if err != nil {
		return preparedDirectory{}, WorkbookPullResult{}, fmt.Errorf("create artifact staging directory: %w", err)
	}
	if err := stagePayload(staging, filename, input.PayloadPath, operations); err != nil {
		_ = operations.removeAll(staging)
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	if err := writeStagedArtifact(staging, map[string][]byte{"metadata.json": metadataBytes, "lineage.json": lineageBytes, "view.md": []byte(workbookView(metadata))}, operations); err != nil {
		_ = operations.removeAll(staging)
		return preparedDirectory{}, WorkbookPullResult{}, err
	}
	return preparedDirectory{target: target, staging: staging, backupPrefix: backupPrefix, original: original}, WorkbookPullResult{
		ArtifactPath: target, CanonicalPath: filepath.Join(target, filename), LineagePath: filepath.Join(target, "lineage.json"), LineageStatus: metadata.LineageStatus, BaselineFingerprint: baseline, Warnings: warnings,
	}, nil
}

func inspectWorkbookTarget(root, target, origin, siteLUID, tableauID string) (*WorkbookMetadata, error) {
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := validateContainedPath(root, target); err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("artifact path %q is not a managed workbook directory", target)
	}
	metadata, err := readMetadata(target)
	if err != nil {
		return nil, fmt.Errorf("artifact path %q is not a managed workbook artifact: %w", target, err)
	}
	if !sameSourceIdentity(metadata, origin, siteLUID, tableauID) {
		return nil, fmt.Errorf("artifact path %q belongs to a different Tableau source identity", target)
	}
	if err := validateManagedWorkbook(target, metadata); err != nil {
		return nil, fmt.Errorf("artifact path %q is not a managed workbook artifact: %w", target, err)
	}
	return &metadata, nil
}

func commitPreparedDirectories(workspace string, prepared []preparedDirectory, operations directoryOperations) ([]string, error) {
	operations = operations.withDefaults()
	seen := make(map[string]struct{}, len(prepared))
	for _, item := range prepared {
		key := strings.ToLower(filepath.Clean(item.target))
		if _, exists := seen[key]; exists {
			return nil, fmt.Errorf("artifact transaction contains duplicate target %q", item.target)
		}
		seen[key] = struct{}{}
	}
	journal, err := prepareBundleJournal(prepared, operations)
	if err != nil {
		return nil, err
	}
	if err := writeBundleJournal(workspace, journal, operations); err != nil {
		return nil, err
	}
	rollback := func(cause error, firstUninstalled string) error {
		if err := finishBundleTransaction(workspace, operations, firstUninstalled); err != nil {
			return fmt.Errorf("%w; artifact transaction rollback failed: %w", cause, err)
		}
		return cause
	}
	for _, entry := range journal.Entries {
		if entry.HadTarget {
			if err := operations.rename(entry.Target, entry.Backup); err != nil {
				return nil, rollback(fmt.Errorf("stage existing artifact %q: %w", entry.Target, err), entry.Owner)
			}
			if err := verifyPullSnapshot(context.Background(), entry.Backup, entry.OriginalFingerprint); err != nil {
				err = fmt.Errorf("verify %q: %w", entry.Target, err)
				// Return the directory just displaced without replacing a newer
				// occupant. Retain recovery evidence if this cannot be done.
				if vacantErr := requireVacantPullDestination(entry.Target); vacantErr != nil {
					return nil, fmt.Errorf("%w; cannot restore %q: %w", err, entry.Backup, vacantErr)
				}
				if restoreErr := operations.rename(entry.Backup, entry.Target); restoreErr != nil {
					return nil, fmt.Errorf("%w; restore prior artifact from %q: %w", err, entry.Backup, restoreErr)
				}
				return nil, rollback(err, entry.Owner)
			}
		} else if err := requireVacantPullDestination(entry.Target); err != nil {
			return nil, rollback(err, entry.Owner)
		}
		if err := operations.rename(entry.Staging, entry.Target); err != nil {
			// A failed rename from an intact stage to a formerly vacant
			// path leaves no displaced original to restore at this entry.
			var firstUninstalled string
			if !entry.HadTarget {
				if _, statErr := os.Lstat(entry.Staging); statErr == nil {
					firstUninstalled = entry.Owner
				}
			}
			return nil, rollback(fmt.Errorf("install artifact %q: %w", entry.Target, err), firstUninstalled)
		}
	}
	parents := make(map[string]struct{})
	for _, entry := range journal.Entries {
		parents[filepath.Dir(entry.Target)] = struct{}{}
	}
	for _, parent := range slices.Sorted(maps.Keys(parents)) {
		if err := operations.syncDir(parent); err != nil {
			return nil, rollback(fmt.Errorf("sync artifact transaction root %q: %w", parent, err), "")
		}
	}
	journal.State = bundleStateCommitted
	if err := writeBundleJournal(workspace, journal, operations); err != nil {
		if errors.Is(err, errBundleInstalled) {
			// The visible committed journal now owns cleanup. Leave both
			// records and the backups for recovery while durability is uncertain.
			return nil, err
		}
		return nil, rollback(fmt.Errorf("mark artifact transaction committed: %w", err), "")
	}
	// The durable record is the only recovery and cleanup owner, during this
	// process and after a restart. Keep it intact if cleanup cannot finish.
	if err := recoverBundleTransaction(workspace, operations); err != nil {
		return []string{"artifact transaction committed, but cleanup is incomplete: " + warningCause(err, "unexpected error")}, nil
	}
	return nil, nil
}

func prepareBundleJournal(prepared []preparedDirectory, operations directoryOperations) (bundleJournal, error) {
	journal := bundleJournal{State: bundleStatePrepared, Entries: make([]bundleJournalEntry, len(prepared))}
	for index, item := range prepared {
		entry := bundleJournalEntry{Target: item.target, Staging: item.staging, Owner: uniqueSuffix()}
		if err := operations.writeFile(filepath.Join(item.staging, bundleOwnerFile), []byte(entry.Owner), 0o600); err != nil {
			return journal, err
		}
		if err := operations.syncDir(item.staging); err != nil {
			return journal, err
		}
		var err error
		entry.Fingerprint, err = artifactTreeFingerprint(context.Background(), item.staging)
		if err != nil {
			return journal, err
		}
		// Bind the journal to the same tree as the dirty check. Never adopt
		// an edit or a new occupant that appeared while preparing later items.
		if item.original != "" {
			if err := verifyPullSnapshot(context.Background(), item.target, item.original); err != nil {
				return journal, fmt.Errorf("verify %q: %w", item.target, err)
			}
			entry.HadTarget = true
			entry.Backup = filepath.Join(filepath.Dir(item.target), item.backupPrefix+filepath.Base(item.target)+"-"+uniqueSuffix())
			entry.OriginalFingerprint = item.original
		} else if err := requireVacantPullDestination(item.target); err != nil {
			return journal, err
		}
		journal.Entries[index] = entry
	}
	return journal, nil
}

func removeBundleOwner(entry bundleJournalEntry, operations directoryOperations) error {
	if entry.Owner == "" {
		return nil
	}
	path := filepath.Join(entry.Target, bundleOwnerFile)
	owner, err := readBoundedFile(path, 256)
	if errors.Is(err, os.ErrNotExist) {
		return nil // Cleanup may already have removed this committed marker.
	}
	if err != nil || string(owner) != entry.Owner {
		return fmt.Errorf("artifact transaction ownership conflict at %q", entry.Target)
	}
	if err := operations.removeAll(path); err != nil {
		return err
	}
	return operations.syncDir(entry.Target)
}

func bundleJournalPath(workspace string) string {
	return filepath.Join(workspace, "artifacts", ".tadx-bundle-transaction.prepared.json")
}

func bundleCommittedPath(workspace string) string {
	return filepath.Join(workspace, "artifacts", ".tadx-bundle-transaction.committed.json")
}

func writeBundleJournal(workspace string, journal bundleJournal, operations directoryOperations) error {
	operations = operations.withDefaults()
	if journal.State != bundleStatePrepared && journal.State != bundleStateCommitted {
		return fmt.Errorf("invalid artifact transaction state %q", journal.State)
	}
	if err := validateBundleJournal(workspace, journal, len(journal.Entries)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return fmt.Errorf("encode artifact transaction journal: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxBundleJournalBytes {
		return fmt.Errorf("artifact transaction journal exceeds %d-byte limit", maxBundleJournalBytes)
	}
	root := filepath.Join(workspace, "artifacts")
	destination := bundleJournalPath(workspace)
	if journal.State == bundleStateCommitted {
		destination = bundleCommittedPath(workspace)
	}
	temporary := filepath.Join(root, ".tadx-bundle-journal-"+uniqueSuffix())
	if err := operations.writeFile(temporary, data, 0o600); err != nil {
		return fmt.Errorf("write artifact transaction journal: %w", err)
	}
	defer operations.removeAll(temporary)
	// Link the fully flushed temporary file into place without replacement.
	// A concurrent caller therefore fails instead of stealing recovery ownership.
	if err := operations.link(temporary, destination); err != nil {
		return fmt.Errorf("install artifact transaction journal: %w", err)
	}
	if err := operations.syncDir(root); err != nil {
		if journal.State == bundleStateCommitted {
			return fmt.Errorf("%w: %w", errBundleInstalled, err)
		}
		return fmt.Errorf("sync artifact transaction journal: %w", err)
	}
	return nil
}

func recoverBundleTransaction(workspace string, operations directoryOperations) error {
	// After a restart any target might have been installed.
	return finishBundleTransaction(workspace, operations, "")
}

// Only the running installer can identify the first untouched destination by
// its unique journal owner. Roll back earlier targets and every owned stage,
// leaving that destination and all later ones alone.
func finishBundleTransaction(workspace string, operations directoryOperations, firstUninstalled string) error {
	if err := validateManagedDirectory(workspace, filepath.Join(workspace, "artifacts")); err != nil {
		return err
	}
	operations = operations.withDefaults()
	path := bundleCommittedPath(workspace)
	committed := true
	info, err := operations.stat(path)
	if errors.Is(err, os.ErrNotExist) {
		committed = false
		path = bundleJournalPath(workspace)
		info, err = operations.stat(path)
		if errors.Is(err, os.ErrNotExist) {
			if firstUninstalled != "" {
				return errors.New("artifact transaction journal disappeared during installation")
			}
			return nil
		}
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBundleJournalBytes {
		return fmt.Errorf("artifact transaction journal is invalid or exceeds %d-byte limit", maxBundleJournalBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxBundleJournalBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return fmt.Errorf("read artifact transaction journal: %w", readErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if len(data) > maxBundleJournalBytes {
		return fmt.Errorf("artifact transaction journal exceeds %d-byte limit", maxBundleJournalBytes)
	}
	var journal bundleJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		// Clean up the detached marker written by the earlier journal protocol.
		// It contains no paths and cannot authorize changes to live artifacts.
		if committed && string(data) == "committed\n" {
			if removeErr := operations.removeAll(bundleCommittedPath(workspace)); removeErr != nil {
				return removeErr
			}
			return operations.syncDir(filepath.Join(workspace, "artifacts"))
		}
		return fmt.Errorf("decode artifact transaction journal: %w", err)
	}
	if committed && journal.State != bundleStateCommitted {
		return errors.New("committed artifact transaction journal has invalid state")
	}
	if !committed && journal.State != bundleStatePrepared {
		return errors.New("prepared artifact transaction journal has invalid state")
	}
	touched := len(journal.Entries)
	if firstUninstalled != "" {
		touched = slices.IndexFunc(journal.Entries, func(entry bundleJournalEntry) bool { return entry.Owner == firstUninstalled })
		if committed || touched < 0 {
			return errors.New("artifact transaction journal changed during installation")
		}
	}
	if err := validateBundleJournal(workspace, journal, touched); err != nil {
		return err
	}
	if !committed {
		// Validate the complete rollback before deleting any path. An abandoned
		// journal cannot authorize removing another generation or local edits.
		if err := validateBundleRollback(journal, touched, operations); err != nil {
			return err
		}
	}
	parents := make(map[string]struct{})
	for index := len(journal.Entries) - 1; index >= 0; index-- {
		entry := journal.Entries[index]
		parents[filepath.Dir(entry.Target)] = struct{}{}
		if committed {
			if err := removeBundleOwner(entry, operations); err != nil {
				return err
			}
			if err := removeCommittedBundleBackup(entry, operations); err != nil {
				return err
			}
		} else if index < touched && entry.HadTarget {
			if _, err := operations.stat(entry.Backup); err == nil {
				if err := removePartialBundleTarget(entry, operations); err != nil {
					return fmt.Errorf("remove partial artifact %q: %w", entry.Target, err)
				}
				if err := operations.rename(entry.Backup, entry.Target); err != nil {
					return fmt.Errorf("restore prior artifact %q: %w", entry.Target, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if index < touched {
			if err := removePartialBundleTarget(entry, operations); err != nil {
				return fmt.Errorf("remove partial new artifact %q: %w", entry.Target, err)
			}
		}
		if entry.Staging != "" {
			if err := operations.removeAll(entry.Staging); err != nil {
				return fmt.Errorf("remove artifact transaction stage %q: %w", entry.Staging, err)
			}
		}
	}
	for _, parent := range slices.Sorted(maps.Keys(parents)) {
		if err := operations.syncDir(parent); err != nil {
			return err
		}
	}
	return removeBundleJournal(workspace, operations)
}

func removePartialBundleTarget(entry bundleJournalEntry, operations directoryOperations) error {
	// A save can arrive after preflight while other entries are restored.
	if _, err := operations.stat(entry.Target); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := requireBundleOwnership(entry.Target, entry); err != nil {
		return err
	}
	return operations.removeAll(entry.Target)
}

func removeCommittedBundleBackup(entry bundleJournalEntry, operations directoryOperations) error {
	if entry.Backup == "" {
		return nil
	}
	if _, err := operations.stat(entry.Backup); errors.Is(err, os.ErrNotExist) {
		return nil // Cleanup may already have removed this backup.
	} else if err != nil {
		return err
	}
	if entry.OriginalFingerprint != "" {
		if err := requireBundleFingerprint(entry.Backup, entry.OriginalFingerprint); err != nil {
			return err
		}
	}
	if err := operations.removeAll(entry.Backup); err != nil {
		return fmt.Errorf("remove committed artifact backup %q: %w", entry.Backup, err)
	}
	return nil
}

func validateBundleRollback(journal bundleJournal, touched int, operations directoryOperations) error {
	for index, entry := range journal.Entries {
		// Stage cleanup needs its own proof even when the original target never moved.
		if entry.Staging != "" {
			if _, err := operations.stat(entry.Staging); err == nil {
				if err := requireBundleOwnership(entry.Staging, entry); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if index >= touched {
			if entry.Backup != "" {
				if _, err := operations.stat(entry.Backup); err == nil {
					return fmt.Errorf("artifact recovery conflict at %q: unexpected backup for an uninstalled target", entry.Backup)
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			continue
		}
		_, targetErr := operations.stat(entry.Target)
		if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
			return targetErr
		}
		targetExists := targetErr == nil
		if entry.HadTarget {
			_, backupErr := operations.stat(entry.Backup)
			if backupErr != nil && !errors.Is(backupErr, os.ErrNotExist) {
				return backupErr
			}
			if backupErr != nil {
				if !targetExists {
					return fmt.Errorf("artifact recovery conflict at %q: the prior artifact and its backup are both missing", entry.Target)
				}
				// The original has not been moved, or was already restored.
				if targetExists && entry.OriginalFingerprint != "" {
					if err := requireBundleFingerprint(entry.Target, entry.OriginalFingerprint); err != nil {
						return err
					}
				}
				continue
			}
			if entry.OriginalFingerprint != "" {
				if err := requireBundleFingerprint(entry.Backup, entry.OriginalFingerprint); err != nil {
					return err
				}
			}
		}
		if targetExists {
			if err := requireBundleOwnership(entry.Target, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func requireBundleOwnership(path string, entry bundleJournalEntry) error {
	if entry.Owner == "" || entry.Fingerprint == "" {
		return fmt.Errorf("artifact recovery conflict at %q: the journal cannot prove ownership of the current artifact; preserve its contents and resolve the pending transaction", path)
	}
	owner, err := readBoundedFile(filepath.Join(path, bundleOwnerFile), 256)
	if err != nil || string(owner) != entry.Owner {
		return fmt.Errorf("artifact recovery conflict at %q: the current artifact belongs to another generation", path)
	}
	return requireBundleFingerprint(path, entry.Fingerprint)
}

func requireBundleFingerprint(path, expected string) error {
	actual, err := artifactTreeFingerprint(context.Background(), path)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("artifact recovery conflict at %q: files changed after the transaction was prepared", path)
	}
	return nil
}

func validateBundleJournal(workspace string, journal bundleJournal, touched int) error {
	if journal.State != bundleStatePrepared && journal.State != bundleStateCommitted {
		return fmt.Errorf("artifact transaction journal has invalid state %q", journal.State)
	}
	if len(journal.Entries) == 0 {
		return errors.New("artifact transaction journal has no entries")
	}
	artifactsRoot, err := filepath.Abs(filepath.Join(workspace, "artifacts"))
	if err != nil {
		return err
	}
	for _, kind := range []string{"workbook", "datasource"} {
		if err := validateArtifactDirectory(workspace, kind, filepath.Join(artifactsRoot, kind)); err != nil {
			return err
		}
	}
	for index, entry := range journal.Entries {
		// Only an in-process rollback can prove that a competing file at
		// a formerly vacant target is outside the set of installed entries.
		allowFile := index >= touched && !entry.HadTarget
		if err := validateBundleTransactionPath(artifactsRoot, entry.Target, false, allowFile); err != nil {
			return err
		}
		if entry.HadTarget && entry.Backup == "" {
			return fmt.Errorf("artifact transaction target %q requires a backup path", entry.Target)
		}
		for _, path := range []string{entry.Staging, entry.Backup} {
			if path != "" {
				if err := validateBundleTransactionPath(artifactsRoot, path, true, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateBundleTransactionPath(artifactsRoot, path string, hidden, allowFile bool) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	parent := filepath.Dir(absolute)
	parent, err = workspacecore.CanonicalRoot(parent)
	if err != nil {
		return err
	}
	if !sameFilesystemPath(parent, filepath.Join(artifactsRoot, "workbook")) && !sameFilesystemPath(parent, filepath.Join(artifactsRoot, "datasource")) {
		return fmt.Errorf("artifact transaction path %q is outside managed artifact roots", path)
	}
	if hidden && !strings.HasPrefix(filepath.Base(absolute), ".tadx-") {
		return fmt.Errorf("artifact transaction internal path %q is invalid", path)
	}
	info, statErr := os.Lstat(absolute)
	if statErr == nil && allowFile && info.Mode().IsRegular() {
		return nil
	}
	if statErr == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("artifact transaction path %q must be a real directory", path)
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	return nil
}

func removeBundleJournal(workspace string, operations directoryOperations) error {
	root := filepath.Join(workspace, "artifacts")
	// Remove the prepared record first. The complete committed record remains
	// authoritative until cleanup has finished and it is removed last.
	if err := operations.removeAll(bundleJournalPath(workspace)); err != nil {
		return err
	}
	if err := operations.syncDir(root); err != nil {
		return err
	}
	if err := operations.removeAll(bundleCommittedPath(workspace)); err != nil {
		return err
	}
	return operations.syncDir(root)
}
