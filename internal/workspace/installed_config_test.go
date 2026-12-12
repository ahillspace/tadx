package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/fsreplace"
)

// installedUpdates makes every configuration update take effect and then report
// that it could not be made durable or restored, as config does after a failed
// directory sync followed by a failed restore.
func installedUpdates(m *Manager) {
	m.update = func(ctx context.Context, path string, createIfMissing bool, mutate func(config.Config) (config.Config, error)) (config.Config, error) {
		next, err := config.UpdateContext(ctx, path, createIfMissing, mutate)
		if err != nil {
			return next, err
		}
		return next, &config.InstalledError{Err: errors.New("sync failed")}
	}
	m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		next, err := config.UpdateWithPostSave(path, create, mutate)
		if err != nil {
			return next, err
		}
		return next, &config.InstalledError{Err: errors.New("sync failed")}
	}
	m.updateWithRollback = func(path string, createIfMissing bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		next, err := config.UpdateWithRollback(path, createIfMissing, func(current config.Config) (config.Config, func() error, error) {
			next, _, err := mutate(current)
			return next, nil, err
		})
		if err != nil {
			return next, err
		}
		return next, &config.InstalledError{Err: errors.New("sync failed")}
	}
}

// restoredUpdates reports a durability failure after the prior configuration
// was reinstalled, so nothing was registered.
func restoredUpdates(m *Manager) {
	restored := errors.Join(&fsreplace.DurabilityError{Dir: "config", Err: errors.New("sync failed")}, errors.New("the prior configuration was reinstalled"))
	m.updateWithRollback = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		return config.UpdateWithRollback(path, create, func(current config.Config) (config.Config, func() error, error) {
			next, rollback, err := mutate(current)
			return next, rollback, errors.Join(err, restored)
		})
	}
	m.updateWithPostSave = func(string, bool, func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		return config.Config{}, restored
	}
}

func installedTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	return NewManager(configPath, nil), configPath
}

func assertInstalled(t *testing.T, err error) {
	t.Helper()
	var installed *config.InstalledError
	if !errors.As(err, &installed) {
		t.Fatalf("error = %v, want the installed-configuration failure", err)
	}
}

func assertResolvesToManifest(t *testing.T, m *Manager, name string, record Record) {
	t.Helper()
	m.update, m.updateWithRollback = nil, nil
	resolved, err := m.Resolve(context.Background(), name, "")
	if err != nil || resolved.ID != record.ID || !resolved.ManifestValid {
		t.Fatalf("installed registration resolved to %+v, %v; want preserved workspace %+v", resolved, err, record)
	}
}

func TestCreateKeepsWorkspaceWhenRegistrationStaysInstalled(t *testing.T) {
	m, _ := installedTestManager(t)
	installedUpdates(m)
	root := filepath.Join(t.TempDir(), "created")

	record, err := m.Create(context.Background(), "created", root)
	assertInstalled(t, err)
	if record.ID == "" || record.Name != "created" {
		t.Fatalf("record = %+v, want the installed identity", record)
	}
	assertResolvesToManifest(t, m, "created", record)
}

func TestCreateRemovesWorkspaceWhenPriorConfigurationWasRestored(t *testing.T) {
	m, _ := installedTestManager(t)
	restoredUpdates(m)
	root := filepath.Join(t.TempDir(), "created")

	if _, err := m.Create(context.Background(), "created", root); err == nil {
		t.Fatal("Create() error = nil")
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created root after restored configuration: %v, want removed", err)
	}
}

func cloneSource(t *testing.T, m *Manager) (string, []byte) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source")
	if _, err := m.Create(context.Background(), "source", source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "artifacts", "kept.txt"), []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(source, config.WorkspaceConfigName))
	if err != nil {
		t.Fatal(err)
	}
	return source, manifest
}

