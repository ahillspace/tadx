package metadataassets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/ahillspace/tadx/actions/catalog/read"
	"github.com/ahillspace/tadx/internal/tableau"
)

func TestScopedColumnListRetainsConfirmedPageOnParentConflict(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct{ After string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Variables.After == "" {
			w.Header().Set("X-Tableau-Request-Id", "confirmed")
			io.WriteString(w, `{"data":{"parents":{"nodes":[{"luid":"table-1","items":{
				"totalCount":3,"pageInfo":{"hasNextPage":true,"endCursor":"next"},
				"nodes":[{"id":"a","name":"A"},{"id":"b","name":"B","table":{"id":"meta-table"}}]
			}}]}}}`)
			return
		}
		w.Header().Set("X-Tableau-Request-Id", "conflict")
		io.WriteString(w, `{"data":{"parents":{"nodes":[{"luid":"table-1","items":{
			"totalCount":3,"pageInfo":{"hasNextPage":false},
			"nodes":[{"id":"c","name":"C","table":{"luid":"table-2"}}]
		}}]}}}`)
	})
	out, err := read.ListColumns(t.Context(), c, read.ColumnListInput{TableID: "table-1", All: true})
	protocol, ok := errors.AsType[*tableau.ProtocolError](err)
	if !ok || protocol.RequestID() != "conflict" || out.Status != "partial" || out.Complete || out.RequestID != "confirmed" ||
		len(out.Items) != 2 || out.Items[0].MetadataID != "a" || out.Items[1].Table.MetadataID != "meta-table" {
		t.Fatalf("result %+v, error %v", out, err)
	}
}

func TestScopedTableDiscoveryChecksBothParentIdentities(t *testing.T) {
	for _, tc := range []struct {
		outer, nested string
		conflict      bool
	}{
		{"db-1", "db-2", true},
		{"db-2", "db-1", true},
		{"db-1", "db-1", false},
		{"db-1", "", false},
	} {
		t.Run(tc.outer+"/"+tc.nested, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"luid":%q,"items":{
					"totalCount":1,"pageInfo":{"hasNextPage":false},
					"nodes":[{"id":"meta-table","name":"Orders","database":{"luid":%q}}]
				}}]}}}`, tc.outer, tc.nested)
			})
			page, err := c.DiscoverTables(t.Context(), Query{ParentLUID: "db-1"})
			if tc.conflict {
				if _, ok := errors.AsType[*tableau.ProtocolError](err); !ok || len(page.Items) != 0 {
					t.Fatalf("expected protocol failure, got %+v, %v", page, err)
				}
			} else if err != nil || !page.Complete || len(page.Items) != 1 || page.Items[0].Database.LUID != tc.nested {
				t.Fatalf("page %+v, error %v", page, err)
			}
		})
	}
}
