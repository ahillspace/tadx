package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	groupops "github.com/ahillspace/tadx/actions/admin/group"
	userops "github.com/ahillspace/tadx/actions/admin/user"
	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	flowops "github.com/ahillspace/tadx/actions/flow"
	projectops "github.com/ahillspace/tadx/actions/project"
	workbookops "github.com/ahillspace/tadx/actions/workbook"
	corecache "github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/readsource"
	tableaucache "github.com/ahillspace/tadx/internal/tableau/cache"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
)

const inventoryRefreshHelp = "Complete live inventory refreshed the local cache; use --cache --all for all matching records, up to 10000."
const inventoryRefreshWarningHelp = "The live result is complete, but the cache was not updated; retry the live command to refresh it."

type collectedResourceInventory struct {
	filtered    bool
	entries     []corecache.ResourceEntry
	published   corecache.ReplaceResult
	requestIDs  []string
	cacheErr    error
	skippedRows int
	kind        string
}

func collectResourceInventory(ctx context.Context, executor tableaucache.Executor, store *corecache.Store, scope tableaucache.Scope, environment, site string, observedAt time.Time, option inventoryCollectionOptions) (collectedResourceInventory, error) {
	inventory, err := readResourceInventory(ctx, executor, scope, environment, site, observedAt, option)
	if err != nil {
		return collectedResourceInventory{}, err
	}
	inventory.publish(ctx, store, environment, site, observedAt)
	return inventory, nil
}

func readResourceInventory(ctx context.Context, executor tableaucache.Executor, scope tableaucache.Scope, environment, site string, observedAt time.Time, option inventoryCollectionOptions) (collectedResourceInventory, error) {
	config := tableaucache.Config{MaxConcurrency: option.MaxConcurrency}
	engine, err := tableaucache.NewEngine(executor, config)
	if err != nil {
		return collectedResourceInventory{}, err
	}
	snapshot, err := engine.CollectInventory(ctx, scope, tableaucache.InventoryOptions{SkipMalformedRecords: true, Filter: option.Filter, MaxRows: 10000})
	if err != nil {
		return collectedResourceInventory{}, err
	}
	entries, skippedRows, err := inventoryResourceEntries(snapshot, environment, site, observedAt)
	if err != nil {
		return collectedResourceInventory{}, err
	}
	sort.Slice(entries, func(i, j int) bool {
		leftName, rightName := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if leftName != rightName {
			return leftName < rightName
		}
		leftProject, rightProject := strings.ToLower(entries[i].ProjectPath), strings.ToLower(entries[j].ProjectPath)
		if leftProject != rightProject {
			return leftProject < rightProject
		}
		return entries[i].LUID < entries[j].LUID
	})
	inventory := collectedResourceInventory{
		filtered: option.Filter != "",
		entries:  entries, requestIDs: append([]string(nil), snapshot.TableauRequestIDs...),
		skippedRows: skippedRows, kind: inventoryKind(scope),
	}
	if len(entries) > 10000 {
		return collectedResourceInventory{}, errors.New("--all exceeds the 10000-record bound; use narrower filters")
	}
	return inventory, nil
}

func (i *collectedResourceInventory) publish(ctx context.Context, store *corecache.Store, environment, site string, observedAt time.Time) {
	if i.skippedRows > 0 {
		i.cacheErr = errors.New("incomplete live inventory cannot replace a complete cache scope")
		return
	}
	if i.filtered {
		i.cacheErr = store.UpsertResources(ctx, i.entries)
		return
	}
	i.published, i.cacheErr = store.ReplaceResourceScope(ctx, corecache.ResourceScopeReplacement{
		Environment: environment, Site: site, Kind: i.kind, Source: "tableau-rest", GeneratedAt: observedAt, Entries: i.entries,
	})
}

