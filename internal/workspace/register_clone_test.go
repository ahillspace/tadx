package workspace_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/workspace"
)

func writeWorkspaceDir(t *testing.T, root, id, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".tadx"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "version: 1\nworkspace:\n  id: " + id + "\n  name: " + name + "\n"
	if err := os.WriteFile(filepath.Join(root, "tadx.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newConfig(t *testing.T) string {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(configPath, config.Config{Version: config.CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	return configPath
}

// These fixture trees have no artifact transactions to recover.
func fixtureReconcile(_ context.Context, mutation *workspace.Mutation) error {
	return mutation.Validate()
}

func TestCloneRejectsDestinationInsideSourceBeforeCreatingFiles(t *testing.T) {
	manager := workspace.NewManager(newConfig(t), nil)
	source, err := manager.Create(t.Context(), "source", filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{"nested", "artifacts/nested", "artifacts/new-parent/nested"} {
		t.Run(relative, func(t *testing.T) {
			destination := filepath.Join(source.Root, filepath.FromSlash(relative))
			for _, clone := range []func(context.Context, workspace.CloneRequest) (workspace.Record, error){manager.PreviewClone, manager.Clone} {
				if _, err := clone(t.Context(), workspace.CloneRequest{Source: "source", Name: "nested", Root: destination, Reconcile: fixtureReconcile}); err == nil || !strings.Contains(err.Error(), "inside the source") {
					t.Fatalf("nested clone error = %v", err)
				}
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatalf("nested destination was created: %v", err)
			}
		})
	}
}

func TestCloneRejectsDestinationInsideSourceThroughParentAlias(t *testing.T) {
	base := t.TempDir()
	manager := workspace.NewManager(newConfig(t), nil)
	source, err := manager.Create(t.Context(), "source", filepath.Join(base, "source"))
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	linkWorkspaceTestDirectory(t, alias, source.Root)
	for _, clone := range []func(context.Context, workspace.CloneRequest) (workspace.Record, error){manager.PreviewClone, manager.Clone} {
		if _, err := clone(t.Context(), workspace.CloneRequest{Source: "source", Name: "nested", Root: filepath.Join(alias, "artifacts", "nested"), Reconcile: fixtureReconcile}); err == nil || !strings.Contains(err.Error(), "inside the source") {
			t.Fatalf("aliased nested clone error = %v", err)
		}
	}
	// A source registered through an aliased parent must be compared with a
	// destination using the physical spelling of that same source tree.
	parentAlias := filepath.Join(base, "parent-alias")
	linkWorkspaceTestDirectory(t, parentAlias, base)
	if _, err := manager.Create(t.Context(), "aliased-source", filepath.Join(parentAlias, "aliased-source")); err != nil {
		t.Fatal(err)
	}
	for _, clone := range []func(context.Context, workspace.CloneRequest) (workspace.Record, error){manager.PreviewClone, manager.Clone} {
		if _, err := clone(t.Context(), workspace.CloneRequest{Source: "aliased-source", Name: "nested", Root: filepath.Join(base, "aliased-source", "artifacts", "nested"), Reconcile: fixtureReconcile}); err == nil || !strings.Contains(err.Error(), "inside the source") {
			t.Fatalf("aliased source nested clone error = %v", err)
		}
	}
}

func linkWorkspaceTestDirectory(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create directory junction: %v: %s", err, output)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(link); err != nil {
		reported, _ := os.Readlink(link)
		t.Fatalf("directory alias does not resolve to its fixture: target=%q, %v", reported, err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove owned directory alias: %v", err)
		}
	})
}

func TestRegisterAdoptsExistingManifestIdentity(t *testing.T) {
	configPath := newConfig(t)
	workspaceRoot := filepath.Join(t.TempDir(), "existing")
	const manifestID = "ws_abababababababababababababababab"
	writeWorkspaceDir(t, workspaceRoot, manifestID, "adopted")

	manager := workspace.NewManager(configPath, nil)
	registered, err := manager.Register(context.Background(), "", workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	// Register must adopt the on-disk identity, never mint a fresh one.
	if registered.ID != manifestID {
		t.Fatalf("registered ID = %q, want the manifest ID %q", registered.ID, manifestID)
	}
	if registered.Name != "adopted" {
		t.Fatalf("registered name = %q", registered.Name)
	}
	resolved, err := manager.Resolve(context.Background(), "adopted", "")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ID != manifestID {
		t.Fatalf("resolved ID = %q", resolved.ID)
	}
}

func TestRegisterHonorsNameOverride(t *testing.T) {
	configPath := newConfig(t)
	workspaceRoot := filepath.Join(t.TempDir(), "existing")
	writeWorkspaceDir(t, workspaceRoot, "ws_cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd", "manifest-name")

	manager := workspace.NewManager(configPath, nil)
	registered, err := manager.Register(context.Background(), "override", workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if registered.Name != "override" {
		t.Fatalf("registered name = %q, want override", registered.Name)
	}
	resolved, err := manager.Resolve(t.Context(), "override", "")
	if err != nil || resolved.ID != registered.ID || resolved.Name != "override" {
		t.Fatalf("registered alias cannot resolve its stable workspace identity: %+v, %v", resolved, err)
	}
	manifest, err := workspace.ReadManifest(workspaceRoot)
	if err != nil || manifest.Workspace.Name != "manifest-name" {
		t.Fatalf("registration changed the shared workspace name: %+v, %v", manifest, err)
	}
	page, err := manager.List(t.Context(), 10, 0)
	if err != nil || len(page.Items) != 1 || !page.Items[0].ManifestValid {
		t.Fatalf("listed alias lost manifest validity: %+v, %v", page, err)
	}
	if _, err := manager.SetDefault(t.Context(), "override"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Clean(t.Context(), resolved.Root, "all"); err != nil {
		t.Fatalf("registered alias cannot clean its workspace: %v", err)
	}
	if _, err := manager.Delete(t.Context(), workspace.DeleteRequest{Expected: resolved}); err != nil {
		t.Fatalf("registered alias cannot delete its stable workspace identity: %v", err)
	}
}

func TestRegisterRejectsNonWorkspaceDirectory(t *testing.T) {
	configPath := newConfig(t)
	plainDir := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager := workspace.NewManager(configPath, nil)
	if _, err := manager.Register(context.Background(), "", plainDir); err == nil {
		t.Fatal("Register() adopted a directory with no tadx.yaml")
	} else if advice, ok := err.(interface{ CorrectiveAction() string }); !ok || !strings.Contains(advice.CorrectiveAction(), "workspace create") {
		t.Fatalf("error does not point at create: %v", err)
	}
}

func TestRegisterRejectsNameIdentityAndRootCollisions(t *testing.T) {
	configPath := newConfig(t)
	manager := workspace.NewManager(configPath, nil)

	firstRoot := filepath.Join(t.TempDir(), "first")
	writeWorkspaceDir(t, firstRoot, "ws_11111111111111111111111111111111", "one")
	if _, err := manager.Register(context.Background(), "one", firstRoot); err != nil {
		t.Fatal(err)
	}

	// Same logical name, different directory and identity -> name collision.
	nameClashRoot := filepath.Join(t.TempDir(), "name-clash")
	writeWorkspaceDir(t, nameClashRoot, "ws_22222222222222222222222222222222", "unused")
	if _, err := manager.Register(context.Background(), "one", nameClashRoot); err == nil {
		t.Fatal("Register() accepted a duplicate name")
	} else if !strings.Contains(err.Error(), strconv.Quote(firstRoot)) || !strings.Contains(err.Error(), "ws_11111111111111111111111111111111") {
		t.Fatalf("name collision omitted the registered identity and root: %v", err)
	}

	// Same identity as an existing registration, different name and root.
	idClashRoot := filepath.Join(t.TempDir(), "id-clash")
	writeWorkspaceDir(t, idClashRoot, "ws_11111111111111111111111111111111", "two")
	if _, err := manager.Register(context.Background(), "two", idClashRoot); err == nil {
		t.Fatal("Register() accepted a duplicate identity")
	} else if !strings.Contains(err.Error(), strconv.Quote(firstRoot)) || !strings.Contains(err.Error(), "one") {
		t.Fatalf("identity collision omitted the registered workspace and root: %v", err)
	}

	// Re-registering the exact same root under a new name -> root collision.
	if _, err := manager.Register(context.Background(), "three", firstRoot); err == nil {
		t.Fatal("Register() accepted a duplicate root")
	} else if !strings.Contains(err.Error(), strconv.Quote(firstRoot)) || !strings.Contains(err.Error(), "one") || !strings.Contains(err.Error(), "ws_11111111111111111111111111111111") {
		t.Fatalf("root collision omitted the registered workspace, root, and identity: %v", err)
	}
}

func TestCloneCopiesArtifactsUnderFreshIdentity(t *testing.T) {
	configPath := newConfig(t)
	base := t.TempDir()
	sourceRoot := filepath.Join(base, "source")

	// Deterministic identities: source create consumes the first 16 bytes, the
	// clone the next 16.
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 16)+strings.Repeat("b", 16)))
	source, err := manager.Create(context.Background(), "source", sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(source.Root, "artifacts", "workbooks", "revenue", "payload.tds")
	if err := os.MkdirAll(filepath.Dir(payload), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("managed-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	cloneRoot := filepath.Join(base, "clone")
	cloned, err := manager.Clone(context.Background(), workspace.CloneRequest{Source: "source", Name: "clone", Root: cloneRoot, Reconcile: fixtureReconcile})
	if err != nil {
		t.Fatal(err)
	}
	if cloned.ID == source.ID {
		t.Fatalf("clone reused the source identity %q", cloned.ID)
	}
	copied, err := os.ReadFile(filepath.Join(cloned.Root, "artifacts", "workbooks", "revenue", "payload.tds"))
	if err != nil || string(copied) != "managed-bytes" {
		t.Fatalf("cloned artifact = %q, err = %v", copied, err)
	}
	info, err := os.Stat(filepath.Join(cloned.Root, ".tadx"))
	if err != nil || !info.IsDir() {
		t.Fatalf("clone .tadx = %v, err = %v", info, err)
	}
	// The clone's local state starts empty; nothing machine-specific carries over.
	entries, err := os.ReadDir(filepath.Join(cloned.Root, ".tadx"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("clone .tadx entries = %#v, err = %v", entries, err)
	}
	resolved, err := manager.Resolve(context.Background(), "clone", "")
	if err != nil || resolved.ID != cloned.ID {
		t.Fatalf("resolved clone = %#v, err = %v", resolved, err)
	}
}

func TestCloneRejectsExistingDestination(t *testing.T) {
	configPath := newConfig(t)
	base := t.TempDir()
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 64)))
	if _, err := manager.Create(context.Background(), "source", filepath.Join(base, "source")); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(base, "occupied")
	if err := os.MkdirAll(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Clone(context.Background(), workspace.CloneRequest{Source: "source", Name: "clone", Root: destination, Reconcile: fixtureReconcile}); err == nil {
		t.Fatal("Clone() overwrote an existing destination")
	}
}

func TestCloneRejectsSymlinkedSourceEntry(t *testing.T) {
	configPath := newConfig(t)
	base := t.TempDir()
	manager := workspace.NewManager(configPath, strings.NewReader(strings.Repeat("a", 64)))
	source, err := manager.Create(context.Background(), "source", filepath.Join(base, "source"))
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(base, "outside-secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(source.Root, "artifacts", "link.tds")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := manager.Clone(context.Background(), workspace.CloneRequest{Source: "source", Name: "clone", Root: filepath.Join(base, "clone"), Reconcile: fixtureReconcile}); err == nil {
		t.Fatal("Clone() followed a symbolic link out of the source workspace")
	} else if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "clone")); !os.IsNotExist(err) {
		t.Fatalf("failed clone left a destination behind: %v", err)
	}
}

func TestCloneChecksRegistrationBeforeReconciliationAndAgainAtCommit(t *testing.T) {
	base := t.TempDir()
	manager := workspace.NewManager(newConfig(t), nil)
	if _, err := manager.Create(t.Context(), "source", filepath.Join(base, "source")); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "new-parent")
	request := workspace.CloneRequest{Source: "source", Name: "SOURCE", Root: filepath.Join(parent, "clone"), Reconcile: func(context.Context, *workspace.Mutation) error {
		t.Fatal("known collision reached reconciliation")
		return nil
	}}
	if _, err := manager.Clone(t.Context(), request); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("known collision: %v", err)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("known collision created destination parent: %v", err)
	}

	request.Name = "copy"
	request.Reconcile = func(ctx context.Context, _ *workspace.Mutation) error {
		_, err := manager.Create(ctx, "COPY", filepath.Join(base, "concurrent"))
		return err
	}
	if _, err := manager.Clone(t.Context(), request); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("late collision: %v", err)
	}
	if _, err := os.Stat(request.Root); !os.IsNotExist(err) {
		t.Fatalf("failed clone left its root behind: %v", err)
	}
}

func TestPreviewRegisterValidatesProposedAliasWithoutWriting(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "config.yaml")
	manager := workspace.NewManager(path, nil)
	root := filepath.Join(base, "portable")
	writeWorkspaceDir(t, root, "oops", "portable")
	for _, register := range []func(context.Context, string, string) (workspace.Record, error){manager.PreviewRegister, manager.Register} {
		if _, err := register(t.Context(), "alias", root); err == nil || !strings.Contains(err.Error(), "id") {
			t.Fatalf("malformed identity: %v", err)
		}
	}
	id := "ws_" + strings.Repeat("a", 32)
	writeWorkspaceDir(t, root, id, "portable")
	planned, err := manager.PreviewRegister(t.Context(), "alias", root)
	if err != nil || planned.Name != "alias" || planned.ID != id {
		t.Fatalf("preview = %+v, %v", planned, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("preview wrote registry: %v", err)
	}
	if _, err := manager.Register(t.Context(), "alias", root); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.PreviewRegister(t.Context(), "second", root); err == nil {
		t.Fatal("preview accepted duplicate identity")
	}
}
