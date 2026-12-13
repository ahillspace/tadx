package metadata

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
	"github.com/vektah/gqlparser/v2"
)

func TestTypedLineageQueriesMatchPinnedTableauSchema(t *testing.T) {
	schema, err := lineageFixtureSchema()
	if err != nil {
		t.Fatal(err)
	}
	if _, issues := gqlparser.LoadQuery(schema, lineageLookupQuery); len(issues) > 0 {
		t.Fatal(issues)
	}
	sel, _ := value.SelectLineageTypes(nil, nil, false)
	p := lineagePlan{direction: DirectionBoth, selected: typeSet{}, steps: map[planKey][]planStep{}}
	for _, s := range sel.Types {
		p.selected[s] = true
	}
	for parent := range lineageShapes {
		// A relationship can return an interface, then the next hop reads the concrete type.
		raw := json.RawMessage(fmt.Sprintf(`{"__typename":%q,"id":"meta","luid":"rest"}`, parent))
		if _, err := typedNode(tableau.Response{}, raw, parent); err != nil {
			t.Errorf("%s cannot serve as a lineage anchor: %v", parent, err)
		}
		steps := p.from(parent, 1)
		for i := 0; i < len(steps); i += 6 {
			group := steps[i:min(len(steps), i+6)]
			query := typedLineageQuery(parent, group, false)
			if _, issues := gqlparser.LoadQuery(schema, query); len(issues) > 0 {
				t.Errorf("%s: %s", parent, issues)
			}
			for _, step := range group {
				if strings.HasSuffix(step.r.field, "Connection") {
					if _, issues := gqlparser.LoadQuery(schema, typedLineageQuery(parent, []planStep{step}, true)); len(issues) > 0 {
						t.Fatalf("%s.%s: %s", parent, step.r.field, issues)
					}
				}
			}
		}
	}
}

func testRootLookupData(kind string, count int) string {
	d := map[string]any{}
	for _, field := range []string{"workbooksConnection", "publishedDatasourcesConnection", "flowsConnection"} {
		var nodes = []map[string]string{}
		if slices.Contains(strings.Fields(kind), field) {
			for i := 0; i < count; i++ {
				nodes = append(nodes, map[string]string{"id": fmt.Sprint(i), "luid": "rest", "name": "A"})
			}
		}
		d[field] = map[string]any{"totalCount": len(nodes), "nodes": nodes, "pageInfo": map[string]bool{"hasNextPage": false}}
	}
	b, _ := json.Marshal(map[string]any{"data": d})
	return string(b)
}

func TestInferLineageLUIDRequiresOneCompleteCrossKindMatch(t *testing.T) {
	good := testRootLookupData("flowsConnection", 1)
	for _, tt := range []struct{ label, body, want string }{
		{"flow", good, ""},
		{"no match", testRootLookupData("", 0), "no visible"},
		{"ambiguous within kind", testRootLookupData("workbooksConnection", 2), "multiple visible"},
		{"ambiguous across kinds", testRootLookupData("flowsConnection workbooksConnection", 1), "multiple visible"},
		{"omitted target", strings.Replace(good, "workbooksConnection", "bad", 1), "incomplete"},
		{"warning", strings.Replace(good, `{"data":`, `{"errors":[{"code":"NODE_LIMIT_EXCEEDED"}],"data":`, 1), "incomplete"},
		{"protected", strings.Replace(good, `"name":"A"`, `"name":"session-token"`, 1), "protected"},
	} {
		t.Run(tt.label, func(t *testing.T) {
			server, requests := lineageTestServer(t, []string{tt.body})
			defer server.Close()
			c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
			n, err := c.ResolveLineageRoot(t.Context(), "rest")
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("error %v", err)
				}
			} else if err != nil || n.Kind != "flow" || n.MetadataID != "0" || n.RESTLUID != "rest" {
				t.Fatalf("node %#v err %v", n, err)
			}
			if len(*requests) != 1 {
				t.Fatal("expected one combined root lookup")
			}
		})
	}
}

