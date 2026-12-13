package metadataassets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func workbookGraphRequest(t *testing.T, r *http.Request) (*ast.Field, map[string]any) {
	t.Helper()
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Fatal(err)
	}
	doc, err := parser.ParseQuery(&ast.Source{Input: request.Query})
	if err != nil {
		t.Fatal(err)
	}
	return doc.Operations[0].SelectionSet[0].(*ast.Field), request.Variables
}

func workbookItemsField(t *testing.T, root *ast.Field) *ast.Field {
	t.Helper()
	for _, selection := range root.SelectionSet {
		field, ok := selection.(*ast.Field)
		if !ok || field.Name != "nodes" {
			continue
		}
		for _, selection := range field.SelectionSet {
			field, ok := selection.(*ast.Field)
			if ok && field.Alias == "items" {
				return field
			}
		}
	}
	t.Fatal("query omits datasource items selection")
	return nil
}

func TestWorkbookDetailFailurePreservesAllObservedEmbeddedIdentities(t *testing.T) {
	calls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		calls++
		if root.Name == "workbooksConnection" {
			fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":3,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First","hasExtracts":true},{"id":"emb-2","name":"Second","hasExtracts":false},{"id":"emb-3","name":"Third","hasUserReference":true}]}}]}}}`)
			return
		}
		if variables["id"] != "emb-1" {
			t.Errorf("unexpected detail selector: %v", variables)
		}
		fmt.Fprint(w, `{"errors":[{"message":"embedded fields unavailable"}]}`)
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err == nil || got.Complete || got.Identity.MetadataID != "wb-meta" || len(got.Datasources) != 3 || calls != 2 {
		t.Fatalf("got %+v, calls %d, error %v", got, calls, err)
	}
	for i, datasource := range got.Datasources {
		if datasource.Identity.MetadataID != fmt.Sprintf("emb-%d", i+1) || datasource.Complete {
			t.Fatalf("confirmed datasource %d: %+v", i, datasource)
		}
	}
	if got.Datasources[1].HasExtracts == nil || *got.Datasources[1].HasExtracts || got.Datasources[2].HasUserReference == nil || !*got.Datasources[2].HasUserReference {
		t.Fatalf("confirmed embedded metadata omitted: %+v", got.Datasources)
	}
}

func TestWorkbookEmbeddedRelationHTTPFailure(t *testing.T) {
	calls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("X-Tableau-Request-Id", "parent-request")
		w.WriteHeader(http.StatusBadRequest)
	})
	var requests int
	var requestID string
	err := c.workbookEmbeddedDetails(t.Context(), "emb-1", &value.MetadataWorkbookDatasource{}, &requests, &requestID, workbookInspection)
	upstream, ok := errors.AsType[*tableau.UpstreamError](err)
	if !ok || upstream.HTTPStatus() != http.StatusBadRequest || upstream.RequestID() != "parent-request" || upstream.Retryable() {
		t.Fatalf("missing upstream failure details: %v", err)
	}
	if calls != 1 || !strings.Contains(err.Error(), "parentPublishedDatasourcesConnection") {
		t.Fatalf("calls %d, error %v", calls, err)
	}
}

func TestWorkbookInventoryPaginationPreservesEmbeddedMetadata(t *testing.T) {
	inventoryCalls := 0
	detailCalls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		if root.Name == "workbooksConnection" {
			inventoryCalls++
			filter := root.Arguments.ForName("filter").Value.Children.ForName("luid")
			items := workbookItemsField(t, root)
			if filter.Kind != ast.Variable || filter.Raw != "luid" || variables["luid"] != "wb-1" || root.Arguments.ForName("first").Value.Raw != "2" || items.Arguments.ForName("first").Value.Raw != "100" || items.Arguments.ForName("after").Value.Raw != "after" {
				t.Errorf("inventory selectors or bounds changed: %+v, %v", root.Arguments, variables)
			}
			if variables["after"] == nil {
				fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","description":"Purpose","tagsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"Workbook tag"}]},"items":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next-source"},"nodes":[{"id":"emb-1","name":"First","hasExtracts":true,"hasUserReference":false,"containsUnsupportedCustomSql":true,"extractLastUpdateTime":"2026-01-01T01:00:00Z","extractLastRefreshTime":"2026-01-01T02:00:00Z","extractLastIncrementalUpdateTime":"2026-01-01T03:00:00Z"}]}}]}}}`)
				return
			}
			if variables["after"] != "next-source" {
				t.Errorf("inventory cursor changed: %v", variables)
			}
			fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","description":"Purpose","items":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-2","name":"Second","hasExtracts":false}]}}]}}}`)
			return
		}
		detailCalls++
		filter := root.Arguments.ForName("filter").Value.Children.ForName("idWithin")
		items := workbookItemsField(t, root)
		if root.Name != "embeddedDatasourcesConnection" || filter == nil || filter.Kind != ast.ListValue || len(filter.Children) != 1 || filter.Children[0].Value.Kind != ast.Variable || filter.Children[0].Value.Raw != "id" || (variables["id"] != "emb-1" && variables["id"] != "emb-2") || variables["after"] != nil || items.Arguments.ForName("first").Value.Raw != "100" {
			t.Errorf("detail selectors or bounds changed: %+v, %v", root.Arguments, variables)
		}
		fmt.Fprintf(w, `{"data":{"embedded":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":%q,"name":"Local","items":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}}`, variables["id"])
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err != nil || !got.Complete || inventoryCalls != 2 || detailCalls != 12 || len(got.Datasources) != 2 || len(got.Tags) != 1 || got.Tags[0] != "Workbook tag" || !got.TagsObserved {
		t.Fatalf("got %+v, inventory %d, details %d, error %v", got, inventoryCalls, detailCalls, err)
	}
	first := got.Datasources[0]
	if !first.Complete || first.HasExtracts == nil || !*first.HasExtracts || first.HasUserReference == nil || *first.HasUserReference || first.ContainsUnsupportedCustomSQL == nil || !*first.ContainsUnsupportedCustomSQL || first.ExtractLastUpdateTime != "2026-01-01T01:00:00Z" || first.ExtractLastRefreshTime != "2026-01-01T02:00:00Z" || first.ExtractLastIncrementalUpdateTime != "2026-01-01T03:00:00Z" {
		t.Fatalf("embedded metadata omitted: %+v", first)
	}
}

func TestWorkbookFieldFailurePreservesObservedPublishedGroups(t *testing.T) {
	calls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		calls++
		if root.Name == "workbooksConnection" {
			fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First"}]}}]}}}`)
			return
		}
		if root.Name != "embeddedDatasourcesConnection" || variables["id"] != "emb-1" {
			t.Errorf("unexpected detail request: %s, %v", root.Name, variables)
		}
		if workbookItemsField(t, root).Name == "parentPublishedDatasourcesConnection" {
			fmt.Fprint(w, `{"data":{"embedded":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First","items":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"parent-1","luid":"ds-1","name":"Published 1"},{"id":"parent-2","luid":"ds-2","name":"Published 2"}]}}]}}}`)
			return
		}
		fmt.Fprint(w, `{"errors":[{"message":"embedded fields unavailable"}]}`)
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err == nil || got.Complete || len(got.Datasources) != 3 || len(got.Datasources[0].Parents) != 2 || calls != 3 {
		t.Fatalf("got %+v, calls %d, error %v", got, calls, err)
	}
	if !strings.Contains(err.Error(), "fieldsConnection") {
		t.Fatalf("missing failed field relation: %v", err)
	}
	for i, datasource := range got.Datasources[1:] {
		if datasource.Kind != "published" || datasource.Identity.MetadataID != fmt.Sprintf("parent-%d", i+1) || datasource.Identity.LUID != fmt.Sprintf("ds-%d", i+1) || datasource.Complete || len(datasource.Fields) != 0 {
			t.Fatalf("confirmed published datasource %d: %+v", i, datasource)
		}
	}
}

func TestWorkbookInventoryBeyondFirstHundredSurvivesDetailFailure(t *testing.T) {
	inventoryCalls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		if root.Name != "workbooksConnection" {
			fmt.Fprint(w, `{"errors":[{"message":"detail unavailable"}]}`)
			return
		}
		inventoryCalls++
		nodes := []graphNode{}
		if variables["after"] == nil {
			for i := range 100 {
				nodes = append(nodes, graphNode{ID: fmt.Sprintf("emb-%03d", i), Name: fmt.Sprintf("Local %d", i)})
			}
		} else {
			if variables["after"] != "next-hundred" {
				t.Errorf("inventory cursor: %v", variables)
			}
			nodes = append(nodes, graphNode{ID: "emb-100", Name: "Local 100"})
		}
		items := &graphPage{Nodes: nodes, Total: new(101), Info: &graphInfo{More: new(variables["after"] == nil), Cursor: new("next-hundred")}}
		workbooks := graphPage{Nodes: []graphNode{{ID: "wb-meta", LUID: "wb-1", Name: "Book", Items: items}}, Total: new(1), Info: &graphInfo{More: new(false)}}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"workbooks": workbooks}}); err != nil {
			t.Error(err)
		}
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err == nil || got.Complete || inventoryCalls != 2 || len(got.Datasources) != 101 || got.Datasources[100].Identity.MetadataID != "emb-100" {
		t.Fatalf("observed %d sources, inventory %d, complete %v, error %v", len(got.Datasources), inventoryCalls, got.Complete, err)
	}
	for _, datasource := range got.Datasources {
		if datasource.Complete {
			t.Fatalf("detail coverage invented: %+v", datasource)
		}
	}
}

