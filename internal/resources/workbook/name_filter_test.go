package workbook_test

import (
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	resource "github.com/ahillspace/tadx/internal/resources/workbook"
	tableauworkbook "github.com/ahillspace/tadx/internal/tableau/workbook"
)

func TestWorkbookNameScans(t *testing.T) {
	for _, test := range []struct{ name, filter string }{
		{"R&D", ""},
		{"One, Two", ""},
		{"Sales", "Sales"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := &projectFilterInventoryClient{pages: map[int]tableauworkbook.WorkbookPage{
				1: {Page: tableauworkbook.Page{Number: 1, Size: 2, Total: 4}, Items: []tableauworkbook.Workbook{
					{LUID: "near", Name: strings.ToLower(test.name), ProjectLUID: "source"},
					{LUID: "other", Name: test.name, ProjectLUID: "other"},
				}},
				2: {Page: tableauworkbook.Page{Number: 2, Size: 2, Total: 4}, Items: []tableauworkbook.Workbook{
					{LUID: "exact", Name: test.name, ProjectLUID: "source"},
					{LUID: "collision", Name: strings.ToUpper(test.name), ProjectLUID: "destination"},
				}},
			}}
			adapter := resource.NewAdapterWithProjectResolver(c, projectPaths{"source": "Source", "other": "Other"})
			got, err := adapter.ResolveWorkbook(t.Context(), identity.Selector{Name: test.name, ProjectPath: "Source"})
			if err != nil || got.LUID != "exact" {
				t.Fatalf("selected = %#v, error = %v", got, err)
			}
			matches, err := adapter.FindWorkbooks(t.Context(), test.name, "destination")
			if err != nil || len(matches) != 1 || matches[0].LUID != "collision" {
				t.Fatalf("collisions = %#v, error = %v", matches, err)
			}
			for _, request := range c.requests {
				if request.Name != test.filter {
					t.Errorf("page %d name filter = %q, want %q", request.PageNumber, request.Name, test.filter)
				}
			}
		})
	}
}

func TestWorkbookNameScansRejectIncompleteInventory(t *testing.T) {
	c := &projectFilterInventoryClient{pages: map[int]tableauworkbook.WorkbookPage{
		1: {Page: tableauworkbook.Page{Number: 1, Size: 1, Total: 2}, Items: []tableauworkbook.Workbook{{LUID: "wb", Name: "R&D", ProjectLUID: "source"}}},
		2: {Page: tableauworkbook.Page{Number: 2, Size: 1, Total: 1}},
	}}
	adapter := resource.NewAdapterWithProjectResolver(c, projectPaths{"source": "Source"})
	if got, err := adapter.ResolveWorkbook(t.Context(), identity.Selector{Name: "R&D"}); err == nil || got.LUID != "" {
		t.Fatalf("selected from incomplete inventory = %#v, error = %v", got, err)
	}
	if matches, err := adapter.FindWorkbooks(t.Context(), "R&D", "destination"); err == nil || len(matches) != 0 {
		t.Fatalf("collisions from incomplete inventory = %#v, error = %v", matches, err)
	}
}
