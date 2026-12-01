package app

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	ds "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/value"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func TestTDSImpactQualifiedCLIComparesFreshReadsAndRetainsPartialEvidence(t *testing.T) {
	h := newTDSWorkflowCLI(t)
	impact := []string{"impact", "--work-copy", fixtureTDSCopy}
	requireTDSJSON(t, h.ds(false, impact...), "datasource.impact.origin_unknown")

	h.options = withSiteMutationConsent(t, h.options, true)
	h.ds(true, "checkout", "--id", fixtureTDSOriginal)
	h.options = withSiteMutationConsent(t, h.options, false)
	var graphReads atomic.Int32
	h.fixture.mu.Lock()
	h.fixture.auditProbe = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "metadata") {
			graphReads.Add(1)
		}
		return false
	}
	h.fixture.mu.Unlock()
	requireTDSJSON(t, h.ds(true, impact...), `"differences":[]`, `"complete":true`, `"lineage_status":"not_needed"`)
	h.fixture.mu.Lock()
	h.fixture.copy["TableDescription/Orders"] = value.TDSElement{Name: "Orders", Description: new("Draft table description")}
	h.fixture.mu.Unlock()
	requireTDSJSON(t, h.ds(true, impact...), `"property":"description"`, `"category":"documentation"`, "Draft table description", `"lineage_status":"not_needed"`)
	if graphReads.Load() != 0 {
		t.Fatal("requested field lineage for a table description")
	}
	// The original can drift after checkout; this is a comparison of current states.
	h.fixture.mu.Lock()
	h.fixture.source["Column/Sales"] = value.TDSElement{Name: "Sales", Column: &value.TDSColumn{Caption: new("Revenue"), Role: new("MEASURE"), Type: new("CONTINUOUS")}}
	h.fixture.mu.Unlock()
	failed := h.ds(false, impact...)
	requireTDSJSON(t, failed, "datasource.impact.incomplete", `"complete":false`, `"lineage_status":"unavailable"`, `"catalog_match":"unknown"`, "MEASURE", "DIMENSION", "CONTINUOUS", "ORDINAL", "source_observed_at", "copy_observed_at", "lineage_observed_at")
	n := graphReads.Load()
	if n == 0 {
		t.Fatal("missing Catalog call")
	}
	policy := h.options.managedPolicy.(fixtureManagedPolicy)
	delete(policy.allowed, "lineage.pull")
	requireTDSJSON(t, h.ds(false, impact...), `"lineage_status":"denied"`, "Managed policy denied lineage.pull", "CONTINUOUS", "ORDINAL")
	delete(policy.allowed, "datasource.elements")
	requireTDSJSON(t, h.ds(false, impact...), "policy.denied", "datasource.elements")
	if graphReads.Load() != n || h.fixture.writeCount() != 1 {
		t.Fatal("managed denial reached Catalog or impact mutated Tableau")
	}
}