func TestWorkbookCancellationStopsPublishedEnrichment(t *testing.T) {
	c := fixtureClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected request after cancellation")
	})
	out := value.MetadataWorkbookDatasources{Datasources: []value.MetadataWorkbookDatasource{
		{Parents: []value.MetadataIdentity{
			{MetadataID: "parent-1", LUID: "ds-1", Name: "First"},
			{MetadataID: "parent-2", LUID: "ds-2", Name: "Second"},
		}},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	requests := 0
	err := c.workbookPublishedDetails(ctx, &out, &requests, workbookInspection)
	if !errors.Is(err, context.Canceled) || requests != 1 || len(out.Datasources) != 3 || len(out.Datasources[2].Warnings) != 0 {
		t.Fatalf("requests=%d, datasources=%+v, err=%v", requests, out.Datasources, err)
	}
}

func TestWorkbookRequestWidePublishedFailurePreservesUnqueriedGroups(t *testing.T) {
	publishedCalls := 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		switch root.Name {
		case "workbooksConnection":
			fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First"}]}}]}}}`)
		case "publishedDatasourcesConnection":
			publishedCalls++
			if variables["parent"] != "ds-1" {
				t.Errorf("request-wide failure did not stop published enrichment: %v", variables)
			}
			http.Error(w, "access denied", http.StatusForbidden)
		case "embeddedDatasourcesConnection":
			items := `{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}`
			if workbookItemsField(t, root).Name == "parentPublishedDatasourcesConnection" {
				items = `{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"parent-1","luid":"ds-1","name":"Published 1"},{"id":"parent-2","luid":"ds-2","name":"Published 2"}]}`
			}
			fmt.Fprintf(w, `{"data":{"embedded":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First","items":%s}]}}}`, items)
		default:
			t.Errorf("unexpected root connection: %s", root.Name)
		}
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err == nil || got.Complete || len(got.Datasources) != 3 || !got.Datasources[0].Complete || got.Datasources[1].Complete || got.Datasources[2].Complete || got.Datasources[2].Identity.MetadataID != "parent-2" || publishedCalls != 1 {
		t.Fatalf("got %+v, published calls %d, error %v", got, publishedCalls, err)
	}
}

func TestWorkbookRejectsPublishedEnrichmentUnderChangedIdentity(t *testing.T) {
	for _, changed := range []string{"metadata-id", "name", "luid"} {
		t.Run(changed, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				root, _ := workbookGraphRequest(t, r)
				switch root.Name {
				case "workbooksConnection":
					fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First"}]}}]}}}`)
				case "embeddedDatasourcesConnection":
					items := `{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}`
					if workbookItemsField(t, root).Name == "parentPublishedDatasourcesConnection" {
						items = `{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"parent-1","luid":"ds-1","name":"Published"}]}`
					}
					fmt.Fprintf(w, `{"data":{"embedded":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First","items":%s}]}}}`, items)
				case "publishedDatasourcesConnection":
					id, name, luid := "parent-1", "Published", "ds-1"
					switch changed {
					case "metadata-id":
						id = "foreign-parent"
					case "name":
						name = "Foreign name"
					case "luid":
						luid = "foreign-luid"
					}
					fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"id":%q,"luid":%q,"name":%q,"description":"Foreign purpose","tagsConnection":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"Foreign tag"}]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"foreign-field","name":"Foreign field","fullyQualifiedName":"[Foreign field]","description":"Foreign field purpose","descriptionInherited":[],"relatedSheets":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"upstreamColumnsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}]}}}`, id, luid, name)
				default:
					t.Errorf("unexpected root: %s", root.Name)
				}
			})
			got, err := c.WorkbookDatasources(t.Context(), "wb-1")
			if err == nil || got.Complete || len(got.Datasources) != 2 {
				t.Fatalf("got %+v, error %v", got, err)
			}
			published := got.Datasources[1]
			if published.Identity.MetadataID != "parent-1" || published.Identity.LUID != "ds-1" || published.Identity.Name != "Published" || published.Complete || len(published.Fields) != 0 || published.Description != nil || len(published.Tags) != 0 || published.TagsObserved {
				t.Fatalf("mismatched enrichment attached to confirmed identity: %+v", published)
			}
		})
	}
}