func (i collectedResourceInventory) warningSource(observedAt time.Time) *readsource.Metadata {
	if i.skippedRows == 0 {
		return liveInventoryWarningSource(observedAt)
	}
	value := readsource.Live(observedAt)
	value.Coverage = readsource.CoveragePartial
	value.CoverageReason = "malformed_records_skipped"
	value.CacheWarning = i.incompleteWarning()
	return &value
}

func (i collectedResourceInventory) warningHelp() string {
	if i.skippedRows == 0 {
		return inventoryRefreshWarningHelp
	}
	return i.incompleteWarning() + " Retry the live command or use narrower filters for the available records."
}

func (i collectedResourceInventory) incompleteWarning() string {
	record := i.kind + " record"
	if i.skippedRows != 1 {
		record += "s"
	}
	return fmt.Sprintf("The live inventory skipped %d malformed %s, so coverage is incomplete and the local cache snapshot was not updated.", i.skippedRows, record)
}

type inventoryMemoryReader struct {
	entries   []corecache.ResourceEntry
	requestID string
}

func (i collectedResourceInventory) memoryReader() inventoryMemoryReader {
	return inventoryMemoryReader{entries: i.entries, requestID: finalRequestID(i.requestIDs)}
}

func (r inventoryMemoryReader) page(number, size int) []corecache.ResourceEntry {
	start := min((number-1)*size, len(r.entries))
	end := min(start+size, len(r.entries))
	return r.entries[start:end]
}

func decodeInventoryPage[T any](entries []corecache.ResourceEntry) ([]T, error) {
	items := make([]T, len(entries))
	for index, entry := range entries {
		if err := json.Unmarshal(entry.Payload, &items[index]); err != nil {
			return nil, fmt.Errorf("decode live inventory row: %w", err)
		}
	}
	return items, nil
}

func (r inventoryMemoryReader) ListWorkbooks(_ context.Context, input workbookops.ListPageRequest) (workbookops.ListPage, error) {
	items, err := decodeInventoryPage[workbookops.Record](r.page(input.PageNumber, input.PageSize))
	return workbookops.ListPage{Number: input.PageNumber, Size: input.PageSize, Total: len(r.entries), Workbooks: items, RequestID: r.requestID}, err
}

func (r inventoryMemoryReader) ListDatasources(_ context.Context, input datasourceops.ListPageRequest) (datasourceops.ListPage, error) {
	items, err := decodeInventoryPage[datasourceops.Record](r.page(input.PageNumber, input.PageSize))
	return datasourceops.ListPage{Number: input.PageNumber, Size: input.PageSize, Total: len(r.entries), Datasources: items, RequestID: r.requestID}, err
}

func (r inventoryMemoryReader) ListFlows(_ context.Context, input flowops.ListPageRequest) (flowops.ListPage, error) {
	items, err := decodeInventoryPage[flowops.Record](r.page(input.PageNumber, input.PageSize))
	return flowops.ListPage{Number: input.PageNumber, Size: input.PageSize, Total: len(r.entries), Flows: items, RequestID: r.requestID}, err
}

type projectInventoryReader struct {
	executor          tableaucache.Executor
	environment, site string
	observedAt        time.Time
	options           inventoryCollectionOptions
	request           tableauproject.ListRequest
	inventory         collectedResourceInventory
}

func (r *projectInventoryReader) ListProjects(ctx context.Context, input projectops.PageRequest) (projectops.Page, error) {
	// A second first page requests the owner LUID fallback. A partial
	// name match cannot establish that the owner name was absent.
	if input.PageNumber == 1 && r.inventory.skippedRows == 0 {
		options := r.options
		if input.OwnerName != r.request.OwnerName {
			request := r.request
			request.OwnerName = input.OwnerName
			filter, err := tableauproject.ListFilter(request)
			if err != nil {
				return projectops.Page{}, err
			}
			options.Filter = filter
		}
		inventory, err := readResourceInventory(ctx, r.executor, tableaucache.ScopeProjects, r.environment, r.site, r.observedAt, options)
		if err != nil {
			return projectops.Page{}, inventoryRefreshError("project.list", r.environment, r.site, err)
		}
		r.inventory = inventory
	}
	reader := r.inventory.memoryReader()
	items, err := decodeInventoryPage[projectops.ListProject](reader.page(input.PageNumber, input.PageSize))
	return projectops.Page{Number: input.PageNumber, Size: input.PageSize, Total: len(reader.entries), Projects: items, RequestID: reader.requestID}, err
}

