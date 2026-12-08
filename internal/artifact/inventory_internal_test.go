package artifact

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func TestInvalidArtifactDiagnosticPrecedence(t *testing.T) {
	for _, test := range []struct {
		message string
		reason  string
		warning string
	}{
		{"metadata and canonical payload", "metadata_invalid", "Artifact metadata failed validation."},
		{"canonical payload and lineage", "canonical_payload_invalid", "Artifact canonical payload failed validation."},
		{"lineage and symbolic link", "lineage_invalid", "Artifact lineage sidecar failed validation."},
		{"symbolic link escapes", "containment_invalid", "Artifact containment failed validation."},
		{"other invalid structure", "structure_invalid", "Managed artifact structure failed validation."},
	} {
		t.Run(test.reason, func(t *testing.T) {
			err := errors.New(test.message)
			reason, warning := invalidArtifactDiagnostic(err)
			if got := reason; got != test.reason {
				t.Fatalf("reason = %q, want %q", got, test.reason)
			}
			if got := warning; got != test.warning {
				t.Fatalf("warning = %q, want %q", got, test.warning)
			}
		})
	}
}

func TestInventoryFailsExplicitlyWhenBoundedScanCannotReachAllArtifacts(t *testing.T) {
	root := createMoveTestWorkspace(t, "bounded-inventory")
	for _, name := range []string{"first", "second"} {
		if err := os.MkdirAll(filepath.Join(root, "artifacts", "workbook", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inventoryWithScanLimit(context.Background(), root, InventoryOptions{Limit: 1}, 1); err == nil {
		t.Fatal("Inventory() presented an unusable continuation after reaching the scan limit")
	}
}

func TestArtifactOperationsRejectLinkedManagedParents(t *testing.T) {
	for _, layout := range []struct{ kind, parent string }{
		{"workbook", "artifacts"},
		{"workbook", "artifacts/workbook"},
		{"lineage", "artifacts"},
		{"lineage", "artifacts/lineage"},
		{"lineage", "artifacts/lineage/flow"},
	} {
		for _, operation := range []string{"inventory", "resolve path", "resolve identity", "delete", "move source preview", "move source"} {
			t.Run(layout.kind+"/"+layout.parent+"/"+operation, func(t *testing.T) {
				outside := createMoveTestWorkspace(t, "outside")
				var relative string
				if layout.kind == "workbook" {
					pulled, err := NewWorkbookManager(time.Now).Pull(t.Context(), WorkbookPull{Workspace: outside, Filename: "Finance.twb", PayloadPath: PayloadFile(t, []byte("owned payload")), Metadata: moveTestMetadata()})
					if err != nil {
						t.Fatal(err)
					}
					canonical, err := workspacecore.CanonicalRoot(outside)
					if err != nil {
						t.Fatal(err)
					}
					relative, err = filepath.Rel(canonical, pulled.ArtifactPath)
					if err != nil {
						t.Fatal(err)
					}
					relative = filepath.ToSlash(relative)
				} else {
					relative = pullSampleLineage(t, outside).Path
				}
				expected, err := Resolve(t.Context(), outside, Selector{Path: relative})
				if err != nil {
					t.Fatal(err)
				}
				workspace := createMoveTestWorkspace(t, "workspace")
				link := filepath.Join(workspace, filepath.FromSlash(layout.parent))
				if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				linkArtifactTestDirectory(t, link, filepath.Join(outside, filepath.FromSlash(layout.parent)))
				reported := false
				switch operation {
				case "inventory":
					var page InventoryPage
					page, err = Inventory(t.Context(), workspace, InventoryOptions{Limit: 20})
					// A link below artifacts/lineage is a stray resource-kind
					// entry: it is reported, and nothing behind it is scanned.
					if layout.parent == "artifacts/lineage/flow" {
						if err != nil || page.Clean != 0 || page.Invalid != 1 || page.Items[0].Path != layout.parent || page.Items[0].Reason != "entry_invalid" {
							t.Fatalf("inventory of linked resource kind = %#v, %v", page, err)
						}
						reported = true
					}
				case "resolve path":
					_, err = Resolve(t.Context(), workspace, Selector{Path: relative})
				case "resolve identity":
					_, err = Resolve(t.Context(), workspace, Selector{Kind: expected.Kind, LUID: expected.LUID})
				case "delete":
					_, err = Delete(t.Context(), DeleteRequest{Workspace: workspace, Expected: expected})
				case "move source preview", "move source":
					request := MoveRequest{SourceWorkspace: workspace, DestinationWorkspace: createMoveTestWorkspace(t, "destination"), Selector: Selector{Path: relative}}
					if operation == "move source preview" {
						_, err = PreviewMove(t.Context(), request)
					} else {
						_, err = Move(t.Context(), request)
					}
				}
				if err == nil && !reported {
					t.Errorf("%s accepted linked managed parent", operation)
				}
				if _, err := os.Stat(filepath.Join(outside, filepath.FromSlash(expected.CanonicalPath))); err != nil {
					t.Fatalf("outside artifact changed: %v", err)
				}
			})
		}
	}
}

func TestMoveRejectsLinkedDestinationParentsBeforeStaging(t *testing.T) {
	for _, parent := range []string{"artifacts", "artifacts/workbook"} {
		for _, preview := range []bool{true, false} {
			t.Run(parent+"/"+map[bool]string{true: "preview", false: "apply"}[preview], func(t *testing.T) {
				source := createMoveTestWorkspace(t, "source")
				pulled, err := NewWorkbookManager(time.Now).Pull(t.Context(), WorkbookPull{Workspace: source, Filename: "Finance.twb", PayloadPath: PayloadFile(t, []byte("owned payload")), Metadata: moveTestMetadata()})
				if err != nil {
					t.Fatal(err)
				}
				destination := createMoveTestWorkspace(t, "destination")
				outside := t.TempDir()
				link := filepath.Join(destination, filepath.FromSlash(parent))
				if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				linkArtifactTestDirectory(t, link, outside)
				request := MoveRequest{SourceWorkspace: source, DestinationWorkspace: destination, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
				if preview {
					_, err = PreviewMove(t.Context(), request)
				} else {
					_, err = Move(t.Context(), request)
				}
				if err == nil {
					t.Error("move accepted linked destination parent")
				}
				if _, err := os.Stat(pulled.CanonicalPath); err != nil {
					t.Fatalf("source artifact changed: %v", err)
				}
				entries, err := os.ReadDir(outside)
				if err != nil || len(entries) != 0 {
					t.Fatalf("outside destination changed: %v, %v", entries, err)
				}
			})
		}
	}
}

func TestManagedArtifactsAllowWorkspaceAncestorAliases(t *testing.T) {
	container := t.TempDir()
	root := filepath.Join(container, "workspace")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tadx.yaml"), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWorkbookManager(time.Now).Pull(t.Context(), WorkbookPull{Workspace: root, Filename: "Finance.twb", PayloadPath: PayloadFile(t, []byte("owned payload")), Metadata: moveTestMetadata()}); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	linkArtifactTestDirectory(t, alias, container)
	selected := filepath.Join(alias, "workspace")
	page, err := Inventory(t.Context(), selected, InventoryOptions{Limit: 20})
	if err != nil || page.Clean != 1 {
		t.Fatalf("ancestor alias rejected: %#v, %v", page, err)
	}
	if _, err := Resolve(t.Context(), selected, Selector{Kind: "workbook", LUID: "wb-1"}); err != nil {
		t.Fatal(err)
	}
}

func linkArtifactTestDirectory(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			t.Fatalf("create directory junction: %v: %s", err, output)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove owned directory link: %v", err)
		}
	})
}

func TestInventoryReportsStrayLineageResourceKindEntries(t *testing.T) {
	for _, stray := range []string{"symlink", "file", "directory"} {
		t.Run(stray, func(t *testing.T) {
			workspace := createMoveTestWorkspace(t, "workspace")
			pullSampleLineage(t, workspace)
			if _, err := NewWorkbookManager(time.Now).Pull(t.Context(), WorkbookPull{Workspace: workspace, Filename: "Finance.twb", PayloadPath: PayloadFile(t, []byte("owned payload")), Metadata: moveTestMetadata()}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(workspace, "artifacts", "lineage", "stray")
			if stray == "symlink" {
				linkArtifactTestDirectory(t, path, t.TempDir())
			} else if stray == "directory" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte("local notes"), 0o600); err != nil {
				t.Fatal(err)
			}
			page, err := Inventory(t.Context(), workspace, InventoryOptions{Limit: 20})
			if err != nil {
				t.Fatalf("Inventory() failed on a stray lineage entry: %v", err)
			}
			if page.Clean != 2 || page.Invalid != 1 {
				t.Fatalf("Inventory() counts clean=%d invalid=%d, want clean=2 invalid=1", page.Clean, page.Invalid)
			}
			var found bool
			for _, item := range page.Items {
				if item.Path == "artifacts/lineage/stray" {
					found = item.Kind == "lineage" && item.State == StateInvalid && item.Reason == "entry_invalid"
				}
			}
			if !found {
				t.Fatalf("Inventory() did not report the stray lineage entry as entry_invalid: %#v", page.Items)
			}
		})
	}
}

func TestInventoryIgnoresHiddenEntries(t *testing.T) {
	for _, parent := range []string{"artifacts/datasource", "artifacts/lineage", "artifacts/lineage/flow"} {
		for _, hidden := range []struct {
			name      string
			directory bool
		}{{".DS_Store", false}, {"._Finance", false}, {".hidden", true}} {
			t.Run(parent+"/"+hidden.name, func(t *testing.T) {
				workspace := createMoveTestWorkspace(t, "workspace")
				pullSampleLineage(t, workspace)
				path := filepath.Join(workspace, filepath.FromSlash(parent), hidden.name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if hidden.directory {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				page, err := Inventory(t.Context(), workspace, InventoryOptions{Limit: 20})
				if err != nil {
					t.Fatal(err)
				}
				if page.Clean != 1 || page.Invalid != 0 || len(page.Items) != 1 || len(page.Warnings) != 0 {
					t.Fatalf("Inventory() with hidden entry %s = %#v, want only the lineage artifact", path, page)
				}
			})
		}
	}
}

func TestResolveRejectsHiddenArtifactPaths(t *testing.T) {
	workspace := createMoveTestWorkspace(t, "workspace")
	pulled, err := NewWorkbookManager(time.Now).Pull(t.Context(), WorkbookPull{Workspace: workspace, Filename: "Finance.twb", PayloadPath: PayloadFile(t, []byte("owned payload")), Metadata: moveTestMetadata()})
	if err != nil {
		t.Fatal(err)
	}
	lineage := pullSampleLineage(t, workspace)
	canonical, err := workspacecore.CanonicalRoot(workspace)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{pulled.ArtifactPath, filepath.Join(canonical, filepath.FromSlash(lineage.Path))} {
		relative := func(path string) string {
			t.Helper()
			rel, err := filepath.Rel(canonical, path)
			if err != nil {
				t.Fatal(err)
			}
			return filepath.ToSlash(rel)
		}
		for _, name := range []string{".tadx-stage-copy", ".hidden-copy"} {
			hidden := filepath.Join(filepath.Dir(source), name)
			if err := os.CopyFS(hidden, os.DirFS(source)); err != nil {
				t.Fatal(err)
			}
			if item, err := Resolve(t.Context(), workspace, Selector{Path: relative(hidden)}); err == nil {
				t.Fatalf("Resolve(%s) = %#v, want hidden entries outside the artifact namespace", relative(hidden), item)
			}
		}
		if _, err := Resolve(t.Context(), workspace, Selector{Path: relative(source)}); err != nil {
			t.Fatalf("Resolve(%s) beside hidden copies: %v", relative(source), err)
		}
	}
}
