package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestProjectCollisionWithUnknownNestedParent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		reads   int
		blocked bool
	}{
		{"create nested", []string{"create", "--name", "Ops", "--parent-id", "dest", "--preview"}, 1, true},
		{"move nested", []string{"move", "--project-id", "source", "--parent-id", "dest", "--preview"}, 1, true},
		{"create revalidation", []string{"create", "--name", "Ops", "--parent-id", "dest"}, 2, true},
		{"move revalidation", []string{"move", "--project-id", "source", "--parent-id", "dest"}, 2, true},
		{"create root", []string{"create", "--name", "Ops", "--preview"}, 1, false},
		{"move root", []string{"move", "--project-id", "source", "--top-level", "--preview"}, 1, false},
		{"move unchanged", []string{"move", "--project-id", "source", "--parent-id", "old", "--preview"}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/projects") {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads++
				name := "Other"
				if reads == tc.reads {
					name = "OPS"
				}
				fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="5"/><projects>
					<project id="old" name="Old"/><project id="dest" name="Destination"/>
					<project id="source" name="Ops" parentProjectId="old"/>
					<project id="z" name="%[2]s" topLevelProject="false"/>
					<project id="a" name="%[2]s" topLevelProject="false"/>
				</projects></tsResponse>`, r.URL.Query().Get("pageSize"), name)
			}))
			defer server.Close()
			args := append([]string{"content", "project"}, tc.args...)
			var output strings.Builder
			code := app.Run(t.Context(), append(args, "--environment", "test", "--json"), &output, diagnosticOptions(t, server))
			if tc.blocked && (!strings.Contains(output.String(), "Project collision check failed.") || !strings.Contains(output.String(), `nested project \"a\" omitted its parent identity`)) {
				t.Errorf("expected first unknown parent in LUID order: %s", output.String())
			}
			if reads != tc.reads || (code != 0) != tc.blocked {
				t.Fatalf("code=%d reads=%d output=%s", code, reads, output.String())
			}
		})
	}
}
