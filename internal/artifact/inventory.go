package artifact

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

const (
	// StateClean means all tracked payloads match their pulled baselines.
	StateClean = "clean"
	// StateDirty means at least one tracked payload differs from its pulled baseline.
	StateDirty = "dirty"
	// StateMissing means a tracked payload is absent and no edits were detected.
	StateMissing = "missing"
	// StateInvalid means metadata or containment validation failed.
	StateInvalid = "invalid"

	maxInventoryLimit      = 10000
	maxInventoryScan       = 10000
	maxAmbiguousCandidates = 20
)

var directManagedArtifactKinds = [...]string{"datasource", "flow", "pulse-definition", "workbook"}

// Selector identifies one exact managed artifact.
type Selector struct {
	Name                string
	Kind                string
	LUID                string
	ServerOrigin        string
	SiteLUID            string
	Path                string
	ExpectedWorkspaceID string
	Expected            *Item
}

// Item is one bounded, validated managed-artifact record.
type Item struct {
	Kind                string
	LUID                string
	Name                string
	Path                string
	CanonicalPath       string
	State               string
	Reason              string
	ServerOrigin        string
	SiteLUID            string
	SourceEnvironment   string
	SourceSite          string
	BaselineFingerprint string
	CurrentFingerprint  string
	TreeFingerprint     string
	HasUnmanagedEntries bool
	managedPaths        []string
	bundleBaseline      string
	Warnings            []string
}

// AmbiguousCandidate is one exact managed artifact matched by a non-unique selector.
type AmbiguousCandidate struct {
	Kind              string `json:"kind"`
	LUID              string `json:"luid"`
	Name              string `json:"name"`
	Path              string `json:"path"`
	SourceEnvironment string `json:"source_environment,omitempty"`
	SourceSite        string `json:"source_site,omitempty"`
	ServerOrigin      string `json:"source_server_origin,omitempty"`
	SiteLUID          string `json:"source_site_luid,omitempty"`
}

// AmbiguousSelectorError preserves bounded candidates without choosing one.
type AmbiguousSelectorError struct {
	Kind              string               `json:"kind"`
	Name              string               `json:"name,omitempty"`
	LUID              string               `json:"luid,omitempty"`
	Candidates        []AmbiguousCandidate `json:"candidates"`
	Truncated         int                  `json:"truncated"`
	FullStatusCommand string               `json:"full_status_command,omitempty"`
}

// Error reports exact candidate identity and the bounded expansion route.
func (e *AmbiguousSelectorError) Error() string {
	return "managed artifact selector is ambiguous across source identities"
}

// InventoryOptions bounds one artifact inventory page.
type InventoryOptions struct {
	Limit  int
	Cursor string
}

// InventoryPage is one deterministic bounded page.
type InventoryPage struct {
	Items        []Item
	Returned     int
	Total        int
	Limit        int
	NextCursor   string
	ScanComplete bool
	Clean        int
	Dirty        int
	Missing      int
	Invalid      int
	Warnings     []string
	// ManagedPaths covers the entire scan, like state counts, regardless of page size.
	ManagedPaths []string
}

// Inventory enumerates only known managed artifact roots.
func Inventory(ctx context.Context, workspace string, options InventoryOptions) (InventoryPage, error) {
	page, err := inventoryWithScanLimit(ctx, workspace, options, maxInventoryScan)
	return page, withWorkspaceRelativePaths(err, workspace)
}

