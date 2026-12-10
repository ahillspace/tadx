package lineage

import (
	"fmt"
	"testing"

	"github.com/ahillspace/tadx/internal/value"
)

func TestLargePreviewRetainsWorkbookSourcesAndBothEndpoints(t *testing.T) {
	g := value.LineageGraph{RootMetadataID: "root", Complete: true, Nodes: []value.LineageNode{{MetadataID: "root", Kind: "workbook"}}}
	for i := range value.LineageFullNodeLimit {
		id := fmt.Sprint(i)
		g.Nodes = append(g.Nodes, value.LineageNode{MetadataID: id, Kind: "table"})
		g.Edges = append(g.Edges, value.LineageEdge{FromMetadataID: id, ToMetadataID: "root", Relationship: "upstream"})
	}
	g.Nodes = append(g.Nodes, value.LineageNode{MetadataID: "published", Kind: "published_datasource"}, value.LineageNode{MetadataID: "embedded", Kind: "embedded_datasource"})
	g.Edges = append(g.Edges, value.LineageEdge{FromMetadataID: "published", ToMetadataID: "root", Relationship: "upstream"}, value.LineageEdge{FromMetadataID: "root", ToMetadataID: "embedded", Relationship: "contains"})
	out := project(g, "team", "", "https://example.test")
	if out.Complete || len(out.Nodes) != value.LineageFullNodeLimit || out.ObservedNodes != len(g.Nodes) || out.ObservedEdges != len(g.Edges) {
		t.Fatal("large graph coverage misreported")
	}
	shown := map[string]bool{}
	for _, n := range out.Nodes {
		shown[n.MetadataID] = true
	}
	if !shown["embedded"] || !shown["published"] || !shown["root"] {
		t.Fatal("workbook or data sources missing")
	}
	for _, e := range out.Edges {
		if !shown[e.FromMetadataID] || !shown[e.ToMetadataID] {
			t.Fatalf("dangling edge: %+v", e)
		}
	}
}
