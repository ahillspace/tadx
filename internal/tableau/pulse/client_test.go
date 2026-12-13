package pulse_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/tableau"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
)

// errTestSessionRenewal keeps a fixed-token test session from signing in again.
var errTestSessionRenewal = errors.New("test session cannot sign in again")

type session struct{}

func (session) Authorize(request *http.Request)          { request.Header.Set("X-Tableau-Auth", "token") }
func (session) Renew(context.Context, http.Header) error { return errTestSessionRenewal }
func (session) SiteLUID() string                         { return "site-1" }
func (session) UserLUID() string                         { return "user-1" }
func (session) String() string                           { return "session" }

type sessionWithoutSite struct{ session }

func (sessionWithoutSite) SiteLUID() string { return " " }

func newPulseClient(t *testing.T, transport *tableau.Transport, authenticated auth.Session, serverURL string) *tableaupulse.Client {
	t.Helper()
	client, err := tableaupulse.NewClient(transport, authenticated, serverURL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestListDefinitionsUsesBoundedPulseTokenContract(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/-/pulse/definitions" || request.URL.Query().Get("page_size") != "2" || request.URL.Query().Get("page_token") != "token-1" {
			t.Fatalf("request=%s %s?%s", request.Method, request.URL.Path, request.URL.RawQuery)
		}
		if got := request.Header.Get("X-Tableau-Site-Id"); got != "site-1" {
			t.Fatalf("site header=%q", got)
		}
		writer.Header().Set("X-Tableau-Request-Id", "request-1")
		_, _ = io.WriteString(writer, `{"definitions":[{"metadata":{"id":"definition-1","name":"Revenue","description":"Recognized revenue"},"specification":{"datasource":{"id":"datasource-1"},"basic_specification":{"measure":{"field":"Sales","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"Order Date"},"filters":[]}},"extension_options":{"allowed_dimensions":["Region"]}}],"next_page_token":"token-2"}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	page, err := client.ListDefinitions(context.Background(), tableaupulse.PageRequest{PageSize: 2, PageToken: "token-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Definitions) != 1 || page.Definitions[0].LUID != "definition-1" || page.Definitions[0].DatasourceLUID != "datasource-1" || page.NextPageToken != "token-2" || page.TableauRequestID != "request-1" {
		t.Fatalf("page=%#v", page)
	}
}

func TestNewClientRejectsMissingAuthenticatedSiteBeforeNetwork(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client, err := tableaupulse.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), sessionWithoutSite{}, server.URL)
	if err == nil || !strings.Contains(err.Error(), "site LUID") {
		t.Fatalf("err=%v", err)
	}
	if client != nil {
		t.Fatalf("client=%#v", client)
	}
	if calls != 0 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestGetDefinitionAcceptsDocumentedEnvelopeAndPreservesConfiguration(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/-/pulse/definitions/definition-1" {
			t.Fatalf("path=%q", request.URL.Path)
		}
		_, _ = io.WriteString(writer, `{"definition":{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"},"basic_specification":{"measure":{"field":"Sales","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"Order Date"}}},"extension_options":{"allowed_dimensions":["Region"]}}}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	definition, err := client.GetDefinition(context.Background(), "definition-1")
	if err != nil {
		t.Fatal(err)
	}
	var configuration map[string]any
	if json.Unmarshal(definition.Configuration, &configuration) != nil || definition.MeasureField != "Sales" || configuration["metadata"] == nil {
		t.Fatalf("definition=%#v configuration=%#v", definition, configuration)
	}
}