func assertSourceUnchanged(t *testing.T, source string, manifest []byte) {
	t.Helper()
	current, err := os.ReadFile(filepath.Join(source, config.WorkspaceConfigName))
	if err != nil || string(current) != string(manifest) {
		t.Fatalf("source manifest changed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(source, "artifacts", "kept.txt")); err != nil || string(data) != "source" {
		t.Fatalf("source artifact changed: %q, %v", data, err)
	}
}

func TestCloneKeepsDestinationWhenRegistrationStaysInstalled(t *testing.T) {
	m, _ := installedTestManager(t)
	source, manifest := cloneSource(t, m)
	installedUpdates(m)
	destination := filepath.Join(t.TempDir(), "copy")

	record, err := m.Clone(context.Background(), CloneRequest{Source: "source", Name: "copy", Root: destination, Reconcile: fixtureInternalReconcile})
	assertInstalled(t, err)
	if record.ID == "" || record.Name != "copy" {
		t.Fatalf("record = %+v, want the installed identity", record)
	}
	assertResolvesToManifest(t, m, "copy", record)
	assertSourceUnchanged(t, source, manifest)
}

func TestCloneRemovesDestinationWhenPriorConfigurationWasRestored(t *testing.T) {
	m, _ := installedTestManager(t)
	source, manifest := cloneSource(t, m)
	restoredUpdates(m)
	destination := filepath.Join(t.TempDir(), "copy")

	if _, err := m.Clone(context.Background(), CloneRequest{Source: "source", Name: "copy", Root: destination, Reconcile: fixtureInternalReconcile}); err == nil {
		t.Fatal("Clone() error = nil")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clone destination after restored configuration: %v, want removed", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(destination)); err != nil || len(entries) != 0 {
		t.Fatalf("failed clone left staged files: %v, %v", entries, err)
	}
	assertSourceUnchanged(t, source, manifest)
}

func TestDeleteFinishesWhenUnregistrationStaysInstalled(t *testing.T) {
	m, _ := installedTestManager(t)
	root := filepath.Join(t.TempDir(), "doomed")
	created, err := m.Create(context.Background(), "doomed", root)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := m.Resolve(context.Background(), "doomed", "")
	if err != nil {
		t.Fatal(err)
	}
	installedUpdates(m)

	canonical, err := CanonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Delete(context.Background(), DeleteRequest{Expected: resolved})
	assertInstalled(t, err)
	entries, readErr := os.ReadDir(filepath.Dir(root))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(lifecycleLockPath(canonical)) {
		t.Fatalf("unexpected files remain after installed unregistration: %v", entries)
	}
	m.update, m.updateWithRollback = nil, nil
	if _, err := m.Resolve(context.Background(), "doomed", ""); err == nil {
		t.Fatalf("workspace %s is still registered", created.ID)
	}
}

func TestWorkspaceNotExposedBeforeRegistrationLock(t *testing.T) {
	for _, operation := range []string{"create", "clone"} {
		t.Run(operation, func(t *testing.T) {
			m, path := installedTestManager(t)
			cloneSource(t, m)
			root := filepath.Join(t.TempDir(), "copy")
			other := NewManager(path, nil)
			file := filepath.Join(root, "notes")
			beforeLock := func() {
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := other.Register(t.Context(), "adopted", root); err == nil {
					t.Error("workspace exposed for adoption before registration")
				}
			}
			m.updateWithRollback = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
				beforeLock()
				return config.UpdateWithRollback(path, create, mutate)
			}
			m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
				beforeLock()
				next, err := config.UpdateWithPostSave(path, create, func(current config.Config) (config.Config, func() error, error) {
					next, commit, err := mutate(current)
					if err == nil {
						t.Error("planned a registration despite an occupied destination")
					}
					return next, commit, err
				})
				// A waiting Register can now acquire the lock, even though
				// Clone has not yet returned to its caller.
				entries, readErr := os.ReadDir(filepath.Dir(root))
				if readErr != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(root) {
					t.Errorf("failed clone left a stage after unlocking: %v, %v", entries, readErr)
				}
				return next, err
			}
			var err error
			if operation == "clone" {
				_, err = m.Clone(t.Context(), CloneRequest{Source: "source", Name: "copy", Root: root, Reconcile: fixtureInternalReconcile})
			} else {
				_, err = m.Create(t.Context(), "copy", root)
			}
			if err == nil {
				t.Fatal("accepted occupied destination")
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
				t.Errorf("concurrent work lost: %q, %v", data, err)
			}
			cfg, err := config.Load(path)
			if err != nil || len(cfg.Workspaces) != 1 {
				t.Fatalf("unexpected registrations: %v, %v", cfg.Workspaces, err)
			}
		})
	}
}

