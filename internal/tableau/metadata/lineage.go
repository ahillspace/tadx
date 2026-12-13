package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
)

const (
	// DefaultLineageDepth is the direct-neighbor capture depth.
	DefaultLineageDepth = 1
	// MaxLineageDepth bounds transitive capture.
	MaxLineageDepth = 3
	// LineagePageSize is the frozen maximum Metadata connection page size.
	LineagePageSize = 100
	// MaxLineageNodes bounds transport work before artifact normalization.
	MaxLineageNodes = 500
	// MaxLineageEdges bounds transport work before artifact normalization.
	MaxLineageEdges    = 1000
	maxLineageWarnings = 20
	maxLineageRequests = 1000
)

// ResourceKind is one lineage node kind. Capture roots remain REST-backed content.
type ResourceKind string

const (
	KindWorkbook            ResourceKind = "workbook"
	KindPublishedDatasource ResourceKind = "published_datasource"
	KindEmbeddedDatasource  ResourceKind = "embedded_datasource"
	KindFlow                ResourceKind = "flow"
	KindDatabase            ResourceKind = "database"
	KindTable               ResourceKind = "table"
)

// Direction selects factual directed relationships around the root.
type Direction string

const (
	DirectionUpstream   Direction = "upstream"
	DirectionDownstream Direction = "downstream"
	DirectionBoth       Direction = "both"
)

// CaptureRequest selects one bounded lineage capture.
type CaptureRequest struct {
	Kind      ResourceKind
	RESTLUID  string
	Direction Direction
	Depth     int
	Fields    bool
	PageSize  int
	Selection *value.LineageSelection
}

// Node keeps the Metadata ID separate from the optional REST LUID.
type Node = value.LineageNode

// Edge is one factual directed relationship.
type Edge = value.LineageEdge

// Capture is one transport-neutral Metadata API result.
type Capture struct {
	RootRESTLUID       string
	RootMetadataID     string
	Complete           bool
	Nodes              []Node
	Edges              []Edge
	Warnings           []string
	RequestIDs         []string
	RequestIDsOmitted  int
	MatchIDs           []string
	Coverage           []value.LineageTypeCoverage
	RootFieldsComplete bool
}

// RelationError identifies the bounded relationship read that prevented a
// lineage capture from completing while preserving the provider cause.
type RelationError struct {
	RootKind     ResourceKind
	RootRESTLUID string
	Relation     string
	Cause        error
}

func (e *RelationError) Error() string {
	return fmt.Sprintf("capture %s lineage relationship %s for REST LUID %q: %v", e.RootKind, e.Relation, e.RootRESTLUID, e.Cause)
}

func (e *RelationError) Unwrap() error { return e.Cause }

// FailureFor returns bounded provider context without copying provider error
// text, which may contain response details that are not safe for artifacts.
func FailureFor(request CaptureRequest, err error) value.LineageFailure {
	failure := value.LineageFailure{
		Provider:     "tableau-metadata",
		RootKind:     string(request.Kind),
		RootRESTLUID: strings.TrimSpace(request.RESTLUID),
		RequestID:    tableau.RequestID(err),
	}
	if relation, ok := errors.AsType[*RelationError](err); ok {
		failure.RootKind = string(relation.RootKind)
		failure.RootRESTLUID = strings.TrimSpace(relation.RootRESTLUID)
		failure.Relation = strings.TrimSpace(relation.Relation)
	}
	return failure
}

// LineageReader captures bounded factual Metadata API relationships.
type LineageReader interface {
	CaptureLineage(context.Context, CaptureRequest) (Capture, error)
}

type lineageRelation struct {
	field      string
	targetKind ResourceKind
	direction  Direction
	linked     bool
	contained  bool
}

