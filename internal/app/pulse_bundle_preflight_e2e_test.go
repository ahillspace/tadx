package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

const preflightDefinition = `{"metadata":{"id":"source-definition","name":"Revenue","description":"Portable"},"specification":{"datasource":{"id":"source-ds"},"basic_specification":{"measure":{"field":"Revenue","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"Order Date"},"filters":[]},"is_running_total":false,"temporality":"TEMPORALITY_OVER_TIME"},"extension_options":{"allowed_dimensions":["Region"],"allowed_granularities":["GRANULARITY_BY_DAY","GRANULARITY_BY_MONTH"]},"representation_options":{"type":"NUMBER_FORMAT_TYPE_NUMBER","sentiment_type":"SENTIMENT_TYPE_UP_IS_GOOD"},"insights_options":{"show_insights":true,"settings":[]},"comparisons":{"comparisons":[]},"datasource_goals":[],"related_links":[],"certification":{"is_certified":false}}`

type pulsePreflightFixture struct {
	options                  app.Options
	directory                string
	args                     []string
	requests, signins, posts atomic.Int32
	deny                     atomic.Bool
}

func newPulsePreflightFixture(t *testing.T) *pulsePreflightFixture {
	t.Helper()
	return pullPulsePreflightFixture(t, preflightDefinition, "")
}

