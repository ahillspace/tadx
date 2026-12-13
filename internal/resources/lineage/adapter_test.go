package lineage_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	resourcelineage "github.com/ahillspace/tadx/internal/resources/lineage"
	tableaumetadata "github.com/ahillspace/tadx/internal/tableau/metadata"
	"github.com/ahillspace/tadx/internal/value"
)

type captureClient struct {
	result tableaumetadata.Capture
	err    error
	input  tableaumetadata.CaptureRequest
}

func (c *captureClient) CaptureLineage(_ context.Context, input tableaumetadata.CaptureRequest) (tableaumetadata.Capture, error) {
	c.input = input
	return c.result, c.err
}

func TestAdapterRetainsPartialGraphAndProviderCause(t *testing.T) {
	providerErr := &tableaumetadata.RelationError{RootKind: tableaumetadata.KindFlow, RootRESTLUID: "flow-1", Relation: "upstreamDatabasesConnection", Cause: errors.New("metadata relation permission denied")}
	client := &captureClient{result: tableaumetadata.Capture{
		RootRESTLUID: "flow-1", RootMetadataID: "meta-flow", Nodes: []tableaumetadata.Node{
			{MetadataID: "meta-flow", Kind: "flow", RESTLUID: "flow-1"},
			{MetadataID: "meta-ds", Kind: "published_datasource", RESTLUID: "ds-1"},
		}, Edges: []tableaumetadata.Edge{{FromMetadataID: "meta-ds", ToMetadataID: "meta-flow", Relationship: "upstream"}},
	}, err: providerErr}
	graph, err := resourcelineage.NewAdapter(client).CaptureLineage(context.Background(), resourcelineage.Request{Kind: "flow", RESTLUID: "flow-1", Direction: "upstream", Depth: 1})
	if !errors.Is(err, providerErr) {
		t.Fatalf("error = %v, want provider cause", err)
	}
	if graph.Complete || len(graph.Nodes) != 2 || len(graph.Edges) != 1 {
		t.Fatalf("partial graph = %#v", graph)
	}
	if graph.Failure == nil || graph.Failure.Provider != "tableau-metadata" || graph.Failure.Relation != "upstreamDatabasesConnection" || graph.Failure.RootKind != "flow" || graph.Failure.RootRESTLUID != "flow-1" {
		t.Fatalf("failure = %#v", graph.Failure)
	}
}

