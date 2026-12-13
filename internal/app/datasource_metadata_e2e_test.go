package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/ahillspace/tadx/internal/app"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDatasourceMetadataThroughCLI(t *testing.T) {
	var calls, graphs atomic.Int32
	var failTables, denyDataConnection, incompleteCatalog atomic.Bool
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if diagnosticSignIn(w, r) {
			return
		}
		switch r.URL.Path {
		case "/api/3.29/auth/signout":
			w.WriteHeader(204)
		case "/api/3.29/sites/site-1/datasources/ds-1":
			io.WriteString(w, `<tsResponse><datasource id="ds-1" name="Sales"><project id="p1" name="Operations"/></datasource></tsResponse>`)
		case "/api/3.29/sites/site-1/projects":
			io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><projects><project id="p1" name="Operations"/></projects></tsResponse>`)
		case "/api/v1/vizql-data-service/read-metadata":
			if denyDataConnection.Load() {
				t.Error("Catalog schema tried to use the live data connection")
				http.Error(w, "datasource credentials unavailable", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"data":[{"fieldName":"[Sales]","fieldCaption":"Revenue","dataType":"REAL","fieldRole":"MEASURE","defaultAggregation":"SUM","logicalTableId":"Orders"},{"fieldName":"[Cost]","fieldCaption":"Revenue","dataType":"REAL","fieldRole":"MEASURE","logicalTableId":"Orders"}]}`)
		case "/api/metadata/graphql":
			graphs.Add(1)
			var request struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			node := `{"__typename":"DatabaseServer","id":"db-meta","luid":"db-1","name":"Warehouse","description":"Database details","connectionType":"postgres"}`
			if strings.Contains(request.Query, "items:upstreamTablesConnection") {
				if failTables.Load() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				node = `{"__typename":"DatabaseTable","id":"table-meta","luid":"table-1","name":"orders","description":"Table details","database":{"id":"db-meta","luid":"db-1","name":"Warehouse","__typename":"DatabaseServer"}}`
			}
			if strings.Contains(request.Query, "items:fieldsConnection") {
				node = `{"id":"field-meta","name":"Revenue","fullyQualifiedName":"[Sales]","description":"Published meaning","descriptionInherited":[{"value":"Physical meaning","assetId":"column-meta","attribute":"description","distance":1,"edges":[]}],"upstreamColumnsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"column-meta","luid":"column-1","name":"sales","description":"Physical meaning","table":{"id":"table-meta","luid":"table-1","name":"orders","__typename":"DatabaseTable"},"tagsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"finance"}]}}]}}`
				if strings.Contains(request.Query, "folderName") && strings.Contains(request.Query, "isHidden") &&
					strings.Contains(request.Query, "__typename") && strings.Contains(request.Query, "semanticRole") && strings.Contains(request.Query, "defaultFormat") {
					node = strings.TrimSuffix(node, "}") + `,"__typename":"ColumnField","folderName":"Territories","isHidden":false,"semanticRole":"Country/Region","defaultFormat":"Fixture format"}`
				}
			}
			w.Header().Set("Content-Type", "application/json")
			coverage := `"totalCount":1,"pageInfo":{"hasNextPage":false}`
			if incompleteCatalog.Load() {
				if request.Variables["after"] != nil {
					io.WriteString(w, `{"errors":[{"message":"fixture later field page unavailable"}]}`)
					return
				}
				coverage = `"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"fields-next"}`
			}
			fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"id":"ds-meta","luid":"ds-1","name":"Sales","description":"Sales data","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{%s,"nodes":[%s]}}]}}}`, coverage, node)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	options := diagnosticOptions(t, server)
	run := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		args = append(args, "--env", "test", "--json")
		if code := app.Run(context.Background(), args, &out, options); code != 0 {
			t.Fatalf("exit %d: %s", code, out.String())
		}
		return out.String()
	}
	compact := run("content", "datasource", "inspect", "--id", "ds-1")
	if !strings.Contains(compact, "db-meta") || !strings.Contains(compact, "table-1") || strings.Contains(compact, "Table details") {
		t.Fatalf("compact upstream: %s", compact)
	}
	first := graphs.Load()
	full := run("content", "datasource", "inspect", "--id", "ds-1", "--full")
	if graphs.Load()-first != first || !strings.Contains(full, "Table details") {
		t.Fatalf("full changed queries or omitted descriptions: %s", full)
	}
	before := calls.Load()
	run("content", "datasource", "inspect", "--id", "ds-1", "--cache", "--full")
	if calls.Load() != before {
		t.Fatal("cached inspect used Tableau")
	}
	failTables.Store(true)
	live := run("content", "datasource", "inspect", "--id", "ds-1", "--full")
	before = calls.Load()
	offline := run("content", "datasource", "inspect", "--id", "ds-1", "--cache", "--full")
	if calls.Load() != before {
		t.Fatal("cached partial inspection used Tableau")
	}
	for _, result := range []string{live, offline} {
		if !strings.Contains(result, `"status":"observed"`) || !strings.Contains(result, "db-meta") || strings.Contains(result, "table-meta") || !strings.Contains(result, `"complete":false`) || !strings.Contains(result, "catalog audit") {
			t.Errorf("expected incomplete database observation with recovery guidance: %s", result)
		}
	}
	var cold strings.Builder
	if code := app.Run(t.Context(), []string{"content", "datasource", "schema", "--env", "test", "--id", "ds-1", "--cache", "--json"}, &cold, options); code == 0 || !strings.Contains(cold.String(), `"operation":"datasource.schema"`) || !strings.Contains(cold.String(), "without --cache") {
		t.Fatalf("inventory observation unexpectedly satisfied cached schema: exit=%d output=%s", code, cold.String())
	}
	if calls.Load() != before {
		t.Fatal("cold cached schema used Tableau")
	}
	schema := run("content", "datasource", "schema", "--id", "ds-1", "--descriptions", "--tags", "--field-id", "[Sales]", "--limit", "1", "--full")
	for _, want := range []string{"Published meaning", "Physical meaning", "column-meta", "finance", "[Sales]", "ColumnField", "Territories", `"hidden":false`, `"semantic_role":"Country/Region"`, `"default_format":"Fixture format"`} {
		if !strings.Contains(schema, want) {
			t.Fatalf("missing %s: %s", want, schema)
		}
	}
	if strings.Contains(schema, "[Cost]") {
		t.Fatalf("unselected field leaked: %s", schema)
	}
	before = calls.Load()
	cached := run("content", "datasource", "schema", "--id", "ds-1", "--descriptions", "--tags", "--cache", "--field-id", "[Sales]", "--full")
	if calls.Load() != before || !strings.Contains(cached, "Published meaning") || !strings.Contains(cached, "Territories") {
		t.Fatalf("cache enrichment lost: %s", cached)
	}
	plain := run("content", "datasource", "schema", "--id", "ds-1", "--cache", "--full")
	if calls.Load() != before || !strings.Contains(plain, "[Cost]") || !strings.Contains(plain, "[Sales]") {
		t.Fatalf("bounded schema read failed to cache complete observations: %s", plain)
	}
	if strings.Contains(plain, "Published meaning") {
		t.Fatalf("optional metadata emitted unrequested: %s", plain)
	}
	run("content", "datasource", "schema", "--id", "ds-1")
	before = calls.Load()
	preserved := run("content", "datasource", "schema", "--id", "ds-1", "--descriptions", "--cache", "--field-id", "[Sales]")
	if calls.Load() != before || !strings.Contains(preserved, "Published meaning") {
		t.Fatalf("plain schema erased metadata observation: %s", preserved)
	}
	for _, omitted := range []string{"finance", "Territories", "Country/Region", "Fixture format"} {
		if strings.Contains(preserved, omitted) {
			t.Fatalf("compact description view included %s: %s", omitted, preserved)
		}
	}
	denyDataConnection.Store(true)
	catalog := run("content", "datasource", "schema", "--id", "ds-1", "--catalog", "--full", "--limit", "1", "--table", "orders")
	for _, want := range []string{`"caption":"Revenue"`, `"provenance":"metadata_graphql"`, `"type":"ColumnField"`, `"folder_name":"Territories"`, `"total_complete":true`} {
		if !strings.Contains(catalog, want) {
			t.Fatalf("Catalog schema omitted %s: %s", want, catalog)
		}
	}
	for _, unrequested := range []string{"Published meaning", "Physical meaning", "finance"} {
		if strings.Contains(catalog, unrequested) {
			t.Fatalf("Catalog schema included unrequested %s: %s", unrequested, catalog)
		}
	}
	details := run("content", "datasource", "schema", "--id", "ds-1", "--catalog", "--all", "--descriptions", "--tags", "--full")
	for _, want := range []string{"Published meaning", "Physical meaning", "finance", `"semantic_role":"Country/Region"`, `"default_format":"Fixture format"`} {
		if !strings.Contains(details, want) {
			t.Fatalf("Catalog details omitted %s: %s", want, details)
		}
	}
	incompleteCatalog.Store(true)
	var partial strings.Builder
	code := app.Run(t.Context(), []string{"content", "datasource", "schema", "--env", "test", "--id", "ds-1", "--catalog", "--full", "--field-id", "Sales", "--field-id", "Unobserved", "--json"}, &partial, options)
	if code == 0 || !strings.Contains(partial.String(), `"status":"partial"`) || !strings.Contains(partial.String(), `"total_complete":false`) ||
		!strings.Contains(partial.String(), `"caption":"Revenue"`) || !strings.Contains(partial.String(), "fixture later field page unavailable") {
		t.Fatalf("Catalog schema omitted confirmed fields or coverage after a later page failed: exit %d: %s", code, partial.String())
	}
}
