package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestPulsePullRejectsIncompleteOrMismatchedDetailBatchThroughCLI(t *testing.T) {
	first, second := pulseEfficiencyMetric(1), pulseEfficiencyMetric(2)
	for _, tc := range []struct {
		name, metrics string
	}{
		{"missing", first},
		{"duplicate", first + "," + first},
		{"unexpected", first + "," + pulseEfficiencyMetric(9)},
		{"different-definition", first + "," + strings.Replace(second, `"definition-1"`, `"different-definition"`, 1)},
		{"missing-specification", first + `,{"id":"metric-2","definition_id":"definition-1"}`},
		{"invalid-specification", first + `,{"id":"metric-2","definition_id":"definition-1","specification":{"measurement_period":{},"filters":[]}}`},
	} {
		for _, preview := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/preview=%t", tc.name, preview), func(t *testing.T) {
				batches := 0
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if diagnosticSignIn(w, r) {
						return
					}
					switch r.URL.Path {
					case "/api/-/pulse/definitions/definition-1":
						fmt.Fprint(w, `{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`)
					case "/api/-/pulse/definitions/definition-1/metrics":
						fmt.Fprint(w, `{"metrics":[{"id":"metric-1","is_default":true},{"id":"metric-2"}]}`)
					case "/api/-/pulse/metrics:batchGet":
						batches++
						fmt.Fprintf(w, `{"metrics":[%s]}`, tc.metrics)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer server.Close()
				options := pulseEfficiencyOptions(t, server)
				workspace := createNamedWorkspace(t, options.ConfigPath, "portable")
				args := []string{"pulse", "definition", "pull", "--id", "definition-1", "--workspace", "portable", "--json"}
				if preview {
					args = append(args, "--preview")
				}
				var output bytes.Buffer
				code := app.Run(t.Context(), args, &output, options)
				if code == 0 || batches != 1 {
					t.Fatalf("code=%d batches=%d output=%s", code, batches, &output)
				}
				requirePullIdentityArtifacts(t, workspace, "pulse-definition", 0)
			})
		}
	}
}

