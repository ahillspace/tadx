package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestProjectCreateWithoutResponseNameKeepsReceiptThroughCLI(t *testing.T) {
	for _, attrs := range []string{"", `name="   "`} {
		t.Run(attrs, func(t *testing.T) {
			creates := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><projects><project id="parent" name="Reports"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/projects"):
					creates++
					w.Header().Set("X-Tableau-Request-Id", "create-receipt")
					w.WriteHeader(http.StatusCreated)
					io.WriteString(w, `<tsResponse><project id="created" parentProjectId="parent" `+attrs+`/></tsResponse>`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			var output strings.Builder
			code := app.Run(t.Context(), []string{"content", "project", "create", "--environment", "test", "--name", "Operations", "--parent-id", "parent", "--json", "--full"}, &output, diagnosticOptions(t, server))
			var envelope struct {
				Output project.CreateOutput
				Error  errs.Payload
			}
			if err := json.Unmarshal([]byte(output.String()), &envelope); err != nil {
				t.Fatal(err)
			}
			receipt, failure := envelope.Output.Result, envelope.Error
			if code == 0 || creates != 1 || receipt == nil || receipt.Status != "partial" || receipt.TableauRequestID != "create-receipt" {
				t.Fatalf("code=%d creates=%d output=%s", code, creates, output.String())
			}
			if receipt.Project.LUID != "created" || receipt.Project.Name != "" || receipt.Project.Path != "" || receipt.Project.ParentLUID != "parent" {
				t.Errorf("incorrect acknowledged project: %+v", receipt.Project)
			}
			if failure.Resource != "created" || failure.Phase != "verification" || failure.Outcome != "confirmed" || failure.Retryable == nil || *failure.Retryable || !strings.Contains(failure.CorrectiveAction, "content project inspect --project-id created") {
				t.Errorf("incorrect recovery guidance: %+v", failure)
			}
		})
	}
}
