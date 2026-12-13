package datasource_test

import (
	"context"
	"errors"
	"testing"

	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
)

type moveResolver struct {
	item     datasourceops.Record
	project  datasourceops.Project
	occupied func(string) (bool, error)
}

func (r moveResolver) ResolveDatasourceMoveSource(context.Context, identity.Selector) (datasourceops.Record, func(string) (bool, error), error) {
	return r.item, r.occupied, nil
}
func (r moveResolver) ResolveProject(context.Context, identity.Selector) (datasourceops.Project, error) {
	return r.project, nil
}

type moveMover struct{ calls int }

func (m *moveMover) MoveDatasource(context.Context, string, string) (datasourceops.MoveResult, error) {
	m.calls++
	return datasourceops.MoveResult{Status: "succeeded", DatasourceLUID: "ds-1", ProjectLUID: "p-2"}, nil
}
func TestMoveMovePreviewsThenRevalidatesAndMoves(t *testing.T) {
	r := moveResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Sales", ProjectLUID: "p-1", OwnerLUID: "u-1"}, project: datasourceops.Project{LUID: "p-2"}, occupied: func(string) (bool, error) { return false, nil }}
	m := &moveMover{}
	in := datasourceops.MoveInput{Environment: "dev", Site: "site", DatasourceSelector: identity.Selector{LUID: "ds-1"}, ProjectSelector: identity.Selector{LUID: "p-2"}}
	if out, err := datasourceops.Move(context.Background(), r, m, in, true); err != nil || out.Result != nil || m.calls != 0 {
		t.Fatalf("preview=%#v err=%v", out, err)
	}
	if out, err := datasourceops.Move(context.Background(), r, m, in, false); err != nil || out.Result == nil || m.calls != 1 {
		t.Fatalf("execute=%#v err=%v", out, err)
	}
}
func TestMoveMoveRejectsCollision(t *testing.T) {
	r := moveResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Sales", ProjectLUID: "p-1"}, project: datasourceops.Project{LUID: "p-2"}, occupied: func(id string) (bool, error) { return id == "p-2", nil }}
	if _, err := datasourceops.Move(context.Background(), r, &moveMover{}, datasourceops.MoveInput{Environment: "dev", Site: "site", DatasourceSelector: identity.Selector{LUID: "ds-1"}, ProjectSelector: identity.Selector{LUID: "p-2"}}, false); err == nil {
		t.Fatal("expected collision error")
	}
}

func TestMoveRejectsChangedSourceBeforeCollisionRead(t *testing.T) {
	r := &moveResolver{
		item:    datasourceops.Record{LUID: "ds-1", Name: "Sales", ProjectLUID: "p-1", OwnerLUID: "owner"},
		project: datasourceops.Project{LUID: "p-2"},
	}
	checks := 0
	r.occupied = func(string) (bool, error) {
		checks++
		r.item.OwnerLUID = "changed"
		return false, nil
	}
	m := &moveMover{}
	in := datasourceops.MoveInput{Environment: "dev", Site: "site", DatasourceSelector: identity.Selector{Name: "Sales", ProjectPath: "Source"}, ProjectSelector: identity.Selector{LUID: "p-2"}}
	_, err := datasourceops.Move(t.Context(), r, m, in, false)
	var op *errs.Error
	if !errors.As(err, &op) || op.ID != "datasource.move.target_changed" || checks != 1 || m.calls != 0 {
		t.Fatalf("err=%v checks=%d moves=%d", err, checks, m.calls)
	}
}
