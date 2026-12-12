package labelcategory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type UpdateInput struct {
	Environment, Site    string
	Name                 string
	NewName, Description *string
}
type UpdateReader interface {
	GetLabelCategory(context.Context, string) (value.LabelCategory, error)
}
type UpdateWriter interface {
	UpdateLabelCategory(context.Context, string, value.LabelCategory) (value.LabelCategory, error)
}

type WritePlan struct {
	Mode        string               `json:"mode"`
	Operation   string               `json:"operation"`
	Environment string               `json:"environment"`
	Site        string               `json:"site"`
	Name        string               `json:"name"`
	Before      *value.LabelCategory `json:"before,omitempty"`
	Desired     value.LabelCategory  `json:"desired"`
	NoOp        bool                 `json:"no_op"`
	Effect      string               `json:"effect"`
}
type WriteResult struct {
	Status    string              `json:"status"`
	Item      value.LabelCategory `json:"item"`
	Completed []string            `json:"completed,omitempty"`
}
type WriteOutput struct {
	Plan   WritePlan    `json:"plan"`
	Result *WriteResult `json:"result,omitempty"`
}

func (o WriteOutput) CompactOutput() any { return o }
func (o WriteOutput) FullOutput() any    { return o }
func ValidateUpdateInput(in UpdateInput) error {
	if !validName(in.Name) {
		return updateUsage("--name must contain 1 to 128 characters without surrounding whitespace, line breaks or NUL")
	}
	if in.NewName == nil && in.Description == nil {
		return updateUsage("supply a new name or description")
	}
	if in.NewName != nil && *in.NewName != in.Name {
		if !validName(*in.NewName) {
			return updateUsage("--new-name must contain 1 to 128 characters without surrounding whitespace, line breaks or NUL")
		}
		if reservedName(*in.NewName) {
			return updateUsage(reservedNameAdvice)
		}
	}
	if in.Description != nil && !validDescription(*in.Description) {
		return updateUsage("description must contain 1 to 500 characters")
	}
	return nil
}
func Update(ctx context.Context, reader UpdateReader, writer UpdateWriter, in UpdateInput, preview bool) (WriteOutput, error) {
	out := WriteOutput{Plan: WritePlan{Mode: "perform", Operation: "admin.label.category.update", Environment: in.Environment, Site: in.Site, Name: in.Name, Effect: "Updates the selected category definition; all uses reference that shared definition."}}
	if preview {
		out.Plan.Mode = "preview"
	}
	before, err := reader.GetLabelCategory(ctx, in.Name)
	if err != nil {
		return out, out.Plan.failure("read", errs.OutcomeNotAttempted, err)
	}
	out.Plan.Before = &before
	desired := before
	if in.NewName != nil {
		desired.Name = *in.NewName
	}
	if in.Description != nil {
		desired.Description = *in.Description
	}
	out.Plan.Desired = desired
	out.Plan.NoOp = equal(before, desired)
	if !out.Plan.NoOp && in.Description == nil && !validDescription(desired.Description) {
		failure := out.Plan.failure("description", errs.OutcomeNotAttempted, fmt.Errorf("the current description cannot be used for a rename"))
		failure.CorrectiveAction = "Supply --description with 1 to 500 characters and preview the rename."
		return out, failure
	}
	if preview {
		return out, nil
	}
	if out.Plan.NoOp {
		out.Result = &WriteResult{Status: "unchanged", Item: before}
		return out, nil
	}
	current, err := reader.GetLabelCategory(ctx, in.Name)
	if err != nil {
		return out, out.Plan.failure("recheck", errs.OutcomeNotAttempted, err)
	}
	if !equal(before, current) {
		return out, out.Plan.failure("conflict", errs.OutcomeNotAttempted, fmt.Errorf("label category changed after its baseline was read"))
	}
	saved, err := writer.UpdateLabelCategory(ctx, in.Name, desired)
	return out.finishWrite(ctx, reader, saved, err, "updated")
}

func (out WriteOutput) finishWrite(ctx context.Context, reader UpdateReader, saved value.LabelCategory, err error, status string) (WriteOutput, error) {
	desired := out.Plan.Desired
	if err != nil {
		out.Result = &WriteResult{Item: saved}
		if acknowledged, ok := errors.AsType[interface {
			error
			WriteAcknowledged() bool
		}](err); ok && acknowledged.WriteAcknowledged() {
			out.Result.Status = "verification_pending"
			out.Result.Completed = []string{"definition_write"}
			return out, out.Plan.failure("verification", errs.OutcomeConfirmed, err)
		}
		failure := errs.MutationFailure(*out.Plan.failure("submission", errs.OutcomeUnknown, err), "")
		if failure.Outcome == errs.OutcomeNotApplied {
			failure.CorrectiveAction = "Review the Tableau rejection and correct its cause before retrying the label definition change."
		}
		out.Result.Status = string(failure.Outcome)
		return out, failure
	}
	out.Result = &WriteResult{Status: "verification_pending", Item: saved, Completed: []string{"definition_write"}}
	verified, err := reader.GetLabelCategory(ctx, desired.Name)
	if err != nil {
		return out, out.Plan.failure("verification", errs.OutcomeConfirmed, err)
	}
	if !equal(verified, desired) {
		return out, out.Plan.failure("verification", errs.OutcomeConfirmed, fmt.Errorf("readback differs from the acknowledged definition"))
	}
	out.Result.Status = status
	out.Result.Item = verified
	return out, nil
}
func equal(a, b value.LabelCategory) bool {
	return a.Name == b.Name && a.Description == b.Description
}
func validName(s string) bool {
	return strings.TrimSpace(s) == s && s != "" && !strings.ContainsAny(s, "\x00\r\n") && utf8.RuneCountInString(s) <= 128
}

const reservedNameAdvice = "Choose a name distinct from certification, warning and sensitivity even after ignoring case, spaces, dashes and underscores."

// Only the built-in name check ignores separators. Custom names stay exact.
func reservedName(name string) bool {
	key := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(name)
	switch strings.ToLower(key) {
	case "certification", "warning", "sensitivity":
		return true
	}
	return false
}
func validDescription(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 500
}
func updateUsage(s string) error {
	return &errs.Error{ID: "admin.label.category.update.usage", Kind: errs.KindUsage, Operation: "admin.label.category.update", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Correct the shared label definition and preview its changes."}
}
func (plan WritePlan) failure(step string, outcome errs.Outcome, cause error) *errs.Error {
	phase := errs.PhaseValidation
	if outcome == errs.OutcomeUnknown {
		phase = errs.PhaseSubmission
	}
	if step == "verification" {
		phase = errs.PhaseVerification
	}
	summary := "Label category update failed."
	if plan.Operation == "admin.label.category.create" {
		summary = "Label category create failed."
	}
	return &errs.Error{ID: plan.Operation + "." + step, Kind: errs.KindOperation, Operation: plan.Operation, Environment: plan.Environment, Site: plan.Site, Resource: plan.Name, Summary: summary, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: "Inspect the exact label definition before retrying; preserve any acknowledged write.", Phase: phase, Outcome: outcome, TableauRequestID: errs.TableauRequestID(cause)}
}
