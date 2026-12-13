package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/workspace"
)

func TestManagerCreatesAndResolvesNamedWorkspace(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 16)))
	workspaceRoot := filepath.Join(root, "workspaces", "development")

	created, err := manager.Create(context.Background(), "Development", workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "Development" || created.ID != "ws_61616161616161616161616161616161" {
		t.Fatalf("created = %#v", created)
	}
	for _, relative := range []string{"tadx.yaml", "artifacts", ".tadx"} {
		if _, err := os.Stat(filepath.Join(workspaceRoot, relative)); err != nil {
			t.Fatalf("created entry %q: %v", relative, err)
		}
	}
	resolved, err := manager.Resolve(context.Background(), "development", "")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Name != "Development" || resolved.ID != created.ID || resolved.Root != created.Root {
		t.Fatalf("resolved = %#v", resolved)
	}
}

func TestSetDefaultRequiresAvailableRegisteredWorkspace(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 16)+strings.Repeat("b", 16)))
	if _, err := manager.Create(context.Background(), "first", filepath.Join(directory, "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(context.Background(), "second", filepath.Join(directory, "second")); err != nil {
		t.Fatal(err)
	}
	record, err := manager.SetDefault(context.Background(), "SECOND")
	if err != nil {
		t.Fatal(err)
	}
	if record.Name != "second" || !record.Default {
		t.Fatalf("record = %#v", record)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DefaultWorkspace != "second" {
		t.Fatalf("default workspace = %q", loaded.DefaultWorkspace)
	}
	if err := os.Remove(filepath.Join(directory, "first", config.WorkspaceConfigName)); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SetDefault(context.Background(), "first"); err == nil {
		t.Fatal("SetDefault accepted an unavailable workspace")
	}
}

func TestUnregisterPreservesFilesAfterDefaultsAreReassigned(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, nil)
	if _, err := manager.Create(context.Background(), "other", filepath.Join(directory, "other")); err != nil {
		t.Fatal(err)
	}
	record, err := manager.Create(context.Background(), "development", filepath.Join(directory, "development"))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Environments = map[string]config.Environment{"dev": {URL: "https://example.test", Auth: config.Auth{Type: config.AuthTypePAT}, DefaultWorkspace: "other"}}
	if err := config.Save(configPath, loaded); err != nil {
		t.Fatal(err)
	}
	removed, err := manager.Unregister(context.Background(), "DEVELOPMENT", nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed.ID != record.ID {
		t.Fatalf("removed = %#v", removed)
	}
	if _, err := os.Stat(filepath.Join(record.Root, config.WorkspaceConfigName)); err != nil {
		t.Fatalf("workspace files were removed: %v", err)
	}
	loaded, err = config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Workspaces) != 1 || loaded.DefaultWorkspace != "other" || loaded.Environments["dev"].DefaultWorkspace != "other" {
		t.Fatalf("configuration = %#v", loaded)
	}
}

