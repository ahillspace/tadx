package artifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/commitguard"
)

func datasourceRefresh(t *testing.T) (*DatasourceManager, DatasourcePull, DatasourcePullResult) {
	t.Helper()
	manager := NewDatasourceManager(nil)
	input := DatasourcePull{Workspace: createDatasourceWorkspace(t), Filename: "Sales.tds", Metadata: validDatasourceMetadata("Sales", "ds-1"), PayloadPath: PayloadFile(t, []byte("original"))}
	first, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	input.PayloadPath = PayloadFile(t, []byte("refresh"))
	return manager, input, first
}

func TestDatasourceRefreshChecksDisplacedSave(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overwrite bool
	}{
		{"protect", false}, {"overwrite", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, input, first := datasourceRefresh(t)
			input.Overwrite = tc.overwrite
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = commitguard.WithAdmission(ctx, func(context.Context) error {
				cancel()
				return nil
			})
			rename := manager.operations.rename
			manager.operations.rename = func(from, to string) error {
				// Even a save after admission, immediately before displacement, must count.
				if from == first.ArtifactPath {
					if err := os.WriteFile(first.CanonicalPath, []byte("saved"), 0o600); err != nil {
						return err
					}
				}
				return rename(from, to)
			}
			result, err := manager.Pull(ctx, input)
			if !tc.overwrite {
				if err == nil || !strings.Contains(err.Error(), "dirty") {
					t.Fatalf("save conflict = %v", err)
				}
				assertFileContent(t, first.CanonicalPath, "saved")
			} else {
				if err != nil || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "dirty datasource artifact replaced") {
					t.Fatalf("overwrite warnings = %v, error = %v", result.Warnings, err)
				}
				assertFileContent(t, first.CanonicalPath, "refresh")
			}
		})
	}
}

func TestDatasourceRefreshPreservesSaveDuringParentSync(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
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
		// Write to the displaced file directly because holding an open
		// descriptor across the rename can block it on Windows.
		if backup != "" && path == filepath.Dir(first.ArtifactPath) {
			if err := os.WriteFile(filepath.Join(backup, input.Filename), []byte("saved"), 0o600); err != nil {
				return err
			}
		}
		return syncDir(path)
	}
	result, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, result.CanonicalPath, "refresh")
	assertFileContent(t, filepath.Join(backup, input.Filename), "saved")
	warnings := strings.Join(result.Warnings, " ")
	if !strings.HasSuffix(backup, datasourcePendingSuffix) || !strings.Contains(warnings, filepath.Base(backup)) || strings.Contains(warnings, input.Workspace) {
		t.Fatalf("expected a relative warning for pending backup %q, got %v", backup, result.Warnings)
	}
}

func TestDatasourceRefreshRetainsFailedRestore(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	ctx := commitguard.WithAdmission(t.Context(), func(context.Context) error {
		return os.WriteFile(first.CanonicalPath, []byte("saved"), 0o600)
	})
	rename := manager.operations.rename
	var backup string
	manager.operations.rename = func(from, to string) error {
		if from == first.ArtifactPath {
			backup = to
		}
		if from == backup && to == first.ArtifactPath {
			return errors.New("restore denied")
		}
		return rename(from, to)
	}
	_, err := manager.Pull(ctx, input)
	if err == nil || backup == "" || !strings.Contains(err.Error(), "dirty") || !strings.Contains(err.Error(), "restore denied") || !strings.Contains(err.Error(), filepath.Base(backup)) || strings.Contains(err.Error(), input.Workspace) {
		t.Fatalf("restore error = %v", err)
	}
	saved := filepath.Join(backup, input.Filename)
	assertFileContent(t, saved, "saved")
	// A competing copy must not turn a failed rollback into a committed backup.
	if err := os.CopyFS(first.ArtifactPath, os.DirFS(backup)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.CanonicalPath, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	input.PayloadPath = PayloadFile(t, []byte("later"))
	result, err := NewDatasourceManager(nil).Pull(t.Context(), input)
	if err != nil || !strings.Contains(strings.Join(result.Warnings, " "), filepath.Base(backup)) {
		t.Fatalf("recovery warnings = %v, error = %v", result.Warnings, err)
	}
	assertFileContent(t, saved, "saved")
}

func TestDatasourceRefreshRejectsChangedIdentity(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	input.Overwrite = true
	ctx := commitguard.WithAdmission(t.Context(), func(context.Context) error {
		current, err := readDatasourceMetadata(first.ArtifactPath)
		if err != nil {
			return err
		}
		current.SourceSiteLUID = "another-site"
		data, err := encodeDatasourceMetadata(current)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(first.ArtifactPath, "metadata.json"), data, 0o600)
	})
	if _, err := manager.Pull(ctx, input); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("changed identity = %v", err)
	}
	assertFileContent(t, first.CanonicalPath, "original")
}