var lineageRelations = map[ResourceKind]map[Direction][]lineageRelation{
	KindWorkbook: {
		DirectionUpstream: {
			{field: "upstreamDatasourcesConnection", targetKind: KindPublishedDatasource, direction: DirectionUpstream},
			{field: "upstreamDatabasesConnection", targetKind: KindDatabase, direction: DirectionUpstream},
			{field: "upstreamTablesConnection", targetKind: KindTable, direction: DirectionUpstream},
			{field: "embeddedDatasourcesConnection", targetKind: KindEmbeddedDatasource, contained: true},
		},
		DirectionDownstream: {{field: "embeddedDatasourcesConnection", targetKind: KindEmbeddedDatasource, contained: true}},
	},
	KindPublishedDatasource: {
		DirectionUpstream: {
			{field: "upstreamDatasourcesConnection", targetKind: KindPublishedDatasource, direction: DirectionUpstream},
			{field: "upstreamFlowsConnection", targetKind: KindFlow, direction: DirectionUpstream},
			{field: "upstreamDatabasesConnection", targetKind: KindDatabase, direction: DirectionUpstream},
			{field: "upstreamTablesConnection", targetKind: KindTable, direction: DirectionUpstream},
		},
		DirectionDownstream: {
			{field: "downstreamDatasourcesConnection", targetKind: KindPublishedDatasource, direction: DirectionDownstream},
			{field: "downstreamFlowsConnection", targetKind: KindFlow, direction: DirectionDownstream},
			{field: "downstreamWorkbooksConnection", targetKind: KindWorkbook, direction: DirectionDownstream},
			{field: "downstreamDatabasesConnection", targetKind: KindDatabase, direction: DirectionDownstream},
			{field: "downstreamTablesConnection", targetKind: KindTable, direction: DirectionDownstream},
		},
	},
	KindFlow: {
		DirectionUpstream: {
			{field: "upstreamDatasourcesConnection", targetKind: KindPublishedDatasource, direction: DirectionUpstream},
			{field: "upstreamLinkedFlowsConnection", targetKind: KindFlow, direction: DirectionUpstream, linked: true},
			{field: "upstreamDatabasesConnection", targetKind: KindDatabase, direction: DirectionUpstream},
			{field: "upstreamTablesConnection", targetKind: KindTable, direction: DirectionUpstream},
		},
		DirectionDownstream: {
			{field: "downstreamDatasourcesConnection", targetKind: KindPublishedDatasource, direction: DirectionDownstream},
			{field: "downstreamLinkedFlowsConnection", targetKind: KindFlow, direction: DirectionDownstream, linked: true},
			{field: "downstreamWorkbooksConnection", targetKind: KindWorkbook, direction: DirectionDownstream},
			{field: "downstreamDatabasesConnection", targetKind: KindDatabase, direction: DirectionDownstream},
			{field: "downstreamTablesConnection", targetKind: KindTable, direction: DirectionDownstream},
		},
	},
	KindTable: {
		DirectionUpstream: {
			{field: "database", targetKind: KindDatabase, direction: DirectionUpstream},
		},
	},
}

type lineageFrontier struct {
	node  Node
	depth int
}

// CaptureLineage returns one deterministic graph of factual, bounded relationships.
func (c *Client) CaptureLineage(ctx context.Context, input CaptureRequest) (Capture, error) {
	if c == nil || c.transport == nil || c.session == nil || strings.TrimSpace(c.serverURL) == "" {
		return Capture{}, errors.New("Tableau metadata client is not configured")
	}
	request, err := ValidateLineageRequest(input)
	if err != nil {
		return Capture{}, err
	}

	if request.Selection != nil {
		return c.captureTypedLineage(ctx, request)
	}

	root, response, warnings, err := c.resolveLineageRoot(ctx, request)
	if err != nil {
		return Capture{}, err
	}
	capture := Capture{
		RootRESTLUID: request.RESTLUID, RootMetadataID: root.MetadataID, Complete: len(warnings) == 0,
		Nodes: []Node{root}, Warnings: append([]string(nil), warnings...), RequestIDs: requestIDs(response),
	}
	if len(warnings) > 0 {
		return normalizeCapture(capture), nil
	}

	nodes := map[string]Node{root.MetadataID: root}
	restIdentities := map[string]string{lineageRESTKey(root): root.MetadataID}
	edges := make(map[string]Edge)
	frontier := []lineageFrontier{{node: root, depth: 0}}
	expanded := make(map[string]struct{})
	bounded := false
	for len(frontier) > 0 && !bounded {
		current := frontier[0]
		frontier = frontier[1:]
		if current.depth >= request.Depth {
			continue
		}
		if _, exists := expanded[current.node.MetadataID]; exists {
			continue
		}
		expanded[current.node.MetadataID] = struct{}{}
		for _, relation := range relationsFor(current.node.Kind, request.Direction) {
			remainingNodes := MaxLineageNodes - len(nodes)
			remainingEdges := MaxLineageEdges - len(edges)
			if remainingEdges <= 0 {
				capture.Complete = false
				capture.Warnings = append(capture.Warnings, lineageEdgeBoundWarning)
				bounded = true
				break
			}
			neighbors, responses, relationWarnings, limitWarning, err := c.readLineageRelation(ctx, request, current.node, relation, remainingNodes, remainingEdges, nodes)
			for _, queryResponse := range responses {
				capture.RequestIDs = append(capture.RequestIDs, queryResponse.TableauRequestID)
			}
			if requestID := tableau.RequestID(err); requestID != "" {
				capture.RequestIDs = append(capture.RequestIDs, requestID)
			}
			capture.Warnings = append(capture.Warnings, relationWarnings...)
			if len(relationWarnings) > 0 {
				capture.Complete = false
			}
			if limitWarning != "" {
				capture.Complete = false
				capture.Warnings = append(capture.Warnings, limitWarning)
				bounded = true
			}
			for _, neighbor := range neighbors {
				if err := addLineageNode(nodes, restIdentities, neighbor); err != nil {
					capture.Complete = false
					return finalizeCapture(capture, nodes, edges), protocolError(lastResponse(responses, response), "%v", err)
				}
				if len(nodes) > MaxLineageNodes {
					delete(nodes, neighbor.MetadataID)
					delete(restIdentities, lineageRESTKey(neighbor))
					capture.Complete = false
					capture.Warnings = append(capture.Warnings, lineageNodeBoundWarning)
					bounded = true
					break
				}
				edge := lineageEdge(current.node, neighbor, relation.direction)
				if relation.contained {
					edge = Edge{FromMetadataID: current.node.MetadataID, ToMetadataID: neighbor.MetadataID, Relationship: "contains"}
				}
				if edge.FromMetadataID == edge.ToMetadataID {
					capture.Complete = false
					capture.Warnings = append(capture.Warnings, "Lineage omitted a self-referential edge; the capture is incomplete.")
					continue
				}
				edges[lineageEdgeKey(edge)] = edge
				if len(edges) > MaxLineageEdges {
					delete(edges, lineageEdgeKey(edge))
					capture.Complete = false
					capture.Warnings = append(capture.Warnings, lineageEdgeBoundWarning)
					bounded = true
					break
				}
				if current.depth+1 < request.Depth && !relation.contained {
					frontier = append(frontier, lineageFrontier{node: neighbor, depth: current.depth + 1})
				}
			}
			if err != nil {
				capture.Complete = false
				capture.Warnings = append(capture.Warnings, fmt.Sprintf("Lineage relationship %s could not be captured; the graph is incomplete.", relation.field))
				return finalizeCapture(capture, nodes, edges), &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: relation.field, Cause: err}
			}
			if bounded {
				break
			}
		}
	}
	if request.Fields && !bounded {
		if err := c.enrichLineageFields(ctx, request, &capture, nodes, restIdentities, edges); err != nil {
			capture.Complete = false
			return finalizeCapture(capture, nodes, edges), err
		}
	}
	return finalizeCapture(capture, nodes, edges), nil
}

