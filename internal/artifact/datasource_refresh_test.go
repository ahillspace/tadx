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