func TestDatasourceRefreshRejectsChangedCanonicalType(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	input.Overwrite = true
	ctx := commitguard.WithAdmission(t.Context(), func(context.Context) error {
		if err := os.Remove(first.CanonicalPath); err != nil {
			return err
		}
		return os.Mkdir(first.CanonicalPath, 0o700)
	})
	if _, err := manager.Pull(ctx, input); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("changed canonical file = %v", err)
	}
	if info, err := os.Lstat(first.CanonicalPath); err != nil || !info.IsDir() {
		t.Fatalf("restored directory = %v, error = %v", info, err)
	}
}

func TestDatasourceRefreshRejectsRedirectedRoot(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	root := filepath.Dir(first.ArtifactPath)
	outside := filepath.Join(t.TempDir(), "outside")
	ctx := commitguard.WithAdmission(t.Context(), func(context.Context) error {
		if err := os.Rename(root, outside); err != nil {
			return err
		}
		if err := os.Symlink(outside, root); err != nil {
			t.Skipf("symbolic links are unavailable: %v", err)
		}
		return nil
	})
	if _, err := manager.Pull(ctx, input); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("redirected datasource root = %v", err)
	}
	assertFileContent(t, filepath.Join(outside, filepath.Base(first.ArtifactPath), input.Filename), "original")
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 2 {
		t.Fatalf("redirected root changed during cleanup: %v, error = %v", entries, err)
	}
}

// Leave the previous generation exactly where a cleanup failure would leave
// it, including the unconfirmed suffix if marking it committed also fails.
func retainedDatasourceRefresh(t *testing.T, pending bool) (string, DatasourcePullResult, string) {
	t.Helper()
	manager, input, _ := datasourceRefresh(t)
	rename := manager.operations.rename
	var backup string
	manager.operations.removeAll = func(path string) error {
		if strings.HasPrefix(filepath.Base(path), datasourceBackupPrefix) {
			backup = path
			return errors.New("backup busy")
		}
		return os.RemoveAll(path)
	}
	manager.operations.rename = func(from, to string) error {
		if from == backup {
			if pending {
				return errors.New("mark denied")
			}
			backup = to
		}
		return rename(from, to)
	}
	latest, err := manager.Pull(t.Context(), input)
	if err != nil || len(latest.Warnings) == 0 || backup == "" || strings.HasSuffix(backup, datasourcePendingSuffix) != pending {
		t.Fatalf("refresh=%#v backup=%q err=%v", latest, backup, err)
	}
	assertFileContent(t, filepath.Join(backup, input.Filename), "original")
	assertFileContent(t, latest.CanonicalPath, "refresh")
	return input.Workspace, latest, backup
}