func finalizeCapture(capture Capture, nodes map[string]Node, edges map[string]Edge) Capture {
	capture.Nodes = capture.Nodes[:0]
	for _, node := range nodes {
		capture.Nodes = append(capture.Nodes, node)
	}
	for _, edge := range edges {
		capture.Edges = append(capture.Edges, edge)
	}
	return normalizeCapture(capture)
}

const (
	lineageNodeBoundWarning = "Lineage reached the 500-node transport limit; the capture is incomplete."
	lineageEdgeBoundWarning = "Lineage reached the 1000-edge transport limit; the capture is incomplete."
)

func (c *Client) resolveLineageRoot(ctx context.Context, request CaptureRequest) (Node, tableau.Response, []string, error) {
	query, err := StaticLineageRootQuery(request.Kind)
	if err != nil {
		return Node{}, tableau.Response{}, nil, err
	}
	response, envelope, warnings, err := c.queryLineage(ctx, query, map[string]any{"rootLuid": request.RESTLUID, "after": nil, "pageSize": 2})
	if err != nil {
		return Node{}, response, nil, err
	}
	connection := envelope.Data.connection(request.Kind)
	root, err := exactLineageRoot(response, connection, request.Kind, request.RESTLUID)
	if err != nil {
		return Node{}, response, nil, err
	}
	return root, response, warnings, nil
}

