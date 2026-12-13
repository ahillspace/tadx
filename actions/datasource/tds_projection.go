package datasource

import (
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/value"
)

// Compact output keeps ordered decisions and exceptions. Identical eligibility
// evidence is shared only among explicitly listed entries in the same result.
func (out EditOutput) CompactOutput() any {
	type sharedEligibility struct {
		Items       []int                `json:"items"`
		Eligibility value.TDSEligibility `json:"eligibility"`
	}
	var shared []sharedEligibility
	groups := make(map[value.TDSEligibility][]int)
	for _, row := range out.Items {
		groups[row.Eligibility] = append(groups[row.Eligibility], row.Index)
	}
	out.Items = slices.Clone(out.Items)
	for i := range out.Items {
		row := &out.Items[i]
		row.TableauRequestID = ""
		if group := groups[row.Eligibility]; len(group) > 1 && row.Eligibility != (value.TDSEligibility{}) {
			if row.Index == group[0] {
				shared = append(shared, sharedEligibility{group, row.Eligibility})
			}
			row.Eligibility = value.TDSEligibility{}
		}
	}
	return struct {
		EditOutput
		SharedEligibility []sharedEligibility `json:"shared_eligibility,omitempty"`
		Details           string              `json:"details"`
	}{out, shared, "--full"}
}

func (out EditOutput) FullOutput() any { return out }

func (out CopyInspection) project(full bool) CopyInspection {
	limit := out.Limit
	if limit <= 0 {
		limit = defaultTDSDisplayLimit
	}
	out.SourceMetadata = nil
	out.Observations = slices.Clone(out.Observations)
	for i := range out.Observations {
		obs := &out.Observations[i]
		all := obs.Elements
		if obs.Name == "" && !slices.IsSortedFunc(all, compareElementNames) {
			all = slices.Clone(all)
			slices.SortFunc(all, compareElementNames)
			obs.Elements = all
		}
		if obs.Name == "" && !out.All && len(all) > limit {
			// Error records beyond the selected prefix must remain visible.
			obs.Elements = slices.Clone(all[:limit])
			for _, e := range all[limit:] {
				if e.Error != nil {
					obs.Elements = append(obs.Elements, e)
				}
			}
		}
		obs.markNonEditableFields()
		shown := len(obs.Elements)
		obs.TDSDisplayCoverage = &TDSDisplayCoverage{Total: len(all), Shown: shown, Omitted: len(all) - shown, MoreAvailable: len(all) > shown}
		if !full {
			obs.TableauRequestID = ""
		}
	}
	if !full {
		out.Checkout = nil
		out.Details = "--full"
		if len(out.Observations) > 1 {
			problem := out.Observations[0].Problem
			if problem != "" && !slices.ContainsFunc(out.Observations, func(o EditObservation) bool { return o.Problem != problem }) {
				out.SharedProblem = problem
				for i := range out.Observations {
					out.Observations[i].Problem = ""
				}
			}
		}
	}
	return out
}

func compareElementNames(left, right value.TDSElement) int {
	return strings.Compare(left.Name, right.Name)
}

func (out CopyInspection) CompactOutput() any { return out.project(false) }
func (out CopyInspection) FullOutput() any    { return out.project(true) }
