package flow_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	flowupdate "github.com/ahillspace/tadx/actions/flow"
	"github.com/ahillspace/tadx/internal/identity"
)

type updateResolver struct{ item flowupdate.Record }

func (r updateResolver) ResolveFlow(context.Context, identity.Selector) (flowupdate.Record, error) {
	return r.item, nil
}

type updateUpdater struct {
	calls   int
	request flowupdate.UpdateRequest
	result  flowupdate.UpdateResult
	err     error
}

func (u *updateUpdater) UpdateFlow(_ context.Context, r flowupdate.UpdateRequest) (flowupdate.UpdateResult, error) {
	u.calls++
	u.request = r
	return u.result, u.err
}

func TestUpdateUpdateOwnerPreviewsThenRevalidates(t *testing.T) {
	owner := "u-2"
	r := updateResolver{item: flowupdate.Record{LUID: "f-1", Name: "Prep", ProjectLUID: "p-1", OwnerLUID: "u-1"}}
	u := &updateUpdater{result: flowupdate.UpdateResult{Status: "succeeded", FlowLUID: "f-1", TableauRequestID: "request-flow"}}
	in := flowupdate.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "f-1"}, OwnerLUID: &owner}
	if out, err := flowupdate.Update(context.Background(), r, u, in, true); err != nil || out.Result != nil || u.calls != 0 {
		t.Fatalf("preview=%#v err=%v", out, err)
	}
	want := flowupdate.UpdateResult{Status: "succeeded", FlowLUID: "f-1", FlowName: "Prep", ProjectLUID: "p-1", OwnerLUID: owner, TableauRequestID: "request-flow"}
	if out, err := flowupdate.Update(context.Background(), r, u, in, false); err != nil || out.Result == nil || *out.Result != want || u.calls != 1 {
		t.Fatalf("execute=%#v err=%v", out, err)
	}
}

func TestUpdateUpdateRequiresOwnerLUID(t *testing.T) {
	if _, err := flowupdate.Update(context.Background(), updateResolver{}, &updateUpdater{}, flowupdate.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "f-1"}}, false); err == nil {
		t.Fatal("expected owner validation error")
	}
}

func TestUpdateFlowFailureReceipt(t *testing.T) {
	owner := "u-2"
	r := updateResolver{item: flowupdate.Record{LUID: "f-1", Name: "Prep", ProjectLUID: "p-1", OwnerLUID: "u-1"}}
	in := flowupdate.UpdateInput{Environment: "dev", Site: "site", Selector: identity.Selector{LUID: "f-1"}, OwnerLUID: &owner}
	reported := flowupdate.UpdateResult{Status: "unknown", FlowLUID: "f-1", FlowName: "Reported", ProjectLUID: "p-2", OwnerLUID: "u-2"}
	different := flowupdate.UpdateResult{Status: "unknown", FlowLUID: "f-2"}
	missing := flowupdate.UpdateResult{Status: "unknown"}
	for _, tt := range []struct {
		name    string
		receipt flowupdate.UpdateResult
		want    *flowupdate.UpdateResult
	}{
		{"matching", flowupdate.UpdateResult{Status: "unknown", FlowLUID: "f-1", TableauRequestID: "req"}, &flowupdate.UpdateResult{Status: "unknown", FlowLUID: "f-1", TableauRequestID: "req", FlowName: "Prep", ProjectLUID: "p-1"}},
		{"reported details", reported, &reported},
		{"different flow", different, &different},
		{"missing ID", missing, &missing},
		{"absent", flowupdate.UpdateResult{}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := &updateUpdater{result: tt.receipt, err: errors.New("update failed")}
			out, err := flowupdate.Update(context.Background(), r, u, in, false)
			if !errors.Is(err, u.err) || u.calls != 1 {
				t.Fatalf("calls=%d err=%v", u.calls, err)
			}
			if !reflect.DeepEqual(out.Result, tt.want) {
				t.Fatalf("receipt=%+v want=%+v", out.Result, tt.want)
			}
		})
	}
}
