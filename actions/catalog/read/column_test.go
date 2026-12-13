package read

import (
	"context"
	"errors"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type columnListReaderStub struct {
	calls int
	pages []value.MetadataPage[value.MetadataColumn]
}

func (r *columnListReaderStub) DiscoverColumns(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.calls++
	return r.pages[r.calls-1], nil
}
func TestColumnListValidationBeforeRead(t *testing.T) {
	r := &columnListReaderStub{}
	_, err := ListColumns(context.Background(), r, ColumnListInput{Limit: -1})
	if err == nil || r.calls != 0 {
		t.Fatal("invalid bound reached reader")
	}
}
func TestColumnListBoundedPagesAndProjection(t *testing.T) {
	r := &columnListReaderStub{pages: []value.MetadataPage[value.MetadataColumn]{{Items: []value.MetadataColumn{{MetadataIdentity: value.MetadataIdentity{LUID: "one", Name: "One", Type: "column"}}}, NextCursor: "opaque", Total: 2}, {Items: []value.MetadataColumn{{MetadataIdentity: value.MetadataIdentity{LUID: "two", Name: "Two", Type: "column"}}}, Complete: true, Total: 2}}}
	out, err := ListColumns(context.Background(), r, ColumnListInput{All: true, TableID: "parent"})
	if err != nil || len(out.Items) != 2 || !out.Complete {
		t.Fatalf("%+v %v", out, err)
	}
	out.CompactOutput()
	out.FullOutput()
	if r.calls != 2 {
		t.Fatal("projection fetched remotely")
	}
}
func TestColumnListRepeatedCursorFails(t *testing.T) {
	r := &columnListReaderStub{pages: []value.MetadataPage[value.MetadataColumn]{{NextCursor: "x"}, {NextCursor: "x"}}}
	_, err := ListColumns(context.Background(), r, ColumnListInput{All: true, TableID: "parent"})
	if err == nil {
		t.Fatal("repeated cursor accepted")
	}
}

type columnInspectReaderStub struct {
	calls int
	item  value.MetadataColumn
}

func (r *columnInspectReaderStub) GetColumn(context.Context, string, string) (value.MetadataColumn, error) {
	r.calls++
	return r.item, nil
}
func (r *columnInspectReaderStub) DiscoverColumns(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataColumn], error) {
	r.calls++
	return value.MetadataPage[value.MetadataColumn]{Items: []value.MetadataColumn{r.item}, Complete: true}, nil
}
func TestColumnInspectExactSelectorBeforeRead(t *testing.T) {
	for _, in := range []ColumnInspectInput{
		{ID: "x", MetadataID: "y"},
		{ID: "x"},
		{MetadataID: "y", TableID: "parent"},
	} {
		r := &columnInspectReaderStub{}
		_, err := InspectColumn(t.Context(), r, in)
		if usage, ok := errors.AsType[*errs.Error](err); !ok || usage.Kind != errs.KindUsage || r.calls != 0 {
			t.Fatalf("input %+v: calls=%d err=%v", in, r.calls, err)
		}
	}
}
func TestColumnInspectRejectWrongIdentity(t *testing.T) {
	r := &columnInspectReaderStub{item: value.MetadataColumn{MetadataIdentity: value.MetadataIdentity{LUID: "wrong"}}}
	_, e := InspectColumn(context.Background(), r, ColumnInspectInput{ID: "expected", TableID: "table"})
	if e == nil {
		t.Fatal("mismatched identity accepted")
	}
}
func TestColumnInspectReadMetadataIdentity(t *testing.T) {
	r := &columnInspectReaderStub{item: value.MetadataColumn{MetadataIdentity: value.MetadataIdentity{MetadataID: "meta", Name: "fixture"}}}
	o, e := InspectColumn(context.Background(), r, ColumnInspectInput{MetadataID: "meta"})
	if e != nil {
		t.Fatal(e)
	}
	o.CompactOutput()
	o.FullOutput()
	if r.calls != 1 {
		t.Fatal("output fetched again")
	}
}

func TestColumnListRejectsConflictingLUIDAcrossPages(t *testing.T) {
	r := &columnListReaderStub{pages: []value.MetadataPage[value.MetadataColumn]{
		{Items: []value.MetadataColumn{
			{MetadataIdentity: value.MetadataIdentity{MetadataID: "first", LUID: "shared"}},
			{MetadataIdentity: value.MetadataIdentity{MetadataID: "second"}},
		}, NextCursor: "next", Total: 4},
		{Items: []value.MetadataColumn{
			{MetadataIdentity: value.MetadataIdentity{MetadataID: "third"}},
			{MetadataIdentity: value.MetadataIdentity{MetadataID: "fourth", LUID: "shared"}},
		}, Complete: true, Total: 4, ObservedAt: "later", TableauRequestID: "request-2"},
	}}
	out, err := ListColumns(t.Context(), r, ColumnListInput{TableID: "parent"})
	if failure, ok := errors.AsType[*errs.Error](err); !ok || failure.ID != "catalog.column.list.failed" {
		t.Fatalf("expected conflicting REST identity to fail, got %v", err)
	}
	if out.Status != "partial" || out.Complete || !out.Page.MoreAvailable || out.Page.Total != 4 || out.Page.Returned != 3 || out.NextCommand != "" || out.ObservedAt != "later" || out.RequestID != "request-2" {
		t.Fatalf("partial evidence = %+v", out)
	}
	if len(out.Items) != 3 || out.Items[0].MetadataID != "first" || out.Items[1].MetadataID != "second" || out.Items[2].MetadataID != "third" {
		t.Fatalf("confirmed rows = %+v", out.Items)
	}
}
