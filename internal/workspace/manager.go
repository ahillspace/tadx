// Package workspace owns named workspace registration and resolution.
package workspace

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/fsreplace"
	"gopkg.in/yaml.v3"
)

const (
	manifestVersion  = 1
	maxManifestBytes = 16 * 1024
	maxListLimit     = 10000
)

// Record is one registered workspace.
type Record struct {
	Name            string
	ID              string
	Root            string
	Default         bool
	Available       bool
	ManifestValid   bool
	SelectionReason string
	Status          string
	Violations      []string
}

// Page is one bounded registered-workspace page.
type Page struct {
	Items      []Record
	Returned   int
	Total      int
	Limit      int
	NextCursor string
}

// Manifest is the local identity stored at the workspace root.
type Manifest struct {
	Version   int               `yaml:"version" json:"version"`
	Workspace ManifestWorkspace `yaml:"workspace" json:"workspace"`
}

// ManifestWorkspace is the stable local workspace identity.
type ManifestWorkspace struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
}

// Manager owns named-workspace registration and resolution.
type Manager struct {
	configPath string
	random     io.Reader
	// These hooks replace the configuration transaction in
	// tests that need its rare installed-but-not-durable outcome.
	update             func(context.Context, string, bool, func(config.Config) (config.Config, error)) (config.Config, error)
	updateWithRollback func(string, bool, func(config.Config) (config.Config, func() error, error)) (config.Config, error)
	updateWithPostSave func(string, bool, func(config.Config) (config.Config, func() error, error)) (config.Config, error)
}

func (m *Manager) updateConfigWithRollback(createIfMissing bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
	if m.updateWithRollback != nil {
		return m.updateWithRollback(m.configPath, createIfMissing, mutate)
	}
	return config.UpdateWithRollback(m.configPath, createIfMissing, mutate)
}

// NewManager creates a workspace manager backed by one user configuration.
func NewManager(configPath string, random io.Reader) *Manager {
	if random == nil {
		random = rand.Reader
	}
	return &Manager{configPath: configPath, random: random, update: config.UpdateContext, updateWithPostSave: config.UpdateWithPostSave}
}

// Create creates and registers one explicit named workspace.
func (m *Manager) Create(ctx context.Context, name, root string) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	if err := config.ValidateWorkspaceName(name); err != nil {
		return Record{}, fmt.Errorf("workspace name: %w", err)
	}
	if info, err := os.Lstat(filepath.Clean(root)); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return Record{}, recoveryError("workspace root must be a real directory", "Choose a new path or an empty real directory for tadx workspace create.")
	}
	resolvedRoot, err := CanonicalRoot(root)
	if err != nil {
		return Record{}, err
	}
	storedRoot, err := presentedRoot(root)
	if err != nil {
		return Record{}, err
	}
	id, err := m.newID()
	if err != nil {
		return Record{}, fmt.Errorf("generate workspace identity: %w", err)
	}
	manifest := Manifest{Version: manifestVersion, Workspace: ManifestWorkspace{ID: id, Name: name}}
	// Keep creation and rollback under the same lock as Register so another
	// process cannot adopt a manifest we might still remove.
	var cleanup func(bool) error
	updated, err := m.updateConfigWithRollback(true, func(configuration config.Config) (config.Config, func() error, error) {
		if err := ctx.Err(); err != nil {
			return config.Config{}, nil, err
		}
		// Inspect the destination last so managed roots retain their recovery
		// guidance. Registration rechecks physical paths after creation.
		collision := checkRegistration(configuration, name, id, resolvedRoot)
		info, err := inspectCreationRoot(resolvedRoot, name)
		if err != nil {
			return config.Config{}, nil, err
		}
		if collision != nil {
			return config.Config{}, nil, collision
		}
		finish, err := createRoot(resolvedRoot, info, manifest)
		if err != nil {
			return config.Config{}, nil, err
		}
		cleanup = finish
		next, err := applyRegistration(configuration, name, id, storedRoot)
		return next, func() error { return finish(true) }, err
	})
	if err != nil && !registrationInstalled(err) {
		return Record{}, err
	}
	err = errors.Join(err, cleanup(false))
	return Record{Name: name, ID: id, Root: storedRoot, Default: strings.EqualFold(updated.DefaultWorkspace, name), Available: true, ManifestValid: true}, err
}

