package fieldcatalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/tableau/fieldcatalog"
)

// errTestSessionRenewal keeps a fixed-token test session from signing in again.
var errTestSessionRenewal = errors.New("test session cannot sign in again")

type session struct{}

func (session) Authorize(request *http.Request)          { request.Header.Set("X-Tableau-Auth", "token") }
func (session) Renew(context.Context, http.Header) error { return errTestSessionRenewal }
func (session) SiteLUID() string                         { return "site-1" }
func (session) UserLUID() string                         { return "user-1" }
func (session) String() string                           { return "[redacted session]" }

func TestClientUsesVDSReadMetadataAndPreservesRawFieldIdentity(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/api/v1/vizql-data-service/read-metadata" {
			t.Fatalf("request = %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("X-Tableau-Auth") != "token" || request.Header.Get("X-Tableau-Site-Id") != "site-1" {
			t.Fatalf("auth headers = %#v", request.Header)
		}
		var body struct {
			Datasource struct {
				LUID string `json:"datasourceLuid"`
			} `json:"datasource"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.Datasource.LUID != "ds-1" {
			t.Fatalf("body = %#v, err = %v", body, err)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("X-Tableau-Request-Id", "schema-request")
		_, _ = writer.Write([]byte(`{"data":[{"fieldName":"Calculation_123","fieldCaption":"Revenue","dataType":"REAL","fieldRole":"MEASURE","defaultAggregation":"AGG","columnClass":"CALCULATION","logicalTableId":"Orders_A1B2C3D4"},{"fieldName":"Calculation_456","fieldCaption":"Flat Fee","dataType":"INTEGER","fieldRole":"MEASURE","defaultAggregation":"SUM","columnClass":"CALCULATION","logicalTableId":"Orders_A1B2C3D4"},{"fieldName":"Order Date","fieldCaption":"Order Date","dataType":"DATE","fieldRole":"DIMENSION","logicalTableId":"Orders_A1B2C3D4"},{"fieldName":"Rank","fieldCaption":"Rank","dataType":"INTEGER","fieldRole":"MEASURE","columnClass":"TABLE_CALCULATION"}]}`))
	}))
	defer server.Close()
	client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	got, err := client.Read(context.Background(), "ds-1", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	if got.RequestID != "schema-request" || got.DatasourceLUID != "ds-1" || got.DatasourceName != "Sales" || len(got.Tables) != 1 || len(got.Fields) != 4 {
		t.Fatalf("schema = %#v", got)
	}
	foundAggregate, foundRowLevel, foundDate, foundExcluded := false, false, false, false
	for _, field := range got.Fields {
		foundAggregate = foundAggregate || field.ID == "Calculation_123" && field.Name == "Calculation_123" && field.Caption == "Revenue" && field.Label == "Revenue" && field.DefaultAggregation == "AGG" && field.RequiresUserAggregation
		foundRowLevel = foundRowLevel || field.ID == "Calculation_456" && field.Caption == "Flat Fee" && field.DefaultAggregation == "SUM" && !field.RequiresUserAggregation
		foundDate = foundDate || field.ID == "Order Date" && field.Role == "date" && field.TimeType == "DATE"
		foundExcluded = foundExcluded || field.ID == "Rank" && field.Excluded && field.ExclusionReason == "table_calc"
	}
	if !foundAggregate || !foundRowLevel || !foundDate || !foundExcluded {
		t.Fatalf("fields = %#v", got.Fields)
	}
}

func TestClientFallsBackToDescribeDatasource(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/api/v1/vizql-data-service/read-metadata" {
			writer.WriteHeader(http.StatusNotFound)
			_, _ = writer.Write([]byte(`{"error":{"code":"404","summary":"Unavailable"}}`))
			return
		}
		if request.URL.Path != "/api/v1/vizql-data-service/describe-datasource" {
			t.Fatalf("path = %q", request.URL.Path)
		}
		_, _ = writer.Write([]byte(`{"datasourceModel":{"logicalTables":[{"logicalTableId":"orders","caption":"Orders"}]},"fieldGroups":[{"logicalTableId":"orders","fields":[{"name":"sales_raw (physical)","caption":"Sales (Orders)","dataType":"REAL","role":"MEASURE","defaultAggregation":"SUM"}]}]}`))
	}))
	defer server.Close()
	client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	got, err := client.Read(context.Background(), "ds-1", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(got.Fields) != 1 || got.Fields[0].ID != "sales_raw (physical)" || got.Fields[0].Name != "sales_raw (physical)" || got.Fields[0].Caption != "Sales (Orders)" || got.Fields[0].Label != "Sales (Orders)" || got.Fields[0].Table != "Orders" {
		t.Fatalf("requests=%d schema=%#v", requests, got)
	}
}

func TestClientFallsBackToMetadataGraphQLAndPreservesCalculatedFieldID(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/api/v1/vizql-data-service/read-metadata", "/api/v1/vizql-data-service/describe-datasource":
			writer.WriteHeader(http.StatusNotFound)
			_, _ = writer.Write([]byte(`{"error":{"code":"404","summary":"Unavailable"}}`))
		case "/api/metadata/graphql":
			writer.Header().Set("X-Tableau-Request-Id", "metadata-request")
			_, _ = writer.Write([]byte(`{"data":{"publishedDatasources":[{"luid":"ds-1","name":"Sales","fieldsConnection":{"totalCount":2,"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"__typename":"CalculatedField","id":"meta-1","name":"Revenue Ratio","fullyQualifiedName":"[Calculation_42]","role":"MEASURE","dataType":"REAL","aggregation":"AGG","formula":"SUM([Sales]) / SUM([Target])","isHidden":false},{"__typename":"ColumnField","id":"meta-2","name":"Order Date","fullyQualifiedName":"[Order Date]","role":"DIMENSION","dataType":"DATE","aggregation":"YEAR","isHidden":false}]}}]}}`))
		default:
			t.Fatalf("path = %q", request.URL.Path)
		}
	}))
	defer server.Close()
	client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	got, err := client.Read(context.Background(), "ds-1", "fallback")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 3 || got.RequestID != "metadata-request" || got.DatasourceName != "Sales" || len(got.Fields) != 2 {
		t.Fatalf("requests=%d schema=%#v", requests, got)
	}
	foundCalc := false
	for _, field := range got.Fields {
		foundCalc = foundCalc || field.ID == "Calculation_42" && field.Name == "Calculation_42" && field.Caption == "Revenue Ratio" && field.Label == "Revenue Ratio" && field.RequiresUserAggregation && field.Provenance == "metadata_graphql"
	}
	if !foundCalc {
		t.Fatalf("fields = %#v", got.Fields)
	}
}

func TestVDSHiddenDependencyFactsPreserveSemanticsBeforeDisplayHiding(t *testing.T) {
	for _, describe := range []bool{false, true} {
		for _, tc := range []struct {
			name, columnClass, aggregation, exclusion string
			internal, userAggregation                 bool
		}{
			{name: "hidden measure", columnClass: "COLUMN", aggregation: "SUM"},
			{name: "hidden aggregate", columnClass: "CALCULATION", aggregation: "AGG", userAggregation: true},
			{name: "hidden table calculation", columnClass: "TABLE_CALCULATION", aggregation: "SUM", exclusion: "table_calc"},
			{name: "internal field", columnClass: "COLUMN", aggregation: "SUM", internal: true, exclusion: "internal"},
		} {
			t.Run(fmt.Sprintf("describe=%t/%s", describe, tc.name), func(t *testing.T) {
				requests := 0
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests++
					w.Header().Set("Content-Type", "application/json")
					if describe && r.URL.Path == "/api/v1/vizql-data-service/read-metadata" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if !describe && r.URL.Path == "/api/v1/vizql-data-service/read-metadata" {
						_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"fieldName": "Calculation_1", "fieldCaption": "Hidden Source", "dataType": "REAL", "fieldRole": "MEASURE", "columnClass": tc.columnClass, "defaultAggregation": tc.aggregation, "isHidden": true, "isInternal": tc.internal}}})
						return
					}
					if describe && r.URL.Path == "/api/v1/vizql-data-service/describe-datasource" {
						_ = json.NewEncoder(w).Encode(map[string]any{"fieldGroups": []any{map[string]any{"fields": []any{map[string]any{"name": "Calculation_1", "caption": "Hidden Source", "dataType": "REAL", "role": "MEASURE", "columnClass": tc.columnClass, "defaultAggregation": tc.aggregation, "isHidden": true, "isInternal": tc.internal}}}}})
						return
					}
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}))
				defer server.Close()
				client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
				got, err := client.Read(t.Context(), "ds-1", "Published")
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Fields) != 1 || !got.Fields[0].Excluded {
					t.Fatalf("published display contract changed: %+v", got.Fields)
				}
				if len(got.DependencyFields) != 1 {
					t.Fatalf("hidden dependency fact missing: %+v", got.DependencyFields)
				}
				dependency := got.DependencyFields[0]
				if dependency.ExclusionReason != tc.exclusion || dependency.RequiresUserAggregation != tc.userAggregation {
					t.Fatalf("semantic facts lost: %+v", dependency)
				}
				wantRequests := 1
				if describe {
					wantRequests++
				}
				if requests != wantRequests {
					t.Fatalf("extra dependency request: got %d want %d", requests, wantRequests)
				}
			})
		}
	}
}

