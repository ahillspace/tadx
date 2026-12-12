// Package config defines TADX's non-secret configuration contract.
package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/fsreplace"
	"github.com/ahillspace/tadx/internal/lock"
	"gopkg.in/yaml.v3"
)

const (
	// CurrentVersion is the only supported configuration schema version.
	CurrentVersion = 1
	// WorkspaceConfigName is the visible, versionable workspace configuration file.
	WorkspaceConfigName = "tadx.yaml"
	// AuthTypePAT is the only authentication type supported in V1.
	AuthTypePAT           = "pat"
	maxConfigBytes        = 1024 * 1024
	maxWorkspaces         = 1000
	migrationBackupSuffix = ".pre-workspace-migration-v1.bak"
)

// Config is the user-global, non-secret TADX configuration model.
type Config struct {
	// MutationsEnabled is a legacy field accepted during decoding; it never grants consent.
	MutationsEnabled          *bool                            `yaml:"mutations_enabled,omitempty" json:"mutations_enabled,omitempty"`
	SiteMutations             []SiteMutation                   `yaml:"site_mutations,omitempty" json:"site_mutations,omitempty"`
	Version                   int                              `yaml:"version" json:"version"`
	DefaultEnvironment        string                           `yaml:"default_environment,omitempty" json:"default_environment,omitempty"`
	DefaultWorkspace          string                           `yaml:"default_workspace,omitempty" json:"default_workspace,omitempty"`
	Environments              map[string]Environment           `yaml:"environments,omitempty" json:"environments,omitempty"`
	Workspaces                map[string]WorkspaceRegistration `yaml:"workspaces,omitempty" json:"workspaces,omitempty"`
	InvalidEnvironments       map[string]InvalidEntry          `yaml:"-" json:"-"`
	InvalidWorkspaces         map[string]InvalidEntry          `yaml:"-" json:"-"`
	unknownFields             map[string]*yaml.Node
	sourceInvalidEnvironments map[string]InvalidEntry
	sourceInvalidWorkspaces   map[string]InvalidEntry
	sourceDefaultEnvironment  string
	sourceDefaultWorkspace    string
	clearedCredentials        map[string]bool
}

// WorkspaceRegistration maps one logical workspace name to a stable identity
// and its machine-local root.
type WorkspaceRegistration struct {
	ID   string `yaml:"id" json:"id"`
	Path string `yaml:"path" json:"path"`
}

// Environment describes one named Tableau target without storing credentials.
type Environment struct {
	Alias               string `yaml:"-" json:"alias,omitempty"`
	URL                 string `yaml:"url" json:"url"`
	SiteContentURL      string `yaml:"site_content_url,omitempty" json:"site_content_url,omitempty"`
	Auth                Auth   `yaml:"auth" json:"auth"`
	DefaultWorkspace    string `yaml:"default_workspace,omitempty" json:"default_workspace,omitempty"`
	CacheMaxConcurrency int    `yaml:"cache_max_concurrency,omitempty" json:"cache_max_concurrency,omitempty"`
}

// Auth contains credential references, never PAT values.
type Auth struct {
	Type          string `yaml:"type" json:"type"`
	PATNameEnv    string `yaml:"pat_name_env,omitempty" json:"pat_name_env,omitempty"`
	PATSecretEnv  string `yaml:"pat_secret_env,omitempty" json:"pat_secret_env,omitempty"`
	CredentialRef string `yaml:"credential_ref,omitempty" json:"credential_ref,omitempty"`
}

// ValidationError reports deterministic configuration violations.
type ValidationError struct {
	Violations []string
}

var (
	workspaceIDPattern   = regexp.MustCompile(`^ws_[0-9a-f]{32}$`)
	credentialRefPattern = regexp.MustCompile(`^cred_[0-9a-f]{32}$`)
)

func (e *ValidationError) Error() string {
	return "invalid configuration: " + strings.Join(e.Violations, "; ")
}

// Validate checks file controls and all supplied entries for writes.
func (c Config) Validate() error {
	_, _, err := prepareWrite(c)
	return err
}

