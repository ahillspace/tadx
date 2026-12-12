package fieldcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	sharedvalue "github.com/ahillspace/tadx/internal/value"

	"github.com/ahillspace/tadx/internal/tableau"
)

const datasourceFieldsQuery = `query GetDatasourceFields($luid: String!, $first: Int!, $after: String) {
  publishedDatasources(filter: { luid: $luid }) {
    luid
    name
    fieldsConnection(first: $first, after: $after) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes {
        __typename
        id
        name
        fullyQualifiedName
        description
        isHidden
        ... on ColumnField { role dataType aggregation }
        ... on CalculatedField { role dataType aggregation formula }
      }
    }
  }
}`

type graphQLNode struct {
	Type               string  `json:"__typename"`
	ID                 string  `json:"id"`
	Name               string  `json:"name"`
	FullyQualifiedName string  `json:"fullyQualifiedName"`
	Description        *string `json:"description"`
	Role               string  `json:"role"`
	DataType           string  `json:"dataType"`
	Aggregation        *string `json:"aggregation"`
	Formula            *string `json:"formula"`
	Hidden             bool    `json:"isHidden"`
}

type fieldsGraphQLEnvelope struct {
	Data struct {
		PublishedDatasources []struct {
			LUID             string `json:"luid"`
			Name             string `json:"name"`
			FieldsConnection *struct {
				TotalCount *int `json:"totalCount"`
				PageInfo   struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []graphQLNode `json:"nodes"`
			} `json:"fieldsConnection"`
		} `json:"publishedDatasources"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"errors"`
}

func (c *Client) readMetadataGraphQL(ctx context.Context, luid, datasourceName string) (Schema, error) {
	const pageSize = 1000
	after := any(nil)
	seenCursors := make(map[string]struct{})
	seenIDs := make(map[string]graphQLNode)
	nodes := make([]graphQLNode, 0)
	total := -1
	requestID := ""
	for page := 0; page < 1000; page++ {
		body, _ := json.Marshal(map[string]any{"query": datasourceFieldsQuery, "variables": map[string]any{"luid": luid, "first": pageSize, "after": after}})
		response, err := c.post(ctx, "/api/metadata/graphql", "datasource.schema.metadata", body)
		if err != nil {
			return Schema{}, err
		}
		requestID = response.TableauRequestID
		var envelope fieldsGraphQLEnvelope
		if err := json.Unmarshal(response.Body, &envelope); err != nil {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("decode Metadata API response: %w", err), true)
		}
		if len(envelope.Errors) > 0 {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned %d GraphQL errors: %s", len(envelope.Errors), strings.TrimSpace(envelope.Errors[0].Message)), false)
		}
		if len(envelope.Data.PublishedDatasources) != 1 {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("expected one published datasource for LUID %q, received %d", luid, len(envelope.Data.PublishedDatasources)), true)
		}
		datasource := envelope.Data.PublishedDatasources[0]
		if datasource.LUID != luid {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned datasource LUID %q, expected %q", datasource.LUID, luid), true)
		}
		if strings.TrimSpace(datasource.Name) != "" {
			datasourceName = datasource.Name
		}
		connection := datasource.FieldsConnection
		if connection == nil {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API omitted the field connection"), true)
		}
		if connection.TotalCount == nil {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API omitted the field total"), true)
		}
		reportedTotal := *connection.TotalCount
		if reportedTotal < 0 {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned negative field total %d", reportedTotal), true)
		}
		if total < 0 {
			total = reportedTotal
		} else if total != reportedTotal {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API field total changed from %d to %d", total, reportedTotal), true)
		}
		for _, node := range connection.Nodes {
			identity := strings.TrimSpace(node.ID)
			if identity == "" {
				return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned a field without an ID"), true)
			}
			if previous, exists := seenIDs[identity]; exists {
				current, _ := json.Marshal(node)
				prior, _ := json.Marshal(previous)
				if string(current) != string(prior) {
					return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned conflicting field ID %q", identity), true)
				}
				continue
			}
			seenIDs[identity] = node
			nodes = append(nodes, node)
		}
		if len(nodes) > total {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned more fields than its total"), true)
		}
		if !connection.PageInfo.HasNextPage {
			if len(nodes) != total {
				return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API pagination ended at %d of %d fields", len(nodes), total), true)
			}
			fields, dependencies := classifyGraphQLFields(nodes)
			result := normalizeSchema(luid, datasourceName, map[string]string{}, fields, "metadata_graphql")
			result.DependencyFields = normalizeSchema(luid, datasourceName, map[string]string{}, dependencies, "metadata_graphql").Fields
			if len(result.Fields)+len(result.DependencyFields) != total {
				return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API returned fields without usable names"), true)
			}
			result.RequestID = requestID
			return result, nil
		}
		cursor := strings.TrimSpace(connection.PageInfo.EndCursor)
		if cursor == "" {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API field page omitted its continuation cursor"), true)
		}
		if _, exists := seenCursors[cursor]; exists {
			return Schema{}, tableau.NewProtocolError("datasource.schema.metadata", response, fmt.Errorf("Metadata API repeated field cursor %q", cursor), true)
		}
		seenCursors[cursor] = struct{}{}
		after = cursor
	}
	return Schema{}, fmt.Errorf("Metadata API field pagination exceeded 1000 pages")
}

