package desktopdirectory

import (
	"context"
	"encoding/json"
	"errors"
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