// Register adopts one existing on-disk workspace into the registry using the
// identity already recorded in its manifest. It creates nothing on disk: a
// missing or invalid tadx.yaml is a hard error, because register never
// initializes a workspace, it only adopts one that already exists.
func (m *Manager) Register(ctx context.Context, name, root string) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	resolvedRoot, err := CanonicalRoot(root)
	if err != nil {
		return Record{}, err
	}
	manifest, err := ReadManifest(resolvedRoot)
	if err != nil {
		createName := name
		if createName == "" {
			createName = "<name>"
		}
		if _, statErr := os.Lstat(resolvedRoot); errors.Is(statErr, os.ErrNotExist) {
			return Record{}, recoveryError("workspace root is missing", "Create it first: "+commandhint.Command("workspace", "create", createName, "--path", root))
		}
		empty, readErr := emptyDirectory(resolvedRoot)
		if readErr == nil && empty {
			return Record{}, recoveryError("directory is empty and is not a workspace (no valid tadx.yaml)", "Initialize it first: "+commandhint.Command("workspace", "create", createName, "--path", root))
		}
		return Record{}, recoveryError("directory is nonempty and is not a workspace (no valid tadx.yaml)", "Restore its original tadx.yaml if this was a workspace. Otherwise keep the existing files and create a workspace in a new or empty directory: "+commandhint.Command("workspace", "create", createName, "--path", "<new-or-empty-directory>"))
	}
	if name == "" {
		name = manifest.Workspace.Name
	}
	if err := config.ValidateWorkspaceName(name); err != nil {
		return Record{}, fmt.Errorf("workspace name: %w", err)
	}
	id := manifest.Workspace.ID
	storedRoot, err := presentedRoot(root)
	if err != nil {
		return Record{}, err
	}
	updated, err := m.update(ctx, m.configPath, true, func(configuration config.Config) (config.Config, error) {
		return applyRegistration(configuration, name, id, storedRoot)
	})
	if err != nil && !registrationInstalled(err) {
		return Record{}, err
	}
	return Record{Name: name, ID: id, Root: storedRoot, Default: strings.EqualFold(updated.DefaultWorkspace, name), Available: true, ManifestValid: true}, err
}

// SetDefault selects one available registered workspace as the global default.
func (m *Manager) SetDefault(ctx context.Context, name string) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	snapshot, err := config.Load(m.configPath)
	if err != nil {
		return Record{}, err
	}
	selected, err := selectWorkspace(snapshot, name, "")
	if err != nil {
		return Record{}, err
	}
	var resolved Record
	updated, err := m.update(ctx, m.configPath, false, func(configuration config.Config) (config.Config, error) {
		registeredName := selected.Name
		registration, ok := configuration.Workspaces[registeredName]
		if !ok || registration.ID != selected.ID || !samePath(registration.Path, selected.Root) {
			return config.Config{}, errors.New("workspace registration changed during default selection")
		}
		// The manifest can disappear or change while waiting for the configuration lock.
		selected.Root = registration.Path
		var err error
		resolved, err = inspectRegistration(selected, migrateLegacy)
		if err != nil {
			return config.Config{}, err
		}
		if configuration.DefaultWorkspace == registeredName {
			return config.Config{}, config.ErrNoChange
		}
		configuration.DefaultWorkspace = registeredName
		return configuration, nil
	})
	if err != nil && !registrationInstalled(err) {
		return Record{}, err
	}
	resolved.Default = strings.EqualFold(updated.DefaultWorkspace, resolved.Name)
	return resolved, err
}

// Unregister removes one exact registry entry without changing workspace files.
func (m *Manager) Unregister(ctx context.Context, name string, expected *config.WorkspaceRegistration) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	var removed Record
	_, err := m.update(ctx, m.configPath, false, func(configuration config.Config) (config.Config, error) {
		registeredName, registration, err := configuration.WorkspaceForRepair(name)
		if err != nil {
			return config.Config{}, err
		}
		if expected != nil && (name != registeredName || registration != *expected) {
			return config.Config{}, fmt.Errorf("workspace %q registration changed after batch preparation", name)
		}
		if err := validateDefaultReferences(configuration, registeredName, expected != nil); err != nil {
			return config.Config{}, err
		}
		removed = registryRecord(configuration, registeredName, registration, registryDefault(configuration))
		removeRegistration(&configuration, registeredName)
		return configuration, nil
	})
	return removed, err
}

// ResolveForDeletion checks the starting defaults before any batch row can
// benefit from another row removing the last alternative. Delete rechecks the
// current defaults under the configuration lock.
func (m *Manager) ResolveForDeletion(ctx context.Context, cfg config.Config, name string, preview bool) (Record, error) {
	policy := migrateLegacy
	if preview {
		policy = requireIdentity
	}
	record, err := m.resolveWithConfig(ctx, cfg, name, "", policy)
	if err != nil {
		return Record{}, err
	}
	if err := validateDefaultReferences(cfg, record.Name, false); err != nil {
		return Record{}, err
	}
	return record, nil
}

// IsManagedControlEntry recognizes direct children of .tadx owned by cleanup
// or download coordination. A genuine download lock has no contents.
func IsManagedControlEntry(entry os.DirEntry) (bool, error) {
	if entry.IsDir() {
		return slices.Contains(cleanClasses["all"], entry.Name()), nil
	}
	if entry.Name() != downloadLockName {
		return false, nil
	}
	return isEmptyLockFile(entry)
}

type stagedCleanupError struct {
	path  string
	cause error
}

func (e *stagedCleanupError) Error() string {
	return fmt.Sprintf("workspace was unregistered but staged files remain at %q: %v", e.path, e.cause)
}

func (e *stagedCleanupError) Unwrap() error               { return e.cause }
func (e *stagedCleanupError) StagedWorkspacePath() string { return e.path }

