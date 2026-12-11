package metadataassets

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/catalog/audit"
)

func TestDatasourceTagsOnlyAudit(t *testing.T) {
	const source = `"id":"ds-meta","luid":"ds-1","name":"Sales"`
	for _, tc := range []struct {
		name, node, state string
		summary           audit.Summary
	}{
		{"empty", source + `,"tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}`, "missing", audit.Summary{Missing: 1}},
		{"present", source + `,"tagsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"Sales"}]}`, "present", audit.Summary{Present: 1}},
		{"unobserved", source + `,"tagsConnection":null`, "unknown", audit.Summary{Unknown: 1}},
		{"wrong LUID", `"id":"ds-meta","luid":"other","name":"Sales"`, "", audit.Summary{}},
		{"no metadata identity", `"luid":"ds-1","name":"Sales"`, "", audit.Summary{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req struct {
					Query     string
					Variables struct{ Parent string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if req.Variables.Parent != "ds-1" || !strings.Contains(req.Query, "tagsConnection") || strings.Contains(req.Query, "fieldsConnection") || strings.Contains(req.Query, "upstreamColumnsConnection") {
					t.Errorf("unexpected tag request: %+v", req)
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				w.Header().Set("X-Tableau-Request-Id", "tag-read")
				fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{%s}]}}}`, tc.node)
			})
			out, err := audit.Execute(t.Context(), c, audit.Input{Type: "datasource", ID: "ds-1", Checks: []string{"tags"}})
			if calls.Load() != 1 {
				t.Fatalf("requests = %d", calls.Load())
			}
			if tc.state == "" {
				if err == nil || out.Complete || out.Status != "partial" || out.Scanned != 0 || len(out.Findings) != 0 {
					t.Fatalf("invalid identity assessed: %+v, %v", out, err)
				}
				return
			}
			status := "audited"
			if tc.state == "unknown" {
				status = "partial"
			}
			if err != nil || out.Summary != tc.summary || out.Complete != (tc.state != "unknown") || out.Status != status || out.ObservedAt == "" || out.RequestID != "tag-read" || out.Scanned != 1 || len(out.Findings) != 1 {
				t.Fatalf("audit = %+v, %v", out, err)
			}
			if f := out.Findings[0]; f.State != tc.state || f.Check != "tags" || f.MetadataID != "ds-meta" || f.LUID != "ds-1" || f.Name != "Sales" {
				t.Fatalf("finding = %+v", f)
			}
		})
	}
}
