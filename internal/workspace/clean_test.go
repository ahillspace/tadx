package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func TestPreviewCleanMeasuresFixedClassesWithoutRemovingThem(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"tmp", "staging", "cache", "logs"} {
		path := filepath.Join(root, ".tadx", name, "entry")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := workspacecore.PreviewClean(t.Context(), workspacecore.Record{Root: root}, "all")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".tadx/cache", ".tadx/logs", ".tadx/staging", ".tadx/tmp"}
	if result.EntriesRemoved != 8 || result.BytesRemoved != 4 || !slices.Equal(result.Removed, want) {
		t.Fatalf("preview = %#v, want paths %q", result, want)
	}
	for _, name := range []string{"tmp", "staging", "cache", "logs"} {
		if _, err := os.Stat(filepath.Join(root, ".tadx", name, "entry")); err != nil {
			t.Fatalf("preview changed %s: %v", name, err)
		}
	}
}

func TestCleanDisposableStatePreservesManagedArtifactsAndManifest(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"tadx.yaml":                  "version: 1\n",
		"artifacts/workbook/wb/data": "managed",
		".tadx/tmp/request/body":     "1234",
		".tadx/staging/pending":      "12",
		".tadx/cache/cache":          "cache",
		".tadx/logs/debug.log":       "log",
	} {
		absolute := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := workspacecore.Clean(context.Background(), workspacecore.Record{Root: root}, "temporary")
	if err != nil {
		t.Fatal(err)
	}
	if result.EntriesRemoved != 5 || result.BytesRemoved != 6 || len(result.Removed) != 2 {
		t.Fatalf("result = %#v", result)
	}
	for _, path := range []string{"tadx.yaml", "artifacts/workbook/wb/data", ".tadx/cache/cache", ".tadx/logs/debug.log"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); err != nil {
			t.Fatalf("preserved path %s: %v", path, err)
		}
	}
	for _, path := range []string{".tadx/tmp", ".tadx/staging"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); !os.IsNotExist(err) {
			t.Fatalf("disposable path %s remains: %v", path, err)
		}
	}
}

func TestCleanRejectsSymlinkedControlDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation can require Windows developer mode")
	}
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".tadx")); err != nil {
		t.Fatal(err)
	}
	if _, err := workspacecore.Clean(context.Background(), workspacecore.Record{Root: root}, "all"); err == nil {
		t.Fatal("expected symlink boundary rejection")
	}
}

func TestCleanRejectsUnknownClass(t *testing.T) {
	if _, err := workspacecore.Clean(context.Background(), workspacecore.Record{Root: t.TempDir()}, "artifacts"); err == nil {
		t.Fatal("expected unknown class rejection")
	}
}

func TestCleanPreservesFileAtDisposableDirectoryPath(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, ".tadx", "cache")
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, run := range []func(context.Context, workspacecore.Record, string) (workspacecore.CleanResult, error){
		workspacecore.PreviewClean, workspacecore.Clean,
	} {
		result, err := run(t.Context(), workspacecore.Record{Root: root}, "cache")
		if err != nil {
			t.Fatal(err)
		}
		if result.EntriesRemoved != 0 || result.BytesRemoved != 0 || len(result.Removed) != 0 {
			t.Errorf("unmanaged file counted as disposable: %#v", result)
		}
		if data, err := os.ReadFile(cache); err != nil || string(data) != "keep" {
			t.Fatalf("cache file = %q, error = %v", data, err)
		}
	}
}

type cleanCheckpointContext struct {
	context.Context
	checkpoint func()
}

func (c cleanCheckpointContext) Err() error {
	c.checkpoint()
	return c.Context.Err()
}

func TestCleanStopsWhenManifestChangesDuringMeasurement(t *testing.T) {
	root := t.TempDir()
	const id = "ws_11111111111111111111111111111111"
	writeWorkspaceDir(t, root, id, "selected")
	for _, child := range []string{"tmp", "staging", "cache"} {
		dir := filepath.Join(root, ".tadx", child)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// After tmp disappears the loop checks cancellation before staging,
	// then WalkDir checks it again during measurement.
	checks := 0
	ctx := cleanCheckpointContext{t.Context(), func() {
		if _, err := os.Stat(filepath.Join(root, ".tadx", "tmp")); os.IsNotExist(err) {
			checks++
			if checks == 2 {
				writeWorkspaceDir(t, root, "ws_22222222222222222222222222222222", "replacement")
			}
		}
	}}
	result, err := workspacecore.Clean(ctx, workspacecore.Record{Root: root, ID: id}, "all")
	if err == nil || !strings.Contains(err.Error(), "manifest identity changed") {
		t.Errorf("expected manifest change, got %v", err)
	}
	if result.EntriesRemoved != 2 || result.BytesRemoved != 4 || !slices.Equal(result.Removed, []string{".tadx/tmp"}) {
		t.Errorf("partial cleanup = %+v", result)
	}
	for _, child := range []string{"staging", "cache"} {
		if data, err := os.ReadFile(filepath.Join(root, ".tadx", child, "marker")); err != nil || string(data) != "data" {
			t.Errorf("%s marker = %q, error = %v", child, data, err)
		}
	}
}