// DeleteRequest binds deletion to one expected identity and the caller's fresh
// content policy. Revalidate runs with exclusive lifecycle and artifact
// ownership, before the root can be staged or its registration changed.
type DeleteRequest struct {
	Expected   Record
	Revalidate func(context.Context, *Mutation) error
}

// Delete removes one exact registered workspace root and its registry entry.
// The caller must pass a record obtained from Resolve so identity changes fail closed.
func (m *Manager) Delete(ctx context.Context, request DeleteRequest) (Record, error) {
	expected := request.Expected
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	if expected.Name == "" || expected.ID == "" || expected.Root == "" {
		return Record{}, errors.New("workspace deletion requires an exact resolved identity")
	}
	mutation, downloads, err := acquireDeletion(ctx, expected.Root)
	if err != nil {
		return Record{}, err
	}
	defer mutation.Release()
	defer downloads.Release()
	var removed Record
	var tombstone string
	_, err = m.updateConfigWithRollback(false, func(current config.Config) (config.Config, func() error, error) {
		if err := ctx.Err(); err != nil {
			return config.Config{}, nil, err
		}
		name, registration, exists := exactRegistration(current, expected.Name)
		if !exists || registration.ID != expected.ID {
			return config.Config{}, nil, errors.New("workspace registration changed during deletion")
		}
		if info, err := os.Lstat(registration.Path); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return config.Config{}, nil, errors.New("workspace deletion target must be an available real directory")
		}
		root, err := CanonicalRoot(registration.Path)
		if err != nil || !samePath(root, expected.Root) {
			return config.Config{}, nil, errors.New("workspace root changed before deletion")
		}
		if err := validateDeletionRoot(root, registration.ID); err != nil {
			return config.Config{}, nil, err
		}
		if err := mutation.Validate(); err != nil {
			return config.Config{}, nil, err
		}
		for otherName, other := range current.WorkspaceRegistrations() {
			if strings.EqualFold(otherName, name) {
				continue
			}
			if strings.TrimSpace(other.Path) == "" {
				return config.Config{}, nil, fmt.Errorf("cannot safely delete workspace %q while registration %q has no unambiguous path; repair or unregister it first", name, otherName)
			}
			otherRoot, resolveErr := CanonicalRoot(other.Path)
			if containsPath(root, other.Path) || (resolveErr == nil && containsPath(root, otherRoot)) {
				return config.Config{}, nil, fmt.Errorf("workspace %q contains registered workspace %q", name, otherName)
			}
		}
		if err := validateDefaultReferences(current, name, false); err != nil {
			return config.Config{}, nil, err
		}
		if request.Revalidate != nil {
			if err := request.Revalidate(ctx, mutation); err != nil {
				return config.Config{}, nil, err
			}
		}
		if err := mutation.Validate(); err != nil {
			return config.Config{}, nil, err
		}
		removed = recordFromRegistration(name, registration, current.DefaultWorkspace)
		tombstone = filepath.Join(filepath.Dir(root), ".tadx-workspace-delete-"+registration.ID)
		if _, err := os.Lstat(tombstone); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				err = errors.New("workspace deletion staging path already exists")
			}
			return config.Config{}, nil, err
		}
		// Windows cannot rename a root containing open lock handles. Retain the
		// external exclusive lifecycle lock while closing the interior locks.
		if err := errors.Join(downloads.Release(), mutation.releaseArtifact()); err != nil {
			return config.Config{}, nil, fmt.Errorf("close workspace interior locks: %w", err)
		}
		if err := fsreplace.Rename(root, tombstone); err != nil {
			return config.Config{}, nil, fmt.Errorf("stage workspace deletion: %w", err)
		}
		removeRegistration(&current, name)
		return current, func() error { return fsreplace.Rename(tombstone, root) }, nil
	})
	if err != nil && !registrationInstalled(err) {
		return Record{}, err
	}
	// An installed unregistration finishes removing the files it no longer names.
	if removeErr := os.RemoveAll(tombstone); removeErr != nil {
		return removed, errors.Join(err, &stagedCleanupError{path: tombstone, cause: removeErr})
	}
	return removed, err
}

func exactRegistration(configuration config.Config, selector string) (string, config.WorkspaceRegistration, bool) {
	if strings.TrimSpace(selector) == "" {
		return "", config.WorkspaceRegistration{}, false
	}
	for name, registration := range configuration.Workspaces {
		if strings.EqualFold(name, selector) {
			return name, registration, true
		}
	}
	return "", config.WorkspaceRegistration{}, false
}

func recordFromRegistration(name string, registration config.WorkspaceRegistration, defaultName string) Record {
	record := Record{Name: name, ID: registration.ID, Root: registration.Path, Default: strings.EqualFold(defaultName, name)}
	record, _ = inspectRegistration(record, requireIdentity)
	return record
}

// An ambiguous or missing default belongs to no row.
func registryDefault(configuration config.Config) string {
	if configuration.DefaultWorkspace == "" {
		return ""
	}
	name, _, _ := configuration.WorkspaceForRepair(configuration.DefaultWorkspace)
	return name
}

