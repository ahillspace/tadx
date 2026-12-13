package search

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/value"
)

type reader struct{ calls int }

func (r *reader) DiscoverDatabases(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataDatabase], error) {
	r.calls++
	return value.MetadataPage[value.MetadataDatabase]{Complete: true}, nil
}
func (r *reader) DiscoverTables(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error) {
	r.calls++
	return value.MetadataPage[value.MetadataTable]{Complete: true}, nil
}
func (r *reader) DiscoverColumns(_ context.Context, q value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.calls++
	if q.Text != "" {
		panic("fabricated column text filter")
	}
	return value.MetadataPage[value.MetadataColumn]{Items: []value.MetadataColumn{{MetadataIdentity: value.MetadataIdentity{LUID: "column", Name: "Sales Amount", Type: "column"}}}, Total: 1, Complete: true}, nil
}
func TestColumnScopeRequired(t *testing.T) {
	r := &reader{}
	_, err := Execute(context.Background(), r, Input{Query: "sales", Types: []string{"column"}})
	if err == nil || r.calls != 0 {
		t.Fatal("unscoped column scan accepted")
	}
}
func TestColumnMatchUsesBoundedLocalScan(t *testing.T) {
	r := &reader{}
	out, err := Execute(context.Background(), r, Input{Query: "sales", Types: []string{"column"}, TableID: "table"})
	if err != nil || len(out.Items) != 1 || !out.Complete || out.Scanned != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

type partialPages struct {
	reader
	queries []value.MetadataQuery
	mode    string
}

func (r *partialPages) DiscoverColumns(_ context.Context, q value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.queries = append(r.queries, q)
	if len(r.queries) == 2 && r.mode == "error" {
		return value.MetadataPage[value.MetadataColumn]{}, errors.New("later page unavailable")
	}
	name := "match"
	if len(r.queries) == 2 && r.mode == "duplicate" {
		name = "changed"
	}
	return value.MetadataPage[value.MetadataColumn]{Items: []value.MetadataColumn{{MetadataIdentity: value.MetadataIdentity{LUID: "column", MetadataID: "meta", Name: name}, Table: value.MetadataIdentity{LUID: "table"}}}, NextCursor: "next", Total: 2}, nil
}
func TestTraversalRetainsPartialEvidence(t *testing.T) {
	for _, mode := range []string{"error", "cursor", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			r := &partialPages{mode: mode}
			out, err := Execute(t.Context(), r, Input{Query: "match", Types: []string{"column"}, TableID: "table"})
			if err == nil || out.Status != "partial" || out.Complete || !out.Page.MoreAvailable || out.Page.Returned != 1 || len(out.Items) != 1 || out.Items[0].MetadataID != "meta" {
				t.Fatalf("partial=%+v error=%v", out, err)
			}
			checkPage(t, out, 1, -1, true, false)
			if len(r.queries) != 2 || r.queries[1].Cursor != "next" || r.queries[1].ParentLUID != "table" {
				t.Fatalf("queries=%+v", r.queries)
			}
		})
	}
}

type columnPages struct {
	reader
	last value.MetadataIdentity
}

func (r *columnPages) DiscoverColumns(_ context.Context, q value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.calls++
	first := value.MetadataColumn{MetadataIdentity: value.MetadataIdentity{MetadataID: "first", LUID: "one", Name: "sales"}}
	page := value.MetadataPage[value.MetadataColumn]{Total: 3, NextCursor: "next"}
	if q.Cursor == "" {
		page.Items = []value.MetadataColumn{
			first,
			{MetadataIdentity: value.MetadataIdentity{MetadataID: "second", LUID: "two", Name: "other"}},
		}
	} else {
		page.Items = []value.MetadataColumn{first, {MetadataIdentity: r.last}}
		page.NextCursor, page.Complete = "", true
		page.TableauRequestID, page.ObservedAt = "request-2", "later"
	}
	return page, nil
}

func TestColumnSearchChecksBothIdentitiesBeforeFiltering(t *testing.T) {
	for _, tc := range []struct {
		name, metadataID, luid string
		conflict               bool
	}{
		{"shared REST LUID", "third", "two", true},
		{"shared Metadata ID", "second", "three", true},
		{"separate namespaces", "two", "first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &columnPages{last: value.MetadataIdentity{MetadataID: tc.metadataID, LUID: tc.luid, Name: "sales"}}
			out, err := Execute(t.Context(), r, Input{Query: "sales", Types: []string{"column"}, TableID: "table"})
			if r.calls != 2 || out.Scanned != 4 || out.RequestID != "request-2" || out.ObservedAt != "later" {
				t.Fatalf("calls=%d out=%+v", r.calls, out)
			}
			if tc.conflict {
				var failure *errs.Error
				if !errors.As(err, &failure) || failure.ID != "catalog.search.failed" || out.Status != "partial" || len(out.Items) != 1 || out.Items[0].MetadataID != "first" {
					t.Fatalf("partial=%+v error=%v", out, err)
				}
				checkPage(t, out, 1, -1, true, false)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			checkPage(t, out, 2, 2, false, false)
		})
	}
}

