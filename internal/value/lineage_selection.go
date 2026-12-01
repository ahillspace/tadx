package value

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// LineageType is one selectable result type or named group.
type LineageType struct {
	Name        string   `json:"name"`
	TableauType string   `json:"tableau_type,omitempty"`
	Members     []string `json:"members,omitempty"`
}

var lineageTypes = []LineageType{
	{Name: "workbooks", TableauType: "Workbook"},
	{Name: "published-datasources", TableauType: "PublishedDatasource"},
	{Name: "embedded-datasources", TableauType: "EmbeddedDatasource"},
	{Name: "flows", TableauType: "Flow"},
	{Name: "views", TableauType: "Sheet"},
	{Name: "dashboards", TableauType: "Dashboard"},
	{Name: "pulse-definitions", TableauType: "MetricDefinition"},
	{Name: "virtual-connections", TableauType: "VirtualConnection"},
	{Name: "virtual-connection-tables", TableauType: "VirtualConnectionTable"},
	{Name: "database-tables", TableauType: "DatabaseTable"},
	{Name: "custom-sql-tables", TableauType: "CustomSQLTable"},
	{Name: "columns", TableauType: "Column"},
	{Name: "files", TableauType: "File"},
	{Name: "cloud-files", TableauType: "CloudFile"},
	{Name: "database-servers", TableauType: "DatabaseServer"},
	{Name: "data-clouds", TableauType: "DataCloud"},
	{Name: "web-data-connectors", TableauType: "WebDataConnector"},
	{Name: "calculations", TableauType: "CalculatedField"},
	{Name: "column-fields", TableauType: "ColumnField"},
	{Name: "datasource-fields", TableauType: "DatasourceField"},
	{Name: "bin-fields", TableauType: "BinField"},
	{Name: "combined-fields", TableauType: "CombinedField"},
	{Name: "combined-set-fields", TableauType: "CombinedSetField"},
	{Name: "group-fields", TableauType: "GroupField"},
	{Name: "hierarchy-fields", TableauType: "HierarchyField"},
	{Name: "set-fields", TableauType: "SetField"},
	{Name: "sheet-field-instances"},
	{Name: "filters", TableauType: "DatasourceFilter"},
	{Name: "parameters", TableauType: "Parameter"},
	{Name: "flow-column-input-fields", TableauType: "FlowColumnInputField"},
	{Name: "flow-field-input-fields", TableauType: "FlowFieldInputField"},
	{Name: "flow-column-output-fields", TableauType: "FlowColumnOutputField"},
	{Name: "flow-field-output-fields", TableauType: "FlowFieldOutputField"},
	{Name: "flow-output-steps", TableauType: "FlowOutputStep"},
	{Name: "users", TableauType: "TableauUser"},
	{Name: "sites", TableauType: "TableauSite"},
	{Name: "tags", TableauType: "Tag"},
	{Name: "quality-warnings", TableauType: "DataQualityWarning"},
	{Name: "certifications", TableauType: "DataQualityCertification"},
	{Name: "generic-labels", TableauType: "GenericLabel"},
	{Name: "lenses", TableauType: "Lens"},
	{Name: "lens-fields", TableauType: "LensField"},
	{Name: "ask-data-extensions", TableauType: "AskDataExtension"},
	{Name: "legacy-metrics", TableauType: "Metric"},
	{Name: "artifacts", Members: []string{"flows", "published-datasources", "workbooks"}},
	{Name: "fields", Members: []string{"bin-fields", "calculations", "column-fields", "combined-fields", "combined-set-fields", "datasource-fields", "group-fields", "hierarchy-fields", "set-fields"}},
	{Name: "databases", Members: []string{"cloud-files", "data-clouds", "database-servers", "files", "web-data-connectors"}},
	{Name: "tables", Members: []string{"custom-sql-tables", "database-tables", "virtual-connection-tables"}},
	{Name: "labels", Members: []string{"certifications", "generic-labels", "quality-warnings"}},
	{Name: "flow-input-fields", Members: []string{"flow-column-input-fields", "flow-field-input-fields"}},
	{Name: "flow-output-fields", Members: []string{"flow-column-output-fields", "flow-field-output-fields"}},
}

// LineageSelection stores the effective concrete selectors in lexical order.
type LineageSelection struct {
	Types []string `json:"types"`
	// InstanceTypes limits relationship-qualified sheet instances after concrete field exclusions.
	InstanceTypes []string `json:"instance_types,omitempty"`
}

// LineageTypeCoverage reports visible unique matches, even when a read was partial.
type LineageTypeCoverage struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

func LineageTypeList() []LineageType {
	out := slices.Clone(lineageTypes)
	all := LineageType{Name: "all"}
	for i := range out {
		if len(out[i].Members) == 0 {
			all.Members = append(all.Members, out[i].Name)
		}
		out[i].Members = slices.Clone(out[i].Members)
	}
	slices.Sort(all.Members)
	out = append(out, all)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func SelectLineageTypes(include, exclude []string, fields bool) (LineageSelection, error) {
	members := map[string][]string{}
	for _, t := range LineageTypeList() {
		members[t.Name] = t.Members
	}
	if len(include) == 0 {
		include = []string{"all"}
	}
	if fields {
		include = append(slices.Clone(include), "fields", "columns")
	}
	set := map[string]bool{}
	apply := func(names []string, on bool) error {
		for _, raw := range names {
			name := strings.TrimSpace(raw)
			group, ok := members[name]
			if !ok {
				return fmt.Errorf("unknown lineage result type %q (see --list-types)", raw)
			}
			if len(group) == 0 {
				set[name] = on
				continue
			}
			for _, n := range group {
				set[n] = on
			}
		}
		return nil
	}
	if err := apply(include, true); err != nil {
		return LineageSelection{}, err
	}
	if err := apply(exclude, false); err != nil {
		return LineageSelection{}, err
	}
	out := LineageSelection{Types: []string{}}
	if set["sheet-field-instances"] {
		for _, fieldType := range members["fields"] {
			on, specified := set[fieldType]
			if !specified || on {
				out.InstanceTypes = append(out.InstanceTypes, fieldType)
			}
		}
		switch len(out.InstanceTypes) {
		case 0:
			delete(set, "sheet-field-instances")
		case len(members["fields"]):
			out.InstanceTypes = nil
		default:
			slices.Sort(out.InstanceTypes)
		}
	}
	for k, on := range set {
		if on {
			out.Types = append(out.Types, k)
		}
	}
	slices.Sort(out.Types)
	return out, nil
}
func (s LineageSelection) IsAll() bool {
	all, _ := SelectLineageTypes(nil, nil, false)
	return len(s.InstanceTypes) == 0 && slices.Equal(s.Types, all.Types)
}