func (c *Client) readLineageRelation(ctx context.Context, request CaptureRequest, root Node, relation lineageRelation, maxNewNodes, maxEdges int, knownNodes map[string]Node) ([]Node, []tableau.Response, []string, string, error) {
	query, err := lineageRelationQuery(ResourceKind(root.Kind), relation)
	if err != nil {
		return nil, nil, nil, "", err
	}
	if ResourceKind(root.Kind) == KindTable {
		return c.readTableDatabaseRelation(ctx, query, root, relation, maxNewNodes, knownNodes)
	}
	var after any
	total := -1
	seenCursors := make(map[string]struct{})
	seenNodes := make(map[string]struct{})
	result := make([]Node, 0)
	newNodeCount := 0
	responses := make([]tableau.Response, 0, 1)
	warnings := make([]string, 0)
	for {
		pageSize := request.PageSize
		if remaining := maxEdges - len(result); remaining < pageSize {
			pageSize = remaining
		}
		response, envelope, pageWarnings, queryErr := c.queryLineage(ctx, query, map[string]any{"rootLuid": root.RESTLUID, "after": after, "pageSize": pageSize})
		responses = append(responses, response)
		warnings = append(warnings, pageWarnings...)
		if queryErr != nil {
			return result, responses, warnings, "", queryErr
		}
		connection := envelope.Data.connection(ResourceKind(root.Kind))
		returnedRoot, rootErr := exactLineageRoot(response, connection, ResourceKind(root.Kind), root.RESTLUID)
		if rootErr != nil {
			return result, responses, warnings, "", rootErr
		}
		if returnedRoot != root {
			return result, responses, warnings, "", protocolError(response, "lineage root REST LUID %q changed identity while paging %s", root.RESTLUID, relation.field)
		}
		relationship := (*connection.Nodes)[0].relation(relation)
		if relationship == nil || relationship.TotalCount == nil || relationship.PageInfo == nil || relationship.Nodes == nil {
			return result, responses, warnings, "", protocolError(response, "%s omitted totalCount, pageInfo, or nodes", relation.field)
		}
		if *relationship.TotalCount < 0 {
			return result, responses, warnings, "", protocolError(response, "%s returned a negative totalCount", relation.field)
		}
		if total < 0 {
			total = *relationship.TotalCount
		} else if total != *relationship.TotalCount {
			return result, responses, warnings, "", protocolError(response, "%s changed totalCount from %d to %d while paging", relation.field, total, *relationship.TotalCount)
		}
		pageNodes := make([]Node, 0, len(*relationship.Nodes))
		pageNewNodeCount := 0
		for _, raw := range *relationship.Nodes {
			if len(result)+len(pageNodes) == maxEdges {
				break
			}
			neighborRaw := raw
			if relation.linked {
				if raw.Asset == nil {
					return result, responses, warnings, "", protocolError(response, "%s returned a linked flow without an asset", relation.field)
				}
				neighborRaw = *raw.Asset
			}
			neighbor := Node{MetadataID: strings.TrimSpace(neighborRaw.ID), Kind: string(relation.targetKind), RESTLUID: strings.TrimSpace(neighborRaw.LUID), Name: strings.TrimSpace(neighborRaw.Name)}
			if neighbor.MetadataID == "" {
				return result, responses, warnings, "", protocolError(response, "%s returned a %s without a Metadata identity", relation.field, relation.targetKind)
			}
			if isRESTBackedLineageKind(relation.targetKind) && neighbor.RESTLUID == "" {
				return result, responses, warnings, "", protocolError(response, "%s returned a %s without distinct Metadata and REST identities", relation.field, relation.targetKind)
			}
			if _, exists := seenNodes[neighbor.MetadataID]; exists {
				return result, responses, warnings, "", protocolError(response, "%s repeated Metadata ID %q within one connection", relation.field, neighbor.MetadataID)
			}
			if _, exists := knownNodes[neighbor.MetadataID]; !exists {
				if newNodeCount+pageNewNodeCount == maxNewNodes {
					return append(result, pageNodes...), responses, warnings, lineageNodeBoundWarning, nil
				}
				pageNewNodeCount++
			}
			seenNodes[neighbor.MetadataID] = struct{}{}
			pageNodes = append(pageNodes, neighbor)
		}
		received := len(result) + len(pageNodes)
		if received > total {
			return result, responses, warnings, "", protocolError(response, "%s returned more nodes than totalCount", relation.field)
		}
		if relationship.PageInfo.HasNextPage == nil {
			return result, responses, warnings, "", protocolError(response, "%s omitted pageInfo.hasNextPage", relation.field)
		}
		if received == maxEdges && received < total {
			return append(result, pageNodes...), responses, warnings, lineageEdgeBoundWarning, nil
		}
		if !*relationship.PageInfo.HasNextPage {
			if received != total && len(warnings) == 0 {
				return result, responses, warnings, "", protocolError(response, "%s ended at %d of %d nodes", relation.field, received, total)
			}
			return append(result, pageNodes...), responses, warnings, "", nil
		}
		cursor := strings.TrimSpace(relationship.PageInfo.EndCursor)
		if cursor == "" {
			return result, responses, warnings, "", protocolError(response, "%s has another page without an end cursor", relation.field)
		}
		if _, exists := seenCursors[cursor]; exists {
			return result, responses, warnings, "", protocolError(response, "%s repeated cursor %q", relation.field, cursor)
		}
		if len(pageNodes) == 0 || received == total {
			return result, responses, warnings, "", protocolError(response, "%s returned hasNextPage=true with %d page nodes at %d of %d nodes", relation.field, len(pageNodes), received, total)
		}
		result = append(result, pageNodes...)
		newNodeCount += pageNewNodeCount
		seenCursors[cursor] = struct{}{}
		after = cursor
	}
}

func (c *Client) readTableDatabaseRelation(ctx context.Context, query string, root Node, relation lineageRelation, maxNewNodes int, knownNodes map[string]Node) ([]Node, []tableau.Response, []string, string, error) {
	response, envelope, warnings, err := c.queryLineage(ctx, query, map[string]any{"rootMetadataID": root.MetadataID})
	responses := []tableau.Response{response}
	if err != nil {
		return nil, responses, warnings, "", err
	}
	connection := envelope.Data.connection(KindTable)
	returnedRoot, err := exactMetadataLineageRoot(response, connection, KindTable, root.MetadataID)
	if err != nil {
		return nil, responses, warnings, "", err
	}
	if returnedRoot != root {
		return nil, responses, warnings, "", protocolError(response, "table lineage root Metadata ID %q changed identity", root.MetadataID)
	}
	databaseJSON := (*connection.Nodes)[0].Database
	if len(databaseJSON) == 0 {
		return nil, responses, warnings, "", protocolError(response, "database field was omitted for table Metadata ID %q", root.MetadataID)
	}
	if string(databaseJSON) == "null" {
		return nil, responses, warnings, "", nil
	}
	var database lineageNode
	if err := json.Unmarshal(databaseJSON, &database); err != nil {
		return nil, responses, warnings, "", protocolError(response, "database field for table Metadata ID %q was malformed", root.MetadataID)
	}
	neighbor := Node{MetadataID: strings.TrimSpace(database.ID), Kind: string(relation.targetKind), Name: strings.TrimSpace(database.Name)}
	if neighbor.MetadataID == "" {
		return nil, responses, warnings, "", protocolError(response, "database returned for table Metadata ID %q omitted its Metadata identity", root.MetadataID)
	}
	if _, exists := knownNodes[neighbor.MetadataID]; !exists && maxNewNodes < 1 {
		return nil, responses, warnings, lineageNodeBoundWarning, nil
	}
	return []Node{neighbor}, responses, warnings, "", nil
}

