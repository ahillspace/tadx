package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	pulsemetric "github.com/ahillspace/tadx/actions/pulse/metric"
	"github.com/ahillspace/tadx/internal/cache"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	tableaudatasource "github.com/ahillspace/tadx/internal/tableau/datasource"
	"github.com/ahillspace/tadx/internal/tableau/fieldcatalog"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
)

func TestPulseDeletesPreviewThenRevalidateExactLiveTarget(t *testing.T) {
	var definitionGets, definitionDeletes, metricGets, metricDeletes int
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/auth/signin":
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/-/pulse/definitions/definition-1":
			definitionGets++
			_, _ = io.WriteString(writer, `{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"},"basic_specification":{"measure":{"field":"[Revenue]","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"[Order Date]"}}}}`)
		case request.Method == http.MethodDelete && request.URL.Path == "/api/-/pulse/definitions/definition-1":
			definitionDeletes++
			writer.Header().Set("X-Tableau-Request-Id", "definition-delete-request")
			writer.WriteHeader(http.StatusNoContent)
		case request.Method == http.MethodGet && request.URL.Path == "/api/-/pulse/metrics/metric-1":
			metricGets++
			_, _ = io.WriteString(writer, `{"metadata":{"id":"metric-1","name":"Revenue this month"},"definition_id":"definition-1","is_default":false,"specification":{}}`)
		case request.Method == http.MethodDelete && request.URL.Path == "/api/-/pulse/metrics/metric-1":
			metricDeletes++
			writer.Header().Set("X-Tableau-Request-Id", "metric-delete-request")
			writer.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
	}))
	defer server.Close()

	configPath := filepath.Join(t.TempDir(), "tadx.yaml")
	configuration := fmt.Sprintf(`version: 1
default_environment: production
environments:
  production:
    url: %s
    site_content_url: marketing
    auth:
      type: pat
      pat_name_env: PULSE_DELETE_PAT_NAME
      pat_secret_env: PULSE_DELETE_PAT_SECRET
`, server.URL)
	if err := os.WriteFile(configPath, []byte(configuration), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULSE_DELETE_PAT_NAME", "pat-name")
	t.Setenv("PULSE_DELETE_PAT_SECRET", "pat-secret")
	runtime, err := newRuntime(Options{ConfigPath: configPath, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	commands := newPulseCommands(runtime)

	definitionPreview, err := commands.DeletePulseDefinition(context.Background(), pulsedefinition.DeleteInput{Environment: "production", LUID: "definition-1", Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if definitionPreview.Plan.Mode != "preview" || definitionPreview.Result != nil || definitionGets != 1 || definitionDeletes != 0 {
		t.Fatalf("definition preview = %#v, gets = %d, deletes = %d", definitionPreview, definitionGets, definitionDeletes)
	}
	definitionResult, err := commands.DeletePulseDefinition(context.Background(), pulsedefinition.DeleteInput{Environment: "production", LUID: "definition-1"})
	if err != nil {
		t.Fatal(err)
	}
	if definitionResult.Result == nil || definitionResult.Result.DefinitionLUID != "definition-1" || definitionResult.Result.TableauRequestID != "definition-delete-request" || definitionGets != 3 || definitionDeletes != 1 {
		t.Fatalf("definition result = %#v, gets = %d, deletes = %d", definitionResult, definitionGets, definitionDeletes)
	}

	metricPreview, err := commands.DeletePulseMetric(context.Background(), pulsemetric.DeleteInput{Environment: "production", LUID: "metric-1", Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if metricPreview.Plan.Mode != "preview" || metricPreview.Result != nil || metricGets != 1 || metricDeletes != 0 {
		t.Fatalf("metric preview = %#v, gets = %d, deletes = %d", metricPreview, metricGets, metricDeletes)
	}
	metricResult, err := commands.DeletePulseMetric(context.Background(), pulsemetric.DeleteInput{Environment: "production", LUID: "metric-1"})
	if err != nil {
		t.Fatal(err)
	}
	if metricResult.Result == nil || metricResult.Result.MetricLUID != "metric-1" || metricResult.Result.TableauRequestID != "metric-delete-request" || metricGets != 3 || metricDeletes != 1 {
		t.Fatalf("metric result = %#v, gets = %d, deletes = %d", metricResult, metricGets, metricDeletes)
	}
}

func TestPulseCacheReadsUseNoAuthenticationOrNetwork(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "tadx.yaml")
	configuration := `version: 1
default_environment: production
environments:
  production:
    url: https://tableau.invalid
    site_content_url: marketing
    auth:
      type: pat
      pat_name_env: MISSING_PULSE_PAT_NAME
      pat_secret_env: MISSING_PULSE_PAT_SECRET
`
	if err := os.WriteFile(configPath, []byte(configuration), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	definition := tableaupulse.Definition{LUID: "definition-1", Name: "Revenue", DatasourceLUID: "datasource-1", MeasureField: "[Revenue]", TimeDimension: "[Order Date]", Configuration: json.RawMessage(`{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`)}
	metric := tableaupulse.Metric{LUID: "metric-1", Name: "Revenue this month", DefinitionLUID: definition.LUID, SiteLUID: "site-1", Specification: map[string]any{"measurement_period": map[string]any{"range": "RANGE_CURRENT_PARTIAL"}}}
	metric.Specification["provider_extension"] = json.Number("9007199254740993")
	follower := tableaupulse.Subscription{LUID: "subscription-1", MetricLUID: metric.LUID, FollowerType: "USER", FollowerLUID: "user-1", FollowerName: "User One"}
	entries := []cache.ResourceEntry{
		pulseCacheEntry(t, now, pulseDefinitionKind, definition.LUID, definition.Name, "", "", definition),
		pulseCacheEntry(t, now, pulseMetricKind, metric.LUID, metric.Name, definition.LUID, "", metric),
		pulseCacheEntry(t, now, pulseFollowerSnapshotKind, metric.LUID, metric.LUID, "", "", pulseFollowerSnapshot{Version: 1, MetricLUID: metric.LUID, Subscriptions: []pulsemetric.Subscription{{LUID: follower.LUID, MetricLUID: metric.LUID, FollowerType: follower.FollowerType, FollowerLUID: follower.FollowerLUID, FollowerName: follower.FollowerName}}}),
	}
	if err := targetCacheFixture(t, configPath, func() time.Time { return now }).UpsertResources(context.Background(), entries); err != nil {
		t.Fatal(err)
	}
	transport := &failNetworkTransport{}
	runtime, err := newRuntime(Options{ConfigPath: configPath, HTTPClient: &http.Client{Transport: transport}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	commands := newPulseCommands(runtime)

	definitions, err := commands.ListPulseDefinitions(context.Background(), pulsedefinition.ListInput{Cache: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	gotDefinition, err := commands.InspectPulseDefinition(context.Background(), pulsedefinition.InspectInput{Cache: true, LUID: definition.LUID})
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := commands.ListPulseMetrics(context.Background(), pulsemetric.ListInput{Cache: true, DefinitionLUID: definition.LUID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	gotMetric, err := commands.InspectPulseMetric(context.Background(), pulsemetric.InspectInput{Cache: true, LUID: metric.LUID})
	if err != nil {
		t.Fatal(err)
	}
	followers, err := commands.ListPulseMetricFollowers(context.Background(), pulsemetric.FollowersInput{Cache: true, MetricLUID: metric.LUID})
	if err != nil {
		t.Fatal(err)
	}

	if transport.calls != 0 {
		t.Fatalf("network calls = %d", transport.calls)
	}
	if len(definitions.Definitions) != 1 || definitions.Source == nil || definitions.Source.Mode != "cache" {
		t.Fatalf("definitions = %#v", definitions)
	}
	if gotDefinition.Definition.LUID != definition.LUID || gotDefinition.Source == nil || gotDefinition.Source.Mode != "cache" || gotDefinition.RequestID != "" {
		t.Fatalf("definition = %#v", gotDefinition)
	}
	if len(metrics.Metrics) != 1 || metrics.Source == nil || metrics.Source.Mode != "cache" {
		t.Fatalf("metrics = %#v", metrics)
	}
	if gotMetric.Metric.LUID != metric.LUID || gotMetric.Source == nil || gotMetric.Source.Mode != "cache" || gotMetric.RequestID != "" {
		t.Fatalf("metric = %#v", gotMetric)
	}
	for name, specification := range map[string]map[string]any{"list": metrics.Metrics[0].Specification, "inspect": gotMetric.Metric.Specification} {
		value, err := json.Marshal(specification["provider_extension"])
		if err != nil || string(value) != "9007199254740993" {
			t.Errorf("cached %s extension = %s, %v", name, value, err)
		}
	}
	if len(followers.Subscriptions) != 1 || followers.Source == nil || followers.Source.Mode != "cache" || followers.RequestID != "" {
		t.Fatalf("followers = %#v", followers)
	}
}

func TestPulseDefinitionFieldValidatorUsesExactRawIDsAndAggregationRules(t *testing.T) {
	schema := fieldcatalog.Schema{
		DatasourceLUID: "datasource-1",
		DatasourceName: "Orders",
		Fields: []fieldcatalog.Field{
			{ID: "[Revenue]", Caption: "Revenue", Role: "measure", DataType: "NUMBER"},
			{ID: "[Margin Ratio]", Caption: "Margin Ratio", Role: "measure", DataType: "NUMBER", RequiresUserAggregation: true},
			{ID: "[Flat Fee]", Caption: "Flat Fee", Role: "measure", DataType: "NUMBER", DefaultAggregation: "SUM"},
			{ID: "[Nested Rank]", Caption: "Nested Rank", Role: "excluded", DataType: "NUMBER", Excluded: true, ExclusionReason: "table_calc"},
			{ID: "[Order Date]", Caption: "Order Date", Role: "date", DataType: "DATE"},
			{ID: "[Region]", Caption: "Region", Role: "dimension", DataType: "STRING"},
			{ID: "[Hidden]", Caption: "Hidden", Role: "excluded", DataType: "STRING", Excluded: true, ExclusionReason: "internal"},
		},
	}
	adapter := resourcedatasource.NewSchemaAdapter(pulseSchemaIdentityStub{}, pulseSchemaStub{schema: schema})
	validator := &pulseDefinitionFieldValidator{schema: adapter}
	fields := make(map[string][]fieldcatalog.Field, len(schema.Fields))
	for _, field := range schema.Fields {
		fields[field.ID] = append(fields[field.ID], field)
	}

	valid := pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Revenue]", Aggregation: "AGGREGATION_SUM", TimeDimension: "[Order Date]", AllowedDimensions: []string{"[Region]"}}
	if err := validator.validateFields(fields, valid); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		input       pulsedefinition.CreateFieldReferences
		wantMessage string
	}{
		"caption instead of raw ID":      {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "Revenue", Aggregation: "AGGREGATION_SUM", TimeDimension: "[Order Date]"}},
		"wrong date role":                {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Revenue]", Aggregation: "AGGREGATION_SUM", TimeDimension: "[Region]"}},
		"excluded dimension":             {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Revenue]", Aggregation: "AGGREGATION_SUM", TimeDimension: "[Order Date]", AllowedDimensions: []string{"[Hidden]"}}},
		"nested table calculation":       {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Nested Rank]", Aggregation: "AGGREGATION_USER", TimeDimension: "[Order Date]"}, wantMessage: "table calculations cannot be used as Pulse measures"},
		"aggregate calculation plus SUM": {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Margin Ratio]", Aggregation: "AGGREGATION_SUM", TimeDimension: "[Order Date]"}, wantMessage: "already aggregated; use --aggregation USER"},
		"unexpected user aggregation":    {input: pulsedefinition.CreateFieldReferences{DatasourceLUID: schema.DatasourceLUID, MeasureField: "[Revenue]", Aggregation: "AGGREGATION_USER", TimeDimension: "[Order Date]"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := validator.validateFields(fields, test.input)
			if err == nil {
				t.Fatal("expected validation failure")
			}
			if test.wantMessage != "" && !strings.Contains(err.Error(), test.wantMessage) {
				t.Fatalf("error = %q, want substring %q", err, test.wantMessage)
			}
		})
	}
	for name, measure := range map[string]struct {
		field       string
		aggregation string
	}{
		"aggregate calculation plus USER": {field: "[Margin Ratio]", aggregation: "AGGREGATION_USER"},
		"row-level calculation plus SUM":  {field: "[Flat Fee]", aggregation: "AGGREGATION_SUM"},
	} {
		t.Run(name, func(t *testing.T) {
			valid.MeasureField = measure.field
			valid.Aggregation = measure.aggregation
			if err := validator.validateFields(fields, valid); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPulseFieldResolutionAndBundleValidationPreserveCanonicalIdentity(t *testing.T) {
	schema := fieldcatalog.Schema{DatasourceLUID: "datasource-1", DatasourceName: "Orders", Fields: []fieldcatalog.Field{
		{ID: "[count_raw]", Caption: "People", Role: "dimension", DataType: "STRING"},
		{ID: "[date_raw]", Caption: "Order Date", Role: "date", DataType: "DATE"},
		{ID: "[region_raw]", Caption: "Region", Role: "dimension", DataType: "STRING"},
	}}
	v := &pulseDefinitionFieldValidator{schema: resourcedatasource.NewSchemaAdapter(pulseSchemaIdentityStub{}, pulseSchemaStub{schema: schema})}
	refs, err := v.ResolveDefinitionFields(context.Background(), pulsedefinition.CreateFieldReferences{DatasourceLUID: "datasource-1", MeasureField: "People", Aggregation: "AGGREGATION_COUNT_DISTINCT", TimeDimension: "Order Date", AllowedDimensions: []string{"Region"}})
	if err != nil || refs.MeasureField != "[count_raw]" || refs.TimeDimension != "[date_raw]" || refs.AllowedDimensions[0] != "[region_raw]" {
		t.Fatalf("refs=%#v err=%v", refs, err)
	}
	// A disappeared canonical ID must not be reinterpreted as another field's caption.
	schema.Fields[0].ID = "[replacement]"
	schema.Fields[0].Caption = "[count_raw]"
	fields := make(map[string][]fieldcatalog.Field, len(schema.Fields))
	for _, field := range schema.Fields {
		fields[field.ID] = append(fields[field.ID], field)
	}
	if err := v.validateFields(fields, refs); err == nil {
		t.Fatal("canonical field disappearance silently retargeted to a caption")
	}
}

func pulseCacheEntry(t *testing.T, observedAt time.Time, kind, luid, name, parent, owner string, payload any) cache.ResourceEntry {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return cache.ResourceEntry{Environment: "production", Site: "marketing", Kind: kind, LUID: luid, Name: name, ProjectPath: parent, Owner: owner, Payload: encoded, Coverage: "detail", ObservedAt: observedAt}
}

type pulseSchemaIdentityStub struct{}

func (pulseSchemaIdentityStub) Get(context.Context, string) (tableaudatasource.Datasource, error) {
	return tableaudatasource.Datasource{LUID: "datasource-1", Name: "Orders"}, nil
}

type pulseSchemaStub struct{ schema fieldcatalog.Schema }

func (s pulseSchemaStub) Read(context.Context, string, string) (fieldcatalog.Schema, error) {
	return s.schema, nil
}
