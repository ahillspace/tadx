package metadata

//go:generate go run ./lineageschema

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/ahillspace/tadx/internal/value"
)

type lineageShape struct {
	permission bool
	lookup     string
	identity   string
	properties []int
}
type lineageProperty struct {
	field      string
	target     string
	permission bool
}
type typedRelation struct {
	lineageProperty
	semantic  string
	direction Direction
	reverse   bool
}

var lineageSelectorByType = func() map[string]string {
	m := map[string]string{}
	for _, item := range value.LineageTypeList() {
		if item.TableauType != "" {
			m[item.TableauType] = item.Name
		}
	}
	return m
}()

// Provider relationship names distinguish direct evidence from transitive lineage.
// An owner, site, or tag is an attachment; walking it into unrelated site content
// would turn shared ownership into a spurious dependency.
func relationshipFor(parent string, p lineageProperty) typedRelation {
	r := typedRelation{lineageProperty: p, direction: DirectionBoth}
	if parent == "TableauSite" || parent == "Tag" || parent == "TableauUser" {
		return r
	}
	switch {
	case strings.HasPrefix(p.field, "upstream"), strings.HasPrefix(p.field, "nextUpstream"):
		r.direction, r.reverse, r.semantic = DirectionUpstream, true, "upstream"
	case strings.HasPrefix(p.field, "downstream"), strings.HasPrefix(p.field, "nextDownstream"):
		r.direction, r.semantic = DirectionDownstream, "downstream"
	case p.field == "referencedByRemoteFieldsConnection":
		r.direction, r.semantic = DirectionDownstream, "remote_field"
	case strings.HasPrefix(p.field, "referencedBy"):
		r.direction, r.semantic = DirectionDownstream, "references"
	default:
		switch p.field {
		case "owner", "certifier", "contact", "author", "site":
			r.semantic = p.field
		case "labelsConnection", "dataQualityWarningsConnection", "dataQualityCertificationsConnection", "tagsConnection":
			r.semantic = map[string]string{"labelsConnection": "label", "dataQualityWarningsConnection": "quality_warning", "dataQualityCertificationsConnection": "certification", "tagsConnection": "tag"}[p.field]
		case "sheetsConnection":
			if parent == "Workbook" || parent == "Dashboard" {
				r.direction, r.semantic = DirectionDownstream, "contains"
			} else {
				r.direction, r.semantic = DirectionDownstream, "sheet_use"
			}
		case "embeddedDatasourcesConnection", "dashboardsConnection", "outputFieldsConnection", "outputStepsConnection":
			r.direction, r.semantic = DirectionDownstream, "contains"
		case "askDataExtensionsConnection":
			r.direction, r.semantic = DirectionDownstream, "contains"
			if parent == "Lens" {
				r.semantic = "references"
			}
		case "inputFieldsConnection":
			r.semantic = "contains"
		case "fieldsConnection", "parametersConnection", "columnsConnection", "tablesConnection":
			switch {
			case parent == "MetricDefinition" || parent == "CustomSQLTable" && p.field == "tablesConnection" || isConcreteField(parent):
				r.direction, r.reverse, r.semantic = DirectionUpstream, true, "references"
			case parent == "Workbook":
				r.direction, r.semantic = DirectionDownstream, "contains"
			default:
				r.semantic = "contains"
			}
		case "datasourceFiltersConnection":
			r.semantic = "contains"
		case "directSheetsConnection":
			r.direction, r.semantic = DirectionDownstream, "direct_sheet"
		case "workbook", "containedInDashboardsConnection":
			r.reverse, r.semantic = true, "contains"
		case "worksheetFieldsConnection":
			r.direction, r.semantic = DirectionUpstream, "contains"
		case "datasourceFieldsConnection":
			// Tableau includes inputs to referenced calculations in this collection.
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "sheet_use"
		case "sheetFieldInstancesConnection":
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "direct_sheet"
		case "sheet":
			r.direction, r.reverse, r.semantic = DirectionDownstream, true, "contains"
		case "datasource":
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "contains"
			if parent == "Lens" {
				r.semantic = "references"
			}
		case "table", "flow", "flowConnection", "flowOutputStep", "virtualConnection", "containingLens", "dashboard", "database":
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "contains"
		case "remoteField":
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "remote_field"
		case "remoteColumn", "field", "column", "datasourceField", "underlyingView", "lens", "parentFieldsConnection", "parentEmbeddedDatasourcesConnection", "parentPublishedDatasourcesConnection":
			r.direction, r.reverse, r.semantic = DirectionUpstream, true, "references"
		case "childFieldsConnection", "derivedLensFieldsConnection", "metricDefinitionsConnection", "lensesConnection":
			r.direction, r.semantic = DirectionDownstream, "references"
		}
	}
	return r
}