func inventoryWithScanLimit(ctx context.Context, workspace string, options InventoryOptions, scanLimit int) (InventoryPage, error) {
	if err := ctx.Err(); err != nil {
		return InventoryPage{}, err
	}
	if options.Limit <= 0 || options.Limit > maxInventoryLimit {
		return InventoryPage{}, fmt.Errorf("artifact inventory limit must be between 1 and %d", maxInventoryLimit)
	}
	offset := 0
	if options.Cursor != "" {
		value, err := strconv.Atoi(options.Cursor)
		if err != nil || value < 0 {
			return InventoryPage{}, errors.New("artifact inventory cursor is invalid")
		}
		offset = value
	}
	root, err := validateWorkspaceRoot(workspace)
	if err != nil {
		return InventoryPage{}, err
	}
	items, complete, err := scanManagedArtifactMetadata(ctx, root, "", scanLimit)
	if err != nil {
		return InventoryPage{}, err
	}
	if !complete {
		return InventoryPage{}, errors.New("artifact inventory exceeds its bounded scan limit")
	}
	var buffer []byte
	for index, item := range items {
		if err := ctx.Err(); err != nil {
			return InventoryPage{}, err
		}
		if item.State == StateInvalid {
			continue
		}
		if buffer == nil {
			buffer = make([]byte, fingerprintBufferSize)
		}
		inspected, inspectErr := inspectInventoryItem(ctx, root, item, buffer)
		if inspectErr != nil {
			if err := ctx.Err(); err != nil {
				return InventoryPage{}, err
			}
			item.State = StateInvalid
			reason, warning := invalidArtifactDiagnostic(inspectErr)
			item.Reason = reason
			item.Warnings = []string{warning}
			items[index] = item
			continue
		}
		items[index] = inspected
	}
	slices.SortFunc(items, func(left, right Item) int {
		return cmp.Or(cmp.Compare(left.Kind, right.Kind), cmp.Compare(left.Path, right.Path), cmp.Compare(left.LUID, right.LUID))
	})
	page := InventoryPage{Limit: options.Limit, ScanComplete: complete}
	if complete {
		page.Total = len(items)
	}
	// State counts describe the whole workspace population so they stay
	// consistent with Total, rather than only the current page. Warnings below
	// stay page-local because they annotate the artifacts actually returned.
	for _, item := range items {
		page.ManagedPaths = append(page.ManagedPaths, item.managedPaths...)
		switch item.State {
		case StateClean:
			page.Clean++
		case StateDirty:
			page.Dirty++
		case StateMissing:
			page.Missing++
		case StateInvalid:
			page.Invalid++
		}
	}
	if err := ctx.Err(); err != nil {
		return InventoryPage{}, err
	}
	if offset >= len(items) {
		return page, nil
	}
	end := min(offset+options.Limit, len(items))
	page.Items = items[offset:end]
	page.Returned = len(page.Items)
	for _, item := range page.Items {
		for _, warning := range item.Warnings {
			page.Warnings = append(page.Warnings, item.Path+": "+warning)
		}
	}
	if end < len(items) || !complete {
		page.NextCursor = strconv.Itoa(end)
	}
	return page, nil
}

// Resolve returns one exact managed artifact with current payload and tree
// fingerprints suitable for dirty-state checks and mutation ownership.
func Resolve(ctx context.Context, workspace string, selector Selector) (_ Item, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, workspace) }()
	root, err := validateWorkspaceRoot(workspace)
	if err != nil {
		return Item{}, err
	}
	return resolveArtifactSnapshot(ctx, root, selector, 0)
}

func resolveArtifactSnapshot(ctx context.Context, root string, selector Selector, maxEntries int) (Item, error) {
	item, err := selectArtifactMetadata(ctx, root, selector)
	if err != nil {
		return Item{}, err
	}
	return inspectArtifactSnapshot(ctx, root, item, maxEntries)
}

// Select resolves exact metadata and validates containment without reading
// payload bytes. Its result does not establish payload validity, dirtiness, or
// a mutation snapshot; those checks belong to the selected operation.
func Select(ctx context.Context, workspace string, selector Selector) (_ Item, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, workspace) }()
	root, err := validateWorkspaceRoot(workspace)
	if err != nil {
		return Item{}, err
	}
	item, err := selectArtifactMetadata(ctx, root, selector)
	if err != nil {
		return Item{}, err
	}
	if err := walkArtifactTree(ctx, filepath.Join(root, filepath.FromSlash(item.Path)), 0, nil); err != nil {
		return Item{}, err
	}
	if _, err := canonicalPayloadInfo(filepath.Join(root, filepath.FromSlash(item.CanonicalPath))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Item{}, err
	}
	return item, nil
}

