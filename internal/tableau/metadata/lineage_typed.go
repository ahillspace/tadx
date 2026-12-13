package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
)

const lineageLookupQuery = `query LineageRootByLUID($luid: String!) {
  workbooksConnection(first: 2, filter: {luid: $luid}, permissionMode: OBFUSCATE_RESULTS) {totalCount pageInfo {hasNextPage} nodes {id luid name}}
  publishedDatasourcesConnection(first: 2, filter: {luid: $luid}, permissionMode: OBFUSCATE_RESULTS) {totalCount pageInfo {hasNextPage} nodes {id luid name}}
  flowsConnection(first: 2, filter: {luid: $luid}, permissionMode: OBFUSCATE_RESULTS) {totalCount pageInfo {hasNextPage} nodes {id luid name}}
}`

var lineageRootType = map[ResourceKind]string{KindWorkbook: "Workbook", KindPublishedDatasource: "PublishedDatasource", KindFlow: "Flow"}

// ResolveLineageRoot checks the exact site LUID across all supported start types
// in one request. A partial lookup cannot establish uniqueness.
func (c *Client) ResolveLineageRoot(ctx context.Context, luid string) (Node, error) {
	luid = strings.TrimSpace(luid)
	if luid == "" {
		return Node{}, errors.New("lineage root REST LUID is required")
	}
	if c == nil || c.session == nil || c.transport == nil || strings.TrimSpace(c.serverURL) == "" {
		return Node{}, errors.New("Tableau metadata client is not configured")
	}
	response, envelope, warnings, err := c.queryLineage(ctx, lineageLookupQuery, map[string]any{"luid": luid})
	if err != nil {
		return Node{}, err
	}
	if len(warnings) > 0 {
		return Node{}, protocolError(response, "incomplete lineage root lookup: %s", strings.Join(warnings, " "))
	}
	var matches []Node
	for _, kind := range []ResourceKind{KindWorkbook, KindPublishedDatasource, KindFlow} {
		conn := envelope.Data.connection(kind)
		if conn == nil || conn.TotalCount == nil || *conn.TotalCount < 0 || conn.PageInfo == nil || conn.PageInfo.HasNextPage == nil || conn.Nodes == nil {
			return Node{}, protocolError(response, "incomplete lineage root lookup for %s", kind)
		}
		if *conn.TotalCount > 1 {
			return Node{}, protocolError(response, "multiple visible lineage roots for REST LUID %q (%s)", luid, kind)
		}
		if *conn.PageInfo.HasNextPage || len(*conn.Nodes) != *conn.TotalCount {
			return Node{}, protocolError(response, "incomplete lineage root lookup for %s", kind)
		}
		if *conn.TotalCount == 0 {
			continue
		}
		node, err := exactLineageRoot(response, conn, kind, luid)
		if err != nil {
			return Node{}, err
		}
		node.TableauType = lineageRootType[kind]
		matches = append(matches, node)
	}
	switch len(matches) {
	case 0:
		return Node{}, protocolError(response, "no visible workbook, published datasource or flow for REST LUID %q", luid)
	case 1:
		return matches[0], nil
	default:
		return Node{}, protocolError(response, "multiple visible lineage roots for REST LUID %q", luid)
	}
}

type typedGraph struct {
	rootProven bool
	req        CaptureRequest
	plan       lineagePlan
	capture    Capture
	nodes      map[string]Node
	rest       map[string]string
	edges      map[string]Edge
	depth      map[string]int
	parents    map[string][]string
	matches    map[string]typeSet
	partial    typeSet
	queue      []lineageFrontier
	requests   int
	stopped    bool
}