func TestWorkbookEmbeddedAndPublishedAggregateColumnBounds(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		for _, tc := range []struct {
			fieldCount int
			incomplete bool
		}{{100, false}, {101, false}, {101, true}} {
			fieldCount := tc.fieldCount
			t.Run(fmt.Sprintf("embedded=%t/fields=%d/incomplete=%t", embedded, fieldCount, tc.incomplete), func(t *testing.T) {
				columns := make([]map[string]any, 100)
				for i := range columns {
					columns[i] = map[string]any{"id": fmt.Sprintf("column-%03d", i), "name": fmt.Sprintf("Column %d", i)}
				}
				c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					root, variables := workbookGraphRequest(t, r)
					if root.Name == "workbooksConnection" {
						fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First"}]}}]}}}`)
						return
					}
					nodes := []map[string]any{}
					total := 0
					more := false
					if workbookItemsField(t, root).Name == "fieldsConnection" {
						total = fieldCount
						start, count := 0, min(fieldCount, 100)
						if variables["after"] != nil {
							if variables["after"] != "next-field" {
								t.Errorf("field cursor: %v", variables)
							}
							start, count = 100, fieldCount-100
							if tc.incomplete {
								w.Header().Set("X-Tableau-Request-Id", "overflow-inline")
								delete(columns[1], "name")
							}
						}
						more = start+count < fieldCount
						for i := range count {
							nodes = append(nodes, map[string]any{
								"id": fmt.Sprintf("field-%03d", start+i), "name": fmt.Sprintf("Field %d", start+i), "fullyQualifiedName": fmt.Sprintf("[Field %d]", start+i),
								"descriptionInherited":      []any{},
								"relatedSheets":             map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
								"upstreamColumnsConnection": map[string]any{"totalCount": 100, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": columns},
							})
						}
					}
					parent := map[string]any{"id": "parent-1", "luid": "ds-1", "name": "Published", "items": map[string]any{"totalCount": total, "pageInfo": map[string]any{"hasNextPage": more, "endCursor": "next-field"}, "nodes": nodes}}
					container := "parents"
					if embedded {
						container, parent["id"], parent["name"] = "embedded", "emb-1", "First"
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{container: map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{parent}}}}); err != nil {
						t.Error(err)
					}
				})
				var fields []value.FieldDescription
				var complete bool
				var err error
				if embedded {
					got, readErr := c.WorkbookFieldDescriptions(t.Context(), "wb-1")
					err, complete = readErr, got.Complete
					if len(got.Datasources) != 1 {
						t.Fatalf("embedded identities: %+v", got)
					}
					fields = got.Datasources[0].Fields
					if got.Datasources[0].Complete != complete {
						t.Fatalf("embedded coverage differs from workbook: %+v", got)
					}
				} else {
					got, readErr := c.DatasourceFieldDescriptions(t.Context(), "ds-1")
					err, complete, fields = readErr, got.Complete, got.Fields
				}
				observedColumns := 0
				for _, field := range fields {
					observedColumns += len(field.UpstreamColumns)
				}
				if fieldCount == 100 {
					if err != nil || !complete || len(fields) != 100 || observedColumns != 10000 {
						t.Fatalf("boundary fields %d, columns %d, complete %v, error %v", len(fields), observedColumns, complete, err)
					}
					return
				}
				if tc.incomplete {
					if pe, ok := errors.AsType[*tableau.ProtocolError](err); !ok || pe.RequestID() != "overflow-inline" || complete || observedColumns != 10000 || len(fields) != 100 {
						t.Fatalf("overflow fields %d, columns %d, complete %v, error %v", len(fields), observedColumns, complete, err)
					}
					return
				}
				if _, ok := errors.AsType[*ConstraintError](err); !ok || complete || observedColumns != 10000 || len(fields) != 100 {
					t.Fatalf("overflow fields %d, columns %d, complete %v, error %v", len(fields), observedColumns, complete, err)
				}
			})
		}
	}
}