func registryRecord(configuration config.Config, name string, registration config.WorkspaceRegistration, defaultName string) Record {
	isDefault := defaultName != "" && defaultName == name
	if invalid, ok := configuration.InvalidWorkspaces[name]; ok {
		var fields []string
		for _, violation := range invalid.Violations {
			if !slices.Contains(fields, violation.Field) {
				fields = append(fields, violation.Field)
			}
		}
		slices.Sort(fields)
		return Record{Name: name, Default: isDefault, Status: "invalid", Violations: fields}
	}
	root, err := presentedRoot(registration.Path)
	if err != nil {
		root = registration.Path
	}
	return Record{Name: name, ID: registration.ID, Root: root, Default: isDefault}
}

func removeRegistration(configuration *config.Config, name string) {
	delete(configuration.Workspaces, name)
	delete(configuration.InvalidWorkspaces, name)
	// Validation protects references while alternatives remain.
	if len(configuration.Workspaces) != 0 || len(configuration.InvalidWorkspaces) != 0 {
		return
	}
	if strings.EqualFold(configuration.DefaultWorkspace, name) {
		configuration.DefaultWorkspace = ""
	}
	for alias, environment := range configuration.Environments {
		if strings.EqualFold(environment.DefaultWorkspace, name) {
			environment.DefaultWorkspace = ""
			configuration.Environments[alias] = environment
		}
	}
}

func validateDefaultReferences(configuration config.Config, name string, executingBatch bool) error {
	if len(configuration.WorkspaceNames()) == 1 {
		return nil
	}
	protects := func(selector string) bool {
		if selector == "" || !strings.EqualFold(selector, name) {
			return false
		}
		// An ambiguous selector protects every matching registration.
		selected, _, err := configuration.WorkspaceForRepair(selector)
		return err != nil || selected == name
	}
	if protects(configuration.DefaultWorkspace) {
		return recoveryError(fmt.Sprintf("workspace %q is the global default", name), replacementGuidance(configuration, name, "", executingBatch), name)
	}
	var references []string
	for _, alias := range configuration.EnvironmentAliases() {
		environment, err := configuration.EnvironmentForRepair(alias)
		if err != nil {
			return err
		}
		if protects(environment.DefaultWorkspace) {
			references = append(references, alias)
		}
	}
	if len(references) > 0 {
		slices.Sort(references)
		return recoveryError(fmt.Sprintf("workspace %q is the default for environment %q", name, references[0]), replacementGuidance(configuration, name, references[0], executingBatch), name)
	}
	return nil
}

func validateDeletionRoot(root, id string) error {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("workspace deletion target must be an available real directory")
	}
	volume := filepath.VolumeName(root) + string(filepath.Separator)
	if samePath(root, volume) || filepath.Dir(root) == root {
		return errors.New("workspace deletion target must not be a filesystem root")
	}
	manifest, err := ReadManifest(root)
	if err != nil || manifest.Workspace.ID != id {
		return errors.New("workspace registry and manifest identities do not match")
	}
	return nil
}

// CloneRequest identifies a source and destination and supplies the artifact
// transaction owner that reconciles the source under snapshot ownership.
type CloneRequest struct {
	Source          string
	Name            string
	Root            string
	Reconcile       func(context.Context, *Mutation) error
	PreviewSnapshot func(context.Context, string) error
}

