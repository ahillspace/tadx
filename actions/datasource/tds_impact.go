package datasource

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/ahillspace/tadx/internal/value"
)

// Impact models replacing the original using independent current observations.
// Source and copy reads do not form a transactional snapshot.
type Impact struct {
	EditTarget
	DisplayLimit      int                         `json:"-"`
	Model             string                      `json:"model"`
	Environment       string                      `json:"environment"`
	SourceName        string                      `json:"source_name,omitempty"`
	SourceObservedAt  string                      `json:"source_observed_at,omitempty"`
	CopyObservedAt    string                      `json:"copy_observed_at,omitempty"`
	LineageObservedAt string                      `json:"lineage_observed_at,omitempty"`
	Complete          bool                        `json:"complete"`
	LineageScope      string                      `json:"lineage_scope"`
	LineageStatus     string                      `json:"lineage_status"`
	Differences       []ImpactDifference          `json:"differences"`
	Unknown           []ImpactDifference          `json:"unknown_properties,omitempty"`
	FieldUse          []ImpactFieldUse            `json:"field_use,omitempty"`
	ConnectedOnly     []value.LineageNode         `json:"connected_only_workbooks,omitempty"`
	Confirmed         ImpactCounts                `json:"confirmed_field_use"`
	Warnings          []string                    `json:"warnings,omitempty"`
	Unchecked         []string                    `json:"unchecked"`
	LineageCoverage   []value.LineageTypeCoverage `json:"lineage_coverage,omitempty"`
	LineageFailure    *value.LineageFailure       `json:"lineage_failure,omitempty"`
	RequestIDs        []string                    `json:"tableau_request_ids,omitempty"`
}

type ImpactDifference struct {
	EditSelector
	Category string     `json:"category"`
	Before   *EditState `json:"published,omitempty"`
	After    *EditState `json:"work_copy,omitempty"`
}

type ImpactCounts struct {
	Workbooks    int `json:"workbooks"`
	Sheets       int `json:"sheets"`
	Dashboards   int `json:"dashboards"`
	Calculations int `json:"calculations"`
}

type ImpactFieldUse struct {
	Field      string      `json:"field"`
	Match      string      `json:"catalog_match"`
	UseStatus  string      `json:"use_status"`
	MetadataID string      `json:"metadata_id,omitempty"`
	UseCount   int         `json:"confirmed_uses"`
	Uses       []ImpactUse `json:"uses,omitempty"`
}

type ImpactUse struct {
	Asset value.LineageNode `json:"asset"`
	// The path is ordered from the changed field. Containment edges retain
	// Tableau's owner-to-member direction, even when followed in reverse.
	Path []value.LineageEdge `json:"path,omitempty"`
}