func TestPublishedFieldPaginationRejectsChangedParentIdentity(t *testing.T) {
	for _, workbook := range []bool{false, true} {
		for _, changed := range []string{"metadata-id", "name"} {
			t.Run(fmt.Sprintf("workbook=%t/%s", workbook, changed), func(t *testing.T) {
				fieldCalls := 0
				c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					root, variables := workbookGraphRequest(t, r)
					switch root.Name {
					case "workbooksConnection":
						fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First"}]}}]}}}`)
					case "embeddedDatasourcesConnection":
						items := `{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}`
						if workbookItemsField(t, root).Name == "parentPublishedDatasourcesConnection" {
							items = `{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"parent-1","luid":"ds-1","name":"Published"}]}`
						}
						fmt.Fprintf(w, `{"data":{"embedded":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"First","items":%s}]}}}`, items)
					case "publishedDatasourcesConnection":
						if workbookItemsField(t, root).Name != "fieldsConnection" {
							fmt.Fprint(w, `{"data":{"parents":{"nodes":[{"id":"parent-1","luid":"ds-1","name":"Published","items":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}}`)
							return
						}
						fieldCalls++
						id, name, fieldID := "parent-1", "Published", "first-field"
						more := variables["after"] == nil
						if !more {
							if variables["after"] != "next-field" || variables["parent"] != "ds-1" {
								t.Errorf("published pagination selectors: %v", variables)
							}
							fieldID = "foreign-field"
							if changed == "metadata-id" {
								id = "foreign-parent"
							} else {
								name = "Foreign name"
							}
						}
						fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"id":%q,"luid":"ds-1","name":%q,"description":"Original purpose","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":2,"pageInfo":{"hasNextPage":%t,"endCursor":"next-field"},"nodes":[{"id":%q,"name":%q,"fullyQualifiedName":"[Field]","descriptionInherited":[],"relatedSheets":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"upstreamColumnsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}]}}}`, id, name, more, fieldID, fieldID)
					default:
						t.Errorf("unexpected root: %s", root.Name)
					}
				})
				var fields []value.FieldDescription
				var complete bool
				var err error
				if workbook {
					got, readErr := c.WorkbookDatasources(t.Context(), "wb-1")
					err, complete = readErr, got.Complete
					if len(got.Datasources) != 2 || got.Datasources[1].Identity.MetadataID != "parent-1" || got.Datasources[1].Identity.Name != "Published" || got.Datasources[1].Complete {
						t.Fatalf("published group: %+v, error %v", got, err)
					}
					fields = got.Datasources[1].Fields
				} else {
					got, readErr := c.DatasourceFieldDescriptions(t.Context(), "ds-1")
					err, complete, fields = readErr, got.Complete, got.Fields
					if got.Identity.MetadataID != "parent-1" || got.Identity.Name != "Published" || got.Description == nil || *got.Description != "Original purpose" {
						t.Fatalf("published identity: %+v, error %v", got, err)
					}
				}
				if err == nil || complete || fieldCalls != 2 || len(fields) != 1 || fields[0].MetadataID != "first-field" {
					t.Fatalf("fields %+v, calls %d, complete %v, error %v", fields, fieldCalls, complete, err)
				}
			})
		}
	}
}

