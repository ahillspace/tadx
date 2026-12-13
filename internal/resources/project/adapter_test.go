package project_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	resourceproject "github.com/ahillspace/tadx/internal/resources/project"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
)

type projectClient struct {
	pages map[int]tableauproject.Page
	calls []tableauproject.ListRequest
}

func (c *projectClient) List(_ context.Context, input tableauproject.ListRequest) (tableauproject.Page, error) {
	c.calls = append(c.calls, input)
	return c.pages[input.PageNumber], nil
}

func TestAdapterListsOneBoundedPage(t *testing.T) {
	client := &projectClient{pages: map[int]tableauproject.Page{2: {
		Number: 2, Size: 2, Total: 5,
		Items: []tableauproject.Project{{LUID: "p-3", Name: "Three", ParentLUID: "root"}, {LUID: "p-4", Name: "Four", ParentLUID: "root"}},
	}}}
	page, err := resourceproject.NewAdapter(client).ListProjects(context.Background(), resourceproject.ListRequest{PageNumber: 2, PageSize: 2, Name: "Four"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Number != 2 || page.Total != 5 || len(page.Items) != 2 || page.Items[0].LUID != "p-3" {
		t.Fatalf("page = %#v", page)
	}
	if len(client.calls) != 1 || client.calls[0].Name != "Four" {
		t.Fatalf("calls = %#v", client.calls)
	}
}

func TestImportedSelectorAliasPreservesRealProjectCollisions(t *testing.T) {
	tests := []struct {
		name, selector, realName, want string
		wantError                      bool
	}{
		{name: "display label", selector: "Imported", want: "(imported)"},
		{name: "lowercase label", selector: "imported", want: "(imported)"},
		{name: "literal label", selector: "(imported)", want: "(imported)"},
		{name: "real exact project wins", selector: "Imported", realName: "Imported", want: "Imported"},
		{name: "real lowercase project wins", selector: "imported", realName: "imported", want: "imported"},
		{name: "real differently cased project blocks alias", selector: "imported", realName: "Imported", wantError: true},
		{name: "unrelated path stays exact", selector: "Import", wantError: true},
		{name: "nested path is not normalized", selector: "Team/Imported", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items := []tableauproject.Project{{LUID: "system-project", Name: "(imported)"}}
			if tt.realName != "" {
				items = append(items, tableauproject.Project{LUID: "real-project", Name: tt.realName})
			}
			client := &projectClient{pages: map[int]tableauproject.Page{1: {Number: 1, Size: 1000, Total: len(items), Items: items}}}
			path, err := resourceproject.NewAdapter(client).ResolveProjectSelectorPath(context.Background(), tt.selector)
			if tt.wantError {
				if err == nil {
					t.Fatalf("unsafe selector resolved to %q", path)
				}
			} else if err != nil || path != tt.want {
				t.Fatalf("path=%q err=%v", path, err)
			}
			if len(client.calls) != 1 {
				t.Fatalf("calls=%d", len(client.calls))
			}
		})
	}
}

func TestAdapterResolvesNestedPathAcrossPages(t *testing.T) {
	client := &projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 2, Total: 3, Items: []tableauproject.Project{{LUID: "root", Name: "Department"}, {LUID: "other", Name: "Ops"}}},
		2: {Number: 2, Size: 2, Total: 3, Items: []tableauproject.Project{{LUID: "child", Name: "Ops", ParentLUID: "root"}}},
	}}
	project, err := resourceproject.NewAdapter(client).ResolveProject(context.Background(), identity.Selector{ProjectPath: "Department/Ops"})
	if err != nil {
		t.Fatal(err)
	}
	if project.LUID != "child" || project.Path != "Department/Ops" || project.ParentLUID != "root" {
		t.Fatalf("project = %#v", project)
	}
}

func TestAdapterResolvesManyPathsWithOneHierarchyTraversal(t *testing.T) {
	client := &projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 1000, Total: 3, Items: []tableauproject.Project{
			{LUID: "root", Name: "Department"},
			{LUID: "child", Name: "Ops", ParentLUID: "root"},
			{LUID: "other", Name: "Shared"},
		}},
	}}
	paths, err := resourceproject.NewAdapter(client).ResolveProjectPaths(context.Background(), []string{"child", "other", "child"})
	if err != nil {
		t.Fatal(err)
	}
	if paths["child"] != "Department/Ops" || paths["other"] != "Shared" || len(paths) != 2 {
		t.Fatalf("paths = %#v", paths)
	}
	if len(client.calls) != 1 {
		t.Fatalf("project hierarchy calls = %d, want 1", len(client.calls))
	}
}

