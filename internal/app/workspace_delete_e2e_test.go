package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestWorkspaceDeleteLegacyPreviewPreservesManifest(t *testing.T) {
	base := t.TempDir()
	options := Options{ConfigPath: filepath.Join(base, "config.yaml")}
	root := filepath.Join(base, "legacy")
	resilienceRequire(t, options, "workspace", "create", "legacy", "--path", root)
	manifest := filepath.Join(root, config.WorkspaceConfigName)
	const legacy = "version: 1\n"
	if err := os.WriteFile(manifest, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := resilienceRun(t, options, "workspace", "delete", "legacy", "--preview", "--json"); code == 0 || !strings.Contains(out, "workspace.delete.resolve") {
		t.Errorf("unverified preview: %d %s", code, out)
	}
	if data, err := os.ReadFile(manifest); err != nil || string(data) != legacy {
		t.Fatalf("preview changed legacy manifest: %q, %v", data, err)
	}
	resilienceRequire(t, options, "workspace", "delete", "legacy")
}

func TestWorkspaceDeleteChecksStartingDefaults(t *testing.T) {
	for _, scope := range []string{"global", "environment"} {
		t.Run(scope, func(t *testing.T) {
			base := t.TempDir()
			options := Options{ConfigPath: filepath.Join(base, "config.yaml")}
			for _, name := range []string{"target", "other"} {
				resilienceRequire(t, options, "workspace", "create", name, "--path", filepath.Join(base, name))
			}
			advice := "workspace set-default other"
			if scope == "environment" {
				advice = "env update dev --default-workspace other"
				_, err := config.Update(options.ConfigPath, false, func(c config.Config) (config.Config, error) {
					c.DefaultWorkspace = ""
					c.Environments = map[string]config.Environment{"dev": {URL: "https://example.test", Auth: config.Auth{Type: config.AuthTypePAT}, DefaultWorkspace: "TARGET"}}
					return c, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if code, out := resilienceRun(t, options, "workspace", "delete", "target", "--preview", "--force"); code == 0 || !strings.Contains(out, advice) {
				t.Errorf("default preview: %d %s", code, out)
			}
			if code, out := resilienceRun(t, options, "workspace", "delete", "other", "target", "--json"); code == 0 || !strings.Contains(out, "default") {
				t.Errorf("default batch: %d %s", code, out)
			}
			cfg, err := config.Load(options.ConfigPath)
			if err != nil || len(cfg.Workspaces) != 1 || cfg.Workspaces["target"].ID == "" {
				t.Fatalf("protected workspace missing: %v %v", cfg.WorkspaceNames(), err)
			}
		})
	}
}

func TestWorkspaceDeleteStagedCleanupFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires unprivileged Unix directory permissions")
	}
	for _, mode := range []string{"single", "batch"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			options := Options{ConfigPath: filepath.Join(base, "config.yaml")}
			for _, name := range []string{"first", "target", "other"} {
				resilienceRequire(t, options, "workspace", "create", name, "--path", filepath.Join(base, name))
			}
			cfg, err := config.Load(options.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			id := cfg.Workspaces["target"].ID
			cache := filepath.Join(base, "target", ".tadx", "cache")
			staged := filepath.Join(base, ".tadx-workspace-delete-"+id)
			stagedCache := filepath.Join(staged, ".tadx", "cache")
			if err := os.Mkdir(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cache, "data"), []byte("remaining"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(cache, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Chmod(cache, 0o700)
				_ = os.Chmod(stagedCache, 0o700)
			})
			args := []string{"workspace", "delete", "target", "--json"}
			if mode == "batch" {
				args = append(args, "other")
			}
			code, out := resilienceRun(t, options, args...)
			var doc struct {
				Output workspaceaction.DeleteWorkspaceOutput
				Error  errs.Payload
				Items  []struct {
					Status string
					Result workspaceaction.DeleteWorkspaceOutput
					Error  errs.Payload
				}
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil || code == 0 {
				t.Fatalf("cleanup failure: %v %d %s", err, code, out)
			}
			if mode == "batch" {
				if len(doc.Items) != 2 || doc.Items[0].Status != "failed" || doc.Items[1].Status != "succeeded" {
					t.Fatalf("batch: %s", out)
				}
				doc.Output, doc.Error = doc.Items[0].Result, doc.Items[0].Error
			}
			result, failure := doc.Output.Result, doc.Error
			if result == nil || result.ID != id || result.Status != "unregistered" || filepath.Base(result.StagedPath) != filepath.Base(staged) ||
				failure.Outcome != errs.OutcomeConfirmed || failure.Phase != errs.PhasePersistence || !slices.Contains(failure.Completed, "unregister") || failure.Failed != "cleanup" ||
				!strings.Contains(failure.CorrectiveAction, "permissions") || strings.Contains(out, "Resolve the exact workspace again") {
				t.Fatalf("incomplete recovery: %s", out)
			}
			cfg, err = config.Load(options.ConfigPath)
			if err != nil || cfg.Workspaces["target"].ID != "" {
				t.Fatalf("registration remains: %v %v", cfg.WorkspaceNames(), err)
			}
			if data, err := os.ReadFile(filepath.Join(stagedCache, "data")); err != nil || string(data) != "remaining" {
				t.Fatalf("staged file: %q %v", data, err)
			}
		})
	}
}
