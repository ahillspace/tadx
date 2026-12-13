package app_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestConfigFlagIsolatesSavedResultAndReplay(t *testing.T) {
	ordinary := t.TempDir()
	selected := t.TempDir()
	path := filepath.Join(selected, "config.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nenvironments:\n  isolated:\n    url: https://tableau.example.test\n    auth:\n      type: pat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := app.Options{ConfigPath: filepath.Join(ordinary, "config.yaml"), Stderr: io.Discard}
	var out strings.Builder
	if code := app.Run(t.Context(), []string{"--config", path, "auth", "status", "--env", "isolated", "--json"}, &out, options); code != 0 {
		t.Fatalf("isolated status code=%d: %s", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(ordinary, "last-result.json")); !os.IsNotExist(err) {
		t.Fatal("explicit --config wrote a saved result into the initial config location")
	}
	if _, err := os.Stat(filepath.Join(selected, "last-result.json")); err != nil {
		t.Fatal("explicit --config did not save its result in the selected location", err)
	}
	out.Reset()
	if code := app.Run(t.Context(), []string{"--config", path, "last", "--full", "--json"}, &out, options); code != 0 || !strings.Contains(out.String(), "isolated") {
		t.Fatalf("replay did not use the selected config location: code=%d %s", code, out.String())
	}
}

func TestConfigFlagIsolatesEarlyUsageErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	ordinary := t.TempDir()
	selected := t.TempDir()
	path := filepath.Join(selected, "selected.yaml")
	options := app.Options{ConfigPath: filepath.Join(ordinary, "config.yaml")}
	for _, args := range [][]string{
		{"--config", path, "auth", "status", "--env", "--json"},
		{"auth", "status", "--config=" + path, "--env", "--json"},
		{"--config", options.ConfigPath, "--cfg", path, "auth", "status", "--env", "--json"},
		{"version", "--config", options.ConfigPath, "--json=oops", "--cfg", path},
		{"version", "--config", path, "--cfg=", "--json=oops"},
	} {
		var out strings.Builder
		if code := app.Run(t.Context(), args, &out, options); code != 2 {
			t.Fatalf("usage error code=%d: %s", code, out.String())
		}
		if _, err := os.Stat(filepath.Join(ordinary, "last-result.json")); !os.IsNotExist(err) {
			t.Errorf("%v touched the ordinary saved result", args)
		}
		if _, err := os.Stat("last-result.json"); !os.IsNotExist(err) {
			t.Errorf("%v wrote a result in the working directory", args)
		}
		if !strings.Contains(out.String(), filepath.Base(path)) {
			t.Errorf("%v omitted selected config from recovery: %s", args, out.String())
		}
		saved := filepath.Join(selected, "last-result.json")
		if err := os.Remove(saved); err != nil {
			t.Errorf("%v missing selected saved result: %v", args, err)
		}
	}
}

func TestConfigFlagWithoutUserConfigDirectory(t *testing.T) {
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, "")
	}
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("platform still supplies a user configuration directory")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	var out strings.Builder
	if code := app.Run(t.Context(), []string{"version", "--config", path}, &out, app.Options{}); code != 0 {
		t.Fatalf("version code=%d: %s", code, out.String())
	}
	out.Reset()
	if code := app.Run(t.Context(), []string{"version", "--", "--config", path}, &out, app.Options{}); code == 0 || !strings.Contains(out.String(), "Configuration path resolution failed") {
		t.Fatalf("positional --config bypassed default resolution: code=%d %s", code, out.String())
	}
}

func TestConfigFlagPreservesUnrelatedLastResultOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-result.json")
	const original = `{"recorded_at":"2025-04-10T00:00:00Z","operation":"import","notes":"work in progress"}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, warnings strings.Builder
	args := []string{"--config", filepath.Join(dir, "config.yaml"), "capability", "get", "not-a-capability", "--json"}
	code := app.Run(t.Context(), args, &out, app.Options{Stderr: &warnings})
	if code == 0 || !strings.Contains(out.String(), "not-a-capability") {
		t.Fatalf("lost command failure: code=%d output=%s", code, out.String())
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatalf("unrelated file changed: %q, %v", got, err)
	}
	if !strings.Contains(warnings.String(), "last_result_save_failed") {
		t.Fatalf("missing save warning: %s", warnings.String())
	}
}

func TestConfigFlagPreservesDocumentsWithoutExitCode(t *testing.T) {
	for _, original := range []string{
		`{"recorded_at":"2025-04-10T00:00:00Z","operation":"version.get","result":{"notes":"keep"}}`,
		`{"recorded_at":"2025-04-10T00:00:00Z","operation":"version.get","result":{"notes":"keep"},"exit_code":null}`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "last-result.json")
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		var out, warnings strings.Builder
		options := app.Options{ConfigPath: filepath.Join(dir, "config.yaml"), Stderr: &warnings}
		if code := app.Run(t.Context(), []string{"last", "--json"}, &out, options); code != 0 || !strings.Contains(out.String(), "keep") {
			t.Fatalf("reading older result: code=%d output=%s", code, out.String())
		}
		if code := app.Run(t.Context(), []string{"version", "--json"}, io.Discard, options); code != 0 || !strings.Contains(warnings.String(), "last_result_save_failed") {
			t.Errorf("version code=%d warnings=%s", code, warnings.String())
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != original {
			t.Errorf("document changed: %q, %v", got, err)
		}
	}
}

func TestConfigFlagRejectsEmptyPathBeforeSettingsChange(t *testing.T) {
	const original = `version: 1
default_environment: first
environments:
  first:
    url: https://first.example.test
    auth: {type: pat}
  second:
    url: https://second.example.test
    auth: {type: pat}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, flags := range [][]string{
		{"--config="},
		{"--cfg", ""},
		{"--config", path, "--cfg="},
		{"--cfg=" + path, "--config", ""},
	} {
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"env", "default", "second"}, flags...)
		var out strings.Builder
		if code := app.Run(t.Context(), args, &out, app.Options{ConfigPath: path}); code != 2 {
			t.Errorf("%q exit=%d: %s", args, code, out.String())
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != original {
			t.Errorf("%q changed configuration: %q, %v", args, got, err)
		}
	}
}
