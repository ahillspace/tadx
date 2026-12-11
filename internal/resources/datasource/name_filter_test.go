package datasource_test

import (
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	tableaudatasource "github.com/ahillspace/tadx/internal/tableau/datasource"
)

func TestResolveDatasourceNameFilter(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selector identity.Selector
		filter   string
	}{
		{"path", identity.Selector{Name: "Sales, East", ProjectPath: "Ops"}, ""},
		{"project ID", identity.Selector{Name: "Sales, East", ProjectLUID: "ops"}, ""},
		{"supported filter", identity.Selector{Name: "Sales & Profit", ProjectPath: "Ops"}, "Sales & Profit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.selector.Name
			c := &client{pages: map[int]tableaudatasource.Page{
				1: {Number: 1, Size: 2, Total: 3, Items: []tableaudatasource.Datasource{
					{LUID: "different-case", Name: strings.ToLower(name), ProjectLUID: "ops", ProjectName: "Ops"},
					{LUID: "wrong-project", Name: name, ProjectLUID: "other", ProjectName: "Other"},
				}},
				2: {Number: 2, Size: 2, Total: 3, Items: []tableaudatasource.Datasource{
					{LUID: "target", Name: name, ProjectLUID: "ops", ProjectName: "Ops"},
				}},
			}}
			adapter := resourcedatasource.NewAdapterWithProjectResolver(c, projectPaths{"ops": "Ops", "other": "Other"})
			item, err := adapter.ResolveDatasource(t.Context(), tc.selector)
			if err != nil || item.LUID != "target" {
				t.Fatalf("resolved %q, err = %v", item.LUID, err)
			}
			if len(c.listInputs) != 2 || c.listInputs[0].Name != tc.filter || c.listInputs[1].Name != tc.filter {
				t.Fatalf("expected name filter %q on both pages, got %#v", tc.filter, c.listInputs)
			}
		})
	}
}

func TestResolveDatasourceCommaNameRequiresCompleteUniqueMatch(t *testing.T) {
	const name = "Sales, East"
	for _, tc := range []struct {
		name    string
		second  []tableaudatasource.Datasource
		wantErr string
	}{
		{"incomplete", nil, "before the reported total"},
		{"ambiguous", []tableaudatasource.Datasource{{LUID: "second", Name: name, ProjectLUID: "ops", ProjectName: "Ops"}}, "[first, second]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &filterRejectingClient{client: client{pages: map[int]tableaudatasource.Page{
				1: {Number: 1, Size: 1, Total: 2, Items: []tableaudatasource.Datasource{
					{LUID: "first", Name: name, ProjectLUID: "ops", ProjectName: "Ops"},
				}},
				2: {Number: 2, Size: 1, Total: 2, Items: tc.second},
			}}}
			adapter := resourcedatasource.NewAdapterWithProjectResolver(c, projectPaths{"ops": "Ops"})
			item, err := adapter.ResolveDatasource(t.Context(), identity.Selector{Name: name, ProjectPath: "Ops"})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || item.LUID != "" {
				t.Fatalf("resolved %q, err = %v, want %q", item.LUID, err, tc.wantErr)
			}
		})
	}
}
