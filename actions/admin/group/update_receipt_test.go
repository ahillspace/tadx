package group

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
)

type receiptAdapter struct{ reads, writes int }

func runGroupUpdate(ctx context.Context, resolver Resolver, writer UpdateWriter, members MembershipWriter, input UpdateInput, preview bool) (UpdateOutput, error) {
	if err := ValidateUpdateInput(&input); err != nil {
		return UpdateOutput{}, err
	}
	return Update(ctx, resolver, writer, members, input, preview)
}

func (a *receiptAdapter) ResolveGroup(context.Context, Selector, bool) (Record, error) {
	a.reads++
	return Record{LUID: "group-1", Name: "Before", Members: []Member{{LUID: "old-user"}}}, nil
}
func (a *receiptAdapter) UpdateGroup(context.Context, string, UpdateRequest) (Record, error) {
	a.writes++
	return Record{LUID: "group-1", Name: "Confirmed", RequestID: "metadata-request", Members: []Member{{LUID: "should-not-leak"}}}, nil
}
func (a *receiptAdapter) AddGroupUser(context.Context, string, string) (MembershipReceipt, error) {
	a.writes++
	return MembershipReceipt{RequestID: "add-request"}, nil
}
func (a *receiptAdapter) RemoveGroupUser(context.Context, string, string) (MembershipReceipt, error) {
	a.writes++
	return MembershipReceipt{Status: "not_applied", RequestID: "remove-request"}, errors.New("remove failed")
}

func TestPartialReceiptKeepsOnlyCompletedResponseEvidence(t *testing.T) {
	a := &receiptAdapter{}
	name := "Confirmed"
	out, err := runGroupUpdate(context.Background(), a, a, a, UpdateInput{Environment: "test", Site: "site-1", GroupLUID: "group-1", Name: &name, MembershipSet: true, DesiredMemberLUIDs: []string{"new-user"}}, false)
	var detail *errs.Error
	if !errors.As(err, &detail) || detail.Failed != "member.remove:old-user" || !slices.Equal(detail.Completed, []string{"group.metadata.update", "member.add:new-user"}) || detail.TableauRequestID != "remove-request" || detail.Phase != errs.PhaseSubmission || detail.Outcome != errs.OutcomeConfirmed {
		t.Fatalf("partial error: %v", err)
	}
	if out.Result == nil || !slices.Equal(out.Result.TableauRequestIDs, []string{"metadata-request", "add-request"}) {
		t.Fatalf("completed requests: %+v", out.Result)
	}
	if a.reads != 2 || a.writes != 3 {
		t.Fatalf("reads=%d writes=%d", a.reads, a.writes)
	}
	r := out.CompactOutput().(UpdateCompactResult).Result
	if r == nil || r.Status != "partial" || r.Group == nil || r.Group.Name != "Confirmed" || r.Added != 1 || r.Removed != 0 || len(r.AddedUserLUIDs) != 1 || r.AddedUserLUIDs[0] != "new-user" || len(r.RemovedUserLUIDs) != 0 {
		t.Fatalf("receipt: %#v", r)
	}
}

func TestCompactReceiptBoundsChangedMembershipIDsWithoutLosingFullEvidence(t *testing.T) {
	ids := make([]string, 14)
	for i := range ids {
		ids[i] = fmt.Sprintf("user-%02d", i)
	}
	out := UpdateOutput{Result: &UpdateResult{Status: "updated", Added: len(ids), Removed: len(ids), AddedUserLUIDs: ids, RemovedUserLUIDs: ids}}
	compact := out.CompactOutput().(UpdateCompactResult).Result
	if len(compact.AddedUserLUIDs) != 10 || compact.AddedUserLUIDsOmitted != 4 || len(compact.RemovedUserLUIDs) != 10 || compact.RemovedUserLUIDsOmitted != 4 {
		t.Fatalf("compact bounds: %#v", compact)
	}
	full := out.FullOutput().(UpdateOutput).Result
	if len(full.AddedUserLUIDs) != 14 || len(full.RemovedUserLUIDs) != 14 {
		t.Fatalf("full receipt: %#v", full)
	}
}

type deniedMembership struct{ *receiptAdapter }

func (a deniedMembership) AddGroupUser(context.Context, string, string) (MembershipReceipt, error) {
	return MembershipReceipt{}, &errs.Error{ID: "policy.denied", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
}

func TestMembershipDeniedBeforeSubmissionKeepsEarlierChanges(t *testing.T) {
	for _, tc := range []struct {
		name    *string
		status  string
		outcome errs.Outcome
		writes  int
	}{
		{nil, "failed", errs.OutcomeNotAttempted, 0},
		{new("Confirmed"), "partial", errs.OutcomeConfirmed, 1},
	} {
		t.Run(tc.status, func(t *testing.T) {
			a := deniedMembership{&receiptAdapter{}}
			out, err := runGroupUpdate(t.Context(), a, a, a, UpdateInput{Environment: "test", GroupLUID: "group-1", Name: tc.name, MembershipSet: true, DesiredMemberLUIDs: []string{"new-user"}}, false)
			failure, ok := errors.AsType[*errs.Error](err)
			if !ok || failure.Phase != errs.PhaseSetup || failure.Outcome != tc.outcome || failure.Failed != "member.add:new-user" || len(failure.Completed) != tc.writes || a.writes != tc.writes || out.Result == nil || out.Result.Status != tc.status {
				t.Fatalf("writes=%d result=%+v failure=%+v", a.writes, out.Result, failure)
			}
		})
	}
}