// ValidateWorkspaceName validates one user-facing logical workspace name.
func ValidateWorkspaceName(name string) error {
	if name == "" || strings.TrimSpace(name) != name {
		return errors.New("must not be empty or have surrounding whitespace")
	}
	if len(name) > 128 {
		return errors.New("must not exceed 128 bytes")
	}
	if name == "." || name == ".." || looksLikePath(name) {
		return errors.New("must be a logical name, not a path")
	}
	if strings.ContainsAny(name, `<>:"|?*`) {
		return errors.New("must not contain characters that are invalid in portable file names")
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return errors.New("must not end with a dot or space")
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if isReservedWorkspaceStem(stem) {
		return errors.New("must not use a reserved device name")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

func isReservedWorkspaceStem(stem string) bool {
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$",
		"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³":
		return true
	}
	if len(stem) == 4 && stem[3] >= '1' && stem[3] <= '9' {
		return strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")
	}
	return false
}

// ResolveWorkspace prefers an exact name and otherwise requires one case-insensitive match.
// An empty selector uses DefaultWorkspace.
func (c Config) ResolveWorkspace(selector string) (string, WorkspaceRegistration, error) {
	if selector == "" {
		selector = c.DefaultWorkspace
	}
	if selector == "" {
		return "", WorkspaceRegistration{}, errors.New("no workspace selected and no default workspace is configured")
	}
	name, registration, err := c.WorkspaceForRepair(selector)
	if err != nil {
		return "", WorkspaceRegistration{}, err
	}
	if invalid, exists := c.InvalidWorkspaces[name]; exists {
		return "", WorkspaceRegistration{}, &InvalidWorkspaceError{Name: name, Violations: invalid.Violations}
	}
	return name, registration, nil
}

func resolveWorkspaceRegistration(workspaces map[string]WorkspaceRegistration, selector string) (string, WorkspaceRegistration, bool) {
	for name, registration := range workspaces {
		if strings.EqualFold(name, selector) {
			return name, registration, true
		}
	}
	return "", WorkspaceRegistration{}, false
}

func looksLikePath(value string) bool {
	return strings.ContainsAny(value, `/\`) || filepath.IsAbs(value) || filepath.VolumeName(value) != ""
}

func canonicalWorkspaceRoot(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.New("must not be empty")
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

// ResolveEnvironment returns an exact alias match with default PAT references applied.
// An empty alias selects DefaultEnvironment.
func (c Config) ResolveEnvironment(alias string) (Environment, error) {
	if alias == "" {
		alias = c.DefaultEnvironment
		if aliases := c.EnvironmentAliases(); alias == "" && len(aliases) == 1 {
			alias = aliases[0]
		}
	}
	if alias == "" {
		return Environment{}, c.selectionError(alias)
	}
	if invalid, exists := c.InvalidEnvironments[alias]; exists {
		return Environment{}, &InvalidEnvironmentError{Alias: alias, Violations: invalid.Violations}
	}
	environment, ok := c.Environments[alias]
	if !ok {
		return Environment{}, c.selectionError(alias)
	}
	environment.Alias = alias
	if environment.Auth.Type == "" {
		environment.Auth.Type = AuthTypePAT
	}
	defaultName, defaultSecret := DefaultPATVariableNames(alias)
	if environment.Auth.PATNameEnv == "" {
		environment.Auth.PATNameEnv = defaultName
	}
	if environment.Auth.PATSecretEnv == "" {
		environment.Auth.PATSecretEnv = defaultSecret
	}
	return environment, nil
}

// Load reads and validates the non-secret user configuration.
// Load reads and validates the user configuration, applying the legacy
// workspace-defaults migration in memory. Load never writes: persisting a
// migration is exclusively Update's responsibility, performed under the
// interprocess lock, so a read on one code path cannot race a concurrent locked
// Update and clobber its write.
func Load(path string) (Config, error) {
	configuration, _, _, err := load(path)
	if err != nil {
		return configuration, &LoadError{Path: path, Cause: err}
	}
	return configuration, err
}

// load is the pure read used by both Load and Update. It returns the decoded
// configuration, the exact bytes read from disk, and whether the in-memory
// legacy migration changed anything. It performs no writes.
func load(path string) (Config, []byte, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, nil, false, fmt.Errorf("read configuration: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return Config{}, nil, false, fmt.Errorf("inspect configuration: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		file.Close()
		return Config{}, nil, false, fmt.Errorf("configuration must be a regular file no larger than %d bytes", maxConfigBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		file.Close()
		return Config{}, nil, false, fmt.Errorf("read configuration: %w", err)
	}
	if err := file.Close(); err != nil {
		return Config{}, nil, false, fmt.Errorf("close configuration: %w", err)
	}
	if len(data) > maxConfigBytes {
		return Config{}, nil, false, fmt.Errorf("configuration exceeds %d bytes", maxConfigBytes)
	}
	configuration, migrated, err := decodeConfiguration(data)
	if err != nil {
		return Config{}, nil, false, err
	}
	return configuration, data, migrated, nil
}

func preserveWorkspaceMigrationBackup(path string, original []byte) error {
	backupPath := path + migrationBackupSuffix
	backup, err := os.OpenFile(backupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if _, writeErr := backup.Write(original); writeErr != nil {
			backup.Close()
			_ = os.Remove(backupPath)
			return fmt.Errorf("write workspace migration backup: %w", writeErr)
		}
		if syncErr := backup.Sync(); syncErr != nil {
			backup.Close()
			_ = os.Remove(backupPath)
			return fmt.Errorf("sync workspace migration backup: %w", syncErr)
		}
		if closeErr := backup.Close(); closeErr != nil {
			_ = os.Remove(backupPath)
			return fmt.Errorf("close workspace migration backup: %w", closeErr)
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create workspace migration backup: %w", err)
	}
	existing, readErr := readBoundedConfigurationFile(backupPath)
	if readErr != nil {
		return fmt.Errorf("inspect existing workspace migration backup: %w", readErr)
	}
	if !bytes.Equal(existing, original) {
		return errors.New("existing workspace migration backup differs from the current legacy configuration; preserve or remove that backup after reviewing both files")
	}
	return nil
}

func readBoundedConfigurationFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		file.Close()
		return nil, fmt.Errorf("file must be a regular file no larger than %d bytes", maxConfigBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	closeErr := file.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxConfigBytes)
	}
	return data, nil
}

func migrateLegacyWorkspaceDefaults(configuration Config) (Config, bool, error) {
	type workspaceReference struct {
		label string
		value string
		set   func(string)
	}
	references := make([]workspaceReference, 0, len(configuration.Environments)+1)
	if looksLikePath(configuration.DefaultWorkspace) {
		references = append(references, workspaceReference{
			label: "default workspace",
			value: configuration.DefaultWorkspace,
			set:   func(name string) { configuration.DefaultWorkspace = name },
		})
	}
	aliases := make([]string, 0, len(configuration.Environments))
	for alias := range configuration.Environments {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		environment := configuration.Environments[alias]
		if !looksLikePath(environment.DefaultWorkspace) {
			continue
		}
		currentAlias := alias
		references = append(references, workspaceReference{
			label: fmt.Sprintf("environment %q default workspace", alias),
			value: environment.DefaultWorkspace,
			set: func(name string) {
				updated := configuration.Environments[currentAlias]
				updated.DefaultWorkspace = name
				configuration.Environments[currentAlias] = updated
			},
		})
	}
	if len(references) == 0 {
		return configuration, false, nil
	}

	if configuration.Workspaces == nil {
		configuration.Workspaces = make(map[string]WorkspaceRegistration)
	}
	type registeredRoot struct {
		ambiguous bool
		name      string
		root      string
	}
	registered := make(map[string]registeredRoot, len(configuration.Workspaces))
	ids := make(map[string]string, len(configuration.Workspaces))
	for name, registration := range configuration.Workspaces {
		root, err := canonicalWorkspaceRoot(registration.Path)
		if err != nil {
			continue
		}
		key := workspaceRootKey(root)
		_, duplicate := registered[key]
		registered[key] = registeredRoot{name: name, root: root, ambiguous: duplicate}
		ids[registration.ID] = name
	}

	for _, reference := range references {
		if !filepath.IsAbs(reference.value) {
			return Config{}, false, fmt.Errorf(
				"migrate legacy %s: path %q is not absolute; register it with workspace create, then set the default workspace to its logical name",
				reference.label,
				reference.value,
			)
		}
		root, err := canonicalWorkspaceRoot(reference.value)
		if err != nil {
			return Config{}, false, fmt.Errorf("migrate legacy %s: resolve path: %w", reference.label, err)
		}
		key := workspaceRootKey(root)
		if existing, ok := registered[key]; ok {
			if existing.ambiguous {
				return Config{}, false, fmt.Errorf("migrate legacy %s: path %q has multiple registrations", reference.label, root)
			}
			if existing.root != root {
				registeredInfo, registeredErr := os.Stat(existing.root)
				rootInfo, rootErr := os.Stat(root)
				if registeredErr != nil || rootErr != nil || !registeredInfo.IsDir() || !rootInfo.IsDir() || !os.SameFile(registeredInfo, rootInfo) {
					return Config{}, false, fmt.Errorf(
						"migrate legacy %s: path %q does not identify registered workspace %q; verify the intended directory and set the default workspace to an explicitly registered logical name",
						reference.label, root, existing.name,
					)
				}
			}
			reference.set(existing.name)
			continue
		}

		name, err := availableLegacyWorkspaceName(configuration.Workspaces, root)
		if err != nil {
			return Config{}, false, fmt.Errorf("migrate legacy %s: %w", reference.label, err)
		}
		id := legacyWorkspaceID(root)
		if previous, exists := ids[id]; exists {
			return Config{}, false, fmt.Errorf(
				"migrate legacy %s: generated workspace identity conflicts with registered workspace %q; register the path with workspace create",
				reference.label,
				previous,
			)
		}
		configuration.Workspaces[name] = WorkspaceRegistration{ID: id, Path: root}
		registered[key] = registeredRoot{name: name, root: root}
		ids[id] = name
		reference.set(name)
	}
	return configuration, true, nil
}

func availableLegacyWorkspaceName(workspaces map[string]WorkspaceRegistration, root string) (string, error) {
	name := filepath.Base(root)
	if err := ValidateWorkspaceName(name); err != nil {
		name = "workspace"
	}
	if _, _, exists := resolveWorkspaceRegistration(workspaces, name); !exists {
		return name, nil
	}
	hash := sha256.Sum256([]byte("tadx-legacy-workspace-name-v1\x00" + workspaceRootKey(root)))
	for hashBytes := 6; hashBytes <= len(hash); hashBytes++ {
		suffix := fmt.Sprintf("-%x", hash[:hashBytes])
		candidate := truncateUTF8(name, 128-len(suffix)) + suffix
		if _, _, exists := resolveWorkspaceRegistration(workspaces, candidate); !exists {
			return candidate, nil
		}
	}
	return "", errors.New("cannot derive a unique logical workspace name; register the path with workspace create")
}

func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	end := 0
	for index := range value {
		if index > limit {
			break
		}
		end = index
	}
	return value[:end]
}

func legacyWorkspaceID(root string) string {
	hash := sha256.Sum256([]byte("tadx-legacy-workspace-id-v1\x00" + workspaceRootKey(root)))
	return fmt.Sprintf("ws_%x", hash[:16])
}

func workspaceRootKey(root string) string {
	return strings.ToLower(filepath.Clean(root))
}

// Save validates and atomically replaces the non-secret user configuration.
func Save(path string, configuration Config) error {
	_, data, err := prepareWrite(configuration)
	if err != nil {
		return err
	}
	return saveBytes(path, data)
}

func saveBytes(path string, data []byte) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create configuration directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".tadx-config-*.yaml")
	if err != nil {
		return fmt.Errorf("create configuration staging file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("protect configuration staging file: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write configuration staging file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync configuration staging file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close configuration staging file: %w", err)
	}
	if err := replaceFile(temporaryPath, path); err != nil {
		return fmt.Errorf("install configuration: %w", err)
	}
	return nil
}

// replaceFile is replaceable so tests can fail the replacement after it installs.
var replaceFile = fsreplace.Replace

// InstalledError reports that the new configuration remains in effect after
// restoration of its predecessor failed. DurabilityConfirmed distinguishes a
// durable save followed by external failure from an initial durability failure.
// ExternalErr records whether the matching external commit failed.
type InstalledError struct {
	Err                 error
	ExternalErr         error
	DurabilityConfirmed bool
}

func (e *InstalledError) Error() string {
	message := "the updated configuration took effect but may not survive power loss, and the prior configuration could not be reinstalled: " + e.Err.Error()
	if e.DurabilityConfirmed {
		message = "the updated configuration remains in effect because the prior configuration could not be reinstalled: " + e.Err.Error()
	}
	if e.ExternalErr != nil {
		message += "; the external commit also failed: " + e.ExternalErr.Error()
	}
	return message
}

func (e *InstalledError) Unwrap() []error { return []error{e.Err, e.ExternalErr} }

// ConfigurationInstalled reports that the new configuration is in effect.
func (*InstalledError) ConfigurationInstalled() bool { return true }

// ExternalCommitConfirmed reports whether external state was confirmed to match
// the installed configuration. It is false when the external commit failed.
func (e *InstalledError) ExternalCommitConfirmed() bool { return e.ExternalErr == nil }

// Retryable reports that rerunning the update is not the recovery.
func (*InstalledError) Retryable() bool { return false }

// CorrectiveAction tells the caller how to proceed.
func (e *InstalledError) CorrectiveAction() string {
	if e.ExternalErr != nil {
		return "The configuration change took effect, but the matching external change failed. Repair access to the configuration directory and complete the external change by hand."
	}
	return "The configuration change took effect. Repair access to the configuration directory, then rerun the command to confirm its state."
}

// ErrNoChange lets an Update mutator report that the configuration is already
// in the desired state so Update skips the write and leaves the file untouched.
var ErrNoChange = errors.New("configuration unchanged")

const configLockSuffix = ".lock"

// lockWait bounds how long a configuration writer waits for another tadx
// process to finish its own configuration update.
var lockWait = 30 * time.Second

// LockTimeoutError reports that another tadx process held the configuration
// lock for longer than a writer waits. The configuration was not changed.
type LockTimeoutError struct{ Wait time.Duration }

func (e *LockTimeoutError) Error() string {
	return fmt.Sprintf("another tadx process held the configuration lock for more than %s; the configuration was not changed", e.Wait)
}

// Retryable reports that the same update can run after the other process finishes.
func (*LockTimeoutError) Retryable() bool { return true }

// CorrectiveAction tells the caller how to proceed.
func (*LockTimeoutError) CorrectiveAction() string {
	return "Wait for the other tadx command to finish, then retry."
}

// Update performs one serialized read-modify-write of the user configuration.
// It holds an advisory interprocess lock across the load, the mutation, and the
// atomic save so concurrent env or workspace updates in separate tadx processes
// cannot lose writes. When createIfMissing is true a missing configuration file
// is treated as an empty current-version configuration; otherwise a missing
// file is returned as an error. A mutator that returns ErrNoChange leaves the
// file untouched and Update returns the loaded configuration unchanged.
func Update(path string, createIfMissing bool, mutate func(Config) (Config, error)) (Config, error) {
	return UpdateWithRollback(path, createIfMissing, func(current Config) (Config, func() error, error) {
		next, err := mutate(current)
		return next, nil, err
	})
}

// UpdateWithRollback serializes a configuration mutation and its filesystem
// staging. The mutator can return a rollback function, including on error.
// If the mutation or save fails, rollback runs before releasing the configuration
// lock. A save that installs the new configuration but cannot sync its directory
// reinstalls the prior configuration before rollback runs; if that also fails,
// the new configuration stays in effect, rollback is skipped, and the update
// returns an *InstalledError. A successful save commits the staging and does not
// invoke rollback.
func UpdateWithRollback(path string, createIfMissing bool, mutate func(Config) (Config, func() error, error)) (result Config, resultErr error) {
	return updateTransaction(path, createIfMissing, func(current Config) (Config, func() error, func() error, error) {
		next, rollback, err := mutate(current)
		return next, rollback, nil, err
	})
}

// UpdateWithPostSave serializes a configuration mutation and an irreversible
// external commit. The callback runs after the new configuration is durable
// while the configuration lock remains held. If the callback fails, the prior
// configuration is restored before the lock is released. A save that cannot sync
// its directory reinstalls the prior configuration and skips the callback; if
// that also fails, the callback runs and the update returns an *InstalledError.
func UpdateWithPostSave(path string, createIfMissing bool, mutate func(Config) (Config, func() error, error)) (result Config, resultErr error) {
	return updateTransaction(path, createIfMissing, func(current Config) (Config, func() error, func() error, error) {
		next, postSave, err := mutate(current)
		return next, nil, postSave, err
	})
}

func updateTransaction(path string, createIfMissing bool, mutate func(Config) (Config, func() error, func() error, error)) (result Config, resultErr error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, errors.New("configuration path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Config{}, fmt.Errorf("create configuration directory: %w", err)
	}
	wait := lockWait
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	handle, err := lock.AcquireContext(ctx, path+configLockSuffix)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return Config{}, &LockTimeoutError{Wait: wait}
	}
	if err != nil {
		return Config{}, fmt.Errorf("acquire configuration lock: %w", err)
	}
	defer func() { _ = handle.Release() }()
	var rollback func() error
	committed := false
	defer func() {
		if !committed && rollback != nil {
			if err := rollback(); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("rollback configuration mutation: %w", err))
			}
		}
	}()
	current, original, migrated, err := load(path)
	existed := true
	if err != nil {
		if !(createIfMissing && errors.Is(err, os.ErrNotExist)) {
			return Config{}, err
		}
		current, original, migrated, existed = Config{Version: CurrentVersion}, nil, false, false
	}
	restore := func() error {
		if !existed {
			return os.Remove(path)
		}
		// Re-encoding the loaded model would commit migrations and expand YAML aliases.
		return saveBytes(path, original)
	}
	next, rollback, postSave, err := mutate(cloneConfig(current))
	if err != nil {
		if errors.Is(err, ErrNoChange) {
			// The mutator reports no logical change, but an in-memory legacy
			// migration may still be pending on disk. Persist it now, under the
			// lock, rather than leaving the upgrade to a future write.
			if migrated {
				if err := preserveWorkspaceMigrationBackup(path, original); err != nil {
					return Config{}, err
				}
				if err := Save(path, current); err != nil {
					return Config{}, fmt.Errorf("persist migrated workspace configuration: %w", err)
				}
			}
			committed = true
			return current, nil
		}
		return Config{}, err
	}
	if migrated {
		if err := preserveWorkspaceMigrationBackup(path, original); err != nil {
			return Config{}, err
		}
	}
	next, encoded, err := prepareWrite(next)
	if err != nil {
		return Config{}, err
	}
	if err := saveBytes(path, encoded); err != nil {
		if !isDurabilityError(err) {
			return Config{}, err
		}
		// The new configuration is in effect but not durable. Reinstall the prior
		// configuration before external state is rolled back so the two agree.
		if restoreErr := restore(); restoreErr != nil && !isDurabilityError(restoreErr) {
			// The new configuration stays in effect, so external state must match it.
			committed = true
			installed := &InstalledError{Err: errors.Join(err, fmt.Errorf("restore configuration: %w", restoreErr))}
			if postSave != nil {
				installed.ExternalErr = postSave()
			}
			return next, installed
		}
		return Config{}, fmt.Errorf("%w; the prior configuration was reinstalled", err)
	}
	if postSave != nil {
		if err := postSave(); err != nil {
			restoreErr := restore()
			if restoreErr != nil {
				restoreErr = fmt.Errorf("restore configuration after external commit failure: %w", restoreErr)
				if !isDurabilityError(restoreErr) {
					committed = true
					return next, &InstalledError{Err: restoreErr, ExternalErr: err, DurabilityConfirmed: true}
				}
				// A durability error means restoration replaced the file. The
				// previous reference is visible again, although its sync failed.
				return current, errors.Join(err, restoreErr)
			}
			return current, err
		}
	}
	committed = true
	return next, nil
}

func isDurabilityError(err error) bool {
	var durability *fsreplace.DurabilityError
	return errors.As(err, &durability)
}

func cloneConfig(configuration Config) Config {
	clone := configuration
	clone.SiteMutations = slices.Clone(configuration.SiteMutations)
	clone.Environments = maps.Clone(configuration.Environments)
	clone.Workspaces = maps.Clone(configuration.Workspaces)
	clone.InvalidEnvironments = cloneInvalidEntries(configuration.InvalidEnvironments)
	clone.InvalidWorkspaces = cloneInvalidEntries(configuration.InvalidWorkspaces)
	clone.sourceInvalidEnvironments = cloneInvalidEntries(configuration.sourceInvalidEnvironments)
	clone.sourceInvalidWorkspaces = cloneInvalidEntries(configuration.sourceInvalidWorkspaces)
	clone.unknownFields = cloneNodes(configuration.unknownFields)
	clone.clearedCredentials = maps.Clone(configuration.clearedCredentials)
	return clone
}

// DefaultPATVariableNames returns the conventional PAT variable references for an alias.
func DefaultPATVariableNames(alias string) (name string, secret string) {
	normalized := normalizeAlias(alias)
	prefix := "TADX_" + normalized + "_PAT_"
	return prefix + "NAME", prefix + "SECRET"
}

func normalizeAlias(alias string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(alias) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ParseServerURL validates a Tableau server URL without exposing rejected input.
func ParseServerURL(value string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, errors.New("must be a valid absolute URL")
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return nil, errors.New("scheme must be https")
	}
	if parsed.Hostname() == "" {
		return nil, errors.New("host must not be empty")
	}
	if parsed.User != nil {
		return nil, errors.New("must not contain credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("must not contain a query or fragment")
	}
	return parsed, nil
}

// UserConfigPath returns the standard user-global TADX configuration path.
func UserConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user configuration directory: %w", err)
	}
	return UserConfigPathFrom(dir), nil
}

// UserConfigPathFrom builds the TADX configuration path from a platform config directory.
func UserConfigPathFrom(userConfigDir string) string {
	return filepath.Join(userConfigDir, "tadx", "config.yaml")
}
