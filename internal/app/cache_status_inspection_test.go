package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestCacheStatusLeavesAbsentCatalogUntouched(t *testing.T) {
	for _, name := range []string{"missing", "read-only"} {
		t.Run(name, func(t *testing.T) {
			options := app.Options{ConfigPath: writePhaseOneConfig(t, "https://unused.example")}
			dir := filepath.Join(filepath.Dir(options.ConfigPath), "catalog")
			if name == "read-only" {
				if err := os.Mkdir(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}
			for _, flags := range [][]string{nil, {"--full"}} {
				out := runGroupOneCLI(t, options, append([]string{"cache", "status"}, flags...)...)
				if !strings.Contains(out, "status: uninitialized") {
					t.Fatalf("status:\n%s", out)
				}
				files, err := os.ReadDir(dir)
				if name == "missing" {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("expected absent catalog directory, got %v, %v", files, err)
					}
				} else if err != nil || len(files) != 0 {
					t.Fatalf("expected empty catalog directory, got %v, %v", files, err)
				}
			}
		})
	}
}
