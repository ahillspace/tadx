package app_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestWorkspaceCleanBatchRejectsInvalidClassBeforeRemoval(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "example")
	opts := app.Options{ConfigPath: filepath.Join(dir, "config.yaml")}
	var out bytes.Buffer
	if code := app.Run(t.Context(), []string{"workspace", "create", "example", "--path", root}, &out, opts); code != 0 {
		t.Fatal(out.String())
	}
	marker := filepath.Join(root, ".tadx", "cache", "marker")
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(dir, "items.json")
	body := `{"items":[{"workspace":"example","class":"cache"},{"workspace":"example","class":"unknown"}]}`
	if err := os.WriteFile(batch, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code := app.Run(t.Context(), []string{"workspace", "clean", "--batch-file", batch}, &out, opts)
	if _, err := os.Stat(marker); err != nil || code != 2 || !strings.Contains(out.String(), "batch item 2") || !strings.Contains(out.String(), "workspace.clean.usage") {
		t.Fatalf("exit=%d marker=%v output=%s", code, err, out.String())
	}
}
