package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestProjectMutationFailureReceiptThroughCLI(t *testing.T) {
	for _, operation := range []string{"update", "move", "delete"} {
		for _, tc := range []struct {
			name                         string
			httpStatus                   int
			body, phase, outcome, status string
		}{
			{"refused", http.StatusForbidden, "", "submission", "not_applied", ""},
			{"gateway", http.StatusBadGateway, "", "submission", "unknown", "unknown"},
			{"wrong identity", http.StatusOK, `<tsResponse><project id="other" name="Elsewhere"/></tsResponse>`, "submission", "unknown", "unknown"},
			{"mismatched settings", http.StatusOK, `<tsResponse><project id="source" name="Observed" parentProjectId="observed-parent"/></tsResponse>`, "verification", "confirmed", "partial"},
		} {
			if operation == "delete" && tc.name == "mismatched settings" {
				continue
			}
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				reads, writes := 0, 0
				method := http.MethodPut
				args := []string{"content", "project", operation, "--environment", "test", "--project-id", "source", "--json", "--full"}
				switch operation {
				case "update":
					args = append(args, "--new-name", "Requested")
				case "move":
					args = append(args, "--parent-id", "destination")
				case "delete":
					method = http.MethodDelete
				}
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if diagnosticSignIn(w, r) {
						return
					}
					switch {
					case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
						reads++
						// Between planning and revalidation, Reports moves from above Destination to below it.
						destinationParent, observedParent := `parentProjectId="observed-parent"`, ""
						if reads > 1 {
							destinationParent, observedParent = "", `parentProjectId="destination"`
						}
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="3"/><projects><project id="source" name="Source"/><project id="destination" name="Destination" %s/><project id="observed-parent" name="Reports" %s/></projects></tsResponse>`, r.URL.Query().Get("pageSize"), destinationParent, observedParent)
					case r.Method == method && strings.HasSuffix(r.URL.Path, "/projects/source"):
						writes++
						w.Header().Set("X-Tableau-Request-Id", "project-write")
						w.WriteHeader(tc.httpStatus)
						io.WriteString(w, tc.body)
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusInternalServerError)
					}
				}))
				defer server.Close()
				var output strings.Builder
				code := app.Run(t.Context(), args, &output, diagnosticOptions(t, server))
				doc := output.String()
				if code == 0 || writes != 1 {
					t.Fatalf("code=%d writes=%d output=%s", code, writes, doc)
				}
				var envelope struct {
					Output struct {
						Plan   struct{ Mode, Operation string }
						Result *struct {
							Status      string
							Project     struct{ LUID, Name, Path string }
							ProjectLUID string `json:"project_luid"`
							RequestID   string `json:"tableau_request_id"`
						}
						Warnings []string
					}
					Error errs.Payload
				}
				if err := json.Unmarshal([]byte(doc), &envelope); err != nil {
					t.Fatal(err)
				}
				plan, receipt, failure := envelope.Output.Plan, envelope.Output.Result, envelope.Error
				if plan.Mode != "execute" || plan.Operation != "project."+operation || failure.Resource != "source" || string(failure.Phase) != tc.phase || string(failure.Outcome) != tc.outcome || failure.Retryable == nil || *failure.Retryable || failure.TableauRequestID != "project-write" {
					t.Fatalf("incorrect failure or plan: %s", doc)
				}
				if operation == "delete" && !slices.Contains(envelope.Output.Warnings, project.CascadeWarning) {
					t.Errorf("lost delete warning: %s", doc)
				}
				if tc.status == "" {
					if receipt != nil {
						t.Errorf("unexpected receipt: %s", doc)
					}
					return
				}
				if receipt == nil || receipt.Status != tc.status || receipt.RequestID != "project-write" {
					t.Fatalf("incorrect receipt: %s", doc)
				}
				luid := receipt.Project.LUID
				if operation == "delete" {
					luid = receipt.ProjectLUID
				}
				if operation == "move" && tc.status == "partial" && (receipt.Project.Path != "Destination/Reports/Observed" || reads != 2) {
					t.Errorf("partial move path=%q hierarchy reads=%d", receipt.Project.Path, reads)
				}
				if luid != "source" || (tc.status == "partial" && receipt.Project.Name != "Observed") {
					t.Errorf("incorrect receipt identity or settings: %s", doc)
				}
			})
		}
	}
}

func TestProjectNestedWithoutParentThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		operation string
		args      []string
		name      string
	}{
		{"create", []string{"--name", "New"}, "New"},
		{"move", []string{"--project-id", "child", "--top-level"}, "Child"},
		{"update", []string{"--project-id", "child", "--new-name", "New"}, "New"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			id := "child"
			if tc.operation == "create" {
				id = "created"
			}
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch r.Method {
				case http.MethodGet:
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="2"/><projects><project id="parent" name="Parent"/><project id="child" name="Child" parentProjectId="parent" topLevelProject="false"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
				case http.MethodPost, http.MethodPut:
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusCreated)
					}
					fmt.Fprintf(w, `<tsResponse><project id="%s" name="%s" topLevelProject="false"/></tsResponse>`, id, tc.name)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()
			args := append([]string{"content", "project", tc.operation, "--environment", "test", "--json", "--full"}, tc.args...)
			var output strings.Builder
			code := app.Run(t.Context(), args, &output, diagnosticOptions(t, server))
			var envelope struct {
				Output struct {
					Result struct {
						Status  string
						Project struct{ LUID, Name, Path string }
					}
					Help []string
				}
				Error errs.Payload
			}
			var target any = &envelope
			if code == 0 {
				target = &envelope.Output
			}
			if err := json.Unmarshal([]byte(output.String()), target); err != nil {
				t.Fatal(err)
			}
			result := envelope.Output.Result
			if result.Project.LUID != id || result.Project.Name != tc.name || result.Project.Path != "" {
				t.Errorf("incorrect project receipt: %s", output.String())
			}
			if tc.operation == "update" {
				if code != 0 || result.Status != "succeeded" || !strings.Contains(strings.Join(envelope.Output.Help, " "), "canonical hierarchy path") {
					t.Errorf("expected rename with path warning: %s", output.String())
				}
			} else if code == 0 || result.Status != "partial" || envelope.Error.Phase != "verification" || envelope.Error.Outcome != "confirmed" {
				t.Errorf("expected unverified location: %s", output.String())
			}
		})
	}
}