// Clone copies one existing managed workspace to a new machine-local root under
// a freshly minted identity. Only the artifacts tree is carried over; the clone
// receives its own empty local state so nothing machine-specific leaks across.
func (m *Manager) Clone(ctx context.Context, request CloneRequest) (Record, error) {
	source, newName, newRoot := request.Source, request.Name, request.Root
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if m == nil || strings.TrimSpace(m.configPath) == "" {
		return Record{}, errors.New("workspace manager is not configured")
	}
	if request.Reconcile == nil {
		return Record{}, errors.New("workspace clone requires artifact transaction reconciliation")
	}
	if err := config.ValidateWorkspaceName(newName); err != nil {
		return Record{}, fmt.Errorf("workspace name: %w", err)
	}
	cfg, err := config.Load(m.configPath)
	if err != nil {
		return Record{}, err
	}
	sourceRecord, err := m.ResolveWithConfig(ctx, cfg, source, "")
	if err != nil {
		return Record{}, err
	}
	// Reject known collisions before taking ownership of the source. The
	// destination and registry are checked afresh after waiting for the lock.
	destination, err := CanonicalRoot(newRoot)
	if err != nil {
		return Record{}, err
	}
	if err := checkRegistration(cfg, newName, "", destination); err != nil {
		return Record{}, err
	}
	mutation, err := BeginMutation(ctx, sourceRecord.Root)
	if err != nil {
		return Record{}, err
	}
	defer mutation.Release()
	sourceRecord.Root = mutation.Root()
	if manifest, err := ReadManifest(sourceRecord.Root); err != nil {
		return Record{}, fmt.Errorf("source workspace %q manifest: %w", sourceRecord.Name, err)
	} else if manifest.Workspace.ID != sourceRecord.ID {
		return Record{}, errors.New("clone source workspace identity changed after selection")
	}
	if err := request.Reconcile(ctx, mutation); err != nil {
		return Record{}, fmt.Errorf("reconcile clone source artifact transactions: %w", err)
	}
	resolvedRoot, err := CanonicalRoot(newRoot)
	if err != nil {
		return Record{}, err
	}
	storedRoot, err := presentedRoot(newRoot)
	if err != nil {
		return Record{}, err
	}
	if err := validateCloneRoots(sourceRecord.Root, resolvedRoot); err != nil {
		return Record{}, err
	}
	id, err := m.newID()
	if err != nil {
		return Record{}, fmt.Errorf("generate workspace identity: %w", err)
	}
	manifest := Manifest{Version: manifestVersion, Workspace: ManifestWorkspace{ID: id, Name: newName}}
	// Copy before taking the configuration lock, but expose the destination
	// only after saving. Rollback must never recursively remove a public root.
	checkDestination := func() error {
		if _, err := os.Lstat(resolvedRoot); err == nil {
			return fmt.Errorf("workspace root %q already exists", resolvedRoot)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := checkDestination(); err != nil {
		return Record{}, err
	}
	parent := filepath.Dir(resolvedRoot)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return Record{}, err
	}
	stage, err := os.MkdirTemp(parent, ".tadx-workspace-stage-")
	if err != nil {
		return Record{}, err
	}
	identity, err := os.Lstat(stage)
	if err != nil {
		return Record{}, err
	}
	ownsStage := func(path string) bool {
		current, err := os.Lstat(path)
		return err == nil && os.SameFile(identity, current)
	}
	// Once a manifest exists, dispose of the stage before releasing the
	// registration lock so another process cannot adopt a failed clone.
	finish := func(cause error) error {
		path := stage
		stage = ""
		if cause == nil || path == "" || !ownsStage(path) {
			return cause
		}
		if existing, err := ReadManifest(path); !errors.Is(err, os.ErrNotExist) && existing != manifest {
			return errors.Join(cause, errors.New("clone stage contains an unexpected manifest"))
		}
		return errors.Join(cause, os.RemoveAll(path))
	}
	if err := stageClone(ctx, sourceRecord.Root, stage); err != nil {
		return Record{}, finish(err)
	}
	updated, err := m.updateWithPostSave(m.configPath, true, func(configuration config.Config) (config.Config, func() error, error) {
		if err := ctx.Err(); err != nil {
			return config.Config{}, nil, err
		}
		if err := checkDestination(); err != nil {
			return config.Config{}, nil, finish(err)
		}
		if !ownsStage(stage) {
			return config.Config{}, nil, errors.New("clone stage removed or replaced before registration")
		}
		next, err := planRegistration(configuration, newName, id, storedRoot)
		if err != nil {
			return config.Config{}, nil, err
		}
		return next, func() error {
			current, err := CanonicalRoot(storedRoot)
			if err != nil || current != resolvedRoot || !ownsStage(stage) {
				return finish(errors.New("clone destination or stage changed before registration"))
			}
			return finish(installClone(stage, resolvedRoot, manifest))
		}, nil
	})
	err = finish(err)
	installed, ok := errors.AsType[*config.InstalledError](err)
	if err != nil && !ok {
		return Record{}, err
	}
	available := installed == nil || installed.ExternalCommitConfirmed()
	return Record{Name: newName, ID: id, Root: storedRoot, Default: strings.EqualFold(updated.DefaultWorkspace, newName), Available: available, ManifestValid: available}, err
}

// registrationInstalled reports a configuration failure after the new
// registry state took effect, so workspace files must match it.
func registrationInstalled(err error) bool {
	var installed *config.InstalledError
	return errors.As(err, &installed)
}

// applyRegistration performs the name, identity, and root collision checks and
// installs one registration. It runs inside the config.Update lock so the check
// and the write are one atomic transaction against other tadx processes.
func applyRegistration(configuration config.Config, name, id, resolvedRoot string) (config.Config, error) {
	// Registration can wait for a deletion transaction after reading its
	// manifest. Reject a stale identity if that transaction removed the root.
	manifest, err := ReadManifest(resolvedRoot)
	if err != nil || manifest.Workspace.ID != id {
		return config.Config{}, errors.New("workspace manifest changed before registration")
	}
	return planRegistration(configuration, name, id, resolvedRoot)
}

// planRegistration checks registry collisions without requiring a newly created manifest.
func planRegistration(configuration config.Config, name, id, resolvedRoot string) (config.Config, error) {
	if err := checkRegistration(configuration, name, id, resolvedRoot); err != nil {
		return config.Config{}, err
	}
	if configuration.Workspaces == nil {
		configuration.Workspaces = make(map[string]config.WorkspaceRegistration)
	}
	configuration.Workspaces[name] = config.WorkspaceRegistration{ID: id, Path: resolvedRoot}
	if configuration.DefaultWorkspace == "" {
		configuration.DefaultWorkspace = name
	}
	return configuration, nil
}

func checkRegistration(configuration config.Config, name, id, resolvedRoot string) error {
	for existingName, registration := range configuration.WorkspaceRegistrations() {
		if strings.EqualFold(existingName, name) {
			if _, invalid := configuration.InvalidWorkspaces[existingName]; invalid {
				return fmt.Errorf("workspace name %q already exists as invalid registration %q; unregister it before reusing its name", name, existingName)
			}
			return fmt.Errorf("workspace name %q already exists as %q (root %q, identity %q)", name, existingName, registration.Path, registration.ID)
		}
		if id != "" && registration.ID == id {
			if _, invalid := configuration.InvalidWorkspaces[existingName]; !invalid {
				return fmt.Errorf("workspace identity %q is already registered as %q (root %q)", id, existingName, registration.Path)
			}
			return fmt.Errorf("workspace identity %q is already registered as %q", id, existingName)
		}
		existingRoot, rootErr := CanonicalRoot(registration.Path)
		if rootErr != nil {
			// The registered root is currently unresolvable (for example an
			// unavailable volume). Fall back to a lexical comparison so an
			// offline workspace cannot block registering an unrelated one, while
			// still rejecting an exact duplicate registration.
			existingRoot = registration.Path
		}
		if samePath(existingRoot, resolvedRoot) {
			if _, invalid := configuration.InvalidWorkspaces[existingName]; !invalid {
				return fmt.Errorf("workspace root %q is already registered as %q (identity %q)", resolvedRoot, existingName, registration.ID)
			}
			return fmt.Errorf("workspace root %q is already registered as %q", resolvedRoot, existingName)
		}
	}
	return nil
}

// Resolve resolves one logical name or the nearest configured default and validates its manifest.
func (m *Manager) Resolve(ctx context.Context, selector, environmentAlias string) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	configuration, err := config.Load(m.configPath)
	if err != nil {
		return Record{}, err
	}
	return m.ResolveWithConfig(ctx, configuration, selector, environmentAlias)
}

