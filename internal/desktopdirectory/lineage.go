package desktopdirectory

import (
	"context"
	"errors"
	"strconv"

	"github.com/ahillspace/tadx/internal/artifact"
)

type lineageNode struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}
type lineageEdge struct {
	From         string `json:"from"`
	To           string `json:"to"`
	Relationship string `json:"relationship"`
}
type lineageView struct {
	Root     string        `json:"root"`
	Nodes    []lineageNode `json:"nodes"`
	Edges    []lineageEdge `json:"edges"`
	Complete bool          `json:"complete"`
	Notice   string        `json:"notice,omitempty"`
}

// Lineage accepts an inventory selection only. Its presentation never needs the
// LUIDs, cache paths or diagnostic fields in the full CLI result.
func (d *Directory) Lineage(ctx context.Context, site, key string) (any, error) {
	items, err := d.Resolve(ctx, "site", site, "lineage", []string{key})
	if err != nil {
		return nil, err
	}
	item := items[0]
	doc, readErr := d.run(ctx, []string{"catalog", "lineage", "inspect", "--environment", site, "--kind", item.Kind, "--id", item.LUID})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if readErr != nil {
		partial, ok := doc["output"].(map[string]any)
		if !ok {
			if info, ok := doc["error"].(map[string]any); ok && info["id"] == "policy.denied" {
				return nil, errors.New("Your administrator has disabled lineage previews in TADX.")
			}
			return nil, errors.New("Lineage is unavailable. Check your access to this item and Tableau Catalog.")
		}
		doc = partial
	}
	var graph struct {
		Environment   string                 `json:"environment"`
		Site          string                 `json:"site"`
		Server        string                 `json:"server"`
		Root          artifact.LineageNode   `json:"root"`
		Complete      bool                   `json:"complete"`
		ObservedNodes int                    `json:"observed_node_count"`
		ObservedEdges int                    `json:"observed_edge_count"`
		Nodes         []artifact.LineageNode `json:"nodes"`
		Edges         []artifact.LineageEdge `json:"edges"`
	}
	if err := decodeFields(doc, &graph); err != nil {
		return nil, errors.New("The site's lineage could not be read.")
	}
	root := Root{ID: graph.Environment, Site: graph.Site, Server: siteEndpoint(graph.Server)}
	if graph.Root.MetadataID == "" || graph.Root.Kind != item.Kind || graph.Root.RESTLUID != item.LUID || root.ID != site || directoryKey(root, item.Kind, "", item.LUID) != key {
		return nil, errors.New("The selected item or site changed. Reload the inventory.")
	}
	view := lineageView{Root: "root", Complete: graph.Complete && readErr == nil, Nodes: []lineageNode{}, Edges: []lineageEdge{}}
	ids := make(map[string]string, len(graph.Nodes))
	for i, n := range graph.Nodes {
		id := "n" + strconv.Itoa(i)
		name := n.Name
		if n.MetadataID == graph.Root.MetadataID {
			id = "root"
			if name == "" {
				name = item.Name
			}
		}
		if name == "" {
			name = "Unnamed item"
		}
		ids[n.MetadataID] = id
		view.Nodes = append(view.Nodes, lineageNode{ID: id, Kind: n.Kind, Name: name})
	}
	for _, e := range graph.Edges {
		view.Edges = append(view.Edges, lineageEdge{From: ids[e.FromMetadataID], To: ids[e.ToMetadataID], Relationship: e.Relationship})
	}
	if !view.Complete {
		if graph.ObservedNodes > len(graph.Nodes) || graph.ObservedEdges > len(graph.Edges) {
			view.Notice = "This preview shows a selection of the relationships Tableau reported."
		} else {
			view.Notice = "Tableau returned only part of the lineage for this item."
		}
	}
	return view, nil
}
