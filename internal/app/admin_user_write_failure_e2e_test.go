package app_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestAdminUserWriteRejectionThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		command, method, resource string
	}{
		{"create --name alex --site-role Viewer --auth-setting ServerDefault", "POST", "alex"},
		{"update --id u1 --language es", "PUT", "u1"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			writes := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch {
				case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/users"):
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="0"/><users/></tsResponse>`, r.URL.Query().Get("pageSize"))
				case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/users/u1"):
					fmt.Fprint(w, `<tsResponse><user id="u1" name="alex" language="en"/></tsResponse>`)
				case r.Method == tc.method:
					writes++
					w.Header().Set("X-Tableau-Request-Id", "write-rejected")
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `<tsResponse><error code="403000"><summary>Forbidden</summary></error></tsResponse>`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()
			var out bytes.Buffer
			args := strings.Fields("admin user " + tc.command + " --env test --json")
			code := app.Run(t.Context(), args, &out, diagnosticOptions(t, server))
			if code != 1 || writes != 1 || strings.Contains(out.String(), `"status":"unknown"`) || strings.Contains(out.String(), `.outcome_unknown"`) {
				t.Fatalf("code=%d writes=%d output=%s", code, writes, out.String())
			}
			for _, want := range []string{`"phase":"submission"`, `"outcome":"not_applied"`, `"retryable":false`, `"tableau_request_id":"write-rejected"`, `"resource":"` + tc.resource + `"`} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %s in %s", want, out.String())
				}
			}
		})
	}
}
