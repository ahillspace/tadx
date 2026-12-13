package labelvalue

import (
	"context"
	"fmt"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type DeleteInput struct {
	Environment, Site, Name string
}
type DeleteReader interface {
	GetLabelValue(context.Context, string) (value.LabelValue, error)
}
type DeleteWriter interface {
	DeleteLabelValue(context.Context, string) (status string, err error)
}

type DeleteOutput struct {
	Mode        string            `json:"mode"`
	Operation   string            `json:"operation"`
	Environment string            `json:"environment"`
	Site        string            `json:"site"`
	Item        *value.LabelValue `json:"item,omitempty"`
	Status      string            `json:"status"`
	Effect      string            `json:"effect,omitempty"`
}

func (o DeleteOutput) CompactOutput() any { return o }
func (o DeleteOutput) FullOutput() any    { return o }
func ValidateDeleteInput(in DeleteInput) error {
	if !validName(in.Name) {
		return deleteUsage("an exact --name containing 1 to 128 characters is required")
	}
	return nil
}
func Delete(ctx context.Context, reader DeleteReader, writer DeleteWriter, in DeleteInput, preview bool) (DeleteOutput, error) {
	out := DeleteOutput{Mode: "perform", Operation: "admin.label.value.delete", Environment: in.Environment, Site: in.Site, Status: "not_attempted"}
	if preview {
		out.Mode = "preview"
	}
	before, e := reader.GetLabelValue(ctx, in.Name)
	if e != nil {
		return out, deleteFailure(in, "read", e)
	}
	out.Item = &before
	if before.Internal {
		return out, deleteFailure(in, "value", fmt.Errorf("system-managed label values cannot be deleted here"))
	}
	if before.BuiltIn {
		out.Effect = "Tableau resets the built-in description if customized. Otherwise Tableau rejects the deletion. Existing uses may change."
	} else {
		out.Effect = "Delete this shared label definition; existing uses may be affected."
	}
	if preview {
		out.Status = "planned"
		return out, nil
	}
	current, e := reader.GetLabelValue(ctx, in.Name)
	if e != nil {
		return out, deleteFailure(in, "recheck", e)
	}
	if current != before {
		return out, deleteFailure(in, "conflict", fmt.Errorf("definition changed since baseline read"))
	}
	if status, err := writer.DeleteLabelValue(ctx, in.Name); err != nil {
		failure := errs.MutationFailure(*deleteFailure(in, "submission", err), status)
		if failure.Outcome == errs.OutcomeNotApplied {
			failure.CorrectiveAction = "Review the Tableau rejection and correct its cause before retrying deletion."
		}
		out.Status = string(failure.Outcome)
		return out, failure
	}
	if before.BuiltIn {
		out.Status = "reset"
	} else {
		out.Status = "deleted"
	}
	return out, nil
}
func deleteUsage(s string) error {
	return &errs.Error{ID: "admin.label.value.delete.usage", Kind: errs.KindUsage, Operation: "admin.label.value.delete", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Select an exact shared label definition name and preview deletion."}
}
func deleteFailure(in DeleteInput, step string, cause error) *errs.Error {
	return &errs.Error{
		ID: "admin.label.value.delete." + step, Kind: errs.KindOperation, Operation: "admin.label.value.delete",
		Environment: in.Environment, Site: in.Site, Resource: in.Name,
		Summary: "Label value deletion failed.", Cause: cause, Retryable: errs.Bool(false),
		CorrectiveAction: "Inspect the shared definition and its uses before retrying deletion.",
		Phase:            errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, TableauRequestID: errs.TableauRequestID(cause),
	}
}
