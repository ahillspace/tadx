package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	pulsemetric "github.com/ahillspace/tadx/actions/pulse/metric"
	subscriptionlist "github.com/ahillspace/tadx/actions/pulse/subscription/list"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/cache"
	pulsecli "github.com/ahillspace/tadx/internal/cli/pulse"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/jsoncheck"
	"github.com/ahillspace/tadx/internal/readsource"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	"github.com/ahillspace/tadx/internal/tableau"
	tableauadmin "github.com/ahillspace/tadx/internal/tableau/admin"
	tableaudatasource "github.com/ahillspace/tadx/internal/tableau/datasource"
	"github.com/ahillspace/tadx/internal/tableau/fieldcatalog"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

const (
	pulseDefinitionKind       = "definition"
	pulseMetricKind           = "metric"
	pulseFollowerSnapshotKind = "pulse_follower_snapshot"
)

// pulseCommands composes Pulse actions without exposing provider contracts to Cobra.
type pulseCommands struct {
	runtime         *runtimeDependencies
	updateAdmission *pulseUpdateAdmission
}

func newPulseCommands(runtime *runtimeDependencies) *pulseCommands {
	return &pulseCommands{runtime: runtime}
}

func (c *pulseCommands) dependencies() *pulsecli.Dependencies {
	return &pulsecli.Dependencies{
		DefinitionLister: c, DefinitionInspector: c, DefinitionPuller: c, DefinitionCreator: c, DefinitionUpdater: c, DefinitionDeleter: c, DefinitionPublisher: c,
		MetricLister: c, MetricInspector: c, MetricForker: c, MetricFollowers: c, MetricFollower: c, MetricUnfollower: c, MetricDeleter: c,
		SubscriptionLister: c,
	}
}

type pulseConnection struct {
	session     auth.Session
	environment config.Environment
	siteLUID    string
	userLUID    string
	client      *tableaupulse.Client
	adminClient *tableauadmin.Client
	schema      *resourcedatasource.SchemaAdapter
}

func (c *pulseCommands) connect(ctx context.Context, alias string, explicit bool) (pulseConnection, error) {
	connection, err := c.runtime.tableauConnection(ctx, alias, explicit)
	if err != nil {
		return pulseConnection{environment: connection.environment}, err
	}
	pulseClient, err := tableaupulse.NewClient(connection.transport, connection.session, connection.environment.URL)
	if err != nil {
		return pulseConnection{environment: connection.environment}, fmt.Errorf("configure authenticated Pulse client: %w", err)
	}
	datasourceClient := tableaudatasource.NewClient(connection.transport, connection.session, connection.environment.URL)
	return pulseConnection{
		environment: connection.environment,
		session:     connection.session,
		siteLUID:    connection.session.SiteLUID(),
		userLUID:    connection.session.UserLUID(),
		client:      pulseClient,
		adminClient: tableauadmin.NewClient(connection.transport, connection.session, connection.environment.URL),
		schema:      resourcedatasource.NewSchemaAdapter(datasourceClient, fieldcatalog.NewClient(connection.transport, connection.session, connection.environment.URL)),
	}, nil
}