func (c *Client) captureTypedLineage(ctx context.Context, req CaptureRequest) (Capture, error) {
	root, response, warnings, err := c.resolveLineageRoot(ctx, req)
	if err != nil {
		return Capture{}, err
	}
	root.TableauType = lineageRootType[req.Kind]
	g := &typedGraph{
		req:        req,
		rootProven: len(warnings) == 0,
		plan:       lineagePlan{direction: req.Direction, selected: typeSet{}, steps: map[planKey][]planStep{}},
		capture:    Capture{RootRESTLUID: root.RESTLUID, RootMetadataID: root.MetadataID, Complete: true, Warnings: warnings, RequestIDs: requestIDs(response)},
		nodes:      map[string]Node{root.MetadataID: root},
		rest:       map[string]string{lineageRESTKey(root): root.MetadataID},
		edges:      map[string]Edge{},
		depth:      map[string]int{root.MetadataID: 0},
		parents:    map[string][]string{},
		matches:    map[string]typeSet{},
		partial:    typeSet{},
		queue:      []lineageFrontier{{node: root}},
	}
	for _, t := range req.Selection.Types {
		g.plan.selected[t] = true
	}
	possible := g.plan.from(root.TableauType, req.Depth)
	if len(warnings) > 0 {
		g.mark(possible)
		g.capture.Complete = false
	}
	for len(g.queue) > 0 && !g.stopped {
		current := g.queue[0]
		g.queue = g.queue[1:]
		steps := g.plan.from(current.node.TableauType, req.Depth-current.depth)
		for len(steps) > 0 {
			n := min(6, len(steps))
			// Independent root-field coverage must survive failure of other relationships.
			if current.depth == 0 && steps[0].r.field == "fieldsConnection" {
				n = 1
			}
			err = c.readTypedRelations(ctx, g, current, steps[:n])
			if err != nil || g.stopped {
				g.mark(steps[n:])
				for _, pending := range g.queue {
					g.mark(g.plan.from(pending.node.TableauType, req.Depth-pending.depth))
				}
				g.capture.Complete = false
				return g.finish(possible), err
			}
			steps = steps[n:]
		}
	}
	return g.finish(possible), nil
}

func (g *typedGraph) mark(steps []planStep) {
	for _, step := range steps {
		for t := range step.targets {
			g.partial[t] = true
		}
	}
}
func (g *typedGraph) finish(possible []planStep) Capture {
	available := typeSet{}
	for _, step := range possible {
		for t := range step.targets {
			available[t] = true
		}
	}
	keep := typeSet{g.capture.RootMetadataID: true}
	match := typeSet{}
	for _, t := range g.req.Selection.Types {
		ids := g.matches[t]
		status := "empty"
		switch {
		case !available[t]:
			status = "unavailable"
		case g.partial[t]:
			status = "incomplete"
		case len(ids) > 0:
			status = "observed"
		}
		g.capture.Coverage = append(g.capture.Coverage, value.LineageTypeCoverage{Type: t, Count: len(ids), Status: status})
		for id := range ids {
			match[id] = true
		}
	}
	var pending []string
	for id := range match {
		pending = append(pending, id)
		g.capture.MatchIDs = append(g.capture.MatchIDs, id)
	}
	slices.Sort(g.capture.MatchIDs)
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if keep[id] {
			continue
		}
		keep[id] = true
		pending = append(pending, g.parents[id]...)
	}
	for id := range keep {
		g.capture.Nodes = append(g.capture.Nodes, g.nodes[id])
	}
	for _, e := range g.edges {
		if keep[e.FromMetadataID] && keep[e.ToMetadataID] {
			g.capture.Edges = append(g.capture.Edges, e)
		}
	}
	return normalizeCapture(g.capture)
}

func (g *typedGraph) related(current lineageFrontier, r typedRelation, n Node) error {
	id := n.MetadataID
	if id == current.node.MetadataID {
		return nil
	}
	names := []string{lineageSelectorByType[n.TableauType]}
	if r.instance() && (len(g.req.Selection.InstanceTypes) == 0 || slices.Contains(g.req.Selection.InstanceTypes, names[0])) {
		names = append(names, "sheet-field-instances")
	}
	wanted := false
	for _, name := range names {
		wanted = wanted || g.plan.selected[name]
	}
	hops := g.req.Depth - current.depth - 1
	if !wanted && len(g.plan.from(n.TableauType, hops)) == 0 {
		return nil
	}
	edge := Edge{FromMetadataID: current.node.MetadataID, ToMetadataID: id, Relationship: r.semantic, ProviderRelation: r.field}
	if r.reverse {
		edge.FromMetadataID, edge.ToMetadataID = edge.ToMetadataID, edge.FromMetadataID
	}
	key := lineageEdgeKey(edge)
	_, nodeExists := g.nodes[id]
	_, edgeExists := g.edges[key]
	if !nodeExists && len(g.nodes) >= MaxLineageNodes || !edgeExists && len(g.edges) >= MaxLineageEdges {
		warning := lineageEdgeBoundWarning
		if !nodeExists && len(g.nodes) >= MaxLineageNodes {
			warning = lineageNodeBoundWarning
		}
		g.capture.Warnings = append(g.capture.Warnings, warning)
		g.stopped = true
		return nil
	}
	if err := addLineageNode(g.nodes, g.rest, n); err != nil {
		return err
	}
	g.edges[key] = edge
	if !nodeExists {
		g.depth[id] = current.depth + 1
		if hops > 0 {
			g.queue = append(g.queue, lineageFrontier{node: n, depth: current.depth + 1})
		}
	}
	if g.depth[id] == current.depth+1 && !slices.Contains(g.parents[id], current.node.MetadataID) {
		g.parents[id] = append(g.parents[id], current.node.MetadataID)
	}
	if id != g.capture.RootMetadataID {
		for _, name := range names {
			if g.plan.selected[name] {
				if g.matches[name] == nil {
					g.matches[name] = typeSet{}
				}
				g.matches[name][id] = true
			}
		}
	}
	return nil
}

