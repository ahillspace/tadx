package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/managedpolicy"
)

func TestPulseDefinitionUpdateThroughCLI(t *testing.T) {
	for _, scenario := range []string{
		"measure", "clear description", "name and description", "unchanged", "unchanged measure", "invalid measure",
		"stale", "altered readback", "wrong acknowledgement", "redirect",
		"denied", "managed remote disabled", "managed capability denied", "revoked during revalidation",
	} {
		t.Run(scenario, func(t *testing.T) {
			state := map[string]any{}
			stateDecoder := json.NewDecoder(strings.NewReader(`{"metadata":{"id":"def","name":"Revenue","description":"Gross receipts","definition_version":1,"related_links":[{"url":"https://example.org"}]},"specification":{"datasource":{"id":"ds"},"basic_specification":{"measure":{"field":"Gross","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"Date"},"filters":[{"field":"Region"}]},"temporality":"TEMPORALITY_LATEST_POINT_IN_TIME","future_setting":{"id":9007199254740993}},"representation_options":{"decimal_places":3},"tags":["finance"],"extension_options":{"allowed_dimensions":["Region"]}}`))
			stateDecoder.UseNumber()
			if err := stateDecoder.Decode(&state); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			var reads, patches int
			srv := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case r.URL.Path == "/api/3.29/sites/site-1/datasources/ds":
					_, _ = io.WriteString(w, `<tsResponse><datasource id="ds" name="Orders"><project id="p" name="Test"/></datasource></tsResponse>`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/-/pulse/definitions/def/metrics":
					_, _ = io.WriteString(w, `{"metrics":[{"metadata":{"id":"metric1"},"definition_id":"def","is_default":true,"specification":{}},{"metadata":{"id":"metric2"},"definition_id":"def","is_default":false,"specification":{}}]}`)
				case strings.Contains(r.URL.Path, "read-metadata"):
					if scenario != "measure" && scenario != "invalid measure" {
						t.Errorf("unexpected field lookup for %s", scenario)
					}
					_, _ = io.WriteString(w, `{"data":[{"fieldName":"Net","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Date","dataType":"DATE","fieldRole":"DIMENSION"}]}`)
				case r.Method == "GET" && r.URL.Path == "/api/-/pulse/definitions/def":
					reads++
					if scenario == "revoked during revalidation" && reads == 2 {
						_, err := config.Update(configPath, false, func(current config.Config) (config.Config, error) {
							_, err := current.SetMutationSetting(current.Environments["test"], false)
							return current, err
						})
						if err != nil {
							t.Error(err)
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
					}
					if scenario == "stale" && reads >= 2 {
						state["tags"] = []string{"changed"}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"definition": state})
				case r.Method == "PATCH" && r.URL.Path == "/api/-/pulse/definitions/def":
					patches++
					if scenario == "redirect" {
						http.Redirect(w, r, "/not-the-target", http.StatusTemporaryRedirect)
						return
					}
					if r.Header.Get("X-Tableau-Site-Id") == "" || r.Header.Get("Content-Type") != "application/vnd.tableau.metricqueryservice.v1.UpdateDefinitionRequest+json" {
						t.Errorf("incorrect Pulse request headers")
					}
					var payload map[string]any
					payloadDecoder := json.NewDecoder(r.Body)
					payloadDecoder.UseNumber()
					if err := payloadDecoder.Decode(&payload); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					wantFields := 2
					if scenario == "name and description" {
						wantFields = 3
					}
					if len(payload) != wantFields || payload["definition_id"] != "def" {
						t.Errorf("unexpected PATCH fields: %#v", payload)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					meta := state["metadata"].(map[string]any)
					switch scenario {
					case "measure":
						spec := payload["specification"].(map[string]any)
						basic := spec["basic_specification"].(map[string]any)
						if basic["measure"].(map[string]any)["field"] != "Net" || basic["filters"] == nil || spec["future_setting"].(map[string]any)["id"] != json.Number("9007199254740993") || spec["temporality"] != "TEMPORALITY_LATEST_POINT_IN_TIME" {
							t.Errorf("lost configuration: %#v", spec)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						state["specification"] = spec
					case "clear description":
						if payload["description"] != "" {
							t.Errorf("description omission confused with clearing")
						}
						delete(meta, "description")
					case "name and description":
						meta["name"], meta["description"] = payload["name"], payload["description"]
					default:
						meta["name"] = payload["name"]
					}
					meta["definition_version"] = 2
					if scenario == "altered readback" {
						delete(state, "extension_options")
					}
					if scenario == "wrong acknowledgement" {
						_, _ = io.WriteString(w, `{"definition":{"metadata":{"id":"other"}}}`)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"definition": state})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			if err := os.WriteFile(configPath, []byte(fmt.Sprintf("version: 1\nenvironments:\n  test:\n    url: %s\n    site_content_url: test\n    auth:\n      type: pat\n      pat_name_env: PULSE_UPDATE_TEST_NAME\n      pat_secret_env: PULSE_UPDATE_TEST_SECRET\n", srv.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PULSE_UPDATE_TEST_NAME", "fixture")
			t.Setenv("PULSE_UPDATE_TEST_SECRET", "fixture-secret")
			policy := fixtureManagedPolicy{state: managedpolicy.StateActive, remote: scenario != "managed remote disabled", allowed: map[string]bool{"pulse.definition.update": scenario != "managed capability denied", "pulse.metric.list": true}}
			opts := withSiteMutationConsent(t, Options{ConfigPath: configPath, HTTPClient: srv.Client(), managedPolicy: policy}, scenario != "denied")
			args := []string{"pulse", "definition", "update", "--id", "def", "--environment", "test", "--json"}
			switch scenario {
			case "measure":
				args = append(args, "--measure-field", "Net")
			case "invalid measure":
				args = append(args, "--measure-field", "Missing")
			case "clear description":
				args = append(args, "--description=")
			case "name and description":
				args = append(args, "--name", "Net revenue", "--description", "After returns")
			case "unchanged measure":
				args = append(args, "--measure-field", "Gross")
			case "unchanged":
				args = append(args, "--name", "Revenue")
			default:
				args = append(args, "--name", "New revenue")
			}
			var out bytes.Buffer
			metricIDs := func() string {
				t.Helper()
				var buf bytes.Buffer
				args := []string{"pulse", "metric", "list", "--environment", "test", "--definition-id", "def", "--all", "--json", "--full"}
				if code := Run(t.Context(), args, &buf, opts); code != 0 {
					t.Fatalf("metric inventory exit=%d: %s", code, &buf)
				}
				var o struct {
					Metrics []struct {
						LUID string `json:"luid"`
					} `json:"metrics"`
				}
				if err := json.Unmarshal(buf.Bytes(), &o); err != nil {
					t.Fatal(err)
				}
				ids := []string{}
				for _, m := range o.Metrics {
					ids = append(ids, m.LUID)
				}
				return strings.Join(ids, ",")
			}
			if scenario == "measure" && metricIDs() != "metric1,metric2" {
				t.Fatal("fixture missing original metrics")
			}
			if scenario == "measure" || scenario == "denied" || scenario == "managed remote disabled" {
				if exit := Run(t.Context(), append(append([]string{}, args...), "--preview"), &out, opts); exit != 0 || patches != 0 || !strings.Contains(out.String(), "preview") {
					t.Fatalf("preview exit/patches/output: %d/%d/%s", exit, patches, &out)
				}
				out.Reset()
			}
			exit := Run(t.Context(), args, &out, opts)
			if scenario == "measure" && metricIDs() != "metric1,metric2" {
				t.Fatal("metric identities changed")
			}
			switch scenario {
			case "revoked during revalidation":
				if exit == 0 || patches != 0 || !strings.Contains(out.String(), `"outcome":"not_attempted"`) {
					t.Fatalf("dispatch used stale consent: exit=%d patches=%d output=%s", exit, patches, &out)
				}
			case "stale", "denied", "managed remote disabled", "managed capability denied", "invalid measure":
				if exit == 0 || patches != 0 {
					t.Fatalf("exit/patches/output: %d/%d/%s", exit, patches, &out)
				}
			case "unchanged", "unchanged measure":
				if exit != 0 || patches != 0 || !strings.Contains(out.String(), "unchanged") {
					t.Fatalf("exit/patches/output: %d/%d/%s", exit, patches, &out)
				}
			case "altered readback", "wrong acknowledgement", "redirect":
				outcome := "confirmed"
				if scenario != "altered readback" {
					outcome = "unknown"
				}
				if exit == 0 || patches != 1 || !strings.Contains(out.String(), `"outcome":"`+outcome+`"`) || !strings.Contains(out.String(), `"resource":"def"`) {
					t.Fatalf("exit/patches/output: %d/%d/%s", exit, patches, &out)
				}
			default:
				if exit != 0 || patches != 1 || !strings.Contains(out.String(), "updated") {
					t.Fatalf("exit/patches/output: %d/%d/%s", exit, patches, &out)
				}
			}
		})
	}
}

func TestPulseUpdateProtectsCredentialsBeforeRetention(t *testing.T) {
	const pat = "synthetic-fixture-marker"
	const session = "synthetic-session-marker"
	const renewed = "synthetic-renewed-marker"
	for _, scenario := range []string{
		"old description", "repeated metadata preview", "repeated metadata apply", "nested key", "nested value", "escaped provider key", "input name", "id", "field identity", "readback",
		"validation id", "unexpected argument", "invalid environment", "config path", "configuration warning", "unknown flag", "help argument",
		"renewed read", "renewed resend", "retired token", "renewed id",
	} {
		t.Run(scenario, func(t *testing.T) {
			var signins, reads, writes int
			id := "def"
			name := "Revised"
			if scenario == "id" || scenario == "validation id" {
				id = pat
			}
			if scenario == "input name" {
				name = "prefix " + pat
			}
			if scenario == "renewed id" {
				id = renewed
			}
			if scenario == "renewed resend" {
				name = renewed
			}
			srv := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					signins++
					token := session
					if signins > 1 {
						token = renewed
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"credentials": map[string]any{"token": token, "site": map[string]string{"id": "site-1"}, "user": map[string]string{"id": "user-1"}}})
				case strings.Contains(r.URL.Path, "/datasources/ds"):
					_, _ = io.WriteString(w, `<tsResponse><datasource id="ds" name="Orders"><project id="p" name="Test"/></datasource></tsResponse>`)
				case strings.Contains(r.URL.Path, "read-metadata"):
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"fieldName": session, "fieldCaption": "Net", "fieldRole": "MEASURE", "dataType": "STRING"}, {"fieldName": "Date", "fieldRole": "DIMENSION", "dataType": "DATE"}}})
				case strings.HasPrefix(r.URL.Path, "/api/-/pulse/definitions/") && r.Method == "GET":
					reads++
					if (scenario == "renewed read" || scenario == "retired token" || scenario == "renewed id") && reads == 1 {
						w.WriteHeader(401)
						return
					}
					if scenario == "repeated metadata preview" || scenario == "repeated metadata apply" {
						fmt.Fprintf(w, `{"definition":{"metadata":{"description":%q},"metadata":{"id":"def","name":"Revenue"},"specification":{"datasource":{"id":"ds"}}}}`, pat)
						return
					}
					meta := map[string]any{"id": id, "name": "Revenue", "description": "Source"}
					spec := map[string]any{"datasource": map[string]string{"id": "ds"}, "basic_specification": map[string]any{"measure": map[string]string{"field": "Gross", "aggregation": "AGGREGATION_SUM"}, "time_dimension": map[string]string{"field": "Date"}}}
					switch scenario {
					case "old description":
						meta["description"] = "before " + pat
					case "nested key", "escaped provider key":
						spec[pat] = []any{}
					case "nested value":
						spec["future"] = []any{map[string]any{"more": "prefix " + session}}
					case "renewed read":
						meta["description"] = renewed
					case "retired token":
						meta["description"] = session
					}
					if writes > 0 {
						meta["name"] = name
						if scenario == "readback" {
							spec[session] = true
						}
					}
					response := map[string]any{"definition": map[string]any{"metadata": meta, "specification": spec}}
					if scenario == "escaped provider key" {
						data, err := json.Marshal(response)
						if err != nil {
							t.Error("could not encode fixture")
							return
						}
						_, _ = io.WriteString(w, strings.ReplaceAll(string(data), pat, `\u0073`+pat[1:]))
						return
					}
					_ = json.NewEncoder(w).Encode(response)
				case strings.HasPrefix(r.URL.Path, "/api/-/pulse/definitions/") && r.Method == "PATCH":
					writes++
					if scenario == "renewed resend" && writes == 1 {
						w.WriteHeader(401)
						_, _ = io.WriteString(w, `{"error":{"code":"401002","summary":"Rejected"}}`)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"definition": map[string]any{"metadata": map[string]string{"id": id}}})
				default:
					t.Error("unexpected fixture route")
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			p := filepath.Join(t.TempDir(), "config.yaml")
			if scenario == "config path" {
				p = filepath.Join(filepath.Dir(p), pat+".yaml")
			}
			if err := os.WriteFile(p, []byte(fmt.Sprintf("version: 1\nenvironments:\n  test:\n    url: %s\n    site_content_url: test\n    auth:\n      type: pat\n      pat_name_env: TEST_UPDATE_PAT_NAME\n      pat_secret_env: TEST_UPDATE_PAT_SECRET\n", srv.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_UPDATE_PAT_NAME", "synthetic-name-marker")
			t.Setenv("TEST_UPDATE_PAT_SECRET", pat)
			opts := withSiteMutationConsent(t, Options{ConfigPath: p, HTTPClient: srv.Client(), managedPolicy: fixtureManagedPolicy{state: managedpolicy.StateActive, remote: true, allowed: map[string]bool{"pulse.definition.update": true, "last": true}}}, true)
			if scenario == "configuration warning" {
				f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString("\n" + pat + ": ignored\nbenign_config_warning: ignored\n")
				if err != nil {
					t.Fatal(err)
				}
				if err = f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			env := "test"
			if scenario == "invalid environment" {
				env = pat
			}
			args := []string{"pulse", "definition", "update", "--environment", env, "--id", id, "--json"}
			switch scenario {
			case "old description", "repeated metadata preview":
				args = append(args, "--description=", "--preview")
			case "repeated metadata apply":
				args = append(args, "--description=")
			case "field identity":
				args = append(args, "--measure-field", "Net")
			case "validation id":
				args = append(args, "--name=")
			case "unexpected argument":
				args = append(args, "--name", name, pat)
			case "help argument":
				args = append(args, "--help", pat)
			case "unknown flag":
				args = append(args, "--preview="+pat, "--name", name)
			default:
				args = append(args, "--name", name)
			}
			var out bytes.Buffer
			code := Run(t.Context(), args, &out, opts)
			saved, err := os.ReadFile(filepath.Join(filepath.Dir(p), "last-result.json"))
			if scenario == "help argument" && os.IsNotExist(err) {
				if strings.Contains(out.String(), pat) || writes != 0 {
					t.Fatal("unchecked help arguments exposed or dispatch observed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var last bytes.Buffer
			if Run(t.Context(), []string{"last", "--full", "--json"}, &last, opts) != 0 {
				t.Fatal("could not replay last")
			}
			for _, token := range []string{pat, session, renewed} {
				if strings.Contains(out.String(), token) || bytes.Contains(saved, []byte(token)) || strings.Contains(last.String(), token) {
					t.Fatal("credential escaped into command output or saved history")
				}
			}
			if scenario == "configuration warning" {
				if code != 0 || writes != 1 || !strings.Contains(out.String(), "benign_config_warning") || !strings.Contains(last.String(), "benign_config_warning") {
					t.Fatal("expected successful safe warning")
				}
				return
			}
			if scenario == "renewed id" && (reads != 1 || signins != 2) {
				t.Fatal("renewed credential reached definition URL")
			}
			expected := 0
			if scenario == "readback" || scenario == "renewed resend" {
				expected = 1
			}
			if writes != expected || code == 0 {
				t.Fatalf("unsafe operation admitted: exit=%d writes=%d expected=%d", code, writes, expected)
			}
			if (scenario == "id" || scenario == "validation id") && reads != 0 {
				t.Fatal("protected identity reached definition URL")
			}
			if scenario == "readback" && (!strings.Contains(out.String(), `"outcome":"confirmed"`) || !strings.Contains(out.String(), `"resource":"def"`)) {
				t.Fatal("missing acknowledged safe target")
			}
		})
	}
}