func TestFieldColumnSingletonFilterKeepsExactIdentityGuards(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		for _, wrongField := range []bool{false, true} {
			t.Run(fmt.Sprintf("embedded=%t/wrong-field=%t", embedded, wrongField), func(t *testing.T) {
				parentID := "ds-1"
				if embedded {
					parentID = "embedded-meta"
				}
				c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					root, variables := workbookGraphRequest(t, r)
					filter := workbookItemsField(t, root).Arguments.ForName("filter").Value.Children.ForName("idWithin")
					if filter == nil || filter.Kind != ast.ListValue || len(filter.Children) != 1 || filter.Children[0].Value.Kind != ast.Variable || filter.Children[0].Value.Raw != "field" || variables["field"] != "field-meta" || variables["parent"] != parentID || variables["after"] != "next" {
						t.Errorf("field filter or variables: %+v, %v", filter, variables)
					}
					parentFilter := root.Arguments.ForName("filter").Value.Children
					if embedded {
						selected := parentFilter.ForName("idWithin")
						if selected == nil || selected.Kind != ast.ListValue || len(selected.Children) != 1 || selected.Children[0].Value.Kind != ast.Variable || selected.Children[0].Value.Raw != "parent" {
							t.Errorf("embedded parent filter: %+v", parentFilter)
						}
					} else if selected := parentFilter.ForName("luid"); selected == nil || selected.Kind != ast.Variable || selected.Raw != "parent" {
						t.Errorf("published parent LUID filter: %+v", parentFilter)
					}
					fieldID := "field-meta"
					if wrongField {
						fieldID = "foreign-field"
					}
					container, selector := "parents", "luid"
					if embedded {
						container, selector = "embedded", "id"
					}
					fmt.Fprintf(w, `{"data":{%q:{"nodes":[{%q:%q,"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":%q,"upstreamColumnsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"second","name":"Second"}]}}]}}]}}}`, container, selector, parentID, fieldID)
				})
				initial := &graphPage{Nodes: []graphNode{{ID: "first", Name: "First"}}, Total: new(2), Info: &graphInfo{More: new(true), Cursor: new("next")}}
				requests := 0
				rows, err := c.fieldColumns(t.Context(), parentID, "field-meta", initial, &requests, embedded, nil)
				if wrongField {
					if err == nil || requests != 1 || len(rows) != 1 || rows[0].ID != "first" {
						t.Fatalf("wrong field accepted: rows %+v, requests %d, error %v", rows, requests, err)
					}
					return
				}
				if err != nil || requests != 1 || len(rows) != 2 || rows[0].ID != "first" || rows[1].ID != "second" {
					t.Fatalf("rows %+v, requests %d, error %v", rows, requests, err)
				}
			})
		}
	}
}