const testWBRoot = `{"data":{"workbooksConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb","luid":"rest","name":"Book"}]}}}`
const testWB = `"__typename":"Workbook","id":"wb","luid":"rest","name":"Book"`

func anchorJSON(fields string) string {
	return `{"data":{"anchor":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{` + fields + `}]}}}`
}
func TestTypedViewsPreserveHiddenIDsAndPartialFirstPages(t *testing.T) {
	sel, _ := value.SelectLineageTypes([]string{"views", "dashboards"}, nil, false)
	for _, tt := range []struct {
		label, last string
		complete    bool
		protected   bool
	}{
		{"complete", `{"__typename":"Sheet","id":"s2","luid":"","name":"Hidden"}`, true, false},
		{"protected", `{"__typename":"Sheet","id":"s2","luid":"","name":"session-token"}`, false, true},
		{"duplicate", `{"__typename":"Sheet","id":"s1","luid":"","name":"First"}`, false, false},
	} {
		t.Run(tt.label, func(t *testing.T) {
			first := anchorJSON(testWB + `,"dashboardsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"Dashboard","id":"d1","luid":"d-rest","name":"Dashboard"}]},"sheetsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"__typename":"Sheet","id":"s1","luid":"","name":"First"}]}`)
			last := anchorJSON(testWB + `,"sheetsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[` + tt.last + `]}`)
			server, requests := lineageTestServer(t, []string{testWBRoot, first, last})
			defer server.Close()
			c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
			out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindWorkbook, RESTLUID: "rest", Selection: &sel, PageSize: 1, Direction: DirectionDownstream})
			if (err == nil) != tt.complete || out.Complete != tt.complete || !slices.Contains(out.MatchIDs, "d1") || !slices.Contains(out.MatchIDs, "s1") || slices.Contains(out.MatchIDs, "s2") != tt.complete {
				t.Fatalf("err %v capture %#v", err, out)
			}
			wantStatus := "observed"
			if !tt.complete {
				wantStatus = "incomplete"
			}
			if !slices.Contains(out.Coverage, value.LineageTypeCoverage{Type: "dashboards", Status: "observed", Count: 1}) || !slices.Contains(out.Coverage, value.LineageTypeCoverage{Type: "views", Status: wantStatus, Count: len(out.MatchIDs) - 1}) {
				t.Fatalf("coverage %+v", out.Coverage)
			}
			if tt.protected && strings.Contains(fmt.Sprint(out, err), "session-token") {
				t.Fatal("credential was retained")
			}
			if len(*requests) != 3 || strings.Contains((*requests)[2].Query, "dashboardsConnection") || (*requests)[2].Variables["after"] != "next" {
				t.Fatal("unbounded or cross-connection continuation")
			}
			if out.Edges[0].Relationship != "contains" || out.Edges[0].ProviderRelation == "" {
				t.Fatalf("edges %#v", out.Edges)
			}
		})
	}
}

func TestTypedLineageRetainsOnlyConnectorsToSelectedColumns(t *testing.T) {
	sel, _ := value.SelectLineageTypes([]string{"columns"}, []string{"tables"}, false)
	noNodes := `{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}`
	table := `"__typename":"DatabaseTable","id":"table","luid":"table-rest","name":"Orders"`
	first := anchorJSON(testWB + `,"upstreamTablesConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{` + table + `}]},"upstreamVirtualConnectionTablesConnection":` + noNodes)
	second := anchorJSON(table + `,"columnsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"Column","id":"col","luid":"column-rest","name":"Amount"}]}`)
	server, requests := lineageTestServer(t, []string{testWBRoot, first, second})
	defer server.Close()
	c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "token-auth", siteLUID: "site"}, server.URL)
	out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindWorkbook, RESTLUID: "rest", Selection: &sel, Depth: 2, Direction: DirectionUpstream})
	if err != nil || !out.Complete || !slices.Equal(out.MatchIDs, []string{"col"}) || len(out.Nodes) != 3 || len(out.Edges) != 2 || len(out.Coverage) != 1 || out.Coverage[0].Status != "observed" {
		t.Fatalf("%#v %v", out, err)
	}
	if len(*requests) != 3 || strings.Contains((*requests)[1].Query, "upstreamFlowsConnection") || strings.Contains((*requests)[1].Query, "sheetsConnection") {
		t.Fatal("unrelated relationship fetched")
	}
}

