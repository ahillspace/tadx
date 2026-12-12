package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/lock"
)

func TestListMigratesOnlyReturnedRegistrations(t *testing.T) {
	m, _ := installedTestManager(t)
	if _, err := m.Create(t.Context(), "alpha", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	beta, err := m.Create(t.Context(), "Beta", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(beta.Root, config.WorkspaceConfigName)
	legacy := []byte("version: 1\n")
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	page, err := m.List(t.Context(), 1, 0)
	if err != nil || page.Total != 2 || page.Returned != 1 || page.NextCursor != "1" || page.Items[0].Name != "alpha" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, legacy) {
		t.Fatalf("off-page manifest = %q, %v", got, err)
	}
	page, err = m.List(t.Context(), 1, 1)
	if err != nil || page.Returned != 1 || page.NextCursor != "" || !page.Items[0].ManifestValid {
		t.Fatalf("second page = %+v, %v", page, err)
	}
	if got, err := ReadManifest(beta.Root); err != nil || got.Workspace.ID != beta.ID {
		t.Fatalf("migrated manifest = %+v, %v", got, err)
	}
}

func TestListCaseCollisionsKeepOnlyExactDefault(t *testing.T) {
	m, path := installedTestManager(t)
	for _, name := range []string{"alpha", "beta"} {
		if _, err := m.Create(t.Context(), name, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("beta:"), []byte("Alpha:"), 1)
	for _, selector := range []string{"alpha", "ALPHA"} {
		if err := os.WriteFile(path, bytes.Replace(data, []byte("default_workspace: alpha"), []byte("default_workspace: "+selector), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		for offset, name := range []string{"Alpha", "alpha"} {
			page, err := m.List(t.Context(), 1, offset)
			if err != nil || page.Returned != 1 {
				t.Fatalf("page = %+v, %v", page, err)
			}
			item := page.Items[0]
			if item.Name != name || item.Default != (selector == name) || item.Status != "invalid" || item.ID != "" || item.Root != "" {
				t.Fatalf("default %q page %d = %+v", selector, offset, item)
			}
		}
	}
}

func TestSetDefaultRechecksManifestAfterLockWait(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			m, path := installedTestManager(t)
			for _, key := range []string{"first", "second"} {
				if _, err := m.Create(t.Context(), key, t.TempDir()); err != nil {
					t.Fatal(err)
				}
			}
			m.update = func(ctx context.Context, path string, create bool, mutate func(config.Config) (config.Config, error)) (config.Config, error) {
				return config.UpdateContext(ctx, path, create, func(cfg config.Config) (config.Config, error) {
					if err := os.Remove(filepath.Join(cfg.Workspaces[name].Path, config.WorkspaceConfigName)); err != nil {
						t.Fatal(err)
					}
					return mutate(cfg)
				})
			}
			if _, err := m.SetDefault(t.Context(), strings.ToUpper(name)); err == nil || !strings.Contains(err.Error(), "unavailable") {
				t.Fatalf("set unavailable default = %v", err)
			}
			if cfg, err := config.Load(path); err != nil || cfg.DefaultWorkspace != "first" {
				t.Fatalf("default = %q, %v", cfg.DefaultWorkspace, err)
			}
		})
	}
}

func TestPreviewSetDefaultProjectsOnlyLegacyManifest(t *testing.T) {
	m, path := installedTestManager(t)
	dev, err := m.Create(t.Context(), "dev", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dev.Root, config.WorkspaceConfigName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"unknown: extra\n", "workspace: {}\n", "workspace: null\n", "workspace:\n", "---\nbroken: [", "---\nversion: 1\n", ""} {
		data := []byte("version: 1\n" + suffix)
		if err := os.WriteFile(manifest, data, 0o600); err != nil {
			t.Fatal(err)
		}
		preview, err := m.PreviewSetDefault(t.Context(), "DEV")
		if (err == nil) != (suffix == "") {
			t.Errorf("preview %q = %+v, %v", suffix, preview, err)
		}
		if got, err := os.ReadFile(manifest); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("preview changed manifest to %q, %v", got, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
			t.Fatalf("preview changed configuration, %v", err)
		}
		if suffix != "" {
			page, err := m.List(t.Context(), 1, 0)
			if err != nil || len(page.Items) != 1 || page.Items[0].ManifestValid {
				t.Errorf("list %q = %+v, %v", suffix, page, err)
			}
			if got, err := os.ReadFile(manifest); err != nil || !bytes.Equal(got, data) {
				t.Errorf("list changed manifest %q to %q, %v", suffix, got, err)
			}
		} else {
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.ResolveReadOnlyWithConfig(t.Context(), cfg, "dev", ""); err == nil {
				t.Fatal("ordinary read-only resolution accepted a legacy manifest")
			}
			if _, err := m.ResolveForDeletion(t.Context(), cfg, "dev", true); err == nil {
				t.Fatal("deletion preview accepted a legacy manifest")
			}
			if got, err := os.ReadFile(manifest); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("deletion preview changed manifest to %q, %v", got, err)
			}
			result, err := m.SetDefault(t.Context(), "DEV")
			if err != nil || result.ID != dev.ID || preview.ID != result.ID {
				t.Fatalf("preview %+v, result %+v, %v", preview, result, err)
			}
		}
	}
}

