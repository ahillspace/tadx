package app_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestWorkspaceCleanBatchPreflight(t *testing.T) {
	const duplicate = "batch item 2 duplicates batch item 1"
	for _, tc := range []struct {
		name, rows, failure string
	}{
		{"unknown class", `[{"workspace":"example","class":"cache"},{"workspace":"example","class":"unknown"}]`, "workspace.clean.usage"},
		{"all first", `[{"workspace":"example","class":"all"},{"workspace":"example","class":"cache"}]`, duplicate},
		{"all last", `[{"workspace":"example","class":"logs"},{"workspace":"EXAMPLE","class":"all"}]`, duplicate},
		{"same class", `[{"workspace":"example","class":"cache"},{"workspace":"EXAMPLE","class":"cache"}]`, duplicate},
		{"different workspaces", `[{"workspace":"example","class":"cache"},{"workspace":"other","class":"cache"}]`, ""},
		{"disjoint", `[{"workspace":"example","class":"cache"},{"workspace":"EXAMPLE","class":"temporary"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "example")
			opts := app.Options{ConfigPath: filepath.Join(dir, "config.yaml")}
			var out bytes.Buffer
			for _, name := range []string{"example", "other"} {
				out.Reset()
				if code := app.Run(t.Context(), []string{"workspace", "create", name, "--path", filepath.Join(dir, name)}, &out, opts); code != 0 {
					t.Fatal(out.String())
				}
			}
			marker := filepath.Join(root, ".tadx", "cache", "marker")
			if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			batch := filepath.Join(dir, "items.json")
			if err := os.WriteFile(batch, []byte(`{"items":`+tc.rows+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			for _, preview := range []string{"--preview", "--preview=false"} {
				out.Reset()
				code := app.Run(t.Context(), []string{"workspace", "clean", "--batch-file", batch, preview}, &out, opts)
				_, err := os.Stat(marker)
				if tc.failure != "" {
					if err != nil || code != 2 || !strings.Contains(out.String(), "batch item 2") || !strings.Contains(out.String(), tc.failure) {
						t.Fatalf("%s exit=%d marker=%v output=%s", preview, code, err, out.String())
					}
				} else if code != 0 || (preview == "--preview" && err != nil) || (preview == "--preview=false" && !os.IsNotExist(err)) {
					t.Fatalf("%s exit=%d marker=%v output=%s", preview, code, err, out.String())
				}
			}
		})
	}
}
