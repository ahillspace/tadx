package read

import (
	"context"
	"strconv"
	"testing"

	"github.com/ahillspace/tadx/internal/value"
)

type tableListReaderStub struct {
	calls int
	pages []value.MetadataPage[value.MetadataTable]
}

func (r *tableListReaderStub) DiscoverTables(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error) {
	r.calls++
	return r.pages[r.calls-1], nil
}
func TestTableListValidationBeforeRead(t *testing.T) {
	r := &tableListReaderStub{}
	_, err := ListTables(context.Background(), r, TableListInput{Limit: -1})
	if err == nil || r.calls != 0 {
		t.Fatal("invalid bound reached reader")
	}
}
func TestTableListBoundedPagesAndProjection(t *testing.T) {
	r := &tableListReaderStub{pages: []value.MetadataPage[value.MetadataTable]{{Items: []value.MetadataTable{{MetadataIdentity: value.MetadataIdentity{LUID: "one", Name: "One", Type: "table"}}}, NextCursor: "opaque", Total: 2}, {Items: []value.MetadataTable{{MetadataIdentity: value.MetadataIdentity{LUID: "two", Name: "Two", Type: "table"}}}, Complete: true, Total: 2}}}
	out, err := ListTables(context.Background(), r, TableListInput{All: true, DatabaseID: "parent"})
	if err != nil || len(out.Items) != 2 || !out.Complete {
		t.Fatalf("%+v %v", out, err)
	}
	out.CompactOutput()
	out.FullOutput()
	if r.calls != 2 {
		t.Fatal("projection fetched remotely")
	}
}
func TestTableListRepeatedCursorFails(t *testing.T) {
	r := &tableListReaderStub{pages: []value.MetadataPage[value.MetadataTable]{{NextCursor: "x"}, {NextCursor: "x"}}}
	_, err := ListTables(context.Background(), r, TableListInput{All: true, DatabaseID: "parent"})
	if err == nil {
		t.Fatal("repeated cursor accepted")
	}
}

type tableInspectReaderStub struct {
	calls int
	item  value.MetadataTable
}

func (r *tableInspectReaderStub) GetTable(context.Context, string) (value.MetadataTable, error) {
	r.calls++
	return r.item, nil
}
func (r *tableInspectReaderStub) DiscoverTables(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error) {
	r.calls++
	return value.MetadataPage[value.MetadataTable]{Items: []value.MetadataTable{r.item}, Complete: true}, nil
}
func TestTableInspectExactSelectorBeforeRead(t *testing.T) {
	r := &tableInspectReaderStub{}
	_, e := InspectTable(context.Background(), r, TableInspectInput{ID: "x", MetadataID: "y"})
	if e == nil || r.calls != 0 {
		t.Fatal("conflicting selectors reached provider")
	}
}
func TestTableInspectRejectWrongIdentity(t *testing.T) {
	r := &tableInspectReaderStub{item: value.MetadataTable{MetadataIdentity: value.MetadataIdentity{LUID: "wrong"}}}
	_, e := InspectTable(context.Background(), r, TableInspectInput{ID: "expected"})
	if e == nil {
		t.Fatal("mismatched identity accepted")
	}
}
func TestTableInspectReadMetadataIdentity(t *testing.T) {
	r := &tableInspectReaderStub{item: value.MetadataTable{MetadataIdentity: value.MetadataIdentity{MetadataID: "meta", Name: "fixture"}}}
	o, e := InspectTable(context.Background(), r, TableInspectInput{MetadataID: "meta"})
	if e != nil {
		t.Fatal(e)
	}
	o.CompactOutput()
	o.FullOutput()
	if r.calls != 1 {
		t.Fatal("output fetched again")
	}
}

func TestTableListOffersExpansionOnlyBelowCeiling(t *testing.T) {
	pages := make([]value.MetadataPage[value.MetadataTable], 100)
	for i := range pages {
		items := make([]value.MetadataTable, 100)
		for j := range items {
			items[j].MetadataID = strconv.Itoa(i*100 + j)
			items[j].Name = "Orders"
		}
		pages[i] = value.MetadataPage[value.MetadataTable]{Items: items, Total: 10001, NextCursor: strconv.Itoa(i + 1)}
	}
	for _, tc := range []struct {
		limit    int
		all      bool
		returned int
		next     string
	}{
		{100, false, 100, "tadx catalog table list --all --name Orders --database-id parent --environment dev"},
		{0, true, 10000, ""},
		{10000, false, 10000, ""},
	} {
		r := &tableListReaderStub{pages: pages}
		in := TableListInput{DatabaseID: "parent", Name: "Orders", Environment: "dev", Limit: tc.limit, All: tc.all}
		out, err := ListTables(t.Context(), r, in)
		if err != nil || out.Complete || !out.Page.MoreAvailable || out.Page.Total != 10001 || out.Page.Returned != tc.returned || out.Page.Limit != tc.returned || r.calls != tc.returned/100 || out.NextCommand != tc.next {
			t.Fatalf("input %+v: page %+v, complete %t, calls %d, next %q, error %v", in, out.Page, out.Complete, r.calls, out.NextCommand, err)
		}
	}
}
