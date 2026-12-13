package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/jobmonitor"
)

func TestDatasourcePublishReturnedIdentity(t *testing.T) {
	file := filepath.Join(t.TempDir(), "Sales.tds")
	if err := os.WriteFile(file, []byte("<datasource/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, id, name, project string
		complete                 bool
	}{
		{"other name", "created-1", "Other", "project-1", true},
		{"other project", "created-1", "Sales", "project-2", true},
		{"missing id", "", "Sales", "project-1", false},
		{"missing name", "created-1", "", "project-1", false},
		{"missing project", "created-1", "Sales", "", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var posts atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><projects><project id="project-1" name="Analytics"/></projects></tsResponse>`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/datasources"):
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><datasources/></tsResponse>`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/datasources"):
					posts.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "publish-request")
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `<tsResponse><datasource id="%s" name="%s" contentUrl="assigned"><project id="%s"/></datasource></tsResponse>`, tc.id, tc.name, tc.project)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runtime, _ := datasourceLifecycleRuntime(t, server)
			opts := withSiteMutationConsent(t, Options{ConfigPath: runtime.configPath, HTTPClient: server.Client(), JobDirectory: runtime.jobDirectory}, true)
			args := []string{"content", "datasource", "publish", "--file", file, "--create", "--environment", "production", "--project-id", "project-1", "--json", "--full"}
			var out strings.Builder
			if exit := Run(t.Context(), args, &out, opts); exit != 1 || posts.Load() != 1 {
				t.Fatalf("exit=%d posts=%d output=%s", exit, posts.Load(), out.String())
			}
			var got struct {
				Error struct {
					ID, Phase, Outcome string
					Retryable          *bool
				}
				Output datasourceops.PublishOutput
			}
			if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
				t.Fatal(err)
			}
			status, verification, phase, outcome, errorID := "unknown", "", "submission", "unknown", "datasource.publish.outcome_unknown"
			if tc.complete {
				status, verification, phase, outcome, errorID = "succeeded", "destination_mismatch", "verification", "confirmed", "datasource.publish.destination_unavailable"
			}
			if got.Error.ID != errorID || got.Error.Phase != phase || got.Error.Outcome != outcome || got.Error.Retryable == nil || *got.Error.Retryable {
				t.Errorf("unexpected error: %s", out.String())
			}
			result := got.Output.Result
			if result == nil || result.Status != status || result.Verification != verification || result.TableauRequestID != "publish-request" {
				t.Fatalf("result = %+v", result)
			}
			if result.DatasourceLUID != tc.id || result.DatasourceName != tc.name || result.ProjectLUID != tc.project || (tc.complete && result.ContentURL != "assigned") {
				t.Fatalf("result = %+v", result)
			}
			store := jobmonitor.Store{Directory: runtime.jobDirectory}
			receipt, err := store.ReadPath(result.ReceiptPath)
			if err != nil {
				t.Fatal(err)
			}
			if receipt.Observation.Status != status || receipt.Verification != verification || receipt.Observation.ResourceID != tc.id || receipt.Observation.RequestID != "publish-request" {
				t.Fatalf("receipt = %+v", receipt)
			}
		})
	}
}