// ResolveWithConfig resolves against an immutable command configuration snapshot.
// Manifest identity and path validation remain the same as Resolve.
func (m *Manager) ResolveWithConfig(ctx context.Context, configuration config.Config, selector, environmentAlias string) (Record, error) {
	return m.resolveWithConfig(ctx, configuration, selector, environmentAlias, migrateLegacy)
}

// ResolveReadOnlyWithConfig validates local prerequisites without migrating files.
func (m *Manager) ResolveReadOnlyWithConfig(ctx context.Context, configuration config.Config, selector, environmentAlias string) (Record, error) {
	return m.resolveWithConfig(ctx, configuration, selector, environmentAlias, requireIdentity)
}

func (m *Manager) resolveWithConfig(ctx context.Context, configuration config.Config, selector, environmentAlias string, policy legacyPolicy) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	selected, err := selectWorkspace(configuration, selector, environmentAlias)
	if err != nil {
		return Record{}, err
	}
	record, err := inspectRegistration(selected, policy)
	if err != nil {
		return Record{Name: selected.Name, SelectionReason: selected.SelectionReason}, err
	}
	return record, nil
}

func selectWorkspace(configuration config.Config, selector, environmentAlias string) (Record, error) {
	reason := "explicit"
	if selector == "" {
		selector = containingWorkspace(configuration)
		reason = "containing_directory"
		if selector == "" {
			reason = "environment_default"
			soleEnvironment := len(configuration.Environments) == 1 && len(configuration.InvalidEnvironments) == 0
			if environmentAlias != "" || configuration.DefaultEnvironment != "" || soleEnvironment {
				environment, err := configuration.ResolveEnvironment(environmentAlias)
				if err != nil {
					return Record{}, err
				}
				selector = environment.DefaultWorkspace
			}
		}
		if selector == "" {
			reason = "global_default"
		}
	}
	name, registration, err := configuration.ResolveWorkspace(selector)
	if err != nil {
		if _, invalid := errors.AsType[*config.InvalidWorkspaceError](err); invalid {
			return Record{}, err
		}
		action := "Choose an existing workspace name from tadx workspace list."
		if len(configuration.Workspaces) == 0 && len(configuration.InvalidWorkspaces) == 0 {
			action = "Create a workspace first: tadx workspace create <name>."
		}
		return Record{}, recoveryError(err.Error(), action)
	}
	return Record{Name: name, ID: registration.ID, Root: registration.Path, Default: strings.EqualFold(configuration.DefaultWorkspace, name), SelectionReason: reason}, nil
}

type legacyPolicy int

const (
	requireIdentity legacyPolicy = iota
	previewLegacy
	migrateLegacy
)