func (r inventoryMemoryReader) ListUsers(_ context.Context, input userops.ListPageRequest) (userops.ListPage, error) {
	items, err := decodeInventoryPage[userops.Record](r.page(input.PageNumber, input.PageSize))
	return userops.ListPage{Number: input.PageNumber, Size: input.PageSize, Total: len(r.entries), Users: items, RequestID: r.requestID}, err
}

func (r inventoryMemoryReader) ListGroups(_ context.Context, input groupops.ListPageRequest) (groupops.ListPage, error) {
	items, err := decodeInventoryPage[groupops.Record](r.page(input.PageNumber, input.PageSize))
	return groupops.ListPage{Number: input.PageNumber, Size: input.PageSize, Total: len(r.entries), Groups: items, RequestID: r.requestID}, err
}

func inventoryResourceEntries(snapshot tableaucache.InventorySnapshot, environment, site string, observedAt time.Time) ([]corecache.ResourceEntry, int, error) {
	projects, err := inventoryProjects(snapshot, true)
	if err != nil {
		return nil, 0, err
	}
	entries := make([]corecache.ResourceEntry, 0, len(snapshot.Rows))
	skippedRows := snapshot.SkippedRows
	for _, row := range snapshot.Rows {
		entry, err := inventoryResourceEntry(snapshot.Scope, row, projects, environment, site, observedAt)
		if err != nil {
			skippedRows++
			continue
		}
		entries = append(entries, entry)
	}
	return entries, skippedRows, nil
}

type inventoryProject struct {
	name   string
	parent string
	path   string
}

func inventoryProjects(snapshot tableaucache.InventorySnapshot, tolerant ...bool) (map[string]inventoryProject, error) {
	skipMalformed := len(tolerant) > 0 && tolerant[0]
	hasProjects := snapshot.Scope == tableaucache.ScopeProjects
	var rows [][]any
	for _, dependency := range snapshot.Dependencies {
		if dependency.Scope == tableaucache.ScopeProjects {
			rows = dependency.Rows
			hasProjects = true
			break
		}
	}
	if snapshot.Scope == tableaucache.ScopeProjects {
		// The selected identity and parent must also determine its path,
		// even if the unfiltered hierarchy observed a move or rename.
		if len(rows) == 0 {
			rows = snapshot.Rows
		} else {
			rows = slices.Concat(rows, snapshot.Rows)
		}
	}
	if !hasProjects && (snapshot.Scope == tableaucache.ScopeWorkbooks || snapshot.Scope == tableaucache.ScopeDatasources || snapshot.Scope == tableaucache.ScopeFlows) {
		return nil, errors.New("complete content inventory omitted project dependencies")
	}
	projects := make(map[string]inventoryProject, len(rows))
	for _, row := range rows {
		if len(row) < 3 {
			if skipMalformed {
				continue
			}
			return nil, errors.New("project inventory row is incomplete")
		}
		id, idOK := row[0].(string)
		name, nameOK := row[1].(string)
		parent, parentOK := row[2].(string)
		if !idOK || !nameOK || !parentOK || strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "" {
			if skipMalformed {
				continue
			}
			return nil, errors.New("project inventory returned incomplete authoritative identity")
		}
		// A slash in a display name does not invalidate authoritative LUIDs.
		// Path selection resolves ambiguity separately from inventory collection.
		projects[id] = inventoryProject{name: name, parent: parent}
	}
	state := make(map[string]uint8, len(projects))
	var resolve func(string) (string, error)
	resolve = func(id string) (string, error) {
		project, ok := projects[id]
		if !ok {
			return "", fmt.Errorf("project inventory omitted referenced project %q", id)
		}
		switch state[id] {
		case 1:
			return "", fmt.Errorf("project inventory contains a hierarchy cycle at %q", id)
		case 2:
			return project.path, nil
		}
		state[id] = 1
		path := project.name
		if project.parent != "" {
			parentPath, err := resolve(project.parent)
			if err != nil {
				return "", err
			}
			path = parentPath + "/" + project.name
		}
		project.path = path
		projects[id] = project
		state[id] = 2
		return path, nil
	}
	for id := range projects {
		if _, err := resolve(id); err != nil {
			if skipMalformed {
				continue
			}
			return nil, err
		}
	}
	return projects, nil
}

