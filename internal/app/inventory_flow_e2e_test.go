package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/cache"
)

func TestFlowInventoryFullSummariesThroughCLI(t *testing.T) {
	const detailed = `<flow id="daily" name="Daily" fileType="tflx" description="Prepare sales" createdAt="2026-01-01T00:00:00Z" updatedAt="2026-02-01T00:00:00Z">
		<project id="child" name="Old name"/><owner id="owner"/><tags><tag label="Sales"/><tag label="Daily"/></tags>
	</flow>`
	const minimal = `<flow id="weekly" name="Weekly"><project id="root"/></flow>`
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects>
				<project id="root" name="Ops"/><project id="child" name="Reporting" parentProjectId="root"/>
			</projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/flows"):
			count, rows := 2, minimal+detailed
			if r.URL.Query().Get("filter") == "name:eq:Daily" {
				count, rows = 1, detailed
			}
			_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="%d"/><flows>%s</flows></tsResponse>`, count, rows)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	want := []any{
		map[string]any{
			"luid": "daily", "name": "Daily", "project_luid": "child", "project_name": "Reporting", "project_path": "Ops/Reporting",
			"file_type": "tflx", "owner_luid": "owner", "description": "Prepare sales", "tags": []any{"Daily", "Sales"},
			"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-02-01T00:00:00Z",
		},
		map[string]any{"luid": "weekly", "name": "Weekly", "project_luid": "root", "project_name": "Ops", "project_path": "Ops"},
	}
	options := cacheResilienceOptions(t, server)
	check := func(rows []any, flags ...string) {
		t.Helper()
		args := append([]string{"content", "flow", "list", "--full"}, flags...)
		exit, result := resultContractJSON(t, args, options)
		if exit != 0 || !reflect.DeepEqual(result["flows"], rows) {
			t.Fatalf("flags=%v exit=%d result=%v want flows=%v", flags, exit, result, rows)
		}
	}
	check(want[:1], "--all", "--name", "Daily")
	check(want[:1], "--cache", "--name", "Daily")
	check(want, "--all")
	check(want, "--cache", "--all")

	// The CLI omits empty metadata, but the cache summary retains its keys.
	store := targetCacheFixture(t, options.ConfigPath, nil)
	result, err := store.ReadResources(t.Context(), cache.ResourceQuery{Environment: "production", Kind: "flow", LUID: "weekly", Limit: 1})
	if err != nil || len(result.Entries) != 1 {
		t.Fatalf("weekly summary: entries=%d err=%v", len(result.Entries), err)
	}
	var summary map[string]any
	if err := json.Unmarshal(result.Entries[0].Payload, &summary); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"file_type", "updated_at", "owner_luid", "description", "created_at"} {
		if summary[field] != "" {
			t.Errorf("expected empty %s in %v", field, summary)
		}
	}
	if !reflect.DeepEqual(summary["tags"], []any{}) {
		t.Errorf("expected empty tags in %v", summary)
	}
}