var (
	tableCalcPattern = regexp.MustCompile(`(?i)\b(?:FIRST|INDEX|LAST|LOOKUP|MODEL_EXTENSION_BOOL|MODEL_EXTENSION_INT|MODEL_EXTENSION_REAL|MODEL_EXTENSION_STR|MODEL_PERCENTILE|MODEL_QUANTILE|PREVIOUS_VALUE|RANK|RANK_DENSE|RANK_MODIFIED|RANK_PERCENTILE|RANK_UNIQUE|RUNNING_AVG|RUNNING_COUNT|RUNNING_MAX|RUNNING_MIN|RUNNING_SUM|SCRIPT_BOOL|SCRIPT_INT|SCRIPT_REAL|SCRIPT_STR|SIZE|TOTAL|WINDOW_AVG|WINDOW_CORR|WINDOW_COUNT|WINDOW_COVAR|WINDOW_COVARP|WINDOW_MAX|WINDOW_MEDIAN|WINDOW_MIN|WINDOW_PERCENTILE|WINDOW_STDEV|WINDOW_STDEVP|WINDOW_SUM|WINDOW_VAR|WINDOW_VARP)\s*\(`)
	aggTokenPattern  = regexp.MustCompile(`(?i)\b(?:SUM|AVG|MIN|MAX|COUNT|COUNTD|MEDIAN|PERCENTILE|CORR|COVAR|COVARP|ATTR|STDEV|STDEVP|VAR|VARP|RAWSQLAGG_(?:BOOL|DATE|DATETIME|INT|REAL|STR))\s*\(|[(){},]`)
	calcIDPattern    = regexp.MustCompile(`(?i)^\[(Calculation_\d+)\]$`)
	singleFQNPattern = regexp.MustCompile(`^\[([^\]]+)\]$`)
)

type formulaReference struct {
	name  string
	inLOD bool
}

type analyzedField struct {
	node          graphQLNode
	name          string
	references    []formulaReference
	exclusion     string
	requiresUser  bool
	directUserAgg bool
}

func classifyGraphQLFields(nodes []graphQLNode) (fields, dependencies []rawField) {
	for _, field := range classifyFields(nodes, nil) {
		if field.Hidden {
			// Hiding controls published selection. It does not change the semantic
			// facts used by another visible field's dependencies.
			field.Hidden = false
			dependencies = append(dependencies, field)
		} else {
			fields = append(fields, field)
		}
	}
	return fields, dependencies
}

