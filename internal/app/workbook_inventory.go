package app

import (
	"context"
	"fmt"
	workbookops "github.com/ahillspace/tadx/actions/workbook"

	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/errs"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	resourceworkbook "github.com/ahillspace/tadx/internal/resources/workbook"
	tableaucache "github.com/ahillspace/tadx/internal/tableau/cache"
	"github.com/ahillspace/tadx/internal/tableau/fieldcatalog"
	tableauworkbook "github.com/ahillspace/tadx/internal/tableau/workbook"
)

func (c *remoteContentCommands) ListWorkbooks(ctx context.Context, input workbookops.ListInput) (result workbookops.ListOutput, resultErr error) {
	if input.Cursor != "" {
		_, environment, err := c.runtime.environment(input.Environment, false)
		if err != nil {
			return workbookops.ListOutput{}, err
		}
		input.Environment, input.Site = environment.Alias, environment.SiteContentURL
	}
	if err := workbookops.ValidateListInput(input); err != nil {
		return workbookops.ListOutput{}, err
	}
	defer func() {
		if resultErr == nil {
			resultErr = validateInventoryAll(input.All, result.Source)
		}
	}()
	if input.Cache || legacyInventorySnapshot(input.Cursor) {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return workbookops.ListOutput{}, err
		}
		input.Environment, input.Site = environment, site
		reader := &cacheWorkbookListReader{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := workbookops.List(ctx, reader, input)
		if err == nil {
			output.Source = reader.source
		}
		return output, err
	}
	request := tableauworkbook.ListRequest{Name: input.Name, OwnerName: input.OwnerName, ProjectLUID: input.ProjectLUID, ProjectName: input.ProjectName, Tag: input.Tag}
	filter, err := tableauworkbook.ListFilter(request)
	if err != nil {
		return workbookops.ListOutput{}, errs.New(errs.KindUsage, err.Error())
	}
	connection, err := c.connect(ctx, input.Environment, false)
	if err != nil {
		return workbookops.ListOutput{}, remoteSetupError("workbook.list", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL

	if input.ProjectLUID != "" && (input.All || input.Limit > 1000) {
		observedAt := c.runtime.now().UTC()
		request.PageSize = projectSnapshotSize(input.Limit)
		snapshot, err := connection.workbooks.CollectProjectWorkbooks(ctx, request)
		if err != nil {
			if input.All {
				return workbookops.ListOutput{}, inventoryRefreshError("workbook.list", input.Environment, input.Site, err)
			}
			return workbookops.ListOutput{}, err
		}
		output, err := workbookops.List(ctx, workbookListReader{snapshot: &snapshot}, input)
		if err != nil {
			return output, err
		}
		if input.All {
			entries := make([]cache.ResourceEntry, len(output.Workbooks))
			for i, item := range output.Workbooks {
				entries[i], err = resourceEntry(input.Environment, input.Site, "workbook", item.LUID, item.Name, item.ProjectPath, item.OwnerLUID, "summary", observedAt, item)
				if err != nil {
					break
				}
			}
			if err == nil {
				err = c.runtime.cacheStore(connection.environment).UpsertResources(ctx, entries)
			}
			if err != nil {
				output.Source = liveInventoryWarningSource(observedAt)
				output.Help = append(output.Help, inventoryRefreshWarningHelp)
				return output, nil
			}
		}
		output.Source = liveSource(c.runtime.now)
		return output, nil
	}
	if input.All {
		observedAt := c.runtime.now().UTC()
		inventory, err := collectResourceInventory(ctx, connection.inventory, c.cacheStore(input.Environment), tableaucache.ScopeWorkbooks, input.Environment, input.Site, observedAt, inventoryCollectionOptions{MaxConcurrency: connection.environment.CacheMaxConcurrency, Filter: filter})
		if err != nil {
			return workbookops.ListOutput{}, inventoryRefreshError("workbook.list", input.Environment, input.Site, err)
		}
		output, err := workbookops.List(ctx, inventory.memoryReader(), input)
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
	output, err := workbookops.List(ctx, workbookListReader{adapter: connection.workbooks}, input)
	if err != nil {
		return output, err
	}
	output.Source = liveSource(c.runtime.now)
	return output, nil
}

func (c *remoteContentCommands) InspectWorkbook(ctx context.Context, input workbookops.InspectInput) (workbookops.InspectOutput, error) {
	if err := workbookops.ValidateInspectInput(input); err != nil {
		return workbookops.InspectOutput{}, err
	}
	if input.Cache {
		environment, site, err := c.resolveCacheTarget(input.Environment)
		if err != nil {
			return workbookops.InspectOutput{}, err
		}
		input.Environment, input.Site = environment, site
		resolver := &cacheWorkbookGetResolver{store: c.cacheStore(input.Environment), environment: environment, site: site}
		output, err := workbookops.Inspect(ctx, resolver, input)
		if err == nil {
			output.Source = resolver.source
			output.DatasourceStatus = "not_captured"
			output.MetadataWarnings = []string{"The cache holds workbook details only; datasources come from a live Metadata API read, so inspect without --cache to include them."}
		}
		return output, err
	}
	connection, err := c.runtime.tableauConnection(ctx, input.Environment, false)
	if err != nil {
		return workbookops.InspectOutput{}, remoteSetupError("workbook.inspect", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	clients := c.runtime.clients(connection)
	output, err := workbookops.Inspect(ctx, resourceworkbook.NewAdapterWithProjectResolver(clients.workbooks, clients.projectDiscovery), input)
	if err != nil {
		return output, err
	}
	observedAt := c.runtime.now().UTC()
	output.Source = liveSource(c.runtime.now)
	entry, encodeErr := resourceEntry(input.Environment, input.Site, "workbook", output.Workbook.LUID, output.Workbook.Name, output.Workbook.ProjectPath, output.Workbook.OwnerLUID, "detail", observedAt, output.Workbook)
	if encodeErr == nil {
		writeThrough(c.cacheStore(input.Environment), []cache.ResourceEntry{entry})
	}
	details, metadataErr := clients.metadataAssets.WorkbookDatasources(ctx, output.Workbook.LUID)
	return workbookops.ApplyInspectMetadata(output, details, metadataErr)
}

type workbookInventoryAdapter interface {
	ListWorkbooks(context.Context, tableauworkbook.ListRequest) (resourceworkbook.Page, error)
}

func (c *remoteContentCommands) GetWorkbookSchema(ctx context.Context, input workbookops.SchemaInput) (workbookops.SchemaOutput, error) {
	if err := workbookops.ValidateSchemaInput(input); err != nil {
		return workbookops.SchemaOutput{}, err
	}
	connection, err := c.runtime.tableauConnection(ctx, input.Environment, false)
	if err != nil {
		return workbookops.SchemaOutput{}, capabilitySetupError("workbook.schema.setup", "workbook.schema", input.Environment, "", "Workbook schema setup failed.", "Verify the selected environment and Metadata API access.", err)
	}
	input.Environment, input.Site = connection.environment.Alias, connection.environment.SiteContentURL
	clients := c.runtime.clients(connection)
	if input.Catalog {
		metadata := resourceworkbook.NewCatalogMetadataAdapter(clients.workbooks, clients.metadataAssets)
		return workbookops.Schema(ctx, metadata, input)
	}
	published := resourcedatasource.NewSchemaAdapter(clients.datasources, fieldcatalog.NewClient(connection.transport, connection.session, connection.environment.URL))
	return workbookops.Schema(ctx, resourceworkbook.NewMetadataAdapter(clients.workbooks, clients.metadataAssets, published), input)
}

type workbookListReader struct {
	adapter  workbookInventoryAdapter
	snapshot *resourceworkbook.Page
}

func (r workbookListReader) ListWorkbooks(ctx context.Context, input workbookops.ListPageRequest) (workbookops.ListPage, error) {
	var page resourceworkbook.Page
	var err error
	if r.snapshot != nil {
		items, err := projectSnapshotPage(r.snapshot.Items, input.PageNumber, input.PageSize)
		if err != nil {
			return workbookops.ListPage{}, err
		}
		page = resourceworkbook.Page{Number: input.PageNumber, Size: input.PageSize, Total: r.snapshot.Total, Items: items, RequestID: r.snapshot.RequestID}
	} else {
		page, err = r.adapter.ListWorkbooks(ctx, tableauworkbook.ListRequest{PageNumber: input.PageNumber, PageSize: input.PageSize, Name: input.Name, OwnerName: input.OwnerName, ProjectLUID: input.ProjectLUID, ProjectName: input.ProjectName, Tag: input.Tag})
	}
	items := make([]workbookops.Record, len(page.Items))
	for index, item := range page.Items {
		items[index] = item
		items[index].Tags = append([]string(nil), item.Tags...)
	}
	return workbookops.ListPage{Number: page.Number, Size: page.Size, Total: page.Total, Workbooks: items, RequestID: page.RequestID}, err
}

// Workbook and datasource windows use complete 1000-row pages until the
// reported total. Keep zero for --all and round up the last bounded page.
func projectSnapshotSize(limit int) int {
	return (limit + 999) / 1000 * 1000
}

func projectSnapshotPage[T any](items []T, number, size int) ([]T, error) {
	if number < 1 || size < 1 || number-1 > len(items)/size {
		return nil, fmt.Errorf("invalid project inventory snapshot page")
	}
	start := (number - 1) * size
	return items[start:min(start+size, len(items))], nil
}