func TestClientClassifiesVisibleCalculationsThroughHiddenMetadataDependencies(t *testing.T) {
	tests := []struct {
		name         string
		formula      string
		aggregation  string
		dependencyID string
		wantExcluded bool
		wantUser     bool
	}{
		{name: "hidden table calculation", formula: "WINDOW_SUM(SUM([Sales]))", dependencyID: "Hidden Source", wantExcluded: true},
		{name: "table calculation mentioned in line comment", formula: "// Previous version: WINDOW_SUM(SUM([Sales]))\n[Sales] * 2", dependencyID: "Hidden Source"},
		{name: "table calculation mentioned in block comment", formula: "/* WINDOW_SUM(SUM([Sales])) */ [Sales] * 2", dependencyID: "Hidden Source"},
		{name: "table calculation mentioned in string", formula: `LEN("WINDOW_SUM(")`, dependencyID: "Hidden Source"},
		{name: "table calculation mentioned in single quoted string", formula: `LEN('RUNNING_SUM(')`, dependencyID: "Hidden Source"},
		{name: "hidden aggregate calculation", formula: "SUM([Sales])", dependencyID: "Hidden Source", wantUser: true},
		{name: "hidden aggregate metadata", aggregation: "AGG", dependencyID: "Hidden Source", wantUser: true},
		{name: "hidden USER metadata", aggregation: "USER", dependencyID: "Hidden Source", wantUser: true},
		{name: "row maximum", formula: "MAX([Sales], 0)", dependencyID: "Hidden Source"},
		{name: "explicit aggregate metadata", formula: "MAX([Sales], 0)", aggregation: "AGG", dependencyID: "Hidden Source", wantUser: true},
		{name: "row minimum", formula: "min (ROUND([Sales], 2), MAX([Sales], 0))", dependencyID: "Hidden Source"},
		{name: "aggregate maximum", formula: "MAX(ROUND([Sales], 2))", dependencyID: "Hidden Source", wantUser: true},
		{name: "aggregate minimum", formula: "MIN([Sales, Net])", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested aggregate", formula: "MAX(MIN([Sales]), 0)", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested percentile", formula: "MAX(PERCENTILE([Sales], 0.9), 0)", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested covariance", formula: "MIN(1, COVAR([Sales], [Cost]))", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested population covariance", formula: "MAX(COVARP([Sales], [Cost]), 0)", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested correlation", formula: "MIN(1, corr([Sales], [Cost]))", dependencyID: "Hidden Source", wantUser: true},
		{name: "nested pass-through aggregate", formula: `MAX(RAWSQLAGG_REAL("SUM(%1)", [Sales]), 0)`, dependencyID: "Hidden Source", wantUser: true},
		{name: "nested pass-through count", formula: `MIN(1, rawsqlagg_int ("COUNT(%1)", [Sales]))`, dependencyID: "Hidden Source", wantUser: true},
		{name: "row pass-through", formula: `MAX(RAWSQL_REAL("ABS(%1)", [Sales]), 0)`, dependencyID: "Hidden Source"},
		{name: "pass-through aggregate in string", formula: `LEN("RAWSQLAGG_REAL(")`, dependencyID: "Hidden Source"},
		{name: "pass-through aggregate in caption", formula: "[RAWSQLAGG_REAL(Sales)]", dependencyID: "Hidden Source"},
		{name: "separate aggregate", formula: "MIN(1, 2) + SUM([Sales])", dependencyID: "Hidden Source", wantUser: true},
		{name: "level of detail comparison", formula: "MAX({FIXED [Region], [City] : SUM([Sales])}, 0)", dependencyID: "Hidden Source"},
		{name: "hidden row calculation", formula: "[Sales] * 2", dependencyID: "Hidden Source"},
		{name: "hidden canonical identity", formula: "SUM([Sales])", dependencyID: "Calculation_3", wantUser: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				if request.URL.Path != "/api/metadata/graphql" {
					writer.WriteHeader(http.StatusNotFound)
					return
				}
				requests++
				var body struct {
					Variables struct {
						After *string `json:"after"`
					} `json:"variables"`
				}
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				nodes := []map[string]any{
					{"__typename": "CalculatedField", "id": "meta-1", "name": "Visible Result", "fullyQualifiedName": "[Calculation_1]", "role": "MEASURE", "dataType": "REAL", "formula": "[Manager's Result] * 2"},
					{"__typename": "CalculatedField", "id": "meta-2", "name": "Manager's Result", "fullyQualifiedName": "[Calculation_2]", "role": "MEASURE", "dataType": "REAL", "formula": "[" + tt.dependencyID + "]", "isHidden": true},
				}
				hasNext := body.Variables.After == nil
				if !hasNext {
					if *body.Variables.After != "hidden-fields" {
						t.Errorf("cursor = %q", *body.Variables.After)
					}
					nodes = []map[string]any{
						{"__typename": "CalculatedField", "id": "meta-3", "name": "Hidden Source", "fullyQualifiedName": "[Calculation_3]", "role": "MEASURE", "dataType": "REAL", "formula": tt.formula, "aggregation": tt.aggregation, "isHidden": true},
						{"__typename": "ColumnField", "id": "meta-4", "name": "Sales", "fullyQualifiedName": "[Sales]", "role": "MEASURE", "dataType": "REAL", "aggregation": "SUM", "isHidden": true},
					}
				}
				_ = json.NewEncoder(writer).Encode(map[string]any{"data": map[string]any{"publishedDatasources": []any{
					map[string]any{"luid": "ds-1", "name": "Sales", "fieldsConnection": map[string]any{
						"totalCount": 4, "pageInfo": map[string]any{"hasNextPage": hasNext, "endCursor": "hidden-fields"}, "nodes": nodes,
					}},
				}}})
			}))
			defer server.Close()
			client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			got, err := client.Read(context.Background(), "ds-1", "Sales")
			if err != nil {
				t.Fatal(err)
			}
			if requests != 2 || len(got.Fields) != 1 {
				t.Fatalf("metadata requests=%d fields=%#v; hidden fields must remain omitted", requests, got.Fields)
			}
			field := got.Fields[0]
			if field.ID != "Calculation_1" || field.Excluded != tt.wantExcluded || field.RequiresUserAggregation != tt.wantUser {
				t.Errorf("field = %#v; want excluded=%t requires_user_aggregation=%t", field, tt.wantExcluded, tt.wantUser)
			}
			if tt.wantExcluded && (field.ExclusionReason != "table_calc" || field.Role != "excluded") {
				t.Errorf("table calculation classification = %#v", field)
			}
			if len(got.DependencyFields) != 3 {
				t.Fatalf("hidden dependencies lost: %+v", got.DependencyFields)
			}
			for _, dependency := range got.DependencyFields {
				if dependency.ID == "Calculation_1" {
					t.Fatalf("visible field duplicated as a dependency: %+v", dependency)
				}
				if dependency.ID != "Calculation_2" && dependency.ID != "Calculation_3" {
					continue
				}
				if dependency.Excluded != tt.wantExcluded || dependency.RequiresUserAggregation != tt.wantUser {
					t.Errorf("hidden semantic fact = %+v; want excluded=%t requires_user_aggregation=%t", dependency, tt.wantExcluded, tt.wantUser)
				}
				if tt.wantExcluded && dependency.ExclusionReason != "table_calc" {
					t.Errorf("hidden table calculation lost exclusion: %+v", dependency)
				}
			}
		})
	}
}