func TestTypedFieldInventoryCompletionIndependentOfOtherRelations(t *testing.T) {
	ds := `"__typename":"PublishedDatasource","id":"ds","luid":"rest","name":"Source"`
	root := `{"data":{"publishedDatasourcesConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{` + ds + `}]}}}`
	fields := anchorJSON(ds + `,"fieldsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"ColumnField","id":"f","name":"Amount","fullyQualifiedName":"[Amount]"}]}`)
	for _, tt := range []struct {
		name   string
		root   string
		fields string
		proven bool
	}{
		{"unrelated later failure", root, fields, true},
		{"root warning", strings.Replace(root, `{"data":`, `{"warnings":[{"code":"USER_VISIBILITY_IS_LIMITED"}],"data":`, 1), fields, false},
		{"field warning", root, strings.Replace(fields, `{"data":`, `{"warnings":[{"code":"INHERITANCE_INCOMPLETE"}],"data":`, 1), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sel, _ := value.SelectLineageTypes([]string{"fields", "views"}, nil, false)
			server, _ := lineageTestServer(t, []string{tt.root, tt.fields, `{"errors":[{"code":"ACCESS_DENIED"}]}`})
			defer server.Close()
			c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
			out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindPublishedDatasource, RESTLUID: "rest", Selection: &sel})
			if err == nil || out.Complete || out.RootFieldsComplete != tt.proven || !slices.Equal(out.MatchIDs, []string{"f"}) {
				t.Fatalf("%+v err %v", out, err)
			}
			field := slices.IndexFunc(out.Nodes, func(n Node) bool { return n.MetadataID == "f" })
			if field < 0 || out.Nodes[field].FullyQualifiedName != "[Amount]" || out.Nodes[field].Kind != "field" {
				t.Fatalf("%+v", out.Nodes)
			}
		})
	}
}
func TestTypedLineageNodeLimitRetainsMatchesAndMarksUnfinished(t *testing.T) {
	sel, _ := value.SelectLineageTypes([]string{"views"}, nil, false)
	responses := []string{testWBRoot}
	for page := 0; page < 5; page++ {
		var nodes []string
		for n := 0; n < 100; n++ {
			nodes = append(nodes, fmt.Sprintf(`{"__typename":"Sheet","id":"s%d","name":"Sheet"}`, page*100+n))
		}
		responses = append(responses, anchorJSON(fmt.Sprintf(`%s,"sheetsConnection":{"totalCount":500,"pageInfo":{"hasNextPage":%t,"endCursor":"c%d"},"nodes":[%s]}`, testWB, page < 4, page, strings.Join(nodes, ","))))
	}
	server, _ := lineageTestServer(t, responses)
	defer server.Close()
	c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
	out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindWorkbook, RESTLUID: "rest", Selection: &sel})
	if err != nil || out.Complete || len(out.Nodes) != MaxLineageNodes || len(out.MatchIDs) != MaxLineageNodes-1 || out.Coverage[0].Status != "incomplete" || out.Coverage[0].Count != MaxLineageNodes-1 {
		t.Fatalf("nodes=%d matches=%d coverage=%+v err=%v", len(out.Nodes), len(out.MatchIDs), out.Coverage, err)
	}
}

