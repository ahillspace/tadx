package cache

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// InventorySnapshot is one deterministic Tableau resource inventory.
// Columns and Rows use the package's fixed positional schema so callers can
// adapt one traversal to resource-specific action types without another REST
// pagination implementation.
type InventorySnapshot struct {
	Scope Scope
	// Filter identifies the collected population. A filtered snapshot is not
	// a complete unfiltered scope and must not replace an unfiltered cache.
	Filter            string
	Columns           []Column
	Rows              [][]any
	Dependencies      []InventoryTable
	Total             int
	Requests          int64
	TableauRequestIDs []string
	FinalConcurrency  int
	SkippedRows       int
	// PersonalSpaceWorkbooks identifies explicitly projectless workbooks by LUID.
	PersonalSpaceWorkbooks map[string]struct{}
}

// InventoryTable contains the valid rows from one implicit dependency scope.
type InventoryTable struct {
	Scope   Scope
	Columns []Column
	Rows    [][]any
}

// InventoryOptions selects explicit tolerance for malformed inventory records.
type InventoryOptions struct {
	// Filter is a provider filter constructed by the resource adapter. It only
	// applies to the selected root scope, never its prerequisite inventory.
	Filter string
	// SkipMalformedRecords excludes invalid records but retains strict XML,
	// pagination, transport, and duplicate-identity validation.
	SkipMalformedRecords bool
	// MaxRows caps the selected root population before pagination fan-out.
	// Zero retains the engine bound; prerequisite inventories are not capped.
	MaxRows int
}

// CollectInventory traverses all requested and dependency pages, then returns
// valid rows in authoritative LUID order. By default malformed records fail the
// collection; tolerant callers must account for SkippedRows before publishing.
func (e *Engine) CollectInventory(ctx context.Context, scope Scope, options ...InventoryOptions) (InventorySnapshot, error) {
	if !isInventoryScope(scope) {
		return InventorySnapshot{}, fmt.Errorf("cache scope %q is not a resource inventory", scope)
	}
	writer := &inventoryWriter{rows: make(map[Scope][][]any)}
	var selected InventoryOptions
	if len(options) > 0 {
		selected = options[0]
	}
	if selected.MaxRows < 0 || selected.MaxRows > maximumRowsPerScope {
		return InventorySnapshot{}, fmt.Errorf("cache inventory maximum rows must be between 1 and %d, or zero for the engine bound", maximumRowsPerScope)
	}
	var limiter *adaptiveLimiter
	if scope == ScopeProjects && selected.Filter != "" {
		if e == nil || e.executor == nil {
			return InventorySnapshot{}, errors.New("cache engine is not configured")
		}
		limiter = newAdaptiveLimiter(e.config.InitialConcurrency, e.config.MaxConcurrency)
	}
	optionsForRun := runOptions{tolerateMalformed: selected.SkipMalformedRecords, rootScope: scope, filter: selected.Filter, limiter: limiter, maxRows: selected.MaxRows}
	if scope == ScopeWorkbooks {
		optionsForRun.personalSpaceWorkbooks = make(map[string]struct{})
	}
	result, err := e.run(ctx, RunRequest{RequestedScopes: []Scope{scope}}, writer, optionsForRun)
	if err != nil {
		return InventorySnapshot{}, err
	}
	columns, ok := ColumnsForScope(scope)
	if !ok {
		return InventorySnapshot{}, fmt.Errorf("cache scope %q has no fixed schema", scope)
	}
	rows := writer.snapshot(scope)
	sortInventoryRows(rows)
	if int64(len(rows)) != result.Counts[scope] {
		return InventorySnapshot{}, errors.New("cache inventory row count changed while collecting")
	}
	dependencies := make([]InventoryTable, 0, len(result.ImplicitScopes))
	if scope == ScopeProjects && selected.Filter != "" && missingProjectParent(rows) {
		hierarchy := &inventoryWriter{rows: make(map[Scope][][]any)}
		hierarchyResult, err := e.run(ctx, RunRequest{RequestedScopes: []Scope{ScopeProjects}}, hierarchy, runOptions{limiter: limiter})
		if err != nil {
			return InventorySnapshot{}, err
		}
		result.FinalConcurrency = hierarchyResult.FinalConcurrency
		hierarchyRows := hierarchy.snapshot(ScopeProjects)
		sortInventoryRows(hierarchyRows)
		dependencies = append(dependencies, InventoryTable{Scope: ScopeProjects, Columns: columns, Rows: hierarchyRows})
		result.Requests += hierarchyResult.Requests
		ids := make(map[string]struct{})
		for _, id := range append(result.TableauRequestIDs, hierarchyResult.TableauRequestIDs...) {
			ids[id] = struct{}{}
		}
		result.TableauRequestIDs = make([]string, 0, len(ids))
		for id := range ids {
			result.TableauRequestIDs = append(result.TableauRequestIDs, id)
		}
		sort.Strings(result.TableauRequestIDs)
	}
	for _, dependencyScope := range result.ImplicitScopes {
		dependencyColumns, ok := ColumnsForScope(dependencyScope)
		if !ok {
			return InventorySnapshot{}, fmt.Errorf("cache dependency scope %q has no fixed schema", dependencyScope)
		}
		dependencyRows := writer.snapshot(dependencyScope)
		sortInventoryRows(dependencyRows)
		if int64(len(dependencyRows)) != result.Counts[dependencyScope] {
			return InventorySnapshot{}, errors.New("cache dependency row count changed while collecting")
		}
		dependencies = append(dependencies, InventoryTable{Scope: dependencyScope, Columns: dependencyColumns, Rows: dependencyRows})
	}
	return InventorySnapshot{
		Scope:                  scope,
		Filter:                 selected.Filter,
		Columns:                columns,
		Rows:                   rows,
		Dependencies:           dependencies,
		Total:                  len(rows),
		Requests:               result.Requests,
		TableauRequestIDs:      append([]string(nil), result.TableauRequestIDs...),
		FinalConcurrency:       result.FinalConcurrency,
		SkippedRows:            result.SkippedRows[scope],
		PersonalSpaceWorkbooks: optionsForRun.personalSpaceWorkbooks,
	}, nil
}

