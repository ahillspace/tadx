package search

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/output"
)

// CacheTypeObservation describes the bounded local evidence available for one
// type when a wider cached search cannot satisfy its required scope.
type CacheTypeObservation struct {
	Type, Coverage string
	Stale          bool
	Count          int
}

// CacheRecovery describes local scope evidence for a rejected cached search.
type CacheRecovery struct {
	Required  []string
	Available []CacheTypeObservation
	Missing   []string
}

type Source interface {
	Search(context.Context, Input, []string) (Result, error)
}

// Types expands a public type selector in a stable order.
func Types(selector string) ([]string, error) {
	switch selector {
	case "":
		return []string{"datasource", "definition", "flow", "group", "metric", "project", "user", "workbook"}, nil
	case "content":
		return []string{"datasource", "flow", "project", "workbook"}, nil
	case "admin":
		return []string{"group", "user"}, nil
	case "pulse":
		return []string{"definition", "metric"}, nil
	case "workbook", "datasource", "flow", "project", "user", "group", "definition", "metric":
		return []string{selector}, nil
	default:
		return nil, fmt.Errorf("unsupported search type %q; use workbook, datasource, flow, project, user, group, definition, metric, content, admin, or pulse; omit --type to search all types", selector)
	}
}

func Execute(ctx context.Context, source Source, input Input, types []string) (Output, error) {
	input.Terms = strings.TrimSpace(input.Terms)
	if input.Limit == 0 {
		input.Limit = 20
	}
	request := input
	var err error
	request.Cursor, err = decodeCursor(input.Cursor, input)
	if err != nil {
		return Output{}, searchError(errs.KindUsage, input, "Search cursor does not match the selected source and filters.", err)
	}
	result, err := searchPages(ctx, source, request, types)
	if err != nil {
		var invalid interface{ InvalidCacheCursor() bool }
		var invalidSearch interface{ InvalidSearchCursor() bool }
		var unavailable interface{ CacheScopeUnavailable() bool }
		if (errors.As(err, &invalid) && invalid.InvalidCacheCursor()) || (errors.As(err, &invalidSearch) && invalidSearch.InvalidSearchCursor()) {
			return Output{}, searchError(errs.KindUsage, input, "Search cursor is invalid; start a new search.", err)
		}
		if input.Cache && errors.As(err, &unavailable) && unavailable.CacheScopeUnavailable() {
			return Output{}, cacheUnavailableError(input, err)
		}
		return Output{}, searchError(errs.KindOperation, input, "Search failed.", err)
	}
	if len(result.Items) > input.Limit {
		return Output{}, searchError(errs.KindOperation, input, "Search source exceeded the requested result bound.", nil)
	}
	allowed := make(map[string]bool, len(types))
	for _, kind := range types {
		allowed[kind] = true
	}
	seen := make(map[string]bool, len(result.Items))
	items := append([]Item{}, result.Items...)
	for _, item := range items {
		key := item.Type + ":" + item.LUID
		if strings.TrimSpace(item.LUID) == "" || (strings.TrimSpace(item.Name) == "" && item.Type != "metric") || !allowed[item.Type] || seen[key] {
			return Output{}, searchError(errs.KindOperation, input, "Search source returned an invalid or duplicate authoritative identity.", nil)
		}
		seen[key] = true
	}
	page := result.Page
	page.Returned = len(items)
	page.Limit = input.Limit
	page.MoreAvailable = page.MoreAvailable || page.NextCursor != ""
	if page.NextCursor != "" {
		page.NextCursor = encodeCursor(page.NextCursor, input)
	}
	sourceName := result.Source
	if sourceName == "" {
		sourceName = "live"
	}
	warnings := append([]string{}, result.Warnings...)
	if input.Cache {
		sourceName = "cache"
		warnings = append([]string{"Cache absence does not establish remote absence; resolve authoritative LUIDs live before mutations."}, warnings...)
	}
	var scope *Scope
	if !input.Cache && input.Environment != "" && input.SiteResolved {
		scope = &Scope{Environment: input.Environment, Site: input.Site}
	}
	return Output{Scope: scope, Source: sourceName, Page: page, Items: items, Generation: result.Generation, Warnings: output.BoundWarnings(warnings), Help: searchHelp(input.Environment, items)}, nil
}