func TestFieldColumnFailurePreservesCurrentPageEvidence(t *testing.T) {
	for _, tc := range []struct {
		embedded, inlineFailure bool
		wantContinuations       int
	}{
		{false, false, 1}, {true, false, 1},
		{false, true, 0}, {true, true, 0},
	} {
		t.Run(fmt.Sprintf("embedded=%t/inlineFailure=%t", tc.embedded, tc.inlineFailure), func(t *testing.T) {
			continuations := 0
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				root, variables := workbookGraphRequest(t, r)
				if variables["field"] != nil {
					continuations++
					if variables["field"] != "field-a" || variables["after"] != "next" {
						t.Errorf("unexpected continuation: %v", variables)
					}
					fmt.Fprint(w, `{"errors":[{"message":"nested continuation unavailable"}]}`)
					return
				}
				if root.Name == "workbooksConnection" {
					fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},"items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"Local"}]}}]}}}`)
					return
				}
				page := func(nodes []map[string]any, more bool) map[string]any {
					return map[string]any{"totalCount": len(nodes) + map[bool]int{true: 1}[more], "pageInfo": map[string]any{"hasNextPage": more, "endCursor": "next"}, "nodes": nodes}
				}
				fields := []map[string]any{}
				if workbookItemsField(t, root).Name == "fieldsConnection" {
					for _, suffix := range []string{"a", "b"} {
						columns := []map[string]any{{"id": "column-" + suffix, "name": "Column " + suffix}}
						if tc.inlineFailure && suffix == "b" {
							w.Header().Set("X-Tableau-Request-Id", "bad-inline")
							columns = append(columns, map[string]any{"id": "unnamed"}, map[string]any{"id": "later", "name": "Later"})
						}
						fields = append(fields, map[string]any{
							"__typename": "CalculatedField", "id": "field-" + suffix, "name": "Field " + suffix, "fullyQualifiedName": "[Field " + suffix + "]", "description": "Meaning " + suffix, "descriptionInherited": []any{},
							"upstreamColumnsConnection": page(columns, suffix == "a"),
						})
					}
				}
				parent := map[string]any{"id": "published-meta", "luid": "ds-1", "name": "Published", "items": page(fields, false)}
				container := "parents"
				if tc.embedded {
					container, parent["id"], parent["name"] = "embedded", "emb-1", "Local"
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{container: map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{parent}}}}); err != nil {
					t.Error(err)
				}
			})
			var fields []value.FieldDescription
			var complete bool
			var err error
			if tc.embedded {
				got, readErr := c.WorkbookFieldDescriptions(t.Context(), "wb-1")
				fields, complete, err = got.Datasources[0].Fields, got.Complete, readErr
			} else {
				got, readErr := c.DatasourceFieldDescriptions(t.Context(), "ds-1")
				fields, complete, err = got.Fields, got.Complete, readErr
			}
			if tc.inlineFailure {
				if pe, ok := errors.AsType[*tableau.ProtocolError](err); !ok || pe.RequestID() != "bad-inline" {
					t.Fatalf("expected failing inline request ID, got %v", err)
				}
			}
			if err == nil || complete || continuations != tc.wantContinuations || len(fields) != 2 {
				t.Fatalf("fields %+v, complete %v, continuations %d, error %v", fields, complete, continuations, err)
			}
			for i, suffix := range []string{"a", "b"} {
				field := fields[i]
				if field.MetadataID != "field-"+suffix || field.Description == nil || *field.Description != "Meaning "+suffix || len(field.UpstreamColumns) != 1 || field.UpstreamColumns[0].MetadataID != "column-"+suffix {
					t.Fatalf("confirmed inline evidence lost: %+v", field)
				}
			}
		})
	}
}

