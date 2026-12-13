package app_test

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestLabelReadResults(t *testing.T) {
	for _, projection := range []string{"--full=false", "--full"} {
		t.Run(projection, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if catalogMetadataSignIn(w, r) {
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
				switch r.URL.Path {
				case "/api/3.29/sites/site-1/labelValues/Warning":
					io.WriteString(w, "<tsResponse>"+valueFixture+"</tsResponse>")
				case "/api/3.29/sites/site-1/labels/label-1":
					io.WriteString(w, "<tsResponse>"+labelFixtureBefore+"</tsResponse>")
				case "/api/3.29/sites/site-1/labelValues/Missing", "/api/3.29/sites/site-1/labels/missing":
					w.Header().Set("X-Tableau-Request-Id", "missing-request")
					w.WriteHeader(http.StatusNotFound)
					io.WriteString(w, `<tsResponse><error code="404030"><summary>Not found</summary></error></tsResponse>`)
				default:
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			opts := catalogMetadataOptions(t, server, false)
			code, doc := resultContractJSON(t, []string{"admin", "label-value", "inspect", "--name", "Warning", "--name", "Missing", "--env", "production", projection}, opts)
			items, _ := doc["items"].([]any)
			if code != 1 || len(items) != 2 || doc["succeeded"] != float64(1) || doc["failed"] != float64(1) {
				t.Fatalf("exit=%d batch=%v", code, doc)
			}
			success := contractObject(t, contractObject(t, items[0])["result"])
			failure := contractObject(t, items[1])
			detail := contractObject(t, failure["error"])
			if success["status"] != "inspected" || contractObject(t, success["item"])["name"] != "Warning" {
				t.Fatalf("lost successful row: %v", success)
			}
			if _, present := failure["result"]; present || detail["id"] != "admin.label.value.inspect.failed" || detail["tableau_request_id"] != "missing-request" {
				t.Errorf("failed row: %v", failure)
			}

			for _, id := range []string{"missing", "label-1"} {
				code, doc := resultContractJSON(t, []string{"catalog", "label", "inspect", "--id", id, "--type", "table", "--target-id", "wrong-target", "--env", "production", projection}, opts)
				output := contractObject(t, doc["output"])
				detail := contractObject(t, doc["error"])
				if _, present := output["item"]; code != 1 || present || output["status"] != "failed" || detail["id"] != "content.label.inspect.failed" {
					t.Errorf("%s exit=%d output=%v", id, code, doc)
				}
				if id == "missing" && detail["tableau_request_id"] != "missing-request" {
					t.Errorf("missing request ID: %v", detail)
				}
			}
		})
	}
}

func TestAdminLabelListUnavailableVersusEmpty(t *testing.T) {
	for _, kind := range []string{"category", "value"} {
		t.Run(kind, func(t *testing.T) {
			empty := "<tsResponse><labelCategoryList/></tsResponse>"
			if kind == "value" {
				empty = "<tsResponse><labelValueList/></tsResponse>"
			}
			var denied atomic.Bool
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if catalogMetadataSignIn(w, r) {
					return
				}
				if denied.Load() {
					w.Header().Set("X-Tableau-Request-Id", "denied-request")
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `<tsResponse><error code="403004"><summary>Forbidden</summary></error></tsResponse>`)
					return
				}
				io.WriteString(w, empty)
			}))
			defer server.Close()
			opts := catalogMetadataOptions(t, server, false)
			for _, projection := range []string{"--full=false", "--full"} {
				args := []string{"admin", "label-" + kind, "list", "--env", "production", projection}
				denied.Store(true)
				code, doc := resultContractJSON(t, args, opts)
				detail := contractObject(t, doc["error"])
				if _, present := doc["output"]; code != 1 || present || detail["id"] != "admin.label."+kind+".list.failed" || detail["tableau_request_id"] != "denied-request" {
					t.Errorf("unavailable exit=%d output=%v", code, doc)
				}
				denied.Store(false)
				code, doc = resultContractJSON(t, args, opts)
				if code != 0 || doc["status"] != "listed" || doc["total"] != float64(0) || doc["returned"] != float64(0) {
					t.Errorf("empty exit=%d output=%v", code, doc)
				}
			}
		})
	}
}