func searchHelp(environment string, items []Item) []string {
	for _, item := range items {
		if item.LUID == "" {
			continue
		}
		switch item.Type {
		case "workbook", "datasource", "flow":
			return []string{commandhint.Environment(environment, "content", item.Type, "inspect", "--id", item.LUID)}
		case "project":
			return []string{commandhint.Environment(environment, "content", "project", "inspect", "--project-id", item.LUID)}
		}
	}
	return []string{commandhint.Command("capability", "list")}
}

// searchPages expands a larger result bound using stable 100-record source pages.
// Existing small-page cursors remain compatible; larger searches restart from
// the beginning when the caller increases --limit.
func searchPages(ctx context.Context, source Source, input Input, types []string) (Result, error) {
	if input.Limit <= 100 {
		result, err := source.Search(ctx, input, types)
		if err == nil && result.Page.NextCursor != "" && (strings.TrimSpace(result.Page.NextCursor) == "" || result.Page.NextCursor == input.Cursor) {
			return Result{}, errors.New("search source returned an invalid or repeated continuation token")
		}
		return result, err
	}
	request := input
	request.Limit = 100
	result := Result{Items: []Item{}}
	seen := map[string]bool{"": true}
	seenWarnings := make(map[string]bool)
	for pages := 0; pages < 100; pages++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		request.Budget = min(request.Limit, input.Limit-len(result.Items))
		page, err := source.Search(ctx, request, types)
		if err != nil {
			return Result{}, err
		}
		if len(page.Items) > request.Limit {
			return Result{}, errors.New("search source exceeded its page bound")
		}
		if page.Page.NextCursor != "" && (strings.TrimSpace(page.Page.NextCursor) == "" || seen[page.Page.NextCursor]) {
			return Result{}, errors.New("search source returned an invalid or repeated continuation token")
		}
		if pages == 0 {
			result.Source = page.Source
			if page.Generation != nil {
				result.Generation = new(*page.Generation)
			}
		} else if result.Generation != nil {
			if page.Generation == nil || result.Generation.ID != page.Generation.ID || result.Generation.Environment != page.Generation.Environment || result.Generation.Site != page.Generation.Site || result.Generation.GeneratedAt != page.Generation.GeneratedAt {
				result.Generation = nil
			} else {
				result.Generation.Stale = result.Generation.Stale || page.Generation.Stale
			}
		}
		if page.Source != "" && result.Source != "" && page.Source != result.Source {
			result.Source = "mixed"
		}
		result.Items = append(result.Items, page.Items...)
		for _, warning := range page.Warnings {
			if !seenWarnings[warning] {
				result.Warnings = append(result.Warnings, warning)
				seenWarnings[warning] = true
			}
		}
		result.Page.Total = page.Page.Total
		result.Page.UnresolvedMoreAvailable = result.Page.UnresolvedMoreAvailable || page.Page.UnresolvedMoreAvailable || (page.Page.MoreAvailable && page.Page.NextCursor == "")
		result.Page.MoreAvailable = result.Page.UnresolvedMoreAvailable || page.Page.MoreAvailable || page.Page.NextCursor != "" || len(result.Items) > input.Limit
		if len(result.Items) >= input.Limit || page.Page.NextCursor == "" {
			result.Items = result.Items[:min(input.Limit, len(result.Items))]
			if input.Cache && pages > 0 && result.Generation == nil {
				warnings := []string{UnsharedCacheGenerationWarning}
				for _, warning := range result.Warnings {
					if warning != UnsharedCacheGenerationWarning {
						warnings = append(warnings, warning)
					}
				}
				result.Warnings = warnings
			}
			return result, nil
		}
		request.Cursor = page.Page.NextCursor
		seen[request.Cursor] = true
	}
	return Result{}, errors.New("search exceeded its 100-page scan bound; narrow the search to establish matching results")
}

type cursorEnvelope struct {
	Version     int    `json:"v"`
	Fingerprint string `json:"f"`
	Cursor      string `json:"c"`
	Checksum    string `json:"s"`
}

