package datasource_test

import (
	"context"
	"errors"
	"testing"

	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
)

type updateResolver struct {
	item    datasourceops.Record
	matches []datasourceops.Record
}

func (r updateResolver) ResolveDatasource(context.Context, identity.Selector) (datasourceops.Record, error) {
	return r.item, nil
}
func (r updateResolver) FindDatasources(context.Context, string, string) ([]datasourceops.Record, error) {
	return r.matches, nil
}

type updateUpdater struct {
	calls   int
	request datasourceops.UpdateRequest
}

func (u *updateUpdater) UpdateDatasource(_ context.Context, r datasourceops.UpdateRequest) (datasourceops.UpdateResult, error) {
	u.calls++
	u.request = r
	result := datasourceops.UpdateResult{Status: "succeeded", DatasourceLUID: r.LUID, DatasourceName: "Old", ProjectLUID: "p-1", OwnerLUID: "u-1"}
	if r.Name != nil {
		result.DatasourceName = *r.Name
	}
	if r.OwnerLUID != nil {
		result.OwnerLUID = *r.OwnerLUID
	}
	return result, nil
}
func TestUpdateUpdatePreviewsThenRevalidatesRename(t *testing.T) {
	name := "New Name"
	r := updateResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Old", ProjectLUID: "p-1", OwnerLUID: "u-1"}}
	u := &updateUpdater{}
	aResolver, aUpdater := r, u
	in := datasourceops.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "ds-1"}, Name: &name, OwnerLUID: new(" u-1 ")}
	if out, err := datasourceops.Update(context.Background(), aResolver, aUpdater, in, true); err != nil || out.Result != nil || u.calls != 0 || len(out.Plan.Changes) != 1 || out.Plan.Changes[0].After != name {
		t.Fatalf("preview=%#v err=%v", out, err)
	}
	if out, err := datasourceops.Update(context.Background(), aResolver, aUpdater, in, false); err != nil || out.Result == nil || out.Result.DatasourceName != name || u.calls != 1 || u.request.OwnerLUID != nil {
		t.Fatalf("execute=%#v err=%v", out, err)
	}
}
func TestUpdateUpdateRejectsRenameCollision(t *testing.T) {
	name := "Taken"
	r := updateResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Old", ProjectLUID: "p-1"}, matches: []datasourceops.Record{{LUID: "ds-2"}}}
	if _, err := datasourceops.Update(context.Background(), r, &updateUpdater{}, datasourceops.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "ds-1"}, Name: &name}, false); err == nil {
		t.Fatal("expected collision error")
	}
}

func TestUpdateRejectsPaddedRenameBeforeSetup(t *testing.T) {
	for _, name := range []string{" New", "New "} {
		in := datasourceops.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "ds-1"}, Name: &name}
		var usage *errs.Error
		if err := datasourceops.ValidateUpdateInput(in); !errors.As(err, &usage) || usage.Kind != errs.KindUsage {
			t.Errorf("preflight name=%q err=%v", name, err)
		}
		for _, preview := range []bool{true, false} {
			u := &updateUpdater{}
			if _, err := datasourceops.Update(t.Context(), updateResolver{}, u, in, preview); !errors.As(err, &usage) || usage.Kind != errs.KindUsage || u.calls != 0 {
				t.Errorf("name=%q preview=%t calls=%d err=%v", name, preview, u.calls, err)
			}
		}
	}
}

func TestUpdateCanonicalOwner(t *testing.T) {
	r := updateResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Old", ProjectLUID: "p-1", OwnerLUID: "u-1"}}
	in := datasourceops.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "ds-1"}, OwnerLUID: new(" u-2 ")}
	u := &updateUpdater{}
	if out, err := datasourceops.Update(t.Context(), r, u, in, true); err != nil || len(out.Plan.Changes) != 1 || out.Plan.Changes[0].After != "u-2" || u.calls != 0 {
		t.Fatalf("preview=%+v err=%v", out, err)
	}
	if out, err := datasourceops.Update(t.Context(), r, u, in, false); err != nil || u.calls != 1 || u.request.OwnerLUID == nil || *u.request.OwnerLUID != "u-2" || out.Result == nil || out.Result.OwnerLUID != "u-2" {
		t.Fatalf("execute=%+v err=%v", out, err)
	}
}

func TestUpdatePaddedCurrentOwnerIsUnchanged(t *testing.T) {
	r := updateResolver{item: datasourceops.Record{LUID: "ds-1", Name: "Old", ProjectLUID: "p-1", OwnerLUID: "u-1"}}
	in := datasourceops.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "ds-1"}, OwnerLUID: new(" u-1 ")}
	for _, preview := range []bool{true, false} {
		u := &updateUpdater{}
		out, err := datasourceops.Update(t.Context(), r, u, in, preview)
		if err != nil || !out.Plan.NoOp || len(out.Plan.Changes) != 0 || u.calls != 0 {
			t.Errorf("preview=%t plan=%+v calls=%d err=%v", preview, out.Plan, u.calls, err)
		}
		if !preview && (out.Result == nil || out.Result.Status != "unchanged" || out.Result.OwnerLUID != "u-1") {
			t.Errorf("receipt=%+v", out.Result)
		}
	}
}