func selectArtifactMetadata(ctx context.Context, root string, selector Selector) (Item, error) {
	if err := requireWorkspaceIdentity(root, selector.ExpectedWorkspaceID); err != nil {
		return Item{}, err
	}
	if selector.Path != "" {
		item, err := resolveRelativePath(ctx, root, selector)
		if err != nil {
			return Item{}, err
		}
		return requireArtifactIdentity(item, selector.Expected)
	}
	if selector.Kind == "" || (selector.LUID == "" && selector.Name == "") {
		return Item{}, errors.New("artifact selector requires kind and LUID, or an exact managed relative path")
	}
	items, complete, err := scanManagedArtifactMetadata(ctx, root, selector.Kind, maxInventoryScan)
	if err != nil {
		return Item{}, err
	}
	matches := make([]Item, 0, 1)
	if !complete {
		return Item{}, errors.New("artifact selection exceeds the bounded inventory scan; use an exact managed path")
	}
	for _, item := range items {
		if item.State == StateInvalid || item.Kind != selector.Kind || (selector.LUID != "" && item.LUID != selector.LUID) || (selector.Name != "" && item.Name != selector.Name) {
			continue
		}
		if selector.ServerOrigin != "" && item.ServerOrigin != selector.ServerOrigin {
			continue
		}
		if selector.SiteLUID != "" && item.SiteLUID != selector.SiteLUID {
			continue
		}
		matches = append(matches, item)
	}
	if len(matches) == 0 {
		return Item{}, errors.New("no managed artifact matches the exact selector")
	}
	if len(matches) > 1 {
		slices.SortFunc(matches, func(left, right Item) int {
			return cmp.Or(cmp.Compare(left.Path, right.Path), cmp.Compare(left.LUID, right.LUID), cmp.Compare(left.ServerOrigin, right.ServerOrigin), cmp.Compare(left.SiteLUID, right.SiteLUID))
		})
		candidateCount := min(len(matches), maxAmbiguousCandidates)
		candidates := make([]AmbiguousCandidate, 0, candidateCount)
		for _, item := range matches[:candidateCount] {
			candidates = append(candidates, AmbiguousCandidate{Kind: item.Kind, LUID: item.LUID, Name: item.Name, Path: item.Path, SourceEnvironment: item.SourceEnvironment, SourceSite: item.SourceSite, ServerOrigin: item.ServerOrigin, SiteLUID: item.SiteLUID})
		}
		return Item{}, &AmbiguousSelectorError{Kind: selector.Kind, Name: selector.Name, LUID: selector.LUID, Candidates: candidates, Truncated: len(matches) - candidateCount, FullStatusCommand: "tadx workspace status --full"}
	}
	return requireArtifactIdentity(matches[0], selector.Expected)
}

func requireArtifactIdentity(current Item, expected *Item) (Item, error) {
	if expected != nil && (current.Path != expected.Path || current.Kind != expected.Kind || current.LUID != expected.LUID || current.ServerOrigin != expected.ServerOrigin || current.SiteLUID != expected.SiteLUID) {
		return Item{}, errors.New("artifact source identity changed after selection")
	}
	return current, nil
}

