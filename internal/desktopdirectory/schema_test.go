package desktopdirectory

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSiteDetailsReadsCatalogForTheExactSelectedItem(t *testing.T) {
	root := Root{ID: "team", Server: "https://example.test", Site: "reports"}
	key := directoryKey(root, "workbook", "", "wb-1")
	workbookLUID := "wb-1"
	reads := 0
	d := NewDirectory(func(_ context.Context, args []string) (map[string]any, error) {
		switch args[0] {
		case "env":
			return inventoryDoc(t, `{"page":{"more_available":false},"environments":[{"alias":"team","server_url":"https://example.test","site_content_url":"reports"}]}`), nil
		case "cache":
			return inventoryDoc(t, `{"status":"ready","generation":{"stale":false}}`), nil
		case "content":
			if args[2] == "schema" {
				reads++
				want := []string{"content", "workbook", "schema", "--environment", "team", "--id", "wb-1", "--catalog", "--all", "--descriptions", "--tags"}
				if !slices.Equal(args, want) {
					t.Fatalf("schema invocation = %v", args)
				}
				doc := inventoryDoc(t, `{"environment":"team","complete":true,"workbook":{"name":"Sales"},"datasources":[
					{"identity":{"name":"Orders"},"kind":"published","fields":[
						{"id":"private-field","caption":"Total","role":"measure","metadata":{
							"type":"CalculatedField","folder_name":"Metrics","hidden":true,"formula":"SUM([Subtotal])",
							"upstream_columns":[{"name":"Subtotal","table":{"name":"Sales Ledger"},"tags":["Certified"]}],
							"referenced_fields":[{"metadata_id":"private-reference","name":"Subtotal"}]}}]}]}`)
				doc["workbook"].(map[string]any)["luid"] = workbookLUID
				return doc, nil
			}
			doc := inventoryDoc(t, `{"source":{"mode":"cache","coverage":"complete"},"page":{"more_available":false}}`)
			doc[args[1]+"s"] = []any{}
			if args[1] == "workbook" {
				doc["workbooks"] = []map[string]string{{"luid": "wb-1", "name": "Sales"}}
			}
			return doc, nil
		default:
			t.Fatalf("unexpected call: %v", args)
			return nil, nil
		}
	})
	if _, err := d.siteDetails(t.Context(), root.ID, "wb-1"); err == nil || reads != 0 {
		t.Fatal("accepted an item outside the directory selection")
	}
	result, err := d.siteDetails(t.Context(), root.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	field := result.Groups[0].Fields[0]
	if field.Name != "Total" || field.Type != "CalculatedField" || field.Folder != "Metrics" ||
		!field.Hidden || field.UpstreamTable != "Sales Ledger" || len(field.References) != 1 {
		t.Fatalf("missing field details: %+v", field)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), "private-") {
		t.Fatalf("schema projection = %s, %v", encoded, err)
	}
	workbookLUID = "other"
	if _, err := d.siteDetails(t.Context(), root.ID, key); err == nil {
		t.Fatal("accepted schema for a different Tableau item")
	}
}

func TestDestinationNameSearchRunsOneBoundedLiveList(t *testing.T) {
	reads := 0
	d := NewDirectory(func(_ context.Context, args []string) (map[string]any, error) {
		if args[0] == "env" {
			return inventoryDoc(t, `{"page":{"more_available":false},"environments":[{"alias":"team","server_url":"https://example.test","site_content_url":"reports"}]}`), nil
		}
		reads++
		if !slices.Equal(args, []string{"content", "datasource", "list", "--environment", "team", "--name=Orders", "--limit", "25"}) {
			t.Fatalf("unexpected search invocation: %v", args)
		}
		return inventoryDoc(t, `{"datasources":[{"name":"Orders","luid":"ds-1","project_luid":"p-1","project_path":"Retail/Analytics","content_url":"orders"}],"page":{"more_available":true}}`), nil
	})
	if _, err := d.searchDatasources(t.Context(), "another-site", "Orders"); err == nil || reads != 0 {
		t.Fatal("searched an unregistered site")
	}
	view, err := d.searchDatasources(t.Context(), "team", " Orders ")
	if err != nil || len(view.Items) != 1 || view.Items[0].Project != "Retail/Analytics" || !view.More || reads != 1 {
		t.Fatalf("destination search = %+v, %v; list calls = %d", view, err, reads)
	}
}