func TestCreateDefinitionUsesProvenMediaTypesAndResolvesExplicitDefaultMetric(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		switch requests {
		case 1:
			if request.Method != http.MethodPost || request.URL.Path != "/api/-/pulse/definitions" {
				t.Fatalf("request=%s %s", request.Method, request.URL.Path)
			}
			if got := request.Header.Get("Content-Type"); got != "application/vnd.tableau.metricqueryservice.v1.CreateDefinitionRequest+json" {
				t.Fatalf("content type=%q", got)
			}
			if got := request.Header.Get("Accept"); got != "application/vnd.tableau.metricqueryservice.v1.CreateDefinitionResponse+json" {
				t.Fatalf("accept=%q", got)
			}
			var body map[string]any
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if _, exists := body["is_running_total"]; exists {
				t.Fatal("is_running_total leaked to the top level")
			}
			specification := body["specification"].(map[string]any)
			if specification["is_running_total"] != true {
				t.Fatalf("body=%#v", body)
			}
			writer.Header().Set("X-Tableau-Request-Id", "create-request")
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `{"definition":{"metadata":{"id":"definition-1","name":"Revenue"}}}`)
		case 2:
			if request.Method != http.MethodGet || request.URL.Path != "/api/-/pulse/definitions/definition-1/metrics" {
				t.Fatalf("poll=%s %s", request.Method, request.URL.Path)
			}
			writer.Header().Set("X-Tableau-Request-Id", "poll-request")
			_, _ = io.WriteString(writer, `{"metrics":[{"id":"metric-scoped","is_default":false},{"id":"metric-default","metadata":{"id":"metric-default","name":"default"},"definition_id":"definition-1","specification_reference":{"definition_id":"definition-1"},"site_id":"site-1","site":{"id":"site-1"},"is_default":true}],"next_page_token":"more"}`)
		default:
			t.Fatalf("unexpected request %d", requests)
		}
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	input := createRequest()
	falseValue := false
	input.Specification.BasicSpecification.Filters = []tableaupulse.Filter{{Field: "Region", Operator: "IN", CategoricalValues: []tableaupulse.CategoricalValue{{BoolValue: &falseValue}}}}
	wantInput := createRequest()
	wantInput.Specification.BasicSpecification.Filters = []tableaupulse.Filter{{Field: "Region", Operator: "IN", CategoricalValues: []tableaupulse.CategoricalValue{{BoolValue: &falseValue}}}}
	result, err := client.CreateDefinition(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(input, wantInput) {
		t.Fatalf("client mutated create request: %#v", input)
	}
	if result.DefinitionLUID != "definition-1" || result.DefaultMetricLUID != "metric-default" || result.DefaultMetricStatus != "resolved" || result.TableauRequestID != "create-request" || result.PollRequestID != "poll-request" {
		t.Fatalf("result=%#v", result)
	}
}

func TestCreateDefinitionWaitsForOwnedDefaultOrCompleteSingleton(t *testing.T) {
	pages := []string{
		"",
		`{"metrics":[{"id":"foreign-default","definition_id":"other","is_default":true}]}`,
		`{"metrics":[{"id":"foreign-singleton","definition_id":"other"}]}`,
		`{"metrics":[{"id":"partial"}],"next_page_token":"more"}`,
		`{"metrics":[{"id":"unknown-a"},{"id":"unknown-b"}]}`,
		`{"metrics":[{"id":"variant","is_default":false}]}`,
		`{"metrics":[{"id":"only-metric"}]}`,
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `{"definition":{"metadata":{"id":"definition-1"}}}`)
			return
		}
		if len(pages) == 0 {
			t.Error("unexpected poll after complete singleton")
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		if pages[0] == "" {
			writer.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(writer, pages[0])
		pages = pages[1:]
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	client.SetPollPolicy(time.Millisecond, 2*time.Second)
	result, err := client.CreateDefinition(t.Context(), createRequest())
	if err != nil || result.DefinitionLUID != "definition-1" || result.DefaultMetricLUID != "only-metric" || result.DefaultMetricStatus != "resolved" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestCreateDefinitionRejectsContradictoryDefaultEvidence(t *testing.T) {
	for name, page := range map[string]string{
		"metric IDs":           `{"metrics":[{"metadata":{"id":"m"},"id":"other"}]}`,
		"definition reference": `{"metrics":[{"id":"m","definition_id":"definition-1","specification_reference":{"definition_id":"other"},"is_default":true}]}`,
		"nested definition":    `{"metrics":[{"id":"m","specification_reference":{"definition_id":"definition-1"},"definition":{"metadata":{"id":"other"}}}]}`,
		"site IDs":             `{"metrics":[{"id":"m","site_id":"site-1","site":{"id":"other"}}]}`,
		"foreign singleton":    `{"metrics":[{"id":"m","site":{"id":"other"}}]}`,
		"foreign default":      `{"metrics":[{"id":"m","site_id":"other","is_default":true}]}`,
		"multiple defaults":    `{"metrics":[{"id":"a","is_default":true},{"id":"b","is_default":true}],"next_page_token":"more"}`,
		"opposite flags":       `{"metrics":[{"id":"m","is_default":false},{"id":"m","is_default":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			polls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.Header().Set("X-Tableau-Request-Id", "create-request")
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"definition":{"metadata":{"id":"definition-1"}}}`)
					return
				}
				polls++
				w.Header().Set("X-Tableau-Request-Id", "poll-request")
				_, _ = io.WriteString(w, page)
			}))
			client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			client.SetPollPolicy(time.Millisecond, time.Second)
			result, err := client.CreateDefinition(t.Context(), createRequest())
			server.Close()
			if err == nil || polls != 1 || result.DefinitionLUID != "definition-1" || result.TableauRequestID != "create-request" || result.PollRequestID != "poll-request" || result.DefaultMetricLUID != "" || result.DefaultMetricStatus != "pending" {
				t.Fatalf("polls=%d result=%#v err=%v", polls, result, err)
			}
		})
	}
}

