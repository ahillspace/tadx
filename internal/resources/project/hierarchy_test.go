package project_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/resources/project"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
)

func TestProjectHierarchyDuplicateValues(t *testing.T) {
	first := tableauproject.Project{LUID: "p", Name: "Ops", TopLevel: new(true), WorkbookCount: new(0)}
	for _, tc := range []struct {
		name     string
		top      *bool
		count    *int
		conflict bool
	}{
		{"equal", new(true), new(0), false},
		{"different flag", new(false), new(0), true},
		{"different count", new(true), new(1), true},
		{"absent count", new(true), nil, true},
	} {
		second := first
		second.TopLevel, second.WorkbookCount = tc.top, tc.count
		for name, pages := range map[string]map[int]tableauproject.Page{
			"same page": {1: {Number: 1, Size: 2, Total: 2, Items: []tableauproject.Project{first, second}}},
			"across pages": {
				1: {Number: 1, Size: 1, Total: 2, Items: []tableauproject.Project{first}},
				2: {Number: 2, Size: 1, Total: 2, Items: []tableauproject.Project{second}},
			},
		} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				adapter := project.NewAdapter(&projectClient{pages: pages})
				got, err := adapter.ResolveProject(t.Context(), identity.Selector{LUID: "p"})
				if tc.conflict {
					if err == nil || !strings.Contains(err.Error(), "conflicting records") {
						t.Fatalf("expected conflicting records, got %v", err)
					}
				} else if err != nil || got.Path != "Ops" || got.WorkbookCount == nil || *got.WorkbookCount != 0 {
					t.Fatalf("project=%+v error=%v", got, err)
				}
			})
		}
	}
}

func TestProjectHierarchyPathOrderAndProjection(t *testing.T) {
	items := []tableauproject.Project{
		{LUID: "z", Name: "Ops", ParentLUID: "root", Description: "Selected"},
		{LUID: "root", Name: "Team"},
		{LUID: "a", Name: "OPS", ParentLUID: "root"},
	}
	adapter := project.NewAdapter(&projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 3, Total: 3, Items: items, TableauRequestID: "request"},
	}})
	selector := identity.Selector{ProjectPath: "Team/Ops"}
	got, err := adapter.ResolveProject(t.Context(), selector)
	if err != nil || got.LUID != "z" || got.Path != selector.ProjectPath || got.Description != "Selected" || got.RequestID != "request" {
		t.Fatalf("project=%+v error=%v", got, err)
	}
	matches, err := adapter.FindProjectCollisions(t.Context(), "ops", "root")
	if err != nil || len(matches) != 2 || matches[0].LUID != "a" || matches[1].LUID != "z" {
		t.Fatalf("matches=%+v error=%v", matches, err)
	}
	items[0].ParentLUID = "missing"
	items[2].ParentLUID = "a"
	if _, err := adapter.ResolveProject(t.Context(), selector); err == nil || !strings.Contains(err.Error(), "cycle at \"a\"") {
		t.Fatalf("expected first hierarchy error in LUID order, got %v", err)
	}
}

func BenchmarkProjectHierarchy(b *testing.B) {
	pages := make(map[int]tableauproject.Page)
	for n := 1; n <= 10; n++ {
		items := make([]tableauproject.Project, 1000)
		for i := range items {
			id := fmt.Sprintf("project-%d", (n-1)*1000+i)
			items[i] = tableauproject.Project{LUID: id, Name: id}
		}
		pages[n] = tableauproject.Page{Number: n, Size: 1000, Total: 10000, Items: items}
	}
	for name, selector := range map[string]identity.Selector{
		"ID":   {LUID: "project-9999"},
		"Path": {ProjectPath: "project-9999"},
	} {
		b.Run(name, func(b *testing.B) {
			client := &projectClient{pages: pages}
			adapter := project.NewAdapter(client)
			b.ReportAllocs()
			for b.Loop() {
				client.calls = client.calls[:0]
				got, err := adapter.ResolveProject(b.Context(), selector)
				if err != nil || got.LUID != "project-9999" {
					b.Fatalf("project=%+v error=%v", got, err)
				}
			}
		})
	}
}

func TestProjectHierarchyMissingParent(t *testing.T) {
	item := tableauproject.Project{LUID: "p", Name: "Ops", TopLevel: new(false)}
	adapter := project.NewAdapter(&projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 1, Total: 1, Items: []tableauproject.Project{item}},
	}})
	if got, err := adapter.ResolveProject(t.Context(), identity.Selector{ProjectPath: "Ops"}); err == nil || got.Path != "" {
		t.Errorf("resolved nested project as root: %+v err=%v", got, err)
	}
	if got, err := adapter.NormalizeMutationProject(t.Context(), item); err == nil || got.Path != "" {
		t.Errorf("normalized nested project as root: %+v err=%v", got, err)
	}
}
