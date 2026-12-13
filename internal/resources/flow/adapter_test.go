package flow_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	resourceflow "github.com/ahillspace/tadx/internal/resources/flow"
	tableauflow "github.com/ahillspace/tadx/internal/tableau/flow"
)

type flowClient struct {
	pages      map[int]tableauflow.Page
	byLUID     map[string]tableauflow.Flow
	download   tableauflow.Download
	content    string
	listInputs []tableauflow.ListRequest
}

func (c *flowClient) List(_ context.Context, input tableauflow.ListRequest) (tableauflow.Page, error) {
	c.listInputs = append(c.listInputs, input)
	return c.pages[input.PageNumber], nil
}
func (c flowClient) Get(_ context.Context, luid string) (tableauflow.Flow, error) {
	item, exists := c.byLUID[luid]
	if !exists {
		return tableauflow.Flow{}, errors.New("not found")
	}
	return item, nil
}
func (c flowClient) Download(_ context.Context, _ string, destination io.Writer) (tableauflow.Download, error) {
	_, err := io.WriteString(destination, c.content)
	return c.download, err
}

type paths map[string]string

func (p paths) ResolveProjectPath(_ context.Context, luid string) (string, error) {
	path, exists := p[luid]
	if !exists {
		return "", errors.New("project not found")
	}
	return path, nil
}

