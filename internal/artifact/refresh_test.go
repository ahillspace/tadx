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
	"github.com/ahillspace/tadx/internal/errs"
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

func TestWorkbookRemovalAfterRefresh(t *testing.T) {
	for _, operation := range []string{"move", "delete"} {
		for _, state := range []string{"committed", "pending", "cleanup denied"} {
			t.Run(operation+"/"+state, func(t *testing.T) {
				workspace := createMoveTestWorkspace(t, "source")
				manager := NewWorkbookManager(nil)
				input := standaloneWorkbook(t, workspace)
				first, err := manager.Pull(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				next := standaloneWorkbook(t, createMoveTestWorkspace(t, "stage"))
				next.PayloadPath = PayloadFile(t, []byte("refresh"))
				staged, err := manager.Pull(t.Context(), next)
				if err != nil {
					t.Fatal(err)
				}
				var backup string
				warnings, err := replaceTestDirectory(t, staged.ArtifactPath, first.ArtifactPath, directoryOperations{
					removeAll: func(path string) error {
						backup = path
						return errors.New("busy")
					},
					rename: func(from, to string) error {
						if from == backup {
							if state == "pending" {
								return errors.New("mark denied")
							}
							backup = to
						}
						return os.Rename(from, to)
					},
				})
				if err != nil || len(warnings) == 0 || backup == "" {
					t.Fatalf("refresh warnings = %v, error = %v", warnings, err)
				}
				selector := Selector{Kind: "workbook", LUID: input.Metadata.TableauID}
				expected, err := Resolve(t.Context(), workspace, selector)
				if err != nil {
					t.Fatal(err)
				}
				destination := createMoveTestWorkspace(t, "destination")
				request := MoveRequest{SourceWorkspace: workspace, DestinationWorkspace: destination, Selector: selector}
				if operation == "move" {
					_, err = PreviewMove(t.Context(), request)
				} else {
					_, err = ResolveRemovalSource(t.Context(), workspace, selector)
				}
				if (err != nil) != (state == "pending") {
					t.Errorf("preview error = %v", err)
				}
				saved := filepath.Join(backup, input.Filename)
				assertFileContent(t, saved, "workbook-v1")
				remove := func(path string) error {
					if path == backup && state == "cleanup denied" {
						return errors.New("cleanup denied")
					}
					return os.RemoveAll(path)
				}
				if operation == "move" {
					_, err = moveWithOperations(t.Context(), request, moveOperations{removeAll: remove})
				} else {
					_, err = deleteWithOperations(t.Context(), DeleteRequest{Workspace: workspace, Expected: expected}, deleteOperations{removeAll: remove})
				}
				if state != "committed" {
					if err == nil || !strings.Contains(err.Error(), filepath.Base(backup)) {
						t.Errorf("unresolved backup error = %v", err)
					}
					assertFileContent(t, saved, "workbook-v1")
					assertFileContent(t, first.CanonicalPath, "refresh")
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				other := standaloneWorkbook(t, workspace)
				other.Metadata.TableauID = "wb-2"
				if _, err := manager.Pull(t.Context(), other); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(first.ArtifactPath); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("source reappeared after %s: %v", operation, err)
				}
				if operation == "move" {
					assertFileContent(t, filepath.Join(destination, filepath.FromSlash(expected.CanonicalPath)), "refresh")
				}
			})
		}
	}
}

func TestFlowRefreshPreservesSaveDuringParentSync(t *testing.T) {
	manager := NewFlowManager(nil)
	input := FlowPull{Workspace: createFlowWorkspace(t), Filename: "Daily.tfl", PayloadPath: PayloadFile(t, []byte("original")), Metadata: validFlowMetadata(), Lineage: LineageDocument{Direction: "both", Depth: 1}}
	first, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	var backup string
	rename := manager.operations.rename
	manager.operations.rename = func(from, to string) error {
		if from == first.ArtifactPath {
			backup = to
		}
		return rename(from, to)
	}
	syncDir := manager.operations.syncDir
	manager.operations.syncDir = func(path string) error {
		// Model a save through an existing descriptor without holding one
		// across the rename, which would block it on Windows.
		if backup != "" && path == filepath.Dir(first.ArtifactPath) {
			if err := os.WriteFile(filepath.Join(backup, input.Filename), []byte("saved by editor"), 0o600); err != nil {
				return err
			}
		}
		return syncDir(path)
	}
	input.PayloadPath = PayloadFile(t, []byte("replacement"))
	result, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, result.CanonicalPath, "replacement")
	if !strings.HasSuffix(backup, workbookPendingSuffix) {
		t.Fatalf("expected a pending backup, got %q", backup)
	}
	assertFileContent(t, filepath.Join(backup, input.Filename), "saved by editor")
	warnings := strings.Join(result.Warnings, " ")
	if !strings.Contains(warnings, filepath.Base(backup)) || strings.Contains(warnings, input.Workspace) {
		t.Fatalf("expected a relative backup warning, got %v", result.Warnings)
	}
}

func TestRefreshReportsInstalledArtifactOnParentSyncFailure(t *testing.T) {
	t.Run("datasource", func(t *testing.T) {
		manager, input, first := datasourceRefresh(t)
		checkRefreshSyncFailure(t, &manager.operations, first.CanonicalPath, first.WorkspaceRelativePath, datasourceBackupPrefix, func() error {
			_, err := manager.Pull(t.Context(), input)
			return err
		})
	})
	t.Run("flow", func(t *testing.T) {
		manager := NewFlowManager(nil)
		input := FlowPull{Workspace: createFlowWorkspace(t), Filename: "Daily.tfl", PayloadPath: PayloadFile(t, []byte("original")), Metadata: validFlowMetadata(), Lineage: LineageDocument{Direction: "both", Depth: 1}}
		first, err := manager.Pull(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		input.PayloadPath = PayloadFile(t, []byte("refresh"))
		checkRefreshSyncFailure(t, &manager.operations, first.CanonicalPath, first.WorkspaceRelativePath, backupPrefix, func() error {
			_, err := manager.Pull(t.Context(), input)
			return err
		})
	})
}

func checkRefreshSyncFailure(t *testing.T, operations *directoryOperations, payload, relative, prefix string, refresh func() error) {
	t.Helper()
	root := filepath.Dir(filepath.Dir(payload))
	syncDir := operations.syncDir
	failure := errors.New("parent sync failed")
	operations.syncDir = func(path string) error {
		if path == root {
			return &os.PathError{Op: "sync", Path: path, Err: failure}
		}
		return syncDir(path)
	}
	err := refresh()
	if !errors.Is(err, failure) {
		t.Fatalf("refresh error = %v", err)
	}
	assertFileContent(t, payload, "refresh")
	backups, globErr := filepath.Glob(filepath.Join(root, prefix+"*"))
	if globErr != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, error = %v", backups, globErr)
	}
	assertFileContent(t, filepath.Join(backups[0], filepath.Base(payload)), "original")
	backup := filepath.ToSlash(filepath.Join(filepath.Dir(relative), filepath.Base(backups[0])))
	report := errs.Structure(&errs.Error{Kind: errs.KindOperation, Summary: "Pull failed.", Cause: err}).Error
	if report.Phase != errs.PhasePersistence || report.Outcome != errs.OutcomeConfirmed || report.Retryable == nil || *report.Retryable || report.CorrectiveAction == "" ||
		!strings.Contains(report.UpstreamCause, relative) || !strings.Contains(report.UpstreamCause, backup) || strings.Contains(report.UpstreamCause, root) || !strings.Contains(report.UpstreamCause, "durability") {
		t.Fatalf("refresh failure = %+v", report)
	}
}
