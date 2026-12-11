package search

import (
	"context"
	"fmt"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/paging"
	"github.com/ahillspace/tadx/internal/value"
	"reflect"
	"slices"
	"strings"
)

const maxMatches = 10000

type Input struct {
	Environment, Site, Query, TableID string
	Types                             []string
	Limit                             int
	All                               bool
}
type Reader interface {
	DiscoverDatabases(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataDatabase], error)
	DiscoverTables(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error)
	DiscoverColumns(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error)
}

type Item struct {
	value.MetadataIdentity
	Parent      value.MetadataIdentity `json:"parent"`
	Description *string                `json:"description,omitempty"`
	FullName    string                 `json:"full_name,omitempty"`
	Schema      string                 `json:"schema,omitempty"`
}
type Output struct {
	Status      string      `json:"status"`
	Environment string      `json:"environment,omitempty"`
	Site        string      `json:"site,omitempty"`
	Query       string      `json:"query"`
	Page        output.Page `json:"page"`
	Items       []Item      `json:"items"`
	Complete    bool        `json:"complete"`
	Scanned     int         `json:"scanned"`
	MatchMode   string      `json:"match_mode"`
	ObservedAt  string      `json:"observed_at,omitempty"`
	RequestID   string      `json:"tableau_request_id,omitempty"`
	NextCommand string      `json:"next_command,omitempty"`
}
type compactItem struct {
	LUID             string `json:"luid"`
	MetadataID       string `json:"metadata_id"`
	Type             string `json:"type"`
	Name             string `json:"name"`
	ParentLUID       string `json:"parent_luid"`
	ParentMetadataID string `json:"parent_metadata_id"`
	FullName         string `json:"full_name,omitempty"`
	Schema           string `json:"schema,omitempty"`
}