type typedPage struct {
	Total *int               `json:"totalCount"`
	Info  *pageInfo          `json:"pageInfo"`
	Nodes *[]json.RawMessage `json:"nodes"`
}

func (p typedPage) valid() bool {
	return p.Total != nil && *p.Total >= 0 && p.Info != nil && p.Info.HasNextPage != nil && p.Nodes != nil
}

func typedNode(response tableau.Response, raw json.RawMessage, target string) (Node, error) {
	if target == "LinkedFlow" {
		var wrapper struct {
			Asset json.RawMessage `json:"asset"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			return Node{}, err
		}
		raw = wrapper.Asset
	}
	var item struct {
		ID, LUID, Name, FullyQualifiedName string
		Type                               string `json:"__typename"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return Node{}, err
	}
	if response.ContainsCredential(item.ID) || response.ContainsCredential(item.LUID) || response.ContainsCredential(item.Name) || response.ContainsCredential(item.FullyQualifiedName) {
		return Node{}, errors.New("lineage item contains a protected credential")
	}
	if strings.TrimSpace(item.ID) == "" || !slices.Contains(lineagePossibleTypes[target], item.Type) {
		return Node{}, fmt.Errorf("missing or unexpected %s Metadata identity", target)
	}
	if isRESTBackedLineageKind(ResourceKind(nodeKind(item.Type))) && strings.TrimSpace(item.LUID) == "" {
		return Node{}, errors.New("missing REST identity for published content")
	}
	return Node{MetadataID: strings.TrimSpace(item.ID), RESTLUID: strings.TrimSpace(item.LUID), Name: strings.TrimSpace(item.Name), FullyQualifiedName: item.FullyQualifiedName, Kind: nodeKind(item.Type), TableauType: item.Type}, nil
}

type typedCursor struct {
	total   int
	ids     typeSet
	cursors typeSet
	after   string
	partial bool
	done    bool
}

func (g *typedGraph) consume(response tableau.Response, current lineageFrontier, s planStep, raw json.RawMessage, page *typedCursor) error {
	r := s.r
	if len(raw) == 0 {
		return fmt.Errorf("omitted relationship")
	}
	if !strings.HasSuffix(r.field, "Connection") {
		if bytes.Equal(raw, []byte("null")) {
			return nil
		}
		n, err := typedNode(response, raw, r.target)
		if err != nil {
			return err
		}
		return g.related(current, r, n)
	}
	var p typedPage
	if err := json.Unmarshal(raw, &p); err != nil || !p.valid() {
		return fmt.Errorf("missing or invalid connection page")
	}
	if len(*p.Nodes) > g.req.PageSize || page.total >= 0 && page.total != *p.Total {
		return fmt.Errorf("connection changed its count or exceeded the requested page size")
	}
	page.total = *p.Total
	// Check continuation metadata before retaining any evidence from this page.
	received := len(page.ids) + len(*p.Nodes)
	if received > page.total {
		return fmt.Errorf("connection returned more nodes than totalCount")
	}
	page.after = ""
	if *p.Info.HasNextPage {
		cursor := strings.TrimSpace(p.Info.EndCursor)
		if cursor == "" || response.ContainsCredential(cursor) || page.cursors[cursor] {
			return fmt.Errorf("continuation did not advance")
		}
		if len(*p.Nodes) == 0 || received == page.total {
			return fmt.Errorf("connection returned hasNextPage=true with %d page nodes at %d of %d nodes", len(*p.Nodes), received, page.total)
		}
		page.cursors[cursor] = true
		page.after = cursor
	} else if received != page.total && !page.partial {
		return fmt.Errorf("connection ended before totalCount")
	}
	for _, raw := range *p.Nodes {
		n, err := typedNode(response, raw, r.target)
		if err != nil {
			return err
		}
		if page.ids[n.MetadataID] {
			return fmt.Errorf("repeated Metadata ID in connection")
		}
		page.ids[n.MetadataID] = true
		if err := g.related(current, r, n); err != nil {
			return err
		}
		// At the node limit, later rows may still link two retained nodes.
		if g.stopped && len(g.edges) >= MaxLineageEdges {
			break
		}
	}
	return nil
}

// Multiple first pages share one bounded operation. Only a continuing connection
// is requested on subsequent pages, so its cursor cannot affect another relation.
func (c *Client) readTypedRelations(ctx context.Context, g *typedGraph, cur lineageFrontier, steps []planStep) error {
	pages := map[string]*typedCursor{}
	for _, s := range steps {
		pages[s.r.field] = &typedCursor{total: -1, ids: typeSet{}, cursors: typeSet{}}
	}
	defer func() {
		for _, step := range steps {
			if !pages[step.r.field].done {
				g.mark([]planStep{step})
			}
		}
	}()
	pending := [][]planStep{steps}
	for len(pending) > 0 {
		group := pending[0]
		pending = pending[1:]
		// Only report a full graph as incomplete when another read is pending.
		var limitWarning string
		switch {
		case len(g.nodes) >= MaxLineageNodes:
			limitWarning = lineageNodeBoundWarning
		case len(g.edges) >= MaxLineageEdges:
			limitWarning = lineageEdgeBoundWarning
		case g.requests >= maxLineageRequests:
			limitWarning = "Lineage reached the Metadata request limit; the capture is incomplete."
		}
		if limitWarning != "" {
			g.capture.Warnings = append(g.capture.Warnings, limitWarning)
			g.stopped = true
			return nil
		}
		after := pages[group[0].r.field].after
		vars := map[string]any{"id": cur.node.MetadataID}
		if slices.ContainsFunc(group, func(s planStep) bool { return strings.HasSuffix(s.r.field, "Connection") }) {
			vars["first"] = g.req.PageSize
		}
		if after != "" {
			vars["after"] = after
		}
		g.requests++
		response, data, warnings, queryErr := c.doLineageQuery(ctx, typedLineageQuery(cur.node.TableauType, group, after != ""), vars)
		g.capture.RequestIDs = append(g.capture.RequestIDs, response.TableauRequestID, tableau.RequestID(queryErr))
		g.capture.Warnings = append(g.capture.Warnings, warnings...)
		if len(warnings) > 0 || queryErr != nil {
			g.mark(group)
			g.capture.Complete = false
			for _, s := range group {
				pages[s.r.field].partial = true
			}
		}
		fields, err := decodeLineageAnchor(response, data, cur.node)
		if err == nil {
			for _, step := range group {
				page := pages[step.r.field]
				if pageErr := g.consume(response, cur, step, fields[step.r.field], page); pageErr != nil {
					if err == nil {
						err = &RelationError{RootKind: g.req.Kind, RootRESTLUID: g.req.RESTLUID, Relation: step.r.field, Cause: protocolError(response, "%s: %v", step.r.field, pageErr)}
					}
					continue
				}
				if g.stopped {
					// Remaining fields in this response may still link retained nodes.
					continue
				}
				if page.after != "" {
					pending = append(pending, []planStep{step})
					continue
				}
				page.done = true
				if g.rootProven && cur.depth == 0 && cur.node.TableauType == "PublishedDatasource" && step.r.field == "fieldsConnection" && !page.partial {
					g.capture.RootFieldsComplete = !slices.ContainsFunc(lineagePossibleTypes["Field"], func(t string) bool { return !g.plan.selected[lineageSelectorByType[t]] })
				}
			}
		}
		if queryErr != nil {
			err = queryErr
		}
		if err != nil {
			g.capture.Warnings = append(g.capture.Warnings, "A Metadata lineage relationship could not be captured; the graph is incomplete.")
			var existing *RelationError
			if errors.As(err, &existing) {
				return err
			}
			names := make([]string, 0, len(group))
			for _, s := range group {
				names = append(names, s.r.field)
			}
			return &RelationError{RootKind: g.req.Kind, RootRESTLUID: g.req.RESTLUID, Relation: strings.Join(names, ","), Cause: err}
		}
		if g.stopped {
			return nil
		}
	}
	return nil
}

func decodeLineageAnchor(response tableau.Response, data json.RawMessage, expected Node) (map[string]json.RawMessage, error) {
	var result struct {
		Anchor typedPage `json:"anchor"`
	}
	if err := json.Unmarshal(data, &result); err != nil || !result.Anchor.valid() || *result.Anchor.Total != 1 || *result.Anchor.Info.HasNextPage || len(*result.Anchor.Nodes) != 1 {
		return nil, protocolError(response, "missing or incomplete anchor")
	}
	raw := (*result.Anchor.Nodes)[0]
	anchor, err := typedNode(response, raw, expected.TableauType)
	if err != nil {
		return nil, protocolError(response, "invalid lineage anchor: %v", err)
	}
	if anchor != expected {
		return nil, protocolError(response, "anchor changed identity")
	}
	var fields map[string]json.RawMessage
	err = json.Unmarshal(raw, &fields)
	return fields, err
}
