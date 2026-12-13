package metadataassets

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/catalog/read"
)

func TestExactDatabaseCoverageWarning(t *testing.T) {
	const warning = `{"message":"Results incomplete","extensions":{"code":"TIME_LIMIT_EXCEEDED"}}`
	const node = `{"id":"meta","luid":"rest","name":"Fixture","__typename":"File","isEmbedded":true,"tagsConnection":null}`
	const body = `{"warnings":[` + warning + `],"data":{"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[` + node + `]}}}`
	var calls atomic.Int32
	client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("X-Tableau-Request-Id", "warning-request")
		io.WriteString(w, body)
	})
	out, err := read.InspectDatabase(t.Context(), client, read.DatabaseInspectInput{MetadataID: "meta"})
	if err == nil || !strings.Contains(err.Error(), "TIME_LIMIT_EXCEEDED: Results incomplete") || out.Status != "partial" || calls.Load() != 1 {
		t.Fatalf("inspection = %+v, error = %v, requests = %d", out, err, calls.Load())
	}
	if v := out.Item; v == nil || v.MetadataID != "meta" || v.Name != "Fixture" || v.LUID != "rest" || v.Type != "File" || !v.Embedded || v.TagsObserved || v.Description != nil || out.RequestID != "warning-request" || out.ObservedAt == "" {
		t.Fatalf("unexpected partial observation: %+v, item = %+v", out, out.Item)
	}
	page, err := client.DiscoverDatabases(t.Context(), Query{MetadataID: "meta", Limit: 2})
	if err == nil || len(page.Items) != 1 || page.Complete || page.NextCursor != "" {
		t.Fatalf("page = %+v, error = %v", page, err)
	}
	for _, q := range []Query{{}, {Text: "Fixture"}, {Name: "Fixture"}, {LUID: "rest"}, {MetadataID: "meta", Cursor: "after"}} {
		if p, err := client.DiscoverDatabases(t.Context(), q); err == nil || len(p.Items) != 0 {
			t.Errorf("query %+v returned %+v, error = %v", q, p, err)
		}
	}
	for name, change := range map[string][2]string{
		"mismatch":           {`"meta"`, `"other"`},
		"obfuscated":         {`"Fixture"`, "null"},
		"missing coverage":   {`"hasNextPage":false`, ""},
		"inconsistent total": {`"totalCount":1`, `"totalCount":2`},
		"duplicate":          {`"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[`, `"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[` + node + `,`},
		"more":               {`"hasNextPage":false`, `"hasNextPage":true,"endCursor":"next"`},
		"decode error":       {`"isEmbedded":true`, `"isEmbedded":42`},
		"graphql error":      {`"data":`, `"errors":[` + warning + `],"data":`},
		"mixed warnings":     {warning, warning + `,{"message":"Restricted","extensions":{"code":"USER_VISIBILITY_IS_LIMITED"}}`},
		"unknown warning":    {"TIME_LIMIT_EXCEEDED", "UNKNOWN"},
		"error severity":     {`"code":"TIME_LIMIT_EXCEEDED"`, `"code":"TIME_LIMIT_EXCEEDED","severity":"ERROR"`},
		"conflicting codes":  {`"extensions":`, `"code":"PERMISSION_DENIED","extensions":`},
		"malformed warning":  {warning, warning + `,null`},
	} {
		t.Run(name, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, strings.Replace(body, change[0], change[1], 1))
			})
			out, err := read.InspectDatabase(t.Context(), c, read.DatabaseInspectInput{MetadataID: "meta"})
			if err == nil || out.Item != nil || out.Status != "failed" {
				t.Fatalf("inspection = %+v, error = %v", out, err)
			}
		})
	}
}