func TestCreateDefinitionStopsOnDefaultMetricRetryAfter(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			polls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.Header().Set("X-Tableau-Request-Id", "create-request")
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"definition":{"metadata":{"id":"definition-1"}}}`)
					return
				}
				polls++
				w.Header().Set("X-Tableau-Request-Id", "poll-request")
				w.Header().Set("Retry-After", "60")
				if polls > 1 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(status)
				if status == http.StatusNotFound {
					_, _ = w.Write(make([]byte, (8<<20)+1))
				}
			}))
			client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			client.SetPollPolicy(time.Millisecond, 3*time.Second)
			result, err := client.CreateDefinition(t.Context(), createRequest())
			server.Close()
			delay, ok := tableau.RetryAfter(err)
			if !ok || delay != time.Minute || polls != 1 || result.DefaultMetricStatus != "pending" || result.DefinitionLUID != "definition-1" || result.TableauRequestID != "create-request" || result.PollRequestID != "poll-request" {
				t.Fatalf("polls=%d result=%#v err=%v delay=%s", polls, result, err, delay)
			}
			if status == http.StatusNotFound {
				var advice interface {
					HTTPStatus() int
					Retryable() bool
					CorrectiveAction() string
				}
				if !errors.As(err, &advice) || advice.HTTPStatus() != status || advice.Retryable() || !strings.Contains(advice.CorrectiveAction(), "paging") {
					t.Fatalf("expected nonretryable response limit error, got %v", err)
				}
			}
		})
	}
}

func TestCreateDefinitionReturnsCreatedIdentityWhenDefaultMetricPollingTimesOut(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `{"definition":{"metadata":{"id":"definition-1","name":"Revenue"}}}`)
			return
		}
		_, _ = io.WriteString(writer, `{"metrics":[]}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	client.SetPollPolicy(time.Millisecond, 4*time.Millisecond)
	result, err := client.CreateDefinition(context.Background(), createRequest())
	if err == nil || result.DefinitionLUID != "definition-1" || result.DefaultMetricStatus != "pending" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func createRequest() tableaupulse.CreateRequest {
	return tableaupulse.CreateRequest{
		Name: "Revenue", Description: "Recognized revenue",
		Specification: tableaupulse.Specification{
			Datasource:         tableaupulse.Datasource{ID: "datasource-1"},
			BasicSpecification: tableaupulse.BasicSpecification{Measure: tableaupulse.Measure{Field: "Sales", Aggregation: "AGGREGATION_SUM"}, TimeDimension: tableaupulse.TimeDimension{Field: "Order Date"}, Filters: []tableaupulse.Filter{}},
			RunningTotal:       true, Temporality: "TEMPORALITY_OVER_TIME",
		},
		ExtensionOptions:      tableaupulse.ExtensionOptions{AllowedDimensions: []string{"Region"}, AllowedGranularities: []string{"GRANULARITY_BY_DAY"}},
		RepresentationOptions: tableaupulse.RepresentationOptions{Type: "NUMBER_FORMAT_TYPE_CURRENCY", SentimentType: "SENTIMENT_TYPE_UP_IS_GOOD", CurrencyCode: "CURRENCY_CODE_USD"},
		InsightsOptions:       tableaupulse.InsightsOptions{ShowInsights: true, Settings: []tableaupulse.InsightSetting{}},
		Comparisons:           tableaupulse.Comparisons{Comparisons: []tableaupulse.Comparison{}}, DatasourceGoals: []map[string]any{}, RelatedLinks: []map[string]any{}, Certification: tableaupulse.Certification{},
	}
}

