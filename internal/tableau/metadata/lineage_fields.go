package metadata

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/tableau"
)

// A field connection can contain relationships outside the captured asset scope,
// so graph capacity does not bound its pages or aggregate transport work.
const (
	maxLineageFieldPages    = 100
	maxLineageFieldRequests = 1000
)

// Field enrichment uses the captured asset graph as its scope and capacity.
const lineageFieldSelection = `fieldsConnection(first: $pageSize, after: $after, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) {
  totalCount pageInfo { hasNextPage endCursor }
  nodes {
    __typename id name datasource { id }
    upstreamColumnsConnection(first: 100, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) {
      totalCount pageInfo { hasNextPage endCursor }
      nodes { id name table { id } }
    }
    ... on DatasourceField { remoteField { id name datasource { id } } }
    ... on CalculatedField {
      fieldsConnection(first: 100, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) {
        totalCount pageInfo { hasNextPage endCursor }
        nodes { id name datasource { id } }
      }
    }
  }
}`

func lineageFieldsQuery(owner Node) (string, map[string]any) {
	rootField := "publishedDatasourcesConnection"
	rootSelector := "luid: $rootLuid"
	rootVariable := "$rootLuid: String!"
	rootIdentity := "id luid name"
	variables := map[string]any{"rootLuid": owner.RESTLUID, "after": nil, "pageSize": LineagePageSize}
	if owner.Kind == string(KindEmbeddedDatasource) {
		rootField = "embeddedDatasourcesConnection"
		rootSelector = "idWithin: [$rootMetadataID]"
		rootVariable = "$rootMetadataID: ID!"
		rootIdentity = "id name"
		variables = map[string]any{"rootMetadataID": owner.MetadataID, "after": nil, "pageSize": LineagePageSize}
	}
	query := fmt.Sprintf(`query LineageDatasourceFields(%s, $after: String, $pageSize: Int!) {
  %s(first: 2, filter: {%s}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount pageInfo { hasNextPage endCursor }
    nodes { %s %s }
  }
}`, rootVariable, rootField, rootSelector, rootIdentity, lineageFieldSelection)
	return query, variables
}

func (c *Client) enrichLineageFields(ctx context.Context, request CaptureRequest, capture *Capture, nodes map[string]Node, restIdentities map[string]string, edges map[string]Edge) error {
	owners := make([]Node, 0)
	for _, node := range nodes {
		if node.Kind == string(KindPublishedDatasource) || node.Kind == string(KindEmbeddedDatasource) {
			owners = append(owners, node)
		}
	}
	slices.SortFunc(owners, func(a, b Node) int { return strings.Compare(a.MetadataID, b.MetadataID) })
	assetIDs := make(map[string]struct{}, len(nodes))
	for id := range nodes {
		assetIDs[id] = struct{}{}
	}
	requests := 0
	for _, owner := range owners {
		if len(nodes) >= MaxLineageNodes || len(edges) >= MaxLineageEdges {
			markLineageFieldBound(capture, len(nodes) >= MaxLineageNodes)
			return nil
		}
		if err := c.readLineageFields(ctx, request, owner, capture, nodes, restIdentities, edges, assetIDs, &requests); err != nil {
			if _, ok := errors.AsType[*RelationError](err); ok {
				return err
			}
			return &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: "fieldsConnection", Cause: err}
		}
	}
	return nil
}