func pullPulsePreflightFixture(t *testing.T, definition, comparison string) *pulsePreflightFixture {
	t.Helper()
	fixture := &pulsePreflightFixture{}
	specs := []string{
		`{"measurement_period":{"granularity":"GRANULARITY_BY_MONTH","range":"RANGE_CURRENT_PARTIAL"},"filters":[]}`,
		`{"measurement_period":{"granularity":"GRANULARITY_BY_DAY","range":"RANGE_LAST_N","last_n":17,"offset":3},"filters":[{"field":"Region","operator":"OPERATOR_NOT_EQUAL","categorical_values":[{"string_value":"West"},{"null_value":"NULL_VALUE"}],"include_null":true}]}`,
	}
	if comparison != "" {
		specs[1] = strings.Replace(specs[1], `"measurement_period":`, `"comparison":`+comparison+`,"measurement_period":`, 1)
	}
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.requests.Add(1)
		if r.Method == http.MethodPost {
			fixture.posts.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/auth/signin") {
			fixture.signins.Add(1)
		}
		if fixture.deny.Load() {
			http.Error(w, "preflight must finish locally", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/api/3.29/auth/signin":
			io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case "/api/-/pulse/definitions/source-definition":
			io.WriteString(w, definition)
		case "/api/-/pulse/definitions/source-definition/metrics":
			io.WriteString(w, `{"metrics":[{"id":"source-default","definition_id":"source-definition","is_default":true},{"id":"source-variant","definition_id":"source-definition","is_default":false}]}`)
		case "/api/-/pulse/definitions/second-definition":
			io.WriteString(w, strings.NewReplacer("source-definition", "second-definition", "source-ds", "second-ds", `"name":"Revenue"`, `"name":"Regional"`, `"filters":[]`, regionalFilters).Replace(preflightDefinition))
		case "/api/-/pulse/definitions/second-definition/metrics":
			io.WriteString(w, `{"metrics":[{"id":"second-default","definition_id":"second-definition","is_default":true}]}`)
		case "/api/-/pulse/metrics:batchGet":
			var request struct {
				IDs []string `json:"metric_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				return
			}
			if len(request.IDs) == 1 && request.IDs[0] == "second-default" {
				fmt.Fprintf(w, `{"metrics":[{"id":"second-default","definition_id":"second-definition","site_id":"site-1","is_default":true,"specification":%s}]}`, specs[0])
				return
			}
			fmt.Fprintf(w, `{"metrics":[{"id":"source-default","definition_id":"source-definition","site_id":"site-1","is_default":true,"specification":%s},{"id":"source-variant","definition_id":"source-definition","site_id":"site-1","is_default":false,"specification":%s}]}`, specs[0], specs[1])
		case "/api/3.29/sites/site-1/datasources/destination-ds":
			io.WriteString(w, `<tsResponse><datasource id="destination-ds" name="Orders"><project id="project-1" name="Test"/></datasource></tsResponse>`)
		case "/api/3.29/sites/site-1/datasources/other-ds":
			io.WriteString(w, `<tsResponse><datasource id="other-ds" name="Returns"><project id="project-1" name="Test"/></datasource></tsResponse>`)
		case "/api/v1/vizql-data-service/read-metadata":
			io.WriteString(w, `{"data":[{"fieldName":"Profit","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Revenue","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Order Date","dataType":"DATE","fieldRole":"DIMENSION"},{"fieldName":"Region","fieldCaption":"Area","dataType":"STRING","fieldRole":"DIMENSION"}]}`)
		default:
			t.Errorf("unexpected fixture request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	fixture.options = pulseEfficiencyOptions(t, server)
	workspace := createNamedWorkspace(t, fixture.options.ConfigPath, "portable")
	var out bytes.Buffer
	if code := app.Run(context.Background(), []string{"pulse", "definition", "pull", "--id", "source-definition", "--workspace", "portable"}, &out, fixture.options); code != 0 {
		t.Fatalf("pull=%d %s", code, out.String())
	}
	paths, err := filepath.Glob(filepath.Join(workspace, "artifacts", "pulse-definition", "*", "bundle.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("bundlepaths=%v err=%v", paths, err)
	}
	fixture.directory = filepath.Dir(paths[0])
	relative, err := filepath.Rel(workspace, fixture.directory)
	if err != nil {
		t.Fatal(err)
	}
	fixture.args = []string{"pulse", "definition", "publish", "--artifact", filepath.ToSlash(relative), "--workspace", "portable", "--environment", "test", "--datasource-map", "source-ds=destination-ds"}
	fixture.requests.Store(0)
	fixture.posts.Store(0)
	fixture.signins.Store(0)
	return fixture
}

func TestPulseBundleInvalidSavedSemanticsRejectBeforeAuthenticationThroughCLI(t *testing.T) {
	cases := []struct {
		name       string
		variant    func(map[string]any)
		metric     func(map[string]any)
		definition func(map[string]any)
		period     map[string]any
		diagnostic string
	}{
		{name: "multiple_defaults", variant: func(metric map[string]any) { metric["is_default"] = true }, diagnostic: "at most one default metric"},
		{name: "later_metric_categorical_values_string", metric: func(spec map[string]any) { spec["filters"].([]any)[0].(map[string]any)["categorical_values"] = "West" }},
		{name: "later_metric_include_null_string", metric: func(spec map[string]any) { spec["filters"].([]any)[0].(map[string]any)["include_null"] = "true" }},
		{name: "later_metric_period_range_array", metric: func(spec map[string]any) {
			spec["measurement_period"].(map[string]any)["range"] = []any{"RANGE_LAST_N"}
		}},
		{name: "later_metric_last_n_string", metric: func(spec map[string]any) { spec["measurement_period"].(map[string]any)["last_n"] = "17" }},
		{name: "later_metric_config_missing", period: map[string]any{}, diagnostic: "metric.measurement_period requires a saved period configuration"},
		{name: "later_metric_config_offset_only", period: map[string]any{"offset": 0}, diagnostic: "metric.measurement_period requires a saved period configuration"},
		{name: "later_metric_config_last_n_only", period: map[string]any{"last_n": 17}, diagnostic: "metric.measurement_period requires a saved period configuration"},
		{name: "later_metric_config_combined_metadata", period: map[string]any{"offset": 0, "last_n": 17}, diagnostic: "metric.measurement_period requires a saved period configuration"},
		{name: "later_metric_config_null_extension", period: map[string]any{"saved_custom_period": nil}, diagnostic: "metric.measurement_period requires a saved period configuration"},
		{name: "definition_invalid_aggregation", definition: func(def map[string]any) {
			def["specification"].(map[string]any)["basic_specification"].(map[string]any)["measure"].(map[string]any)["aggregation"] = "AGGREGATION_UNSUPPORTED"
		}},
		{name: "definition_running_total_latest_point", diagnostic: "is_running_total: running total requires SUM aggregation and OVER_TIME temporality", definition: func(def map[string]any) {
			spec := def["specification"].(map[string]any)
			spec["is_running_total"] = true
			spec["temporality"] = "TEMPORALITY_LATEST_POINT_IN_TIME"
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPulsePreflightFixture(t)
			path := filepath.Join(fixture.directory, "bundle.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var bundle map[string]any
			if err := json.Unmarshal(data, &bundle); err != nil {
				t.Fatal(err)
			}
			variant := bundle["metrics"].([]any)[1].(map[string]any)
			if test.variant != nil {
				test.variant(variant)
			}
			if test.metric != nil {
				test.metric(variant["specification"].(map[string]any))
			}
			if test.period != nil {
				period := map[string]any{"granularity": "GRANULARITY_BY_DAY", "range": "RANGE_BY_CONFIG"}
				for key, value := range test.period {
					period[key] = value
				}
				variant["specification"].(map[string]any)["measurement_period"] = period
			}
			if test.definition != nil {
				definition := bundle["definition"].(map[string]any)
				test.definition(definition)
				resource, err := json.Marshal(definition)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fixture.directory, "resource.json"), resource, 0600); err != nil {
					t.Fatal(err)
				}
			}
			data, err = json.Marshal(bundle)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			fixture.deny.Store(true)
			for _, preview := range []bool{true, false} {
				t.Run(fmt.Sprintf("preview_%t", preview), func(t *testing.T) {
					fixture.requests.Store(0)
					fixture.signins.Store(0)
					fixture.posts.Store(0)
					args := append([]string(nil), fixture.args...)
					if preview {
						args = append(args, "--preview")
					}
					var out bytes.Buffer
					code := app.Run(context.Background(), args, &out, fixture.options)
					if code == 0 || fixture.requests.Load() != 0 || fixture.signins.Load() != 0 || fixture.posts.Load() != 0 {
						t.Fatalf("code=%d requests=%d signins=%d POSTs=%d output=%s", code, fixture.requests.Load(), fixture.signins.Load(), fixture.posts.Load(), out.String())
					}
					if test.diagnostic != "" && !strings.Contains(out.String(), test.diagnostic) {
						t.Fatalf("missing diagnostic %q: %s", test.diagnostic, out.String())
					}
				})
			}
		})
	}
}

func TestPulseBundleSupportedPeriodAndNullValuesPreviewThroughCLI(t *testing.T) {
	fixture := newPulsePreflightFixture(t)
	fixture.options = withSiteMutationConsent(t, fixture.options, false)
	var out bytes.Buffer
	if code := app.Run(context.Background(), append(fixture.args, "--preview"), &out, fixture.options); code != 0 {
		t.Fatalf("valid preview=%d %s", code, out.String())
	}
	if fixture.signins.Load() != 1 || !strings.Contains(out.String(), "source-variant") {
		t.Fatalf("signins%d output%s", fixture.signins.Load(), out.String())
	}
}

func TestPulseBundleDestinationFieldsThroughCLI(t *testing.T) {
	const override = `{"comparison_period_override":[{"comparison_time":{"field":"Missing"},"reference_time":{"field":"Order Date"}}]}`
	const nested = `{"nestedComparison":{"compare_config":` + override + `}}`
	for _, tt := range []struct {
		name, original, replacement, metricComparison, want string
	}{
		{"goal measure", `"datasource_goals":[]`, `"datasource_goals":[{"basic_specification":{"measure":{"field":"Missing"}}}]`, "", "Missing"},
		{"padded goal measure", `"datasource_goals":[]`, `"datasource_goals":[{"basic_specification":{"measure":{"field":"Revenue "}}}]`, "", "exact field ID"},
		{"goal date", `"datasource_goals":[]`, `"datasource_goals":[{"basic_specification":{"time_dimension":{"field":"Region"}}}]`, "", "expected"},
		{"threshold filter", `"datasource_goals":[]`, `"datasource_goals":[{"threshold_basic_specification":{"filters":[{"field":"Missing","operator":"OPERATOR_EQUAL","categorical_values":[]}]}}]`, "", "Missing"},
		{"row identifier", `"representation_options":{`, `"representation_options":{"row_level_id_field":{"identifier_col":"Missing"},`, "", "Missing"},
		{"row name caption", `"representation_options":{`, `"representation_options":{"row_level_name_field":{"name_col":"Area"},`, "", "Area"},
		{"nested row identifier", `"representation_options":{`, `"representation_options":{"nestedRowLevelIDField":{"identifier_col":"Missing"},`, "", "Missing"},
		{"nested row name", `"representation_options":{`, `"representation_options":{"nestedRowLevelNameField":{"name_col":"Missing"},`, "", "Missing"},
		{"row fields", `"representation_options":{`, `"representation_options":{"row_level_id_field":{"identifier_col":"Revenue","identifier_label":"Sales"},"row_level_name_field":{"name_col":"Region"},`, "", ""},
		{"calendar caption", `"extension_options":{`, `"extension_options":{"custom_calendar":{"year_field":"Area"},`, "", "Area"},
		{"definition override", `"comparisons":[]`, `"comparisons":[{"compare_config":` + override + `}]`, "", "Missing"},
		{"nested override", `"comparisons":[]`, `"comparisons":[` + nested + `]`, "", "Missing"},
		{"root nested override", `"comparisons":[]`, `"comparisons":[],"nestedComparison":` + nested, "", "Missing"},
		{"metric reference", "", "", `{"comparison_period_override":[{"reference_time":{"field":"Missing"}}]}`, "Missing"},
		{"inherited and opaque", `"datasource_goals":[]`, `"datasource_goals":[{"basic_specification":{"measure":{"aggregation":"AGGREGATION_SUM"}},"threshold_basic_specification":{"time_dimension":{"field":"Order Date"}},"future":{"field":"Missing"}}]`, strings.ReplaceAll(override, "Missing", "Order Date"), ""},
		{"calendar", `"extension_options":{`, `"extension_options":{"custom_calendar":{"reference_date_field":"Order Date","year_field":"Revenue","month_name_field":"Region","quarter_field":"","future_field":{}},`, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := pullPulsePreflightFixture(t, strings.Replace(preflightDefinition, tt.original, tt.replacement, 1), tt.metricComparison)
			for _, preview := range []bool{true, false} {
				args := append(fixture.args, "--full")
				if preview {
					args = append(args, "--preview")
				}
				var out bytes.Buffer
				code := app.Run(t.Context(), args, &out, fixture.options)
				if tt.want == "" {
					if code != 0 {
						t.Fatalf("valid preview=%d %s", code, out.String())
					}
					break
				}
				if code == 0 || !strings.Contains(out.String(), tt.want) || !strings.Contains(out.String(), "no objects were created") {
					t.Errorf("preview=%t code=%d want=%s output=%s", preview, code, tt.want, out.String())
				}
			}
		})
	}
}

func TestPulsePublishBatchPreparesMappedBundlesBeforeDispatch(t *testing.T) {
	f := newPulsePreflightFixture(t)
	args := []string{"pulse", "definition", "publish", "--workspace", "portable", "--environment", "test", "--json"}
	const first = `[{"id":"source-definition","datasource-map":["source-ds=destination-ds"]},`
	f.deny.Store(true)
	for _, tc := range []struct{ name, second, want string }{
		{"name", `{"artifact-name":"Revenue","datasource-map":["source-ds=destination-ds"]}`, "duplicates batch item 1"},
		{"path", fmt.Sprintf(`{"artifact":%q,"datasource-map":["source-ds=destination-ds"]}`, filepath.ToSlash(filepath.Join("artifacts", "pulse-definition", filepath.Base(f.directory)))), "duplicates batch item 1"},
		{"mapping", `{"artifact-name":"Revenue","datasource-map":["unrelated=destination-ds"]}`, "pulse.definition.publish.mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := append(args, "--batch-file", writePullIdentityBatch(t, first+tc.second+"]"))
			f.requests.Store(0)
			for _, flags := range [][]string{{"--preview"}, nil} {
				var out bytes.Buffer
				code := app.Run(t.Context(), append(batch, flags...), &out, f.options)
				if code != 2 || f.requests.Load() != 0 || !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "batch item 2") {
					t.Fatalf("flags=%v code=%d requests=%d output=%s", flags, code, f.requests.Load(), out.String())
				}
			}
		})
	}
	f.deny.Store(false)
	rows := first + `{"id":"source-definition","datasource-map":["source-ds=other-ds"]}]`
	var out bytes.Buffer
	code := app.Run(t.Context(), append(args, "--preview", "--batch-file", writePullIdentityBatch(t, rows)), &out, f.options)
	var result struct {
		Succeeded int
		Items     []struct {
			Result struct {
				Plan struct {
					Destination string `json:"destination_datasource_luid"`
				}
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || code != 0 || result.Succeeded != 2 || len(result.Items) != 2 || result.Items[0].Result.Plan.Destination != "destination-ds" || result.Items[1].Result.Plan.Destination != "other-ds" {
		t.Fatalf("code=%d output=%s", code, out.String())
	}
}

const regionalFilters = `"filters":[{"field":"Region","operator":"OPERATOR_EQUAL","categorical_values":[{"string_value":"East"},{"string_value":"West"}]}]`

func TestPulsePublishBatchMappedSpecifications(t *testing.T) {
	const rows = `[{"id":"source-definition","datasource-map":["source-ds=destination-ds"]},{"id":"second-definition","datasource-map":["second-ds=destination-ds"]}]`
	first := strings.Replace(preflightDefinition, `"filters":[]`, regionalFilters, 1)
	for _, tc := range []struct {
		name, definition string
		conflict         bool
	}{
		{"equivalent", first, true},
		{"normalized", strings.NewReplacer(
			"TEMPORALITY_OVER_TIME", "TEMPORALITY_UNSPECIFIED",
			`"categorical_values":[{"string_value":"East"},{"string_value":"West"}]`,
			`"include_null":false,"values":["East","West"],"categorical_values":[{"string_value":"West"},{"string_value":"East"}]`,
		).Replace(first), true},
		{"implicit defaults", strings.Replace(first, `,"is_running_total":false,"temporality":"TEMPORALITY_OVER_TIME"`, "", 1), true},
		{"different running total", strings.Replace(first, `"is_running_total":false`, `"is_running_total":true`, 1), false},
		{"different temporality", strings.Replace(first, "TEMPORALITY_OVER_TIME", "TEMPORALITY_LATEST_POINT_IN_TIME", 1), false},
		{"additional specification", strings.Replace(first, `"is_running_total":false`, `"abstract_query_specification":{"abstract_query_string":"query"}`, 1), false},
		{"different measure", strings.Replace(first, `"field":"Revenue"`, `"field":"Profit"`, 1), false},
		{"different filter", strings.Replace(first, "East", "North", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := pullPulsePreflightFixture(t, tc.definition, "")
			var out bytes.Buffer
			if code := app.Run(t.Context(), []string{"pulse", "definition", "pull", "--id", "second-definition", "--workspace", "portable"}, &out, f.options); code != 0 {
				t.Fatalf("pull=%d %s", code, out.String())
			}
			args := []string{"pulse", "definition", "publish", "--workspace", "portable", "--environment", "test", "--json", "--batch-file", writePullIdentityBatch(t, rows)}
			f.deny.Store(tc.conflict)
			for _, flags := range [][]string{{"--preview"}, nil} {
				out.Reset()
				f.requests.Store(0)
				code := app.Run(t.Context(), append(args, flags...), &out, f.options)
				if !tc.conflict {
					var result struct{ Succeeded int }
					if err := json.Unmarshal(out.Bytes(), &result); err != nil || code != 0 || result.Succeeded != 2 {
						t.Fatalf("preview=%d %s", code, out.String())
					}
					break
				}
				if code != 2 || f.requests.Load() != 0 || !strings.Contains(out.String(), "duplicates batch item 1") {
					t.Errorf("flags=%v code=%d requests=%d output=%s", flags, code, f.requests.Load(), out.String())
				}
			}
		})
	}
}
