package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

func TestMutationSetRequiresEnvironment(t *testing.T) {
	for _, fixture := range []string{"missing", "empty", "directory"} {
		t.Run(fixture, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "selected settings.yaml")
			switch fixture {
			case "empty":
				if err := os.WriteFile(path, []byte("version: 1\nenvironments: {}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			code, out := resilienceRun(t, Options{}, "--config", path, "mutation", "set", "--environment", "dev", "--enabled=true", "--json")
			var result errs.Envelope
			if code == 0 || json.Unmarshal([]byte(out), &result) != nil {
				t.Fatal(out)
			}
			failure := result.Error
			if fixture == "directory" {
				if (failure.Prerequisite != nil && failure.Prerequisite.Kind == "environment") || !strings.Contains(out, "regular file") {
					t.Fatal(out)
				}
				return
			}
			if failure.Operation != "mutation.set" || failure.Phase != errs.PhaseSetup || failure.Outcome != errs.OutcomeNotAttempted ||
				failure.Prerequisite == nil || failure.Prerequisite.Kind != "environment" || failure.Prerequisite.Resource != "dev" ||
				!strings.Contains(failure.CorrectiveAction, commandhint.Command("--config", path, "env", "add", "--help")) {
				t.Fatal(out)
			}
			if fixture == "missing" {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing configuration changed: %v", err)
				}
			}
		})
	}
}

func TestMutationSetRequiresCompleteSiteConsent(t *testing.T) {
	for field, entry := range map[string]string{
		"server_url":       `{site_content_url: "", enabled: true}`,
		"site_content_url": "{server_url: https://example.test, enabled: true}",
		"enabled":          `{server_url: https://example.test, site_content_url: ""}`,
	} {
		t.Run(field, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.yaml")
			original := "version: 1\nenvironments:\n  dev: {url: https://example.test, site_content_url: dev, auth: {type: pat}}\nsite_mutations:\n  - " + entry + "\n"
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), field) {
				t.Errorf("load with missing %s: %v", field, err)
			}
			code, out := resilienceRun(t, Options{ConfigPath: path}, "mutation", "set", "--environment", "dev", "--enabled=true", "--json")
			if code == 0 || !strings.Contains(out, field) {
				t.Errorf("setter with missing %s: %s", field, out)
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != original {
				t.Fatalf("setter changed malformed settings: %v", err)
			}
		})
	}
}

func TestMutationSetPreservesExplicitDefaultSite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	const settings = `version: 1
environments:
  dev: {url: https://EXAMPLE.test:443/, site_content_url: Sales, auth: {type: pat}}
site_mutations:
  - <<: {server_url: https://example.test, site_content_url: "", enabled: false}
`
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		out := resilienceRequire(t, Options{ConfigPath: path}, "mutation", "set", "--enabled="+strconv.FormatBool(enabled), "--json")
		var result value.MutationSetting
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		if result.Environment != "dev" || result.ServerURL != "https://example.test" || result.SiteContentURL != "Sales" ||
			result.Saved == nil || *result.Saved != enabled || result.Enabled != enabled || result.Persisted == nil || !*result.Persisted {
			t.Fatal(out)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		index, err := config.IndexSiteMutations(cfg.SiteMutations)
		if err != nil {
			t.Fatal(err)
		}
		_, saved, err := index.Lookup(config.Environment{URL: result.ServerURL})
		if err != nil || len(cfg.SiteMutations) != 2 || saved == nil || *saved {
			t.Fatalf("lost explicit default site: %+v, %v", cfg.SiteMutations, err)
		}
	}
}

func TestMutationWriteResultAfterSyncFailure(t *testing.T) {
	record := config.SiteMutation{ServerURL: "https://example.test", SiteContentURL: "Sales", Enabled: true}
	syncErr := errors.New("sync failed")
	if state, err := mutationWriteResult("dev", record, syncErr); state != (value.MutationSetting{}) || !errors.Is(err, syncErr) {
		t.Fatalf("unconfirmed save: %+v, %v", state, err)
	}
	state, err := mutationWriteResult("dev", record, &config.InstalledError{Err: syncErr})
	if state.Environment != "dev" || state.ServerURL != record.ServerURL || state.SiteContentURL != record.SiteContentURL ||
		!state.Enabled || state.Saved == nil || !*state.Saved || state.Persisted != nil {
		t.Fatalf("installed result: %+v", state)
	}
	failure := errs.Structure(err).Error
	if errs.ExitCode(err) == 0 || failure.Operation != "mutation.set" || failure.Phase != errs.PhasePersistence || failure.Outcome != errs.OutcomeConfirmed ||
		failure.Retryable == nil || *failure.Retryable || !strings.Contains(failure.CorrectiveAction, "mutation status --environment dev --full") {
		t.Fatalf("installed error: %+v", failure)
	}
}
