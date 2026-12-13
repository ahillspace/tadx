package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestNamedMutationProjectResolutionPhases(t *testing.T) {
	for _, tc := range []struct {
		kind, operation string
		batch           bool
	}{
		{"workbook", "delete", false},
		{"workbook", "update", false},
		{"datasource", "delete", false},
		{"datasource", "update", false},
		{"flow", "delete", false},
		{"flow", "update", false},
		{"workbook", "delete", true},
		{"datasource", "delete", true},
		{"flow", "delete", true},
	} {
		kind := tc.kind
		name := kind + "/" + tc.operation
		if tc.batch {
			name += "/batch"
		}
		t.Run(name, func(t *testing.T) {
			var projects atomic.Int32
			item := fmt.Sprintf(`<%[1]s id="target-1" name="Daily"><project id="project-ops" name="Operations"/><owner id="owner-1"/></%[1]s>`, kind)
			other := fmt.Sprintf(`<%[1]s id="decoy" name="Daily"><project id="project-destination" name="Destination"/><owner id="owner-1"/></%[1]s>`, kind)
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected mutation", http.StatusBadRequest)
					return
				}
				size := r.URL.Query().Get("pageSize")
				switch strings.TrimPrefix(r.URL.Path, "/api/3.29/sites/site-1/") {
				case "projects":
					if projects.Add(1) == 2 && !tc.batch {
						// The target project disappears before the write.
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="0"/><projects/></tsResponse>`, size)
						return
					}
					writeGroupOneProjects(w, r)
				case kind + "s":
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="2"/><%s>%s%s</%s></tsResponse>`, size, kind+"s", other, item, kind+"s")
				case kind + "s/target-1":
					fmt.Fprintf(w, `<tsResponse>%s</tsResponse>`, item)
				default:
					t.Errorf("unexpected read %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			args := []string{"content", kind, tc.operation, "--environment", "test", "--json", "--full"}
			want := int32(1)
			if tc.batch {
				args = append(args, "--batch-file", writePullIdentityBatch(t, `[{"name":"Daily","project":"Department/Operations"}]`))
				want = 2 // Preparation and preview each need their own observation.
			} else {
				args = append(args, "--name", "Daily", "--project", "Department/Operations")
				if tc.operation == "update" {
					args = append(args, "--owner-id", "owner-2")
				}
			}
			var out strings.Builder
			code := app.Run(t.Context(), append(args, "--preview"), &out, options)
			if code != 0 || projects.Load() != want || !strings.Contains(out.String(), `"target-1"`) {
				t.Fatalf("preview exit=%d project reads=%d want=%d output=%s", code, projects.Load(), want, out.String())
			}
			if tc.batch {
				return
			}
			projects.Store(0)
			out.Reset()
			code = app.Run(t.Context(), args, &out, options)
			if code == 0 || projects.Load() != 2 || !strings.Contains(out.String(), "revalidation failed") {
				t.Fatalf("execute exit=%d project reads=%d output=%s", code, projects.Load(), out.String())
			}
		})
	}
}