// Exercise the production typed Metadata queries. Empty relationship pages in
// this fixture are explicit responses, just as they must be on Tableau.
func TestTDSImpactQualifiedCLITracesCatalogAndKeepsConfirmedUsesOnPartialVisibility(t *testing.T) {
	h := newTDSWorkflowCLI(t)
	h.options = withSiteMutationConsent(t, h.options, true)
	h.ds(true, "checkout", "--id", fixtureTDSOriginal)
	h.ds(true, "set-column-role", "--work-copy", fixtureTDSCopy, "--field", "Sales", "--role", "MEASURE")
	h.options = withSiteMutationConsent(t, h.options, false)
	node := func(id, typ, name string) map[string]any {
		return map[string]any{"id": id, "__typename": typ, "name": name}
	}
	nodes := map[string]map[string]any{
		"ds":    node("ds", "PublishedDatasource", "Orders"),
		"sales": node("sales", "ColumnField", "Repeated"), "other": node("other", "ColumnField", "Repeated"), "calc": node("calc", "CalculatedField", "Margin"),
		"hidden": node("hidden", "Sheet", "Hidden sheet"), "wrong": node("wrong", "Sheet", "Different field"), "dash": node("dash", "Dashboard", "Sales dashboard"),
		"book": node("book", "Workbook", "Sales review"), "weekly": node("weekly", "Workbook", "Weekly orders"),
	}
	nodes["ds"]["luid"] = fixtureTDSOriginal
	nodes["sales"]["fullyQualifiedName"] = "[Sales]"
	nodes["other"]["fullyQualifiedName"] = "[Other]"
	nodes["calc"]["fullyQualifiedName"] = "[Margin]"
	nodes["book"]["luid"] = "book-rest"
	nodes["weekly"]["luid"] = "weekly-rest"
	links := map[string]map[string][]string{
		"ds":     {"fieldsConnection": {"sales", "other", "calc"}, "downstreamWorkbooksConnection": {"book", "weekly"}},
		"sales":  {"referencedByCalculationsConnection": {"calc"}},
		"calc":   {"directSheetsConnection": {"hidden"}},
		"other":  {"directSheetsConnection": {"wrong"}},
		"hidden": {"workbook": {"book"}, "containedInDashboardsConnection": {"dash"}},
		"wrong":  {"workbook": {"weekly"}}, "dash": {"sheetsConnection": {"hidden"}, "workbook": {"book"}},
		"book":   {"sheetsConnection": {"hidden"}, "dashboardsConnection": {"dash"}},
		"weekly": {"sheetsConnection": {"wrong"}},
	}
	page := func(items []map[string]any) map[string]any {
		return map[string]any{"totalCount": len(items), "nodes": items, "pageInfo": map[string]bool{"hasNextPage": false}}
	}
	var limited atomic.Bool
	h.fixture.mu.Lock()
	h.fixture.auditProbe = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/metadata/graphql" {
			return false
		}
		var req struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return true
		}
		query, err := parser.ParseQuery(&ast.Source{Input: req.Query})
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return true
		}
		top := query.Operations[0].SelectionSet[0].(*ast.Field)
		id, _ := req.Variables["id"].(string)
		if id == "" {
			id = "ds"
		}
		result := maps.Clone(nodes[id])
		if result == nil {
			t.Errorf("unexpected lookup %s", id)
			w.WriteHeader(404)
			return true
		}
		for _, s := range top.SelectionSet {
			members := s.(*ast.Field)
			if members.Name != "nodes" {
				continue
			}
			for _, v := range members.SelectionSet {
				field := v.(*ast.Field)
				if len(field.SelectionSet) == 0 {
					continue
				}
				neighbors := []map[string]any{}
				for _, next := range links[id][field.Name] {
					neighbors = append(neighbors, nodes[next])
				}
				if strings.HasSuffix(field.Name, "Connection") {
					result[field.Name] = page(neighbors)
				} else if len(neighbors) > 0 {
					result[field.Name] = neighbors[0]
				} else {
					result[field.Name] = nil
				}
			}
		}
		response := map[string]any{"data": map[string]any{top.Alias: page([]map[string]any{result})}}
		if limited.Load() && id == "weekly" {
			response["warnings"] = []map[string]string{{"code": "USER_VISIBILITY_IS_LIMITED"}}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
		return true
	}
	h.fixture.mu.Unlock()
	impact := []string{"impact", "--work-copy", fixtureTDSCopy}
	var out ds.Impact
	got := h.ds(true, impact...)
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Complete || len(out.FieldUse) != 1 || out.FieldUse[0].MetadataID != "sales" || out.Confirmed != (ds.ImpactCounts{Workbooks: 1, Sheets: 1, Dashboards: 1, Calculations: 1}) || len(out.ConnectedOnly) != 1 || out.ConnectedOnly[0].MetadataID != "weekly" || out.LineageObservedAt == "" {
		t.Fatal(got)
	}
	requireTDSJSON(t, got, "directSheetsConnection", "referencedByCalculationsConnection", "Hidden sheet")
	limitedRows := []string{"impact", "--work-copy", fixtureTDSCopy, "--limit", "1"}
	full := h.ds(true, limitedRows...)
	cmd := h.process("content", "datasource", "impact", "--work-copy", fixtureTDSCopy, "--limit", "1", "--json")
	compact, err := cmd.Output()
	if err != nil {
		t.Fatalf("compact impact: %v: %s", err, compact)
	}
	for _, receipt := range []string{full, string(compact)} {
		requireTDSJSON(t, receipt, `"omitted_field_asset_pairs":3`, `"omitted_differences":1`, `"confirmed_uses":4`)
	}
	if strings.Contains(string(compact), `"path"`) || !strings.Contains(full, `"path"`) {
		t.Fatal("compact/full did not preserve scope and expand evidence")
	}
	requireTDSJSON(t, h.ds(false, "impact", "--work-copy", fixtureTDSCopy, "--limit", "101"), "between 1 and 100")
	if strings.Contains(got, "Different field") {
		t.Fatal("unrelated field's sheet counted as affected")
	}
	limited.Store(true)
	partial := h.ds(false, impact...)
	requireTDSJSON(t, partial, "datasource.impact.incomplete", "USER_VISIBILITY_IS_LIMITED", `"catalog_match":"exact"`, "Hidden sheet", "Weekly orders", `"lineage_status":"partial"`)
	if h.fixture.writeCount() != 2 {
		t.Fatal("impact wrote to Tableau")
	}
}