func TestAdapterResolvesExactNestedFlow(t *testing.T) {
	client := &flowClient{pages: map[int]tableauflow.Page{1: {Number: 1, Size: 2, Total: 2, Items: []tableauflow.Flow{
		{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1", ProjectName: "Ops"},
		{LUID: "f-2", Name: "Daily", ProjectLUID: "p-2", ProjectName: "Ops"},
	}}}}
	item, err := resourceflow.NewAdapter(client, paths{"p-1": "Department/Ops", "p-2": "Other/Ops"}).ResolveFlow(context.Background(), identity.Selector{Name: "Daily", ProjectPath: "Department/Ops"})
	if err != nil {
		t.Fatal(err)
	}
	if item.LUID != "f-1" || item.ProjectPath != "Department/Ops" {
		t.Fatalf("flow = %#v", item)
	}
}

func TestAdapterResolvesExactFlowByProjectLUID(t *testing.T) {
	client := &flowClient{pages: map[int]tableauflow.Page{1: {Number: 1, Size: 1000, Total: 2, Items: []tableauflow.Flow{
		{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1"},
		{LUID: "f-2", Name: "Daily", ProjectLUID: "p-2"},
	}}}}
	item, err := resourceflow.NewAdapter(client, paths{"p-1": "Department/Ops", "p-2": "Other/Ops"}).ResolveFlow(context.Background(), identity.Selector{Name: "Daily", ProjectLUID: "p-1"})
	if err != nil {
		t.Fatal(err)
	}
	if item.LUID != "f-1" || item.ProjectLUID != "p-1" || item.ProjectPath != "Department/Ops" {
		t.Fatalf("flow = %#v", item)
	}
	if len(client.listInputs) != 1 || client.listInputs[0].Name != "Daily" || client.listInputs[0].ProjectLUID != "p-1" {
		t.Fatalf("list requests = %#v", client.listInputs)
	}
}

func TestAdapterRejectsAmbiguousFlowNameWithinProjectLUID(t *testing.T) {
	for _, name := range []string{"Daily", "Sales, Ops", "Sales & Ops"} {
		t.Run(name, func(t *testing.T) {
			client := &flowClient{pages: map[int]tableauflow.Page{
				1: {Number: 1, Size: 1, Total: 2, Items: []tableauflow.Flow{{LUID: "f-1", Name: name, ProjectLUID: "p-1"}}},
				2: {Number: 2, Size: 1, Total: 2, Items: []tableauflow.Flow{{LUID: "f-2", Name: name, ProjectLUID: "p-1"}}},
			}}
			_, err := resourceflow.NewAdapter(client, paths{"p-1": "Department/Ops"}).ResolveFlow(context.Background(), identity.Selector{Name: name, ProjectLUID: "p-1"})
			var resolution *identity.ResolutionError
			if !errors.As(err, &resolution) || resolution.Kind != identity.ResolutionAmbiguous {
				t.Fatalf("error = %v, want ambiguous selector", err)
			}
		})
	}
}

func TestAdapterRejectsIncompleteFlowIdentity(t *testing.T) {
	client := &flowClient{byLUID: map[string]tableauflow.Flow{"f-1": {LUID: "f-1", Name: "Daily"}}}
	_, err := resourceflow.NewAdapter(client, paths{}).ResolveFlow(context.Background(), identity.Selector{LUID: "f-1"})
	if err == nil {
		t.Fatal("expected incomplete identity error")
	}
}

func TestAdapterPreservesNativeFlowBytes(t *testing.T) {
	client := &flowClient{download: tableauflow.Download{Filename: "Daily.tflx", TableauRequestID: "request-1"}, content: "native\x00flow"}
	var content bytes.Buffer
	download, err := resourceflow.NewAdapter(client, paths{}).DownloadFlow(context.Background(), "f-1", &content)
	if err != nil {
		t.Fatal(err)
	}
	if download.Filename != "Daily.tflx" || content.String() != "native\x00flow" {
		t.Fatalf("download = %#v", download)
	}
}

func TestAdapterFindsProjectScopedCaseInsensitiveCollision(t *testing.T) {
	client := &flowClient{pages: map[int]tableauflow.Page{1: {Number: 1, Size: 1000, Total: 2, Items: []tableauflow.Flow{
		{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1"},
		{LUID: "f-2", Name: "daily", ProjectLUID: "p-2"},
	}}}}
	items, err := resourceflow.NewAdapter(client, paths{"p-1": "One", "p-2": "Two"}).FindFlows(context.Background(), "DAILY", "p-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].LUID != "f-2" {
		t.Fatalf("items = %#v", items)
	}
}

func TestAdapterRejectsChangingFlowPagination(t *testing.T) {
	client := &flowClient{pages: map[int]tableauflow.Page{
		1: {Number: 1, Size: 1, Total: 2, Items: []tableauflow.Flow{{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1", ProjectName: "Ops"}}},
		2: {Number: 2, Size: 1, Total: 3, Items: []tableauflow.Flow{{LUID: "f-2", Name: "Daily", ProjectLUID: "p-2", ProjectName: "Ops"}}},
	}}
	_, err := resourceflow.NewAdapter(client, paths{"p-1": "One", "p-2": "Two"}).ResolveFlow(context.Background(), identity.Selector{Name: "Daily", ProjectPath: "One"})
	if err == nil || !strings.Contains(err.Error(), "pagination total changed") {
		t.Fatalf("error = %v", err)
	}
}

func TestFlowLookupPaginationErrorPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name               string
		size, total, count int
		want               string
	}{
		{"changed total", 1, 4, 0, "pagination total changed from 3 to 4"},
		{"changed size", 2, 3, 0, "pagination size changed from 1 to 2"},
		{"short page", 1, 3, 0, "flow pagination ended before the reported total"},
		{"over page size", 1, 4, 2, "inconsistent pagination"},
		{"over remaining total", 2, 3, 2, "inconsistent pagination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &flowClient{pages: map[int]tableauflow.Page{
				1: {Number: 1, Size: 1, Total: 3, Items: []tableauflow.Flow{{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1"}}},
				2: {Number: 2, Size: tc.size, Total: tc.total, Items: make([]tableauflow.Flow, tc.count)},
			}}
			items, err := resourceflow.NewAdapter(client, nil).FindFlows(t.Context(), "Daily", "p-1")
			if len(items) != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("items = %v, error = %v, want %q", items, err, tc.want)
			}
		})
	}
}

func TestFlowLookupsRequireCompletePages(t *testing.T) {
	for _, name := range []string{"Sales, Ops", "Sales & Ops"} {
		t.Run(name, func(t *testing.T) {
			match := tableauflow.Flow{LUID: "match", Name: name, ProjectLUID: "p-1"}
			other := tableauflow.Flow{LUID: "other", Name: "Other", ProjectLUID: "p-1"}
			for _, pages := range []map[int]tableauflow.Page{
				{1: {Number: 1, Size: 2, Total: 3, Items: []tableauflow.Flow{match}}, 2: {Number: 2, Size: 2, Total: 3, Items: []tableauflow.Flow{other}}},
				{1: {Number: 1, Size: 2, Total: 2, Items: []tableauflow.Flow{other}}},
				{1: {Number: 1, Size: 2, Total: 2, Items: []tableauflow.Flow{other, other}}},
				{
					1: {Number: 1, Size: 1, Total: 2, Items: []tableauflow.Flow{match}},
					2: {Number: 2, Size: 1, Total: 2, Items: []tableauflow.Flow{match}},
				},
			} {
				adapter := resourceflow.NewAdapter(&flowClient{pages: pages}, paths{"p-1": "Operations"})
				if item, err := adapter.ResolveFlow(t.Context(), identity.Selector{Name: name, ProjectLUID: "p-1"}); err == nil || !strings.Contains(err.Error(), "pagination") {
					t.Errorf("incomplete resolution = %v, %v", item, err)
				}
				if items, err := adapter.FindFlows(t.Context(), name, "p-1"); err == nil || !strings.Contains(err.Error(), "pagination") {
					t.Errorf("incomplete collision scan = %v, %v", items, err)
				}
			}
		})
	}
}

func TestListFlowsRequiresCompleteDistinctPage(t *testing.T) {
	first := tableauflow.Flow{LUID: "f-1", Name: "Daily", ProjectLUID: "p-1"}
	second := tableauflow.Flow{LUID: "f-2", Name: "Daily", ProjectLUID: "p-2"}
	for _, tc := range []struct {
		name          string
		number, total int
		items         []tableauflow.Flow
		invalid       bool
	}{
		{"short final", 1, 2, []tableauflow.Flow{first}, true},
		{"overfull final", 1, 1, []tableauflow.Flow{first, second}, true},
		{"short with continuation", 1, 3, []tableauflow.Flow{first}, true},
		{"repeated LUID", 1, 2, []tableauflow.Flow{first, first}, true},
		{"distinct same name", 1, 3, []tableauflow.Flow{first, second}, false},
		{"partial final", 2, 3, []tableauflow.Flow{second}, false},
		{"empty", 1, 0, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &flowClient{pages: map[int]tableauflow.Page{
				tc.number: {Number: tc.number, Size: 2, Total: tc.total, Items: tc.items},
			}}
			page, err := resourceflow.NewAdapter(client, nil).ListFlows(t.Context(), tableauflow.ListRequest{PageNumber: tc.number, PageSize: 2})
			if tc.invalid {
				if err == nil || len(page.Items) != 0 {
					t.Fatalf("invalid page returned %v, %v", page, err)
				}
				return
			}
			if err != nil || len(page.Items) != len(tc.items) || page.Total != tc.total {
				t.Fatalf("page = %v, %v", page, err)
			}
		})
	}
}
