package pull

import (
	"fmt"
	"strings"

	"github.com/ahillspace/tadx/internal/value"
)

// NormalizeInput checks local lineage selectors and bounds before setup.
func NormalizeInput(input Input) (Input, error) {
	input.Kind = strings.TrimSpace(input.Kind)
	if input.Kind == "datasource" {
		input.Kind = "published_datasource"
	}
	input.Direction = strings.TrimSpace(input.Direction)
	if (input.Kind != "" || input.Selector.LUID == "") && input.Kind != "workbook" && input.Kind != "published_datasource" && input.Kind != "flow" {
		return Input{}, usageCause("kind", "unsupported lineage root kind", fmt.Errorf("unsupported lineage root kind %q", input.Kind))
	}
	if input.Fields && input.Kind == "flow" {
		return Input{}, usage("fields", "field lineage is supported only for workbook and datasource roots")
	}
	if input.Selector.LUID == "" && strings.TrimSpace(input.Selector.Name) == "" {
		return Input{}, usage("selector", "lineage pull requires a REST LUID or exact name selector")
	}
	if input.Direction == "" {
		input.Direction = "both"
	}
	if input.Direction != "upstream" && input.Direction != "downstream" && input.Direction != "both" {
		return Input{}, usageCause("direction", "unsupported lineage direction", fmt.Errorf("unsupported lineage direction %q", input.Direction))
	}
	if input.Depth == 0 {
		input.Depth = 1
	}
	if input.Depth < 1 || input.Depth > 3 {
		return Input{}, usage("depth", "lineage depth must be between 1 and 3")
	}
	selection, err := value.SelectLineageTypes(input.Types, input.ExcludeTypes, input.Fields)
	if err != nil {
		return Input{}, usageCause("type", "invalid lineage type selection", err)
	}
	input.Selection = &selection
	return input, nil
}

// TypeList exposes the same local vocabulary used to validate pulls.
func TypeList() TypeListResult { return TypeListResult{Types: value.LineageTypeList()} }

type TypeListResult struct {
	Types []value.LineageType `json:"types"`
}