func TestClientRejectsIncompleteVDSInventories(t *testing.T) {
	for _, tc := range []struct {
		name, describe, want string
	}{
		{"valid describe", `{"fieldGroups":[{"fields":[{"name":"described"}]}]}`, "described"},
		{"missing name", `{"fieldGroups":[{"fields":[{"name":"partial"}]},{"fields":[{"caption":"missing"}]}]}`, "metadata"},
		{"nested blank name", `{"model":{"fieldGroups":[{"fields":[{"name":"partial"},{"name":" \t"}]}]}}`, "metadata"},
		{"empty describe", `{"fieldGroups":[]}`, "metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/vizql-data-service/read-metadata":
					_, _ = w.Write([]byte(`{"data":[{"fieldName":"partial"},{"fieldName":"  "}]}`))
				case "/api/v1/vizql-data-service/describe-datasource":
					w.Header().Set("X-Tableau-Request-Id", "described")
					_, _ = w.Write([]byte(tc.describe))
				case "/api/metadata/graphql":
					w.Header().Set("X-Tableau-Request-Id", "metadata")
					_, _ = w.Write([]byte(`{"data":{"publishedDatasources":[{"luid":"ds-1","fieldsConnection":{"totalCount":1,"nodes":[{"id":"meta-1","name":"metadata"}]}}]}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			got, err := client.Read(t.Context(), "ds-1", "Sales")
			if err != nil || got.RequestID != tc.want || len(got.Fields) != 1 || got.Fields[0].ID != tc.want {
				t.Fatalf("schema=%+v err=%v", got, err)
			}
		})
	}
}

func TestClientMetadataFallbackCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name, datasource string
		wantFields       int
	}{
		{"missing connection", `{"luid":"ds-1"}`, -1},
		{"null connection", `{"luid":"ds-1","fieldsConnection":null}`, -1},
		{"missing total", `{"luid":"ds-1","fieldsConnection":{"nodes":[]}}`, -1},
		{"null total", `{"luid":"ds-1","fieldsConnection":{"totalCount":null,"nodes":[]}}`, -1},
		{"missing field name", `{"luid":"ds-1","fieldsConnection":{"totalCount":2,"nodes":[{"id":"1","name":"Sales"},{"id":"2","name":" "}]}}`, -1},
		{"blank hidden identity", `{"luid":"ds-1","fieldsConnection":{"totalCount":1,"nodes":[{"id":"1","fullyQualifiedName":"[ ]","isHidden":true}]}}`, -1},
		{"empty connection", `{"luid":"ds-1","fieldsConnection":{"totalCount":0,"nodes":[]}}`, 0},
		{"qualified name only", `{"luid":"ds-1","fieldsConnection":{"totalCount":1,"nodes":[{"id":"1","fullyQualifiedName":"[Sales]"}]}}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/metadata/graphql" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"data":{"publishedDatasources":[%s]}}`, tc.datasource)
			}))
			defer server.Close()
			client := fieldcatalog.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			got, err := client.Read(t.Context(), "ds-1", "Sales")
			if tc.wantFields < 0 {
				var protocol *tableau.ProtocolError
				if !errors.As(err, &protocol) || got.DatasourceLUID != "" {
					t.Fatalf("expected protocol error and no schema, got %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.DatasourceLUID != "ds-1" || len(got.Fields) != tc.wantFields {
				t.Fatalf("schema=%+v err=%v", got, err)
			}
		})
	}
}
