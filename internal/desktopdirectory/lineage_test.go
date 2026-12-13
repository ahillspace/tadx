package desktopdirectory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLineagePreviewUsesTheSelectedSiteAndPreservesPartialResults(t *testing.T) {
	root := Root{ID: "team", Server: "https://example.test", Site: "reports"}
	key := directoryKey(root, "workbook", "", "wb-1")
	server := root.Server
	reads := 0
	d := NewDirectory(func(ctx context.Context, args []string) (map[string]any, error) {
		switch args[0] {
		case "env":
			return inventoryDoc(t, `{"page":{"more_available":false},"environments":[{"alias":"team","server_url":"https://example.test","site_content_url":"reports"}]}`), nil
		case "cache":
			return inventoryDoc(t, `{"status":"ready","generation":{"stale":false}}`), nil
		case "content":
			doc := inventoryDoc(t, `{"source":{"mode":"cache","coverage":"complete"},"page":{"more_available":false}}`)
			rows := []any{}
			if args[1] == "workbook" {
				rows = append(rows, map[string]string{"luid": "wb-1", "name": "Test workbook"})
			}
			doc[args[1]+"s"] = rows
			return doc, nil
		case "catalog":
			reads++
			if strings.Join(args, " ") != "catalog lineage inspect --environment team --kind workbook --id wb-1" {
				t.Fatalf("unexpected invocation %v", args)
			}
			g := inventoryDoc(t, `{"environment":"team","site":"reports","root":{"kind":"workbook","rest_luid":"wb-1","metadata_id":"private-book"},"nodes":[{"metadata_id":"private-book","kind":"workbook","name":"Test workbook"},{"metadata_id":"private-ds","kind":"datasource","name":"Published source"}],"edges":[{"from_metadata_id":"private-ds","to_metadata_id":"private-book","relationship":"upstream"}],"complete":false,"warnings":["support text"]}`)
			g["server"] = server
			return map[string]any{"output": g}, errors.New("partial")
		default:
			t.Fatalf("unexpected call: %v", args)
			return nil, nil
		}
	})
	if _, err := d.Lineage(t.Context(), "team", "wb-1"); err == nil || reads != 0 {
		t.Fatal("unselected LUID accepted")
	}
	got, err := d.Lineage(t.Context(), "team", key)
	if err != nil {
		t.Fatal(err)
	}
	v := got.(lineageView)
	if v.Complete || v.Notice == "" || len(v.Edges) != 1 || v.Edges[0].From != v.Nodes[1].ID || v.Edges[0].To != v.Root {
		t.Fatalf("lost partial relationships: %+v", v)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "private-") || strings.Contains(string(b), "support text") || strings.Contains(string(b), "wb-1") {
		t.Fatalf("returned internal data: %s", b)
	}
	server = "https://different.test"
	if _, err = d.Lineage(t.Context(), "team", key); err == nil {
		t.Fatal("accepted a graph from a rebound environment")
	}
}

