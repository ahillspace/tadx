package metadataassets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestNestedDatasourceCoveragePreservesConfirmedRecords(t *testing.T) {
	for _, kind := range []string{"database", "table", "field", "column"} {
		for _, terminal := range []string{"short", "changed-total", "duplicate"} {
			t.Run(kind+"/"+terminal, func(t *testing.T) {
				calls := 0
				client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					var request struct {
						Query     string
						Variables map[string]any
					}
					if e := json.NewDecoder(r.Body).Decode(&request); e != nil {
						t.Error(e)
					}
					if kind == "table" && strings.Contains(request.Query, "items:upstreamDatabasesConnection") {
						fmt.Fprint(w, `{"data":{"parents":{"nodes":[{"luid":"ds-1","items":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}}`)
						return
					}
					calls++
					row := `{"id":"asset-meta","luid":"asset-1","name":"Asset"}`
					if kind == "field" {
						row = `{"id":"field-meta","name":"Sales","fullyQualifiedName":"[Sales]","description":"Meaning","descriptionInherited":[],"upstreamColumnsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}`
					}
					nodes := "[" + row + "]"
					total, info := 2, `{"hasNextPage":true,"endCursor":"next"}`
					if calls == 2 {
						info = `{"hasNextPage":false}`
						switch terminal {
						case "short":
							nodes = "[]"
						case "changed-total":
							total = 1
							nodes = "[]"
						}
					}
					page := fmt.Sprintf(`{"totalCount":%d,"pageInfo":%s,"nodes":%s}`, total, info, nodes)
					if kind == "column" {
						page = `{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"field-meta","name":"Sales","fullyQualifiedName":"[Sales]","description":"Meaning","descriptionInherited":[],"upstreamColumnsConnection":` + page + `}]}`
					}
					fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"id":"ds-meta","luid":"ds-1","name":"Sales","items":%s}]}}}`, page)
				})
				if kind == "database" || kind == "table" {
					out, e := client.DatasourceUpstream(context.Background(), "ds-1")
					if e == nil || out.Complete || len(out.Databases)+len(out.Tables) != 1 || calls != 2 {
						t.Fatalf("%+v calls=%d error=%v", out, calls, e)
					}
				} else {
					out, e := client.DatasourceFieldDescriptions(context.Background(), "ds-1")
					if e == nil || out.Complete || len(out.Fields) != 1 || calls != 2 {
						t.Fatalf("%+v calls=%d error=%v", out, calls, e)
					}
					if kind == "column" && len(out.Fields[0].UpstreamColumns) != 1 {
						t.Fatalf("lost confirmed columns: %+v", out)
					}
				}
			})
		}
	}
}

func TestDatasourceAuditRetainsIndependentInlineIdentities(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "audit-page")
		fmt.Fprint(w, `{"data":{"parents":{"nodes":[{
			"id":"ds-meta","luid":"ds-1","name":"Sales",
			"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{
				"__typename":"CalculatedField","id":"profit","name":"Profit","fullyQualifiedName":"[Profit]",
				"descriptionInherited":[],
				"upstreamColumnsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
				"referencedFields":{"totalCount":5,"pageInfo":{"hasNextPage":false},"nodes":[
					{"id":"conflict","name":"A"},{"id":"conflict","name":"B"},{"name":"Unknown"},
					{"id":"cost","name":"Cost"},{"id":"cost","name":"Cost"}
				]},
				"relatedSheets":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[
					{"id":"sheet","luid":"sheet-1","name":"Overview"}
				]}
			}]}
		}]}}}`)
	})
	out, err := client.DatasourceAuditFields(t.Context(), "ds-1", true)
	if err == nil || out.Complete || out.TableauRequestID != "audit-page" || len(out.Fields) != 1 {
		t.Fatalf("expected partial audit with confirmed field, got %+v, error %v", out, err)
	}
	field := out.Fields[0]
	if len(field.ReferencedFields) != 1 || field.ReferencedFields[0].MetadataID != "cost" ||
		len(field.Sheets) != 1 || field.Sheets[0].LUID != "sheet-1" {
		t.Fatalf("incorrect inline identities: %+v", field)
	}
	if coverage := field.ReferencedFieldsCoverage; coverage == nil || coverage.Omitted == nil || *coverage.Omitted != 4 {
		t.Fatalf("incorrect omitted count: %+v", coverage)
	}
}

func TestDatasourceAuditRejectsPartiallyDecodedGraph(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"parents":{"nodes":[{
			"id":"ds-meta","luid":"ds-1","name":"Sales",
			"items":{"totalCount":"invalid","pageInfo":{"hasNextPage":false},"nodes":[]}
		}]}}}`)
	})
	out, err := client.DatasourceAuditFields(t.Context(), "ds-1", false)
	if err == nil || out.Complete || out.Identity.MetadataID != "" || len(out.Fields) != 0 {
		t.Fatalf("partially decoded graph escaped: %+v, error %v", out, err)
	}
}