func (c *Client) readLineageFields(ctx context.Context, request CaptureRequest, owner Node, capture *Capture, nodes map[string]Node, restIdentities map[string]string, edges map[string]Edge, assetIDs map[string]struct{}, requests *int) error {
	query, variables := lineageFieldsQuery(owner)
	variables["pageSize"] = request.PageSize
	seenCursors := make(map[string]struct{})
	seenFields := make(map[string]struct{})
	total := -1
	for range maxLineageFieldPages {
		if *requests >= maxLineageFieldRequests {
			return fmt.Errorf("lineage field enrichment exceeds %d-request bound", maxLineageFieldRequests)
		}
		*requests++
		response, envelope, warnings, err := c.queryLineage(ctx, query, variables)
		capture.RequestIDs = append(capture.RequestIDs, response.TableauRequestID)
		capture.Warnings = append(capture.Warnings, warnings...)
		if len(warnings) > 0 {
			capture.Complete = false
		}
		if err != nil {
			capture.RequestIDs = append(capture.RequestIDs, tableau.RequestID(err))
			capture.Warnings = append(capture.Warnings, "Lineage fieldsConnection could not be captured; the graph is incomplete.")
			return err
		}
		connection := envelope.Data.connection(ResourceKind(owner.Kind))
		var returned Node
		if owner.Kind == string(KindEmbeddedDatasource) {
			returned, err = exactMetadataLineageRoot(response, connection, KindEmbeddedDatasource, owner.MetadataID)
		} else {
			returned, err = exactLineageRoot(response, connection, KindPublishedDatasource, owner.RESTLUID)
		}
		if err != nil {
			return err
		}
		if returned != owner {
			return protocolError(response, "field owner %q changed identity while paging", owner.MetadataID)
		}
		fields := (*connection.Nodes)[0].FieldsConnection
		if fields == nil || fields.Nodes == nil || fields.TotalCount == nil || fields.PageInfo == nil || fields.PageInfo.HasNextPage == nil {
			return protocolError(response, "fieldsConnection omitted totalCount, pageInfo, or nodes")
		}
		if *fields.TotalCount < 0 {
			return protocolError(response, "fieldsConnection returned a negative totalCount")
		}
		if len(*fields.Nodes) > request.PageSize {
			return protocolError(response, "fieldsConnection exceeded requested page size %d", request.PageSize)
		}
		if *fields.PageInfo.HasNextPage && len(*fields.Nodes) == 0 {
			return protocolError(response, "fieldsConnection made no progress on a continuing page")
		}
		if total < 0 {
			total = *fields.TotalCount
		} else if total != *fields.TotalCount {
			return protocolError(response, "fieldsConnection changed totalCount while paging")
		}
		for _, raw := range *fields.Nodes {
			id := strings.TrimSpace(raw.ID)
			if id == "" || raw.Datasource == nil || strings.TrimSpace(raw.Datasource.ID) != owner.MetadataID {
				return protocolError(response, "fieldsConnection returned a field without its owner identity")
			}
			if _, exists := seenFields[id]; exists {
				return protocolError(response, "fieldsConnection repeated Metadata ID %q", id)
			}
			seenFields[id] = struct{}{}
			if len(seenFields) > total {
				return protocolError(response, "fieldsConnection returned more nodes than totalCount")
			}
			// An earlier page may have retained a later field by reference.
			if _, known := nodes[id]; !known && len(nodes) >= MaxLineageNodes {
				continue
			}
			field := Node{MetadataID: id, Kind: "field", Name: strings.TrimSpace(raw.Name)}
			if !addLineageFieldEvidence(field, Edge{FromMetadataID: owner.MetadataID, ToMetadataID: id, Relationship: "contains"}, nodes, restIdentities, edges, capture) {
				return nil
			}
			if len(edges) >= MaxLineageEdges {
				markLineageFieldBound(capture, len(nodes) >= MaxLineageNodes)
				return nil
			}
		}
		// Retain the evidence already returned for every field before a remote
		// continuation can fail and end this capture.
		var continuations []*lineageFieldPages
		var pageErr error
		for _, raw := range *fields.Nodes {
			field, retained := nodes[strings.TrimSpace(raw.ID)]
			if !retained {
				continue
			}
			pages, err := captureLineageFieldRelationships(request, response, raw, field, assetIDs, nodes, restIdentities, edges, capture)
			continuations = append(continuations, pages...)
			pageErr = errors.Join(pageErr, err)
		}
		if pageErr != nil {
			return pageErr
		}
		if len(nodes) >= MaxLineageNodes || len(edges) >= MaxLineageEdges {
			markLineageFieldBound(capture, len(nodes) >= MaxLineageNodes)
			return nil
		}
		for _, pages := range continuations {
			if err := c.walkNestedLineageFields(ctx, request, owner, response, pages, capture, nodes, edges, requests); err != nil {
				return err
			}
			if len(nodes) >= MaxLineageNodes || len(edges) >= MaxLineageEdges {
				markLineageFieldBound(capture, len(nodes) >= MaxLineageNodes)
				return nil
			}
		}
		if !*fields.PageInfo.HasNextPage {
			if len(seenFields) != total && len(warnings) == 0 {
				return protocolError(response, "fieldsConnection ended at %d of %d fields", len(seenFields), total)
			}
			return nil
		}
		cursor := strings.TrimSpace(fields.PageInfo.EndCursor)
		if cursor == "" {
			return protocolError(response, "fieldsConnection has another page without a cursor")
		}
		if _, exists := seenCursors[cursor]; exists {
			return protocolError(response, "fieldsConnection repeated cursor %q", cursor)
		}
		seenCursors[cursor] = struct{}{}
		variables["after"] = cursor
	}
	return fmt.Errorf("lineage fieldsConnection exceeds %d-page bound", maxLineageFieldPages)
}

