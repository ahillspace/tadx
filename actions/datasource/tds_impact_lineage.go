package datasource

import (
	"maps"
	"slices"

	"github.com/ahillspace/tadx/internal/value"
)

// TraceFieldUse consumes the shared normalized graph. A source connection can
// establish workbook membership in the review list, never field use on its own.
func (out *Impact) TraceFieldUse(root string, inventoryComplete bool, nodes []value.LineageNode, edges []value.LineageEdge) {
	byID := make(map[string]value.LineageNode, len(nodes))
	for _, n := range nodes {
		byID[n.MetadataID] = n
	}
	if n := byID[root]; root == "" || n.Kind != "published_datasource" || n.RESTLUID == "" || n.RESTLUID != out.DatasourceLUID {
		out.Complete = false
		out.Warnings = append(out.Warnings, "Catalog did not establish the original published datasource identity.")
		return
	}
	out.SourceName = byID[root].Name
	var inventory []value.FieldDescription
	inventoried := map[string]bool{}
	connected := map[string]bool{}
	adj := map[string][]impactArc{}
	for _, edge := range edges {
		from, to := byID[edge.FromMetadataID], byID[edge.ToMetadataID]
		if from.MetadataID == "" || to.MetadataID == "" {
			continue
		}
		if from.MetadataID == root {
			switch {
			case edge.Relationship == "contains" && to.Kind == "field" && !inventoried[to.MetadataID]:
				inventoried[to.MetadataID] = true
				inventory = append(inventory, value.FieldDescription{MetadataID: to.MetadataID, FullyQualifiedName: to.FullyQualifiedName})
				if to.FullyQualifiedName == "" {
					inventoryComplete = false
				}
			case edge.Relationship == "downstream" && to.Kind == "workbook":
				connected[to.MetadataID] = true
			}
		}
		if impactForwardUse(from, to, edge.Relationship) {
			adj[from.MetadataID] = append(adj[from.MetadataID], impactArc{to.MetadataID, edge})
		} else if edge.Relationship == "contains" && impactOwner(from, to) {
			adj[to.MetadataID] = append(adj[to.MetadataID], impactArc{from.MetadataID, edge})
		}
	}
	fields := make([]value.SchemaField, len(out.FieldUse))
	for i, f := range out.FieldUse {
		fields[i].ID = f.Field
	}
	matches := value.EnrichSchemaFields(fields, inventory)
	allUsed := map[string]bool{}
	remainingPaths := ImpactDisplayMax
	graphComplete := out.LineageStatus == "observed"
	for i, match := range matches {
		field := &out.FieldUse[i]
		field.UseStatus = "unknown"
		field.Match = match.MetadataMatch
		if !inventoryComplete && field.Match != "ambiguous" {
			field.Match = "unknown"
		}
		if field.Match != "exact" {
			out.LineageStatus = "partial"
			out.Complete = false
			continue
		}
		field.MetadataID = match.Metadata.MetadataID
		parents := impactPaths(field.MetadataID, adj)
		for _, id := range slices.Sorted(maps.Keys(parents)) {
			node := byID[id]
			if id == field.MetadataID || impactAssetKind(node) == "" {
				continue
			}
			allUsed[id] = true
			field.UseCount++
			if remainingPaths > 0 && i < ImpactDisplayMax {
				field.Uses = append(field.Uses, ImpactUse{Asset: node, Path: impactPath(parents, field.MetadataID, id)})
				remainingPaths--
			}
		}
		switch {
		case !graphComplete:
			field.UseStatus = "partial"
		case field.UseCount == 0:
			field.UseStatus = "no_visible_use_within_scope"
		default:
			field.UseStatus = "observed"
		}
	}
	for id := range allUsed {
		switch impactAssetKind(byID[id]) {
		case "workbook":
			out.Confirmed.Workbooks++
		case "sheet":
			out.Confirmed.Sheets++
		case "dashboard":
			out.Confirmed.Dashboards++
		case "calculation":
			out.Confirmed.Calculations++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(connected)) {
		if !allUsed[id] {
			out.ConnectedOnly = append(out.ConnectedOnly, byID[id])
		}
	}
}

func impactForwardUse(from, to value.LineageNode, relation string) bool {
	if from.Kind != "field" {
		return false
	}
	switch relation {
	case "references":
		return to.TableauType == "CalculatedField"
	case "remote_field":
		return to.Kind == "field"
	case "direct_sheet", "sheet_use":
		return to.Kind == "sheet"
	case "downstream":
		return impactAssetKind(to) != ""
	}
	return false
}

func impactOwner(owner, member value.LineageNode) bool {
	switch owner.Kind {
	case "workbook":
		return member.Kind == "sheet" || member.Kind == "dashboard" || member.Kind == "embedded_datasource" || member.TableauType == "CalculatedField"
	case "dashboard":
		return member.Kind == "sheet"
	case "embedded_datasource":
		return member.TableauType == "CalculatedField"
	}
	return false
}

func impactAssetKind(n value.LineageNode) string {
	switch n.Kind {
	case "workbook", "sheet", "dashboard":
		return n.Kind
	case "field":
		if n.TableauType == "CalculatedField" {
			return "calculation"
		}
	}
	return ""
}

type impactArc struct {
	node string
	edge value.LineageEdge
}

// Prefer an explicit field→calculation→sheet route to a shorter provider
// summary. Both are evidence. Only the explicit path identifies intermediates.
func impactPaths(start string, adj map[string][]impactArc) map[string]impactArc {
	parents := map[string]impactArc{start: {}}
	queue := []string{start}
	var summaries []impactArc
	for len(queue) > 0 || len(summaries) > 0 {
		if len(queue) == 0 {
			for _, candidate := range summaries {
				if _, seen := parents[candidate.edge.ToMetadataID]; !seen {
					parents[candidate.edge.ToMetadataID] = candidate
					queue = append(queue, candidate.edge.ToMetadataID)
				}
			}
			summaries = nil
			if len(queue) == 0 {
				break
			}
		}
		from := queue[0]
		queue = queue[1:]
		for _, next := range adj[from] {
			if _, seen := parents[next.node]; seen {
				continue
			}
			back := impactArc{from, next.edge}
			if next.edge.Relationship == "downstream" || next.edge.Relationship == "sheet_use" {
				summaries = append(summaries, back)
				continue
			}
			parents[next.node] = back
			queue = append(queue, next.node)
		}
	}
	return parents
}

func impactPath(parents map[string]impactArc, root, id string) []value.LineageEdge {
	var path []value.LineageEdge
	for id != root {
		p := parents[id]
		path = append(path, p.edge)
		id = p.node
	}
	slices.Reverse(path)
	return path
}