// A listing keeps the registration and both health flags on failure.
// Operational callers must require a successful inspection.
func inspectRegistration(selected Record, policy legacyPolicy) (Record, error) {
	root, err := CanonicalRoot(selected.Root)
	if err != nil {
		return selected, err
	}
	// Physical access follows symlinks. Report the caller-facing path.
	reported, err := presentedRoot(selected.Root)
	if err != nil {
		return selected, err
	}
	selected.Root = reported
	manifest, err := readManifest(root, policy != requireIdentity)
	if err != nil {
		return selected, recoveryError(fmt.Sprintf("workspace %q is unavailable or has no valid tadx.yaml", selected.Name), "Restore the registered workspace root and its original tadx.yaml. If the registration is obsolete, preserve any remaining files and remove the registration with: "+commandhint.Command("workspace", "unregister", selected.Name))
	}
	if manifest.legacyData != nil {
		manifest.Workspace = ManifestWorkspace{ID: selected.ID, Name: selected.Name}
		if policy == migrateLegacy {
			if err := manifest.upgrade(root); err != nil {
				return selected, fmt.Errorf("workspace %q manifest migration: %w", selected.Name, err)
			}
		}
	}
	selected.Available = true
	selected.ManifestValid = manifest.Workspace.ID == selected.ID
	if !selected.ManifestValid {
		return selected, fmt.Errorf("workspace %q registry and manifest identities do not match", selected.Name)
	}
	return selected, nil
}

func containingWorkspace(configuration config.Config) string {
	workingDirectory, err := os.Getwd()
	if err != nil {
		return ""
	}
	workingDirectory, err = CanonicalRoot(workingDirectory)
	if err != nil {
		return ""
	}
	type candidate struct {
		name  string
		depth int
	}
	var matches []candidate
	for name, registration := range configuration.WorkspaceRegistrations() {
		root, rootErr := CanonicalRoot(registration.Path)
		if rootErr != nil || !containsPath(root, workingDirectory) {
			continue
		}
		matches = append(matches, candidate{name: name, depth: len(filepath.Clean(root))})
	}
	if len(matches) == 0 {
		return ""
	}
	slices.SortFunc(matches, func(left, right candidate) int {
		if left.depth != right.depth {
			return cmp.Compare(right.depth, left.depth)
		}
		return cmp.Compare(strings.ToLower(left.name), strings.ToLower(right.name))
	})
	return matches[0].name
}

func containsPath(root, target string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

// List returns a deterministic bounded page from the configured registry.
func (m *Manager) List(ctx context.Context, limit, offset int) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if limit <= 0 || limit > maxListLimit {
		return Page{}, fmt.Errorf("workspace list limit must be between 1 and %d", maxListLimit)
	}
	if offset < 0 {
		return Page{}, errors.New("workspace list offset must not be negative")
	}
	configuration, err := config.Load(m.configPath)
	if err != nil {
		return Page{}, err
	}
	registrations := configuration.WorkspaceRegistrations()
	names := slices.SortedFunc(maps.Keys(registrations), func(left, right string) int {
		if order := cmp.Compare(strings.ToLower(left), strings.ToLower(right)); order != 0 {
			return order
		}
		return cmp.Compare(left, right)
	})
	page := Page{Total: len(names), Limit: limit}
	if offset >= len(names) {
		return page, nil
	}
	end := min(offset+limit, len(names))
	defaultName := registryDefault(configuration)
	page.Items = make([]Record, 0, end-offset)
	for _, name := range names[offset:end] {
		registration := registrations[name]
		var record Record
		if _, invalid := configuration.InvalidWorkspaces[name]; invalid {
			record = registryRecord(configuration, name, registration, defaultName)
		} else {
			record, _ = inspectRegistration(Record{Name: name, ID: registration.ID, Root: registration.Path}, migrateLegacy)
			record.Default = defaultName != "" && defaultName == name
		}
		page.Items = append(page.Items, record)
	}
	page.Returned = len(page.Items)
	if end < len(names) {
		page.NextCursor = fmt.Sprintf("%d", end)
	}
	return page, nil
}

// Keep the original bytes only for the fresh comparison before migration.
type manifestFile struct {
	Manifest
	legacyData []byte
	mode       os.FileMode
}

func (file manifestFile) upgrade(root string) error {
	path := filepath.Join(root, config.WorkspaceConfigName)
	replacementData, err := yaml.Marshal(file.Manifest)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(root, ".tadx-manifest-migration-*.yaml")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	permissions := file.mode.Perm()
	if permissions == 0 {
		permissions = 0o600
	}
	if err := temporary.Chmod(permissions); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(replacementData); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	current, _, err := readBoundedManifest(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, file.legacyData) {
		return errors.New("workspace manifest changed during migration")
	}
	return fsreplace.Replace(temporaryPath, path)
}

