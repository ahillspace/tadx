// Package pulse implements the released Tableau Pulse REST boundary.
package pulse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/tableau"
)

const (
	pulsePath                      = "/api/-/pulse"
	maxResponseBytes               = 8 * 1024 * 1024
	createDefinitionRequestType    = "application/vnd.tableau.metricqueryservice.v1.CreateDefinitionRequest+json"
	createDefinitionResponseType   = "application/vnd.tableau.metricqueryservice.v1.CreateDefinitionResponse+json"
	getOrCreateRequestType         = "application/vnd.tableau.metricqueryservice.v1.GetOrCreateMetricRequest+json"
	getOrCreateResponseType        = "application/vnd.tableau.metricqueryservice.v1.GetOrCreateMetricResponse+json"
	createSubscriptionsRequestType = "application/vnd.tableau.pulse.subscriptionservice.v1.BatchCreateSubscriptionsRequest+json"
)

// Client is an authenticated Pulse REST client.
type Client struct {
	transport    *tableau.Transport
	session      auth.Session
	serverURL    string
	pollInterval time.Duration
	pollTimeout  time.Duration
}

// NewClient creates a Pulse client with authoritative authenticated site identity.
func NewClient(transport *tableau.Transport, session auth.Session, serverURL string) (*Client, error) {
	client := &Client{transport: transport, session: session, serverURL: serverURL, pollInterval: time.Second, pollTimeout: 12 * time.Second}
	if err := client.validate(); err != nil {
		return nil, err
	}
	return client, nil
}

// SetPollPolicy sets bounded default-metric and reconciliation polling.
func (c *Client) SetPollPolicy(interval, timeout time.Duration) {
	if interval > 0 {
		c.pollInterval = interval
	}
	if timeout > 0 {
		c.pollTimeout = timeout
	}
}

func (c *Client) validate() error {
	if c == nil || c.transport == nil || c.session == nil || strings.TrimSpace(c.serverURL) == "" {
		return errors.New("authenticated Pulse client is not configured")
	}
	if strings.TrimSpace(c.session.SiteLUID()) == "" {
		return errors.New("authenticated Pulse client requires a site LUID")
	}
	return nil
}

// ListDefinitions returns one bounded provider page.
func (c *Client) ListDefinitions(ctx context.Context, input PageRequest) (DefinitionPage, error) {
	return c.listDefinitions(ctx, input, "")
}

// SearchDefinitions returns one provider-filtered page of matching definition names.
func (c *Client) SearchDefinitions(ctx context.Context, term string, input PageRequest) (DefinitionPage, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return DefinitionPage{}, errors.New("Pulse definition search requires a nonempty term")
	}
	// The filter value uses JavaScript encodeURIComponent before query encoding.
	encodedTerm := strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(url.QueryEscape(term))
	return c.listDefinitions(ctx, input, "name:has:"+encodedTerm)
}