func scanManagedArtifactMetadata(ctx context.Context, workspace, onlyKind string, scanLimit int) ([]Item, bool, error) {
	var items []Item
	for _, kind := range directManagedArtifactKinds {
		if onlyKind != "" && onlyKind != kind {
			continue
		}
		kindRoot := filepath.Join(workspace, "artifacts", kind)
		if err := validateArtifactDirectory(workspace, kind, kindRoot); err != nil {
			return nil, false, err
		}
		entries, err := os.ReadDir(kindRoot)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if hiddenArtifactEntry(entry.Name()) {
				continue
			}
			if len(items) >= scanLimit {
				return items, false, nil
			}
			relative := filepath.ToSlash(filepath.Join("artifacts", kind, entry.Name()))
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				items = append(items, Item{Kind: kind, Path: relative, State: StateInvalid, Reason: "entry_invalid", Warnings: []string{"Managed artifact entry is not a regular directory."}})
				continue
			}
			item, itemErr := readArtifactMetadata(ctx, workspace, kind, filepath.Join(kindRoot, entry.Name()))
			if itemErr != nil {
				reason, warning := invalidArtifactDiagnostic(itemErr)
				items = append(items, Item{Kind: kind, Path: relative, State: StateInvalid, Reason: reason, Warnings: []string{warning}})
				continue
			}
			items = append(items, item)
		}
	}
	if onlyKind != "" && onlyKind != "lineage" {
		return items, true, nil
	}
	// Standalone lineage artifacts live one level deeper, under
	// artifacts/lineage/<resourceKind>/<component>, so they are walked here.
	lineageRoot := filepath.Join(workspace, "artifacts", "lineage")
	if err := validateArtifactDirectory(workspace, "lineage", lineageRoot); err != nil {
		return nil, false, err
	}
	resourceKinds, err := os.ReadDir(lineageRoot)
	if errors.Is(err, os.ErrNotExist) {
		return items, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, resourceKind := range resourceKinds {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if hiddenArtifactEntry(resourceKind.Name()) {
			continue
		}
		if resourceKind.Type()&os.ModeSymlink != 0 || !resourceKind.IsDir() || !isLineageResourceKind(resourceKind.Name()) {
			if len(items) >= scanLimit {
				return items, false, nil
			}
			warning := "Managed artifact entry is not a regular directory."
			if resourceKind.Type()&os.ModeSymlink == 0 && resourceKind.IsDir() {
				warning = "Managed artifact entry is not a supported lineage resource kind."
			}
			relative := filepath.ToSlash(filepath.Join("artifacts", "lineage", resourceKind.Name()))
			items = append(items, Item{Kind: "lineage", Path: relative, State: StateInvalid, Reason: "entry_invalid", Warnings: []string{warning}})
			continue
		}
		kindRoot := filepath.Join(lineageRoot, resourceKind.Name())
		if err := validateArtifactDirectory(workspace, "lineage", kindRoot); err != nil {
			return nil, false, err
		}
		entries, err := os.ReadDir(kindRoot)
		if err != nil {
			return nil, false, err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if hiddenArtifactEntry(entry.Name()) {
				continue
			}
			if len(items) >= scanLimit {
				return items, false, nil
			}
			relative := filepath.ToSlash(filepath.Join("artifacts", "lineage", resourceKind.Name(), entry.Name()))
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				items = append(items, Item{Kind: "lineage", Path: relative, State: StateInvalid, Reason: "entry_invalid", Warnings: []string{"Managed artifact entry is not a regular directory."}})
				continue
			}
			item, itemErr := readArtifactMetadata(ctx, workspace, "lineage", filepath.Join(kindRoot, entry.Name()))
			if itemErr != nil {
				reason, warning := invalidArtifactDiagnostic(itemErr)
				items = append(items, Item{Kind: "lineage", Path: relative, State: StateInvalid, Reason: reason, Warnings: []string{warning}})
				continue
			}
			items = append(items, item)
		}
	}
	return items, true, nil
}