func checkPage(t *testing.T, out Output, returned, total int, more, hint bool) {
	t.Helper()
	for _, projection := range []any{out.CompactOutput(), out.FullOutput()} {
		data, err := json.Marshal(projection)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Page        output.Page
			Complete    bool
			NextCommand string `json:"next_command"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		if result.Page.Returned != returned || result.Page.Total != total || result.Page.MoreAvailable != more || result.Complete == more || (result.NextCommand != "") != hint {
			t.Fatalf("unexpected search coverage %+v", result)
		}
	}
}

type inventory struct {
	reader
	tables, columns int
}

func (r *inventory) DiscoverTables(_ context.Context, q value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error) {
	r.calls++
	start, _ := strconv.Atoi(q.Cursor)
	end := min(start+q.Limit, r.tables)
	page := value.MetadataPage[value.MetadataTable]{Total: r.tables, Complete: end == r.tables}
	for i := start; i < end; i++ {
		page.Items = append(page.Items, value.MetadataTable{MetadataIdentity: value.MetadataIdentity{MetadataID: strconv.Itoa(i)}})
	}
	if !page.Complete {
		page.NextCursor = strconv.Itoa(end)
	}
	return page, nil
}

func (r *inventory) DiscoverColumns(_ context.Context, q value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.calls++
	start, _ := strconv.Atoi(q.Cursor)
	end := min(start+q.Limit, r.columns)
	page := value.MetadataPage[value.MetadataColumn]{Total: r.columns, Complete: end == r.columns}
	for i := start; i < end; i++ {
		name := "unrelated"
		if i < 2 {
			name = "net sales amount"
		}
		page.Items = append(page.Items, value.MetadataColumn{MetadataIdentity: value.MetadataIdentity{MetadataID: strconv.Itoa(i), Name: name}})
	}
	if !page.Complete {
		page.NextCursor = strconv.Itoa(end)
	}
	return page, nil
}

func TestSearchCoverage(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		types                  []string
		tables, columns, limit int
		all                    bool
		returned, total, calls int
		more, hint             bool
	}{
		{"capped", []string{"table"}, 3, 0, 1, false, 1, 3, 1, true, true},
		{"skipped type", []string{"table", "database"}, 1, 0, 1, false, 1, -1, 1, true, true},
		{"large", []string{"table"}, 1500, 0, 1500, false, 1500, 1500, 15, false, false},
		{"maximum", []string{"table"}, 10001, 0, 10000, false, 10000, 10001, 100, true, false},
		{"all", []string{"table"}, 10001, 0, 0, true, 10000, 10001, 100, true, false},
		{"terminal columns", []string{"column"}, 0, 5, 1, false, 1, 2, 1, true, true},
		{"mixed", []string{"column", "table"}, 3, 5, 3, false, 3, 5, 2, true, true},
		{"bounded columns", []string{"column"}, 0, 1001, 10000, false, 2, -1, 10, true, true},
		{"tables after bounded columns", []string{"column", "table"}, 101, 1001, 10000, false, 103, -1, 12, true, true},
		{"all columns", []string{"column"}, 0, 1001, 0, true, 2, 2, 11, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &inventory{tables: tc.tables, columns: tc.columns}
			out, err := Execute(t.Context(), r, Input{Query: "sales", Types: tc.types, TableID: "table", Limit: tc.limit, All: tc.all})
			if err != nil || r.calls != tc.calls {
				t.Fatalf("calls=%d err=%v", r.calls, err)
			}
			checkPage(t, out, tc.returned, tc.total, tc.more, tc.hint)
		})
	}
}

func TestValidateSearchTextBeforeDiscovery(t *testing.T) {
	for _, types := range [][]string{nil, {"database"}, {"table"}, {"column", "table"}} {
		for _, query := range []string{" sales", "sales ", "a\rb", "a\nb", "a\x00b"} {
			r := &reader{}
			out, err := Execute(t.Context(), r, Input{Query: query, Types: types, TableID: "table"})
			var failure *errs.Error
			if !errors.As(err, &failure) || failure.Kind != errs.KindUsage || r.calls != 0 || out.Status != "" {
				t.Fatalf("types=%v query=%q calls=%d status=%q err=%v", types, query, r.calls, out.Status, err)
			}
		}
	}
	out, err := Execute(t.Context(), &inventory{columns: 3}, Input{Query: " sales ", Types: []string{"column"}, TableID: "table"})
	if err != nil || out.Page.Returned != 2 {
		t.Fatalf("literal substring: %+v %v", out, err)
	}
}