func (c *Client) listDefinitions(ctx context.Context, input PageRequest, filter string) (DefinitionPage, error) {
	query, err := pageQuery(input)
	if err != nil {
		return DefinitionPage{}, err
	}
	if filter != "" {
		query.Set("filter", filter)
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/definitions", Query: query, Operation: "pulse.definition.list", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return DefinitionPage{}, err
	}
	var envelope struct {
		Definitions   []json.RawMessage `json:"definitions"`
		NextPageToken string            `json:"next_page_token"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Definitions == nil {
		return DefinitionPage{}, protocol("pulse.definition.list", response, errors.New("Pulse definition response requires a definitions array"), true)
	}
	items := make([]Definition, len(envelope.Definitions))
	for i, raw := range envelope.Definitions {
		item, err := decodeDefinition(raw, response.TableauRequestID)
		if err != nil {
			return DefinitionPage{}, protocol("pulse.definition.list", response, err, true)
		}
		items[i] = item
	}
	return DefinitionPage{Definitions: items, NextPageToken: envelope.NextPageToken, TableauRequestID: response.TableauRequestID}, nil
}

// GetDefinition returns one exact Pulse definition.
func (c *Client) GetDefinition(ctx context.Context, luid string) (Definition, error) {
	if strings.TrimSpace(luid) == "" {
		return Definition{}, errors.New("Pulse definition LUID is required")
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/definitions/" + url.PathEscape(luid), Operation: "pulse.definition.get", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return Definition{}, err
	}
	var envelope struct {
		Definition json.RawMessage `json:"definition"`
	}
	raw := json.RawMessage(response.Body)
	if json.Unmarshal(response.Body, &envelope) == nil && len(envelope.Definition) > 0 {
		raw = envelope.Definition
	}
	item, err := decodeDefinition(raw, response.TableauRequestID)
	if err != nil {
		return Definition{}, protocol("pulse.definition.get", response, err, true)
	}
	if item.LUID != luid {
		if response.ContainsCredential(item.LUID) {
			return Definition{}, protocol("pulse.definition.get", response, errors.New("definition response contained a protected identity"), false)
		}
		return Definition{}, protocol("pulse.definition.get", response, fmt.Errorf("definition response returned LUID %q, expected %q", item.LUID, luid), true)
	}
	return item, nil
}

// ListMetrics returns one bounded definition-scoped metric page.
func (c *Client) ListMetrics(ctx context.Context, definitionLUID string, input PageRequest) (MetricPage, error) {
	if strings.TrimSpace(definitionLUID) == "" {
		return MetricPage{}, errors.New("Pulse definition LUID is required")
	}
	query, err := pageQuery(input)
	if err != nil {
		return MetricPage{}, err
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/definitions/" + url.PathEscape(definitionLUID) + "/metrics", Query: query, Operation: "pulse.metric.list", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return MetricPage{}, err
	}
	var envelope struct {
		Metrics       []json.RawMessage `json:"metrics"`
		NextPageToken string            `json:"next_page_token"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Metrics == nil {
		return MetricPage{}, protocol("pulse.metric.list", response, errors.New("Pulse metric response requires a metrics array"), true)
	}
	items := make([]Metric, len(envelope.Metrics))
	for i, raw := range envelope.Metrics {
		item, err := decodeMetric(raw, response.TableauRequestID)
		if err != nil {
			return MetricPage{}, protocol("pulse.metric.list", response, err, true)
		}
		if item.DefinitionLUID == "" {
			item.DefinitionLUID = definitionLUID
		}
		items[i] = item
	}
	return MetricPage{Metrics: items, NextPageToken: envelope.NextPageToken, TableauRequestID: response.TableauRequestID}, nil
}

// GetMetric returns one exact Pulse metric and complete specification.
func (c *Client) GetMetric(ctx context.Context, luid string) (Metric, error) {
	if strings.TrimSpace(luid) == "" {
		return Metric{}, errors.New("Pulse metric LUID is required")
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/metrics/" + url.PathEscape(luid), Operation: "pulse.metric.get", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return Metric{}, err
	}
	var envelope struct {
		Metric json.RawMessage `json:"metric"`
	}
	raw := json.RawMessage(response.Body)
	if json.Unmarshal(response.Body, &envelope) == nil && len(envelope.Metric) > 0 {
		raw = envelope.Metric
	}
	item, err := decodeMetric(raw, response.TableauRequestID)
	if err != nil {
		return Metric{}, protocol("pulse.metric.get", response, err, true)
	}
	if item.LUID != luid {
		return Metric{}, protocol("pulse.metric.get", response, fmt.Errorf("metric response returned LUID %q, expected %q", item.LUID, luid), true)
	}
	return item, nil
}

// GetOrCreateMetric creates or reuses one exact desired metric specification.
func (c *Client) GetOrCreateMetric(ctx context.Context, input GetOrCreateRequest) (GetOrCreateResult, error) {
	if strings.TrimSpace(input.DefinitionLUID) == "" || input.Specification == nil {
		return GetOrCreateResult{}, errors.New("Pulse get-or-create requires definition LUID and specification")
	}
	body, err := json.Marshal(struct {
		DefinitionLUID string         `json:"definition_id"`
		Specification  map[string]any `json:"specification"`
	}{input.DefinitionLUID, input.Specification})
	if err != nil {
		return GetOrCreateResult{}, fmt.Errorf("encode Pulse metric get-or-create: %w", err)
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodPost, Path: pulsePath + "/metrics:getOrCreate", Body: body, ContentType: getOrCreateRequestType, Accept: getOrCreateResponseType, Operation: "pulse.metric.fork", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return GetOrCreateResult{}, err
	}
	var envelope struct {
		Metric struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Metadata struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"metric"`
		Created *bool `json:"is_metric_created"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Created == nil {
		return GetOrCreateResult{}, protocol("pulse.metric.fork", response, errors.New("Pulse get-or-create response requires is_metric_created"), false)
	}
	luid := first(envelope.Metric.Metadata.ID, envelope.Metric.ID)
	if luid == "" {
		return GetOrCreateResult{}, protocol("pulse.metric.fork", response, errors.New("Pulse get-or-create response omitted metric identity"), false)
	}
	return GetOrCreateResult{MetricLUID: luid, MetricName: first(envelope.Metric.Metadata.Name, envelope.Metric.Name), Created: *envelope.Created, TableauRequestID: response.TableauRequestID}, nil
}

// ListSubscriptions returns every normalized follower for one exact metric.
func (c *Client) ListSubscriptions(ctx context.Context, metricLUID string) ([]Subscription, error) {
	if strings.TrimSpace(metricLUID) == "" {
		return nil, errors.New("Pulse metric LUID is required")
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/subscriptions", Query: url.Values{"metric_id": {metricLUID}}, Operation: "pulse.metric.followers", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return nil, err
	}
	records, err := subscriptionRecords(response.Body)
	if err != nil {
		return nil, protocol("pulse.metric.followers", response, err, true)
	}
	items := make([]Subscription, len(records))
	for i, record := range records {
		item, err := decodeSubscription(record, metricLUID, response.TableauRequestID)
		if err != nil {
			return nil, protocol("pulse.metric.followers", response, err, true)
		}
		items[i] = item
	}
	return items, nil
}

// ListUserSubscriptions returns one authenticated-user-filtered Pulse page.
func (c *Client) ListUserSubscriptions(ctx context.Context, userLUID string, input PageRequest) (SubscriptionPage, error) {
	if strings.TrimSpace(userLUID) == "" {
		return SubscriptionPage{}, errors.New("Pulse user LUID is required")
	}
	query, err := pageQuery(input)
	if err != nil {
		return SubscriptionPage{}, err
	}
	query.Set("user_id", userLUID)
	response, err := c.do(ctx, tableau.Request{Method: http.MethodGet, Path: pulsePath + "/subscriptions", Query: query, Operation: "pulse.subscription.list", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return SubscriptionPage{}, err
	}
	var envelope struct {
		Subscriptions []json.RawMessage `json:"subscriptions"`
		NextPageToken string            `json:"next_page_token"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Subscriptions == nil {
		return SubscriptionPage{}, protocol("pulse.subscription.list", response, errors.New("Pulse subscription response requires a subscriptions array"), true)
	}
	items := make([]Subscription, len(envelope.Subscriptions))
	for i, raw := range envelope.Subscriptions {
		item, err := decodeSubscription(raw, "", response.TableauRequestID)
		if err != nil {
			return SubscriptionPage{}, protocol("pulse.subscription.list", response, err, true)
		}
		if item.LUID == "" {
			return SubscriptionPage{}, protocol("pulse.subscription.list", response, errors.New("Pulse subscription omitted subscription identity"), true)
		}
		items[i] = item
	}
	return SubscriptionPage{Subscriptions: items, NextPageToken: envelope.NextPageToken, TableauRequestID: response.TableauRequestID}, nil
}

// BatchGetMetrics reads only the supplied exact metric IDs.
func (c *Client) BatchGetMetrics(ctx context.Context, ids []string) ([]Metric, error) {
	const operation = "pulse.metric.batch_get"
	if len(ids) == 0 || len(ids) > 100 {
		return nil, errors.New("Pulse metric batch requires 1 through 100 IDs")
	}
	body, err := json.Marshal(struct {
		IDs []string `json:"metric_ids"`
	}{ids})
	if err != nil {
		return nil, err
	}
	// A batch combines up to 100 individually bounded metrics. The transport's
	// shared response ceiling applies; bundle acquisition owns its smaller bound.
	response, err := c.do(ctx, tableau.Request{Method: http.MethodPost, Path: pulsePath + "/metrics:batchGet", Body: body, ContentType: "application/json", Operation: operation})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Metrics []json.RawMessage `json:"metrics"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Metrics == nil {
		return nil, protocol(operation, response, errors.New("Pulse metric batch requires a metrics array"), true)
	}
	items := make([]Metric, len(envelope.Metrics))
	for i, raw := range envelope.Metrics {
		item, err := decodeMetric(raw, response.TableauRequestID)
		if err != nil {
			return nil, protocol(operation, response, err, true)
		}
		items[i] = item
	}
	return items, nil
}

// BatchGetDefinitions reads only the supplied exact definition IDs.
func (c *Client) BatchGetDefinitions(ctx context.Context, ids []string) ([]Definition, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, errors.New("Pulse definition batch requires 1 through 100 IDs")
	}
	body, err := json.Marshal(struct {
		IDs []string `json:"definition_ids"`
	}{ids})
	if err != nil {
		return nil, err
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodPost, Path: pulsePath + "/definitions:batchGet", Query: url.Values{"view": {"DEFINITION_VIEW_BASIC"}}, Body: body, ContentType: "application/json", Operation: "pulse.subscription.list", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Definitions []json.RawMessage `json:"definitions"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil || envelope.Definitions == nil {
		return nil, protocol("pulse.subscription.list", response, errors.New("Pulse definition batch requires a definitions array"), true)
	}
	items := make([]Definition, len(envelope.Definitions))
	for i, raw := range envelope.Definitions {
		item, err := decodeDefinition(raw, response.TableauRequestID)
		if err != nil {
			return nil, protocol("pulse.subscription.list", response, err, true)
		}
		items[i] = item
	}
	return items, nil
}

// CreateSubscription converges one exact user or group follow relationship.
func (c *Client) CreateSubscription(ctx context.Context, input CreateSubscriptionRequest) (CreateSubscriptionResult, error) {
	type follower struct {
		UserLUID  string `json:"user_id,omitempty"`
		GroupLUID string `json:"group_id,omitempty"`
	}
	f := follower{}
	switch input.FollowerType {
	case "USER":
		f.UserLUID = input.FollowerLUID
	case "GROUP":
		f.GroupLUID = input.FollowerLUID
	default:
		return CreateSubscriptionResult{}, errors.New("Pulse follower type must be USER or GROUP")
	}
	if strings.TrimSpace(input.MetricLUID) == "" || strings.TrimSpace(input.FollowerLUID) == "" {
		return CreateSubscriptionResult{}, errors.New("Pulse follow requires exact metric and follower LUIDs")
	}
	body, err := json.Marshal(struct {
		MetricLUID string     `json:"metric_id"`
		Followers  []follower `json:"followers"`
	}{input.MetricLUID, []follower{f}})
	if err != nil {
		return CreateSubscriptionResult{}, err
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodPost, Path: pulsePath + "/subscriptions:batchCreate", Body: body, ContentType: createSubscriptionsRequestType, Operation: "pulse.metric.follow", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		if alreadyFollowing(err) {
			return CreateSubscriptionResult{Status: "already_following", TableauRequestID: tableau.RequestID(err)}, nil
		}
		return CreateSubscriptionResult{}, err
	}
	id, err := decodeFollowReceipt(response, input)
	if err != nil {
		return CreateSubscriptionResult{}, protocol("pulse.metric.follow", response, err, false)
	}
	return CreateSubscriptionResult{Status: "followed", SubscriptionLUID: id, TableauRequestID: response.TableauRequestID}, nil
}

// DeleteSubscription removes one exact subscription.
func (c *Client) DeleteSubscription(ctx context.Context, subscriptionLUID string) error {
	if strings.TrimSpace(subscriptionLUID) == "" {
		return errors.New("Pulse subscription LUID is required")
	}
	response, err := c.do(ctx, tableau.Request{Method: http.MethodDelete, Path: pulsePath + "/subscriptions/" + url.PathEscape(subscriptionLUID), Operation: "pulse.metric.unfollow", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusNoContent || len(response.Body) != 0 {
		return protocol("pulse.metric.unfollow", response, errors.New("Pulse subscription delete requires empty HTTP 204"), false)
	}
	return nil
}

// CreateDefinition creates one definition and resolves its asynchronous default metric.
func (c *Client) CreateDefinition(ctx context.Context, input CreateRequest) (CreateResult, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return CreateResult{}, err
	}
	return c.createDefinitionDocument(ctx, body)
}

// CreateDefinitionDocument preserves verified writable configuration sections,
// including nested specification fields not exposed as individual CLI flags.
func (c *Client) CreateDefinitionDocument(ctx context.Context, body json.RawMessage) (CreateResult, error) {
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil || document == nil || len(document["name"]) == 0 || len(document["specification"]) == 0 {
		return CreateResult{}, errors.New("Pulse definition create document requires name and specification")
	}
	allowed := map[string]bool{"name": true, "description": true, "specification": true, "extension_options": true, "representation_options": true, "insights_options": true, "comparisons": true, "datasource_goals": true, "related_links": true, "certification": true}
	for key := range document {
		if !allowed[key] {
			return CreateResult{}, fmt.Errorf("unsupported Pulse definition create section %q", key)
		}
	}
	return c.createDefinitionDocument(ctx, body)
}

func (c *Client) createDefinitionDocument(ctx context.Context, body []byte) (CreateResult, error) {
	response, err := c.do(ctx, tableau.Request{Method: http.MethodPost, Path: pulsePath + "/definitions", Body: body, ContentType: createDefinitionRequestType, Accept: createDefinitionResponseType, Operation: "pulse.definition.create", MaxResponseBytes: maxResponseBytes})
	if err != nil {
		return CreateResult{}, err
	}
	if response.StatusCode != http.StatusCreated {
		return CreateResult{}, protocol("pulse.definition.create", response, fmt.Errorf("Pulse definition create returned HTTP %d, expected 201", response.StatusCode), false)
	}
	var envelope struct {
		Definition struct {
			Metadata struct {
				ID string `json:"id"`
			} `json:"metadata"`
		} `json:"definition"`
	}
	if json.Unmarshal(response.Body, &envelope) != nil || envelope.Definition.Metadata.ID == "" {
		return CreateResult{}, protocol("pulse.definition.create", response, errors.New("Pulse definition create response omitted identity"), false)
	}
	result := CreateResult{Status: "succeeded", DefinitionLUID: envelope.Definition.Metadata.ID, DefaultMetricStatus: "pending", TableauRequestID: response.TableauRequestID}
	pollCtx, cancel := context.WithTimeout(ctx, c.pollTimeout)
	defer cancel()
	for {
		page, pollErr := c.ListMetrics(pollCtx, result.DefinitionLUID, PageRequest{PageSize: 100})
		if pollErr == nil {
			result.PollRequestID = page.TableauRequestID
			luid, err := defaultMetricLUID(page, result.DefinitionLUID, strings.TrimSpace(c.session.SiteLUID()))
			if err != nil {
				return result, err
			}
			if luid != "" {
				result.DefaultMetricLUID = luid
				result.DefaultMetricStatus = "resolved"
				return result, nil
			}
		} else {
			if id := tableau.RequestID(pollErr); id != "" {
				result.PollRequestID = id
			}
			// Only a not-yet-visible definition can justify another read.
			if delay, _ := tableau.RetryAfter(pollErr); statusCode(pollErr) != http.StatusNotFound || delay > c.pollInterval {
				return result, pollErr
			}
		}
		select {
		case <-pollCtx.Done():
			return result, fmt.Errorf("resolve default Pulse metric: %w", pollCtx.Err())
		case <-time.After(c.pollInterval):
		}
	}
}

func defaultMetricLUID(page MetricPage, definition, site string) (string, error) {
	soleMetric := len(page.Metrics) == 1 && page.NextPageToken == ""
	var candidate string
	for _, metric := range page.Metrics {
		if metric.DefinitionLUID != definition {
			continue
		}
		if metric.SiteLUID != "" && metric.SiteLUID != site {
			return "", errors.New("Pulse metric site ownership mismatch")
		}
		if metric.IsDefault || (soleMetric && !metric.DefaultKnown) {
			if candidate != "" && candidate != metric.LUID {
				return "", errors.New("multiple default Pulse metrics for the created definition")
			}
			candidate = metric.LUID
		}
	}
	// A repeated LUID must not contradict the selected metric in either order.
	for _, metric := range page.Metrics {
		if metric.LUID == candidate && (metric.DefinitionLUID != definition || (metric.DefaultKnown && !metric.IsDefault)) {
			return "", errors.New("conflicting default Pulse metric records")
		}
	}
	return candidate, nil
}

func (c *Client) do(ctx context.Context, request tableau.Request) (tableau.Response, error) {
	if err := c.validate(); err != nil {
		return tableau.Response{}, err
	}
	if request.Header == nil {
		request.Header = http.Header{}
	}
	request.Header.Set("X-Tableau-Site-Id", strings.TrimSpace(c.session.SiteLUID()))
	request.ServerURL = c.serverURL
	return c.transport.Do(ctx, c.session, request)
}

func pageQuery(input PageRequest) (url.Values, error) {
	if input.PageSize < 0 || input.PageSize > 100 {
		return nil, errors.New("Pulse page size must be between 1 and 100")
	}
	query := url.Values{}
	if input.PageSize > 0 {
		query.Set("page_size", fmt.Sprint(input.PageSize))
	}
	if input.PageToken != "" {
		query.Set("page_token", input.PageToken)
	}
	return query, nil
}

func decodeDefinition(raw json.RawMessage, requestID string) (Definition, error) {
	var value struct {
		Metadata      struct{ ID, Name, Description string } `json:"metadata"`
		Specification struct {
			Datasource struct {
				ID string `json:"id"`
			} `json:"datasource"`
			Basic struct {
				Filters json.RawMessage                     `json:"filters"`
				Measure struct{ Field, Aggregation string } `json:"measure"`
				Time    struct {
					Field string `json:"field"`
				} `json:"time_dimension"`
			} `json:"basic_specification"`
			RunningTotal bool   `json:"is_running_total"`
			Temporality  string `json:"temporality"`
		} `json:"specification"`
		Extension struct {
			Dimensions    []string `json:"allowed_dimensions"`
			Granularities []string `json:"allowed_granularities"`
		} `json:"extension_options"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return Definition{}, fmt.Errorf("decode Pulse definition: %w", err)
	}
	if value.Metadata.ID == "" {
		return Definition{}, errors.New("Pulse definition omitted identity")
	}
	configuration := append(json.RawMessage(nil), raw...)
	var fixedFilters []any
	decoder := json.NewDecoder(bytes.NewReader(value.Specification.Basic.Filters))
	decoder.UseNumber()
	known := decoder.Decode(&fixedFilters) == nil && fixedFilters != nil
	return Definition{LUID: value.Metadata.ID, Name: value.Metadata.Name, Description: value.Metadata.Description, DatasourceLUID: value.Specification.Datasource.ID, MeasureField: value.Specification.Basic.Measure.Field, Aggregation: value.Specification.Basic.Measure.Aggregation, TimeDimension: value.Specification.Basic.Time.Field, RunningTotal: value.Specification.RunningTotal, Temporality: value.Specification.Temporality, AllowedDimensions: value.Extension.Dimensions, AllowedGranularities: value.Extension.Granularities, FixedFilters: fixedFilters, FixedFiltersKnown: known, Configuration: configuration, TableauRequestID: requestID}, nil
}

func metricIdentity(field string, aliases ...string) (string, error) {
	var luid string
	for _, alias := range aliases {
		id := strings.TrimSpace(alias)
		if id == "" {
			continue
		}
		if luid != "" && luid != id {
			return "", fmt.Errorf("conflicting Pulse metric %s IDs", field)
		}
		luid = id
	}
	return luid, nil
}

func decodeMetric(raw json.RawMessage, requestID string) (Metric, error) {
	var value struct {
		ID, Name               string
		Metadata               struct{ ID, Name string }
		DefinitionLUID         string `json:"definition_id"`
		SpecificationReference struct {
			DefinitionLUID string `json:"definition_id"`
		} `json:"specification_reference"`
		Definition struct {
			Metadata struct {
				ID string `json:"id"`
			} `json:"metadata"`
		} `json:"definition"`
		SiteLUID string `json:"site_id"`
		Site     struct {
			ID string `json:"id"`
		} `json:"site"`
		IsDefault           *bool          `json:"is_default"`
		Specification       map[string]any `json:"specification"`
		MetricSpecification map[string]any `json:"metric_specification"`
	}
	if !json.Valid(raw) {
		return Metric{}, errors.New("decode Pulse metric: invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return Metric{}, fmt.Errorf("decode Pulse metric: %w", err)
	}
	luid, err := metricIdentity("object", value.Metadata.ID, value.ID)
	if err != nil {
		return Metric{}, err
	}
	if luid == "" {
		return Metric{}, errors.New("Pulse metric omitted identity")
	}
	definition, err := metricIdentity("definition", value.DefinitionLUID, value.SpecificationReference.DefinitionLUID, value.Definition.Metadata.ID)
	if err != nil {
		return Metric{}, err
	}
	site, err := metricIdentity("site", value.SiteLUID, value.Site.ID)
	if err != nil {
		return Metric{}, err
	}
	specification := value.Specification
	if specification == nil {
		specification = value.MetricSpecification
	}
	return Metric{LUID: luid, Name: first(value.Metadata.Name, value.Name), DefinitionLUID: definition, SiteLUID: site, IsDefault: value.IsDefault != nil && *value.IsDefault, DefaultKnown: value.IsDefault != nil, Specification: specification, Configuration: append(json.RawMessage(nil), raw...), TableauRequestID: requestID}, nil
}

func subscriptionRecords(body []byte) ([]json.RawMessage, error) {
	var data map[string]json.RawMessage
	if json.Unmarshal(body, &data) != nil {
		return nil, errors.New("decode Pulse subscriptions response")
	}
	for _, key := range []string{"next_page_token", "nextPageToken", "continuation_token"} {
		if token, ok := data[key]; ok && string(token) != `""` && string(token) != "null" {
			return nil, errors.New("Pulse subscriptions response is incomplete; continuation is not supported by the verified full-snapshot endpoint")
		}
	}
	raw, plural := data["subscriptions"]
	if !plural {
		raw = data["subscription"]
	} else if bytes.HasPrefix(raw, []byte("{")) {
		var nested struct {
			Subscription json.RawMessage `json:"subscription"`
		}
		if err := json.Unmarshal(raw, &nested); err != nil {
			return nil, err
		}
		raw = nested.Subscription
	}
	if raw == nil {
		return nil, errors.New("Pulse subscriptions response omitted records")
	}
	if bytes.HasPrefix(raw, []byte("{")) {
		return []json.RawMessage{raw}, nil
	}
	var records []json.RawMessage
	if json.Unmarshal(raw, &records) != nil || records == nil {
		return nil, errors.New("Pulse subscriptions response requires an explicit array or record")
	}
	return records, nil
}

func decodeSubscription(raw json.RawMessage, metricLUID, requestID string) (Subscription, error) {
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return Subscription{}, errors.New("invalid Pulse subscription record")
	}
	sub, err := mergeSubscriptionIdentity(Subscription{MetricLUID: metricLUID, TableauRequestID: requestID}, data)
	if err != nil {
		return Subscription{}, err
	}
	if sub.MetricLUID == "" {
		return Subscription{}, errors.New("Pulse subscription omitted metric identity")
	}
	if sub.FollowerLUID == "" {
		return Subscription{}, errors.New("Pulse subscription omitted follower")
	}
	return sub, nil
}

func mergeSubscriptionIdentity(sub Subscription, data map[string]any) (Subscription, error) {
	nested := asMap(data["subscription"])
	if data["subscription"] != nil && nested == nil {
		return Subscription{}, errors.New("invalid nested Pulse subscription record")
	}
	sub.LUID = first(sub.LUID, stringValue(data["id"]), stringValue(data["subscription_id"]), stringValue(nested["id"]))
	for _, record := range []map[string]any{data, nested} {
		if rawID, ok := record["metric_id"]; ok {
			id := stringValue(rawID)
			if id == "" || (sub.MetricLUID != "" && sub.MetricLUID != id) {
				return Subscription{}, errors.New("invalid or conflicting Pulse subscription metric identity")
			}
			sub.MetricLUID = id
		}
		for _, key := range []string{"id", "subscription_id"} {
			if rawID, ok := record[key]; ok && (sub.LUID == "" || stringValue(rawID) != sub.LUID) {
				return Subscription{}, errors.New("invalid or conflicting Pulse subscription identity")
			}
		}
		if rawFollower, ok := record["follower"]; ok {
			kind, luid, name := decodeFollower(asMap(rawFollower))
			if luid == "" || (sub.FollowerLUID != "" && (sub.FollowerLUID != luid || sub.FollowerType != kind)) {
				return Subscription{}, errors.New("invalid or conflicting Pulse subscription follower identity")
			}
			if sub.FollowerLUID == "" {
				sub.FollowerType, sub.FollowerLUID, sub.FollowerName = kind, luid, name
			}
		}
	}
	return sub, nil
}

func decodeFollower(follower map[string]any) (string, string, string) {
	user := asMap(follower["user"])
	group := asMap(follower["group"])
	typeName := strings.ToUpper(stringValue(follower["type"]))
	if typeName != "USER" && typeName != "GROUP" {
		typeName = "UNKNOWN"
	}
	var luid string
	for _, source := range []struct {
		kind string
		ids  []any
	}{
		{"USER", []any{follower["user_id"], follower["userId"], user["id"], user["luid"]}},
		{"GROUP", []any{follower["group_id"], follower["groupId"], group["id"], group["luid"]}},
		{"UNKNOWN", []any{follower["id"], follower["luid"]}},
	} {
		for _, raw := range source.ids {
			id := stringValue(raw)
			if id == "" {
				continue
			}
			if luid != "" && id != luid {
				return "", "", ""
			}
			if source.kind != "UNKNOWN" {
				if typeName != "UNKNOWN" && source.kind != typeName {
					return "", "", ""
				}
				typeName = source.kind
			}
			luid = id
		}
	}
	return typeName, luid, first(stringValue(follower["name"]), stringValue(user["name"]), stringValue(group["name"]))
}

// Follow receipts can omit optional identities with nulls or empty IDs.
// Leave malformed values in place for the shared subscription checks.
func normalizeFollowReceipt(record map[string]any) {
	for _, fields := range []map[string]any{record, asMap(record["subscription"])} {
		for _, key := range []string{"id", "subscription_id", "metric_id", "follower"} {
			if fields[key] == nil {
				delete(fields, key)
			}
		}
		if id, ok := fields["id"].(string); ok && strings.TrimSpace(id) == "" {
			delete(fields, "id")
		}
		if fields["subscription_id"] == "" {
			delete(fields, "subscription_id")
		}
	}
}

func decodeFollowReceipt(response tableau.Response, input CreateSubscriptionRequest) (string, error) {
	var receipt map[string]any
	if json.Unmarshal(response.Body, &receipt) != nil {
		return "", errors.New("invalid Pulse follow response")
	}
	normalizeFollowReceipt(receipt)
	sub := Subscription{MetricLUID: input.MetricLUID, FollowerType: input.FollowerType, FollowerLUID: input.FollowerLUID}
	switch response.StatusCode {
	case http.StatusOK:
		sub.LUID = stringValue(receipt["subscription_id"])
		if receipt["subscriptions"] != nil || sub.LUID == "" {
			return "", errors.New("Pulse follow response requires a subscription ID")
		}
	case http.StatusCreated:
		rows, _ := receipt["subscriptions"].([]any)
		if len(rows) != 1 || receipt["subscription_id"] != nil {
			return "", errors.New("Pulse follow response requires a single subscription")
		}
		row := asMap(rows[0])
		normalizeFollowReceipt(row)
		if metric, ok := row["metric_id"].(string); ok && metric != strings.TrimSpace(metric) {
			return "", errors.New("invalid Pulse follow metric identity")
		}
		if stringValue(row["id"]) == "" && row["follower"] == nil {
			return "", errors.New("Pulse follow response omitted subscription and follower identities")
		}
		var err error
		sub, err = mergeSubscriptionIdentity(sub, row)
		if err != nil {
			return "", err
		}
	default:
		return "", errors.New("unexpected Pulse follow response status")
	}
	if _, err := mergeSubscriptionIdentity(sub, receipt); err != nil {
		return "", err
	}
	return sub.LUID, nil
}

func protocol(operation string, response tableau.Response, cause error, retryable bool) error {
	return tableau.NewProtocolError(operation, response, cause, retryable)
}
func alreadyFollowing(err error) bool {
	upstream, ok := errors.AsType[*tableau.UpstreamError](err)
	return ok && upstream.StatusCode == http.StatusConflict && upstream.Code == "ALREADY_EXISTS" &&
		strings.EqualFold(upstream.Summary, "Subscription already exists for this follower")
}
func asMap(value any) map[string]any { result, _ := value.(map[string]any); return result }
func stringValue(value any) string   { result, _ := value.(string); return strings.TrimSpace(result) }
func first(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
