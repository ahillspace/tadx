package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func unregisterFixture(t *testing.T, names ...string) Options {
	t.Helper()
	dir := t.TempDir()
	options := Options{ConfigPath: filepath.Join(dir, "config.yaml")}
	for _, name := range names {
		resilienceRequire(t, options, "workspace", "create", "--path", filepath.Join(dir, name), "--", name)
	}
	return options
}

func TestWorkspaceUnregisterDuplicates(t *testing.T) {
	testWorkspaceRemovalDuplicates(t, "unregister")
}

func TestWorkspaceDeleteDuplicates(t *testing.T) {
	testWorkspaceRemovalDuplicates(t, "delete")
}

func testWorkspaceRemovalDuplicates(t *testing.T, operation string) {
	t.Helper()
	options := unregisterFixture(t, "keep", "other")
	file := filepath.Join(t.TempDir(), "rows.json")
	if err := os.WriteFile(file, []byte(`{"items":[{"args":["other"]},{"args":["OTHER"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	spaced := filepath.Join(t.TempDir(), "rows.json")
	if err := os.WriteFile(spaced, []byte(`{"items":[{"args":["other"]},{"args":[" other "]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(options.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"other", "OTHER"}, {"--batch-file", file}, {"--batch-file", spaced}, {"keep", "KEEP"}} {
		for _, preview := range []bool{true, false} {
			argv := append([]string{"workspace", operation, "--json"}, args...)
			if preview {
				argv = append(argv, "--preview")
			}
			code, out := resilienceRun(t, options, argv...)
			if code != 2 || !strings.Contains(out, "duplicates batch item") {
				t.Fatalf("%v exit=%d output=%s", argv, code, out)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(options.ConfigPath), "other", config.WorkspaceConfigName)); err != nil {
				t.Fatal(err)
			}
			if after, err := os.ReadFile(options.ConfigPath); err != nil || !bytes.Equal(before, after) {
				t.Fatal("registration changed", err)
			}
		}
	}
}

func TestWorkspaceUnregisterBatchDefaults(t *testing.T) {
	for _, scope := range []string{"global", "environment"} {
		for _, names := range [][]string{{"first", "other"}, {"other", "first"}} {
			t.Run(scope+"/"+names[0], func(t *testing.T) {
				options := unregisterFixture(t, "first", "other")
				if scope == "environment" {
					_, err := config.Update(options.ConfigPath, false, func(cfg config.Config) (config.Config, error) {
						cfg.DefaultWorkspace = ""
						cfg.Environments = map[string]config.Environment{"dev": {URL: "https://example.test", Auth: config.Auth{Type: config.AuthTypePAT}, DefaultWorkspace: "FIRST"}}
						return cfg, nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, preview := range []bool{true, false} {
					args := append([]string{"--config", options.ConfigPath, "workspace", "unregister", "--json"}, names...)
					if preview {
						args = append(args, "--preview")
					}
					code, out := resilienceRun(t, Options{}, args...)
					var result struct {
						Items []struct {
							Selector, Status string
							Error            struct {
								CorrectiveAction string `json:"corrective_action"`
							}
						}
					}
					if err := json.Unmarshal([]byte(out), &result); err != nil || code != 1 || len(result.Items) != 2 {
						t.Fatalf("code=%d result=%s", code, out)
					}
					for i, item := range result.Items {
						if item.Selector != names[i] || (item.Status == "failed") != (item.Selector == "first") {
							t.Fatalf("unexpected outcomes %s", out)
						}
					}
					action := result.Items[slices.Index(names, "first")].Error.CorrectiveAction
					wantScope := "global default"
					update := "workspace set-default other"
					if scope == "environment" {
						wantScope = `default for environment "dev"`
						update = "env update dev --default-workspace other"
					}
					prefix := commandhint.Command("--config", options.ConfigPath)
					if preview {
						if !strings.Contains(action, prefix+" "+update) {
							t.Fatalf("missing preview suggestion: %s", action)
						}
					} else {
						list, advice, _ := strings.Cut(strings.TrimPrefix(action, "Run "), ". ")
						if list != prefix+" workspace list" || !strings.Contains(advice, wantScope) || strings.Contains(advice, "other") {
							t.Fatalf("unexpected batch recovery: %s", action)
						}
						resilienceRequire(t, Options{}, parseCacheRecoveryCommand(t, list)...)
					}
					want := []string{"first"}
					if preview {
						want = append(want, "other")
					}
					cfg, err := config.Load(options.ConfigPath)
					if err != nil || !slices.Equal(cfg.WorkspaceNames(), want) || scope == "global" && cfg.DefaultWorkspace != "first" || scope == "environment" && cfg.Environments["dev"].DefaultWorkspace != "FIRST" {
						t.Fatalf("lost registration or default: %+v %v", cfg, err)
					}
				}
			})
		}
	}
}

func TestWorkspaceUnregisterAliasRecovery(t *testing.T) {
	for _, alias := range []string{"alias", "-my alias"} {
		t.Run(alias, func(t *testing.T) {
			options := unregisterFixture(t, "keep")
			dir := t.TempDir()
			original, err := workspacecore.NewManager(filepath.Join(dir, "external.yaml"), nil).Create(t.Context(), "portable", filepath.Join(dir, "original"))
			if err != nil {
				t.Fatal(err)
			}
			resilienceRequire(t, options, "workspace", "register", "--path", original.Root, "--", alias)
			if alias == "-my alias" {
				resilienceRequire(t, options, "workspace", "create", "portable", "--path", filepath.Join(dir, "second"))
			}
			before, err := config.Load(options.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			out := resilienceRequire(t, options, "workspace", "unregister", "--json", "--", strings.ToUpper(alias))
			var receipt struct{ Help []string }
			if err := json.Unmarshal([]byte(out), &receipt); err != nil || len(receipt.Help) != 1 {
				t.Fatal(out)
			}
			recovery := parseCacheRecoveryCommand(t, receipt.Help[0])
			if len(recovery) < 2 || recovery[0] != "--config" || recovery[1] != options.ConfigPath {
				t.Fatal(recovery)
			}
			resilienceRequire(t, options, recovery...)
			after, err := config.Load(options.ConfigPath)
			if err != nil || !slices.Equal(before.WorkspaceNames(), after.WorkspaceNames()) {
				t.Fatal("alias not restored", err)
			}
			for key, reg := range before.Workspaces {
				if after.Workspaces[key] != reg {
					t.Fatal("changed registration", key)
				}
			}
		})
	}
}

func TestWorkspaceUnregisterDashReplacement(t *testing.T) {
	options := unregisterFixture(t, "first", "-alternate")
	code, out := resilienceRun(t, options, "workspace", "unregister", "first", "--json")
	var result struct {
		Error struct {
			CorrectiveAction string `json:"corrective_action"`
		}
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || code != 1 {
		t.Fatal(out)
	}
	_, suggestion, found := strings.Cut(result.Error.CorrectiveAction, "for example: ")
	action, _, _ := strings.Cut(suggestion, ". Available")
	if !found {
		t.Fatal(out)
	}
	resilienceRequire(t, options, parseCacheRecoveryCommand(t, action)...)
	resilienceRequire(t, options, "workspace", "unregister", "first")
}

func TestWorkspaceUnregisterUsesStartingRegistryAndFreshWrites(t *testing.T) {
	options := unregisterFixture(t, "first", "other", "changed")
	runtime, err := newRuntime(options)
	if err != nil {
		t.Fatal(err)
	}
	commands := newWorkspaceCommands(runtime)
	prepare := func(name string) workspaceaction.UnregisterInput {
		target := commands.BatchUnregister(t.Context(), name, false)
		return workspaceaction.UnregisterInput{Name: name, Prepared: &target}
	}
	first, other := prepare("first"), prepare("other")
	_, err = config.Update(options.ConfigPath, false, func(cfg config.Config) (config.Config, error) {
		entry := cfg.Workspaces["changed"]
		entry.Path = filepath.Join(t.TempDir(), "replaced")
		cfg.Workspaces["changed"] = entry
		cfg.DefaultWorkspace = "other"
		return cfg, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Subsequent rows and previews must still see the original configuration.
	changed := prepare("changed")
	for _, input := range []workspaceaction.UnregisterInput{other, changed} {
		preview := input
		preview.Preview = true
		result, err := commands.Unregistrar.Unregister(t.Context(), preview)
		if err != nil || result.Workspace.Root != filepath.Join(filepath.Dir(options.ConfigPath), input.Name) {
			t.Fatalf("preview lost starting registration: %+v, %v", result, err)
		}
	}
	// The old default, new default, and replaced registration all stay protected.
	for _, input := range []workspaceaction.UnregisterInput{other, changed, first} {
		if _, err := commands.Unregistrar.Unregister(t.Context(), input); err == nil {
			t.Fatalf("unexpected removal: %s", input.Name)
		}
	}
	cfg, err := config.Load(options.ConfigPath)
	if err != nil || len(cfg.Workspaces) != 3 || cfg.DefaultWorkspace != "other" {
		t.Fatalf("configuration changed: %+v, %v", cfg, err)
	}
}

func TestWorkspaceUnregisterMissingRowKeepsIndependentRemovals(t *testing.T) {
	t.Run("initially lone default", func(t *testing.T) {
		options := unregisterFixture(t, "only")
		checkUnregisterWithMissing(t, options, "only")
	})
	t.Run("distinct repair keys", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		settings := `version: 1
workspaces:
  Good: {id: ws_11111111111111111111111111111111, path: first/root}
  good: {id: ws_22222222222222222222222222222222, path: second/root}
`
		if err := os.WriteFile(path, []byte(settings), 0600); err != nil {
			t.Fatal(err)
		}
		checkUnregisterWithMissing(t, Options{ConfigPath: path}, "Good", "good")
	})
}

func checkUnregisterWithMissing(t *testing.T, options Options, names ...string) {
	t.Helper()
	args := append([]string{"workspace", "unregister", "--json", "missing"}, names...)
	code, out := resilienceRun(t, options, args...)
	var result struct{ Succeeded, Failed int }
	if err := json.Unmarshal([]byte(out), &result); err != nil || code != 1 || result.Succeeded != len(names) || result.Failed != 1 || !strings.Contains(out, "does not exist") {
		t.Fatalf("code=%d output=%s", code, out)
	}
	cfg, err := config.Load(options.ConfigPath)
	if err != nil || len(cfg.WorkspaceNames()) != 0 || cfg.DefaultWorkspace != "" {
		t.Fatalf("registrations remained: %+v %v", cfg, err)
	}
}