func inventoryResourceEntry(scope tableaucache.Scope, row []any, projects map[string]inventoryProject, environment, site string, observedAt time.Time) (corecache.ResourceEntry, error) {
	text := func(index int) (string, error) {
		if index >= len(row) {
			return "", errors.New("inventory row is incomplete")
		}
		if row[index] == nil {
			return "", nil
		}
		value, ok := row[index].(string)
		if !ok {
			return "", fmt.Errorf("inventory column %d is not text", index)
		}
		return value, nil
	}
	texts := func(indices ...int) ([]string, error) {
		values := make([]string, len(indices))
		for index, column := range indices {
			value, err := text(column)
			if err != nil {
				return nil, err
			}
			values[index] = value
		}
		return values, nil
	}
	payloadMap := func(index int) (map[string]any, error) {
		encoded, err := text(index)
		if err != nil {
			return nil, err
		}
		value := make(map[string]any)
		if err := json.Unmarshal([]byte(encoded), &value); err != nil {
			return nil, fmt.Errorf("decode complete inventory projection: %w", err)
		}
		return value, nil
	}
	id, err := text(0)
	if err != nil {
		return corecache.ResourceEntry{}, err
	}
	name, err := text(1)
	if err != nil {
		return corecache.ResourceEntry{}, err
	}
	entry := corecache.ResourceEntry{Environment: environment, Site: site, Kind: inventoryKind(scope), LUID: id, Name: name, Coverage: "summary", ObservedAt: observedAt}
	var payload map[string]any
	switch scope {
	case tableaucache.ScopeWorkbooks:
		values, err := texts(2, 3, 5)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		projectID, ownerID, updatedAt := values[0], values[1], values[2]
		project, ok := projects[projectID]
		if !ok || project.path == "" {
			return corecache.ResourceEntry{}, fmt.Errorf("workbook %q references unknown project %q", id, projectID)
		}
		entry.ProjectPath, entry.Owner = project.path, ownerID
		entry.ProjectLUID = projectID
		payload, err = payloadMap(6)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["project_luid"], payload["project_path"], payload["owner_luid"], payload["updated_at"] = id, name, projectID, project.path, ownerID, updatedAt
	case tableaucache.ScopeDatasources:
		values, err := texts(2, 3, 4)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		projectID, ownerID, updatedAt := values[0], values[1], values[2]
		project, ok := projects[projectID]
		if !ok || project.path == "" {
			return corecache.ResourceEntry{}, fmt.Errorf("datasource %q references unknown project %q", id, projectID)
		}
		entry.ProjectPath, entry.Owner = project.path, ownerID
		entry.ProjectLUID = projectID
		payload, err = payloadMap(5)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["project_luid"], payload["project_name"], payload["project_path"], payload["owner_luid"], payload["updated_at"] = id, name, projectID, project.name, project.path, ownerID, updatedAt
	case tableaucache.ScopeFlows:
		values, err := texts(2, 3, 4, 5)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		projectID, ownerID, fileType, updatedAt := values[0], values[1], values[2], values[3]
		project, ok := projects[projectID]
		if !ok || project.path == "" {
			return corecache.ResourceEntry{}, fmt.Errorf("flow %q references unknown project %q", id, projectID)
		}
		entry.ProjectPath, entry.Owner = project.path, ownerID
		entry.ProjectLUID = projectID
		payload, err = payloadMap(6)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["project_luid"], payload["project_name"], payload["project_path"], payload["owner_luid"], payload["file_type"], payload["updated_at"] = id, name, projectID, project.name, project.path, ownerID, fileType, updatedAt
	case tableaucache.ScopeProjects:
		values, err := texts(2, 3, 4)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		parentID, description, ownerID := values[0], values[1], values[2]
		project := projects[id]
		if project.path == "" {
			return corecache.ResourceEntry{}, fmt.Errorf("project %q has no canonical hierarchy path", id)
		}
		topLevel := parentID == ""
		entry.ProjectPath, entry.Owner = project.path, ownerID
		payload, err = payloadMap(5)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["parent_luid"], payload["description"], payload["owner_luid"], payload["top_level"] = id, name, parentID, description, ownerID, topLevel
	case tableaucache.ScopeUsers:
		values, err := texts(2, 3, 4)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		email, siteRole, lastLogin := values[0], values[1], values[2]
		payload, err = payloadMap(5)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["email"], payload["site_role"], payload["last_login"] = id, name, email, siteRole, lastLogin
	case tableaucache.ScopeGroups:
		values, err := texts(2)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		domain := values[0]
		payload, err = payloadMap(3)
		if err != nil {
			return corecache.ResourceEntry{}, err
		}
		payload["luid"], payload["name"], payload["domain"] = id, name, domain
	default:
		return corecache.ResourceEntry{}, fmt.Errorf("unsupported complete inventory scope %q", scope)
	}
	entry.Payload, err = json.Marshal(payload)
	return entry, err
}