func (c *pulseCommands) ListPulseSubscriptions(ctx context.Context, input subscriptionlist.Input) (subscriptionlist.Output, error) {
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return subscriptionlist.Output{}, remoteSetupError("pulse.subscription.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.UserLUID = connection.userLUID
	output, err := subscriptionlist.List(ctx, pulseSubscriptionListAdapter{client: connection.client}, input)
	output.Source = liveSource(c.runtime.now)
	return output, err
}

type pulseSubscriptionListAdapter struct{ client *tableaupulse.Client }

func (a pulseSubscriptionListAdapter) ListUserSubscriptions(ctx context.Context, userLUID string, request subscriptionlist.PageRequest) (subscriptionlist.Page, error) {
	page, err := a.client.ListUserSubscriptions(ctx, userLUID, tableaupulse.PageRequest{PageSize: request.PageSize, PageToken: request.PageToken})
	if err != nil {
		return subscriptionlist.Page{}, err
	}
	items := make([]subscriptionlist.Subscription, len(page.Subscriptions))
	for i, item := range page.Subscriptions {
		items[i] = subscriptionlist.Subscription{LUID: item.LUID, MetricLUID: item.MetricLUID, FollowerType: item.FollowerType, FollowerLUID: item.FollowerLUID}
	}
	return subscriptionlist.Page{Subscriptions: items, NextPageToken: page.NextPageToken, RequestID: page.TableauRequestID}, nil
}

func (a pulseSubscriptionListAdapter) GetMetrics(ctx context.Context, ids []string) ([]subscriptionlist.Metric, error) {
	batch, err := a.client.BatchGetMetrics(ctx, ids)
	if err != nil {
		return nil, err
	}
	items := make([]subscriptionlist.Metric, len(batch))
	for i, item := range batch {
		items[i] = subscriptionlist.Metric{LUID: item.LUID, Name: item.Name, DefinitionLUID: item.DefinitionLUID, Specification: item.Specification}
	}
	return items, nil
}

func (a pulseSubscriptionListAdapter) GetDefinitions(ctx context.Context, ids []string) ([]subscriptionlist.Definition, error) {
	batch, err := a.client.BatchGetDefinitions(ctx, ids)
	if err != nil {
		return nil, err
	}
	items := make([]subscriptionlist.Definition, len(batch))
	for i, item := range batch {
		items[i] = subscriptionlist.Definition{LUID: item.LUID, Name: item.Name}
	}
	return items, nil
}

func (c *pulseCommands) ListPulseDefinitions(ctx context.Context, input pulsedefinition.ListInput) (pulsedefinition.ListOutput, error) {
	if err := pulsedefinition.ListValidateInput(&input); err != nil {
		return pulsedefinition.ListOutput{}, err
	}
	if input.Cursor != "" {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsedefinition.ListOutput{}, err
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		if err := pulsedefinition.ListValidateContinuation(input); err != nil {
			return pulsedefinition.ListOutput{}, err
		}
	}
	if input.Cache {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsedefinition.ListOutput{}, capabilitySetupError("pulse.definition.list.cache.setup", "pulse.definition.list", input.Environment, "", "Cache Pulse definition setup failed.", "Verify the selected environment and cache configuration.", err)
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		session, err := c.runtime.cacheStore(environment).OpenResourceRead(ctx, input.Environment, input.Site)
		if err != nil {
			return pulsedefinition.ListOutput{}, cacheReadError("pulse.definition.list", input.Environment, input.Site, err)
		}
		defer session.Close()
		reader := &cachePulseListReader{session: session, environment: input.Environment, site: input.Site}
		output, err := pulsedefinition.List(ctx, reader, input)
		if err == nil {
			output.Source = cacheReadSource(reader.source)
		}
		return output, err
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return pulsedefinition.ListOutput{}, remoteSetupError("pulse.definition.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	reader := &pulseDefinitionListAdapter{client: connection.client}
	output, err := pulsedefinition.List(ctx, reader, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	c.writePulseDefinitions(connection.environment, reader.items, "summary")
	return output, nil
}

func (c *pulseCommands) InspectPulseDefinition(ctx context.Context, input pulsedefinition.InspectInput) (pulsedefinition.InspectOutput, error) {
	if err := pulsedefinition.InspectValidateInput(input); err != nil {
		return pulsedefinition.InspectOutput{}, err
	}
	if input.Cache {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsedefinition.InspectOutput{}, capabilitySetupError("pulse.definition.inspect.cache.setup", "pulse.definition.inspect", input.Environment, "", "Cache Pulse definition setup failed.", "Verify the selected environment and cache configuration.", err)
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		reader := &cachePulseDefinitionGetReader{store: c.runtime.cacheStore(environment), environment: environment.Alias, site: environment.SiteContentURL}
		output, err := pulsedefinition.Inspect(ctx, reader, input)
		if err == nil {
			output.Source = reader.source
			output.RequestID = ""
			output.Definition.RequestID = ""
		}
		return output, err
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return pulsedefinition.InspectOutput{}, remoteSetupError("pulse.definition.inspect", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	reader := &pulseDefinitionGetAdapter{client: connection.client}
	output, err := pulsedefinition.Inspect(ctx, reader, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	c.writePulseDefinitions(connection.environment, []tableaupulse.Definition{reader.item}, "detail")
	return output, nil
}

func (c *pulseCommands) PullPulseDefinition(ctx context.Context, input pulsedefinition.PullInput) (pulsedefinition.PullOutput, error) {
	input, _, connection, err := c.resolvePulseDefinitionPull(ctx, input)
	if err != nil {
		return pulsedefinition.PullOutput{}, err
	}
	reader := &pulseDefinitionPullReader{client: connection.client}
	return pulsedefinition.Pull(ctx, reader, pulseDefinitionArtifactWriter{manager: artifact.NewPulseDefinitionManager(c.runtime.now)}, input)
}

func (c *pulseCommands) PreparePulseDefinitionPull(ctx context.Context, input pulsedefinition.PullInput) (pulsedefinition.PullInput, batchinput.Target, error) {
	if err := batchinput.Authorize(ctx, batchTargetResolver{runtime: c.runtime}, input.Environment); err != nil {
		return input, batchinput.Target{}, err
	}
	resolved, workspace, connection, err := c.resolvePulseDefinitionPull(ctx, input)
	if err != nil {
		return input, batchinput.Target{}, err
	}
	resolved.LUID = strings.TrimSpace(resolved.LUID)
	item, err := connection.client.GetDefinition(ctx, resolved.LUID)
	if err != nil {
		return input, batchinput.Target{}, batchPreparationError(ctx, resolved.Environment, resolved.Site, err)
	}
	if err := pulsedefinition.PullValidateDefinition(resolved, pulsePullDefinitionMetadata(item)); err != nil {
		return input, batchinput.Target{}, err
	}
	if resolved.Environment == "" || resolved.Site == "" {
		return input, batchinput.Target{}, capabilitySetupError("pulse.definition.pull.preview", "pulse.definition.pull", resolved.Environment, resolved.Site, "Pulse definition artifact requires source environment and site identity.", "Configure a complete Pulse source target before pulling.", nil)
	}
	target, err := acquisitionTarget(ctx, "pulse.definition.pull", artifact.PullPreview{Workspace: resolved.Workspace, Kind: "pulse-definition", Name: item.Name, LUID: item.LUID, ServerOrigin: resolved.ServerOrigin, SiteLUID: resolved.SiteLUID, Overwrite: resolved.Overwrite})
	if err != nil {
		return input, batchinput.Target{}, err
	}
	resolved.Workspace = workspace.Name
	resolved.LUID = item.LUID
	resolved.ExpectedArtifactPath = target.Path
	return resolved, batchinput.Target{WorkspaceID: workspace.ID, WorkspaceRoot: workspace.Root, ResourceKind: "pulse-definition", ResourceID: target.Path}, nil
}

func (c *pulseCommands) resolvePulseDefinitionPull(ctx context.Context, input pulsedefinition.PullInput) (pulsedefinition.PullInput, workspacecore.Record, pulseConnection, error) {
	if err := pulsedefinition.PullValidateInput(input); err != nil {
		return input, workspacecore.Record{}, pulseConnection{}, err
	}
	workspace, err := resolvePullWorkspace(ctx, c.runtime, "pulse.definition.pull", input.Environment, input.Workspace, input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot)
	if err != nil {
		return input, workspace, pulseConnection{}, err
	}
	input.Workspace = workspace.Root
	input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot = workspace.ID, workspace.Root
	input.WorkspaceName = workspace.Name
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return input, workspace, connection, remoteSetupError("pulse.definition.pull", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.SiteLUID = connection.siteLUID
	input.ServerOrigin, err = artifact.NormalizeServerOrigin(connection.environment.URL)
	if err != nil {
		return input, workspace, connection, remoteSetupError("pulse.definition.pull", input.Environment, input.Site, connection.environment, err)
	}
	return input, workspace, connection, nil
}

func (c *pulseCommands) CreatePulseDefinition(ctx context.Context, input pulsedefinition.CreateInput, preview bool) (pulsedefinition.CreateOutput, error) {
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsedefinition.CreateOutput{}, remoteSetupError("pulse.definition.create", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	validator := &pulseDefinitionFieldValidator{schema: connection.schema}
	adapter := &pulseDefinitionMutationAdapter{client: connection.client}
	return pulsedefinition.Create(ctx, validator, adapter, adapter, input, preview)
}

func (c *pulseCommands) UpdatePulseDefinition(ctx context.Context, input pulsedefinition.UpdateInput) (pulsedefinition.UpdateOutput, error) {
	if err := pulsedefinition.UpdateValidateInput(input); err != nil {
		return pulsedefinition.UpdateOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsedefinition.UpdateOutput{}, remoteSetupError("pulse.definition.update", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	admission := &pulseUpdateAdmission{redact: auth.SessionRedactor(connection.session), admitted: make(map[string]struct{})}
	c.updateAdmission = admission
	if err := admission.admit(input.Environment, input.Site, input.LUID, connection.siteLUID, connection.userLUID, connection.environment.URL, c.runtime.configPath); err != nil {
		return pulsedefinition.UpdateOutput{}, err
	}
	for _, option := range []*string{input.Name, input.Description, input.MeasureField} {
		if option != nil {
			if err := admission.admit(*option); err != nil {
				return pulsedefinition.UpdateOutput{}, err
			}
		}
	}
	ctx = tableau.WithCredentialCheck(ctx, admission.recheck)
	ctx = c.runtime.mutationWriteContext(ctx, pulseUpdateOperation, connection.environment, input.Preview)
	out, err := pulsedefinition.Update(ctx, pulseDefinitionUpdateReader{client: connection.client, admission: admission}, &pulseDefinitionFieldValidator{schema: connection.schema, updateAdmission: admission}, connection.client, input)
	return admission.finish(out, err)
}

func (c *pulseCommands) DeletePulseDefinition(ctx context.Context, input pulsedefinition.DeleteInput) (pulsedefinition.DeleteOutput, error) {
	if err := pulsedefinition.DeleteValidateInput(input); err != nil {
		return pulsedefinition.DeleteOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsedefinition.DeleteOutput{}, remoteSetupError("pulse.definition.delete", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	adapter := pulseDefinitionDeleteAdapter{client: connection.client}
	return pulsedefinition.Delete(ctx, adapter, adapter, input)
}

func (c *pulseCommands) ListPulseMetrics(ctx context.Context, input pulsemetric.ListInput) (pulsemetric.ListOutput, error) {
	if err := pulsemetric.ListValidateInput(&input); err != nil {
		return pulsemetric.ListOutput{}, err
	}
	if input.Cursor != "" {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsemetric.ListOutput{}, err
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		if err := pulsemetric.ListValidateContinuation(input); err != nil {
			return pulsemetric.ListOutput{}, err
		}
	}
	if input.Cache {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsemetric.ListOutput{}, capabilitySetupError("pulse.metric.list.cache.setup", "pulse.metric.list", input.Environment, "", "Cache Pulse metric setup failed.", "Verify the selected environment and cache configuration.", err)
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		session, err := c.runtime.cacheStore(environment).OpenResourceRead(ctx, input.Environment, input.Site)
		if err != nil {
			return pulsemetric.ListOutput{}, cacheReadError("pulse.metric.list", input.Environment, input.Site, err)
		}
		defer session.Close()
		reader := &cachePulseListReader{session: session, environment: input.Environment, site: input.Site}
		output, err := pulsemetric.List(ctx, reader, input)
		if err == nil {
			output.Source = cacheReadSource(reader.source)
		}
		return output, err
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return pulsemetric.ListOutput{}, remoteSetupError("pulse.metric.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	reader := &pulseMetricListAdapter{client: connection.client}
	output, err := pulsemetric.List(ctx, reader, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	c.writePulseMetrics(connection.environment, reader.items, "summary")
	return output, nil
}

func (c *pulseCommands) InspectPulseMetric(ctx context.Context, input pulsemetric.InspectInput) (pulsemetric.InspectOutput, error) {
	if err := pulsemetric.InspectValidateInput(input); err != nil {
		return pulsemetric.InspectOutput{}, err
	}
	if input.Cache {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsemetric.InspectOutput{}, capabilitySetupError("pulse.metric.inspect.cache.setup", "pulse.metric.inspect", input.Environment, "", "Cache Pulse metric setup failed.", "Verify the selected environment and cache configuration.", err)
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		reader := &cachePulseMetricGetReader{store: c.runtime.cacheStore(environment), environment: environment.Alias, site: environment.SiteContentURL}
		output, err := pulsemetric.Inspect(ctx, reader, input)
		if err == nil {
			output.Source = reader.source
			output.RequestID = ""
			output.Metric.RequestID = ""
		}
		return output, err
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return pulsemetric.InspectOutput{}, remoteSetupError("pulse.metric.inspect", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	reader := &pulseMetricGetAdapter{client: connection.client}
	output, err := pulsemetric.Inspect(ctx, reader, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	c.writePulseMetrics(connection.environment, []tableaupulse.Metric{reader.item}, "detail")
	return output, nil
}

func (c *pulseCommands) ForkPulseMetric(ctx context.Context, input pulsemetric.ForkInput, preview bool) (pulsemetric.ForkOutput, error) {
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsemetric.ForkOutput{}, remoteSetupError("pulse.metric.fork", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site, input.SiteLUID = connection.environment.Alias, connection.environment.SiteContentURL, connection.siteLUID
	adapter := &pulseMetricMutationAdapter{client: connection.client, schema: connection.schema}
	return pulsemetric.Fork(ctx, adapter, adapter, adapter, input, preview)
}

func (c *pulseCommands) ListPulseMetricFollowers(ctx context.Context, input pulsemetric.FollowersInput) (pulsemetric.FollowersOutput, error) {
	if err := pulsemetric.FollowersValidateInput(input); err != nil {
		return pulsemetric.FollowersOutput{}, err
	}
	if input.Cache {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return pulsemetric.FollowersOutput{}, capabilitySetupError("pulse.metric.followers.cache.setup", "pulse.metric.followers", input.Environment, "", "Cache Pulse follower setup failed.", "Verify the selected environment and cache configuration.", err)
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
		reader := &cachePulseFollowerReader{store: c.runtime.cacheStore(environment), environment: environment.Alias, site: environment.SiteContentURL}
		output, err := pulsemetric.Followers(ctx, reader, input)
		if err == nil {
			output.Source = reader.source
			output.RequestID = ""
		}
		return output, err
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return pulsemetric.FollowersOutput{}, remoteSetupError("pulse.metric.followers", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	reader := &pulseFollowerAdapter{pulseMetricGetAdapter: &pulseMetricGetAdapter{client: connection.client}}
	output, err := pulsemetric.Followers(ctx, reader, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	if err := c.writePulseFollowers(ctx, connection.environment, output.MetricLUID, output.Subscriptions); err != nil {
		output.Warnings = append(output.Warnings, "The live follower snapshot could not be cached; the previous cached snapshot was preserved.")
	}
	return output, nil
}

func (c *pulseCommands) FollowPulseMetric(ctx context.Context, input pulsemetric.FollowInput, preview bool) (pulsemetric.FollowOutput, error) {
	principalCapability := "admin.user.inspect"
	if input.GroupLUID != "" {
		principalCapability = "admin.group.inspect"
	}
	if err := c.runtime.checkManagedCapability(principalCapability); err != nil {
		return pulsemetric.FollowOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsemetric.FollowOutput{}, remoteSetupError("pulse.metric.follow", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	adapter := &pulseFollowerAdapter{pulseMetricGetAdapter: &pulseMetricGetAdapter{client: connection.client}, adminClient: connection.adminClient, checkCapability: c.runtime.checkManagedCapability}
	return pulsemetric.Follow(ctx, adapter, adapter, input, preview)
}

func (c *pulseCommands) UnfollowPulseMetric(ctx context.Context, input pulsemetric.UnfollowInput, preview bool) (pulsemetric.UnfollowOutput, error) {
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsemetric.UnfollowOutput{}, remoteSetupError("pulse.metric.unfollow", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	adapter := &pulseFollowerAdapter{pulseMetricGetAdapter: &pulseMetricGetAdapter{client: connection.client}}
	return pulsemetric.Unfollow(ctx, adapter, connection.client, input, preview)
}

func (c *pulseCommands) DeletePulseMetric(ctx context.Context, input pulsemetric.DeleteInput) (pulsemetric.DeleteOutput, error) {
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsemetric.DeleteOutput{}, remoteSetupError("pulse.metric.delete", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	adapter := &pulseMetricGetAdapter{client: connection.client}
	return pulsemetric.Delete(ctx, adapter, adapter, input)
}

type pulseDefinitionListAdapter struct {
	client *tableaupulse.Client
	items  []tableaupulse.Definition
}

func (a *pulseDefinitionListAdapter) ListDefinitions(ctx context.Context, request pulsedefinition.ListPageRequest) (pulsedefinition.ListPage, error) {
	page, err := a.client.ListDefinitions(ctx, tableaupulse.PageRequest{PageSize: request.PageSize, PageToken: request.PageToken})
	if err != nil {
		return pulsedefinition.ListPage{}, err
	}
	a.items = append(a.items, page.Definitions...)
	items := make([]pulsedefinition.ListDefinition, len(page.Definitions))
	for index, item := range page.Definitions {
		items[index] = definitionListItem(item)
	}
	return pulsedefinition.ListPage{Definitions: items, NextPageToken: page.NextPageToken, RequestID: page.TableauRequestID}, nil
}

type pulseDefinitionGetAdapter struct {
	client *tableaupulse.Client
	item   tableaupulse.Definition
}

func (a *pulseDefinitionGetAdapter) GetDefinition(ctx context.Context, luid string) (pulsedefinition.Definition, error) {
	item, err := a.client.GetDefinition(ctx, luid)
	if err != nil {
		return pulsedefinition.Definition{}, err
	}
	a.item = item
	return definitionGetItem(item)
}

// A measure update can round-trip provider settings that inspect only displays.
type pulseDefinitionUpdateReader struct {
	client    *tableaupulse.Client
	admission *pulseUpdateAdmission
}

func (r pulseDefinitionUpdateReader) GetDefinition(ctx context.Context, id string) (pulsedefinition.Definition, error) {
	saved, err := r.client.GetDefinition(ctx, id)
	if err != nil {
		return pulsedefinition.Definition{}, err
	}
	// Go merges repeated objects when decoding into a struct and replaces them
	// when decoding into a map. An update requires one unambiguous definition.
	source := bytes.NewReader(saved.Configuration)
	keys := json.NewDecoder(source)
	keys.UseNumber()
	if err := jsoncheck.UniqueKeys(keys, 0); err != nil {
		// The parser error may quote provider data, including a protected key.
		return pulsedefinition.Definition{}, errors.New("Pulse update requires valid definition JSON with unique object keys")
	}
	source.Reset(saved.Configuration)
	result := definitionObservation(saved)
	decoder := json.NewDecoder(source)
	decoder.UseNumber()
	if err := decoder.Decode(&result.Configuration); err != nil {
		return pulsedefinition.Definition{}, fmt.Errorf("decode saved Pulse definition for update: %w", err)
	}
	if err := r.admission.configuration(result.Configuration); err != nil {
		return pulsedefinition.Definition{}, err
	}
	if err := r.admission.admit(result.RequestID); err != nil {
		return pulsedefinition.Definition{}, err
	}
	return result, nil
}

type pulseDefinitionPullReader struct{ client *tableaupulse.Client }

func pulsePullDefinitionMetadata(item tableaupulse.Definition) pulsedefinition.PullDefinition {
	return pulsedefinition.PullDefinition{LUID: item.LUID, Name: item.Name, DatasourceLUID: item.DatasourceLUID, Configuration: append([]byte(nil), item.Configuration...), RequestID: item.TableauRequestID}
}

func (r *pulseDefinitionPullReader) GetDefinition(ctx context.Context, luid string) (pulsedefinition.PullDefinition, error) {
	item, err := r.client.GetDefinition(ctx, luid)
	if err != nil {
		return pulsedefinition.PullDefinition{}, err
	}
	result := pulsePullDefinitionMetadata(item)
	totalBytes := len(item.Configuration)
	seenIDs, seenTokens := map[string]bool{}, map[string]bool{"": true}
	token := ""
	for pageNumber := 0; pageNumber < 100; pageNumber++ {
		page, err := r.client.ListMetrics(ctx, luid, tableaupulse.PageRequest{PageSize: 100, PageToken: token})
		if err != nil {
			return result, err
		}
		if len(page.Metrics) > 100 {
			return result, errors.New("Pulse metric page exceeded its requested bound")
		}
		ids := make([]string, len(page.Metrics))
		requested := make(map[string]bool, len(page.Metrics))
		for i, summary := range page.Metrics {
			if summary.LUID == "" || seenIDs[summary.LUID] || summary.DefinitionLUID != luid {
				return result, errors.New("Pulse metric inventory contains a duplicate or mismatched identity")
			}
			seenIDs[summary.LUID] = true
			ids[i], requested[summary.LUID] = summary.LUID, true
		}
		byID := make(map[string]tableaupulse.Metric, len(ids))
		if len(ids) > 0 {
			metrics, err := r.client.BatchGetMetrics(ctx, ids)
			if err != nil {
				return result, err
			}
			if len(metrics) != len(ids) {
				return result, errors.New("Pulse metric detail batch did not return the complete requested inventory")
			}
			for _, metric := range metrics {
				if !requested[metric.LUID] || byID[metric.LUID].LUID != "" {
					return result, errors.New("Pulse metric detail batch contains an unexpected or duplicate identity")
				}
				if metric.DefinitionLUID != luid {
					return result, errors.New("Pulse metric changed definition while pulling")
				}
				byID[metric.LUID] = metric
			}
		}
		for _, summary := range page.Metrics {
			metric := byID[summary.LUID]
			if summary.DefaultKnown && metric.DefaultKnown && summary.IsDefault != metric.IsDefault {
				// Leave the inventory incomplete when the two reads disagree.
				return result, nil
			}
			specification, err := json.Marshal(metric.Specification)
			if err != nil {
				return result, err
			}
			totalBytes += len(specification) + len(metric.LUID) + len(luid) + 128
			if totalBytes > artifact.MaxPulseBundleBytes {
				return result, errors.New("Pulse bundle exceeds its 32 MiB bound; no artifact was written")
			}
			result.Metrics = append(result.Metrics, pulsedefinition.PullMetric{LUID: metric.LUID, DefinitionLUID: luid, IsDefault: summary.IsDefault || metric.IsDefault, Specification: specification})
		}
		if page.NextPageToken == "" {
			result.MetricsComplete = true
			return result, nil
		}
		if seenTokens[page.NextPageToken] || strings.TrimSpace(page.NextPageToken) == "" {
			return result, errors.New("Pulse metric inventory repeated its continuation token")
		}
		seenTokens[page.NextPageToken] = true
		token = page.NextPageToken
	}
	return result, errors.New("Pulse metric inventory exceeded 100 pages; no bundle was written")
}

type pulseDefinitionArtifactWriter struct {
	manager *artifact.PulseDefinitionManager
}

func (w pulseDefinitionArtifactWriter) WriteDefinition(ctx context.Context, input pulsedefinition.PullArtifact) (pulsedefinition.PullArtifactResult, error) {
	data, err := encodePulseDefinitionBundle(input)
	if err != nil {
		return pulsedefinition.PullArtifactResult{}, err
	}
	result, err := w.manager.Pull(ctx, artifact.PulseDefinitionPull{
		Workspace: input.Workspace, Configuration: input.Configuration, Bundle: data, Overwrite: input.Overwrite,
		ExpectedWorkspaceID: input.ExpectedWorkspaceID, ExpectedPath: input.ExpectedPath,
		Metadata: artifact.PulseDefinitionMetadata{Kind: "pulse-definition", Name: input.Name, TableauID: input.DefinitionLUID, DatasourceLUID: input.DatasourceLUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: input.Environment, SourceSite: input.Site},
	})
	if err != nil {
		return pulsedefinition.PullArtifactResult{}, err
	}
	return pulsedefinition.PullArtifactResult{Path: result.WorkspaceRelativePath, CanonicalPath: result.CanonicalPath, BaselineFingerprint: result.BaselineFingerprint, Warnings: result.Warnings}, nil
}

func encodePulseDefinitionBundle(input pulsedefinition.PullArtifact) ([]byte, error) {
	bundle := artifact.PulseBundle{Version: 1, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, DefinitionLUID: input.DefinitionLUID, DatasourceReferences: []string{input.DatasourceLUID}, Definition: input.Configuration, Metrics: make([]artifact.PulseBundleMetric, len(input.Metrics))}
	for i, metric := range input.Metrics {
		bundle.Metrics[i] = artifact.PulseBundleMetric{LUID: metric.LUID, DefinitionLUID: metric.DefinitionLUID, IsDefault: metric.IsDefault, Specification: metric.Specification}
	}
	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

type pulseDefinitionMutationAdapter struct{ client *tableaupulse.Client }

func (a *pulseDefinitionMutationAdapter) FindDefinitions(ctx context.Context, datasourceLUID string) ([]pulsedefinition.CreateCandidate, error) {
	result := []pulsedefinition.CreateCandidate{}
	seenIDs := map[string]bool{}
	seenTokens := map[string]bool{}
	token := ""
	for pageNumber := 0; pageNumber < 100; pageNumber++ {
		page, err := a.client.ListDefinitions(ctx, tableaupulse.PageRequest{PageSize: 100, PageToken: token})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Definitions {
			if seenIDs[item.LUID] {
				return nil, errors.New("Pulse definition collision scan returned a duplicate definition identity")
			}
			seenIDs[item.LUID] = true
			if item.DatasourceLUID == datasourceLUID {
				result = append(result, pulsedefinition.CreateCandidate{LUID: item.LUID, Name: item.Name, MeasureField: item.MeasureField, Aggregation: item.Aggregation, TimeDimension: item.TimeDimension, Temporality: item.Temporality, RunningTotal: item.RunningTotal, FixedFilters: item.FixedFilters, FixedFiltersKnown: item.FixedFiltersKnown})
			}
		}
		if page.NextPageToken == "" {
			return result, nil
		}
		if seenTokens[page.NextPageToken] || strings.TrimSpace(page.NextPageToken) == "" {
			return nil, errors.New("Pulse definition collision scan returned an invalid or repeated continuation token")
		}
		seenTokens[page.NextPageToken] = true
		token = page.NextPageToken
	}
	return nil, errors.New("Pulse definition collision scan exceeded 100 pages")
}

type pulseDefinitionDeleteAdapter struct{ client *tableaupulse.Client }

func (a pulseDefinitionDeleteAdapter) GetDefinition(ctx context.Context, luid string) (pulsedefinition.Definition, error) {
	item, err := a.client.GetDefinition(ctx, luid)
	return definitionObservation(item), err
}

func (a pulseDefinitionDeleteAdapter) DeleteDefinition(ctx context.Context, luid string) (pulsedefinition.DeleteResult, error) {
	item, err := a.client.DeleteDefinition(ctx, luid)
	return pulsedefinition.DeleteResult{Status: item.Status, DefinitionLUID: item.LUID, HTTPStatus: item.HTTPStatus, TableauRequestID: item.TableauRequestID}, err
}

func (a *pulseDefinitionMutationAdapter) CreateDefinition(ctx context.Context, request pulsedefinition.CreateRequest) (pulsedefinition.CreateResult, error) {
	result, err := a.client.CreateDefinition(ctx, request)
	return pulsedefinition.CreateResult{Status: result.Status, DefinitionLUID: result.DefinitionLUID, DefaultMetricLUID: result.DefaultMetricLUID, DefaultMetricStatus: result.DefaultMetricStatus, TableauRequestID: result.TableauRequestID, PollRequestID: result.PollRequestID}, err
}

type pulseDefinitionFieldValidator struct {
	updateAdmission *pulseUpdateAdmission
	schema          *resourcedatasource.SchemaAdapter
}

func (v *pulseDefinitionFieldValidator) ResolveDefinitionFields(ctx context.Context, references pulsedefinition.CreateFieldReferences) (pulsedefinition.CreateFieldReferences, error) {
	schema, err := v.schema.ReadDatasourceSchema(ctx, references.DatasourceLUID)
	if err != nil {
		return references, err
	}
	dimensionEnd := 2 + len(references.AllowedDimensions)
	selectors := make([]string, 0, dimensionEnd+len(references.FilterFields))
	selectors = append(selectors, references.MeasureField, references.TimeDimension)
	selectors = append(selectors, references.AllowedDimensions...)
	selectors = append(selectors, references.FilterFields...)
	resolved, err := fieldcatalog.ResolveFields(schema.Fields, selectors)
	if err != nil {
		return references, err
	}
	if a := v.updateAdmission; a != nil {
		// Only resolved fields are used in the request or suitability diagnostics.
		for _, field := range resolved {
			if err := a.admit(field.ID, field.Role, field.DataType, field.ExclusionReason); err != nil {
				return references, err
			}
		}
	}
	if err := validatePulseMeasure(resolved[0], references.Aggregation); err != nil {
		return references, fmt.Errorf("measure field: %w", err)
	}
	if err := validatePulseField(resolved[1], "date"); err != nil {
		return references, fmt.Errorf("time dimension: %w", err)
	}
	references.MeasureField, references.TimeDimension = resolved[0].ID, resolved[1].ID
	references.AllowedDimensions = make([]string, dimensionEnd-2)
	for i, field := range resolved[2:dimensionEnd] {
		if err := validatePulseField(field, "dimension"); err != nil {
			return references, fmt.Errorf("allowed dimension %q: %w", field.ID, err)
		}
		references.AllowedDimensions[i] = field.ID
	}
	references.FilterFields = make([]string, len(resolved)-dimensionEnd)
	for i, field := range resolved[dimensionEnd:] {
		if err := validatePulseField(field, "dimension"); err != nil {
			return references, fmt.Errorf("fixed filter field %q: %w", field.ID, err)
		}
		references.FilterFields[i] = field.ID
	}
	return references, nil
}

func validatePulseMeasure(measure fieldcatalog.Field, aggregation string) error {
	measureRoles := []string{"measure"}
	if aggregation == "AGGREGATION_COUNT" || aggregation == "AGGREGATION_COUNT_DISTINCT" {
		measureRoles = append(measureRoles, "dimension")
	}
	if err := validatePulseField(measure, measureRoles...); err != nil {
		return err
	}
	if measure.RequiresUserAggregation && aggregation != "AGGREGATION_USER" {
		return fmt.Errorf("field %q is already aggregated; use --aggregation USER", measure.ID)
	}
	if !measure.RequiresUserAggregation && aggregation == "AGGREGATION_USER" {
		return fmt.Errorf("field %q does not support USER aggregation", measure.ID)
	}
	if (aggregation == "AGGREGATION_SUM" || aggregation == "AGGREGATION_AVERAGE") && !numericPulseType(measure.DataType) {
		return fmt.Errorf("field %q has nonnumeric datatype %q for %s", measure.ID, measure.DataType, aggregation)
	}
	return nil
}

func validatePulseField(field fieldcatalog.Field, roles ...string) error {
	id := field.ID
	if field.Excluded || field.Role == "excluded" {
		if field.ExclusionReason == "table_calc" && len(roles) > 0 && roles[0] == "measure" {
			return fmt.Errorf("field %q is a table calculation; table calculations cannot be used as Pulse measures", id)
		}
		return fmt.Errorf("field %q is excluded: %s", id, field.ExclusionReason)
	}
	for _, role := range roles {
		if field.Role == role {
			return nil
		}
	}
	return fmt.Errorf("field %q has role %q, expected %q", id, field.Role, strings.Join(roles, " or "))
}

func numericPulseType(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "NUMBER", "INTEGER", "INT", "LONG", "REAL", "FLOAT", "DOUBLE", "DECIMAL", "NUMERIC", "CURRENCY":
		return true
	default:
		return false
	}
}

type pulseMetricListAdapter struct {
	client *tableaupulse.Client
	items  []tableaupulse.Metric
}

func (a *pulseMetricListAdapter) ListMetrics(ctx context.Context, definitionLUID string, request pulsemetric.ListPageRequest) (pulsemetric.ListPage, error) {
	page, err := a.client.ListMetrics(ctx, definitionLUID, tableaupulse.PageRequest{PageSize: request.PageSize, PageToken: request.PageToken})
	if err != nil {
		return pulsemetric.ListPage{}, err
	}
	a.items = append(a.items, page.Metrics...)
	items := make([]pulsemetric.ListMetric, len(page.Metrics))
	for index, item := range page.Metrics {
		items[index] = metricListItem(item)
	}
	return pulsemetric.ListPage{Metrics: items, NextPageToken: page.NextPageToken, RequestID: page.TableauRequestID}, nil
}

type pulseMetricGetAdapter struct {
	client *tableaupulse.Client
	item   tableaupulse.Metric
}

func (a *pulseMetricGetAdapter) GetMetric(ctx context.Context, luid string) (pulsemetric.Metric, error) {
	item, err := a.client.GetMetric(ctx, luid)
	if err != nil {
		return pulsemetric.Metric{}, err
	}
	a.item = item
	return metricGetItem(item), nil
}

type pulseMetricMutationAdapter struct {
	client *tableaupulse.Client
	schema *resourcedatasource.SchemaAdapter
}

func (a *pulseMetricMutationAdapter) GetMetric(ctx context.Context, luid string) (pulsemetric.Metric, error) {
	item, err := a.client.GetMetric(ctx, luid)
	if err != nil {
		return pulsemetric.Metric{}, err
	}
	// Fork takes its own copy before editing the specification.
	return pulsemetric.Metric{LUID: item.LUID, DefinitionLUID: item.DefinitionLUID, SiteLUID: item.SiteLUID, Specification: item.Specification}, nil
}

func (a *pulseMetricMutationAdapter) ResolveFilterFields(ctx context.Context, datasource string, selectors []string) ([]string, error) {
	schema, err := a.schema.ReadDatasourceSchema(ctx, datasource)
	if err != nil {
		return nil, err
	}
	fields, err := fieldcatalog.ResolveFields(schema.Fields, selectors)
	if err != nil {
		return nil, err
	}
	resolved := make([]string, len(fields))
	for i, field := range fields {
		if field.Excluded || field.Role != "dimension" {
			return nil, fmt.Errorf("field %q is not an eligible Pulse dimension", field.ID)
		}
		resolved[i] = field.ID
	}
	return resolved, nil
}

func (a *pulseMetricGetAdapter) DeleteMetric(ctx context.Context, luid string) (pulsemetric.DeleteResult, error) {
	item, err := a.client.DeleteMetric(ctx, luid)
	return pulsemetric.DeleteResult{Status: item.Status, MetricLUID: item.LUID, HTTPStatus: item.HTTPStatus, TableauRequestID: item.TableauRequestID}, err
}

func (a *pulseMetricMutationAdapter) GetDefinition(ctx context.Context, luid string) (pulsemetric.ForkDefinition, error) {
	item, err := a.client.GetDefinition(ctx, luid)
	if err != nil {
		return pulsemetric.ForkDefinition{}, err
	}
	return pulsemetric.ForkDefinition{LUID: item.LUID, DatasourceLUID: item.DatasourceLUID, AllowedDimensions: append([]string(nil), item.AllowedDimensions...), AllowedGranularities: append([]string(nil), item.AllowedGranularities...), FixedFilters: append([]any(nil), item.FixedFilters...), FixedFiltersKnown: item.FixedFiltersKnown}, nil
}

func (a *pulseMetricMutationAdapter) GetOrCreateMetric(ctx context.Context, request pulsemetric.ForkCreateRequest) (pulsemetric.ForkCreateResult, error) {
	result, err := a.client.GetOrCreateMetric(ctx, tableaupulse.GetOrCreateRequest{DefinitionLUID: request.DefinitionLUID, Specification: request.Specification})
	return pulsemetric.ForkCreateResult{MetricLUID: result.MetricLUID, MetricName: result.MetricName, Created: result.Created, RequestID: result.TableauRequestID}, err
}

func (a *pulseMetricMutationAdapter) ReconcileMetric(ctx context.Context, expected pulsemetric.ForkExpectedMetric) (pulsemetric.ForkReconciliation, error) {
	result, err := a.client.ReconcileMetric(ctx, tableaupulse.ExpectedMetric{MetricLUID: expected.MetricLUID, DefinitionLUID: expected.DefinitionLUID, DatasourceLUID: expected.DatasourceLUID, SiteLUID: expected.SiteLUID, Specification: expected.Specification})
	return pulsemetric.ForkReconciliation{Status: result.Status, Attempts: result.Attempts, OwnershipVerified: result.OwnershipVerified, RequestID: result.TableauRequestID, SpecificationVerified: result.SpecificationVerified, SavedSpecification: result.Metric.Specification, MetricRequestID: result.Metric.TableauRequestID, DefinitionRequestID: result.Definition.TableauRequestID, SavedDefinition: pulsemetric.ForkSavedDefinition{LUID: result.Definition.LUID, Name: result.Definition.Name, DatasourceLUID: result.Definition.DatasourceLUID}}, err
}

type pulseFollowerAdapter struct {
	*pulseMetricGetAdapter
	checkCapability func(string) error
	adminClient     *tableauadmin.Client
}

func (a *pulseFollowerAdapter) ResolveMetric(ctx context.Context, luid string) (pulsemetric.FollowMetric, error) {
	item, err := a.client.GetMetric(ctx, luid)
	if err != nil {
		return pulsemetric.FollowMetric{}, err
	}
	return pulsemetric.FollowMetric{LUID: item.LUID}, nil
}

func (a *pulseFollowerAdapter) ResolveUser(ctx context.Context, luid string) (pulsemetric.FollowUser, error) {
	if a.checkCapability != nil {
		if err := a.checkCapability("admin.user.inspect"); err != nil {
			return pulsemetric.FollowUser{}, err
		}
	}
	item, err := a.adminClient.GetUser(ctx, luid)
	if err != nil {
		return pulsemetric.FollowUser{}, err
	}
	return pulsemetric.FollowUser{LUID: item.LUID}, nil
}

func (a *pulseFollowerAdapter) ResolveGroup(ctx context.Context, luid string) (pulsemetric.FollowGroup, error) {
	if a.checkCapability != nil {
		if err := a.checkCapability("admin.group.inspect"); err != nil {
			return pulsemetric.FollowGroup{}, err
		}
	}
	if _, err := a.adminClient.ListGroupUsers(ctx, luid, tableauadmin.PageRequest{PageNumber: 1, PageSize: 1}); err != nil {
		return pulsemetric.FollowGroup{}, err
	}
	return pulsemetric.FollowGroup{LUID: luid}, nil
}

func (a *pulseFollowerAdapter) ListSubscriptions(ctx context.Context, metricLUID string) ([]pulsemetric.Subscription, error) {
	items, err := a.client.ListSubscriptions(ctx, metricLUID)
	if err != nil {
		return nil, err
	}
	result := make([]pulsemetric.Subscription, len(items))
	for index, item := range items {
		result[index] = pulsemetric.Subscription{LUID: item.LUID, MetricLUID: item.MetricLUID, FollowerType: item.FollowerType, FollowerLUID: item.FollowerLUID, FollowerName: item.FollowerName, RequestID: item.TableauRequestID}
	}
	return result, nil
}

func (a *pulseFollowerAdapter) CreateSubscription(ctx context.Context, request pulsemetric.FollowCreateRequest) (pulsemetric.FollowCreateResult, error) {
	result, err := a.client.CreateSubscription(ctx, tableaupulse.CreateSubscriptionRequest{MetricLUID: request.MetricLUID, FollowerType: request.FollowerType, FollowerLUID: request.FollowerLUID})
	return pulsemetric.FollowCreateResult{Status: result.Status, SubscriptionLUID: result.SubscriptionLUID, RequestID: result.TableauRequestID}, err
}

func definitionListItem(item tableaupulse.Definition) pulsedefinition.ListDefinition {
	return pulsedefinition.ListDefinition{LUID: item.LUID, Name: item.Name, Description: item.Description, DatasourceLUID: item.DatasourceLUID, MeasureField: item.MeasureField, Aggregation: item.Aggregation, TimeDimension: item.TimeDimension, AllowedDimensions: append([]string(nil), item.AllowedDimensions...)}
}

// Pulse configurations and specifications may contain numbers outside float64 precision.
func decodePulseJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after Pulse JSON value")
	}
	return nil
}

func definitionGetItem(item tableaupulse.Definition) (pulsedefinition.Definition, error) {
	configuration := map[string]any{}
	if len(item.Configuration) != 0 {
		if err := decodePulseJSON(item.Configuration, &configuration); err != nil {
			return pulsedefinition.Definition{}, fmt.Errorf("decode Pulse definition configuration: %w", err)
		}
	}
	result := definitionObservation(item)
	result.Configuration = configuration
	return result, nil
}

// definitionObservation preserves facts without imposing inspect's decoding contract on deletion.
func definitionObservation(item tableaupulse.Definition) pulsedefinition.Definition {
	return pulsedefinition.Definition{LUID: item.LUID, Name: item.Name, Description: item.Description, DatasourceLUID: item.DatasourceLUID, MeasureField: item.MeasureField, Aggregation: item.Aggregation, TimeDimension: item.TimeDimension, RunningTotal: item.RunningTotal, Temporality: item.Temporality, AllowedDimensions: append([]string(nil), item.AllowedDimensions...), AllowedGranularities: append([]string(nil), item.AllowedGranularities...), RequestID: item.TableauRequestID}
}

func metricListItem(item tableaupulse.Metric) pulsemetric.ListMetric {
	metric := pulsemetric.ListMetric{LUID: item.LUID, Name: item.Name, DefinitionLUID: item.DefinitionLUID, Specification: cloneJSONMap(item.Specification)}
	if item.DefaultKnown {
		metric.IsDefault = new(item.IsDefault)
	}
	return metric
}

func metricGetItem(item tableaupulse.Metric) pulsemetric.Metric {
	return pulsemetric.Metric{LUID: item.LUID, Name: item.Name, DefinitionLUID: item.DefinitionLUID, SiteLUID: item.SiteLUID, IsDefault: item.IsDefault, DefaultKnown: item.DefaultKnown, Specification: cloneJSONMap(item.Specification), Configuration: append([]byte(nil), item.Configuration...), RequestID: item.TableauRequestID}
}

type cachePulseListReader struct {
	session     *cache.ResourceReadSession
	environment string
	site        string
	source      cache.ResourceResult
}

func (r *cachePulseListReader) readPage(ctx context.Context, query cache.ResourceQuery) (cache.ResourceResult, error) {
	query.Environment, query.Site = r.environment, r.site
	page, err := r.session.ReadResources(ctx, query)
	if err != nil {
		return cache.ResourceResult{}, err
	}
	// Scope metadata is fixed by the snapshot, but freshness is page-local.
	previous := r.source
	r.source = page
	r.source.Entries = nil
	r.source.Stale = previous.Stale || page.Stale
	if previous.NewestObserved.After(page.NewestObserved) {
		r.source.NewestObserved = previous.NewestObserved
	}
	return page, nil
}

func (r *cachePulseListReader) ListDefinitions(ctx context.Context, request pulsedefinition.ListPageRequest) (pulsedefinition.ListPage, error) {
	offset, err := pulseCacheOffset(request.PageToken)
	if err != nil {
		return pulsedefinition.ListPage{}, err
	}
	result, err := r.readPage(ctx, cache.ResourceQuery{Kind: pulseDefinitionKind, Offset: offset, Limit: request.PageSize})
	if err != nil {
		return pulsedefinition.ListPage{}, cacheReadError("pulse.definition.list", r.environment, r.site, err)
	}
	items := make([]pulsedefinition.ListDefinition, len(result.Entries))
	for index, entry := range result.Entries {
		var item tableaupulse.Definition
		if err := decodePulseJSON(entry.Payload, &item); err != nil {
			return pulsedefinition.ListPage{}, fmt.Errorf("decode cache Pulse definition %q: %w", entry.LUID, err)
		}
		items[index] = definitionListItem(item)
	}
	return pulsedefinition.ListPage{Definitions: items, NextPageToken: nextPulseCacheOffset(offset, len(items), result.Total)}, nil
}

type cachePulseDefinitionGetReader struct {
	store       *cache.Store
	environment string
	site        string
	source      *readsource.Metadata
}

func (r *cachePulseDefinitionGetReader) GetDefinition(ctx context.Context, luid string) (pulsedefinition.Definition, error) {
	result, err := r.store.ReadResources(ctx, cache.ResourceQuery{Environment: r.environment, Site: r.site, Kind: pulseDefinitionKind, LUID: luid, Limit: 1})
	if err != nil {
		return pulsedefinition.Definition{}, cacheReadError("pulse.definition.inspect", r.environment, r.site, err)
	}
	r.source = cacheRecordSource(result, result.Entries[0])
	var item tableaupulse.Definition
	if err := decodePulseJSON(result.Entries[0].Payload, &item); err != nil {
		return pulsedefinition.Definition{}, fmt.Errorf("decode cache Pulse definition %q: %w", luid, err)
	}
	item.TableauRequestID = ""
	return definitionGetItem(item)
}

func (r *cachePulseListReader) ListMetrics(ctx context.Context, definitionLUID string, request pulsemetric.ListPageRequest) (pulsemetric.ListPage, error) {
	offset, err := pulseCacheOffset(request.PageToken)
	if err != nil {
		return pulsemetric.ListPage{}, err
	}
	result, err := r.readPage(ctx, cache.ResourceQuery{Kind: pulseMetricKind, ProjectPath: definitionLUID, Offset: offset, Limit: request.PageSize})
	if err != nil {
		return pulsemetric.ListPage{}, cacheReadError("pulse.metric.list", r.environment, r.site, err)
	}
	items := make([]pulsemetric.ListMetric, len(result.Entries))
	for index, entry := range result.Entries {
		var item tableaupulse.Metric
		if err := decodePulseJSON(entry.Payload, &item); err != nil {
			return pulsemetric.ListPage{}, fmt.Errorf("decode cache Pulse metric %q: %w", entry.LUID, err)
		}
		items[index] = metricListItem(item)
	}
	return pulsemetric.ListPage{Metrics: items, NextPageToken: nextPulseCacheOffset(offset, len(items), result.Total)}, nil
}

type cachePulseMetricGetReader struct {
	store       *cache.Store
	environment string
	site        string
	source      *readsource.Metadata
}

func (r *cachePulseMetricGetReader) GetMetric(ctx context.Context, luid string) (pulsemetric.Metric, error) {
	result, err := r.store.ReadResources(ctx, cache.ResourceQuery{Environment: r.environment, Site: r.site, Kind: pulseMetricKind, LUID: luid, Limit: 1})
	if err != nil {
		return pulsemetric.Metric{}, cacheReadError("pulse.metric.inspect", r.environment, r.site, err)
	}
	r.source = cacheRecordSource(result, result.Entries[0])
	var item tableaupulse.Metric
	if err := decodePulseJSON(result.Entries[0].Payload, &item); err != nil {
		return pulsemetric.Metric{}, fmt.Errorf("decode cache Pulse metric %q: %w", luid, err)
	}
	item.TableauRequestID = ""
	return metricGetItem(item), nil
}

type cachePulseFollowerReader struct {
	store       *cache.Store
	environment string
	site        string
	source      *readsource.Metadata
	snapshot    *pulseFollowerSnapshot
}

func (r *cachePulseFollowerReader) GetMetric(ctx context.Context, luid string) (pulsemetric.Metric, error) {
	result, err := r.store.ReadResources(ctx, cache.ResourceQuery{Environment: r.environment, Site: r.site, Kind: pulseFollowerSnapshotKind, LUID: luid, Limit: 1})
	if err != nil {
		return pulsemetric.Metric{}, cacheReadError("pulse.metric.followers", r.environment, r.site, err)
	}
	r.source = cacheRecordSource(result, result.Entries[0])
	var snapshot pulseFollowerSnapshot
	if err := json.Unmarshal(result.Entries[0].Payload, &snapshot); err != nil {
		return pulsemetric.Metric{}, fmt.Errorf("decode cache Pulse follower snapshot: %w", err)
	}
	if snapshot.Version != 1 || snapshot.MetricLUID != luid || snapshot.Subscriptions == nil {
		return pulsemetric.Metric{}, errors.New("cache Pulse follower snapshot is incomplete or has an unsupported version; run the exact follower command without --cache to replace it")
	}
	r.snapshot = &snapshot
	return pulsemetric.Metric{LUID: snapshot.MetricLUID}, nil
}

func (r *cachePulseFollowerReader) ListSubscriptions(ctx context.Context, metricLUID string) ([]pulsemetric.Subscription, error) {
	items := make([]pulsemetric.Subscription, len(r.snapshot.Subscriptions))
	copy(items, r.snapshot.Subscriptions)
	return items, nil
}

func (c *pulseCommands) writePulseDefinitions(environment config.Environment, items []tableaupulse.Definition, coverage string) {
	observedAt := c.runtime.now().UTC()
	entries := make([]cache.ResourceEntry, 0, len(items))
	for _, item := range items {
		entry, err := resourceEntry(environment.Alias, environment.SiteContentURL, pulseDefinitionKind, item.LUID, item.Name, "", "", coverage, observedAt, item)
		if err == nil {
			entries = append(entries, entry)
		}
	}
	writeThrough(c.runtime.cacheStore(environment), entries)
}

func (c *pulseCommands) writePulseMetrics(environment config.Environment, items []tableaupulse.Metric, coverage string) {
	observedAt := c.runtime.now().UTC()
	entries := make([]cache.ResourceEntry, 0, len(items))
	for _, item := range items {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = item.LUID
		}
		entry, err := resourceEntry(environment.Alias, environment.SiteContentURL, pulseMetricKind, item.LUID, name, item.DefinitionLUID, "", coverage, observedAt, item)
		if err == nil {
			entries = append(entries, entry)
		}
	}
	writeThrough(c.runtime.cacheStore(environment), entries)
}

type pulseFollowerSnapshot struct {
	Version       int                        `json:"version"`
	MetricLUID    string                     `json:"metric_luid"`
	Subscriptions []pulsemetric.Subscription `json:"subscriptions"`
}

func (c *pulseCommands) writePulseFollowers(ctx context.Context, environment config.Environment, metricLUID string, items []pulsemetric.Subscription) error {
	observedAt := c.runtime.now().UTC()
	snapshot := pulseFollowerSnapshot{Version: 1, MetricLUID: metricLUID, Subscriptions: items}
	entry, err := resourceEntry(environment.Alias, environment.SiteContentURL, pulseFollowerSnapshotKind, metricLUID, metricLUID, "", "", "detail", observedAt, snapshot)
	if err != nil {
		return err
	}
	return c.runtime.cacheStore(environment).UpsertResources(ctx, []cache.ResourceEntry{entry})
}

func pulseCacheOffset(token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(token)
	if err != nil || offset < 0 {
		return 0, errors.New("invalid cache continuation token")
	}
	return offset, nil
}

func nextPulseCacheOffset(offset, returned, total int) string {
	if returned == 0 || offset+returned >= total {
		return ""
	}
	return strconv.Itoa(offset + returned)
}

func cloneJSONMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var output map[string]any
	if decodePulseJSON(data, &output) != nil {
		return nil
	}
	return output
}
