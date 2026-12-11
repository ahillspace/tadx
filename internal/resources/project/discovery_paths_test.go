package project_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/resources/project"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
)

type discoveryProjectsClient struct {
	calls int
	root  string
}

func TestExplicitProjectPhaseSharesIndexAndFreshPhaseObservesDrift(t *testing.T) {
	client := &discoveryProjectsClient{root: "Original"}
	adapter := project.NewAdapter(client)
	phase := adapter.BeginProjectResolution(context.Background())
	var workers sync.WaitGroup
	for range 12 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			item, err := adapter.ResolveProject(phase, identity.Selector{LUID: "child"})
			if err != nil || item.Path != "Original/Orders" {
				t.Errorf("project=%v error=%v", item, err)
			}
		}()
	}
	workers.Wait()
	client.root = "Changed"
	paths, err := adapter.ResolveProjectPaths(phase, []string{"root", "child"})
	if err != nil || paths["root"] != "Original" || client.calls != 1 {
		t.Fatalf("paths=%v reads=%d error=%v", paths, client.calls, err)
	}
	if _, err := adapter.FindProjectCollisions(phase, "Orders", "root"); err != nil {
		t.Fatal(err)
	}
	fresh := adapter.BeginProjectResolution(phase)
	item, err := adapter.ResolveProject(fresh, identity.Selector{LUID: "child"})
	if err != nil || item.Path != "Changed/Orders" || client.calls != 2 {
		t.Fatalf("project=%v reads=%d error=%v", item, client.calls, err)
	}
	ctx, cancel := context.WithCancel(fresh)
	cancel()
	if _, err := adapter.ResolveProject(ctx, identity.Selector{LUID: "child"}); err == nil {
		t.Fatal("cached phase ignored cancellation")
	}
}

func (c *discoveryProjectsClient) List(_ context.Context, in tableauproject.ListRequest) (tableauproject.Page, error) {
	c.calls++
	return tableauproject.Page{Number: in.PageNumber, Size: in.PageSize, Total: 3, Items: []tableauproject.Project{{LUID: "root", Name: c.root}, {LUID: "child", Name: "Orders", ParentLUID: "root"}, {LUID: "unrelated", Name: "Unrelated", ParentLUID: "missing"}}}, nil
}

func TestDiscoveryHierarchyIsLazyImmutableAndNeverChangesLiveResolution(t *testing.T) {
	ctx := context.Background()
	client := &discoveryProjectsClient{root: "Original"}
	adapter := project.NewAdapter(client)
	discovery := project.NewDiscoveryPaths(adapter)
	if _, err := discovery.ResolveProjectPaths(ctx, nil); err != nil || client.calls != 0 {
		t.Fatalf("empty selection fetched hierarchy: calls=%d err=%v", client.calls, err)
	}
	if _, err := discovery.ResolveProjectPath(ctx, "  "); err == nil || client.calls != 0 {
		t.Fatalf("blank ID fetched hierarchy: calls=%d err=%v", client.calls, err)
	}
	paths, err := discovery.ResolveProjectPaths(ctx, []string{"child"})
	if err != nil || paths["child"] != "Original/Orders" || client.calls != 1 {
		t.Fatalf("initial paths=%v calls=%d err=%v", paths, client.calls, err)
	}
	if path, err := discovery.ResolveProjectPath(ctx, " child "); err != nil || path != "Original/Orders" {
		t.Fatalf("padded ID path=%q err=%v", path, err)
	}
	paths["child"] = "caller mutation"
	client.root = "Fresh"
	paths, err = discovery.ResolveProjectPaths(ctx, []string{"child", "root"})
	if err != nil || paths["child"] != "Original/Orders" || paths["root"] != "Original" || client.calls != 1 {
		t.Fatalf("discovery was mutable or fetched again: paths=%v calls=%d err=%v", paths, client.calls, err)
	}
	live, err := adapter.ResolveProject(ctx, identity.Selector{LUID: "child"})
	if err != nil || live.Path != "Fresh/Orders" || client.calls != 2 {
		t.Fatalf("live identity resolution reused discovery state: path=%s calls=%d err=%v", live.Path, client.calls, err)
	}
	fresh := project.NewDiscoveryPaths(adapter)
	paths, err = fresh.ResolveProjectPaths(ctx, []string{"child"})
	if err != nil || paths["child"] != "Fresh/Orders" || client.calls != 3 {
		t.Fatalf("new discovery reused prior invocation: paths=%v calls=%d err=%v", paths, client.calls, err)
	}
	if _, err = discovery.ResolveProjectPaths(ctx, []string{"unrelated"}); err == nil {
		t.Fatal("requested invalid hierarchy was accepted")
	}
	phase := discovery.BeginProjectResolution(ctx)
	path, err := discovery.ResolveProjectPath(phase, "child")
	if err != nil || path != "Fresh/Orders" || client.calls != 4 {
		t.Fatalf("explicit phase reused discovery: path=%q calls=%d err=%v", path, client.calls, err)
	}
}

func TestDiscoverySelectorsSharePathsAndRespectCancellation(t *testing.T) {
	client := &projectClient{pages: map[int]tableauproject.Page{1: {
		Number: 1, Size: 1000, Total: 2,
		Items: []tableauproject.Project{{LUID: "import", Name: "(imported)"}, {LUID: "real", Name: "Imported"}},
	}}}
	discovery := project.NewDiscoveryPaths(project.NewAdapter(client))
	ctx := t.Context()
	path, err := discovery.ResolveProjectSelectorPath(ctx, "Imported")
	if err != nil || path != "Imported" {
		t.Fatalf("selector path=%q error=%v", path, err)
	}
	if err := discovery.ValidateProjectPath(ctx, path); err != nil {
		t.Fatal(err)
	}
	item, err := discovery.ResolveProject(ctx, identity.Selector{ProjectPath: path})
	if err != nil || item.LUID != "real" {
		t.Fatalf("project=%v error=%v", item, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := discovery.ResolveProjectPath(canceled, "real"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled path lookup error=%v", err)
	}
	paths, err := discovery.ResolveProjectPaths(ctx, []string{"real", "import"})
	if err != nil || paths["real"] != "Imported" || paths["import"] != "(imported)" || len(client.calls) != 1 {
		t.Fatalf("paths=%v reads=%d error=%v", paths, len(client.calls), err)
	}
}