func isRESTBackedLineageKind(kind ResourceKind) bool {
	return kind == KindWorkbook || kind == KindPublishedDatasource || kind == KindFlow
}

func (c *Client) queryLineage(ctx context.Context, query string, variables map[string]any) (tableau.Response, lineageEnvelope, []string, error) {
	response, data, warnings, err := c.doLineageQuery(ctx, query, variables)
	if err != nil {
		return response, lineageEnvelope{}, warnings, err
	}
	var envelope lineageEnvelope
	if len(data) > 0 {
		if err = json.Unmarshal(data, &envelope.Data); err != nil {
			return response, lineageEnvelope{}, warnings, protocolError(response, "decode Metadata API lineage data: %v", err)
		}
	}
	return response, envelope, warnings, nil
}

func (c *Client) doLineageQuery(ctx context.Context, query string, variables map[string]any) (tableau.Response, json.RawMessage, []string, error) {
	body, err := json.Marshal(graphqlRequest{Query: query, Variables: variables})
	if err != nil {
		return tableau.Response{}, nil, nil, fmt.Errorf("encode Tableau lineage query: %w", err)
	}
	response, err := c.transport.Do(ctx, c.session, tableau.Request{
		Method: http.MethodPost, ServerURL: c.serverURL, Path: "/api/metadata/graphql",
		Operation: queryOperation, Body: body, ContentType: "application/json", Accept: "application/json",
		MaxResponseBytes: maxResponseBytes,
	})
	if err != nil {
		return tableau.Response{}, nil, nil, err
	}
	var envelope struct {
		Data     json.RawMessage `json:"data"`
		Errors   []graphqlIssue  `json:"errors"`
		Warnings json.RawMessage `json:"warnings"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil {
		return response, nil, nil, tableau.NewProtocolError(queryOperation, response, fmt.Errorf("decode Metadata API lineage response: %w", err), false)
	}
	topWarnings, err := decodeWarnings(envelope.Warnings)
	if err != nil {
		return response, nil, nil, tableau.NewProtocolError(queryOperation, response, fmt.Errorf("decode Metadata API lineage warnings: %w", err), false)
	}
	issues := append(append([]graphqlIssue(nil), envelope.Errors...), topWarnings...)
	if len(issues) == 0 {
		return response, envelope.Data, nil, nil
	}
	incomplete := make([]string, 0, len(issues))
	fatal := make([]graphqlIssue, 0, len(issues))
	for _, issue := range issues {
		if isIncompleteLineageIssue(issue) {
			if len(incomplete) < maxLineageWarnings {
				incomplete = append(incomplete, fmt.Sprintf("Metadata API reported %s; lineage is incomplete.", safeLineageIssueCode(issue)))
			}
			continue
		}
		fatal = append(fatal, issue)
	}
	if len(fatal) > 0 {
		return response, envelope.Data, incomplete, newGraphQLIssuesError(response, issues)
	}
	return response, envelope.Data, incomplete, nil
}

func isIncompleteLineageIssue(issue graphqlIssue) bool {
	switch issue.code() {
	case "BACKFILL_RUNNING", "INHERITANCE_INCOMPLETE", "LINKED_RESULTS_INCOMPLETE", "MAX_PAGE_SIZE_EXCEEDED", "NODE_LIMIT_EXCEEDED", "TIME_LIMIT_EXCEEDED", "USER_VISIBILITY_IS_LIMITED":
		return true
	default:
		return strings.EqualFold(strings.TrimSpace(issue.Extensions.Severity), "WARNING")
	}
}

func safeLineageIssueCode(issue graphqlIssue) string {
	switch issue.code() {
	case "BACKFILL_RUNNING", "INHERITANCE_INCOMPLETE", "LINKED_RESULTS_INCOMPLETE", "MAX_PAGE_SIZE_EXCEEDED", "NODE_LIMIT_EXCEEDED", "TIME_LIMIT_EXCEEDED", "USER_VISIBILITY_IS_LIMITED":
		return issue.code()
	default:
		return "UNKNOWN_WARNING"
	}
}

func exactLineageRoot(response tableau.Response, connection *lineageConnection, kind ResourceKind, expectedLUID string) (Node, error) {
	if connection == nil || connection.TotalCount == nil || connection.PageInfo == nil || connection.Nodes == nil {
		return Node{}, protocolError(response, "%s lineage root connection omitted totalCount, pageInfo, or nodes", kind)
	}
	if connection.PageInfo.HasNextPage == nil {
		return Node{}, protocolError(response, "%s lineage root connection omitted pageInfo.hasNextPage", kind)
	}
	if *connection.TotalCount != 1 || len(*connection.Nodes) != 1 || *connection.PageInfo.HasNextPage {
		return Node{}, protocolError(response, "expected exactly one %s lineage root for REST LUID %q", kind, expectedLUID)
	}
	raw := (*connection.Nodes)[0]
	root := Node{MetadataID: strings.TrimSpace(raw.ID), Kind: string(kind), RESTLUID: strings.TrimSpace(raw.LUID), Name: strings.TrimSpace(raw.Name)}
	if response.ContainsCredential(root.MetadataID) || response.ContainsCredential(root.RESTLUID) || response.ContainsCredential(root.Name) {
		return Node{}, protocolError(response, "root contains a protected credential")
	}
	if root.MetadataID == "" || root.RESTLUID == "" {
		return Node{}, protocolError(response, "%s lineage root omitted its Metadata ID or REST LUID", kind)
	}
	if root.RESTLUID != expectedLUID {
		return Node{}, protocolError(response, "%s lineage root returned REST LUID %q, expected REST LUID %q", kind, root.RESTLUID, expectedLUID)
	}
	return root, nil
}

func exactMetadataLineageRoot(response tableau.Response, connection *lineageConnection, kind ResourceKind, expectedMetadataID string) (Node, error) {
	if connection == nil || connection.TotalCount == nil || connection.PageInfo == nil || connection.Nodes == nil {
		return Node{}, protocolError(response, "%s lineage root connection omitted totalCount, pageInfo, or nodes", kind)
	}
	if connection.PageInfo.HasNextPage == nil {
		return Node{}, protocolError(response, "%s lineage root connection omitted pageInfo.hasNextPage", kind)
	}
	if *connection.TotalCount != 1 || len(*connection.Nodes) != 1 || *connection.PageInfo.HasNextPage {
		return Node{}, protocolError(response, "expected exactly one %s lineage root for Metadata ID %q", kind, expectedMetadataID)
	}
	raw := (*connection.Nodes)[0]
	root := Node{MetadataID: strings.TrimSpace(raw.ID), Kind: string(kind), Name: strings.TrimSpace(raw.Name)}
	if root.MetadataID == "" {
		return Node{}, protocolError(response, "%s lineage root omitted its Metadata ID", kind)
	}
	if root.MetadataID != expectedMetadataID {
		return Node{}, protocolError(response, "%s lineage root returned Metadata ID %q, expected Metadata ID %q", kind, root.MetadataID, expectedMetadataID)
	}
	return root, nil
}

func relationsFor(kind string, direction Direction) []lineageRelation {
	byDirection := lineageRelations[ResourceKind(kind)]
	switch direction {
	case DirectionUpstream:
		return append([]lineageRelation(nil), byDirection[DirectionUpstream]...)
	case DirectionDownstream:
		return append([]lineageRelation(nil), byDirection[DirectionDownstream]...)
	default:
		result := append([]lineageRelation(nil), byDirection[DirectionUpstream]...)
		for _, relation := range byDirection[DirectionDownstream] {
			if relation.contained && direction == DirectionBoth {
				continue
			}
			result = append(result, relation)
		}
		return result
	}
}

func addLineageNode(nodes map[string]Node, restIdentities map[string]string, node Node) error {
	if current, exists := nodes[node.MetadataID]; exists {
		if current != node {
			return fmt.Errorf("Metadata ID %q has conflicting lineage identities", node.MetadataID)
		}
		return nil
	}
	if node.RESTLUID != "" {
		key := lineageRESTKey(node)
		if currentID, exists := restIdentities[key]; exists && currentID != node.MetadataID {
			return fmt.Errorf("REST identity %q maps to Metadata IDs %q and %q", key, currentID, node.MetadataID)
		}
		restIdentities[key] = node.MetadataID
	}
	nodes[node.MetadataID] = node
	return nil
}

func lineageRESTKey(node Node) string { return node.Kind + "\x00" + node.RESTLUID }

func lineageEdge(root, neighbor Node, direction Direction) Edge {
	if direction == DirectionUpstream {
		return Edge{FromMetadataID: neighbor.MetadataID, ToMetadataID: root.MetadataID, Relationship: string(direction)}
	}
	return Edge{FromMetadataID: root.MetadataID, ToMetadataID: neighbor.MetadataID, Relationship: string(direction)}
}

func lineageEdgeKey(edge Edge) string {
	return edge.FromMetadataID + "\x00" + edge.ToMetadataID + "\x00" + edge.Relationship + "\x00" + edge.ProviderRelation
}

func normalizeCapture(capture Capture) Capture {
	sort.Slice(capture.Nodes, func(i, j int) bool {
		return lineageNodeKey(capture.Nodes[i]) < lineageNodeKey(capture.Nodes[j])
	})
	sort.Slice(capture.Edges, func(i, j int) bool {
		return lineageEdgeKey(capture.Edges[i]) < lineageEdgeKey(capture.Edges[j])
	})
	capture.Warnings, _ = uniqueSortedLineageStrings(capture.Warnings, maxLineageWarnings)
	capture.RequestIDs, capture.RequestIDsOmitted = uniqueSortedLineageStrings(capture.RequestIDs, maxLineageWarnings)
	return capture
}

func lineageNodeKey(node Node) string {
	return node.MetadataID + "\x00" + node.Kind + "\x00" + node.RESTLUID + "\x00" + node.Name
}

func uniqueSortedLineageStrings(values []string, limit int) ([]string, int) {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	if len(result) > limit {
		return result[:limit], len(result) - limit
	}
	return result, 0
}

func requestIDs(response tableau.Response) []string {
	if strings.TrimSpace(response.TableauRequestID) == "" {
		return nil
	}
	return []string{response.TableauRequestID}
}

func lastResponse(responses []tableau.Response, fallback tableau.Response) tableau.Response {
	if len(responses) == 0 {
		return fallback
	}
	return responses[len(responses)-1]
}

// ValidateLineageRequest applies frozen defaults and rejects unsupported scope.
func ValidateLineageRequest(request CaptureRequest) (CaptureRequest, error) {
	request.RESTLUID = strings.TrimSpace(request.RESTLUID)
	if request.Kind != KindWorkbook && request.Kind != KindPublishedDatasource && request.Kind != KindFlow {
		return CaptureRequest{}, fmt.Errorf("unsupported lineage root kind %q", request.Kind)
	}
	if request.Fields && request.Kind == KindFlow {
		return CaptureRequest{}, errors.New("field lineage is supported only for workbook and published datasource roots")
	}
	if request.RESTLUID == "" {
		return CaptureRequest{}, errors.New("lineage root REST LUID is required")
	}
	if request.Direction == "" {
		request.Direction = DirectionBoth
	}
	if request.Direction != DirectionUpstream && request.Direction != DirectionDownstream && request.Direction != DirectionBoth {
		return CaptureRequest{}, fmt.Errorf("unsupported lineage direction %q", request.Direction)
	}
	if request.Depth == 0 {
		request.Depth = DefaultLineageDepth
	}
	if request.Depth < 1 || request.Depth > MaxLineageDepth {
		return CaptureRequest{}, fmt.Errorf("lineage depth must be between 1 and %d", MaxLineageDepth)
	}
	if request.PageSize == 0 {
		request.PageSize = LineagePageSize
	}
	if request.PageSize < 1 || request.PageSize > LineagePageSize {
		return CaptureRequest{}, fmt.Errorf("lineage page size must be between 1 and %d", LineagePageSize)
	}
	return request, nil
}

// StaticLineageRootQuery returns the frozen identity-mapping query for a root.
// It performs no transport work and intentionally does not invent lineage edges.
func StaticLineageRootQuery(kind ResourceKind) (string, error) {
	switch kind {
	case KindWorkbook:
		return workbookLineageRootQuery, nil
	case KindPublishedDatasource:
		return publishedDatasourceLineageRootQuery, nil
	case KindFlow:
		return flowLineageRootQuery, nil
	default:
		return "", fmt.Errorf("unsupported lineage root kind %q", kind)
	}
}

const workbookLineageRootQuery = `query LineageWorkbookRoot($rootLuid: String!, $after: String, $pageSize: Int!) {
  workbooksConnection(first: $pageSize, after: $after, filter: {luid: $rootLuid}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount
    pageInfo { hasNextPage endCursor }
    nodes { id luid name }
  }
}`

const publishedDatasourceLineageRootQuery = `query LineagePublishedDatasourceRoot($rootLuid: String!, $after: String, $pageSize: Int!) {
  publishedDatasourcesConnection(first: $pageSize, after: $after, filter: {luid: $rootLuid}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount
    pageInfo { hasNextPage endCursor }
    nodes { id luid name }
  }
}`

const flowLineageRootQuery = `query LineageFlowRoot($rootLuid: String!, $after: String, $pageSize: Int!) {
  flowsConnection(first: $pageSize, after: $after, filter: {luid: $rootLuid}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount
    pageInfo { hasNextPage endCursor }
    nodes { id luid name }
  }
}`

func lineageRelationQuery(kind ResourceKind, relation lineageRelation) (string, error) {
	if kind == KindTable && relation.field == "database" {
		return `query LineageTableDatabase($rootMetadataID: ID!) {
  databaseTablesConnection(first: 2, filter: {idWithin: [$rootMetadataID]}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount
    pageInfo { hasNextPage endCursor }
    nodes {
      id
      name
      database { id name }
    }
  }
}`, nil
	}
	rootField, operation, err := lineageRootField(kind)
	if err != nil {
		return "", err
	}
	nodes := "nodes { id luid name }"
	if relation.targetKind == KindDatabase || relation.targetKind == KindTable || relation.targetKind == KindEmbeddedDatasource {
		nodes = "nodes { id name }"
	}
	if relation.linked {
		nodes = "nodes { asset { id luid name } fromEdges toEdges }"
	}
	return fmt.Sprintf(`query %s($rootLuid: String!, $after: String, $pageSize: Int!) {
  %s(first: 2, filter: {luid: $rootLuid}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount
    pageInfo { hasNextPage endCursor }
    nodes {
      id
      luid
      name
      %s(first: $pageSize, after: $after, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) {
        totalCount
        pageInfo { hasNextPage endCursor }
        %s
      }
    }
  }
}`, operation+lineageOperationSuffix(relation.field), rootField, relation.field, nodes), nil
}

func lineageRootField(kind ResourceKind) (string, string, error) {
	switch kind {
	case KindWorkbook:
		return "workbooksConnection", "LineageWorkbook", nil
	case KindPublishedDatasource:
		return "publishedDatasourcesConnection", "LineagePublishedDatasource", nil
	case KindFlow:
		return "flowsConnection", "LineageFlow", nil
	default:
		return "", "", fmt.Errorf("unsupported lineage root kind %q", kind)
	}
}

func lineageOperationSuffix(field string) string {
	field = strings.TrimSuffix(field, "Connection")
	if field == "" {
		return "Relation"
	}
	return strings.ToUpper(field[:1]) + field[1:]
}

type lineageEnvelope struct{ Data lineageData }

type lineageData struct {
	WorkbooksConnection            *lineageConnection `json:"workbooksConnection"`
	PublishedDatasourcesConnection *lineageConnection `json:"publishedDatasourcesConnection"`
	EmbeddedDatasourcesConnection  *lineageConnection `json:"embeddedDatasourcesConnection"`
	FlowsConnection                *lineageConnection `json:"flowsConnection"`
	DatabaseTablesConnection       *lineageConnection `json:"databaseTablesConnection"`
}

func (d lineageData) connection(kind ResourceKind) *lineageConnection {
	switch kind {
	case KindWorkbook:
		return d.WorkbooksConnection
	case KindPublishedDatasource:
		return d.PublishedDatasourcesConnection
	case KindEmbeddedDatasource:
		return d.EmbeddedDatasourcesConnection
	case KindFlow:
		return d.FlowsConnection
	case KindTable:
		return d.DatabaseTablesConnection
	default:
		return nil
	}
}

type lineageConnection struct {
	TotalCount *int           `json:"totalCount"`
	PageInfo   *pageInfo      `json:"pageInfo"`
	Nodes      *[]lineageNode `json:"nodes"`
}

type pageInfo struct {
	HasNextPage *bool  `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type lineageNode struct {
	ID                              string             `json:"id"`
	LUID                            string             `json:"luid"`
	Name                            string             `json:"name"`
	Asset                           *lineageNode       `json:"asset"`
	Database                        json.RawMessage    `json:"database"`
	UpstreamDatasourcesConnection   *lineageConnection `json:"upstreamDatasourcesConnection"`
	UpstreamFlowsConnection         *lineageConnection `json:"upstreamFlowsConnection"`
	UpstreamLinkedFlowsConnection   *lineageConnection `json:"upstreamLinkedFlowsConnection"`
	UpstreamDatabasesConnection     *lineageConnection `json:"upstreamDatabasesConnection"`
	UpstreamTablesConnection        *lineageConnection `json:"upstreamTablesConnection"`
	DownstreamDatasourcesConnection *lineageConnection `json:"downstreamDatasourcesConnection"`
	DownstreamFlowsConnection       *lineageConnection `json:"downstreamFlowsConnection"`
	DownstreamLinkedFlowsConnection *lineageConnection `json:"downstreamLinkedFlowsConnection"`
	DownstreamWorkbooksConnection   *lineageConnection `json:"downstreamWorkbooksConnection"`
	DownstreamDatabasesConnection   *lineageConnection `json:"downstreamDatabasesConnection"`
	DownstreamTablesConnection      *lineageConnection `json:"downstreamTablesConnection"`
	EmbeddedDatasourcesConnection   *lineageConnection `json:"embeddedDatasourcesConnection"`
	FieldsConnection                *lineageConnection `json:"fieldsConnection"`
	UpstreamColumnsConnection       *lineageConnection `json:"upstreamColumnsConnection"`
	RemoteField                     *lineageNode       `json:"remoteField"`
	Datasource                      *lineageNode       `json:"datasource"`
	Table                           *lineageNode       `json:"table"`
	Typename                        string             `json:"__typename"`
}

func (n lineageNode) relation(relation lineageRelation) *lineageConnection {
	switch relation.field {
	case "upstreamDatasourcesConnection":
		return n.UpstreamDatasourcesConnection
	case "upstreamFlowsConnection":
		return n.UpstreamFlowsConnection
	case "upstreamLinkedFlowsConnection":
		return n.UpstreamLinkedFlowsConnection
	case "upstreamDatabasesConnection":
		return n.UpstreamDatabasesConnection
	case "upstreamTablesConnection":
		return n.UpstreamTablesConnection
	case "downstreamDatasourcesConnection":
		return n.DownstreamDatasourcesConnection
	case "downstreamFlowsConnection":
		return n.DownstreamFlowsConnection
	case "downstreamLinkedFlowsConnection":
		return n.DownstreamLinkedFlowsConnection
	case "downstreamWorkbooksConnection":
		return n.DownstreamWorkbooksConnection
	case "downstreamDatabasesConnection":
		return n.DownstreamDatabasesConnection
	case "downstreamTablesConnection":
		return n.DownstreamTablesConnection
	case "embeddedDatasourcesConnection":
		return n.EmbeddedDatasourcesConnection
	default:
		return nil
	}
}