func captureLineageFieldRelationships(request CaptureRequest, response tableau.Response, raw lineageNode, field Node, assetIDs map[string]struct{}, nodes map[string]Node, restIdentities map[string]string, edges map[string]Edge, capture *Capture) ([]*lineageFieldPages, error) {
	var pages []*lineageFieldPages
	var resultErr error
	retainPage := func(relation string, connection *lineageConnection, visit func(tableau.Response, lineageNode) error) {
		p := &lineageFieldPages{field: field, relation: relation, total: -1, seenNodes: make(map[string]struct{}), seenCursors: make(map[string]struct{}), visit: visit}
		if err := p.capturePage(response, connection, LineagePageSize, capture, nodes, edges); err != nil {
			resultErr = errors.Join(resultErr, &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: relation, Cause: err})
			return
		}
		if p.cursor != "" {
			pages = append(pages, p)
		}
	}
	if raw.RemoteField != nil {
		if err := addScopedFieldLink(response, *raw.RemoteField, field, "remote_field", assetIDs, nodes, restIdentities, edges, capture); err != nil {
			resultErr = err
		}
	}
	if raw.Typename == "CalculatedField" {
		retainPage("fieldsConnection", raw.FieldsConnection, func(page tableau.Response, referenced lineageNode) error {
			return addScopedFieldLink(page, referenced, field, "references", assetIDs, nodes, restIdentities, edges, capture)
		})
	}
	retainPage("upstreamColumnsConnection", raw.UpstreamColumnsConnection, func(page tableau.Response, column lineageNode) error {
		if column.Table == nil || strings.TrimSpace(column.ID) == "" {
			return protocolError(page, "upstream column omitted its Metadata or table identity")
		}
		tableID := strings.TrimSpace(column.Table.ID)
		if _, scoped := assetIDs[tableID]; !scoped {
			return nil
		}
		columnNode := Node{MetadataID: strings.TrimSpace(column.ID), Kind: "column", Name: strings.TrimSpace(column.Name)}
		if !addLineageFieldEvidence(columnNode, Edge{FromMetadataID: columnNode.MetadataID, ToMetadataID: field.MetadataID, Relationship: "upstream"}, nodes, restIdentities, edges, capture) {
			return nil
		}
		addLineageFieldEvidence(columnNode, Edge{FromMetadataID: tableID, ToMetadataID: columnNode.MetadataID, Relationship: "contains"}, nodes, restIdentities, edges, capture)
		return nil
	})
	return pages, resultErr
}

func addScopedFieldLink(response tableau.Response, raw lineageNode, target Node, relationship string, assetIDs map[string]struct{}, nodes map[string]Node, restIdentities map[string]string, edges map[string]Edge, capture *Capture) error {
	if strings.TrimSpace(raw.ID) == "" || raw.Datasource == nil || strings.TrimSpace(raw.Datasource.ID) == "" {
		return protocolError(response, "%s link omitted field or datasource Metadata identity", relationship)
	}
	ownerID := strings.TrimSpace(raw.Datasource.ID)
	if _, scoped := assetIDs[ownerID]; !scoped {
		return nil
	}
	source := Node{MetadataID: strings.TrimSpace(raw.ID), Kind: "field", Name: strings.TrimSpace(raw.Name)}
	if !addLineageFieldEvidence(source, Edge{FromMetadataID: ownerID, ToMetadataID: source.MetadataID, Relationship: "contains"}, nodes, restIdentities, edges, capture) {
		return nil
	}
	addLineageFieldEvidence(source, Edge{FromMetadataID: source.MetadataID, ToMetadataID: target.MetadataID, Relationship: relationship}, nodes, restIdentities, edges, capture)
	return nil
}

// lineageFieldPages retains validated inline evidence and its exact continuation state.
type lineageFieldPages struct {
	field       Node
	relation    string
	total       int
	cursor      string
	pageCount   int
	seenNodes   map[string]struct{}
	seenCursors map[string]struct{}
	visit       func(tableau.Response, lineageNode) error
}

