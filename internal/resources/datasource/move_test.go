package datasource_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	resource "github.com/ahillspace/tadx/internal/resources/datasource"
	ds "github.com/ahillspace/tadx/internal/tableau/datasource"
)

type moveAdapter struct {
	*resource.Adapter
	paths projectPaths
}

func (a moveAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (datasourceops.Project, error) {
	id := string(selector.LUID)
	path, err := a.paths.ResolveProjectPath(ctx, id)
	return datasourceops.Project{LUID: id, Path: path}, err
}

func (moveAdapter) MoveDatasource(context.Context, string, string) (datasourceops.MoveResult, error) {
	panic("unexpected move")
}

func TestNamedDatasourceMoveScansOncePerPhase(t *testing.T) {
	for _, tc := range []struct {
		name, sourceName, lastName, lastProject, destination string
		execute                                              bool
		wantErr                                              string
	}{
		{"clear", "Sales", "sales", "src", "dst", false, ""},
		{"later collision", "Sales", "SALES", "dst", "dst", false, "datasource.move.collision"},
		{"comma", "Sales, Daily", "sales, DAILY", "dst", "dst", false, "datasource.move.collision"},
		{"same project", "Sales", "sales", "src", "src", false, ""},
		{"missing destination", "Sales", "sales", "dst", "missing", false, "datasource.move.project"},
		{"ambiguous source", "Sales", "Sales", "src", "missing", false, "datasource.move.resolve"},
		{"new collision", "Sales", "sales", "src", "dst", true, "datasource.move.collision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := ds.Datasource{LUID: "ds", Name: tc.sourceName, ProjectLUID: "src", ProjectName: "Source"}
			last := ds.Datasource{LUID: "other", Name: tc.lastName, ProjectLUID: tc.lastProject, ProjectName: tc.lastProject}
			c := &client{metadata: source, pageSequence: []ds.Page{
				{Number: 1, Size: 1, Total: 2, Items: []ds.Datasource{source}},
				{Number: 2, Size: 1, Total: 2, Items: []ds.Datasource{last}},
			}}
			filter := source.Name
			if strings.Contains(filter, ",") {
				filter = ""
			}
			want := []string{"list:" + filter, "list:" + filter}
			if tc.execute {
				last.ProjectLUID = "dst"
				c.pageSequence = append(c.pageSequence, ds.Page{Number: 1, Size: 2, Total: 2, Items: []ds.Datasource{source, last}})
				want = append(want, "get:ds", "list:"+filter)
			}
			paths := projectPaths{"src": "Source", "dst": "Destination"}
			a := moveAdapter{resource.NewAdapterWithProjectResolver(c, paths), paths}
			in := datasourceops.MoveInput{Environment: "dev", Site: "site", DatasourceSelector: identity.Selector{Name: source.Name, ProjectPath: "Source"}, ProjectSelector: identity.Selector{LUID: identity.LUID(tc.destination)}}
			out, err := datasourceops.Move(t.Context(), a, a, in, !tc.execute)
			if !slices.Equal(c.calls, want) {
				t.Fatalf("calls = %v, want %v", c.calls, want)
			}
			if tc.wantErr != "" {
				var op *errs.Error
				if !errors.As(err, &op) || op.ID != tc.wantErr {
					t.Fatalf("want %s, got %v", tc.wantErr, err)
				}
			} else if err != nil || out.Plan.Source.LUID != "ds" || out.Plan.NoOp != (tc.destination == "src") {
				t.Fatalf("plan=%+v err=%v", out.Plan, err)
			}
		})
	}
}

func TestDatasourceMoveByIDChecksOnlyOtherProjectsAndIdentities(t *testing.T) {
	source := ds.Datasource{LUID: "ds", Name: "Sales", ProjectLUID: "src", ProjectName: "Source"}
	paths := projectPaths{"src": "Source", "dst": "Destination"}
	c := &client{metadata: source}
	a := moveAdapter{resource.NewAdapterWithProjectResolver(c, paths), paths}
	in := datasourceops.MoveInput{Environment: "dev", Site: "site", DatasourceSelector: identity.Selector{LUID: "ds"}, ProjectSelector: identity.Selector{LUID: "src"}}
	out, err := datasourceops.Move(t.Context(), a, a, in, false)
	if err != nil || out.Result == nil || out.Result.Status != "unchanged" || !slices.Equal(c.calls, []string{"get:ds", "get:ds"}) {
		t.Fatalf("result=%+v err=%v calls=%v", out.Result, err, c.calls)
	}
	in.ProjectSelector.LUID = "dst"
	source.ProjectLUID = "dst"
	c.pages = map[int]ds.Page{1: {Number: 1, Size: 1, Total: 1, Items: []ds.Datasource{source}}}
	c.calls = nil
	if _, err := datasourceops.Move(t.Context(), a, a, in, true); err != nil || !slices.Equal(c.calls, []string{"get:ds", "list:Sales"}) {
		t.Fatalf("err=%v calls=%v", err, c.calls)
	}
}