func TestMetricContractsPreserveExactSpecificationAndMediaTypes(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		switch requests {
		case 1:
			if request.Method != http.MethodGet || request.URL.Path != "/api/-/pulse/metrics/metric-1" {
				t.Fatalf("get request=%s %s", request.Method, request.URL.Path)
			}
			_, _ = io.WriteString(writer, `{"metric":{"id":"metric-1","definition_id":"definition-1","site_id":"site-1","is_default":false,"specification":{"filters":[],"provider_extension":{"keep":true}}}}`)
		case 2:
			if request.Method != http.MethodPost || request.URL.Path != "/api/-/pulse/metrics:getOrCreate" {
				t.Fatalf("fork request=%s %s", request.Method, request.URL.Path)
			}
			if got := request.Header.Get("Content-Type"); got != "application/vnd.tableau.metricqueryservice.v1.GetOrCreateMetricRequest+json" {
				t.Fatalf("content type=%q", got)
			}
			var body map[string]any
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			specification := body["specification"].(map[string]any)
			if specification["provider_extension"] == nil {
				t.Fatalf("unknown specification field lost: %#v", body)
			}
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `{"metric":{"metadata":{"id":"metric-2","name":"metric_2"}},"is_metric_created":true}`)
		}
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	metric, err := client.GetMetric(context.Background(), "metric-1")
	if err != nil || metric.LUID != "metric-1" || metric.DefinitionLUID != "definition-1" || metric.SiteLUID != "site-1" {
		t.Fatalf("metric=%#v err=%v", metric, err)
	}
	result, err := client.GetOrCreateMetric(context.Background(), tableaupulse.GetOrCreateRequest{DefinitionLUID: metric.DefinitionLUID, Specification: metric.Specification})
	if err != nil || result.MetricLUID != "metric-2" || !result.Created {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestSubscriptionsUseCapturedShapesAndExactDelete(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		switch requests {
		case 1:
			if request.URL.Path != "/api/-/pulse/subscriptions" || request.URL.Query().Get("metric_id") != "metric-1" {
				t.Fatalf("list path=%s query=%s", request.URL.Path, request.URL.RawQuery)
			}
			_, _ = io.WriteString(writer, `{"subscriptions":{"subscription":[{"id":"sub-user","follower":{"user_id":"user-1","name":"User One"}},{"id":"sub-group","subscription":{"follower":{"group":{"id":"group-1","name":"Group One"}}}}]}}`)
		case 2:
			if request.URL.Path != "/api/-/pulse/subscriptions:batchCreate" || request.Method != http.MethodPost {
				t.Fatalf("follow request=%s %s", request.Method, request.URL.Path)
			}
			if got := request.Header.Get("Content-Type"); got != "application/vnd.tableau.pulse.subscriptionservice.v1.BatchCreateSubscriptionsRequest+json" {
				t.Fatalf("content type=%q", got)
			}
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `{"subscriptions":[{"id":"sub-new"}]}`)
		case 3:
			if request.Method != http.MethodDelete || request.URL.Path != "/api/-/pulse/subscriptions/sub-user" {
				t.Fatalf("delete request=%s %s", request.Method, request.URL.Path)
			}
			writer.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	subscriptions, err := client.ListSubscriptions(context.Background(), "metric-1")
	if err != nil || len(subscriptions) != 2 || subscriptions[0].FollowerLUID != "user-1" || subscriptions[1].FollowerType != "GROUP" {
		t.Fatalf("subscriptions=%#v err=%v", subscriptions, err)
	}
	created, err := client.CreateSubscription(context.Background(), tableaupulse.CreateSubscriptionRequest{MetricLUID: "metric-1", FollowerType: "USER", FollowerLUID: "user-1"})
	if err != nil || created.Status != "followed" || created.SubscriptionLUID != "sub-new" {
		t.Fatalf("created=%#v err=%v", created, err)
	}
	if err := client.DeleteSubscription(context.Background(), "sub-user"); err != nil {
		t.Fatal(err)
	}
}

func TestGetOrCreateRejectsMissingCreatedFlag(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.WriteString(writer, `{"metric":{"metadata":{"id":"metric-2"}}}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	_, err := client.GetOrCreateMetric(context.Background(), tableaupulse.GetOrCreateRequest{DefinitionLUID: "definition-1", Specification: map[string]any{"filters": []any{}}})
	if err == nil {
		t.Fatal("missing is_metric_created accepted")
	}
	var protocol interface{ HTTPStatus() int }
	if !errors.As(err, &protocol) {
		t.Fatalf("error lost protocol context: %v", err)
	}
}

func TestListMetricsUsesBoundedDefinitionTokenContract(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/-/pulse/definitions/definition-1/metrics" || request.URL.Query().Get("page_size") != "25" || request.URL.Query().Get("page_token") != "page-1" {
			t.Fatalf("request=%s %s?%s", request.Method, request.URL.Path, request.URL.RawQuery)
		}
		writer.Header().Set("X-Tableau-Request-Id", "request-1")
		_, _ = io.WriteString(writer, `{"metrics":[{"metadata":{"id":"metric-1","name":"Revenue"},"definition_id":"definition-1","is_default":true,"specification":{"filters":[]}}],"next_page_token":"page-2"}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	page, err := client.ListMetrics(context.Background(), "definition-1", tableaupulse.PageRequest{PageSize: 25, PageToken: "page-1"})
	if err != nil || len(page.Metrics) != 1 || page.Metrics[0].LUID != "metric-1" || !page.Metrics[0].IsDefault || page.NextPageToken != "page-2" || page.TableauRequestID != "request-1" {
		t.Fatalf("page=%#v err=%v", page, err)
	}
}

func TestCreateSubscriptionTreatsProvenDuplicateAsConverged(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(writer, `{"error":{"code":"ALREADY_EXISTS","summary":"Subscription already exists for this follower"}}`)
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	result, err := client.CreateSubscription(context.Background(), tableaupulse.CreateSubscriptionRequest{MetricLUID: "metric-1", FollowerType: "GROUP", FollowerLUID: "group-1"})
	if err != nil || result.Status != "already_following" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestReconcileMetricVerifiesExactOwnershipAndSpecification(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		switch requests {
		case 1:
			_, _ = io.WriteString(writer, `{"metric":{"id":"metric-1","definition_id":"definition-1","site_id":"site-1","specification":{"filters":[]}}}`)
		case 2:
			_, _ = io.WriteString(writer, `{"definition":{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"},"basic_specification":{"measure":{"field":"Sales"},"time_dimension":{"field":"Date"}}}}}`)
		default:
			t.Fatalf("unexpected request %d", requests)
		}
	}))
	defer server.Close()
	client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	result, err := client.ReconcileMetric(context.Background(), tableaupulse.ExpectedMetric{MetricLUID: "metric-1", DefinitionLUID: "definition-1", DatasourceLUID: "datasource-1", SiteLUID: "site-1", Specification: map[string]any{"filters": []any{}}})
	if err != nil || result.Status != "verified" || !result.OwnershipVerified || !result.SpecificationVerified || result.Attempts != 1 || requests != 2 {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestSubscriptionMetricIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, row      string
		filtered, user bool
	}{
		{"omitted", `{"id":"sub","follower":{"user_id":"u"}}`, true, false},
		{"flat", `{"id":"sub","metric_id":"m","follower":{"user_id":"u"}}`, true, true},
		{"nested", `{"subscription":{"id":"sub","metric_id":"m","follower":{"user_id":"u"}}}`, true, true},
		{"matching", `{"id":"sub","metric_id":"m","subscription":{"metric_id":"m","follower":{"user_id":"u"}}}`, true, true},
		{"matching relationship", `{"subscription_id":"sub","metric_id":"m","follower":{"user_id":"u"},"subscription":{"id":"sub","follower":{"user":{"id":"u"}}}}`, true, true},
		{"matching aliases", `{"id":"sub","metric_id":"m","follower":{"user_id":"u","user":{"luid":"u"},"type":"user","id":"u"}}`, true, true},
		{"conflicting type", `{"id":"sub","metric_id":"m","follower":{"user_id":"u","type":"GROUP"}}`, false, false},
		{"conflicting generic IDs", `{"id":"sub","metric_id":"m","follower":{"type":"USER","id":"u","luid":"other"}}`, false, false},
		{"conflicting nested IDs", `{"id":"sub","metric_id":"m","follower":{"groupId":"u","group":{"id":"other"}}}`, false, false},
		{"conflicting", `{"id":"sub","metric_id":"m","subscription":{"metric_id":"other","follower":{"user_id":"u"}}}`, false, false},
		{"nonstring", `{"id":"sub","metric_id":12,"follower":{"user_id":"u"}}`, false, false},
		{"invalid nested", `{"id":"sub","metric_id":"m","subscription":{"metric_id":false,"follower":{"user_id":"u"}}}`, false, false},
		{"null", `{"id":"sub","metric_id":null,"follower":{"user_id":"u"}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Tableau-Request-Id", "request")
				_, _ = io.WriteString(w, `{"subscriptions":[`+tc.row+`]}`)
			}))
			defer server.Close()
			client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			check := func(items []tableaupulse.Subscription, err error, valid bool) {
				t.Helper()
				if !valid {
					var protocol *tableau.ProtocolError
					if !errors.As(err, &protocol) || protocol.RequestID() != "request" || len(items) != 0 {
						t.Errorf("expected protocol failure, got %#v err=%v", items, err)
					}
					return
				}
				if err != nil || len(items) != 1 || items[0].MetricLUID != "m" || items[0].LUID != "sub" || items[0].FollowerLUID != "u" || items[0].TableauRequestID != "request" {
					t.Errorf("subscriptions=%#v err=%v", items, err)
				}
			}
			items, err := client.ListSubscriptions(t.Context(), "m")
			check(items, err, tc.filtered)
			page, err := client.ListUserSubscriptions(t.Context(), "u", tableaupulse.PageRequest{})
			check(page.Subscriptions, err, tc.user)
		})
	}
}

func TestCreateSubscriptionReceipt(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		wantFollowed bool
		wantID       string
	}{
		{"null acknowledgement fields", 200, `{"subscription_id":"sub-1","metric_id":null,"follower":null}`, true, "sub-1"},
		{"null metric", 201, `{"subscriptions":[{"id":"sub-1","metric_id":null}]}`, true, "sub-1"},
		{"null follower", 201, `{"subscriptions":[{"id":"sub-1","follower":null}]}`, true, "sub-1"},
		{"empty row ID", 201, `{"subscriptions":[{"id":"","follower":{"group_id":"group-1"}}]}`, true, ""},
		{"null row ID", 201, `{"subscriptions":[{"id":null,"follower":{"group_id":"group-1"}}]}`, true, ""},
		{"empty envelope ID", 201, `{"subscription_id":"","subscriptions":[{"id":"sub-1"}]}`, true, "sub-1"},
		{"null envelope ID", 201, `{"subscription_id":null,"subscriptions":[{"id":"sub-1"}]}`, true, "sub-1"},
		{"padded metric", 201, `{"subscriptions":[{"id":"sub-1","metric_id":" metric-1 "}]}`, false, ""},
		{"empty metric", 201, `{"subscriptions":[{"id":"sub-1","metric_id":""}]}`, false, ""},
		{"nonstring ID", 201, `{"subscriptions":[{"id":false,"follower":{"group_id":"group-1"}}]}`, false, ""},
		{"missing evidence", 201, `{"subscriptions":[{"id":"","follower":null}]}`, false, ""},
		{"ID acknowledgement", 200, `{"subscription_id":"sub-1"}`, true, "sub-1"},
		{"matching acknowledgement", 200, `{"subscription_id":"sub-1","id":"sub-1","metric_id":"metric-1","follower":{"group_id":"group-1"}}`, true, "sub-1"},
		{"different relationship", 200, `{"subscription_id":"sub-1","metric_id":"other","follower":{"user_id":"other"}}`, false, ""},
		{"different acknowledgement metric", 200, `{"subscription_id":"sub-1","metric_id":"other"}`, false, ""},
		{"different acknowledgement follower", 200, `{"subscription_id":"sub-1","follower":{"user_id":"group-1"}}`, false, ""},
		{"conflicting acknowledgement IDs", 200, `{"subscription_id":"sub-1","id":"other"}`, false, ""},
		{"conflicting record IDs", 201, `{"subscriptions":[{"id":"sub-1","subscription_id":"other","metric_id":"metric-1","follower":{"group_id":"group-1"}}]}`, false, ""},
		{"conflicting nested follower", 201, `{"subscriptions":[{"id":"sub-1","subscription":{"follower":{"group_id":"other"}}}]}`, false, ""},
		{"conflicting envelope metric", 201, `{"metric_id":"other","subscriptions":[{"id":"sub-1"}]}`, false, ""},
		{"matching record IDs", 201, `{"subscriptions":[{"id":"sub-1","subscription_id":"sub-1"}]}`, true, "sub-1"},
		{"complete receipt", 201, `{"subscriptions":[{"id":"sub-1","metric_id":"metric-1","follower":{"group_id":"group-1"}}]}`, true, "sub-1"},
		{"no subscription ID", 201, `{"subscriptions":[{"follower":{"group":{"id":"group-1"}}}]}`, true, ""},
		{"unknown receipt", 200, `{"id":"other"}`, false, ""},
		{"no records", 201, `{"subscriptions":[]}`, false, ""},
		{"invalid record", 201, `{"subscriptions":[{}]}`, false, ""},
		{"multiple records", 201, `{"subscriptions":[{"id":"a"},{"id":"b"}]}`, false, ""},
		{"ambiguous follower", 201, `{"subscriptions":[{"id":"a","follower":{"group_id":"group-1","user_id":"u"}}]}`, false, ""},
		{"different follower", 201, `{"subscriptions":[{"id":"a","follower":{"group_id":"other"}}]}`, false, ""},
		{"different metric", 201, `{"subscriptions":[{"id":"a","metric_id":"other"}]}`, false, ""},
		{"pending", 202, `{"subscription_id":"a"}`, false, ""},
		{"conflict", 409, `{"error":{"code":"CONFLICT","summary":"A pending request already exists"}}`, false, ""},
		{"wrong code", 409, `{"error":{"code":"CONFLICT","summary":"Subscription already exists for this follower"}}`, false, ""},
		{"unrelated duplicate", 409, `{"error":{"code":"ALREADY_EXISTS","summary":"A pending request already exists"}}`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Tableau-Request-Id", "request")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := newPulseClient(t, tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
			result, err := client.CreateSubscription(t.Context(), tableaupulse.CreateSubscriptionRequest{MetricLUID: "metric-1", FollowerType: "GROUP", FollowerLUID: "group-1"})
			switch {
			case tc.wantFollowed:
				if err != nil || result.Status != "followed" || result.SubscriptionLUID != tc.wantID || result.TableauRequestID != "request" {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			case tc.status == 409:
				var upstream *tableau.UpstreamError
				if !errors.As(err, &upstream) || upstream.StatusCode != 409 || upstream.RequestID() != "request" {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			default:
				var protocol *tableau.ProtocolError
				if !errors.As(err, &protocol) || protocol.RequestID() != "request" || protocol.Retryable() {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			}
		})
	}
}
