// Package lineage reads the relationships Tableau reports for one selected item.
package lineage

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type InspectInput struct {
	Environment, Kind, LUID string
}

func (in InspectInput) Validate() error {
	if (in.Kind != "workbook" && in.Kind != "datasource" && in.Kind != "flow") || in.LUID == "" || strings.TrimSpace(in.LUID) != in.LUID {
		return &errs.Error{
			ID: "lineage.inspect.usage", Kind: errs.KindUsage, Operation: "lineage.inspect",
			Summary:          "Choose a workbook, datasource, or flow and supply its exact LUID.",
			CorrectiveAction: "Supply --kind and --id.", Retryable: errs.Bool(false),
		}
	}
	return nil
}

type Summary struct {
	Status        string            `json:"status"`
	Environment   string            `json:"environment"`
	Site          string            `json:"site"`
	Server        string            `json:"server"`
	Root          value.LineageNode `json:"root"`
	Complete      bool              `json:"complete"`
	ObservedNodes int               `json:"observed_node_count"`
	ObservedEdges int               `json:"observed_edge_count"`
	Warnings      []string          `json:"warnings,omitempty"`
}

type Inspection struct {
	Summary
	Nodes []value.LineageNode `json:"nodes"`
	Edges []value.LineageEdge `json:"edges"`
}

func (out Inspection) CompactOutput() any { return out.Summary }

// Reader returns the capture for an exact, bounded request.
type Reader interface {
	CaptureLineage(context.Context, value.LineageRequest) (value.LineageGraph, error)
}

// Inspect reads a single hop in both directions. The reader verifies the
// selected REST LUID against the root returned by the Metadata API.
func Inspect(ctx context.Context, reader Reader, in InspectInput, site, server string) (Inspection, error) {
	kind := in.Kind
	if kind == "datasource" {
		kind = "published_datasource"
	}
	graph, readErr := reader.CaptureLineage(ctx, value.LineageRequest{Kind: kind, RESTLUID: in.LUID, Direction: "both", Depth: 1})
	var out Inspection
	if graph.RootMetadataID != "" {
		out = project(graph, in.Environment, site, server)
	}
	if readErr != nil {
		out.Complete = false
		if out.Root.MetadataID != "" {
			out.Status = "partial"
		}
		retry, advice := errs.CompleteRetryAdvice(readErr, "Check your access to the selected item and its related content.")
		return out, &errs.Error{
			ID: "lineage.inspect.read", Kind: errs.KindOperation, Operation: "lineage.inspect",
			Environment: in.Environment, Site: site, Resource: in.LUID,
			Summary: "Tableau could not return all relationships for this item.",
			Cause:   readErr, Retryable: retry, CorrectiveAction: advice, TableauRequestID: errs.TableauRequestID(readErr),
		}
	}
	return out, nil
}

func project(g value.LineageGraph, environment, site, server string) Inspection {
	out := Inspection{
		Summary: Summary{
			Status: "found", Environment: environment, Site: site, Server: server, Complete: g.Complete,
			ObservedNodes: len(g.Nodes), ObservedEdges: len(g.Edges), Warnings: g.Warnings,
		},
		Nodes: []value.LineageNode{}, Edges: []value.LineageEdge{},
	}
	// Keep the root and its data sources visible even on large workbooks.
	priority := func(n value.LineageNode) int {
		switch {
		case n.MetadataID == g.RootMetadataID:
			return 0
		case n.Kind == "published_datasource" || n.Kind == "embedded_datasource":
			return 1
		case n.Kind == "workbook" || n.Kind == "flow":
			return 2
		default:
			return 3
		}
	}
	slices.SortStableFunc(g.Nodes, func(a, b value.LineageNode) int { return cmp.Compare(priority(a), priority(b)) })
	shown := make(map[string]bool)
	for _, n := range g.Nodes[:min(len(g.Nodes), value.LineageFullNodeLimit)] {
		if n.Kind == "published_datasource" {
			n.Kind = "datasource"
		}
		if n.MetadataID == g.RootMetadataID {
			out.Root = n
		}
		out.Nodes = append(out.Nodes, n)
		shown[n.MetadataID] = true
	}
	for _, e := range g.Edges {
		if shown[e.FromMetadataID] && shown[e.ToMetadataID] {
			out.Edges = append(out.Edges, e)
			if len(out.Edges) == value.LineageFullEdgeLimit {
				break
			}
		}
	}
	if len(out.Nodes) < len(g.Nodes) || len(out.Edges) < len(g.Edges) {
		out.Complete = false
		out.Warnings = append(out.Warnings, "The graph shows a selection of the relationships Tableau returned.")
	}
	if !out.Complete {
		out.Status = "partial"
	}
	return out
}