func TestTypedLineageRejectsContradictoryContinuationBeforeRetainingPage(t *testing.T) {
	sel, _ := value.SelectLineageTypes([]string{"views"}, nil, false)
	first := anchorJSON(testWB + `,"sheetsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"__typename":"Sheet","id":"s1"}]}`)
	for _, tc := range []struct{ name, cursor, nodes, want string }{
		{"after total", "end", `[{"__typename":"Sheet","id":"s2"}]`, "hasNextPage"},
		{"repeated cursor at total", "next", `[{"__typename":"Sheet","id":"s2"}]`, "continuation did not advance"},
		{"empty page", "end", `[]`, "hasNextPage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := anchorJSON(fmt.Sprintf(`%s,"sheetsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":%q},"nodes":%s}`, testWB, tc.cursor, tc.nodes))
			server, requests := lineageTestServer(t, []string{testWBRoot, first, last})
			defer server.Close()
			c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
			out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindWorkbook, RESTLUID: "rest", Selection: &sel, Direction: DirectionDownstream})
			if err == nil || !strings.Contains(err.Error(), tc.want) || tableau.RequestID(err) != "request-3" || len(*requests) != 3 {
				t.Fatalf("requests=%d, err=%v", len(*requests), err)
			}
			if out.Complete || !slices.Equal(out.MatchIDs, []string{"s1"}) || len(out.Edges) != 1 || !slices.Contains(out.Coverage, value.LineageTypeCoverage{Type: "views", Count: 1, Status: "incomplete"}) {
				t.Fatalf("unexpected retained evidence: %+v", out)
			}
		})
	}
}

func TestTypedLineageRetainsLinksToKnownSheetsAtNodeLimit(t *testing.T) {
	sel, _ := value.SelectLineageTypes([]string{"views", "dashboards"}, nil, false)
	const dashboard = `"__typename":"Dashboard","id":"d1"`
	const sheetCount = MaxLineageNodes - 3
	responses := []string{testWBRoot}
	for start := 0; start < sheetCount; start += LineagePageSize {
		end := min(sheetCount, start+LineagePageSize)
		var sheets []string
		for i := start; i < end; i++ {
			sheets = append(sheets, fmt.Sprintf(`{"__typename":"Sheet","id":"s%d"}`, i))
		}
		fields := testWB
		if start == 0 {
			fields += `,"embeddedDatasourcesConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"dashboardsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{` + dashboard + `}]}`
		}
		responses = append(responses, anchorJSON(fmt.Sprintf(`%s,"sheetsConnection":{"totalCount":%d,"pageInfo":{"hasNextPage":%t,"endCursor":"c%d"},"nodes":[%s]}`, fields, sheetCount, end < sheetCount, end, strings.Join(sheets, ","))))
	}
	// The final page fills the graph and also links a previously seen sheet.
	for _, tc := range []struct{ name, extra string }{
		{"exactly full", ""},
		{"extra new sheet", `{"__typename":"Sheet","id":"extra"},`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := anchorJSON(dashboard + `,"sheetsConnection":{"totalCount":4,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"__typename":"Sheet","id":"last"},` + tc.extra + `{"__typename":"Sheet","id":"s0"}]}`)
			server, requests := lineageTestServer(t, append(responses, last))
			defer server.Close()
			c := NewClient(tableau.NewTransport(server.Client(), "3.29", nil), testSession{token: "session-token", siteLUID: "site"}, server.URL)
			out, err := c.CaptureLineage(t.Context(), CaptureRequest{Kind: KindWorkbook, RESTLUID: "rest", Selection: &sel, Depth: 2, Direction: DirectionDownstream})
			if err != nil || out.Complete || len(out.Nodes) != MaxLineageNodes || len(*requests) != len(responses)+1 || !slices.Contains(out.Warnings, lineageNodeBoundWarning) {
				t.Fatalf("requests=%d nodes=%d warnings=%v err=%v", len(*requests), len(out.Nodes), out.Warnings, err)
			}
			if !slices.Contains(out.Edges, Edge{FromMetadataID: "d1", ToMetadataID: "s0", Relationship: "contains", ProviderRelation: "sheetsConnection"}) {
				t.Error("lost the dashboard's relationship with a known sheet")
			}
		})
	}
}