func inventoryKind(scope tableaucache.Scope) string {
	switch scope {
	case tableaucache.ScopeWorkbooks:
		return "workbook"
	case tableaucache.ScopeDatasources:
		return "datasource"
	case tableaucache.ScopeFlows:
		return "flow"
	case tableaucache.ScopeProjects:
		return "project"
	case tableaucache.ScopeUsers:
		return "user"
	case tableaucache.ScopeGroups:
		return "group"
	default:
		return ""
	}
}

func liveInventorySource(observedAt time.Time, generationID string) *readsource.Metadata {
	value := readsource.LiveInventory(observedAt, generationID)
	return &value
}

func liveInventoryWarningSource(observedAt time.Time) *readsource.Metadata {
	value := readsource.LiveInventoryWarning(observedAt)
	return &value
}

func finalRequestID(requestIDs []string) string {
	if len(requestIDs) == 0 {
		return ""
	}
	return requestIDs[len(requestIDs)-1]
}

func inventoryRefreshError(operation, environment, site string, err error) error {
	retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Retry the live list; the previous cache snapshot remains unchanged.")
	return &errs.Error{
		ID: operation + ".inventory_refresh_failed", Kind: errs.KindOperation, Operation: operation,
		Environment: environment, Site: site, Summary: "Complete live inventory refresh failed.", Cause: err,
		Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(err),
	}
}

func validateInventoryAll(all bool, source *readsource.Metadata) error {
	if all && (source == nil || source.Coverage != readsource.CoverageComplete) {
		return errs.New(errs.KindRuntime, "--all requires complete inventory coverage; refresh the cache or retry the live list")
	}
	return nil
}

type inventoryCollectionOptions struct {
	MaxConcurrency int
	Filter         string
}

// Legacy process-boundary cursors can still target a previously stored snapshot.
func legacyInventorySnapshot(value string) bool {
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return false
	}
	for _, key := range []string{"c", "Snapshot"} {
		var token string
		if json.Unmarshal(fields[key], &token) == nil && token != "" {
			return true
		}
	}
	return false
}