func fingerprint(input Input) string {
	input.Cursor = ""
	data, _ := json.Marshal(input)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func checksum(version int, fingerprint, cursor string) string {
	data, _ := json.Marshal([]any{version, fingerprint, cursor})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func encodeCursor(upstream string, input Input) string {
	e := cursorEnvelope{Version: 1, Fingerprint: fingerprint(input), Cursor: upstream}
	e.Checksum = checksum(e.Version, e.Fingerprint, e.Cursor)
	data, _ := json.Marshal(e)
	return base64.RawURLEncoding.EncodeToString(data)
}
func decodeCursor(value string, input Input) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) > 16384 {
		return "", errors.New("oversized search cursor")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return "", err
	}
	var e cursorEnvelope
	if err = json.Unmarshal(data, &e); err != nil {
		return "", err
	}
	if e.Version != 1 || e.Cursor == "" || e.Fingerprint != fingerprint(input) || e.Checksum != checksum(e.Version, e.Fingerprint, e.Cursor) {
		return "", errors.New("invalid search cursor")
	}
	return e.Cursor, nil
}
func searchError(kind errs.Kind, input Input, summary string, cause error) error {
	retryable, correctiveAction := errs.CompleteRetryAdvice(cause, "Review the search source and filters, then retry.")
	return &errs.Error{ID: "search." + string(kind), Kind: kind, Operation: "search", Environment: input.Environment, Site: input.Site, Summary: summary, Cause: cause, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(cause)}
}

func cacheUnavailableError(input Input, cause error) error {
	structured := searchError(errs.KindUsage, input, "The requested type is not available in the selected cache.", cause).(*errs.Error)
	structured.Selector = input.Type
	var carrier interface{ CacheSearchRecovery() CacheRecovery }
	if !errors.As(cause, &carrier) {
		return structured
	}
	recovery := carrier.CacheSearchRecovery()
	if len(recovery.Required) == 0 {
		return structured
	}
	structured.Resource = strings.Join(recovery.Required, ",")
	structured.CorrectiveAction = cacheRecoveryAdvice(input, recovery)
	return structured
}

func cacheRecoveryAdvice(input Input, recovery CacheRecovery) string {
	available := make([]string, 0, len(recovery.Available))
	for _, observation := range recovery.Available {
		freshness := "current"
		if observation.Stale {
			freshness = "stale"
		}
		empty := ""
		if observation.Count == 0 {
			empty = ", empty"
		}
		available = append(available, fmt.Sprintf("%s (%s, %s%s)", observation.Type, observation.Coverage, freshness, empty))
	}
	if len(available) == 0 {
		available = append(available, "none")
	}
	parts := []string{
		"Requested type: " + input.Type + ".",
		"Required types: " + strings.Join(recovery.Required, ", ") + ".",
		"Available cached types: " + strings.Join(available, ", ") + ".",
		"Missing required types: " + strings.Join(recovery.Missing, ", ") + ".",
	}
	if input.ProjectPath != "" || input.Owner != "" {
		parts = append(parts, "No recovery command is shown because the selected filters cannot be represented safely by the search command.")
	} else if len(recovery.Available) > 0 {
		observation := recovery.Available[0]
		for _, candidate := range recovery.Available {
			if candidate.Count > 0 {
				observation = candidate
				break
			}
		}
		args := []string{"search"}
		leadingFlagTerm := strings.HasPrefix(input.Terms, "-")
		if input.Terms != "" && !leadingFlagTerm {
			args = append(args, input.Terms)
		}
		args = append(args, "--type", observation.Type, "--cache")
		if input.Limit > 0 && input.Limit != 20 {
			args = append(args, "--limit", fmt.Sprint(input.Limit))
		}
		command := ""
		if leadingFlagTerm {
			if input.Environment != "" {
				args = append(args, "--environment", input.Environment)
			}
			args = append(args, "--", input.Terms)
			command = commandhint.Command(args...)
		} else {
			command = commandhint.Environment(input.Environment, args...)
		}
		parts = append(parts, "Narrowing to the available types changes coverage and cannot establish complete "+input.Type+" inventory.")
		return strings.Join(parts, " ") + " Run this cache-only search for available observations: " + command
	} else {
		parts = append(parts, "No cache-only recovery command is available because none of the required types has cached scope.")
	}
	parts = append(parts, "Narrowing to the available types changes coverage and cannot establish complete "+input.Type+" inventory.")
	return strings.Join(parts, " ")
}