func missingProjectParent(rows [][]any) bool {
	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		ids[row[0].(string)] = true
	}
	for _, row := range rows {
		if parent := row[2].(string); parent != "" && !ids[parent] {
			return true
		}
	}
	return false
}

func isInventoryScope(scope Scope) bool {
	switch scope {
	case ScopeUsers, ScopeGroups, ScopeProjects, ScopeWorkbooks, ScopeDatasources, ScopeFlows, ScopeViews:
		return true
	default:
		return false
	}
}

// Collectors hand off fresh rows to the single batch pump. CollectInventory
// reads and sorts them after the engine joins the pump.
type inventoryWriter struct {
	rows map[Scope][][]any
}

func (w *inventoryWriter) WriteBatch(_ context.Context, batch Batch) error {
	if !isInventoryScope(batch.Scope) {
		return nil
	}
	if len(batch.Columns) == 0 || batch.Columns[0].Name != "id" {
		return fmt.Errorf("cache scope %q omitted its authoritative identity column", batch.Scope)
	}
	for _, row := range batch.Rows {
		if len(row) != len(batch.Columns) {
			return fmt.Errorf("cache scope %q returned a row with %d values for %d columns", batch.Scope, len(row), len(batch.Columns))
		}
		identity, ok := row[0].(string)
		if !ok || strings.TrimSpace(identity) == "" {
			return fmt.Errorf("cache scope %q returned an invalid authoritative identity", batch.Scope)
		}
		w.rows[batch.Scope] = append(w.rows[batch.Scope], row)
	}
	return nil
}

func (w *inventoryWriter) snapshot(scope Scope) [][]any {
	if rows := w.rows[scope]; rows != nil {
		return rows
	}
	return [][]any{}
}

func sortInventoryRows(rows [][]any) {
	sort.Slice(rows, func(left, right int) bool {
		return rows[left][0].(string) < rows[right][0].(string)
	})
}
