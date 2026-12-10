package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/lineage"
	"github.com/ahillspace/tadx/internal/managedpolicy"
)

// The preview's CLI operation must work on a site without a local workspace.
func TestInspectLineageShowsWorkbookSourcesWithoutDownloading(t *testing.T) {
	var denyEmbedded atomic.Bool
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.29/auth/signin":
			fmt.Fprint(w, `{"credentials":{"token":"fixture-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case "/api/metadata/graphql":
			var req struct {
				Query     string
				Variables struct {
					RootLUID string `json:"rootLuid"`
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Variables.RootLUID != "wb-1" {
				t.Errorf("unexpected lineage query: root %q, error %v", req.Variables.RootLUID, err)
			}
			root := map[string]any{"id": "m-book", "luid": "wb-1", "name": "Sales workbook"}
			for _, field := range []string{"upstreamDatasourcesConnection", "upstreamDatabasesConnection", "upstreamTablesConnection", "embeddedDatasourcesConnection"} {
				if !strings.Contains(req.Query, field) {
					continue
				}
				nodes := []any{}
				switch field {
				case "upstreamDatasourcesConnection":
					nodes = append(nodes, map[string]any{"id": "m-source", "luid": "ds-1", "name": "Published source"})
				case "embeddedDatasourcesConnection":
					if denyEmbedded.Load() {
						fmt.Fprint(w, `{"errors":[{"message":"Not permitted","extensions":{"code":"ACCESS_DENIED"}}]}`)
						return
					}
					nodes = append(nodes, map[string]any{"id": "m-embedded", "name": "Embedded source"})
				}
				root[field] = map[string]any{"totalCount": len(nodes), "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": nodes}
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"workbooksConnection": map[string]any{"totalCount": 1, "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": []any{root}}}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config.yaml")
	body := fmt.Sprintf("version: 1\nenvironments:\n  test:\n    url: %s\n    site_content_url: ''\n    api_version: '3.29'\n    auth:\n      type: pat\n      pat_name_env: LINEAGE_FIXTURE_NAME\n      pat_secret_env: LINEAGE_FIXTURE_SECRET\n", server.URL)
	if err := os.WriteFile(config, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LINEAGE_FIXTURE_NAME", "fixture-name")
	t.Setenv("LINEAGE_FIXTURE_SECRET", "fixture-value")
	home := t.TempDir()
	options := Options{ConfigPath: config, HTTPClient: server.Client(), UserHomeDir: func() (string, error) { return home, nil }, managedPolicy: fixtureManagedPolicy{state: managedpolicy.StateActive, allowed: map[string]bool{"lineage.inspect": true}}}
	for _, partial := range []bool{false, true} {
		denyEmbedded.Store(partial)
		var buf bytes.Buffer
		code := Run(t.Context(), []string{"catalog", "lineage", "inspect", "--kind", "workbook", "--id", "wb-1", "--env", "test", "--full", "--json"}, &buf, options)
		var graph lineage.Inspection
		if partial {
			var envelope struct {
				Output lineage.Inspection
				Error  struct{ ID string }
			}
			if err := json.Unmarshal(buf.Bytes(), &envelope); err != nil || code == 0 || envelope.Error.ID != "lineage.inspect.read" {
				t.Fatalf("partial result: code=%d, %s", code, buf.String())
			}
			graph = envelope.Output
		} else if err := json.Unmarshal(buf.Bytes(), &graph); err != nil || code != 0 {
			t.Fatalf("full result: code=%d, %s", code, buf.String())
		}
		if graph.Root.RESTLUID != "wb-1" || graph.Complete == partial || graph.Environment != "test" || graph.Server != server.URL {
			t.Fatalf("incorrect lineage identity or coverage: %+v", graph)
		}
		edges := map[string]string{}
		for _, e := range graph.Edges {
			edges[e.Relationship] = e.FromMetadataID + ">" + e.ToMetadataID
		}
		if edges["upstream"] != "m-source>m-book" || (!partial && edges["contains"] != "m-book>m-embedded") || (partial && edges["contains"] != "") {
			t.Fatalf("incorrect workbook relations: %v", edges)
		}
	}
}
