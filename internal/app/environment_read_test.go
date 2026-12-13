package app

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/env/profile"
	"github.com/ahillspace/tadx/internal/config"
)

func TestEnvironmentReadOrderedPagesAndInvalidDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const settings = `version: 1
environments:
  zeta: {url: https://example.test, auth: {type: pat}}
  broken: {url: bad, auth: {type: pat}}
  '': {url: https://example.test, auth: {type: pat}}
  alpha: {url: https://example.test, auth: {type: pat}}
`
	options := Options{ConfigPath: path}
	for _, def := range []string{"", "broken"} {
		data := settings
		if def != "" {
			data += "default_environment: " + def + "\n"
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		var all profile.ListOutput
		if err := json.Unmarshal([]byte(resilienceRequire(t, options, "env", "list", "--all", "--json")), &all); err != nil {
			t.Fatal(err)
		}
		if len(all.Profiles) != 4 || all.Page.Total != 4 || all.Page.MoreAvailable {
			t.Fatalf("all = %+v", all)
		}
		for i, alias := range []string{"", "alpha", "broken", "zeta"} {
			listed := all.Profiles[i]
			if listed.Alias != alias || listed.Default != (def != "" && alias == def) {
				t.Fatalf("default %q row %d = %+v", def, i, listed)
			}
			if alias != "broken" && alias != "" {
				continue
			}
			var get profile.GetOutput
			if err := json.Unmarshal([]byte(resilienceRequire(t, options, "env", "get", alias, "--full", "--json")), &get); err != nil {
				t.Fatal(err)
			}
			if get.Profile.Alias != alias || get.Profile.Default != listed.Default || get.Profile.Status != "invalid" || listed.Status != "invalid" || len(listed.Violations) == 0 || !slices.Equal(listed.Violations, get.Profile.Violations) {
				t.Fatalf("get = %+v list = %+v", get, listed)
			}
		}
	}
	for _, tc := range []struct {
		cursor  string
		more    bool
		aliases []string
	}{
		{"0", true, []string{"", "alpha"}},
		{"2", false, []string{"broken", "zeta"}},
		{"4", false, []string{}},
	} {
		var page profile.ListOutput
		if err := json.Unmarshal([]byte(resilienceRequire(t, options, "env", "list", "--cursor", tc.cursor, "--limit", "2", "--full", "--json")), &page); err != nil {
			t.Fatal(err)
		}
		if page.Profiles == nil || page.Page.Total != 4 || page.Page.Returned != len(tc.aliases) || page.Page.MoreAvailable != tc.more || len(page.Profiles) != len(tc.aliases) {
			t.Fatalf("page = %+v", page)
		}
		for i, alias := range tc.aliases {
			if page.Profiles[i].Alias != alias {
				t.Fatalf("page = %+v", page)
			}
		}
	}
	code, out := resilienceRun(t, options, "env", "list", "--cursor", strconv.Itoa(math.MaxInt), "--json")
	if code == 0 || !strings.Contains(out, "env.profile.list.usage") {
		t.Fatalf("past end = %d %s", code, out)
	}
}

func TestEnvironmentWarningsFollowReadSnapshotAndRefreshAfterRepair(t *testing.T) {
	for _, operation := range []string{"env.profile.get", "env.profile.list", "mutation.status", "env.profile.update"} {
		t.Run(operation, func(t *testing.T) {
			path := resilienceConfig(t, "")
			runtime, err := newRuntime(Options{ConfigPath: path})
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Close()
			capture := newLastCapture(runtime)
			capture.operation = operation
			store := newEnvironmentDependencies(runtime)
			switch operation {
			case "env.profile.get":
				capture.value, err = store.Getter(t.Context(), profile.GetInput{Alias: "broken"})
			case "env.profile.list":
				capture.value, err = store.Lister(t.Context(), profile.ListInput{})
			case "mutation.status":
				capture.value, err = runtime.ReadMutationStatus(t.Context(), "")
			case "env.profile.update":
				if _, err := runtime.configuration(); err != nil {
					t.Fatal(err)
				}
				capture.value, err = store.Updater(t.Context(), profile.UpdateInput{Alias: "broken", Patch: profile.Patch{PATSecretEnv: profile.StringField{Set: true, Value: "FIXED_SECRET_ENV"}}})
			}
			if err != nil {
				t.Fatal(err)
			}
			if operation != "env.profile.update" {
				// Another command repairs the file between execution and rendering.
				resilienceReplace(t, path, resilienceRejectedValue, "FIXED_SECRET_ENV")
			}
			capture.hintConfig = path
			compact := capture.configurationMetadata(false, nil)
			if operation == "env.profile.update" {
				if compact != nil || capture.metadata != nil {
					t.Fatalf("warnings after repair = %v, saved = %v", compact, capture.metadata)
				}
				return
			}
			warnings, ok := compact["warnings"].([]string)
			if !ok || len(warnings) != 1 || !strings.Contains(warnings[0], "broken") || !strings.Contains(warnings[0], "--config") || compact["configuration_warnings"] != nil {
				t.Fatalf("compact warnings = %v", compact)
			}
			if err := capture.save(0); err != nil {
				t.Fatal(err)
			}
			saved := resilienceRequire(t, Options{ConfigPath: path}, "last", "--full", "--json")
			var replay struct {
				Result struct {
					Metadata struct {
						Details []config.EntryWarning `json:"configuration_warnings"`
					} `json:"metadata"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(saved), &replay); err != nil {
				t.Fatal(err)
			}
			if details := replay.Result.Metadata.Details; len(details) != 1 || details[0].Name != "broken" || details[0].Summary != warnings[0] {
				t.Fatalf("saved warnings = %v, compact = %v", details, compact)
			}
		})
	}
}