func TestAdapterNormalizesAndSortsLineageDeterministically(t *testing.T) {
	client := &captureClient{result: tableaumetadata.Capture{
		RootRESTLUID: "flow-1", RootMetadataID: "meta-flow", Complete: true,
		Nodes: []tableaumetadata.Node{
			{MetadataID: " z ", Kind: " flow ", RESTLUID: " flow-2 ", Name: " Later "},
			{MetadataID: "meta-flow", Kind: "flow", RESTLUID: "flow-1", Name: "Daily"},
		},
		Edges:    []tableaumetadata.Edge{{FromMetadataID: "meta-flow", ToMetadataID: " z ", Relationship: " downstream "}},
		Warnings: []string{" warning-b ", "warning-a", "warning-a"}, RequestIDs: []string{"request-2", "request-1"},
	}}
	graph, err := resourcelineage.NewAdapter(client).CaptureLineage(context.Background(), resourcelineage.Request{Kind: "flow", RESTLUID: "flow-1", Direction: "both", Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if graph.RootMetadataID != "meta-flow" || len(graph.Nodes) != 2 || graph.Nodes[0].MetadataID != "meta-flow" || graph.Nodes[1].MetadataID != "z" {
		t.Fatalf("graph = %#v", graph)
	}
	if len(graph.Warnings) != 2 || graph.Warnings[0] != "warning-a" || graph.Edges[0].ToMetadataID != "z" {
		t.Fatalf("normalized graph = %#v", graph)
	}
	if client.input.Kind != tableaumetadata.KindFlow || client.input.RESTLUID != "flow-1" || client.input.Selection != nil {
		t.Fatalf("input = %#v", client.input)
	}
}

func TestAdapterTruncatesGraphAndMarksItIncomplete(t *testing.T) {
	selection, err := value.SelectLineageTypes([]string{"fields"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	capture := tableaumetadata.Capture{
		RootRESTLUID: "ds-1", RootMetadataID: "root", Complete: true, RootFieldsComplete: true,
		Nodes:    []tableaumetadata.Node{{MetadataID: "root", Kind: "published_datasource", RESTLUID: "ds-1"}},
		Coverage: []value.LineageTypeCoverage{{Type: "column-fields", Count: resourcelineage.MaxNodes, Status: "observed"}},
	}
	for i := range resourcelineage.MaxNodes {
		id := "field-" + formatIndex(i)
		capture.Nodes = append(capture.Nodes, tableaumetadata.Node{MetadataID: id, Kind: "field", TableauType: "ColumnField"})
		capture.MatchIDs = append(capture.MatchIDs, id)
		capture.Edges = append(capture.Edges, tableaumetadata.Edge{FromMetadataID: "root", ToMetadataID: id, Relationship: "contains", ProviderRelation: "fieldsConnection"})
	}
	client := &captureClient{result: capture}
	graph, err := resourcelineage.NewAdapter(client).CaptureLineage(t.Context(), resourcelineage.Request{Kind: "published_datasource", RESTLUID: "ds-1", Selection: &selection})
	if err != nil {
		t.Fatal(err)
	}
	if client.input.Selection == nil || !slices.Equal(client.input.Selection.Types, selection.Types) {
		t.Fatalf("field selection did not reach the provider: %+v", client.input.Selection)
	}
	if graph.Complete || graph.RootFieldsComplete || len(graph.Nodes) != resourcelineage.MaxNodes || len(graph.Warnings) == 0 {
		t.Fatalf("complete=%t fields complete=%t nodes=%d warnings=%v", graph.Complete, graph.RootFieldsComplete, len(graph.Nodes), graph.Warnings)
	}
	retained := resourcelineage.MaxNodes - 1
	if !slices.Equal(graph.MatchIDs, capture.MatchIDs[:retained]) || !slices.Equal(graph.Edges, capture.Edges[:retained]) {
		t.Fatal("retained matches and edges must refer only to stored fields")
	}
	if len(graph.Coverage) != 1 || graph.Coverage[0].Status != "incomplete" || graph.Coverage[0].Count != resourcelineage.MaxNodes {
		t.Fatalf("coverage must retain the provider count: %+v", graph.Coverage)
	}
	if capture.Coverage[0].Status != "observed" || capture.MatchIDs[retained] == "" {
		t.Fatal("normalization modified provider evidence")
	}
}

func TestAdapterRejectsConflictsAndInvalidReferences(t *testing.T) {
	tests := []tableaumetadata.Capture{
		{RootRESTLUID: "flow-1", RootMetadataID: "root", Nodes: []tableaumetadata.Node{{MetadataID: "root", Kind: "flow", RESTLUID: "flow-1"}}, MatchIDs: []string{"root"}},
		{RootRESTLUID: "flow-1", RootMetadataID: "root", Nodes: []tableaumetadata.Node{{MetadataID: "root", Kind: "flow", RESTLUID: "flow-1"}}, MatchIDs: []string{"missing"}},
		{RootRESTLUID: "flow-1", RootMetadataID: "root", Nodes: []tableaumetadata.Node{{MetadataID: "root", Kind: "flow", RESTLUID: "flow-1"}, {MetadataID: "root", Kind: "flow", RESTLUID: "flow-2"}}},
		{RootRESTLUID: "flow-1", RootMetadataID: "root", Complete: true, Nodes: []tableaumetadata.Node{{MetadataID: "root", Kind: "workbook", RESTLUID: "flow-1"}}},
		{RootRESTLUID: "flow-1", RootMetadataID: "root", Nodes: []tableaumetadata.Node{{MetadataID: "root", Kind: "flow", RESTLUID: "flow-1"}}, Edges: []tableaumetadata.Edge{{FromMetadataID: "root", ToMetadataID: "missing", Relationship: "downstream"}}},
	}
	for _, capture := range tests {
		if _, err := resourcelineage.NewAdapter(&captureClient{result: capture}).CaptureLineage(context.Background(), resourcelineage.Request{Kind: "flow", RESTLUID: "flow-1"}); err == nil {
			t.Fatalf("expected error for %#v", capture)
		}
	}
}

func formatIndex(index int) string {
	const digits = "0123456789"
	return string([]byte{digits[(index/100)%10], digits[(index/10)%10], digits[index%10]})
}