func TestPulsePullBatchResponseAndBundleBoundsThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		metrics, pageSize, bytesPerMetric int
		wantSuccess                       bool
	}{
		{"valid-batch-above-single-response-bound", 2, 2, 5 * 1024 * 1024, true},
		{"accumulated-bundle-above-32MiB", 5, 1, 7 * 1024 * 1024, false},
		{"indentation-exceeds-32MiB", 1000, 100, 33290, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batches := 0
			var seed atomic.Bool
			padding := strings.Repeat("x", tc.bytesPerMetric)
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch r.URL.Path {
				case "/api/-/pulse/definitions/definition-1":
					fmt.Fprint(w, `{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`)
				case "/api/-/pulse/definitions/definition-1/metrics":
					start := 0
					if token := r.URL.Query().Get("page_token"); token != "" {
						var err error
						start, err = strconv.Atoi(token)
						if err != nil {
							t.Error(err)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
					}
					end := min(start+tc.pageSize, tc.metrics)
					rows := []map[string]any{}
					for i := start; i < end; i++ {
						rows = append(rows, map[string]any{"id": fmt.Sprintf("metric-%d", i+1), "is_default": i == 0})
					}
					response := map[string]any{"metrics": rows}
					if end < tc.metrics {
						response["next_page_token"] = strconv.Itoa(end)
					}
					json.NewEncoder(w).Encode(response)
				case "/api/-/pulse/metrics:batchGet":
					batches++
					var request struct {
						IDs []string `json:"metric_ids"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					rows := []map[string]any{}
					extension := padding
					if seed.Load() {
						extension = ""
					}
					for _, id := range request.IDs {
						rows = append(rows, map[string]any{"id": id, "definition_id": "definition-1", "specification": map[string]any{"measurement_period": map[string]any{"granularity": "GRANULARITY_BY_DAY", "last_n": 7}, "filters": []any{}, "provider_extension": extension}})
					}
					json.NewEncoder(w).Encode(map[string]any{"metrics": rows})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			options := pulseEfficiencyOptions(t, server)
			workspace := createNamedWorkspace(t, options.ConfigPath, "portable")
			var output bytes.Buffer
			args := []string{"pulse", "definition", "pull", "--id", "definition-1", "--workspace", "portable", "--json"}
			code := app.Run(t.Context(), append(args, "--preview"), &output, options)
			if (code == 0) != tc.wantSuccess || batches != (tc.metrics+tc.pageSize-1)/tc.pageSize {
				t.Fatalf("code=%d batches=%d output=%s", code, batches, &output)
			}
			if !tc.wantSuccess && !strings.Contains(output.String(), "32 MiB") {
				t.Fatalf("missing bundle bound diagnostic: %s", &output)
			}
			requirePullIdentityArtifacts(t, workspace, "pulse-definition", 0)
			if tc.wantSuccess {
				runGroupOneCLI(t, options, args...)
				requirePullIdentityArtifacts(t, workspace, "pulse-definition", 1)
				return
			}

			// Install a smaller bundle before repeating the oversized request without preview.
			seed.Store(true)
			runGroupOneCLI(t, options, args...)
			seed.Store(false)
			target := requirePullIdentityArtifacts(t, workspace, "pulse-definition", 1)[0]
			path := filepath.Join(target, "bundle.json")
			prior, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			output.Reset()
			if code := app.Run(t.Context(), args, &output, options); code == 0 || !strings.Contains(output.String(), "32 MiB") {
				t.Fatalf("expected bundle size rejection, code=%d output=%s", code, &output)
			}
			if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, prior) {
				t.Fatalf("prior bundle changed after size rejection: %v", err)
			}
		})
	}
}

func TestPulsePullRejectsContradictoryInventoryThroughCLI(t *testing.T) {
	first, second := pulseEfficiencyMetric(1), pulseEfficiencyMetric(2)
	for _, tc := range []struct {
		name, total, details string
	}{
		{"missing variant", `"total_metrics":"3",`, first + "," + second},
		{"extra variant", `"total_metrics":"1",`, first + "," + second},
		{"default disagreement", "", strings.Replace(first, `"is_default":true`, `"is_default":false`, 1) + "," + second},
		{"two defaults", "", first + "," + strings.Replace(second, `"is_default":false`, `"is_default":true`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var changed atomic.Bool
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				total, details := "", strings.Replace(first, `"is_default":true,`, "", 1)+","+second
				if changed.Load() {
					total, details = tc.total, tc.details
				}
				switch r.URL.Path {
				case "/api/-/pulse/definitions/definition-1":
					fmt.Fprintf(w, `{%s"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`, total)
				case "/api/-/pulse/definitions/definition-1/metrics":
					fmt.Fprint(w, `{"metrics":[{"id":"metric-1","is_default":true},{"id":"metric-2"}]}`)
				case "/api/-/pulse/metrics:batchGet":
					fmt.Fprintf(w, `{"metrics":[%s]}`, details)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			options := pulseEfficiencyOptions(t, server)
			workspace := createNamedWorkspace(t, options.ConfigPath, "portable")
			args := []string{"pulse", "definition", "pull", "--id", "definition-1", "--workspace", "portable", "--json"}
			runGroupOneCLI(t, options, args...)
			path := filepath.Join(requirePullIdentityArtifacts(t, workspace, "pulse-definition", 1)[0], "bundle.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			changed.Store(true)
			for _, flag := range []string{"--preview", "--overwrite"} {
				var output bytes.Buffer
				if code := app.Run(t.Context(), append(args, flag), &output, options); code == 0 || !strings.Contains(output.String(), "pulse.definition.pull.incomplete") {
					t.Errorf("%s code=%d output=%s", flag, code, &output)
				}
				if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
					t.Fatalf("%s failed to preserve bundle: %v", flag, err)
				}
			}
		})
	}
}