func (o Output) CompactOutput() any {
	rows := make([]compactItem, len(o.Items))
	for i, v := range o.Items {
		rows[i] = compactItem{LUID: v.LUID, MetadataID: v.MetadataID, Type: v.Type, Name: v.Name, ParentLUID: v.Parent.LUID, ParentMetadataID: v.Parent.MetadataID, FullName: v.FullName, Schema: v.Schema}
	}
	return struct {
		Status      string        `json:"status"`
		Environment string        `json:"environment,omitempty"`
		Site        string        `json:"site,omitempty"`
		Page        output.Page   `json:"page"`
		Items       []compactItem `json:"items"`
		Complete    bool          `json:"complete"`
		Scanned     int           `json:"scanned"`
		MatchMode   string        `json:"match_mode"`
		Details     string        `json:"details"`
		NextCommand string        `json:"next_command,omitempty"`
	}{o.Status, o.Environment, o.Site, o.Page, rows, o.Complete, o.Scanned, o.MatchMode, "--full", o.NextCommand}
}
func (o Output) FullOutput() any { return o }
func ValidateInput(in Input) error {
	if in.TableID != strings.TrimSpace(in.TableID) || strings.ContainsAny(in.TableID, "\x00\r\n") {
		return usage("table identity must be exact and contain no whitespace or control characters")
	}
	if strings.TrimSpace(in.Query) == "" || len(in.Query) > 4096 {
		return usage("provide a nonempty bounded catalog search query")
	}
	if !slices.Equal(in.Types, []string{"column"}) && (in.Query != strings.TrimSpace(in.Query) || strings.ContainsAny(in.Query, "\x00\r\n")) {
		return usage("database and table search text cannot contain surrounding whitespace, NUL, or line breaks")
	}
	if in.Limit < 0 || in.Limit > maxMatches || in.All && in.Limit != 0 {
		return usage("use --limit between 1 and 10000, or --all")
	}
	seen := map[string]bool{}
	for _, kind := range in.Types {
		if !slices.Contains([]string{"database", "table", "column"}, kind) || seen[kind] {
			return usage("types must be unique database, table, or column values")
		}
		seen[kind] = true
		if kind == "column" && strings.TrimSpace(in.TableID) == "" {
			return usage("column search requires --table-id to bound the local scan")
		}
	}
	return nil
}
func Execute(ctx context.Context, reader Reader, in Input) (out Output, err error) {
	defer func() {
		if err != nil && out.Status != "" {
			out.Status, out.Complete, out.Page.MoreAvailable = "partial", false, true
			out.Page.Returned = len(out.Items)
		}
	}()
	if err := ValidateInput(in); err != nil {
		return Output{}, err
	}
	if reader == nil {
		return Output{}, usage("catalog search is not configured")
	}
	limit := in.Limit
	if limit == 0 {
		limit = 25
	}
	if in.All {
		limit = maxMatches
	}
	types := in.Types
	if len(types) == 0 {
		types = []string{"database", "table"}
	}
	out = Output{Status: "found", Environment: in.Environment, Site: in.Site, Query: in.Query, Page: output.Page{Limit: limit, Total: -1}, Items: []Item{}, Complete: true, MatchMode: "metadata_text"}
	if slices.Contains(types, "column") {
		out.MatchMode = "metadata_text_and_scoped_column_substring"
	}
	total, totalKnown := 0, true
	columnScanLimit := 1000
	if in.All {
		columnScanLimit = 10000
	}
	canScanMore := false
	for _, kind := range types {
		if len(out.Items) >= limit {
			totalKnown = false
			out.Complete = false
			break
		}
		cursor := ""
		seen := map[string]bool{}
		identities := map[string]Item{}
		var coverage paging.MetadataCoverage
		scanned, kindTotal := 0, 0
		for pageNumber := 0; pageNumber < 1000; pageNumber++ {
			size := min(100, limit-len(out.Items))
			if kind == "column" {
				size = min(100, columnScanLimit-scanned)
			}
			query := value.MetadataQuery{Text: in.Query, Limit: size, Cursor: cursor, OmitTags: true}
			page := value.MetadataPage[Item]{}
			var err error
			switch kind {
			case "database":
				var p value.MetadataPage[value.MetadataDatabase]
				p, err = reader.DiscoverDatabases(ctx, query)
				page = mapPage(p, func(v value.MetadataDatabase) Item {
					return Item{MetadataIdentity: v.MetadataIdentity, Description: v.Description}
				})
			case "table":
				var p value.MetadataPage[value.MetadataTable]
				p, err = reader.DiscoverTables(ctx, query)
				page = mapPage(p, func(v value.MetadataTable) Item {
					return Item{MetadataIdentity: v.MetadataIdentity, Parent: v.Database, Description: v.Description, FullName: v.FullName, Schema: v.Schema}
				})
			case "column":
				query.Text = ""
				query.ParentLUID = in.TableID
				var p value.MetadataPage[value.MetadataColumn]
				p, err = reader.DiscoverColumns(ctx, query)
				page = mapPage(p, func(v value.MetadataColumn) Item {
					return Item{MetadataIdentity: v.MetadataIdentity, Parent: v.Table, Description: v.Description}
				})
			}
			if err != nil {
				return out, failure(in, err)
			}
			if len(page.Items) > size {
				return out, failure(in, fmt.Errorf("provider exceeded bounded page size"))
			}
			out.ObservedAt = page.ObservedAt
			out.RequestID = page.TableauRequestID
			for _, item := range page.Items {
				out.Scanned++
				scanned++
				key := item.MetadataID
				if key == "" {
					key = item.LUID
				}
				if key == "" {
					return out, failure(in, fmt.Errorf("catalog search returned incomplete identity"))
				}
				if prior, ok := identities[key]; ok {
					if !reflect.DeepEqual(prior, item) {
						return out, failure(in, fmt.Errorf("conflicting duplicate search identity"))
					}
					continue
				}
				identities[key] = item
				if kind == "column" {
					if !matches(item, in.Query) {
						continue
					}
					kindTotal++
				}
				if len(out.Items) < limit {
					out.Items = append(out.Items, item)
				} else {
					out.Complete = false
				}
			}
			out.Page.Returned = len(out.Items)
			if e := coverage.Page(page.Total, len(identities), page.NextCursor == ""); e != nil {
				return out, failure(in, e)
			}
			if kind != "column" {
				kindTotal = page.Total
			}
			if page.NextCursor == "" {
				totalKnown = totalKnown && page.Complete
				out.Complete = out.Complete && page.Complete
				break
			}
			if seen[page.NextCursor] {
				return out, failure(in, fmt.Errorf("repeated metadata search cursor"))
			}
			seen[page.NextCursor] = true
			cursor = page.NextCursor
			if len(out.Items) >= limit || kind == "column" && scanned >= columnScanLimit {
				if kind == "column" {
					totalKnown = false
					canScanMore = !in.All && len(out.Items) < limit
				}
				out.Complete = false
				break
			}
			if pageNumber == 999 {
				return out, failure(in, fmt.Errorf("catalog search traversal exceeded page bound"))
			}
		}
		total += kindTotal
	}
	if totalKnown {
		out.Page.Total = total
	}
	out.Page.MoreAvailable = !out.Complete
	if !out.Complete {
		out.Status = "partial"
		if canScanMore || len(out.Items) >= limit && limit < maxMatches {
			out.NextCommand = nextCommand(in)
		}
	}
	return out, nil
}
func nextCommand(in Input) string {
	args := []string{"catalog", "search", in.Query, "--all"}
	for _, kind := range in.Types {
		args = append(args, "--type", kind)
	}
	if in.TableID != "" {
		args = append(args, "--table-id", in.TableID)
	}
	return commandhint.Environment(in.Environment, args...)
}
func mapPage[T any](p value.MetadataPage[T], f func(T) Item) value.MetadataPage[Item] {
	out := value.MetadataPage[Item]{NextCursor: p.NextCursor, Complete: p.Complete, Total: p.Total, ObservedAt: p.ObservedAt, TableauRequestID: p.TableauRequestID}
	for _, v := range p.Items {
		out.Items = append(out.Items, f(v))
	}
	return out
}
func matches(v Item, q string) bool {
	q = strings.ToLower(q)
	return strings.Contains(strings.ToLower(v.Name), q) || (v.Description != nil && strings.Contains(strings.ToLower(*v.Description), q))
}
func usage(s string) error {
	return &errs.Error{ID: "catalog.search.usage", Kind: errs.KindUsage, Operation: "catalog.search", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Correct the catalog search query and scope."}
}
func failure(in Input, cause error) error {
	retry, advice := errs.CompleteRetryAdvice(cause, "Review catalog search scope and permissions.")
	return &errs.Error{ID: "catalog.search.failed", Kind: errs.KindOperation, Operation: "catalog.search", Environment: in.Environment, Site: in.Site, Summary: "Catalog search failed.", Cause: cause, Retryable: retry, CorrectiveAction: advice, TableauRequestID: errs.TableauRequestID(cause)}
}