func (p *lineageFieldPages) capturePage(response tableau.Response, connection *lineageConnection, pageSize int, capture *Capture, nodes map[string]Node, edges map[string]Edge) error {
	p.cursor = ""
	p.pageCount++
	if connection == nil || connection.TotalCount == nil || connection.Nodes == nil || connection.PageInfo == nil || connection.PageInfo.HasNextPage == nil {
		return protocolError(response, "%s omitted totalCount, pageInfo, or nodes", p.relation)
	}
	if *connection.TotalCount < 0 {
		return protocolError(response, "%s returned negative totalCount", p.relation)
	}
	if len(*connection.Nodes) > pageSize {
		return protocolError(response, "%s exceeded requested page size %d", p.relation, pageSize)
	}
	if *connection.PageInfo.HasNextPage && len(*connection.Nodes) == 0 {
		return protocolError(response, "%s made no progress on a continuing page", p.relation)
	}
	if p.total < 0 {
		p.total = *connection.TotalCount
	} else if p.total != *connection.TotalCount {
		return protocolError(response, "%s changed totalCount while paging", p.relation)
	}
	for _, raw := range *connection.Nodes {
		id := strings.TrimSpace(raw.ID)
		if id == "" {
			return protocolError(response, "%s returned a node without Metadata identity", p.relation)
		}
		if _, exists := p.seenNodes[id]; exists {
			return protocolError(response, "%s repeated Metadata ID %q", p.relation, id)
		}
		p.seenNodes[id] = struct{}{}
		if len(p.seenNodes) > p.total {
			return protocolError(response, "%s returned more nodes than totalCount", p.relation)
		}
		if err := p.visit(response, raw); err != nil {
			return err
		}
		if len(edges) >= MaxLineageEdges {
			markLineageFieldBound(capture, len(nodes) >= MaxLineageNodes)
			return nil
		}
	}
	if len(nodes) >= MaxLineageNodes {
		markLineageFieldBound(capture, true)
		return nil
	}
	if !*connection.PageInfo.HasNextPage {
		if len(p.seenNodes) != p.total {
			return protocolError(response, "%s ended at %d of %d nodes", p.relation, len(p.seenNodes), p.total)
		}
		return nil
	}
	cursor := strings.TrimSpace(connection.PageInfo.EndCursor)
	if cursor == "" {
		return protocolError(response, "%s has another page without an end cursor", p.relation)
	}
	if _, exists := p.seenCursors[cursor]; exists {
		return protocolError(response, "%s repeated cursor %q", p.relation, cursor)
	}
	p.seenCursors[cursor] = struct{}{}
	p.cursor = cursor
	return nil
}

func (c *Client) walkNestedLineageFields(ctx context.Context, request CaptureRequest, owner Node, response tableau.Response, pages *lineageFieldPages, capture *Capture, nodes map[string]Node, edges map[string]Edge, requests *int) (resultErr error) {
	field, relation := pages.field, pages.relation
	defer func() {
		if resultErr != nil {
			if _, wrapped := errors.AsType[*RelationError](resultErr); !wrapped {
				resultErr = &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: relation, Cause: resultErr}
			}
		}
	}()
	for pages.cursor != "" {
		if pages.pageCount >= maxLineageFieldPages {
			return fmt.Errorf("lineage %s exceeds %d-page bound", relation, maxLineageFieldPages)
		}
		remaining := MaxLineageEdges - len(edges)
		if remaining < 1 {
			markLineageFieldBound(capture, false)
			return nil
		}
		query, variables := lineageNestedQuery(owner, relation)
		variables["fieldID"] = field.MetadataID
		variables["after"] = pages.cursor
		pageSize := min(request.PageSize, remaining)
		variables["pageSize"] = pageSize
		var envelope lineageEnvelope
		var warnings []string
		var err error
		if *requests >= maxLineageFieldRequests {
			return fmt.Errorf("lineage field enrichment exceeds %d-request bound", maxLineageFieldRequests)
		}
		*requests++
		response, envelope, warnings, err = c.queryLineage(ctx, query, variables)
		capture.RequestIDs = append(capture.RequestIDs, response.TableauRequestID)
		capture.Warnings = append(capture.Warnings, warnings...)
		if len(warnings) > 0 {
			capture.Complete = false
		}
		if err != nil {
			capture.RequestIDs = append(capture.RequestIDs, tableau.RequestID(err))
			capture.Warnings = append(capture.Warnings, fmt.Sprintf("Lineage %s could not be captured; the graph is incomplete.", relation))
			return &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: relation, Cause: err}
		}
		root := envelope.Data.connection(ResourceKind(owner.Kind))
		var returned Node
		if owner.Kind == string(KindEmbeddedDatasource) {
			returned, err = exactMetadataLineageRoot(response, root, KindEmbeddedDatasource, owner.MetadataID)
		} else {
			returned, err = exactLineageRoot(response, root, KindPublishedDatasource, owner.RESTLUID)
		}
		if err != nil {
			return &RelationError{RootKind: request.Kind, RootRESTLUID: request.RESTLUID, Relation: relation, Cause: err}
		}
		if returned != owner {
			return protocolError(response, "field owner %q changed identity while paging %s", owner.MetadataID, relation)
		}
		parentFields := (*root.Nodes)[0].FieldsConnection
		if parentFields == nil || parentFields.TotalCount == nil || parentFields.Nodes == nil || parentFields.PageInfo == nil || parentFields.PageInfo.HasNextPage == nil || *parentFields.TotalCount != 1 || len(*parentFields.Nodes) != 1 || *parentFields.PageInfo.HasNextPage {
			return protocolError(response, "expected one field %q while paging %s", field.MetadataID, relation)
		}
		returnedField := (*parentFields.Nodes)[0]
		if strings.TrimSpace(returnedField.ID) != field.MetadataID || strings.TrimSpace(returnedField.Name) != field.Name || returnedField.Datasource == nil || strings.TrimSpace(returnedField.Datasource.ID) != owner.MetadataID {
			return protocolError(response, "field %q changed identity while paging %s", field.MetadataID, relation)
		}
		var connection *lineageConnection
		if relation == "fieldsConnection" {
			connection = returnedField.FieldsConnection
		} else {
			connection = returnedField.UpstreamColumnsConnection
		}
		if err := pages.capturePage(response, connection, pageSize, capture, nodes, edges); err != nil {
			return err
		}
	}
	return nil
}