func TestRegisterRequiresSingleManifestDocument(t *testing.T) {
	const first = "version: 1\nworkspace: {id: ws_11111111111111111111111111111111, name: portable}\n"
	for _, suffix := range []string{"---\n" + strings.Replace(first, "1111", "2222", 1), "---\nbroken: [", "\n# trailing comment\n"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, config.WorkspaceConfigName), []byte(first+suffix), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		m := NewManager(path, nil)
		_, previewErr := m.PreviewRegister(t.Context(), "alias", root)
		_, registerErr := m.Register(t.Context(), "alias", root)
		if strings.HasPrefix(suffix, "---") {
			if previewErr == nil || registerErr == nil {
				t.Fatalf("trailing document %q: preview %v, register %v", suffix, previewErr, registerErr)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("registry created: %v", err)
			}
		} else if previewErr != nil || registerErr != nil {
			t.Fatalf("trailing comment: preview %v, register %v", previewErr, registerErr)
		}
	}
}

func TestSetDefaultRejectsReplacedRegistration(t *testing.T) {
	m, _ := installedTestManager(t)
	if _, err := m.Create(t.Context(), "dev", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	m.update = func(ctx context.Context, path string, create bool, mutate func(config.Config) (config.Config, error)) (config.Config, error) {
		return config.UpdateContext(ctx, path, create, func(cfg config.Config) (config.Config, error) {
			registration := cfg.Workspaces["dev"]
			registration.ID = "ws_33333333333333333333333333333333"
			cfg.Workspaces["dev"] = registration
			return mutate(cfg)
		})
	}
	if _, err := m.SetDefault(t.Context(), "DEV"); err == nil || !strings.Contains(err.Error(), "registration changed") {
		t.Fatalf("changed registration = %v", err)
	}
}

func TestMissingWorkspaceAdviceSupportsPositionalSelectors(t *testing.T) {
	m, _ := installedTestManager(t)
	if _, err := m.Create(t.Context(), "dev", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	_, cloneErr := m.Clone(t.Context(), CloneRequest{Source: "missing", Name: "copy", Root: filepath.Join(t.TempDir(), "copy"), Reconcile: fixtureInternalReconcile})
	_, previewErr := m.PreviewSetDefault(t.Context(), "missing")
	_, setErr := m.SetDefault(t.Context(), "missing")
	for _, err := range []error{cloneErr, previewErr, setErr} {
		recovery, ok := errors.AsType[*RecoveryError](err)
		if !ok || !strings.Contains(recovery.CorrectiveAction(), "tadx workspace list") || strings.Contains(recovery.CorrectiveAction(), "--workspace") {
			t.Fatalf("recovery = %#v", err)
		}
	}
}

func TestLegacyUpgradeRefusesToOverwriteChangedManifest(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, config.WorkspaceConfigName)
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := readManifest(root, true)
	if err != nil {
		t.Fatal(err)
	}
	file.Workspace = ManifestWorkspace{ID: "ws_11111111111111111111111111111111", Name: "dev"}
	changed := []byte("version: 1\n# changed since inspection\n")
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := file.upgrade(root); err == nil || !strings.Contains(err.Error(), "changed during migration") {
		t.Fatalf("upgrade = %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, changed) {
		t.Fatalf("changed manifest = %q, %v", got, err)
	}
}

func TestRegistryCancellationDuringLockWait(t *testing.T) {
	for _, operation := range []string{"register", "set-default", "unregister"} {
		t.Run(operation, func(t *testing.T) {
			m, path := installedTestManager(t)
			if _, err := m.Create(t.Context(), "first", t.TempDir()); err != nil {
				t.Fatal(err)
			}
			second, err := m.Create(t.Context(), "second", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if operation == "register" {
				if _, err := m.Unregister(t.Context(), "second", nil); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			holder, err := lock.Acquire(path + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				// Virtual time advances only once the operation blocks on the lock.
				time.AfterFunc(time.Millisecond, cancel)
				switch operation {
				case "register":
					_, err = m.Register(ctx, "second", second.Root)
				case "set-default":
					_, err = m.SetDefault(ctx, "second")
				case "unregister":
					_, err = m.Unregister(ctx, "second", nil)
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("expected cancellation while lock held, got %v", err)
				}
			})
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
				t.Errorf("configuration changed after cancellation, read error %v", err)
			}
		})
	}
}

func TestRegistryCancellationAfterMutationStarts(t *testing.T) {
	m, path := installedTestManager(t)
	if _, err := m.Create(t.Context(), "first", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.update = func(ctx context.Context, path string, create bool, mutate func(config.Config) (config.Config, error)) (config.Config, error) {
		return config.UpdateContext(ctx, path, create, func(cfg config.Config) (config.Config, error) {
			cancel()
			return mutate(cfg)
		})
	}
	if _, err := m.Unregister(ctx, "first", nil); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("mutation did not trigger cancellation")
	}
	if cfg, err := config.Load(path); err != nil || len(cfg.Workspaces) != 0 {
		t.Fatalf("registration after mutation = %v, %v", cfg.Workspaces, err)
	}
}

func TestCloneCancellationBeforeMutation(t *testing.T) {
	m, path := installedTestManager(t)
	if _, err := m.Create(t.Context(), "first", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.updateWithPostSave = func(path string, create bool, mutate func(config.Config) (config.Config, func() error, error)) (config.Config, error) {
		return config.UpdateWithPostSave(path, create, func(cfg config.Config) (config.Config, func() error, error) {
			cancel()
			return mutate(cfg)
		})
	}
	parent := t.TempDir()
	_, err = m.Clone(ctx, CloneRequest{Source: "first", Name: "copy", Root: filepath.Join(parent, "copy"), Reconcile: fixtureInternalReconcile})
	if entries, readErr := os.ReadDir(parent); readErr != nil || len(entries) != 0 {
		t.Errorf("clone left files %v, %v", entries, readErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected cancellation, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
		t.Errorf("configuration changed after cancellation, read error %v", err)
	}
}

func TestUnregisterCaseCollisionPreservesExactDefaults(t *testing.T) {
	m, path := installedTestManager(t)
	for _, name := range []string{"alpha", "beta"} {
		if _, err := m.Create(t.Context(), name, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ global, environment string }{
		{"Alpha", "alpha"}, {"ALPHA", "alpha"}, {"alpha", "Alpha"}, {"alpha", "ALPHA"}, {"alpha", "alpha"},
	} {
		cfg.DefaultWorkspace = tc.global
		cfg.Environments = map[string]config.Environment{
			"dev": {URL: "https://example.test", Auth: config.Auth{Type: config.AuthTypePAT}, DefaultWorkspace: tc.environment},
		}
		if err := config.Save(path, cfg); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Replace(data, []byte("beta:"), []byte("Alpha:"), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		initial, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		wantBlocked := tc.global != "alpha" || tc.environment != "alpha"
		item, entry, previewErr := PrepareUnregister(t.Context(), initial, "Alpha", true)
		removed, removeErr := m.Unregister(t.Context(), "Alpha", &entry)
		if (previewErr != nil) != wantBlocked || (removeErr != nil) != wantBlocked || item.Default != (tc.global == "Alpha") || removed.Default {
			t.Errorf("%+v preview = %+v, %v, removal = %+v, %v", tc, item, previewErr, removed, removeErr)
		}
		saved, err := config.Load(path)
		if err != nil || saved.DefaultWorkspace != tc.global || saved.Environments["dev"].DefaultWorkspace != tc.environment {
			t.Fatalf("%+v defaults changed or load failed: %v", tc, err)
		}
		remaining := saved.WorkspaceRegistrations()
		_, kept := remaining["alpha"]
		if _, exists := remaining["Alpha"]; !kept || exists != wantBlocked {
			t.Errorf("%+v registrations = %v", tc, saved.WorkspaceNames())
		}
	}
}
