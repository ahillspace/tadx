package app

import (
	"context"
	"errors"
	ds "github.com/ahillspace/tadx/actions/datasource"
	flowops "github.com/ahillspace/tadx/actions/flow"
	"github.com/ahillspace/tadx/actions/structure"
	"github.com/ahillspace/tadx/internal/capability"
	tds "github.com/ahillspace/tadx/internal/tableau/datasource"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/ahillspace/tadx/actions/batchinput"
	lineagepull "github.com/ahillspace/tadx/actions/lineage/pull"
	projectops "github.com/ahillspace/tadx/actions/project"
	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/cache"
	contentcli "github.com/ahillspace/tadx/internal/cli/content"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	resourceflow "github.com/ahillspace/tadx/internal/resources/flow"
	resourcelineage "github.com/ahillspace/tadx/internal/resources/lineage"
	resourceproject "github.com/ahillspace/tadx/internal/resources/project"
	resourceworkbook "github.com/ahillspace/tadx/internal/resources/workbook"
	tableaucache "github.com/ahillspace/tadx/internal/tableau/cache"
	tableauflow "github.com/ahillspace/tadx/internal/tableau/flow"
	tableaumetadata "github.com/ahillspace/tadx/internal/tableau/metadata"
	"github.com/ahillspace/tadx/internal/tableau/metadataassets"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
	"github.com/ahillspace/tadx/internal/value"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

type remoteContentCommands struct {
	runtime           *runtimeDependencies
	warnProjectDelete func() error
	tdsDefinitions    capability.Registry
	saveProvider      ds.TDSSaveProvider
}

type projectMutationClient interface {
	Create(context.Context, tableauproject.CreateRequest) (tableauproject.MutationResult, error)
	Update(context.Context, tableauproject.UpdateRequest) (tableauproject.MutationResult, error)
	Delete(context.Context, string) (tableauproject.DeleteResult, error)
}

func newRemoteContentCommands(runtime *runtimeDependencies) *remoteContentCommands {
	return &remoteContentCommands{
		runtime: runtime,
		// Parallel delete items must all wait for the same warning before dispatch.
		warnProjectDelete: sync.OnceValue(func() error {
			writer := runtime.progressWriter
			if writer == nil {
				writer = os.Stderr
			}
			_, err := io.WriteString(writer, projectops.CascadeWarning+"\n")
			return err
		}),
	}
}

func (c *remoteContentCommands) dependencies() *contentcli.Dependencies {
	return &contentcli.Dependencies{
		DatasourceEditor: c, DatasourceEditBlocker: c.tdsBlocker,
		WorkbookLister: c, WorkbookInspector: c, WorkbookSchema: c, WorkbookDeleter: c, WorkbookMover: c, WorkbookUpdater: c,
		DatasourceLister: c, DatasourceInspector: c, DatasourceSchema: c, DatasourcePuller: c, DatasourcePublisher: c, DatasourceDeleter: c, DatasourceMover: c, DatasourceUpdater: c,
		WorkbookValidator: structureService{},
		WorkbookStructure: structure.New(structure.Workbook, structureService{}), DatasourceStructure: structure.New(structure.Datasource, structureService{}),
		ProjectLister: c, ProjectInspector: c, ProjectCreator: c, ProjectUpdater: c, ProjectDeleter: c, ProjectMover: c,
		FlowLister: c, FlowInspector: c, FlowPuller: c, FlowPublisher: c, FlowMover: c, FlowDeleter: c, FlowUpdater: c,
		LineagePuller: c,
	}
}

type remoteConnection struct {
	tds               *tds.Client
	callerLUID        string
	metadataAssets    *metadataassets.Client
	environment       config.Environment
	siteLUID          string
	projects          *resourceproject.Adapter
	projectChanges    projectMutationClient
	flows             *resourceflow.Adapter
	flowChanges       *resourceflow.MutationAdapter
	lineage           *resourcelineage.Adapter
	metadata          *tableaumetadata.Client
	workbooks         *resourceworkbook.Adapter
	datasources       *resourcedatasource.Adapter
	datasourceChanges *resourcedatasource.MutationAdapter
	inventory         tableaucache.Executor
}

func (c *remoteContentCommands) connect(ctx context.Context, alias string, explicit bool) (remoteConnection, error) {
	connection, err := c.runtime.tableauConnection(ctx, alias, explicit)
	if err != nil {
		return remoteConnection{environment: connection.environment}, err
	}
	clients := c.runtime.clients(connection)
	projectClient := clients.projects
	projects := clients.projectDiscovery.Adapter
	var paths resourceworkbook.ProjectPathResolver = clients.projectDiscovery
	if explicit {
		projects = resourceproject.NewAdapter(projectClient)
		paths = workbookProjectResolver{projects}
	}
	flowClient, datasourceClient := clients.flows, clients.datasources
	return remoteConnection{
		tds: datasourceClient, callerLUID: connection.session.UserLUID(),
		metadataAssets: clients.metadataAssets,
		environment:    connection.environment,
		siteLUID:       connection.session.SiteLUID(),
		projects:       projects,
		projectChanges: projectClient,
		flows:          resourceflow.NewAdapter(flowClient, paths),
		flowChanges:    resourceflow.NewMutationAdapter(flowClient),
		metadata:       clients.metadata, lineage: resourcelineage.NewAdapter(clients.metadata),
		workbooks:         resourceworkbook.NewAdapterWithProjectResolver(clients.workbooks, paths),
		datasources:       resourcedatasource.NewAdapterWithProjectResolver(datasourceClient, paths),
		datasourceChanges: resourcedatasource.NewMutationAdapter(datasourceClient),
		inventory:         cacheTableauExecutor{transport: connection.transport, session: connection.session, serverURL: connection.environment.URL, siteLUID: connection.session.SiteLUID()},
	}, nil
}

func (c *remoteContentCommands) ListProjects(ctx context.Context, input projectops.ListInput) (result projectops.ListOutput, resultErr error) {
	if input.Cursor != "" {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return projectops.ListOutput{}, err
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
	}
	useCache, err := projectops.ListUsesCache(input)
	if err != nil {
		return projectops.ListOutput{}, err
	}
	defer func() {
		if resultErr == nil {
			resultErr = validateInventoryAll(input.All, result.Source)
		}
	}()
	if useCache {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return projectops.ListOutput{}, err
		}
		input.Environment, input.Site = environment, site
		reader := &cacheProjectListReader{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := projectops.NewList(reader).Execute(ctx, input)
		if err == nil {
			output.Source = reader.source
		}
		return output, err
	}
	request := tableauproject.ListRequest{Name: input.Name, ParentLUID: input.ParentLUID, OwnerName: input.OwnerName, TopLevel: input.TopLevel}
	filter, err := tableauproject.ListFilter(request)
	if err != nil {
		return projectops.ListOutput{}, errs.New(errs.KindUsage, err.Error())
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return projectops.ListOutput{}, remoteSetupError("project.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL

	if input.All {
		observedAt := c.runtime.now().UTC()
		reader := &projectInventoryReader{
			executor: connection.inventory, environment: input.Environment, site: input.Site, observedAt: observedAt,
			options: inventoryCollectionOptions{MaxConcurrency: connection.environment.CacheMaxConcurrency, Filter: filter}, request: request,
		}
		output, err := projectops.NewList(reader).Execute(ctx, input)
		if err != nil {
			return output, err
		}
		inventory := reader.inventory
		// A fallback owner lookup reads a broader inventory than the action returns.
		if len(output.Projects) != len(inventory.entries) {
			selected := make(map[string]bool, len(output.Projects))
			for _, project := range output.Projects {
				selected[project.LUID] = true
			}
			inventory.entries = slices.DeleteFunc(inventory.entries, func(entry cache.ResourceEntry) bool { return !selected[entry.LUID] })
		}
		inventory.filtered = filter != ""
		inventory.publish(ctx, c.cacheStore(input.Environment), input.Environment, input.Site, observedAt)
		if inventory.cacheErr != nil {
			output.Source = inventory.warningSource(observedAt)
			output.Help = append(output.Help, inventory.warningHelp())
		} else if inventory.filtered {
			output.Source = liveSource(c.runtime.now)
		} else {
			output.Source = liveInventorySource(observedAt, inventory.published.GenerationID)
		}
		return output, nil
	}
	output, err := projectops.NewList(projectListReader{connection.projects}).Execute(ctx, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	return output, nil
}

func (c *remoteContentCommands) InspectProject(ctx context.Context, input projectops.InspectInput) (projectops.InspectOutput, error) {
	if err := projectops.ValidateInspectInput(input); err != nil {
		return projectops.InspectOutput{}, err
	}
	if input.Cache {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return projectops.InspectOutput{}, err
		}
		input.Environment, input.Site = environment, site
		resolver := &cacheProjectGetResolver{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := projectops.NewInspect(resolver).Execute(ctx, input)
		if err == nil {
			output.Source = resolver.source
		}
		return output, err
	}
	connection, err := c.runtime.tableauConnection(ctx, input.Environment, false)
	if err != nil {
		return projectops.InspectOutput{}, remoteSetupError("project.inspect", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	clients := c.runtime.clients(connection)
	output, err := projectops.NewInspect(projectGetResolver{clients.projectDiscovery}).Execute(ctx, input)
	if err != nil {
		return output, err
	}
	observedAt := c.runtime.now().UTC()
	output.Source = liveSource(c.runtime.now)
	entry, encodeErr := resourceEntry(input.Environment, input.Site, "project", output.Project.LUID, output.Project.Name, output.Project.Path, output.Project.OwnerLUID, "detail", observedAt, output.Project)
	if encodeErr == nil {
		writeThrough(c.cacheStore(input.Environment), []cache.ResourceEntry{entry})
	}
	return output, nil
}

func (c *remoteContentCommands) CreateProject(ctx context.Context, input projectops.CreateInput, preview bool) (projectops.CreateOutput, error) {
	if err := projectops.ValidateCreateInput(input); err != nil {
		return projectops.CreateOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return projectops.CreateOutput{}, remoteSetupError("project.create", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	adapter := projectCreateAdapter{projects: connection.projects, changes: connection.projectChanges, resolved: make(map[string]resourceproject.Project)}
	out, err := projectops.NewCreate(adapter, adapter).Execute(ctx, input, preview)
	if err == nil && out.Result != nil && out.Result.Project.Path == "" {
		out.Help = append(out.Help, projectMutationPathWarning)
	}
	return out, err
}

func (c *remoteContentCommands) UpdateProject(ctx context.Context, input projectops.UpdateInput, preview bool) (projectops.UpdateOutput, error) {
	if err := projectops.ValidateUpdateInput(input); err != nil {
		return projectops.UpdateOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return projectops.UpdateOutput{}, remoteSetupError("project.update", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	adapter := projectUpdateAdapter{projects: connection.projects, changes: connection.projectChanges, resolved: make(map[string]resourceproject.Project)}
	out, err := projectops.NewUpdate(adapter, adapter).Execute(ctx, input, preview)
	if err == nil && out.Result != nil && out.Result.Project.Path == "" {
		out.Help = append(out.Help, projectMutationPathWarning)
	}
	return out, err
}

func (c *remoteContentCommands) DeleteProject(ctx context.Context, input projectops.DeleteInput, preview bool) (projectops.DeleteOutput, error) {
	if err := projectops.ValidateDeleteInput(input); err != nil {
		return projectops.DeleteOutput{}, err
	}
	if !preview {
		if err := c.warnProjectDelete(); err != nil {
			return projectops.DeleteOutput{}, errs.MutationFailure(errs.Error{
				ID: "project.delete.warning", Kind: errs.KindRuntime, Operation: "project.delete",
				Environment: input.Environment, Resource: input.ProjectLUID,
				Summary: "Could not write the project deletion warning.", Cause: err,
				CorrectiveAction: "Restore stderr and review the deletion with --preview.",
			}, "not_attempted")
		}
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return projectops.DeleteOutput{}, remoteSetupError("project.delete", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	adapter := projectDeleteAdapter{projects: connection.projects, changes: connection.projectChanges}
	return projectops.NewDelete(adapter, adapter).Execute(ctx, input, preview)
}

func (c *remoteContentCommands) ListFlows(ctx context.Context, input flowops.ListInput) (result flowops.ListOutput, resultErr error) {
	if input.Cursor != "" {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return flowops.ListOutput{}, err
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
	}
	if err := flowops.ValidateListInput(input); err != nil {
		return flowops.ListOutput{}, err
	}
	defer func() {
		if resultErr == nil {
			resultErr = validateInventoryAll(input.All, result.Source)
		}
	}()
	if input.Cache || legacyInventorySnapshot(input.Cursor) {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return flowops.ListOutput{}, err
		}
		input.Environment, input.Site = environment, site
		reader := &cacheFlowListReader{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := flowops.List(ctx, reader, input)
		if err == nil {
			output.Source = reader.source
		}
		return output, err
	}
	filter, err := tableauflow.ListFilter(tableauflow.ListRequest{Name: input.Name, OwnerName: input.OwnerName, ProjectLUID: input.ProjectLUID, ProjectName: input.ProjectName})
	if err != nil {
		return flowops.ListOutput{}, errs.New(errs.KindUsage, err.Error())
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return flowops.ListOutput{}, remoteSetupError("flow.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL

	if input.All {
		observedAt := c.runtime.now().UTC()
		inventory, err := collectResourceInventory(ctx, connection.inventory, c.cacheStore(input.Environment), tableaucache.ScopeFlows, input.Environment, input.Site, observedAt, inventoryCollectionOptions{MaxConcurrency: connection.environment.CacheMaxConcurrency, Filter: filter})
		if err != nil {
			return flowops.ListOutput{}, inventoryRefreshError("flow.list", input.Environment, input.Site, err)
		}
		output, err := flowops.List(ctx, inventory.memoryReader(), input)
		if err != nil {
			return output, err
		}
		if inventory.cacheErr != nil {
			output.Source = inventory.warningSource(observedAt)
			output.Help = append(output.Help, inventory.warningHelp())
		} else if inventory.filtered {
			output.Source = liveSource(c.runtime.now)
		} else {
			output.Source = liveInventorySource(observedAt, inventory.published.GenerationID)
		}
		return output, nil
	}
	output, err := flowops.List(ctx, flowListReader{connection.flows}, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	return output, nil
}

func flowListIsUnfiltered(input flowops.ListInput) bool {
	return input.Name == "" && input.OwnerName == "" && input.ProjectLUID == "" && input.ProjectName == ""
}

func (c *remoteContentCommands) InspectFlow(ctx context.Context, input flowops.InspectInput) (flowops.InspectOutput, error) {
	if err := flowops.ValidateInspectInput(input); err != nil {
		return flowops.InspectOutput{}, err
	}
	if input.Cache {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return flowops.InspectOutput{}, err
		}
		input.Environment, input.Site = environment, site
		resolver := &cacheFlowGetResolver{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := flowops.Inspect(ctx, resolver, input)
		if err == nil {
			output.Source = resolver.source
		}
		return output, err
	}
	connection, err := c.runtime.tableauConnection(ctx, input.Environment, false)
	if err != nil {
		return flowops.InspectOutput{}, remoteSetupError("flow.inspect", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	clients := c.runtime.clients(connection)
	adapter := resourceflow.NewAdapter(clients.flows, clients.projectDiscovery)
	output, err := flowops.Inspect(ctx, resourceflow.InspectResolver{Adapter: adapter}, input)
	if err != nil {
		return output, err
	}
	observedAt := c.runtime.now().UTC()
	output.Source = liveSource(c.runtime.now)
	entry, encodeErr := resourceEntry(input.Environment, input.Site, "flow", output.Flow.LUID, output.Flow.Name, output.Flow.ProjectPath, output.Flow.OwnerLUID, "detail", observedAt, output.CacheFlow())
	if encodeErr == nil {
		writeThrough(c.cacheStore(input.Environment), []cache.ResourceEntry{entry})
	}
	return output, nil
}

func (c *remoteContentCommands) PullFlow(ctx context.Context, input flowops.PullInput) (flowops.PullOutput, error) {
	if err := flowops.ValidatePullInput(input); err != nil {
		return flowops.PullOutput{}, err
	}
	workspace, err := resolvePullWorkspace(ctx, c.runtime, "flow.pull", input.Environment, input.Workspace, input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot)
	if err != nil {
		return flowops.PullOutput{}, err
	}
	input.Workspace = workspace.Root
	input.WorkspaceName = workspace.Name
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return flowops.PullOutput{}, remoteSetupError("flow.pull", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.SiteLUID = connection.siteLUID
	input.ServerOrigin, err = artifact.NormalizeServerOrigin(connection.environment.URL)
	if err != nil {
		return flowops.PullOutput{}, remoteSetupError("flow.pull", input.Environment, input.Site, connection.environment, err)
	}

	ctx = workspacecore.WithPullDestination(ctx, workspace)
	downloads := workspacecore.NewDownloads(input.Workspace)
	defer downloads.Close()
	reader := flowPullReader{Adapter: connection.flows, lineage: connection.lineage, downloads: downloads}
	ctx = pullProjectResolution(ctx, connection.projects, input.Selector)
	return flowops.Pull(ctx, reader, flowArtifactWriter{artifact.NewFlowManager(c.runtime.now)}, input)
}

func (c *remoteContentCommands) PublishFlow(ctx context.Context, input flowops.PublishInput, preview bool) (flowops.PublishOutput, error) {
	if err := flowops.ValidatePublishInput(input); err != nil {
		return flowops.PublishOutput{}, err
	}
	manager := artifact.NewFlowManager(c.runtime.now)
	var reader flowops.ArtifactReader
	if input.File != "" {
		if err := artifact.ValidateNativePath(ctx, input.File, "flow"); err != nil {
			return flowops.PublishOutput{}, capabilitySetupError("flow.publish.file", "flow.publish", input.Environment, input.Site, "Native flow validation failed.", "Select a valid native flow file, then retry.", err)
		}
		input.ArtifactPath = input.File
		reader = nativeFlowArtifactReader{}
	} else {
		workspace, err := (&workspaceRuntime{runtime: c.runtime}).resolveForEnvironment(ctx, input.Workspace, input.Environment)
		if err != nil {
			return flowops.PublishOutput{}, capabilitySetupError("flow.publish.workspace", "flow.publish", input.Environment, input.Site, "Flow workspace resolution failed.", "Select or configure an exact workspace, then retry.", err)
		}
		selector := artifact.Selector{Kind: "flow", Path: input.ArtifactPath, LUID: input.ArtifactID, Name: input.ArtifactName}
		managed, err := artifact.Select(ctx, workspace.Root, selector)
		if err != nil {
			if _, ambiguous := errors.AsType[*artifact.AmbiguousSelectorError](err); ambiguous {
				return flowops.PublishOutput{}, mapArtifactResolutionError("flow.publish", workspace.Name, input.ArtifactID, err)
			}
			return flowops.PublishOutput{}, capabilitySetupError("flow.publish.artifact", "flow.publish", input.Environment, input.Site, "Flow artifact resolution failed.", "Select one exact workspace-relative managed flow artifact, then retry.", err)
		}
		absolutePath := filepath.Join(workspace.Root, filepath.FromSlash(managed.Path))
		input.WorkspaceName = workspace.Name
		input.ArtifactPath = absolutePath
		reader = flowArtifactReader{manager: manager, source: managedPublicationSource(workspace.ID, selector, managed)}
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return flowops.PublishOutput{}, remoteSetupError("flow.publish", input.Environment, input.Site, connection.environment, err)
	}
	if err := bindPublicationScope(ctx, "flow.publish", connection.environment, connection.siteLUID); err != nil {
		return flowops.PublishOutput{}, err
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	var lifecycle *publication
	adapter := flowPublishAdapter{Adapter: connection.flows, projects: connection.projects, changes: connection.flowChanges, runtime: c.runtime, environment: input.Environment, sourcePath: input.ArtifactPath, lifecycle: &lifecycle}
	if managed, ok := reader.(flowArtifactReader); ok {
		adapter.sourcePath = managed.source.Path
	}
	out, err := flowops.NewPublish(reader, adapter, adapter).Execute(ctx, input, preview)
	if result := out.Result; result != nil && result.Status != "" && lifecycle != nil {
		var saveErr error
		result.ReceiptPath, saveErr = lifecycle.record(ctx, publicationResult{
			status: result.Status, resourceID: result.FlowLUID, requestID: result.TableauRequestID,
		})
		err = errors.Join(err, saveErr)
	}
	return out, err
}

func (c *remoteContentCommands) MoveFlow(ctx context.Context, input flowops.MoveInput, preview bool) (flowops.MoveOutput, error) {
	if err := flowops.ValidateMoveInput(input); err != nil {
		return flowops.MoveOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return flowops.MoveOutput{}, remoteSetupError("flow.move", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	adapter := flowMutationAdapter{Adapter: connection.flows, projects: connection.projects, changes: connection.flowChanges}
	return flowops.Move(ctx, adapter, adapter, input, preview)
}

func (c *remoteContentCommands) DeleteFlow(ctx context.Context, input flowops.DeleteInput, preview bool) (flowops.DeleteOutput, error) {
	if err := flowops.ValidateDeleteInput(input); err != nil {
		return flowops.DeleteOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return flowops.DeleteOutput{}, remoteSetupError("flow.delete", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	adapter := flowMutationAdapter{Adapter: connection.flows, projects: connection.projects, changes: connection.flowChanges}
	return flowops.Delete(ctx, adapter, adapter, input, preview)
}

func (c *remoteContentCommands) DeleteWorkbook(ctx context.Context, input workbookops.DeleteInput, preview bool) (workbookops.DeleteOutput, error) {
	if err := workbookops.ValidateDeleteInput(input); err != nil {
		return workbookops.DeleteOutput{}, err
	}
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return workbookops.DeleteOutput{}, remoteSetupError("workbook.delete", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.TargetResolved = true
	return workbookops.Delete(ctx, connection.workbooks, workbookMutationAdapter{connection.workbooks}, input, preview)
}

func (c *remoteContentCommands) PullLineage(ctx context.Context, input lineagepull.Input) (lineagepull.Output, error) {
	input, _, connection, err := c.resolveLineagePull(ctx, input)
	if err != nil {
		return lineagepull.Output{}, err
	}
	resolver := lineageResolver{metadata: connection.metadata, projects: connection.projects, workbooks: connection.workbooks, flows: connection.flows, datasources: connection.datasources}
	return lineagepull.Execute(ctx, resolver, lineageReader{connection.lineage}, lineageArtifactWriter{artifact.NewLineageManager(c.runtime.now)}, input)
}

func (c *remoteContentCommands) PrepareLineagePull(ctx context.Context, input lineagepull.Input) (lineagepull.Input, batchinput.Target, error) {
	if err := batchinput.Authorize(ctx, batchTargetResolver{runtime: c.runtime}, input.Environment); err != nil {
		return input, batchinput.Target{}, err
	}
	resolved, workspace, connection, err := c.resolveLineagePull(ctx, input)
	if err != nil {
		return input, batchinput.Target{}, err
	}
	resolved.Preview = true
	resolver := lineageResolver{metadata: connection.metadata, projects: connection.projects, workbooks: connection.workbooks, flows: connection.flows, datasources: connection.datasources}
	out, err := lineagepull.Execute(ctx, resolver, lineageReader{connection.lineage}, lineageArtifactWriter{artifact.NewLineageManager(c.runtime.now)}, resolved)
	if err != nil {
		return input, batchinput.Target{}, err
	}
	resolved.Preview = input.Preview
	resolved.Workspace = workspace.Name
	resolved.ExpectedArtifactPath = out.Preview.Target.Path
	resolved.SetSelector(out.Resource.LUID, "", "")
	return resolved, batchinput.Target{WorkspaceID: workspace.ID, WorkspaceRoot: workspace.Root, ResourceKind: "lineage", ResourceID: out.Preview.Target.Path}, nil
}

func (c *remoteContentCommands) resolveLineagePull(ctx context.Context, input lineagepull.Input) (lineagepull.Input, workspacecore.Record, remoteConnection, error) {
	input, err := lineagepull.NormalizeInput(input)
	if err != nil {
		return input, workspacecore.Record{}, remoteConnection{}, err
	}
	workspace, err := resolvePullWorkspace(ctx, c.runtime, "lineage.pull", input.Environment, input.Workspace, input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot)
	if err != nil {
		return input, workspace, remoteConnection{}, err
	}
	input.Workspace = workspace.Root
	input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot = workspace.ID, workspace.Root
	input.WorkspaceName = workspace.Name
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return input, workspace, connection, remoteSetupError("lineage.pull", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	input.SiteLUID = connection.siteLUID
	input.ServerOrigin, err = artifact.NormalizeServerOrigin(connection.environment.URL)
	if err != nil {
		return input, workspace, connection, remoteSetupError("lineage.pull", input.Environment, input.Site, connection.environment, err)
	}
	return input, workspace, connection, nil
}

func remoteSetupError(operation, environment, site string, resolved config.Environment, err error) error {
	environment, site = resolvedTarget(environment, site, resolved)
	return capabilitySetupError(operation+".setup", operation, environment, site, "Tableau operation setup failed.", "Review the selected environment, site, and PAT configuration.", err)
}

type projectListReader struct{ adapter *resourceproject.Adapter }

func (r projectListReader) ListProjects(ctx context.Context, input projectops.PageRequest) (projectops.Page, error) {
	page, err := r.adapter.ListProjects(ctx, resourceproject.ListRequest{PageNumber: input.PageNumber, PageSize: input.PageSize, Name: input.Name, ParentLUID: input.ParentLUID, OwnerName: input.OwnerName, TopLevel: input.TopLevel})
	items := make([]projectops.ListProject, len(page.Items))
	for index, item := range page.Items {
		items[index] = projectListItem(item)
	}
	return projectops.Page{Number: page.Number, Size: page.Size, Total: page.Total, Projects: items, RequestID: page.RequestID}, err
}

func projectListItem(item resourceproject.Project) projectops.ListProject {
	return projectops.ListProject{LUID: item.LUID, Name: item.Name, ParentLUID: item.ParentLUID, Description: item.Description, OwnerLUID: item.OwnerLUID, TopLevel: item.TopLevel, ContentPermissions: item.ContentPermissions, ControllingPermissionsProjectID: item.ControllingPermissionsProjectID, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, ProjectCount: item.ProjectCount, WorkbookCount: item.WorkbookCount, ViewCount: item.ViewCount, DatasourceCount: item.DatasourceCount}
}

type projectGetResolver struct {
	adapter *resourceproject.DiscoveryPaths
}

func (r projectGetResolver) ResolveProject(ctx context.Context, selector identity.Selector) (projectops.InspectProject, error) {
	item, err := r.adapter.ResolveProject(ctx, selector)
	return projectops.InspectProject{LUID: item.LUID, Name: item.Name, Path: item.Path, ParentLUID: item.ParentLUID, Description: item.Description, OwnerLUID: item.OwnerLUID, TopLevel: item.TopLevel, ContentPermissions: item.ContentPermissions, ControllingPermissionsProjectID: item.ControllingPermissionsProjectID, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, ProjectCount: item.ProjectCount, WorkbookCount: item.WorkbookCount, ViewCount: item.ViewCount, DatasourceCount: item.DatasourceCount, RequestID: item.RequestID}, err
}

type projectCreateAdapter struct {
	projects *resourceproject.Adapter
	changes  projectMutationClient
	resolved map[string]resourceproject.Project
}

func (a projectCreateAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (projectops.CreateProject, error) {
	item, err := a.projects.ResolveProject(ctx, selector)
	if err == nil && a.resolved != nil {
		a.resolved[item.LUID] = item
	}
	return toProjectCreate(item), err
}

func (a projectCreateAdapter) FindProjectCollisions(ctx context.Context, name, parentLUID string) ([]projectops.CreateProject, error) {
	items, err := a.projects.FindProjectCollisions(ctx, name, parentLUID)
	result := make([]projectops.CreateProject, len(items))
	for index, item := range items {
		result[index] = toProjectCreate(item)
	}
	return result, err
}

func (a projectCreateAdapter) CreateProject(ctx context.Context, input projectops.CreateRequest) (projectops.CreateResult, error) {
	result, err := a.changes.Create(ctx, tableauproject.CreateRequest{Name: input.Name, Description: input.Description, ParentLUID: input.ParentLUID, ContentPermissions: input.ContentPermissions})
	item := normalizeProjectMutation(ctx, a.projects, a.resolved, result.Project)
	return projectops.CreateResult{Status: result.Status, Project: toProjectCreate(item), TableauRequestID: result.TableauRequestID}, err
}

func toProjectCreate(item resourceproject.Project) projectops.CreateProject {
	return projectops.CreateProject{LUID: item.LUID, Name: item.Name, Path: item.Path, ParentLUID: item.ParentLUID, Description: item.Description, ContentPermissions: item.ContentPermissions, ControllingPermissionsProjectID: item.ControllingPermissionsProjectID}
}

type projectUpdateAdapter struct {
	projects *resourceproject.Adapter
	changes  projectMutationClient
	resolved map[string]resourceproject.Project
}

func (a projectUpdateAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (projectops.UpdateProject, error) {
	item, err := a.projects.ResolveProject(ctx, selector)
	if err == nil && a.resolved != nil {
		a.resolved[item.LUID] = item
	}
	return toProjectUpdate(item), err
}

func (a projectUpdateAdapter) UpdateProject(ctx context.Context, input projectops.UpdateRequest) (projectops.UpdateResult, error) {
	result, err := a.changes.Update(ctx, tableauproject.UpdateRequest{LUID: input.LUID, Name: input.Name, Description: input.Description, ContentPermissions: input.ContentPermissions})
	item := normalizeProjectMutation(ctx, a.projects, a.resolved, result.Project)
	return projectops.UpdateResult{Status: result.Status, Project: toProjectUpdate(item), TableauRequestID: result.TableauRequestID}, err
}

func toProjectUpdate(item resourceproject.Project) projectops.UpdateProject {
	return projectops.UpdateProject{LUID: item.LUID, Name: item.Name, Path: item.Path, ParentLUID: item.ParentLUID, Description: item.Description, ContentPermissions: item.ContentPermissions, ControllingPermissionsProjectID: item.ControllingPermissionsProjectID}
}

type projectDeleteAdapter struct {
	projects *resourceproject.Adapter
	changes  projectMutationClient
}

func (a projectDeleteAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (projectops.DeleteProject, error) {
	item, err := a.projects.ResolveProject(ctx, selector)
	return projectops.DeleteProject{LUID: item.LUID, Name: item.Name, Path: item.Path}, err
}

func (a projectDeleteAdapter) DeleteProject(ctx context.Context, luid string) (projectops.DeleteResult, error) {
	result, err := a.changes.Delete(ctx, luid)
	return projectops.DeleteResult{Status: result.Status, ProjectLUID: result.ProjectLUID, TableauRequestID: result.TableauRequestID}, err
}

type flowListReader struct{ adapter *resourceflow.Adapter }

func (r flowListReader) ListFlows(ctx context.Context, input flowops.ListPageRequest) (flowops.ListPage, error) {
	page, err := r.adapter.ListFlows(ctx, tableauflow.ListRequest{PageNumber: input.PageNumber, PageSize: input.PageSize, Name: input.Name, OwnerName: input.OwnerName, ProjectLUID: input.ProjectLUID, ProjectName: input.ProjectName})
	items := make([]flowops.Record, len(page.Items))
	for index, item := range page.Items {
		items[index] = flowops.Record{LUID: item.LUID, Name: item.Name, ProjectLUID: item.ProjectLUID, ProjectName: item.ProjectName, ProjectPath: item.ProjectPath, FileType: item.FileType, UpdatedAt: item.UpdatedAt, Description: item.Description, OwnerLUID: item.OwnerLUID, CreatedAt: item.CreatedAt, Tags: append([]string(nil), item.Tags...)}
	}
	return flowops.ListPage{Number: page.Number, Size: page.Size, Total: page.Total, Flows: items, RequestID: page.RequestID}, err
}

type flowPullReader struct {
	*resourceflow.Adapter
	lineage   *resourcelineage.Adapter
	downloads *workspacecore.Downloads
}

func (r flowPullReader) DownloadFlow(ctx context.Context, luid string) (flowops.PullDownload, error) {
	progress.SetLabel(ctx, "Downloading flow")
	var item tableauflow.Download
	path, err := r.downloads.File(ctx, func(destination io.Writer) (err error) {
		item, err = r.Adapter.DownloadFlow(ctx, luid, destination)
		return err
	})
	return flowops.PullDownload{Filename: item.Filename, Path: path, TableauRequestID: item.TableauRequestID}, err
}

func (r flowPullReader) CaptureLineage(ctx context.Context, input flowops.PullLineageRequest) (flowops.PullLineage, error) {
	progress.SetLabel(ctx, "Reading flow metadata")
	graph, err := r.lineage.Capture(ctx, resourcelineage.Request{Kind: input.Kind, RESTLUID: input.RESTLUID, Direction: input.Direction, Depth: input.Depth})
	return flowPullLineage(graph), err
}

func flowPullLineage(graph resourcelineage.Graph) flowops.PullLineage {
	return flowops.PullLineage{
		Complete: graph.Complete, Direction: graph.Direction, Depth: graph.Depth, Failure: graph.Failure,
		Nodes: graph.Nodes, Edges: graph.Edges, Warnings: append([]string(nil), graph.Warnings...),
	}
}

type flowArtifactWriter struct{ manager *artifact.FlowManager }

func (w flowArtifactWriter) WriteFlow(ctx context.Context, input flowops.PullArtifact) (flowops.PullArtifactResult, error) {
	progress.SetLabel(ctx, "Saving flow files")
	nodes := make([]artifact.LineageNode, len(input.Lineage.Nodes))
	for index, node := range input.Lineage.Nodes {
		nodes[index] = artifact.LineageNode{MetadataID: node.MetadataID, Kind: node.Kind, RESTLUID: node.RESTLUID, Name: node.Name}
	}
	edges := make([]artifact.LineageEdge, len(input.Lineage.Edges))
	for index, edge := range input.Lineage.Edges {
		edges[index] = artifact.LineageEdge{FromMetadataID: edge.FromMetadataID, ToMetadataID: edge.ToMetadataID, Relationship: edge.Relationship}
	}
	direction, depth := input.Lineage.Direction, input.Lineage.Depth
	if direction == "" {
		direction = "both"
	}
	if depth == 0 {
		depth = 1
	}
	result, err := w.manager.Pull(ctx, artifact.FlowPull{Workspace: input.Workspace, Filename: input.Filename, PayloadPath: input.Path, Overwrite: input.Overwrite, Metadata: artifact.FlowMetadata{Name: input.Name, TableauID: input.TableauID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: input.Environment, SourceSite: input.Site, SourceProjectName: input.ProjectName, SourceProjectID: input.ProjectID, FileType: input.FileType}, Lineage: artifact.LineageDocument{Complete: input.Lineage.Complete, Direction: direction, Depth: depth, Failure: artifactLineageFailure(input.Lineage.Failure), Nodes: nodes, Edges: edges, Warnings: append([]string(nil), input.Lineage.Warnings...)}})
	if err != nil {
		return flowops.PullArtifactResult{}, err
	}
	canonicalPath, err := artifactWorkspaceRelativePath(input.Workspace, result.CanonicalPath, "flow", "canonical path")
	if err != nil {
		return flowops.PullArtifactResult{}, err
	}
	lineagePath, err := artifactWorkspaceRelativePath(input.Workspace, filepath.Join(input.Workspace, filepath.FromSlash(result.LineagePath)), "flow", "lineage path")
	if err != nil {
		return flowops.PullArtifactResult{}, err
	}
	return flowops.PullArtifactResult{Path: result.WorkspaceRelativePath, CanonicalPath: canonicalPath, BaselineFingerprint: result.BaselineFingerprint, LineagePath: lineagePath, Warnings: append([]string(nil), result.Warnings...)}, nil
}

type flowArtifactReader struct {
	source  publicationSource
	manager *artifact.FlowManager
}

func (r flowArtifactReader) ReadFlow(ctx context.Context, path string) (flowops.PublishArtifact, error) {
	item, err := r.manager.Read(ctx, path)
	if err == nil {
		err = r.source.check(ctx, item.TableauID, item.Fingerprint)
	}
	return flowops.PublishArtifact{TableauID: item.Metadata.TableauID, Path: r.source.Path, PayloadPath: item.PayloadPath, Filename: item.Filename, Name: item.Name, Fingerprint: item.Fingerprint, SourceEnvironment: item.Metadata.SourceEnvironment, SourceSite: item.Metadata.SourceSite, SourceProjectName: item.Metadata.SourceProjectName, SourceProjectID: item.Metadata.SourceProjectID, Size: item.Size}, err
}

type flowPublishAdapter struct {
	*resourceflow.Adapter
	projects                *resourceproject.Adapter
	changes                 *resourceflow.MutationAdapter
	runtime                 *runtimeDependencies
	environment, sourcePath string
	lifecycle               **publication
}

func (a flowPublishAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (flowops.Project, error) {
	item, err := a.projects.ResolveProject(ctx, selector)
	return flowops.Project{LUID: item.LUID, Name: item.Name, Path: item.Path}, err
}

func (a flowPublishAdapter) Prepare(ctx context.Context, input flowops.PublishRequest) (flowops.PreparedPublish, error) {
	if a.runtime != nil {
		p, err := a.runtime.publication(ctx, a.environment, "flow", a.sourcePath, input.ProjectLUID, input.Name)
		if err != nil {
			return nil, err
		}
		if a.lifecycle != nil {
			*a.lifecycle = p
		}
	}
	prepared, err := a.changes.PrepareFlow(ctx, tableauflow.PublishRequest{Name: input.Name, ProjectLUID: input.ProjectLUID, Filename: input.Filename, ContentPath: input.ContentPath, ContentSize: input.ContentSize, ExpectedFingerprint: input.ExpectedFingerprint, Overwrite: input.Overwrite})
	if err != nil {
		return nil, err
	}
	return preparedFlowPublish{prepared}, nil
}

type preparedFlowPublish struct{ prepared tableauflow.PreparedPublish }

func (p preparedFlowPublish) Close() error { return p.prepared.Close() }

func (p preparedFlowPublish) Commit(ctx context.Context) (flowops.PublishResult, error) {
	progress.SetLabel(ctx, "Uploading and submitting flow")
	result, err := p.prepared.Commit(ctx)
	return flowops.PublishResult{Status: result.Status, FlowLUID: result.FlowLUID, FlowName: result.FlowName, ProjectLUID: result.ProjectLUID, TableauRequestID: result.TableauRequestID}, err
}

type flowMutationAdapter struct {
	*resourceflow.Adapter
	projects *resourceproject.Adapter
	changes  *resourceflow.MutationAdapter
}

func (a flowMutationAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (flowops.Project, error) {
	item, err := a.projects.ResolveProject(ctx, selector)
	return flowops.Project{LUID: item.LUID, Name: item.Name, Path: item.Path}, err
}

func (a flowMutationAdapter) MoveFlow(ctx context.Context, flowLUID, projectLUID string) (flowops.MoveResult, error) {
	result, err := a.changes.MoveFlow(ctx, flowLUID, projectLUID)
	return flowops.MoveResult{Status: result.Status, FlowLUID: result.FlowLUID, ProjectLUID: result.ProjectLUID, TableauRequestID: result.TableauRequestID}, err
}

func (a workbookMutationAdapter) DeleteWorkbook(ctx context.Context, luid string) (workbookops.DeleteResult, error) {
	result, err := a.workbooks.DeleteWorkbook(ctx, luid)
	return workbookops.DeleteResult{Status: result.Status, WorkbookLUID: result.WorkbookLUID, TableauRequestID: result.TableauRequestID}, err
}

func (a flowMutationAdapter) DeleteFlow(ctx context.Context, luid string) (flowops.DeleteResult, error) {
	result, err := a.changes.DeleteFlow(ctx, luid)
	return flowops.DeleteResult{Status: result.Status, FlowLUID: result.FlowLUID, TableauRequestID: result.TableauRequestID}, err
}

type lineageResolver struct {
	projects    *resourceproject.Adapter
	metadata    *tableaumetadata.Client
	workbooks   *resourceworkbook.Adapter
	flows       *resourceflow.Adapter
	datasources *resourcedatasource.Adapter
}

func (r lineageResolver) ResolveLineageResource(ctx context.Context, kind string, selector identity.Selector) (lineagepull.Resource, error) {
	if kind == "" {
		root, err := r.metadata.ResolveLineageRoot(ctx, string(selector.LUID))
		if err != nil {
			return lineagepull.Resource{}, err
		}
		kind = root.Kind
	}
	ctx = pullProjectResolution(ctx, r.projects, selector)
	switch kind {
	case "workbook":
		item, err := r.workbooks.ResolveWorkbook(ctx, selector)
		return lineagepull.Resource{Kind: kind, LUID: item.LUID, Name: item.Name, ProjectPath: item.ProjectPath}, err
	case "flow":
		item, err := r.flows.ResolveFlow(ctx, selector)
		return lineagepull.Resource{Kind: kind, LUID: item.LUID, Name: item.Name, ProjectPath: item.ProjectPath}, err
	case "published_datasource":
		item, err := r.datasources.ResolveDatasource(ctx, selector)
		if err != nil {
			return lineagepull.Resource{}, err
		}
		return lineagepull.Resource{Kind: kind, LUID: item.LUID, Name: item.Name, ProjectPath: item.ProjectPath}, nil
	default:
		return lineagepull.Resource{}, errors.New("unsupported lineage resource kind")
	}
}

type lineageReader struct{ adapter *resourcelineage.Adapter }

func (r lineageReader) CaptureLineage(ctx context.Context, input lineagepull.CaptureRequest) (lineagepull.Graph, error) {
	graph, err := r.adapter.Capture(ctx, resourcelineage.Request{Selection: input.Selection, Kind: input.Kind, RESTLUID: input.RESTLUID, Direction: input.Direction, Depth: input.Depth, Fields: input.Fields})
	return lineagepull.Graph{MatchIDs: graph.MatchIDs, Coverage: graph.Coverage, RootMetadataID: graph.RootMetadataID, Direction: graph.Direction, Depth: graph.Depth, Fields: graph.Fields, Complete: graph.Complete, Failure: graph.Failure, Nodes: graph.Nodes, Edges: graph.Edges, Warnings: graph.Warnings, RequestIDs: graph.RequestIDs, RequestIDsOmitted: graph.RequestIDsOmitted}, err
}

func storedLineageSelection(selection *value.LineageSelection, include, exclude []string) *artifact.LineageSelection {
	if selection == nil {
		return nil
	}
	return &artifact.LineageSelection{Include: include, Exclude: exclude, Effective: selection.Types, InstanceTypes: selection.InstanceTypes, Filtered: !selection.IsAll()}
}

type lineageArtifactWriter struct{ manager *artifact.LineageManager }

func (w lineageArtifactWriter) WriteLineage(ctx context.Context, input lineagepull.Artifact) (lineagepull.ArtifactResult, error) {
	nodes := make([]artifact.LineageNode, len(input.Nodes))
	for index, node := range input.Nodes {
		nodes[index] = artifact.LineageNode(node)
	}
	edges := make([]artifact.LineageEdge, len(input.Edges))
	for index, edge := range input.Edges {
		edges[index] = artifact.LineageEdge(edge)
	}
	coverage := make([]artifact.LineageTypeCoverage, len(input.Coverage))
	for i, c := range input.Coverage {
		coverage[i] = artifact.LineageTypeCoverage(c)
	}
	result, err := w.manager.Pull(ctx, artifact.LineagePull{
		Workspace: input.Workspace, ExpectedWorkspaceID: input.ExpectedWorkspaceID, ExpectedPath: input.ExpectedPath,
		CountsKnown: input.CountsKnown, Overwrite: input.Overwrite,
		Metadata: artifact.LineageMetadata{
			ResourceKind: input.Resource.Kind, Name: input.Resource.Name, ProjectPath: input.Resource.ProjectPath,
			TableauID: input.Resource.LUID, MetadataID: input.Resource.MetadataID,
			SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID,
			SourceEnvironment: input.Environment, SourceSite: input.Site,
		},
		Lineage: artifact.LineageDocument{
			Selection: storedLineageSelection(input.Selection, input.Types, input.ExcludeTypes),
			Direction: input.Direction, Depth: input.Depth, Fields: input.Fields,
			MatchIDs: input.MatchIDs, Coverage: coverage, Nodes: nodes, Edges: edges,
			Complete: input.Complete, Failure: artifactLineageFailure(input.Failure), Warnings: input.Warnings,
		},
	})
	return lineagepull.ArtifactResult{Path: result.Path, LineagePath: result.LineagePath, Fingerprint: result.Fingerprint, Warnings: result.Warnings}, err
}