func TestRemovedDatasourceStaysRemovedAfterRecovery(t *testing.T) {
	for _, operation := range []string{"move", "delete"} {
		t.Run(operation, func(t *testing.T) {
			workspace, latest, backup := retainedDatasourceRefresh(t, false)
			metadata := validDatasourceMetadata("Other site", "ds-1")
			metadata.SourceSiteLUID = "other-site"
			other, err := NewDatasourceManager(nil).Pull(t.Context(), DatasourcePull{
				Workspace: createDatasourceWorkspace(t), Filename: "Other.tds",
				PayloadPath: PayloadFile(t, []byte("other site")), Metadata: metadata,
			})
			if err != nil {
				t.Fatal(err)
			}
			unrelated := filepath.Join(filepath.Dir(backup), datasourceBackupPrefix+"other"+datasourcePendingSuffix)
			if err := os.Rename(other.ArtifactPath, unrelated); err != nil {
				t.Fatal(err)
			}

			selector := Selector{Kind: "datasource", LUID: "ds-1"}
			expected, err := ResolveRemovalSource(t.Context(), workspace, selector)
			if err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, filepath.Join(backup, "Sales.tds"), "original")
			destination := createMoveTestWorkspace(t, "destination")
			if operation == "move" {
				request := MoveRequest{SourceWorkspace: workspace, DestinationWorkspace: destination, Selector: selector}
				if _, err := PreviewMove(t.Context(), request); err != nil {
					t.Fatal(err)
				}
				assertFileContent(t, filepath.Join(backup, "Sales.tds"), "original")
				_, err = Move(t.Context(), request)
			} else {
				_, err = Delete(t.Context(), DeleteRequest{Workspace: workspace, Expected: expected})
			}
			if err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, filepath.Join(unrelated, "Other.tds"), "other site")
			_, err = NewDatasourceManager(nil).Pull(t.Context(), DatasourcePull{
				Workspace: workspace, Filename: "Other.tds",
				PayloadPath: PayloadFile(t, []byte("other")), Metadata: validDatasourceMetadata("Other", "ds-2"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(latest.ArtifactPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("source reappeared after %s: %v", operation, err)
			}
			if operation == "move" {
				assertFileContent(t, filepath.Join(destination, filepath.FromSlash(expected.CanonicalPath)), "refresh")
			}
		})
	}
}

func TestDatasourceRemovalPreservesUnresolvedBackup(t *testing.T) {
	for _, operation := range []string{"move", "delete"} {
		for _, failure := range []string{"pending", "cleanup"} {
			t.Run(operation+"/"+failure, func(t *testing.T) {
				workspace, latest, backup := retainedDatasourceRefresh(t, failure == "pending")
				selector := Selector{Kind: "datasource", LUID: "ds-1"}
				expected, err := Resolve(t.Context(), workspace, selector)
				if err != nil {
					t.Fatal(err)
				}
				destination := createMoveTestWorkspace(t, "destination")
				remove := func(path string) error {
					if path == backup {
						return errors.New("cleanup denied")
					}
					return os.RemoveAll(path)
				}
				if operation == "move" {
					request := MoveRequest{SourceWorkspace: workspace, DestinationWorkspace: destination, Selector: selector}
					if _, err := PreviewMove(t.Context(), request); (err != nil) != (failure == "pending") {
						t.Errorf("move preview error = %v", err)
					}
					_, err = moveWithOperations(t.Context(), request, moveOperations{removeAll: remove})
				} else {
					if _, err := ResolveRemovalSource(t.Context(), workspace, selector); (err != nil) != (failure == "pending") {
						t.Errorf("delete preview error = %v", err)
					}
					_, err = deleteWithOperations(t.Context(), DeleteRequest{Workspace: workspace, Expected: expected}, deleteOperations{removeAll: remove})
				}
				if err == nil || !strings.Contains(err.Error(), filepath.Base(backup)) {
					t.Errorf("unresolved %s backup: %v", failure, err)
				}
				assertFileContent(t, latest.CanonicalPath, "refresh")
				assertFileContent(t, filepath.Join(backup, "Sales.tds"), "original")
				if _, err := os.Stat(filepath.Join(destination, filepath.FromSlash(expected.Path))); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("destination changed: %v", err)
				}
			})
		}
	}
}

func TestDatasourceRefreshProtectsNewFileAtDisplacement(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	extra := filepath.Join(first.ArtifactPath, "notes")
	rename := manager.operations.rename
	manager.operations.rename = func(from, to string) error {
		if from == first.ArtifactPath {
			if err := os.WriteFile(extra, []byte("saved"), 0o600); err != nil {
				return err
			}
		}
		return rename(from, to)
	}
	if _, err := manager.Pull(t.Context(), input); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Errorf("save conflict = %v", err)
	}
	assertFileContent(t, extra, "saved")
	assertFileContent(t, first.CanonicalPath, "original")
}
