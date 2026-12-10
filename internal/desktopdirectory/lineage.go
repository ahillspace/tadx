package desktopdirectory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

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
	view := projectLineage(graph.Root.MetadataID, item.Name, graph.Nodes, graph.Edges, graph.Complete && readErr == nil)
	if !view.Complete {
		if graph.ObservedNodes > len(graph.Nodes) || graph.ObservedEdges > len(graph.Edges) {
			view.Notice = "This preview shows a selection of the relationships Tableau reported."
		} else {
			view.Notice = "Tableau returned only part of the lineage for this item."
		}
	}
	return view, nil
}

// LocalLineage reads only the saved evidence for a fresh workspace selection.
// A partial or missing capture can still show references declared in metadata.
func (d *Directory) LocalLineage(ctx context.Context, workspace, key string) (any, error) {
	items, err := d.Resolve(ctx, "workspace", workspace, "openMetadata", []string{key})
	if err != nil {
		return nil, err
	}
	item := items[0]
	dir, err := openItemDirectory(item)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	record, err := readMetadataRecord(dir, item)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	graph, root, err := readSavedLineage(dir, record)
	var view lineageView
	if err != nil {
		view = projectLineage("root", item.Name, []artifact.LineageNode{{MetadataID: "root", Kind: record.graphKind(), Name: item.Name}}, nil, false)
		view.Notice = "No lineage was saved for this item."
		if !errors.Is(err, fs.ErrNotExist) {
			view.Notice = "The saved lineage for this item could not be read."
		}
		graph = artifact.LineageDocument{}
	} else {
		view = projectLineage(root.MetadataID, item.Name, graph.Nodes, graph.Edges, graph.Complete)
		if !view.Complete {
			view.Notice = "The saved lineage contains only part of the relationships for this item."
		}
	}
	edgeCount := len(view.Edges)
	if record.Kind == "workbook" {
		view.addWorkbookReferences(ctx, item, record, graph)
		if !view.Complete && !slices.ContainsFunc(view.Nodes, func(node lineageNode) bool { return node.Kind == "embedded_datasource" }) {
			view.addEmbeddedSources(ctx, dir, item, record)
		}
	} else if !view.Complete && !hasPublishedInputs(view) {
		view.addDeclaredInputs(view.Root, itemSources(record))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(view.Edges) > edgeCount {
		view.Notice = strings.TrimSpace(view.Notice + " The diagram includes references recorded in downloaded files.")
	}
	return view, nil
}

func (view *lineageView) addEmbeddedSources(ctx context.Context, dir *os.Root, item Item, record itemMetadata) {
	if !relativeItemPath(record.File) || path.Join(item.Path, record.File) != item.Canonical {
		return
	}
	file, err := openItemFile(dir, record.File)
	if err != nil {
		return
	}
	defer file.Close()
	names, err := artifact.ReadWorkbookEmbeddedSources(ctx, file)
	if err != nil {
		return
	}
	for _, name := range names {
		if len(view.Nodes) == artifact.MaxLineageNodes || len(view.Edges) == artifact.MaxLineageEdges {
			break
		}
		id := "ref" + strconv.Itoa(len(view.Nodes))
		view.Nodes = append(view.Nodes, lineageNode{ID: id, Kind: "embedded_datasource", Name: name})
		view.Edges = append(view.Edges, lineageEdge{From: view.Root, To: id, Relationship: "contains"})
	}
}

func (record itemMetadata) graphKind() string {
	if record.Kind == "lineage" {
		return displayLineageKind(cmp.Or(record.Resource, record.Kind))
	}
	return displayLineageKind(record.Kind)
}

func readSavedLineage(dir *os.Root, record itemMetadata) (artifact.LineageDocument, artifact.LineageNode, error) {
	var graph artifact.LineageDocument
	sidecar := cmp.Or(record.LineageSidecar, record.LineagePath)
	if sidecar == "" {
		return graph, artifact.LineageNode{}, fs.ErrNotExist
	}
	if sidecar != "lineage.json" {
		return graph, artifact.LineageNode{}, errors.New("invalid lineage filename")
	}
	const maxLineageBytes = 4 << 20
	data, err := readItemFile(dir, sidecar, maxLineageBytes)
	if err != nil {
		return graph, artifact.LineageNode{}, err
	}
	err = json.Unmarshal(data, &graph)
	if err != nil || len(graph.Nodes) > artifact.MaxLineageNodes || len(graph.Edges) > artifact.MaxLineageEdges {
		return graph, artifact.LineageNode{}, errors.New("invalid saved lineage graph")
	}
	if len(graph.Nodes) == 0 && len(graph.Edges) == 0 && !graph.Complete {
		return graph, artifact.LineageNode{}, fs.ErrNotExist
	}
	var root artifact.LineageNode
	seen := make(map[string]bool, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if node.MetadataID == "" || node.Kind == "" || seen[node.MetadataID] {
			return graph, artifact.LineageNode{}, errors.New("invalid lineage node")
		}
		seen[node.MetadataID] = true
		if node.RESTLUID == record.LUID && displayLineageKind(node.Kind) == record.graphKind() &&
			(record.MetadataID == "" || node.MetadataID == record.MetadataID) {
			if root.MetadataID != "" {
				return graph, artifact.LineageNode{}, errors.New("ambiguous lineage root")
			}
			root = node
		}
	}
	for _, edge := range graph.Edges {
		if !seen[edge.FromMetadataID] || !seen[edge.ToMetadataID] || edge.Relationship == "" {
			return graph, artifact.LineageNode{}, errors.New("invalid lineage edge")
		}
	}
	if root.MetadataID == "" {
		return graph, root, errors.New("no lineage root for this artifact")
	}
	return graph, root, nil
}

func displayLineageKind(kind string) string {
	if kind == "published_datasource" {
		return "datasource"
	}
	return kind
}

func projectLineage(rootID, itemName string, nodes []artifact.LineageNode, edges []artifact.LineageEdge, complete bool) lineageView {
	view := lineageView{Root: "root", Complete: complete, Nodes: []lineageNode{}, Edges: []lineageEdge{}}
	ids := make(map[string]string, len(nodes))
	for i, n := range nodes {
		id := "n" + strconv.Itoa(i)
		name := n.Name
		if n.MetadataID == rootID {
			id = "root"
			name = cmp.Or(name, itemName)
		}
		ids[n.MetadataID] = id
		view.Nodes = append(view.Nodes, lineageNode{ID: id, Kind: displayLineageKind(n.Kind), Name: cmp.Or(name, "Unnamed item")})
	}
	for _, e := range edges {
		from, to := ids[e.FromMetadataID], ids[e.ToMetadataID]
		if from != "" && to != "" {
			view.Edges = append(view.Edges, lineageEdge{From: from, To: to, Relationship: e.Relationship})
		}
	}
	return view
}

func (view *lineageView) addWorkbookReferences(ctx context.Context, item Item, record itemMetadata, graph artifact.LineageDocument) {
	known := make(map[string]string, len(graph.Nodes))
	for index, node := range graph.Nodes {
		if displayLineageKind(node.Kind) == "datasource" && node.RESTLUID != "" {
			known[node.RESTLUID] = view.Nodes[index].ID
		}
	}
	const maxBundleSidecars = 16
	reads := 0
	for _, source := range record.Published {
		if ctx.Err() != nil || len(view.Edges) == artifact.MaxLineageEdges {
			return
		}
		name := cmp.Or(strings.TrimSpace(source.Name), datasourceReferenceName(source.ContentURL), "Unnamed published data source")
		id := view.addDatasourceInput(view.Root, known[source.LUID], name)
		if source.LUID != "" && id != "" {
			known[source.LUID] = id
		}
		if id == "" || reads == maxBundleSidecars || !strings.HasPrefix(source.LocalArtifactPath, "artifacts/datasource/") {
			continue
		}
		reads++
		child := Item{Kind: "datasource", LUID: source.LUID, Root: item.Root, Path: source.LocalArtifactPath}
		childRecord, childGraph, childRoot, ok := readBundledDatasource(child, record)
		if !ok {
			continue
		}
		inputs := make(map[string]artifact.LineageNode, len(childGraph.Nodes))
		for _, node := range childGraph.Nodes {
			if displayLineageKind(node.Kind) == "datasource" && node.MetadataID != childRoot.MetadataID {
				inputs[node.MetadataID] = node
			}
		}
		related := false
		for _, edge := range childGraph.Edges {
			if source, ok := inputs[edge.FromMetadataID]; ok && edge.ToMetadataID == childRoot.MetadataID && edge.Relationship == "upstream" {
				related = true
				inputID := view.addDatasourceInput(id, known[source.RESTLUID], cmp.Or(source.Name, "Unnamed published data source"))
				if inputID != "" && source.RESTLUID != "" {
					known[source.RESTLUID] = inputID
				}
			}
		}
		if !related && !childGraph.Complete {
			view.addDeclaredInputs(id, itemSources(childRecord))
		}
	}
}

func readBundledDatasource(item Item, owner itemMetadata) (itemMetadata, artifact.LineageDocument, artifact.LineageNode, bool) {
	dir, err := openItemDirectory(item)
	if err != nil {
		return itemMetadata{}, artifact.LineageDocument{}, artifact.LineageNode{}, false
	}
	defer dir.Close()
	record, err := readMetadataRecord(dir, item)
	if err != nil || owner.SiteLUID == "" || owner.Server == "" || record.SiteLUID != owner.SiteLUID || record.Server != owner.Server {
		return itemMetadata{}, artifact.LineageDocument{}, artifact.LineageNode{}, false
	}
	graph, root, err := readSavedLineage(dir, record)
	if err != nil {
		return record, artifact.LineageDocument{}, artifact.LineageNode{}, true
	}
	return record, graph, root, true
}

func itemSources(record itemMetadata) []string {
	names := []string{}
	for _, source := range record.ParentSources {
		if name := datasourceReferenceName(source); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if record.Kind == "pulse-definition" && record.DatasourceLUID != "" {
		names = append(names, "Published data source")
	}
	return names
}

func (view *lineageView) addDeclaredInputs(to string, names []string) {
	for _, name := range names {
		if view.addDatasourceInput(to, "", name) == "" {
			return
		}
	}
}

func (view *lineageView) addDatasourceInput(to, from, name string) string {
	if from == to || len(view.Edges) >= artifact.MaxLineageEdges {
		return ""
	}
	if from == "" {
		if len(view.Nodes) >= artifact.MaxLineageNodes {
			return ""
		}
		from = "ref" + strconv.Itoa(len(view.Nodes))
		view.Nodes = append(view.Nodes, lineageNode{ID: from, Kind: "datasource", Name: name})
	}
	if !slices.ContainsFunc(view.Edges, func(edge lineageEdge) bool { return edge.From == from && edge.To == to }) {
		view.Edges = append(view.Edges, lineageEdge{From: from, To: to, Relationship: "upstream"})
	}
	return from
}

func hasPublishedInputs(view lineageView) bool {
	published := make(map[string]bool, len(view.Nodes))
	for _, node := range view.Nodes {
		if node.Kind == "datasource" && node.ID != view.Root {
			published[node.ID] = true
		}
	}
	for _, edge := range view.Edges {
		if edge.To == view.Root && published[edge.From] && edge.Relationship == "upstream" {
			return true
		}
	}
	return false
}