func TestAdapterMissingParentRequiresCompleteHierarchy(t *testing.T) {
	child := tableauproject.Project{LUID: "child", Name: "Ops", ParentLUID: "root"}
	for _, tt := range []struct {
		name   string
		second tableauproject.Project
		want   string
	}{
		{"overlapping pages", child, "project hierarchy is incomplete"},
		{"complete inventory", tableauproject.Project{LUID: "other", Name: "Other"}, "references a missing parent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &projectClient{pages: map[int]tableauproject.Page{
				1: {Number: 1, Size: 1, Total: 2, Items: []tableauproject.Project{child}},
				2: {Number: 2, Size: 1, Total: 2, Items: []tableauproject.Project{tt.second}},
			}}
			_, err := resourceproject.NewAdapter(client).ResolveProjectPath(context.Background(), "child")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestAdapterRejectsConflictingProjectRowsAndCycles(t *testing.T) {
	for name, pages := range map[string]map[int]tableauproject.Page{
		"conflict": {
			1: {Number: 1, Size: 2, Total: 2, Items: []tableauproject.Project{{LUID: "p", Name: "One"}, {LUID: "p", Name: "Two"}}},
		},
		"cycle": {
			1: {Number: 1, Size: 2, Total: 2, Items: []tableauproject.Project{{LUID: "a", Name: "A", ParentLUID: "b"}, {LUID: "b", Name: "B", ParentLUID: "a"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resourceproject.NewAdapter(&projectClient{pages: pages}).ResolveProject(context.Background(), identity.Selector{LUID: "a", ProjectPath: "A"})
			if err == nil || (!strings.Contains(err.Error(), "conflicting") && !strings.Contains(err.Error(), "cycle")) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestAdapterPreservesLiteralProjectNamesAndRejectsOnlyAmbiguousPaths(t *testing.T) {
	items := []tableauproject.Project{
		{LUID: "literal", Name: "Ops/Reports"},
		{LUID: "root", Name: "Ops"},
		{LUID: "nested", Name: "Reports", ParentLUID: "root"},
		{LUID: "unique", Name: "Sales/Analysis"},
		{LUID: "percent", Name: "Ops%2FReports"},
		{LUID: "child", Name: "Daily", ParentLUID: "literal"},
	}
	client := &projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 1000, Total: len(items), Items: items},
	}}
	adapter := resourceproject.NewAdapter(client)
	for _, tt := range []struct{ luid, path string }{
		{"literal", "Ops/Reports"}, {"nested", "Ops/Reports"}, {"unique", "Sales/Analysis"}, {"child", "Ops/Reports/Daily"},
	} {
		project, err := adapter.ResolveProject(context.Background(), identity.Selector{LUID: identity.LUID(tt.luid)})
		if err != nil || project.LUID != tt.luid || project.Path != tt.path {
			t.Errorf("LUID %q: project=%#v err=%v", tt.luid, project, err)
		}
	}
	if _, err := adapter.ResolveProject(context.Background(), identity.Selector{ProjectPath: "Ops/Reports"}); err == nil || !strings.Contains(err.Error(), "ambiguous; matches LUIDs [literal, nested]") {
		t.Errorf("colliding path error = %v", err)
	}
	for _, tt := range []struct{ path, luid string }{{"Sales/Analysis", "unique"}, {"Ops%2FReports", "percent"}, {"Ops/Reports/Daily", "child"}} {
		project, err := adapter.ResolveProject(context.Background(), identity.Selector{ProjectPath: tt.path})
		if err != nil || project.LUID != tt.luid {
			t.Errorf("literal path %q: project=%#v err=%v", tt.path, project, err)
		}
	}
	page, err := adapter.ListProjects(context.Background(), resourceproject.ListRequest{PageNumber: 1, PageSize: 1000})
	if err != nil || len(page.Items) != len(items) || page.Items[0].Name != "Ops/Reports" {
		t.Errorf("list must retain literal names: page=%#v err=%v", page, err)
	}
	paths, err := adapter.ResolveProjectPaths(context.Background(), []string{"literal", "nested", "child"})
	if err != nil || paths["literal"] != "Ops/Reports" || paths["nested"] != "Ops/Reports" || paths["child"] != "Ops/Reports/Daily" {
		t.Errorf("batch display paths=%#v err=%v", paths, err)
	}
	updated, err := adapter.NormalizeMutationProject(context.Background(), tableauproject.Project{LUID: "child", Name: "Daily/Revenue", ParentLUID: "literal"})
	if err != nil || updated.Path != "Ops/Reports/Daily/Revenue" {
		t.Errorf("mutation projection=%#v err=%v", updated, err)
	}
}

func TestAdapterRejectsChangingProjectPagination(t *testing.T) {
	client := &projectClient{pages: map[int]tableauproject.Page{
		1: {Number: 1, Size: 1, Total: 2, Items: []tableauproject.Project{{LUID: "root", Name: "Department"}}},
		2: {Number: 2, Size: 1, Total: 3, Items: []tableauproject.Project{{LUID: "child", Name: "Ops", ParentLUID: "root"}}},
	}}
	_, err := resourceproject.NewAdapter(client).ResolveProject(context.Background(), identity.Selector{ProjectPath: "Department/Ops"})
	if err == nil || !strings.Contains(err.Error(), "pagination total changed") {
		t.Fatalf("error = %v", err)
	}
}
