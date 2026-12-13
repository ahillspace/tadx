package datasource

import "slices"

// ImpactDisplayMax caps expanded field-use paths in memory and command output.
const ImpactDisplayMax = 100

type impactProjection struct {
	Impact
	OmittedDifferences int `json:"omitted_differences,omitempty"`
	OmittedUnknown     int `json:"omitted_unknown_properties,omitempty"`
	OmittedFields      int `json:"omitted_fields,omitempty"`
	OmittedUses        int `json:"omitted_field_asset_pairs,omitempty"`
	OmittedConnections int `json:"omitted_connected_only_workbooks,omitempty"`
}

func (out Impact) projectImpact(full bool) impactProjection {
	limit := out.DisplayLimit
	if limit <= 0 {
		limit = defaultTDSDisplayLimit
	}
	limit = min(limit, ImpactDisplayMax)
	p := impactProjection{Impact: out,
		OmittedDifferences: max(0, len(out.Differences)-limit),
		OmittedUnknown:     max(0, len(out.Unknown)-limit),
		OmittedFields:      max(0, len(out.FieldUse)-limit),
		OmittedConnections: max(0, len(out.ConnectedOnly)-limit),
	}
	p.Differences = slices.Clone(out.Differences[:min(limit, len(out.Differences))])
	p.Unknown = out.Unknown[:min(limit, len(out.Unknown))]
	p.ConnectedOnly = out.ConnectedOnly[:min(limit, len(out.ConnectedOnly))]
	p.FieldUse = slices.Clone(out.FieldUse[:min(limit, len(out.FieldUse))])
	remaining := limit
	for i, f := range out.FieldUse {
		if i >= len(p.FieldUse) {
			p.OmittedUses += f.UseCount
			continue
		}
		show := min(remaining, len(f.Uses))
		p.OmittedUses += f.UseCount - show
		p.FieldUse[i].Uses = slices.Clone(f.Uses[:show])
		remaining -= show
		if !full {
			for j := range p.FieldUse[i].Uses {
				p.FieldUse[i].Uses[j].Path = nil
			}
		}
	}
	if !full {
		p.SourceObservedAt, p.CopyObservedAt, p.LineageObservedAt = "", "", ""
		p.RequestIDs = nil
		p.LineageCoverage = nil
		for i, d := range p.Differences {
			if d.Category == "documentation" {
				p.Differences[i].Before, p.Differences[i].After = nil, nil
			}
		}
	}
	return p
}
func (out Impact) CompactOutput() any { return out.projectImpact(false) }
func (out Impact) FullOutput() any    { return out.projectImpact(true) }