func cloneStagePath(t *testing.T, parent string) string {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 {
		t.Fatalf("staged clone = %v, %v", entries, err)
	}
	return filepath.Join(parent, entries[0].Name())
}

func TestCloneStageCannotBeRegisteredBeforeCommit(t *testing.T) {
	m, path := installedTestManager(t)
	cloneSource(t, m)
	parent := t.TempDir()
	m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		stage := cloneStagePath(t, parent)
		if _, err := NewManager(path, nil).Register(t.Context(), "adopted", stage); err == nil {
			t.Error("registered a temporary clone")
		}
		return config.UpdateWithPostSave(path, create, mutate)
	}
	record, err := m.Clone(t.Context(), CloneRequest{Source: "source", Name: "copy", Root: filepath.Join(parent, "copy"), Reconcile: fixtureInternalReconcile})
	if err != nil {
		t.Fatal(err)
	}
	assertResolvesToManifest(t, NewManager(path, nil), "copy", record)
}

func TestClonePreservesReplacementWorkspace(t *testing.T) {
	m, path := installedTestManager(t)
	cloneSource(t, m)
	parent := t.TempDir()
	other := NewManager(path, nil)
	var replacement Record
	m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		stage := cloneStagePath(t, parent)
		if err := os.Rename(stage, filepath.Join(parent, "moved")); err != nil {
			t.Fatal(err)
		}
		var err error
		replacement, err = other.Create(t.Context(), "other", stage)
		if err != nil {
			t.Fatal(err)
		}
		return config.UpdateWithPostSave(path, create, mutate)
	}
	if _, err := m.Clone(t.Context(), CloneRequest{Source: "source", Name: "copy", Root: filepath.Join(parent, "copy"), Reconcile: fixtureInternalReconcile}); err == nil {
		t.Fatal("cloned a replacement workspace")
	}
	assertResolvesToManifest(t, other, "other", replacement)
}

func TestClonePreservesStageOnManifestConflict(t *testing.T) {
	m, _ := installedTestManager(t)
	_, manifest := cloneSource(t, m)
	parent := t.TempDir()
	var stage string
	m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		stage = cloneStagePath(t, parent)
		if err := os.WriteFile(filepath.Join(stage, config.WorkspaceConfigName), manifest, 0o600); err != nil {
			t.Fatal(err)
		}
		return config.UpdateWithPostSave(path, create, mutate)
	}
	_, err := m.Clone(t.Context(), CloneRequest{Source: "source", Name: "copy", Root: filepath.Join(parent, "copy"), Reconcile: fixtureInternalReconcile})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected manifest conflict, got %v", err)
	}
	assertSourceUnchanged(t, stage, manifest)
}

func TestRegistryChangesKeepInstalledIdentity(t *testing.T) {
	m, path := installedTestManager(t)
	other, _ := installedTestManager(t)
	ctx := t.Context()
	if _, err := m.Create(ctx, "first", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	source, err := other.Create(ctx, "second", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	installedUpdates(m)
	registered, err := m.Register(ctx, "", source.Root)
	assertInstalled(t, err)
	if registered.ID != source.ID || registered.Name != source.Name || registered.Default {
		t.Errorf("installed registration = %+v, want second workspace", registered)
	}
	selected, err := m.SetDefault(ctx, source.Name)
	assertInstalled(t, err)
	if selected.ID != source.ID || !selected.Default {
		t.Errorf("installed default = %+v, want second workspace", selected)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.DefaultWorkspace != source.Name || cfg.Workspaces[source.Name].ID != source.ID {
		t.Fatalf("installed default = %q, error = %v", cfg.DefaultWorkspace, err)
	}
}
