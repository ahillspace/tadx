package app

import (
	"context"
	"fmt"
	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/readsource"
	tableaucache "github.com/ahillspace/tadx/internal/tableau/cache"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFullLiveWorkbookListRefreshesSnapshotAndCacheContinuesWithoutTableau(t *testing.T) {
	var signins atomic.Int32
	var inventoryReads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/auth/signin":
			signins.Add(1)
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/projects":
			inventoryReads.Add(1)
			writer.Header().Set("X-Tableau-Request-Id", "projects-request")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="project-root" name="Department"/><project id="project-ops" name="Ops" parentProjectId="project-root"/></projects></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks" && request.URL.Query().Get("filter") == "":
			inventoryReads.Add(1)
			writer.Header().Set("X-Tableau-Request-Id", "workbooks-request")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><workbooks><workbook id="workbook-b" name="Beta" updatedAt="2026-09-02T00:00:00Z"><location type="PersonalSpace"/><owner id="user-1"/></workbook><workbook id="workbook-a" name="Alpha" contentUrl="alpha" description="Alpha reporting" createdAt="2026-08-01T00:00:00Z" updatedAt="2026-09-01T00:00:00Z"><project id="project-ops"/><owner id="user-1"/><tags><tag label="daily"/></tags></workbook></workbooks></tsResponse>`)
		default:
			http.Error(writer, fmt.Sprintf("unexpected %s %s?%s", request.Method, request.URL.Path, request.URL.RawQuery), http.StatusNotFound)
		}
	}))
	defer server.Close()

	runtime := inventoryListRuntime(t, server)
	commands := newRemoteContentCommands(runtime)
	seedStore := targetCacheFixture(t, runtime.configPath, runtime.now)
	if err := seedStore.UpsertResources(context.Background(), []cache.ResourceEntry{{Environment: "production", Site: "team-site", Kind: "workbook", LUID: "workbook-a", Name: "Old", Coverage: "detail", ObservedAt: runtime.now().Add(-48 * time.Hour), Payload: []byte(`{"luid":"workbook-a","name":"Old","obsolete_detail":"stale"}`)}}); err != nil {
		t.Fatal(err)
	}
	first, err := commands.ListWorkbooks(context.Background(), workbookops.ListInput{Environment: "production", All: true})
	if err != nil {
		t.Fatal(err)
	}
	if signins.Load() != 1 || inventoryReads.Load() != 2 {
		t.Fatalf("sign-ins = %d, inventory reads = %d", signins.Load(), inventoryReads.Load())
	}
	if first.Page.Total != 2 || first.Page.Returned != 2 || first.Page.NextCursor != "" || first.Workbooks[0].LUID != "workbook-a" || first.Workbooks[0].ProjectPath != "Department/Ops" {
		t.Fatalf("first page = %#v", first)
	}
	if item := first.Workbooks[0]; item.ContentURL != "alpha" || item.Description != "Alpha reporting" || item.CreatedAt != "2026-08-01T00:00:00Z" || len(item.Tags) != 1 || item.Tags[0] != "daily" {
		t.Fatalf("complete workbook projection = %#v", item)
	}
	personal := first.Workbooks[1]
	if personal.LUID != "workbook-b" || personal.ProjectLUID != "" || personal.ProjectPath != "" || personal.OwnerLUID != "user-1" {
		t.Fatalf("personal workbook = %#v", personal)
	}
	if first.Source == nil || first.Source.Mode != readsource.Tableau || !first.Source.CacheRefreshed || first.Source.CacheGeneration == "" {
		t.Fatalf("source/help = %#v / %#v", first.Source, first.Help)
	}
	refreshed, err := seedStore.ReadResources(context.Background(), cache.ResourceQuery{Environment: "production", Site: "team-site", Kind: "workbook", LUID: "workbook-a", Limit: 1})
	if err != nil || len(refreshed.Entries) != 1 || refreshed.Entries[0].Coverage != "summary" || strings.Contains(string(refreshed.Entries[0].Payload), "obsolete_detail") {
		t.Fatalf("refreshed summary retains stale detail: %#v, %v", refreshed, err)
	}

	cachedFirst, err := commands.ListWorkbooks(context.Background(), workbookops.ListInput{Environment: "production", Cache: true, Limit: 1})
	if err != nil || cachedFirst.Page.NextCursor == "" {
		t.Fatalf("cache first page = %#v, %v", cachedFirst, err)
	}
	second, err := commands.ListWorkbooks(context.Background(), workbookops.ListInput{Environment: "production", Cache: true, Limit: 1, Cursor: cachedFirst.Page.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if signins.Load() != 1 || inventoryReads.Load() != 2 || len(second.Workbooks) != 1 || second.Workbooks[0].LUID != "workbook-b" || second.Source == nil || second.Source.Mode != readsource.Cache {
		t.Fatalf("continuation = %#v; sign-ins = %d; reads = %d", second, signins.Load(), inventoryReads.Load())
	}

	if item := second.Workbooks[0]; item.ProjectLUID != "" || item.ProjectPath != "" || item.OwnerLUID != personal.OwnerLUID {
		t.Fatalf("cached personal workbook = %#v", item)
	}

	store := targetCacheFixture(t, runtime.configPath, runtime.now)
	_, err = store.ReplaceResourceScope(context.Background(), cache.ResourceScopeReplacement{
		Environment: "production", Site: "team-site", Kind: "workbook", Source: "tableau-rest", GeneratedAt: runtime.now().Add(time.Minute),
		Entries: []cache.ResourceEntry{{LUID: "workbook-new", Name: "New"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = commands.ListWorkbooks(context.Background(), workbookops.ListInput{Environment: "production", Cache: true, Limit: 1, Cursor: cachedFirst.Page.NextCursor})
	if err == nil || !strings.Contains(err.Error(), "continuation cursor no longer identifies") {
		t.Fatalf("replaced snapshot continuation error = %v", err)
	}
	if signins.Load() != 1 || inventoryReads.Load() != 2 {
		t.Fatalf("failed continuation contacted Tableau: sign-ins = %d, reads = %d", signins.Load(), inventoryReads.Load())
	}
}

func TestFullLiveWorkbookListRejectsInvalidProjectCoverageAndPreservesCache(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/auth/signin":
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/projects":
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><projects><project id="project-ops" name="Ops"/></projects></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks" && request.URL.Query().Get("filter") == "":
			writer.Header().Set("X-Tableau-Request-Id", "workbooks-request")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="3"/><workbooks><workbook id="workbook-valid" name="Valid"><project id="project-ops"/></workbook><workbook id="workbook-empty-project" name="Regional Superstore"><project id=""/></workbook><workbook id="workbook-unknown-project" name="Unknown Project"><project id="project-missing"/></workbook></workbooks></tsResponse>`)
		default:
			http.Error(writer, fmt.Sprintf("unexpected %s %s?%s", request.Method, request.URL.Path, request.URL.RawQuery), http.StatusNotFound)
		}
	}))
	defer server.Close()

	runtime := inventoryListRuntime(t, server)
	store := targetCacheFixture(t, runtime.configPath, runtime.now)
	seed, err := store.ReplaceResourceScope(context.Background(), cache.ResourceScopeReplacement{
		Environment: "production", Site: "team-site", Kind: "workbook", Source: "tableau-rest", GeneratedAt: runtime.now().Add(-time.Hour),
		Entries: []cache.ResourceEntry{{LUID: "workbook-existing", Name: "Existing", Payload: []byte(`{"luid":"workbook-existing","name":"Existing"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}

	output, err := newRemoteContentCommands(runtime).ListWorkbooks(context.Background(), workbookops.ListInput{Environment: "production", All: true})
	if err == nil {
		t.Fatal("incomplete --all inventory must fail")
	}
	if output.Page.Total != 1 || output.Page.Returned != 1 || output.Workbooks[0].LUID != "workbook-valid" {
		t.Fatalf("partial live output = %#v", output)
	}
	if output.Source == nil || output.Source.Coverage != readsource.CoveragePartial || output.Source.CacheRefreshed || !strings.Contains(output.Source.CacheWarning, "skipped 2 malformed workbook records") {
		t.Fatalf("partial source = %#v", output.Source)
	}
	if output.Page.NextCursor != "" {
		t.Fatalf("partial inventory returned a continuation cursor: %q", output.Page.NextCursor)
	}

	cached, err := store.ReadResources(context.Background(), cache.ResourceQuery{Environment: "production", Site: "team-site", Kind: "workbook", Limit: 10})
	if err != nil || len(cached.Entries) != 1 || cached.Entries[0].LUID != "workbook-existing" {
		t.Fatalf("cache snapshot changed: %#v, %v", cached, err)
	}
	if cached.GenerationID != seed.GenerationID {
		t.Fatalf("cache generation changed from %q to %q", seed.GenerationID, cached.GenerationID)
	}
}

func TestInventoryResourceEntriesSkipsInvalidProjectReferencesAcrossContentScopes(t *testing.T) {
	projectDependency := tableaucache.InventoryTable{
		Scope: tableaucache.ScopeProjects,
		Rows:  [][]any{{"project-ops", "Ops", ""}},
	}
	tests := []struct {
		name  string
		scope tableaucache.Scope
		rows  [][]any
	}{
		{name: "datasources", scope: tableaucache.ScopeDatasources, rows: [][]any{
			{"datasource-valid", "Valid", "project-ops", "", "", `{"luid":"datasource-valid","name":"Valid"}`},
			{"datasource-invalid", "Invalid", "project-missing", "", "", `{"luid":"datasource-invalid","name":"Invalid"}`},
		}},
		{name: "flows", scope: tableaucache.ScopeFlows, rows: [][]any{
			{"flow-valid", "Valid", "project-ops", "", "tflx", "", `{"luid":"flow-valid","name":"Valid"}`},
			{"flow-invalid", "Invalid", "", "", "tflx", "", `{"luid":"flow-invalid","name":"Invalid"}`},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entries, skipped, err := inventoryResourceEntries(tableaucache.InventorySnapshot{
				Scope: test.scope, Rows: test.rows, Dependencies: []tableaucache.InventoryTable{projectDependency},
			}, "production", "team-site", time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || skipped != 1 || !strings.HasSuffix(entries[0].LUID, "-valid") {
				t.Fatalf("entries = %#v, skipped = %d", entries, skipped)
			}
		})
	}
}

func inventoryListRuntime(t *testing.T, server *httptest.Server) *runtimeDependencies {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := fmt.Sprintf("version: 1\ndefault_environment: production\nenvironments:\n  production:\n    url: %s\n    site_content_url: team-site\n    auth:\n      type: pat\n      pat_name_env: PROD_PAT_NAME\n      pat_secret_env: PROD_PAT_SECRET\n", server.URL)
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROD_PAT_NAME", "pat-name")
	t.Setenv("PROD_PAT_SECRET", "pat-secret")
	runtime := &runtimeDependencies{configPath: configPath, httpClient: server.Client(), now: func() time.Time { return time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC) }, correlationID: "inventory-test"}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestInventorySkipsUnresolvableProjectPaths(t *testing.T) {
	snapshot := tableaucache.InventorySnapshot{Scope: tableaucache.ScopeProjects, Rows: [][]any{
		{"root", "Root", "", "", "", "{}"},
		{"child", "Child", "root", "", "", "{}"},
		{"a", "A", "b", "", "", "{}"},
		{"b", "B", "a", "", "", "{}"},
		{"descendant", "Descendant", "a", "", "", "{}"},
		{"orphan", "Orphan", "missing", "", "", "{}"},
		{"short"},
	}}
	entries, skipped, err := inventoryResourceEntries(snapshot, "dev", "site", time.Time{})
	if err != nil || skipped != 5 || len(entries) != 2 || entries[0].ProjectPath != "Root" || entries[1].ProjectPath != "Root/Child" {
		t.Fatalf("entries = %#v, skipped = %d, error = %v", entries, skipped, err)
	}
}
