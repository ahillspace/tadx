package app_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestDatasourceLiteralIdentity(t *testing.T) {
	const padded = `<datasource id="ds-padded" name=" Sales, Ops "><project id="project-ops" name="Operations"/></datasource>`
	const plain = `<datasource id="ds-plain" name="Sales, Ops"><project id="project-ops" name="Operations"/></datasource>`
	const collision = `<datasource id="ds-existing" name=" SALES, OPS "><project id="project-destination" name="Destination"/></datasource>`
	const distinct = `<datasource id="ds-distinct" name="Sales, Ops"><project id="project-destination" name="Destination"/></datasource>`
	for _, tc := range []struct {
		name      string
		items     []string
		args      []string
		wantError string
		wantID    string
	}{
		{"mismatch blocks delete", []string{padded}, []string{"delete", "--name", "Sales, Ops", "--project", "Department/Operations"}, "datasource.delete.resolve", ""},
		{"literal delete preview", []string{padded}, []string{"delete", "--name", " Sales, Ops ", "--project", "Department/Operations", "--preview"}, "", "ds-padded"},
		{"plain delete preview", []string{padded, plain}, []string{"delete", "--name", "Sales, Ops", "--project", "Department/Operations", "--preview"}, "", "ds-plain"},
		{"literal inspect", []string{plain, padded}, []string{"inspect", "--name", " Sales, Ops ", "--project-id", "project-ops"}, "", "ds-padded"},
		{"distinct move", []string{padded, distinct}, []string{"move", "--id", "ds-padded", "--destination-project-id", "project-destination", "--preview"}, "", "ds-padded"},
		{"move collision", []string{padded, collision}, []string{"move", "--id", "ds-padded", "--destination-project-id", "project-destination", "--preview"}, "datasource.move.collision", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				if r.URL.Path == "/api/metadata/graphql" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch strings.TrimPrefix(r.URL.Path, "/api/3.29/sites/site-1/") {
				case "projects":
					writeGroupOneProjects(w, r)
				case "datasources":
					page, err := strconv.Atoi(r.URL.Query().Get("pageNumber"))
					if err != nil || page < 1 || page > len(tc.items) {
						t.Errorf("unexpected page %d", page)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%d" pageSize="1" totalAvailable="%d"/><datasources>%s</datasources></tsResponse>`, page, len(tc.items), tc.items[page-1])
				case "datasources/ds-padded":
					fmt.Fprintf(w, `<tsResponse>%s</tsResponse>`, padded)
				default:
					t.Errorf("unexpected read %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			args := append([]string{"content", "datasource"}, tc.args...)
			args = append(args, "--environment", "test", "--json", "--full")
			var out strings.Builder
			code := app.Run(t.Context(), args, &out, options)
			if tc.wantError != "" {
				if code == 0 || !strings.Contains(out.String(), tc.wantError) {
					t.Fatalf("exit=%d output=%s", code, out.String())
				}
				return
			}
			if code != 0 || !strings.Contains(out.String(), tc.wantID) {
				t.Fatalf("exit=%d output=%s", code, out.String())
			}
			if tc.args[0] == "inspect" {
				out.Reset()
				code = app.Run(t.Context(), append(args, "--cache"), &out, options)
				if code != 0 || !strings.Contains(out.String(), tc.wantID) {
					t.Fatalf("cached exit=%d output=%s", code, out.String())
				}
			}
		})
	}
}
