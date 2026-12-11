package metadataassets

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/catalog/search"
	"github.com/ahillspace/tadx/internal/value"
)

func TestCatalogSearchOmitsTagsAcrossTypesAndPages(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables struct{ Parent, After string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(req.Query, "tagsConnection") {
			t.Errorf("search requested tags: %s", req.Query)
		}
		switch {
		case strings.Contains(req.Query, "items:databasesConnection"):
			io.WriteString(w, `{"data":{"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[
				{"id":"d","luid":"db","name":"Sales","description":"Sales data"}]}}}`)
		case strings.Contains(req.Query, "items:databaseTablesConnection"):
			io.WriteString(w, `{"data":{"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[
				{"id":"t","luid":"tbl","name":"Sales orders","fullName":"s.orders","schema":"s","database":{"id":"d","luid":"db","name":"Sales"}}]}}}`)
		case req.Variables.Parent == "tbl" && req.Variables.After == "":
			io.WriteString(w, `{"data":{"parents":{"nodes":[{"luid":"tbl","items":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},
				"nodes":[{"id":"a","name":"Date"}]}}]}}}`)
		case req.Variables.Parent == "tbl" && req.Variables.After == "next":
			io.WriteString(w, `{"data":{"parents":{"nodes":[{"luid":"tbl","items":{"totalCount":2,"pageInfo":{"hasNextPage":false},
				"nodes":[{"id":"b","name":"Amount","description":"Sales data","table":{"id":"t","luid":"tbl","name":"Sales orders"}}]}}]}}}`)
		default:
			t.Errorf("unexpected request: %+v", req)
		}
	})
	out, err := search.Execute(t.Context(), c, search.Input{Query: "sales", Types: []string{"database", "table", "column"}, TableID: "tbl"})
	db := value.MetadataIdentity{MetadataID: "d", LUID: "db", Name: "Sales", Type: "database"}
	table := value.MetadataIdentity{MetadataID: "t", LUID: "tbl", Name: "Sales orders", Type: "table"}
	description := "Sales data"
	want := []search.Item{
		{MetadataIdentity: db, Description: &description},
		{MetadataIdentity: table, Parent: db, FullName: "s.orders", Schema: "s"},
		{MetadataIdentity: value.MetadataIdentity{MetadataID: "b", Name: "Amount", Type: "column"}, Parent: table, Description: &description},
	}
	if err != nil || !out.Complete || out.Scanned != 4 || out.Page.Total != 3 || !reflect.DeepEqual(out.Items, want) {
		t.Fatalf("search result %+v, error %v", out, err)
	}
}

func TestDiscoveryRequestsTagsByDefault(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), "tagsConnection") {
			t.Errorf("expected discovery with tags, got %s, error %v", body, err)
		}
		io.WriteString(w, `{"data":{"items":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}`)
	})
	if _, err := c.DiscoverDatabases(t.Context(), Query{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiscoverTables(t.Context(), Query{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiscoverColumns(t.Context(), Query{}); err != nil {
		t.Fatal(err)
	}
}