func TestLocalLineageReadsTheSelectedWorkspaceArtifact(t *testing.T) {
	const graph = `{"complete":true,"direction":"both","depth":2,
		"nodes":[{"metadata_id":"private-book","kind":"workbook","rest_luid":"book","name":"Workbook"},
			{"metadata_id":"private-local","kind":"embedded_datasource","name":"Local source"},
			{"metadata_id":"private-linked","kind":"published_datasource","name":"Composed source"},
			{"metadata_id":"private-parent","kind":"published_datasource","name":"Parent source"}],
		"edges":[{"from_metadata_id":"private-book","to_metadata_id":"private-local","relationship":"contains"},
			{"from_metadata_id":"private-linked","to_metadata_id":"private-book","relationship":"upstream"},
			{"from_metadata_id":"private-parent","to_metadata_id":"private-linked","relationship":"upstream"}],
		"warnings":["private diagnostics"]}`
	for _, tc := range []struct{ kind, metadata string }{
		{"workbook", `{"kind":"workbook","tableau_id":"book","lineage_sidecar":"lineage.json"}`},
		{"lineage", `{"kind":"lineage","tableau_id":"book","metadata_id":"private-book","resource_kind":"workbook","lineage_path":"lineage.json"}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			d, key, _ := lineageWorkspace(t, tc.kind, tc.metadata, graph)
			got, err := d.LocalLineage(t.Context(), "Studio", key)
			if err != nil {
				t.Fatal(err)
			}
			v := got.(lineageView)
			want := lineageEdge{From: "n3", To: "n2", Relationship: "upstream"}
			if !v.Complete || len(v.Nodes) != 4 || len(v.Edges) != 3 || v.Nodes[2].Kind != "datasource" || !slices.Contains(v.Edges, want) {
				t.Fatalf("lineage graph = %+v", v)
			}
			raw, _ := json.Marshal(v)
			if strings.Contains(string(raw), "private") {
				t.Fatalf("lineage exposed internal fields: %s", raw)
			}
			if _, err := d.LocalLineage(t.Context(), "Studio", "book"); err == nil {
				t.Fatal("accepted a raw Tableau ID as the workspace selection")
			}
		})
	}
}

func TestLocalLineageShowsOnlyKnownReferencesWithoutAUsableCapture(t *testing.T) {
	for _, tc := range []struct{ name, kind, metadata, graph, source, notice string }{
		{"legacy workbook", "workbook", `{"kind":"workbook","tableau_id":"book","published_datasources":[{"luid":"private-ds","name":"Published source"}]}`, "", "Published source", "No lineage was saved"},
		{"composed datasource", "datasource", `{"kind":"datasource","tableau_id":"book","lineage_sidecar":"lineage.json","parent_datasource_urls":["https://user:private@example.test/datasources/Parent?token=private"]}`, "{", "Parent", "could not be read"},
		{"unexpected root", "workbook", `{"kind":"workbook","tableau_id":"book","lineage_sidecar":"lineage.json","published_datasources":[{"luid":"private-ds","name":"Published source"}]}`,
			`{"nodes":[{"metadata_id":"other","kind":"workbook","rest_luid":"wrong","name":"Foreign workbook"}]}`, "Published source", "could not be read"},
		{"pulse definition", "pulse-definition", `{"kind":"pulse-definition","tableau_id":"book","datasource_luid":"private-ds"}`, "", "Published data source", "No lineage was saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, key, _ := lineageWorkspace(t, tc.kind, tc.metadata, tc.graph)
			got, err := d.LocalLineage(t.Context(), "Studio", key)
			if err != nil {
				t.Fatal(err)
			}
			v := got.(lineageView)
			if v.Complete || !strings.Contains(v.Notice, tc.notice) || len(v.Nodes) != 2 || v.Nodes[1].Name != tc.source ||
				len(v.Edges) != 1 || v.Edges[0] != (lineageEdge{From: v.Nodes[1].ID, To: v.Root, Relationship: "upstream"}) {
				t.Fatalf("lineage graph = %+v", v)
			}
			raw, _ := json.Marshal(v)
			if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "example.test") || strings.Contains(string(raw), "Foreign workbook") {
				t.Fatalf("lineage exposed unrelated fields: %s", raw)
			}
		})
	}
}

func TestLocalWorkbookLineageIncludesExactDownloadedDatasourceInputs(t *testing.T) {
	const metadata = `{"kind":"workbook","tableau_id":"book","source_site_luid":"site-1","source_server_origin":"https://example.test","published_datasources":[
		{"luid":"published-1","name":"Composed source","local_artifact_path":"artifacts/datasource/composed"},
		{"luid":"published-2","name":"Foreign source","local_artifact_path":"artifacts/datasource/foreign"}]}`
	d, key, workspace := lineageWorkspace(t, "workbook", metadata, "")
	const graph = `{"complete":true,"direction":"both","depth":1,"nodes":[
		{"metadata_id":"private-linked","kind":"published_datasource","rest_luid":"published-1","name":"Composed source"},
		{"metadata_id":"private-parent","kind":"published_datasource","rest_luid":"parent-1","name":"Parent source"}],
		"edges":[{"from_metadata_id":"private-parent","to_metadata_id":"private-linked","relationship":"upstream"}]}`
	for _, item := range []struct{ directory, metadata, graph string }{
		{"composed", `{"kind":"datasource","tableau_id":"published-1","source_site_luid":"site-1","source_server_origin":"https://example.test","lineage_sidecar":"lineage.json"}`, graph},
		{"foreign", `{"kind":"datasource","tableau_id":"published-2","source_site_luid":"site-2","source_server_origin":"https://example.test","parent_datasource_urls":["Unrelated parent"]}`, ""},
	} {
		dir := filepath.Join(workspace, "artifacts", "datasource", item.directory)
		writeLineageFixture(t, dir, item.metadata, item.graph)
	}
	got, err := d.LocalLineage(t.Context(), "Studio", key)
	if err != nil {
		t.Fatal(err)
	}
	view := got.(lineageView)
	if len(view.Nodes) != 4 || len(view.Edges) != 3 || view.Nodes[2].Name != "Parent source" ||
		view.Edges[1] != (lineageEdge{From: view.Nodes[2].ID, To: view.Nodes[1].ID, Relationship: "upstream"}) {
		t.Fatalf("lineage didn't preserve the selected download's dependency: %+v", view)
	}
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), "Unrelated parent") || strings.Contains(string(raw), "private-") {
		t.Fatalf("graph included relations from the wrong source or provider IDs: %s", raw)
	}
}

func lineageWorkspace(t *testing.T, kind, metadata, graph string) (*Directory, string, string) {
	t.Helper()
	root := Root{ID: "Studio", Name: "Studio", Identity: "registered", Root: t.TempDir()}
	relative := "artifacts/" + kind + "/item"
	writeLineageFixture(t, filepath.Join(root.Root, filepath.FromSlash(relative)), metadata, graph)
	d := NewDirectory(func(_ context.Context, args []string) (map[string]any, error) {
		switch strings.Join(args, " ") {
		case "workspace list --all":
			doc := inventoryDoc(t, `{"page":{"more_available":false},"workspaces":[{"name":"Studio","id":"registered","available":true,"manifest_valid":true}]}`)
			doc["workspaces"].([]any)[0].(map[string]any)["root"] = root.Root
			return doc, nil
		case "workspace status --workspace Studio --all":
			doc := inventoryDoc(t, `{"workspace":{"name":"Studio","id":"registered"},"artifacts":{"scan_complete":true,"more_available":false,"artifacts":[]}}`)
			doc["workspace"].(map[string]any)["root"] = root.Root
			doc["artifacts"].(map[string]any)["artifacts"] = []map[string]string{{"kind": kind, "luid": "book", "name": "Saved item", "state": "clean", "path": relative}}
			return doc, nil
		default:
			t.Fatalf("lineage made an unexpected command call %v", args)
			return nil, nil
		}
	})
	return d, directoryKey(root, kind, relative, "book"), root.Root
}

func writeLineageFixture(t *testing.T, dir, metadata, graph string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(metadata), 0600); err != nil {
		t.Fatal(err)
	}
	if graph != "" {
		if err := os.WriteFile(filepath.Join(dir, "lineage.json"), []byte(graph), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