func TestRemovalRejectsDefaultReferences(t *testing.T) {
	for _, operation := range []string{"unregister", "delete"} {
		for _, scope := range []string{"global", "environment"} {
			t.Run(operation+"/"+scope, func(t *testing.T) {
				directory := t.TempDir()
				configPath := filepath.Join(directory, "config.yaml")
				manager := workspace.NewManager(configPath, nil)
				record, err := manager.Create(context.Background(), "target", filepath.Join(directory, "target"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := manager.Create(context.Background(), "other", filepath.Join(directory, "other")); err != nil {
					t.Fatal(err)
				}
				if scope == "environment" {
					_, err = config.Update(configPath, false, func(c config.Config) (config.Config, error) {
						c.DefaultWorkspace = ""
						c.Environments = map[string]config.Environment{"dev": {URL: "https://example.test", Auth: config.Auth{Type: config.AuthTypePAT}, DefaultWorkspace: "TARGET"}}
						return c, nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				before, err := os.ReadFile(configPath)
				if err != nil {
					t.Fatal(err)
				}
				if operation == "delete" {
					_, err = manager.Delete(context.Background(), workspace.DeleteRequest{Expected: record})
				} else {
					_, err = manager.Unregister(context.Background(), "TARGET", nil)
				}
				if err == nil || !strings.Contains(err.Error(), "default") {
					t.Fatalf("removal error = %v", err)
				}
				after, err := os.ReadFile(configPath)
				if err != nil {
					t.Fatal(err)
				}
				if string(before) != string(after) {
					t.Fatal("default guard changed configuration")
				}
				if _, err := os.Stat(filepath.Join(record.Root, config.WorkspaceConfigName)); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestDeleteRechecksNestedRegistrationUnderConfigurationLock(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "config.yaml")
	manager := workspace.NewManager(configPath, nil)
	if _, err := manager.Create(context.Background(), "other", filepath.Join(directory, "other")); err != nil {
		t.Fatal(err)
	}
	parent, err := manager.Create(context.Background(), "parent", filepath.Join(directory, "parent"))
	if err != nil {
		t.Fatal(err)
	}
	child, err := workspace.NewManager(filepath.Join(directory, "child-config.yaml"), nil).Create(context.Background(), "child", filepath.Join(parent.Root, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	deleted := make(chan error, 1)
	_, err = config.Update(configPath, false, func(c config.Config) (config.Config, error) {
		go func() {
			close(started)
			_, deleteErr := manager.Delete(context.Background(), workspace.DeleteRequest{Expected: parent})
			deleted <- deleteErr
		}()
		<-started
		// Keep the configuration locked while deletion reaches its final check.
		// The old implementation stages the root before waiting for this lock.
		timer := time.NewTimer(200 * time.Millisecond)
		defer timer.Stop()
		<-timer.C
		c.Workspaces[child.Name] = config.WorkspaceRegistration{ID: child.ID, Path: child.Root}
		return c, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err == nil || !strings.Contains(err.Error(), "contains registered workspace") {
		t.Fatalf("Delete error = %v", err)
	}
	if _, err := manager.Resolve(context.Background(), "child", ""); err != nil {
		t.Fatalf("nested workspace lost: %v", err)
	}
}

func TestDeleteRejectsNestedRegistrationAndRemovesExactRoot(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 16)+strings.Repeat("b", 16)))
	parent, err := manager.Create(context.Background(), "parent", filepath.Join(directory, "parent"))
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(context.Background(), "child", filepath.Join(parent.Root, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Delete(context.Background(), workspace.DeleteRequest{Expected: parent}); err == nil || !strings.Contains(err.Error(), "contains registered workspace") {
		t.Fatalf("Delete(parent) error = %v", err)
	}
	if _, err := manager.Delete(context.Background(), workspace.DeleteRequest{Expected: child}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(child.Root); !os.IsNotExist(err) {
		t.Fatalf("child root still exists: %v", err)
	}
	if _, err := os.Stat(parent.Root); err != nil {
		t.Fatalf("parent root changed: %v", err)
	}
}

func TestManagerRejectsCaseOnlyNameAndCanonicalRootCollisions(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, nil)
	firstRoot := filepath.Join(root, "first")
	if _, err := manager.Create(context.Background(), "Development", firstRoot); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "new-parent")
	if _, err := manager.Create(t.Context(), "development", filepath.Join(parent, "second")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected case-only name collision, got %v", err)
	}
	if _, err := os.Lstat(parent); !os.IsNotExist(err) {
		t.Fatalf("rejected creation left a parent directory: %v", err)
	}
	_, err := manager.Create(t.Context(), "other", firstRoot)
	var recovery *workspace.RecoveryError
	if !errors.As(err, &recovery) || !strings.Contains(recovery.CorrectiveAction(), "workspace register Development") {
		t.Fatalf("expected managed root recovery, got %v", err)
	}
}

func TestManagerRejectsMissingRegisteredRootThroughParentAlias(t *testing.T) {
	base := t.TempDir()
	manager := workspace.NewManager(filepath.Join(base, "config.yaml"), nil)
	parent := filepath.Join(base, "parent")
	if _, err := manager.Create(t.Context(), "first", filepath.Join(parent, "workspace")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(parent, filepath.Join(base, "offline")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	linkWorkspaceTestDirectory(t, alias, base)
	_, err := manager.Create(t.Context(), "other", filepath.Join(alias, "parent", "workspace"))
	if err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("expected registered root collision, got %v", err)
	}
	if _, err := os.Lstat(parent); !os.IsNotExist(err) {
		t.Fatalf("rejected creation restored a missing parent: %v", err)
	}
}

func TestManagerDoesNotResolveUnregisteredManifest(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	workspaceRoot := filepath.Join(root, "unregistered")
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "tadx.yaml"), []byte("version: 1\nworkspace:\n  id: ws_11111111111111111111111111111111\n  name: unregistered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, nil)
	if _, err := manager.Resolve(context.Background(), "unregistered", ""); err == nil {
		t.Fatal("Resolve() accepted an unregistered manifest")
	}
}

func TestManagerResolvePrefersContainingRegisteredWorkspace(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("e", 16)+strings.Repeat("f", 16)))
	defaultRoot := filepath.Join(root, "default")
	containingRoot := filepath.Join(root, "containing")
	if _, err := manager.Create(context.Background(), "default", defaultRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(context.Background(), "containing", containingRoot); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(containingRoot, "nested", "directory")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(inside); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })

	resolved, err := manager.Resolve(context.Background(), "", "default")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Name != "containing" {
		t.Fatalf("Resolve() name = %q, want containing", resolved.Name)
	}
}

func TestManagerCreateInitializesMissingUserConfiguration(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config", "config.yaml")
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("c", 16)))
	created, err := manager.Create(context.Background(), "development", filepath.Join(root, "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "development" {
		t.Fatalf("created = %#v", created)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != config.CurrentVersion || loaded.DefaultWorkspace != "development" {
		t.Fatalf("initialized config = %#v", loaded)
	}
}

func TestManagerCreateInitializesAnExistingEmptyRoot(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	workspaceRoot := filepath.Join(root, "existing-empty")
	if err := os.Mkdir(workspaceRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := workspace.NewManager(configPath, nil).Create(context.Background(), "development", workspaceRoot)
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	entries, readErr := os.ReadDir(workspaceRoot)
	if readErr != nil || len(entries) != 3 {
		t.Fatalf("existing root not initialized: entries=%v error=%v", entries, readErr)
	}
}

func TestManagerCreateDoesNotReplaceMalformedUserConfiguration(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	malformed := []byte("version: [invalid\n")
	if err := os.WriteFile(configPath, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("d", 16)))
	if _, err := manager.Create(context.Background(), "development", filepath.Join(root, "workspace")); err == nil {
		t.Fatal("Create() replaced malformed configuration")
	}
	current, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(current) != string(malformed) {
		t.Fatalf("malformed configuration changed to %q", current)
	}
}

func TestManagerListUpgradesLegacyWorkspaceManifest(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	workspaceRoot := filepath.Join(root, "workspaces", "dev")
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspaceRoot, ".tadx"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, config.WorkspaceConfigName), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyConfig := `version: 1
default_workspace: "` + filepath.ToSlash(workspaceRoot) + `"
`
	if err := os.WriteFile(configPath, []byte(legacyConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	page, err := workspace.NewManager(configPath, nil).List(context.Background(), 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != "dev" || !page.Items[0].Available || !page.Items[0].ManifestValid {
		t.Fatalf("workspace page = %#v", page)
	}
	manifest, err := workspace.ReadManifest(workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Workspace.Name != "dev" || manifest.Workspace.ID != page.Items[0].ID {
		t.Fatalf("upgraded manifest = %#v", manifest)
	}
}

func TestManagerDoesNotReplaceNonLegacyMalformedManifest(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	workspaceRoot := filepath.Join(root, "workspaces", "dev")
	if err := os.MkdirAll(workspaceRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(workspaceRoot, config.WorkspaceConfigName)
	malformed := []byte("version: 1\nunknown: preserve\n")
	if err := os.WriteFile(manifestPath, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyConfig := `version: 1
default_workspace: "` + filepath.ToSlash(workspaceRoot) + `"
`
	if err := os.WriteFile(configPath, []byte(legacyConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	page, err := workspace.NewManager(configPath, nil).List(context.Background(), 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ManifestValid {
		t.Fatalf("workspace page = %#v", page)
	}
	current, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(current) != string(malformed) {
		t.Fatalf("malformed manifest changed to %q", current)
	}
}