func isConcreteField(t string) bool { return slices.Contains(lineagePossibleTypes["Field"], t) }

func nodeKind(t string) string {
	if slices.Contains(lineagePossibleTypes["Database"], t) {
		return "database"
	}
	if slices.Contains(lineagePossibleTypes["Table"], t) {
		return "table"
	}
	if isConcreteField(t) {
		return "field"
	}
	var b strings.Builder
	rs := []rune(t)
	for i, ch := range rs {
		if i > 0 && unicode.IsUpper(ch) && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(ch))
	}
	return b.String()
}

func (r typedRelation) instance() bool {
	return r.field == "sheetFieldInstancesConnection" || r.field == "upstreamSheetFieldInstancesConnection"
}

type typeSet map[string]bool
type planStep struct {
	r       typedRelation
	targets typeSet
}
type planKey struct {
	parent string
	hops   int
}
type lineagePlan struct {
	direction Direction
	selected  typeSet
	steps     map[planKey][]planStep
}

func (p *lineagePlan) from(parent string, hops int) []planStep {
	if hops == 0 {
		return nil
	}
	key := planKey{parent, hops}
	if steps, ok := p.steps[key]; ok {
		return steps
	}
	var steps []planStep
	for _, index := range lineageShapes[parent].properties {
		r := relationshipFor(parent, lineageProperties[index])
		if r.semantic == "" || p.direction != DirectionBoth && r.direction != DirectionBoth && r.direction != p.direction {
			continue
		}
		wanted := typeSet{}
		if r.instance() && p.selected["sheet-field-instances"] {
			wanted["sheet-field-instances"] = true
		}
		for _, t := range lineagePossibleTypes[r.target] {
			if name := lineageSelectorByType[t]; p.selected[name] {
				wanted[name] = true
			}
			for _, child := range p.from(t, hops-1) {
				for k := range child.targets {
					wanted[k] = true
				}
			}
		}
		if len(wanted) > 0 {
			steps = append(steps, planStep{r, wanted})
		}
	}
	// Enumerate the root field inventory before wide downstream shortcuts can
	// exhaust a capture. Its completeness is independently useful for identity.
	slices.SortStableFunc(steps, func(a, b planStep) int {
		if a.r.field == "fieldsConnection" && b.r.field != "fieldsConnection" {
			return -1
		}
		if b.r.field == "fieldsConnection" && a.r.field != "fieldsConnection" {
			return 1
		}
		return strings.Compare(a.r.field, b.r.field)
	})
	p.steps[key] = steps
	return steps
}

// An interface may expose fewer identity fields than its concrete members.
// Selecting concrete fragments preserves actual type, optional LUID, and FQN.
func lineageProjection(target string) string {
	if target == "LinkedFlow" {
		return "asset { " + lineageShapes["Flow"].identity + " }"
	}
	if shape, ok := lineageShapes[target]; ok {
		return shape.identity
	}
	var out strings.Builder
	out.WriteString("__typename")
	for _, t := range lineagePossibleTypes[target] {
		fmt.Fprintf(&out, " ... on %s { %s }", t, lineageShapes[t].identity)
	}
	return out.String()
}

func typedLineageQuery(parent string, steps []planStep, continuation bool) string {
	vars := "$id: ID!"
	hasConn := slices.ContainsFunc(steps, func(s planStep) bool { return strings.HasSuffix(s.r.field, "Connection") })
	if hasConn {
		vars += ", $first: Int!"
		if continuation {
			vars += ", $after: String!"
		}
	}
	var out strings.Builder
	permission := ""
	if lineageShapes[parent].permission {
		permission = ", permissionMode: OBFUSCATE_RESULTS"
	}
	fmt.Fprintf(&out, "query LineageNeighbors(%s) { anchor: %s(first: 2, filter: {idWithin: [$id]}%s) { totalCount pageInfo { hasNextPage } nodes { %s ", vars, lineageShapes[parent].lookup, permission, lineageShapes[parent].identity)
	for _, s := range steps {
		r := s.r
		if strings.HasSuffix(r.field, "Connection") {
			fmt.Fprintf(&out, "%s(first: $first", r.field)
			if continuation {
				out.WriteString(", after: $after")
			}
			if r.permission {
				out.WriteString(", permissionMode: OBFUSCATE_RESULTS")
			}
			fmt.Fprintf(&out, ") { totalCount pageInfo { hasNextPage endCursor } nodes { %s } } ", lineageProjection(r.target))
		} else {
			fmt.Fprintf(&out, "%s { %s } ", r.field, lineageProjection(r.target))
		}
	}
	out.WriteString("} } }")
	return out.String()
}
