package artifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/commitguard"
)

func TestWorkbookRefreshPreservesSaveAtAdmission(t *testing.T) {
	manager := NewWorkbookManager(nil)
	input := standaloneWorkbook(t, createMoveTestWorkspace(t, "source"))
	first, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	input.PayloadPath = PayloadFile(t, []byte("replacement"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = commitguard.WithAdmission(ctx, func(context.Context) error {
		cancel()
		return os.WriteFile(first.CanonicalPath, []byte("saved"), 0o600)
	})
	_, err = manager.Pull(ctx, input)
	assertRefreshConflict(t, first.CanonicalPath, err)
}

func TestFlowRefreshChecksDisplacedSave(t *testing.T) {
	for _, failRestore := range []bool{false, true} {
		t.Run(map[bool]string{false: "restore", true: "failed restore"}[failRestore], func(t *testing.T) {
			manager := NewFlowManager(nil)
			input := FlowPull{Workspace: createFlowWorkspace(t), Filename: "Daily.tfl", PayloadPath: PayloadFile(t, []byte("original")), Metadata: validFlowMetadata(), Lineage: LineageDocument{Direction: "both", Depth: 1}}
			first, err := manager.Pull(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			input.PayloadPath = PayloadFile(t, []byte("replacement"))
			rename := manager.operations.rename
			var backup string
			manager.operations.rename = func(from, to string) error {
				if from == first.ArtifactPath {
					backup = to
					if err := os.WriteFile(first.CanonicalPath, []byte("saved"), 0o600); err != nil {
						return err
					}
				} else if failRestore && from == backup {
					return errors.New("restore denied")
				}
				return rename(from, to)
			}
			_, err = manager.Pull(t.Context(), input)
			if failRestore {
				if err == nil || backup == "" || !strings.Contains(err.Error(), "restore denied") || !strings.Contains(err.Error(), filepath.Base(backup)) || strings.Contains(err.Error(), input.Workspace) {
					t.Fatalf("restore error = %v", err)
				}
				assertFileContent(t, filepath.Join(backup, input.Filename), "saved")
				return
			}
			assertRefreshConflict(t, first.CanonicalPath, err)
		})
	}
}

func TestLineageRefreshPreservesSaveDuringStaging(t *testing.T) {
	input := LineagePull{
		Workspace: newLineageWorkspace(t),
		Metadata:  LineageMetadata{ResourceKind: "flow", Name: "Daily", TableauID: "flow-1", SourceServerOrigin: testServer, SourceSiteLUID: testSite, SourceEnvironment: "dev"},
		Lineage:   LineageDocument{Direction: "both", Depth: 1},
	}
	first, err := NewLineageManager(nil).Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(input.Workspace, filepath.FromSlash(first.LineagePath))
	manager := NewLineageManager(func() time.Time {
		if err := os.WriteFile(path, []byte("saved"), 0o600); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	})
	_, err = manager.Pull(t.Context(), input)
	assertRefreshConflict(t, path, err)
}

func assertRefreshConflict(t *testing.T, path string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("save conflict = %v", err)
	}
	assertFileContent(t, path, "saved")
	if entries, err := os.ReadDir(filepath.Dir(filepath.Dir(path))); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected entries after rollback: %v, %v", entries, err)
	}
}

func TestWorkbookPullPreservesChangedDestinationAtAdmission(t *testing.T) {
	for _, change := range []string{"appeared", "removed", "new file"} {
		t.Run(change, func(t *testing.T) {
			manager := NewWorkbookManager(nil)
			input := WorkbookPull{Workspace: createMoveTestWorkspace(t, "source"), Filename: "Finance.twb", Metadata: moveTestMetadata(), Overwrite: true}
			plan, err := PreviewPull(t.Context(), PullPreview{Workspace: input.Workspace, Kind: "workbook", Name: input.Metadata.Name, LUID: input.Metadata.TableauID, ServerOrigin: input.Metadata.SourceServerOrigin, SiteLUID: input.Metadata.SourceSiteLUID})
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(input.Workspace, filepath.FromSlash(plan.Path))
			if change != "appeared" {
				input.PayloadPath = PayloadFile(t, []byte("original"))
				if _, err := manager.Pull(t.Context(), input); err != nil {
					t.Fatal(err)
				}
			}
			note := filepath.Join(target, "notes.txt")
			ctx := commitguard.WithAdmission(t.Context(), func(context.Context) error {
				if change == "removed" {
					return os.Rename(target, target+"-moved")
				}
				if change == "appeared" {
					if err := os.Mkdir(target, 0o700); err != nil {
						return err
					}
				}
				return os.WriteFile(note, []byte("saved"), 0o600)
			})
			input.PayloadPath = PayloadFile(t, []byte("replacement"))
			if _, err := manager.Pull(ctx, input); err == nil {
				t.Error("pull replaced a changed destination")
			}
			if change == "removed" {
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected target after move: %v", err)
				}
			} else {
				assertFileContent(t, note, "saved")
			}
		})
	}
}

func TestWorkbookRefreshRetainsFailedRestore(t *testing.T) {
	manager := NewWorkbookManager(nil)
	input := standaloneWorkbook(t, createMoveTestWorkspace(t, "source"))
	first, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	var backup string
	_, err = replaceTestDirectory(t, "", first.ArtifactPath, directoryOperations{
		rename: func(from, to string) error {
			if from != first.ArtifactPath {
				return os.Rename(from, to)
			}
			// A save lands just before displacement, then a competing copy
			// of the original generation takes the vacant destination.
			backup = to
			if err := os.WriteFile(first.CanonicalPath, []byte("saved"), 0o600); err != nil {
				return err
			}
			if err := os.Rename(from, to); err != nil {
				return err
			}
			if err := os.CopyFS(from, os.DirFS(to)); err != nil {
				return err
			}
			return os.WriteFile(first.CanonicalPath, []byte("workbook-v1"), 0o600)
		},
	})
	if err == nil || backup == "" || !strings.Contains(err.Error(), "restore previous artifact") {
		t.Fatalf("failed rollback = %v", err)
	}
	saved := filepath.Join(backup, input.Filename)
	assertFileContent(t, saved, "saved")
	input.PayloadPath = PayloadFile(t, []byte("later"))
	result, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(result.Warnings, " "), filepath.Base(backup)) {
		t.Errorf("missing backup warning: %v", result.Warnings)
	}
	assertFileContent(t, saved, "saved")
}