func classifyFields(nodes []graphQLNode, sourceFields map[string]Field) []rawField {
	analysis := make([]*analyzedField, 0, len(nodes))
	byName := make(map[string][]*analyzedField)
	for _, node := range nodes {
		name := canonicalFieldID(node)
		prepared, references := prepareFormula(value(node.Formula))
		aggregation := strings.ToUpper(strings.TrimSpace(value(node.Aggregation)))
		entry := &analyzedField{node: node, name: name, references: references, directUserAgg: aggregation == "AGG" || aggregation == "USER" || hasUserAggregation(prepared)}
		fqn := strings.ToLower(strings.TrimSpace(node.FullyQualifiedName))
		switch {
		case strings.Contains(fqn, "__tableau_internal_object_id__") || strings.EqualFold(node.DataType, "TABLE") || strings.Contains(fqn, "[__"):
			entry.exclusion = "internal"
		case tableCalcPattern.MatchString(prepared):
			entry.exclusion = "table_calc"
		case hasBlendedReference(prepared):
			entry.exclusion = "blend_ref"
		}
		if source, confirmed := sourceFields[node.ID]; confirmed {
			// Source formulas were classified in their published caption namespace.
			// Only local calculations resolve dependencies against local captions.
			entry.references = nil
			entry.exclusion = source.ExclusionReason
			entry.directUserAgg = source.RequiresUserAggregation
		}
		analysis = append(analysis, entry)
		if strings.TrimSpace(node.Name) != "" {
			byName[node.Name] = append(byName[node.Name], entry)
		}
		if name != "" && name != node.Name {
			byName[name] = append(byName[name], entry)
		}
	}
	for pass := 0; pass <= len(analysis); pass++ {
		changed := false
		for _, entry := range analysis {
			if entry.exclusion != "" || value(entry.node.Formula) == "" {
				continue
			}
			for _, reference := range entry.references {
				for _, dependency := range byName[reference.name] {
					if dependency.exclusion != "" {
						entry.exclusion = dependency.exclusion
						changed = true
						break
					}
				}
				if entry.exclusion != "" {
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	for _, entry := range analysis {
		entry.requiresUser = entry.exclusion == "" && entry.directUserAgg
	}
	for pass := 0; pass <= len(analysis); pass++ {
		changed := false
		for _, entry := range analysis {
			if entry.exclusion != "" || entry.requiresUser || value(entry.node.Formula) == "" {
				continue
			}
			for _, reference := range entry.references {
				// Level-of-detail expressions contain aggregation, but still inherit exclusions.
				if reference.inLOD {
					continue
				}
				for _, dependency := range byName[reference.name] {
					if dependency.exclusion == "" && dependency.requiresUser {
						entry.requiresUser = true
						changed = true
						break
					}
				}
				if entry.requiresUser {
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	fields := make([]rawField, 0, len(analysis))
	for _, entry := range analysis {
		fields = append(fields, rawField{Name: entry.name, Caption: entry.node.Name, DataType: entry.node.DataType, PhysicalType: entry.node.DataType, ColumnClass: map[bool]string{true: "CALCULATION", false: "COLUMN"}[value(entry.node.Formula) != ""], DefaultAggregation: value(entry.node.Aggregation), Formula: value(entry.node.Formula), Role: entry.node.Role, Hidden: entry.node.Hidden, ExclusionHint: entry.exclusion, RequiresUserAggregation: entry.requiresUser, Provenance: "metadata_graphql"})
	}
	return fields
}

// NormalizeMetadataFields classifies local workbook calculations and reuses confirmed
// published semantics through exact remote Metadata IDs, retaining local observations.
func NormalizeMetadataFields(fields []sharedvalue.FieldDescription, remoteFields map[string]Field) []Field {
	nodes := make([]graphQLNode, len(fields))
	byID := make(map[string][]int, len(fields))
	confirmedSources := make(map[string]Field)
	for i, f := range fields {
		nodes[i] = graphQLNode{Type: f.Type, ID: f.MetadataID, Name: f.Name, FullyQualifiedName: f.FullyQualifiedName, Role: f.Role, DataType: f.DataType, Aggregation: new(f.Aggregation), Formula: new(f.Formula), Description: f.Description, Hidden: f.Hidden != nil && *f.Hidden}
		if f.RemoteField != nil {
			if source, confirmed := remoteFields[f.RemoteField.MetadataID]; confirmed {
				confirmedSources[f.MetadataID] = source
				if nodes[i].Role == "" {
					nodes[i].Role = source.Role
				}
				if nodes[i].DataType == "" {
					nodes[i].DataType = source.DataType
				}
				if f.Aggregation == "" {
					nodes[i].Aggregation = new(source.DefaultAggregation)
				}
				if f.Formula == "" {
					nodes[i].Formula = new(source.Formula)
				}
			}
		}
		byID[canonicalFieldID(nodes[i])] = append(byID[canonicalFieldID(nodes[i])], i)
	}
	result := normalizeSchema("", "", map[string]string{}, classifyFields(nodes, confirmedSources), "metadata_graphql").Fields
	for i := range result {
		matches := byID[result[i].ID]
		if len(matches) == 1 {
			observed := fields[matches[0]]
			result[i].Metadata = new(observed)
			result[i].MetadataMatch = "exact"
			source, sourced := confirmedSources[observed.MetadataID]
			if sourced {
				result[i].Table, result[i].LogicalTableID = source.Table, source.LogicalTableID
			}
			if strings.TrimSpace(observed.Role) == "" && !sourced && !result[i].Excluded {
				result[i].Role = ""
			}
			if strings.TrimSpace(observed.DataType) == "" && !sourced {
				result[i].DataType = ""
			}
		} else {
			result[i].MetadataMatch = "ambiguous"
			if !result[i].Excluded {
				result[i].Role = ""
			}
			result[i].DataType = ""
		}
	}
	return result
}

func canonicalFieldID(node graphQLNode) string {
	fqn := strings.TrimSpace(node.FullyQualifiedName)
	if strings.EqualFold(node.Type, "CalculatedField") {
		if match := calcIDPattern.FindStringSubmatch(fqn); len(match) == 2 {
			return match[1]
		}
	}
	if match := singleFQNPattern.FindStringSubmatch(fqn); len(match) == 2 {
		return match[1]
	}
	if fqn != "" && !strings.Contains(fqn, "][") {
		return fqn
	}
	return strings.TrimSpace(node.Name)
}

func prepareFormula(value string) (string, []formulaReference) {
	var references []formulaReference
	lodDepth := 0
	var builder strings.Builder
	for index := 0; index < len(value); {
		if value[index] == '[' {
			// Keep the brackets for blend detection, but treat the caption as data.
			end := strings.IndexByte(value[index:], ']')
			if end < 0 {
				builder.WriteString(value[index:])
				break
			}
			if end > 1 {
				references = append(references, formulaReference{name: value[index+1 : index+end], inLOD: lodDepth > 0})
			}
			builder.WriteString("[]")
			index += end + 1
			continue
		}
		if index+1 < len(value) && value[index:index+2] == "//" {
			for index < len(value) && value[index] != '\n' {
				index++
			}
			continue
		}
		if index+1 < len(value) && value[index:index+2] == "/*" {
			index += 2
			for index+1 < len(value) && value[index:index+2] != "*/" {
				index++
			}
			index = min(index+2, len(value))
			continue
		}
		if value[index] == '\'' || value[index] == '"' {
			quote := value[index]
			builder.WriteByte(' ')
			index++
			for index < len(value) {
				if value[index] == '\\' && index+1 < len(value) {
					builder.WriteString("  ")
					index += 2
					continue
				}
				builder.WriteByte(' ')
				if value[index] == quote {
					index++
					break
				}
				index++
			}
			continue
		}
		switch value[index] {
		case '{':
			lodDepth++
		case '}':
			lodDepth = max(0, lodDepth-1)
		}
		builder.WriteByte(value[index])
		index++
	}
	return builder.String(), references
}

func hasUserAggregation(prepared string) bool {
	// MIN and MAX aggregate only with one argument. Track each opening
	// parenthesis so commas in nested calls affect only their own arguments.
	var singleArgMinMax []bool
	lodDepth := 0
	for _, token := range aggTokenPattern.FindAllString(prepared, -1) {
		switch token {
		case "{":
			lodDepth++
			continue
		case "}":
			if lodDepth > 0 {
				lodDepth--
			}
			continue
		}
		if lodDepth > 0 {
			continue
		}
		switch token {
		case "(":
			singleArgMinMax = append(singleArgMinMax, false)
		case ",":
			if n := len(singleArgMinMax); n > 0 {
				singleArgMinMax[n-1] = false
			}
		case ")":
			if n := len(singleArgMinMax); n > 0 {
				if singleArgMinMax[n-1] {
					return true
				}
				singleArgMinMax = singleArgMinMax[:n-1]
			}
		default:
			name := strings.TrimSpace(strings.TrimSuffix(token, "("))
			if !strings.EqualFold(name, "MIN") && !strings.EqualFold(name, "MAX") {
				return true
			}
			singleArgMinMax = append(singleArgMinMax, true)
		}
	}
	return false
}

func hasBlendedReference(value string) bool {
	return strings.Contains(value, "].[") || strings.Contains(value, "] . [")
}