func TestWorkbookInspectCountsFieldIdentitiesAndReadsDatasourceRelationships(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		root, variables := workbookGraphRequest(t, r)
		if root.Name == "workbooksConnection" {
			fmt.Fprint(w, `{"data":{"workbooks":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"wb-meta","luid":"wb-1","name":"Book","items":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"emb-1","name":"Local"}]}}]}}}`)
			return
		}
		items := workbookItemsField(t, root)
		nodes := []graphNode{{ID: "rel", Name: "Related"}}
		more := false
		total := 1
		switch items.Name {
		case "parentPublishedDatasourcesConnection":
			nodes = []graphNode{{ID: "pub", Name: "Published", LUID: "ds-1"}}
		case "fieldsConnection":
			for _, selection := range items.SelectionSet {
				if field, ok := selection.(*ast.Field); ok && field.Name == "nodes" {
					for _, child := range field.SelectionSet {
						f, ok := child.(*ast.Field)
						if !ok || (f.Name != "id" && f.Name != "name" && f.Name != "fullyQualifiedName") {
							t.Errorf("unexpected field detail in %s", root.Name)
							fmt.Fprint(w, `{"errors":[{"message":"field provenance unavailable"}]}`)
							return
						}
					}
				}
			}
			nodes = []graphNode{{ID: "a", Name: "A", FullyQualifiedName: "[A]"}}
			total = 2
			more = variables["after"] == nil
			if !more {
				if variables["after"] != "next" {
					t.Errorf("field cursor: %v", variables)
				}
				nodes = append(nodes, graphNode{ID: "b", Name: "B", FullyQualifiedName: "[B]"})
			}
		}
		page := &graphPage{Nodes: nodes, Total: &total, Info: &graphInfo{More: &more, Cursor: new("next")}}
		container := "embedded"
		parent := graphNode{ID: "emb-1", Name: "Local", Items: page}
		if root.Name == "publishedDatasourcesConnection" {
			container = "parents"
			tags := &graphTags{Total: new(1), Info: &graphInfo{More: new(false)}}
			tags.Nodes = append(tags.Nodes, struct {
				Name string `json:"name"`
			}{"Tag"})
			parent = graphNode{ID: "pub", LUID: "ds-1", Name: "Published", Items: page, Description: new("Meaning"), Tags: tags}
		}
		result := graphPage{Nodes: []graphNode{parent}, Total: new(1), Info: &graphInfo{More: new(false)}}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{container: result}}); err != nil {
			t.Error(err)
		}
	})
	got, err := c.WorkbookDatasources(t.Context(), "wb-1")
	if err != nil || !got.Complete || len(got.Datasources) != 2 {
		t.Fatalf("got %+v, error %v", got, err)
	}
	for _, ds := range got.Datasources {
		if !ds.Complete || len(ds.Fields) != 2 || ds.Fields[0].MetadataID != "a" || ds.Fields[1].MetadataID != "b" || len(ds.Tables) != 1 || len(ds.Databases) != 1 {
			t.Fatalf("incomplete datasource: %+v", ds)
		}
	}
	local, published := got.Datasources[0], got.Datasources[1]
	if len(local.Flows) != 1 || len(local.Sheets) != 1 || published.Description == nil || *published.Description != "Meaning" || !published.TagsObserved || len(published.Tags) != 1 || published.Tags[0] != "Tag" {
		t.Fatalf("missing datasource details: %+v", got.Datasources)
	}
}

