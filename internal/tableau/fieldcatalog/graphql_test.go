package fieldcatalog

import "testing"

func TestLevelOfDetailDependencyAggregation(t *testing.T) {
	const quota = "SUM([Sales]) / SUM([Target])"
	const fixed = "{FIXED [Region] : [Quota]}"
	for _, tt := range []struct {
		name, formula, aggregation string
		wantUser                   bool
		wantExclusion              string
	}{
		{name: "inline", formula: "MAX({FIXED [Region] : " + quota + "}, 0)"},
		{name: "named", formula: "MAX(" + fixed + ", 0)"},
		{name: "nested", formula: "MIN({FIXED [City] : SUM(" + fixed + ")}, 1)"},
		{name: "outside too", formula: "MAX(" + fixed + ", [Quota])", wantUser: true},
		{name: "outer aggregate", formula: "MAX(" + fixed + ")", wantUser: true},
		{name: "provider aggregate", formula: fixed, aggregation: "AGG", wantUser: true},
		{name: "excluded dependency", formula: "{FIXED [Region] : [Rank]}", wantExclusion: "table_calc"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, hidden := range []bool{false, true} {
				fields, _ := classifyGraphQLFields([]graphQLNode{
					{Name: "Result", Formula: &tt.formula, Aggregation: &tt.aggregation},
					{Name: "Quota", Formula: new(quota), Hidden: hidden},
					{Name: "Rank", Formula: new("RANK([Quota])"), Hidden: hidden},
				})
				if got := fields[0]; got.RequiresUserAggregation != tt.wantUser || got.ExclusionHint != tt.wantExclusion {
					t.Errorf("hidden=%t: got USER=%t exclusion=%q, want USER=%t exclusion=%q", hidden, got.RequiresUserAggregation, got.ExclusionHint, tt.wantUser, tt.wantExclusion)
				}
			}
		})
	}
}
