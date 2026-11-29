package datasource

import (
	"context"
	"errors"
	"fmt"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

// planEditGroups orders the output itself so a preview shows the dispatch
// sequence. Index continues to identify the user's original changes-file row.
func planEditGroups(out *EditOutput) []int {
	items := out.Items
	roles := map[string]*EditItem{}
	for i := range items {
		row := &items[i]
		if row.Target.Property == "role" {
			roles[row.Target.Name] = row
			if row.Action != "unchanged" {
				row.Warning = "Changing the column role may reset its type to ORDINAL for DIMENSION or CONTINUOUS for MEASURE."
			}
		}
	}
	for i := range items {
		row := &items[i]
		role := roles[row.Target.Name]
		if row.Target.Property == "type" && role != nil && role.Action != "unchanged" {
			defaultType := "ORDINAL"
			if role.Intended.Value == "MEASURE" {
				defaultType = "CONTINUOUS"
			}
			row.ExpectedAfterRole = &EditState{"present", defaultType}
			row.Action = "check_after_role"
		}
	}

	remaining := make([]int, len(items))
	for i := range remaining {
		remaining[i] = i
	}
	out.Items = make([]EditItem, 0, len(items))
	used := map[[2]string]bool{}
	var groupEnds []int
	requestNumber := 0
	for len(remaining) > 0 {
		start := len(out.Items)
		var verb string
		// Compact deferred indexes in place. The output receives each row once.
		next := remaining[:0]
		clear(used)
		for i, index := range remaining {
			row := &items[index]
			rolePending := roles[row.Target.Name] != nil
			key := [2]string{row.Target.ElementType, row.Target.Name}
			if (rolePending && row.Target.Property == "type") || used[key] {
				next = append(next, index)
				continue
			}
			method := row.Action
			if method == "check_after_role" {
				method = "update"
			}
			if method != "unchanged" {
				if verb == "" {
					verb = method
					requestNumber++
				} else if method != verb {
					next = append(next, remaining[i:]...)
					break
				}
				row.RequestGroup = requestNumber
			}
			used[key] = true
			out.Items = append(out.Items, *row)
		}
		for _, row := range out.Items[start:] {
			if row.Target.Property == "role" {
				delete(roles, row.Target.Name)
			}
		}
		groupEnds = append(groupEnds, len(out.Items))
		remaining = next
	}
	return groupEnds
}

func (out EditOutput) executeGroups(ctx context.Context, client TDSEditor, named editObservations, groupEnds []int) (EditOutput, error) {
	var primary *errs.Error
	var completed, recheck int
	for _, end := range groupEnds {
		var submitted bool
		submitted, primary = out.applyGroup(ctx, client, named, out.Items[completed:end])
		if submitted {
			recheck = completed
		}
		if primary != nil {
			break
		}
		completed = end
	}
	// Each submitted group got a fresh readback. Only rows observed before
	// the last submission need a second reconciliation, even after failure.
	if recheck > 0 {
		final := named.forPlan(ctx, editSelectors(out.Items[:recheck]))
		for i := range out.Items[:recheck] {
			if failure := out.verifyEdit(ctx, final, &out.Items[i]); primary == nil {
				primary = failure
			}
		}
	}
	if primary != nil {
		out.Help = []string{primary.CorrectiveAction}
		for _, row := range out.Items {
			if row.Status == "verified" || row.Status == "unchanged" {
				primary.Completed = append(primary.Completed, fmt.Sprintf("%d: %s", row.Index, row.Op))
			}
		}
		return out, primary
	}
	return out, nil
}

func (out EditOutput) applyGroup(ctx context.Context, client TDSEditor, named editObservations, group []EditItem) (bool, *errs.Error) {
	fresh := named.forPlan(ctx, editSelectors(group))
	var submitted []*EditItem
	var elements []value.TDSElement
	for i := range group {
		row := &group[i]
		before, _, err := fresh.observe(ctx, row.Target)
		if err != nil || before != row.Before && (row.ExpectedAfterRole == nil || before != *row.ExpectedAfterRole) {
			row.Observed = &before
			row.Status = "stale"
			return false, out.failure(*row, "Fresh pre-write observation differs or is unavailable.", err, errs.PhaseValidation, errs.OutcomeNotAttempted)
		}
		if failure := out.checkRoleDependency(ctx, fresh, row); failure != nil {
			return false, failure
		}
		if row.Action == "check_after_role" {
			row.Action = "update"
			if before == row.Intended {
				row.Action = "unchanged"
			}
		}
		if row.Action == "unchanged" {
			row.RequestGroup = 0
			row.Status = "unchanged"
			row.Observed = &before
			continue
		}
		if before != row.Before {
			row.BeforeSubmission = &before
		}
		elements = append(elements, elementForEdit(*row))
		submitted = append(submitted, row)
	}
	if len(submitted) == 0 {
		return false, nil
	}
	receipt, failures, submitErr := client.EditTDSElements(ctx, out.WorkCopyLUID, submitted[0].Action, elements)
	byElement := map[[2]string]*value.TDSStatus{}
	for _, f := range failures {
		byElement[[2]string{f.ElementType, f.Name}] = &f.Status
	}
	for _, row := range submitted {
		row.Eligibility = receipt.Eligibility
		row.Submission = receipt.Status
		row.TableauRequestID = receipt.TableauRequestID
		row.Failure = byElement[[2]string{row.Target.ElementType, row.Target.Name}]
		if row.Failure == nil && len(submitted) == 1 {
			row.Failure = receipt.Failure
		}
	}
	if receipt.Status != "acknowledged" || submitErr != nil {
		attempted, failure := out.failedRequest(ctx, named, submitted, receipt, submitErr)
		if attempted {
			// Conditional and projected no-ops share no receipt. Their
			// pre-write values may have changed during this request.
			for i := range group {
				row := &group[i]
				if row.Status == "unchanged" {
					out.verifyEdit(ctx, named, row)
				}
			}
		}
		return attempted, failure
	}
	// Conditional type edits that became no-ops also need verification if
	// another element in this group was submitted after their pre-write read.
	readback := named.forPlan(ctx, editSelectors(group))
	var primary *errs.Error
	for i := range group {
		if failure := out.verifyEdit(ctx, readback, &group[i]); primary == nil {
			primary = failure
		}
	}
	return true, primary
}

func (out EditOutput) verifyEdit(ctx context.Context, scope editObservations, row *EditItem) *errs.Error {
	previous := row.Observed
	observed, _, err := scope.observe(ctx, row.Target)
	row.Observed = &observed
	if err == nil && observed == row.Intended {
		if row.Submission == "acknowledged" {
			row.Status = "verified"
		}
		return nil
	}
	row.Status = "unverified"
	row.PreviouslyVerified = previous
	summary := "The intended value could not be verified after the edit."
	outcome := errs.OutcomeConfirmed
	if row.Submission == "" {
		outcome = errs.OutcomeNotAttempted
	} else if previous == nil && err == nil && observed.Presence != "unknown" {
		row.Status = "not_applied"
		summary = "Tableau acknowledged the edit. The requested value was not applied."
	}
	return out.failure(*row, summary, err, errs.PhaseVerification, outcome)
}

// Recheck the companion property on both sides of a planned role change. A
// type drift before the role write must not be masked by the provider's reset.
func (out EditOutput) checkRoleDependency(ctx context.Context, fresh editObservations, row *EditItem) *errs.Error {
	var companionProperty string
	switch {
	case row.Target.Property == "role" && row.Action != "unchanged":
		companionProperty = "type"
	case row.Target.Property == "type":
		companionProperty = "role"
	default:
		return nil
	}
	for i := range out.Items {
		other := &out.Items[i]
		if other.Target.Name != row.Target.Name || other.Target.Property != companionProperty {
			continue
		}
		expected := other.Before
		if companionProperty == "role" {
			expected = other.Intended
		}
		current, _, err := fresh.observe(ctx, other.Target)
		if err != nil || current != expected {
			if companionProperty == "role" {
				other.PreviouslyVerified = other.Observed
				other.Observed = &current
				other.Status = "unverified"
				row.Status = "stale"
				return out.failure(*row, "The column role changed or could not be verified before submitting the dependent type.", err, errs.PhaseValidation, errs.OutcomeNotAttempted)
			}
			other.Observed = &current
			other.Status = "stale"
			return out.failure(*other, "The column type changed or could not be verified before submitting its role.", err, errs.PhaseValidation, errs.OutcomeNotAttempted)
		}
	}
	return nil
}

func (out EditOutput) failedRequest(ctx context.Context, named editObservations, rows []*EditItem, receipt value.TDSReceipt, submitErr error) (bool, *errs.Error) {
	status := "unknown"
	summary := "The effect of this submission is uncertain. Review the current values."
	phase, outcome := errs.PhaseSubmission, errs.OutcomeUnknown
	switch receipt.Status {
	case "rejected":
		status, outcome = "rejected", errs.OutcomeNotApplied
		summary = "Tableau rejected the request without applying any of its edits."
	case "not_attempted":
		status, phase, outcome = "unattempted", errs.PhaseSetup, errs.OutcomeNotAttempted
		summary = "The edit request was not submitted."
	}
	first := rows[0]
	unchanged := true
	for _, row := range rows {
		if first.Failure == nil && row.Failure != nil {
			first = row
		}
		// Diagnose each element independently. Never replay a rejected batch
		// or infer a mutation outcome from a lost response and a later read.
		if status != "unattempted" {
			observed, _, err := named.observe(ctx, row.Target)
			row.Observed = &observed
			before := row.Before
			if row.BeforeSubmission != nil {
				before = *row.BeforeSubmission
			}
			if err != nil || observed != before {
				unchanged = false
			}
			submitErr = errors.Join(submitErr, err)
		}
	}
	if len(rows) > 1 && status == "rejected" && !unchanged {
		status, outcome = "unknown", errs.OutcomeUnknown
		summary = "Tableau rejected the request. Fresh observations could not confirm that every value remained unchanged."
	}
	for _, row := range rows {
		row.Status = status
	}
	failure := out.failure(*first, summary, submitErr, phase, outcome)
	if len(rows) > 1 && first.Failure == nil {
		failure.Operation = "datasource.apply-changes"
		failure.Selector = ""
		failure.Failed = fmt.Sprintf("request group %d", first.RequestGroup)
	}
	return status != "unattempted", failure
}