func TestWorkbookTagsPreservesCompletedParentsAtRequestLimit(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, variables := workbookGraphRequest(t, r)
		if variables["parent"] != "ds-1" {
			t.Errorf("request beyond remaining budget: %v", variables)
		}
		fmt.Fprint(w, `{"data":{"parents":{"nodes":[{"id":"parent-1","luid":"ds-1","name":"First","tagsConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}}`)
	})
	out := value.MetadataWorkbookDatasources{Datasources: []value.MetadataWorkbookDatasource{
		{Parents: []value.MetadataIdentity{
			{MetadataID: "parent-1", LUID: "ds-1", Name: "First"},
			{MetadataID: "parent-2", LUID: "ds-2", Name: "Second"},
		}},
	}}
	requests := 399
	err := c.workbookPublishedDetails(t.Context(), &out, &requests, workbookTags)
	if _, ok := errors.AsType[*ConstraintError](err); !ok || requests != 400 || out.Complete || len(out.Datasources) != 3 || !out.Datasources[1].Complete || out.Datasources[2].TagsObserved {
		t.Fatalf("requests=%d, datasources=%+v, err=%v", requests, out.Datasources, err)
	}
}

func TestDatasourceRejectsInvalidInlineColumnPages(t *testing.T) {
	for name, page := range map[string]string{
		"conflict":  `{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"a","name":"A"},{"id":"a","name":"B"}]}`,
		"short":     `{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"a","name":"A"}]}`,
		"duplicate": `{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"a","name":"A"},{"id":"a","name":"A"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Tableau-Request-Id", "bad-page")
				fmt.Fprintf(w, `{"data":{"parents":{"nodes":[{"id":"ds-meta","luid":"ds-1","name":"Sales","items":{
                    "totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"field-meta","name":"Sales","fullyQualifiedName":"[Sales]","upstreamColumnsConnection":%s}]
                }}]}}}`, page)
			})
			got, err := c.DatasourceFieldDescriptions(t.Context(), "ds-1")
			if pe, ok := errors.AsType[*tableau.ProtocolError](err); !ok || pe.RequestID() != "bad-page" || got.Complete || len(got.Fields) != 0 {
				t.Fatalf("got %+v, error %v", got, err)
			}
		})
	}
}
