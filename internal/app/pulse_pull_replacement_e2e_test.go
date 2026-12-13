package app_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestPulsePullReplacementWarningsThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name        string
		batch, full bool
	}{
		{"single", false, false},
		{"single-full", false, true},
		{"batch", true, false},
		{"batch-full", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPulsePreflightFixture(t)
			args := []string{"pulse", "definition", "pull", "--id", "source-definition", "--workspace", "portable", "--json"}
			if tc.batch {
				args = append(args, "--batch-file", writePullIdentityBatch(t, `[{}]`))
			}
			if tc.full {
				args = append(args, "--full")
			}
			if out := runGroupOneCLI(t, fixture.options, args...); strings.Contains(out, `"warnings"`) {
				t.Fatalf("unexpected clean replacement warning: %s", out)
			}
			bundle := filepath.Join(fixture.directory, "bundle.json")
			original, err := os.ReadFile(bundle)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bundle, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			var denied bytes.Buffer
			if code := app.Run(t.Context(), args, &denied, fixture.options); code == 0 || !strings.Contains(denied.String(), "dirty") {
				t.Fatalf("expected dirty rejection, code=%d output=%s", code, &denied)
			}
			args = append(args, "--overwrite")
			out := runGroupOneCLI(t, fixture.options, args...)
			if !strings.Contains(out, "Local Pulse bundle edits were replaced") || strings.Contains(out, "could not be removed") {
				t.Fatalf("unexpected overwrite warnings: %s", out)
			}
			if installed, err := os.ReadFile(bundle); err != nil || !bytes.Equal(installed, original) {
				t.Fatalf("missing installed bundle: %v", err)
			}
			t.Run("retained-backup", func(t *testing.T) {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires POSIX directory permissions enforced for a non-root user")
				}
				resource := filepath.Join(fixture.directory, "resource.json")
				definition, err := os.ReadFile(resource)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(resource, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(fixture.directory, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(fixture.directory, 0o700) })
				out := runGroupOneCLI(t, fixture.options, args...)
				parent := filepath.Dir(fixture.directory)
				backups, err := filepath.Glob(filepath.Join(parent, ".tadx-*-backup-*"))
				if err != nil || len(backups) != 1 {
					t.Fatalf("backups=%v err=%v", backups, err)
				}
				if err := os.Chmod(backups[0], 0o700); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, `"status":"pulled"`) || !strings.Contains(out, "Local Pulse definition edits were replaced") ||
					!strings.Contains(out, filepath.Base(backups[0])) || !strings.Contains(out, "could not be removed") ||
					strings.Contains(out, parent) || strings.Contains(out, "workbook artifact replacement") {
					t.Fatalf("expected sanitized replacement and backup warnings: %s", out)
				}
				if previous, err := os.ReadFile(filepath.Join(backups[0], "resource.json")); err != nil || string(previous) != "{}" {
					t.Fatalf("missing previous edits: %v", err)
				}
				if installed, err := os.ReadFile(resource); err != nil || !bytes.Equal(installed, definition) {
					t.Fatalf("missing installed definition: %v", err)
				}
			})
		})
	}
}
