package app

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	projectops "github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/readsource"
)

func projectSelectionFixture(t *testing.T, selectRows func(string) string) *runtimeDependencies {
	t.Helper()
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/auth/signin") {
			_, _ = io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/3.29/sites/site-1/projects" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		rows := selectRows(r.URL.Query().Get("filter"))
		_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="%d"/><projects>%s</projects></tsResponse>`, r.URL.Query().Get("pageSize"), strings.Count(rows, "<project "), rows)
	}))
	t.Cleanup(server.Close)
	return inventoryListRuntime(t, server)
}

func TestProjectOwnerSelectionPublishesOnlyCompleteMatches(t *testing.T) {
	const owner = "10000000-0000-0000-0000-000000000001"
	for _, test := range []struct {
		name, match        string
		bounded, failWrite bool
	}{
		{"owner name takes precedence", "named", false, false},
		{"owner LUID", "owned", false, false},
		{"bounded owner LUID", "owned", true, false},
		{"cache failure", "owned", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			runtime := projectSelectionFixture(t, func(filter string) string {
				calls.Add(1)
				switch filter {
				case "ownerName:eq:" + owner:
					if test.match == "named" {
						return `<project id="named" name="Named"><owner id="another"/></project>`
					}
					return ""
				case "":
					return `<project id="other" name="Parent"><owner id="another"/></project><project id="owned" name="Owned" parentProjectId="other"><owner id="` + owner + `"/></project>`
				default:
					t.Errorf("unexpected filter %q", filter)
					return ""
				}
			})
			store := targetCacheFixture(t, runtime.configPath, runtime.now)
			if test.failWrite {
				if err := os.MkdirAll(filepath.Join(filepath.Dir(runtime.configPath), store.RelativePath()), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := store.ReplaceResourceScope(t.Context(), cache.ResourceScopeReplacement{Environment: "production", Site: "team-site", Kind: "project", Source: "tableau-rest", GeneratedAt: runtime.now(), Entries: []cache.ResourceEntry{{LUID: "existing", Name: "Existing"}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			commands := newRemoteContentCommands(runtime)
			out, err := commands.ListProjects(t.Context(), projectops.ListInput{Environment: "production", All: !test.bounded, OwnerName: owner})
			if err != nil || len(out.Projects) != 1 || out.Projects[0].LUID != test.match || out.Source == nil || (out.Source.CacheWarning != "") != test.failWrite {
				t.Fatalf("live=%+v source=%+v err=%v", out, out.Source, err)
			}
			wantCalls := int32(2)
			if test.match == "named" {
				wantCalls = 1
			}
			if calls.Load() != wantCalls {
				t.Fatalf("requests=%d want=%d", calls.Load(), wantCalls)
			}
			if test.failWrite {
				return
			}
			cached, err := store.ReadResources(t.Context(), cache.ResourceQuery{Environment: "production", Site: "team-site", Kind: "project", Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			paths := map[string]string{}
			for _, entry := range cached.Entries {
				paths[entry.LUID] = entry.ProjectPath
			}
			if _, ok := paths["existing"]; !ok || (test.bounded && len(paths) != 1) || (!test.bounded && (len(paths) != 2 || paths[test.match] == "")) {
				t.Fatalf("cached paths=%v", paths)
			}
			if !test.bounded && test.match == "owned" && paths["owned"] != "Parent/Owned" {
				t.Fatalf("cached paths=%v", paths)
			}
		})
	}
}

func TestFilteredProjectPathUsesSelectedIdentity(t *testing.T) {
	for _, test := range []struct{ name, hierarchy string }{
		{"moved and renamed", `<project id="root" name="Department"/><project id="child" name="Other"/>`},
		{"missing parent", `<project id="child" name="Other"/>`},
		{"cycle", `<project id="root" name="Department" parentProjectId="child"/><project id="child" name="Other"/>`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			runtime := projectSelectionFixture(t, func(filter string) string {
				n := calls.Add(1)
				if n == 1 && filter == "name:eq:Selected" {
					return `<project id="child" name="Selected" parentProjectId="root"/>`
				}
				if n == 2 && filter == "" {
					return test.hierarchy
				}
				t.Errorf("unexpected request %d filter %q", n, filter)
				return ""
			})
			commands := newRemoteContentCommands(runtime)
			out, err := commands.ListProjects(t.Context(), projectops.ListInput{Environment: "production", All: true, Name: "Selected"})
			if test.name != "moved and renamed" {
				if err == nil || out.Source == nil || out.Source.Coverage != readsource.CoveragePartial || len(out.Projects) != 0 {
					t.Fatalf("live=%+v err=%v", out, err)
				}
				return
			}
			if err != nil || len(out.Projects) != 1 || out.Projects[0].Name != "Selected" {
				t.Fatalf("live=%+v err=%v", out, err)
			}
			got, err := commands.InspectProject(t.Context(), projectops.InspectInput{Environment: "production", Cache: true, Selector: identity.Selector{LUID: "child"}})
			if err != nil || got.Project.Name != "Selected" || got.Project.ParentLUID != "root" || got.Project.Path != "Department/Selected" {
				t.Fatalf("cached=%+v err=%v", got, err)
			}
		})
	}
}

func TestProjectOwnerSelectionRequiresCompleteNameMiss(t *testing.T) {
	const owner = "10000000-0000-0000-0000-000000000001"
	var calls atomic.Int32
	runtime := projectSelectionFixture(t, func(filter string) string {
		if calls.Add(1) != 1 || filter != "ownerName:eq:"+owner {
			t.Errorf("unexpected fallback filter %q", filter)
		}
		return `<project id="invalid"/>`
	})
	out, err := newRemoteContentCommands(runtime).ListProjects(t.Context(), projectops.ListInput{Environment: "production", All: true, OwnerName: owner})
	if err == nil || out.Source == nil || out.Source.Coverage != readsource.CoveragePartial || !strings.Contains(out.Source.CacheWarning, "skipped 1") {
		t.Fatalf("live=%+v source=%+v err=%v", out, out.Source, err)
	}
}

func TestProjectOwnerLUIDContinuationStaysLive(t *testing.T) {
	const owner = "10000000-0000-0000-0000-000000000001"
	runtime := projectSelectionFixture(t, func(filter string) string {
		if filter == "ownerName:eq:"+owner {
			return ""
		}
		return `<project id="a" name="Alpha"><owner id="` + owner + `"/></project><project id="b" name="Beta"><owner id="` + owner + `"/></project>`
	})
	commands := newRemoteContentCommands(runtime)
	input := projectops.ListInput{Environment: "production", OwnerName: owner, Limit: 1}
	first, err := commands.ListProjects(t.Context(), input)
	if err != nil || len(first.Projects) != 1 || first.Projects[0].LUID != "a" || first.Page.NextCursor == "" {
		t.Fatalf("first page=%+v err=%v", first, err)
	}
	input.Cursor = first.Page.NextCursor
	second, err := commands.ListProjects(t.Context(), input)
	if err != nil || len(second.Projects) != 1 || second.Projects[0].LUID != "b" || second.Page.MoreAvailable || second.Source == nil || second.Source.Mode != readsource.Tableau {
		t.Fatalf("second page=%+v err=%v", second, err)
	}
}