func resolveRelativePath(ctx context.Context, workspace string, selector Selector) (Item, error) {
	if filepath.IsAbs(selector.Path) || strings.Contains(selector.Path, `\`) {
		return Item{}, errors.New("artifact path must be workspace-relative and slash-delimited")
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(selector.Path)))
	if clean != selector.Path || clean == "." || strings.HasPrefix(clean, "../") {
		return Item{}, errors.New("artifact path escapes the workspace")
	}
	parts := strings.Split(clean, "/")
	var kind string
	switch {
	case len(parts) == 3 && parts[0] == "artifacts" && isDirectManagedArtifactKind(parts[1]) && !hiddenArtifactEntry(parts[2]):
		kind = parts[1]
	case len(parts) == 4 && parts[0] == "artifacts" && parts[1] == "lineage" && isLineageResourceKind(parts[2]) && !hiddenArtifactEntry(parts[3]):
		kind = "lineage"
	default:
		return Item{}, errors.New("artifact path is outside a managed artifact root")
	}
	if selector.Kind != "" && selector.Kind != kind {
		return Item{}, errors.New("artifact path kind does not match selector kind")
	}
	directory := filepath.Join(workspace, filepath.FromSlash(clean))
	item, err := readArtifactMetadata(ctx, workspace, kind, directory)
	if err != nil {
		return Item{}, err
	}
	if selector.LUID != "" && selector.LUID != item.LUID {
		return Item{}, errors.New("artifact path identity does not match selector LUID")
	}
	return item, nil
}

func inspectArtifact(ctx context.Context, workspace, kind, directory string) (Item, error) {
	item, err := readArtifactMetadata(ctx, workspace, kind, directory)
	if err != nil {
		return Item{}, err
	}
	return inspectArtifactSnapshot(ctx, workspace, item, 0)
}

func readArtifactMetadata(ctx context.Context, workspace, kind, directory string) (Item, error) {
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	if err := validateArtifactDirectory(workspace, kind, directory); err != nil {
		return Item{}, err
	}
	item := Item{Kind: kind}
	var canonical string
	var sidecar string
	switch kind {
	case "workbook":
		metadata, err := readMetadata(directory)
		if err != nil {
			return Item{}, err
		}
		if err := validateWorkbookMetadata(metadata); err != nil {
			return Item{}, err
		}
		item.LUID, item.Name = metadata.TableauID, metadata.Name
		item.ServerOrigin, item.SiteLUID = metadata.SourceServerOrigin, metadata.SourceSiteLUID
		item.SourceEnvironment, item.SourceSite = metadata.SourceEnvironment, metadata.SourceSite
		item.BaselineFingerprint = metadata.LocalBaselineFingerprint
		sidecar = metadata.LineageSidecar
		canonical, err = inventoryCanonicalPath(directory, metadata.CanonicalPayload, ".twb", ".twbx")
		if err != nil {
			return Item{}, err
		}
	case "datasource":
		metadata, err := readDatasourceMetadata(directory)
		if err != nil {
			return Item{}, err
		}
		if err := validateDatasourceMetadata(metadata); err != nil {
			return Item{}, err
		}
		item.LUID, item.Name = metadata.TableauID, metadata.Name
		item.ServerOrigin, item.SiteLUID = metadata.SourceServerOrigin, metadata.SourceSiteLUID
		item.SourceEnvironment, item.SourceSite = metadata.SourceEnvironment, metadata.SourceSite
		item.BaselineFingerprint = metadata.LocalBaselineFingerprint
		sidecar = metadata.LineageSidecar
		canonical, err = inventoryCanonicalPath(directory, metadata.CanonicalPayload, ".tds", ".tdsx")
		if err != nil {
			return Item{}, err
		}
	case "flow":
		metadata, err := readFlowMetadata(directory)
		if err != nil {
			return Item{}, err
		}
		item.LUID, item.Name = metadata.TableauID, metadata.Name
		item.ServerOrigin, item.SiteLUID = metadata.SourceServerOrigin, metadata.SourceSiteLUID
		item.SourceEnvironment, item.SourceSite = metadata.SourceEnvironment, metadata.SourceSite
		item.BaselineFingerprint = metadata.LocalBaselineFingerprint
		sidecar = metadata.LineageSidecar
		canonical, err = inventoryCanonicalPath(directory, metadata.CanonicalPayload, ".tfl", ".tflx")
		if err != nil {
			return Item{}, err
		}
		lineageData, err := readBoundedFile(filepath.Join(directory, metadata.LineageSidecar), maxLineageBytes)
		if err != nil {
			return Item{}, err
		}
		var lineage LineageDocument
		if err := json.Unmarshal(lineageData, &lineage); err != nil {
			return Item{}, err
		}
		if err := validateLineage(lineage); err != nil {
			return Item{}, err
		}
	case "pulse-definition":
		metadata, err := readPulseDefinitionMetadata(directory)
		if err != nil {
			return Item{}, err
		}
		item.LUID, item.Name = metadata.TableauID, metadata.Name
		item.ServerOrigin, item.SiteLUID = metadata.SourceServerOrigin, metadata.SourceSiteLUID
		item.SourceEnvironment, item.SourceSite = metadata.SourceEnvironment, metadata.SourceSite
		item.BaselineFingerprint = metadata.LocalBaselineFingerprint
		if metadata.BundleFingerprint != "" {
			sidecar = "bundle.json"
			item.bundleBaseline = metadata.BundleFingerprint
		}
		canonical, err = inventoryCanonicalPath(directory, metadata.CanonicalPayload, ".json")
		if err != nil {
			return Item{}, err
		}
	case "lineage":
		metadata, err := readStandaloneLineageMetadata(directory)
		if err != nil {
			return Item{}, err
		}
		item.LUID, item.Name = metadata.TableauID, metadata.Name
		item.ServerOrigin, item.SiteLUID = metadata.SourceServerOrigin, metadata.SourceSiteLUID
		item.SourceEnvironment, item.SourceSite = metadata.SourceEnvironment, metadata.SourceSite
		item.BaselineFingerprint = metadata.Fingerprint
		canonical, err = inventoryCanonicalPath(directory, metadata.LineagePath, ".json")
		if err != nil {
			return Item{}, err
		}
	default:
		return Item{}, errors.New("artifact kind is not supported")
	}
	relative, err := filepath.Rel(workspace, directory)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return Item{}, errors.New("artifact path escapes the workspace")
	}
	item.Path = filepath.ToSlash(relative)
	canonicalRelative, err := filepath.Rel(workspace, canonical)
	if err != nil || filepath.IsAbs(canonicalRelative) || strings.HasPrefix(canonicalRelative, "..") {
		return Item{}, errors.New("canonical artifact path escapes the workspace")
	}
	item.CanonicalPath = filepath.ToSlash(canonicalRelative)
	item.managedPaths = []string{item.Path + "/metadata.json", item.Path + "/view.md", item.CanonicalPath}
	if sidecar != "" {
		item.managedPaths = append(item.managedPaths, item.Path+"/"+sidecar)
	}
	return item, nil
}

func inspectArtifactSnapshot(ctx context.Context, workspace string, item Item, maxEntries int) (Item, error) {
	directory := filepath.Join(workspace, filepath.FromSlash(item.Path))
	canonical := filepath.Join(workspace, filepath.FromSlash(item.CanonicalPath))
	// Deletion removes the entire snapshot, including any local files outside
	// the tracked payloads. Record them in the same walk as the tree digest.
	tree, current, err := artifactSnapshotFingerprints(ctx, directory, canonical, maxEntries, func(name string, isDir bool) {
		if isDir || !slices.Contains(item.managedPaths, item.Path+"/"+name) {
			item.HasUnmanagedEntries = true
		}
	})
	item.TreeFingerprint = tree
	return classifyArtifactState(item, directory, current, err)
}

func inspectInventoryItem(ctx context.Context, workspace string, item Item, buffer []byte) (Item, error) {
	// Status needs canonical dirtiness and structural containment, not a
	// content snapshot of every extra file in every artifact directory.
	directory := filepath.Join(workspace, filepath.FromSlash(item.Path))
	if err := walkArtifactTree(ctx, directory, 0, nil); err != nil {
		return Item{}, err
	}
	canonical := filepath.Join(workspace, filepath.FromSlash(item.CanonicalPath))
	var current string
	_, err := canonicalPayloadInfo(canonical)
	if err == nil {
		current, err = fingerprintFileWithBuffer(ctx, canonical, buffer)
	}
	return classifyArtifactState(item, directory, current, err)
}

func classifyArtifactState(item Item, directory, current string, err error) (Item, error) {
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return Item{}, err
	}
	item.CurrentFingerprint = current
	dirty := !missing && current != item.BaselineFingerprint
	if item.bundleBaseline != "" {
		bundle, err := readPulseBundleFile(filepath.Join(directory, "bundle.json"))
		if errors.Is(err, os.ErrNotExist) {
			missing = true
		} else if err != nil {
			return Item{}, err
		} else if fingerprint(bundle) != item.bundleBaseline {
			dirty = true
		}
	}
	switch {
	case dirty:
		item.State = StateDirty
	case missing:
		item.State = StateMissing
	default:
		item.State = StateClean
	}
	return item, nil
}

func isDirectManagedArtifactKind(kind string) bool {
	for _, candidate := range directManagedArtifactKinds {
		if kind == candidate {
			return true
		}
	}
	return false
}

// hiddenArtifactEntry reports whether an entry in a managed artifact root is
// outside the artifact namespace. Artifact components never begin with a dot
// (safeName trims leading dots), so dot-prefixed entries are either TADX
// transaction state (.tadx-*) or foreign metadata such as .DS_Store and
// AppleDouble files, and neither is a managed artifact.
func hiddenArtifactEntry(name string) bool {
	return strings.HasPrefix(name, ".")
}

func invalidArtifactDiagnostic(err error) (reason, warning string) {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "metadata"):
		return "metadata_invalid", "Artifact metadata failed validation."
	case strings.Contains(message, "canonical") || strings.Contains(message, "payload"):
		return "canonical_payload_invalid", "Artifact canonical payload failed validation."
	case strings.Contains(message, "lineage"):
		return "lineage_invalid", "Artifact lineage sidecar failed validation."
	case strings.Contains(message, "symbolic link") || strings.Contains(message, "escapes"):
		return "containment_invalid", "Artifact containment failed validation."
	default:
		return "structure_invalid", "Managed artifact structure failed validation."
	}
}

func inventoryCanonicalPath(directory, payload string, extensions ...string) (string, error) {
	if payload == "" || filepath.IsAbs(payload) || filepath.Base(payload) != payload || filepath.Clean(payload) != payload {
		return "", errors.New("artifact metadata has an invalid canonical payload")
	}
	extension := strings.ToLower(filepath.Ext(payload))
	validExtension := false
	for _, candidate := range extensions {
		if extension == candidate {
			validExtension = true
			break
		}
	}
	if !validExtension {
		return "", errors.New("artifact metadata has an unsupported canonical payload")
	}
	return filepath.Join(directory, payload), nil
}

func validateWorkspaceRoot(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("workspace root is required")
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("workspace root must be a real directory")
	}
	if _, err := os.Lstat(filepath.Join(root, "tadx.yaml")); err != nil {
		return "", errors.New("workspace root does not contain tadx.yaml")
	}
	return workspacecore.CanonicalRoot(root)
}

// validateArtifactDirectory checks managed roots and artifact directories without
// creating missing destinations. Every existing component below the selected
// workspace must be a real directory; aliases above that workspace remain valid.
func validateArtifactDirectory(workspace, kind, directory string) error {
	root := filepath.Join(workspace, "artifacts", kind)
	relative, err := filepath.Rel(root, directory)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("artifact directory escapes its managed root")
	}
	if relative != "." {
		segments := strings.Split(filepath.ToSlash(relative), "/")
		if kind == "lineage" {
			if len(segments) > 2 || len(segments) == 2 && !isLineageResourceKind(segments[0]) {
				return errors.New("artifact directory escapes its managed root")
			}
		} else if len(segments) != 1 {
			return errors.New("artifact directory escapes its managed root")
		}
	}
	return validateManagedDirectory(workspace, directory)
}

// validateManagedDirectory admits existing managed ancestors before any read,
// creation, or recovery through them. Missing descendants remain prospective.
func validateManagedDirectory(workspace, directory string) error {
	relative, err := filepath.Rel(workspace, directory)
	if err != nil || !filepath.IsLocal(relative) {
		return errors.New("artifact directory escapes the workspace")
	}
	current := workspace
	for segment := range strings.SplitSeq(relative, string(filepath.Separator)) {
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("managed artifact path must be a real directory and must not be a symbolic link")
		}
	}
	return nil
}

// ensureArtifactRoot shares managed-parent admission across acquisition owners.
func ensureArtifactRoot(workspace, kind string, children ...string) (string, error) {
	parts := append([]string{workspace, "artifacts", kind}, children...)
	root := filepath.Join(parts...)
	if err := validateArtifactDirectory(workspace, kind, root); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	if err := validateArtifactDirectory(workspace, kind, root); err != nil {
		return "", err
	}
	return root, nil
}