func readBoundedManifest(path string) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxManifestBytes {
		return nil, 0, errors.New("workspace manifest must be a bounded regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	closeErr := file.Close()
	if err != nil {
		return nil, 0, err
	}
	if closeErr != nil {
		return nil, 0, closeErr
	}
	if len(data) > maxManifestBytes {
		return nil, 0, errors.New("workspace manifest exceeds its byte limit")
	}
	return data, info.Mode(), nil
}

// ReadManifest reads and validates one bounded workspace manifest.
func ReadManifest(root string) (Manifest, error) {
	file, err := readManifest(root, false)
	return file.Manifest, err
}

func readManifest(root string, allowLegacy bool) (manifestFile, error) {
	data, mode, err := readBoundedManifest(filepath.Join(root, config.WorkspaceConfigName))
	if err != nil {
		return manifestFile{}, err
	}
	return decodeManifest(data, mode, allowLegacy)
}

func decodeManifest(data []byte, mode os.FileMode, allowLegacy bool) (manifestFile, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var parsed struct {
		Version   int                `yaml:"version"`
		Workspace *ManifestWorkspace `yaml:"workspace"`
	}
	if err := decoder.Decode(&parsed); err != nil {
		return manifestFile{}, err
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return manifestFile{}, err
		}
		return manifestFile{}, errors.New("workspace manifest must contain a single YAML document")
	}
	if allowLegacy && parsed.Version == manifestVersion && parsed.Workspace == nil {
		// A nil pointer also represents an explicit YAML null. Only a
		// version-only document may inherit the registered identity.
		legacy := yaml.NewDecoder(bytes.NewReader(data))
		legacy.KnownFields(true)
		if err := legacy.Decode(&struct{ Version int }{}); err != nil {
			return manifestFile{}, err
		}
		return manifestFile{Manifest: Manifest{Version: manifestVersion}, legacyData: data, mode: mode}, nil
	}
	if parsed.Version != manifestVersion || parsed.Workspace == nil || parsed.Workspace.ID == "" || parsed.Workspace.Name == "" {
		return manifestFile{}, errors.New("workspace manifest identity is incomplete")
	}
	return manifestFile{Manifest: Manifest{Version: manifestVersion, Workspace: *parsed.Workspace}}, nil
}

func (m *Manager) newID() (string, error) {
	value := make([]byte, 16)
	if _, err := io.ReadFull(m.random, value); err != nil {
		return "", err
	}
	return "ws_" + hex.EncodeToString(value), nil
}

// stageClone copies the managed artifacts and initializes fresh local state.
func stageClone(ctx context.Context, sourceRoot, stage string) error {
	stagedArtifacts := filepath.Join(stage, "artifacts")
	if err := os.MkdirAll(stagedArtifacts, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(stage, ".tadx"), 0o700); err != nil {
		return err
	}
	return copyManagedTree(ctx, filepath.Join(sourceRoot, "artifacts"), stagedArtifacts)
}

func installClone(stage, destination string, manifest Manifest) error {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(stage, config.WorkspaceConfigName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if staged, err := ReadManifest(stage); err != nil || staged != manifest {
		return errors.New("workspace manifest changed before registration")
	}
	if err := fsreplace.Rename(stage, destination); err != nil {
		return fmt.Errorf("install workspace root: %w", err)
	}
	return nil
}

func validateCloneRoots(source, destination string) error {
	if samePath(source, destination) {
		return errors.New("clone source and destination roots must differ")
	}
	if containsPath(source, destination) {
		return errors.New("clone destination must not be inside the source workspace")
	}
	return nil
}

// copyManagedTree recursively copies a managed directory, rejecting symbolic
// links and any non-regular entry. It mirrors the artifact manager's copy so a
// clone carries exactly the same containment guarantees as a move. A missing
// source directory copies as an empty tree.
func copyManagedTree(ctx context.Context, source, destination string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		from := filepath.Join(source, entry.Name())
		to := filepath.Join(destination, entry.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("workspace entry %q must not be a symbolic link", entry.Name())
		}
		if info.IsDir() {
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			if err := copyManagedTree(ctx, from, to); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("workspace entry %q must be a regular file or directory", entry.Name())
		}
		if err := copyManagedFile(ctx, from, to, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func copyManagedFile(ctx context.Context, source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, &contextReader{ctx: ctx, reader: input})
	if copyErr == nil {
		copyErr = output.Sync()
	}
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

// CanonicalRoot resolves physical workspace identity, including parent aliases
// when the final path components do not exist yet.
func CanonicalRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("workspace root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	if resolved, resolveErr := resolveExistingPath(absolute); resolveErr == nil {
		return resolved, nil
	}
	current := absolute
	var missing []string
	for {
		if _, statErr := os.Lstat(current); statErr == nil {
			break
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("inspect workspace parent: %w", statErr)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("workspace root has no existing ancestor")
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
	resolved, err := resolveExistingPath(current)
	if err != nil {
		return "", fmt.Errorf("resolve workspace parent: %w", err)
	}
	for index := len(missing) - 1; index >= 0; index-- {
		resolved = filepath.Join(resolved, missing[index])
	}
	return resolved, nil
}

// presentedRoot returns the caller's root as an absolute, lexically clean path
// WITHOUT resolving symlinks. The registry stores and reports this caller-facing
// form. Every collision and containment check re-resolves the stored path through
// CanonicalRoot (see planRegistration and containingWorkspace), so storing the
// unresolved path keeps comparisons correct while keeping surprising
// symlink-expanded prefixes (for example macOS /private/var) out of output and
// error messages.
func presentedRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("workspace root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

func samePath(left, right string) bool {
	left = filepath.Clean(left)
	right = filepath.Clean(right)
	if left == right {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	if leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo) {
		return true
	}
	return false
}
