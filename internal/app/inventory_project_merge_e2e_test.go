package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/readsource"
)

func TestProjectIDInventoryCacheMerge(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	for _, kind := range []string{"workbook", "datasource"} {
		t.Run(kind, func(t *testing.T) {
			var invalid, collected atomic.Bool
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case strings.HasSuffix(r.URL.Path, "/projects"):
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="root" name="Department"/><project id="child" name="Ops" parentProjectId="root"/></projects></tsResponse>`)
				case strings.HasSuffix(r.URL.Path, "/"+kind+"s"):
					collected.Store(true)
					child := fmt.Sprintf(`<%[1]s id="a" name="Alpha" type="hyper" contentUrl="alpha"><project id="child" name="Ops"/><owner id="user-1"/></%[1]s>`, kind)
					root := fmt.Sprintf(`<%[1]s id="b" name="Beta" type="hyper" contentUrl="beta"><project id="root" name="Department"/><owner id="user-1"/></%[1]s>`, kind)
					rows := []string{child, root}
					if invalid.Load() {
						rows[0] = strings.Replace(child, "Alpha", "Unverified", 1)
						rows = append(rows, root)
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="%d"/><%ss>%s</%ss></tsResponse>`, len(rows), kind, strings.Join(rows, ""), kind)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			type row struct {
				LUID, Name  string
				ProjectLUID string `json:"project_luid"`
				ProjectPath string `json:"project_path"`
				OwnerLUID   string `json:"owner_luid"`
				ContentURL  string `json:"content_url"`
			}
			child := row{"a", "Alpha", "child", "Department/Ops", "user-1", "alpha"}
			root := row{"b", "Beta", "root", "Department", "user-1", "beta"}
			args := []string{"content", kind, "list", "--full", "--json"}
			list := func(t *testing.T, options app.Options, flags ...string) ([]row, readsource.Metadata) {
				t.Helper()
				out := runGroupOneCLI(t, options, append(args, flags...)...)
				var result struct {
					Workbooks, Datasources []row
					Source                 readsource.Metadata
				}
				if err := json.Unmarshal([]byte(out), &result); err != nil {
					t.Fatal(err)
				}
				return append(result.Workbooks, result.Datasources...), result.Source
			}
			t.Run("observation predates collection", func(t *testing.T) {
				start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
				options := app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client(), Now: func() time.Time {
					if collected.Load() {
						return start.Add(time.Minute)
					}
					return start
				}}
				list(t, options, "--all", "--project-id", "child")
				_, source := list(t, options, "--cache")
				if source.ObservedAt != start.Format(time.RFC3339Nano) {
					t.Fatalf("cached observation = %s, want collection start %s", source.ObservedAt, start)
				}
			})
			t.Run("cache failure", func(t *testing.T) {
				options := app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()}
				if err := os.WriteFile(filepath.Join(filepath.Dir(options.ConfigPath), "catalog"), []byte("blocked"), 0o600); err != nil {
					t.Fatal(err)
				}
				rows, source := list(t, options, "--all", "--project-id", "child")
				if !slices.Equal(rows, []row{child}) || source.Mode != "tableau" || source.Coverage != "complete" || source.CacheWarning == "" || source.CacheRefreshed {
					t.Fatalf("live result after failed write = %+v %+v", rows, source)
				}
			})
			options := app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()}
			list(t, options, "--limit", "1", "--project-id", "child")
			if failure := cacheDiagnosticFailure(t, options, []string{"content", kind, "list", "--cache"}); failure.ID != "cache.uninitialized" {
				t.Fatalf("cache after bounded read = %+v", failure)
			}
			checkCache := func(want ...row) {
				t.Helper()
				rows, source := list(t, options, "--cache")
				if source.Mode != "cache" || source.Coverage != "partial" || !slices.Equal(rows, want) {
					t.Fatalf("cache = %+v %+v, want partial %+v", rows, source, want)
				}
			}
			list(t, options, "--all", "--project-id", "child")
			checkCache(child)
			list(t, options, "--all", "--project-id", "root")
			checkCache(child, root)
			rows, _ := list(t, options, "--cache", "--project-id", "child", "--name", "Alpha")
			if !slices.Equal(rows, []row{child}) {
				t.Fatalf("filtered cache = %+v", rows)
			}
			invalid.Store(true)
			var out strings.Builder
			if exit := app.Run(t.Context(), append(args, "--all", "--project-id", "child"), &out, options); exit == 0 || !strings.Contains(out.String(), "repeated") {
				t.Fatalf("expected duplicate error, got %s", out.String())
			}
			checkCache(child, root)
		})
	}
}
