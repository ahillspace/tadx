package app_test

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlowNamesWithFilterDelimiters(t *testing.T) {
	for _, name := range []string{"Sales, Ops", "Sales & Ops"} {
		t.Run(name, func(t *testing.T) {
			fixture := projectSelectorFixture(t)
			flow := fmt.Sprintf(`<flow id="flow-1" name="%s" fileType="tfl"><project id="project-1" name="Operations"/><owner id="user-1"/></flow>`, html.EscapeString(name))
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/flows"):
					if filter := r.URL.Query().Get("filter"); filter != "projectId:eq:project-1" {
						t.Errorf("unexpected flow filter %q", filter)
					}
					page := r.URL.Query().Get("pageNumber")
					item := `<flow id="other" name="Other"><project id="project-1"/></flow>`
					if page == "2" {
						item = flow
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%s" pageSize="1" totalAvailable="2"/><flows>%s</flows></tsResponse>`, page, item)
				case strings.HasSuffix(r.URL.Path, "/flows/flow-1"):
					_, _ = fmt.Fprint(w, "<tsResponse>"+flow+"</tsResponse>")
				default:
					fixture(w, r)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			code, doc := resultContractJSON(t, []string{"content", "flow", "inspect", "--env", "test", "--name", name, "--project-id", "project-1"}, options)
			if code != 0 || contractObject(t, doc["flow"])["luid"] != "flow-1" {
				t.Errorf("inspect exit=%d result=%v", code, doc)
			}
			for _, tc := range []struct {
				filename     string
				overwrite    bool
				wantConflict bool
				wantExisting string
			}{
				{name + " New", false, false, ""},
				{strings.ToUpper(name), false, true, ""},
				{strings.ToUpper(name), true, false, "flow-1"},
			} {
				file := filepath.Join(t.TempDir(), tc.filename+".tfl")
				if err := os.WriteFile(file, []byte(`{"flow":"daily"}`), 0600); err != nil {
					t.Fatal(err)
				}
				args := []string{"content", "flow", "publish", "--env", "test", "--file", file, "--project-id", "project-1", "--preview", "--full"}
				if tc.overwrite {
					args = append(args, "--overwrite")
				}
				code, doc := resultContractJSON(t, args, options)
				if tc.wantConflict {
					if code == 0 || contractObject(t, doc["error"])["id"] != "flow.publish.conflict" {
						t.Errorf("expected conflict, got %v", doc)
					}
					continue
				}
				if code != 0 {
					t.Fatalf("publish exit=%d result=%v", code, doc)
				}
				plan := contractObject(t, doc["plan"])
				target := contractObject(t, plan["target"])
				existing, _ := target["existing_flow_luid"].(string)
				if existing != tc.wantExisting || plan["flow_name"] != tc.filename {
					t.Errorf("unexpected publish plan %v", plan)
				}
			}
		})
	}
}