func CompareImpact(ctx context.Context, reader TDSReader, target EditTarget, env string) (Impact, error) {
	source, sourceErr := InspectTDSElements(ctx, reader, "datasource", target, env, nil, nil)
	copy, copyErr := InspectTDSElements(ctx, reader, "workcopy", target, env, nil, nil)
	out := Impact{
		EditTarget:       target,
		Environment:      env,
		Model:            "Hypothetical replacement of the current published source. Publishing the work copy as new leaves existing connections on the original.",
		Complete:         sourceErr == nil && copyErr == nil && source.Complete && copy.Complete,
		SourceObservedAt: source.ObservedAt,
		CopyObservedAt:   copy.ObservedAt,
		Differences:      []ImpactDifference{},
		LineageStatus:    "not_needed",
		LineageScope:     "Visible calculations, sheets, dashboards and workbooks within three Catalog hops of the source.",
		Unchecked:        []string{"flows", "downstream datasources", "Pulse definitions", "formulas and physical data types"},
	}
	collections := func(input CopyInspection) map[string]map[string]value.TDSElement {
		result := map[string]map[string]value.TDSElement{}
		for _, obs := range input.Observations {
			rows := map[string]value.TDSElement{}
			for _, row := range obs.Elements {
				rows[row.Name] = row
			}
			result[obs.ElementType] = rows
			if !obs.Complete {
				out.Warnings = append(out.Warnings, input.TargetKind+" "+obs.ElementType+" collection is incomplete.")
			}
			out.recordRequest(obs.TableauRequestID)
		}
		return result
	}
	left, right := collections(source), collections(copy)
	// Only a named, provider-confirmed absence can distinguish a missing
	// element from a collection that did not expose it.
	budget := maxEditCount
	fields := map[string]bool{}
	for _, typ := range []string{"Column", "FieldDescription", "TableDescription"} {
		names := map[string]bool{}
		for name := range left[typ] {
			names[name] = true
		}
		for name := range right[typ] {
			names[name] = true
		}
		for _, name := range slices.Sorted(maps.Keys(names)) {
			a, aPresence := out.impactElement(ctx, reader, "datasource", target.DatasourceLUID, typ, name, left[typ], &budget)
			b, bPresence := out.impactElement(ctx, reader, "workcopy", target.WorkCopyLUID, typ, name, right[typ], &budget)
			props := []string{"description"}
			category := "documentation"
			if typ == "Column" {
				props = []string{"caption", "role", "type"}
				category = "field"
				if aPresence != "present" || bPresence != "present" {
					props = []string{"exists"}
				}
			}
			for _, prop := range props {
				sel := EditSelector{typ, name, prop}
				before := impactProperty(a, aPresence, sel)
				after := impactProperty(b, bPresence, sel)
				switch {
				case before.Presence == "unknown" || after.Presence == "unknown":
					out.Unknown = append(out.Unknown, ImpactDifference{sel, category, &before, &after})
					out.Complete = false
				case before != after:
					out.Differences = append(out.Differences, ImpactDifference{sel, category, &before, &after})
					if typ != "TableDescription" {
						fields[name] = true
					}
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		out.FieldUse = append(out.FieldUse, ImpactFieldUse{Field: name, Match: "unknown", UseStatus: "unknown"})
	}
	if len(out.FieldUse) > 0 {
		out.LineageStatus = "unknown"
	}
	if !out.Complete && len(out.FieldUse) == 0 {
		out.LineageStatus = "no_confirmed_field_differences"
	}
	if budget < 0 {
		out.Warnings = append(out.Warnings, "More than 50 missing collection elements required an exact read. Remaining one-sided observations are unknown.")
	}
	return out, errors.Join(sourceErr, copyErr)
}

func (out *Impact) recordRequest(id string) {
	if id != "" && !slices.Contains(out.RequestIDs, id) {
		out.RequestIDs = append(out.RequestIDs, id)
	}
}

func (out *Impact) impactElement(ctx context.Context, reader TDSReader, kind, id, typ, name string, rows map[string]value.TDSElement, budget *int) (value.TDSElement, string) {
	if e, ok := rows[name]; ok {
		if e.Error != nil {
			return e, "unknown"
		}
		return e, "present"
	}
	if *budget <= 0 {
		*budget = -1
		return value.TDSElement{}, "unknown"
	}
	*budget--
	read, err := reader.ReadTDSElements(ctx, kind, id, typ, name)
	out.recordRequest(read.TableauRequestID)
	if err == nil {
		switch {
		case read.Absent:
			return value.TDSElement{}, "absent"
		case len(read.Elements) == 1 && read.Elements[0].Name == name && read.Elements[0].Error == nil:
			return read.Elements[0], "present"
		}
	}
	warning := "One or more exact " + kind + " element observations were unavailable."
	if !slices.Contains(out.Warnings, warning) {
		out.Warnings = append(out.Warnings, warning)
	}
	return value.TDSElement{}, "unknown"
}

func impactProperty(e value.TDSElement, presence string, sel EditSelector) EditState {
	if presence != "present" {
		return EditState{Presence: presence}
	}
	state, _ := tdsProperty(e, sel)
	return state
}