func lineageNestedQuery(owner Node, relation string) (string, map[string]any) {
	rootField, rootSelector, rootVariable, rootIdentity := "publishedDatasourcesConnection", "luid: $rootLuid", "$rootLuid: String!", "id luid name"
	variables := map[string]any{"rootLuid": owner.RESTLUID}
	if owner.Kind == string(KindEmbeddedDatasource) {
		rootField, rootSelector, rootVariable, rootIdentity = "embeddedDatasourcesConnection", "idWithin: [$rootMetadataID]", "$rootMetadataID: ID!", "id name"
		variables = map[string]any{"rootMetadataID": owner.MetadataID}
	}
	nested := `upstreamColumnsConnection(first: $pageSize, after: $after, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) { totalCount pageInfo { hasNextPage endCursor } nodes { id name table { id } } }`
	if relation == "fieldsConnection" {
		nested = `... on CalculatedField { fieldsConnection(first: $pageSize, after: $after, orderBy: {field: ID, direction: ASC}, permissionMode: OBFUSCATE_RESULTS) { totalCount pageInfo { hasNextPage endCursor } nodes { id name datasource { id } } } }`
	}
	query := fmt.Sprintf(`query LineageNestedFields(%s, $fieldID: ID!, $after: String, $pageSize: Int!) {
  %s(first: 2, filter: {%s}, permissionMode: OBFUSCATE_RESULTS) {
    totalCount pageInfo { hasNextPage endCursor }
    nodes { %s fieldsConnection(first: 2, filter: {idWithin: [$fieldID]}, permissionMode: OBFUSCATE_RESULTS) {
      totalCount pageInfo { hasNextPage endCursor }
      nodes { id name datasource { id } %s }
    } }
  }
}`, rootVariable, rootField, rootSelector, rootIdentity, nested)
	return query, variables
}

func addLineageFieldEvidence(node Node, edge Edge, nodes map[string]Node, restIdentities map[string]string, edges map[string]Edge, capture *Capture) bool {
	if current, exists := nodes[node.MetadataID]; exists && current != node {
		capture.Complete = false
		capture.Warnings = append(capture.Warnings, "A field identity conflicted with another lineage node; field lineage is incomplete.")
		return false
	}
	if _, exists := nodes[node.MetadataID]; !exists && len(nodes) >= MaxLineageNodes {
		markLineageFieldBound(capture, true)
		return false
	}
	if edge.FromMetadataID == edge.ToMetadataID {
		capture.Complete = false
		capture.Warnings = append(capture.Warnings, "A self-referential field edge was omitted; field lineage is incomplete.")
		return false
	}
	if _, exists := edges[lineageEdgeKey(edge)]; !exists && len(edges) >= MaxLineageEdges {
		markLineageFieldBound(capture, false)
		return false
	}
	if err := addLineageNode(nodes, restIdentities, node); err != nil {
		capture.Complete = false
		capture.Warnings = append(capture.Warnings, "A field identity conflicted with another lineage node; field lineage is incomplete.")
		return false
	}
	edges[lineageEdgeKey(edge)] = edge
	return true
}

func markLineageFieldBound(capture *Capture, nodeBound bool) {
	capture.Complete = false
	if nodeBound {
		capture.Warnings = append(capture.Warnings, lineageNodeBoundWarning)
	} else {
		capture.Warnings = append(capture.Warnings, lineageEdgeBoundWarning)
	}
}
