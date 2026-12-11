package labelcategory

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
	GetLabelCategory(context.Context, string) (value.LabelCategory, error)
	ListLabelValues(context.Context) ([]value.LabelValue, error)
}
type DeleteWriter interface {
	DeleteLabelCategory(context.Context, string) (status string, err error)
}

type DeleteOutput struct {
	Mode        string               `json:"mode"`
	Operation   string               `json:"operation"`
	Environment string               `json:"environment"`
	Site        string               `json:"site"`
	Item        *value.LabelCategory `json:"item,omitempty"`
	Status      string               `json:"status"`
	Effect      string               `json:"effect,omitempty"`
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
	out := DeleteOutput{Mode: "perform", Operation: "admin.label.category.delete", Environment: in.Environment, Site: in.Site, Status: "not_attempted"}
	if preview {
		out.Mode = "preview"
	}
	before, e := reader.GetLabelCategory(ctx, in.Name)
	if e != nil {
		return out, deleteFailure(in, "read", e)
	}
	out.Item = &before
	values, e := reader.ListLabelValues(ctx)
	if e != nil {
		return out, deleteFailure(in, "members", e)
	}
	for _, v := range values {
		if v.Category == in.Name {
			return out, deleteFailure(in, "members", fmt.Errorf("category still contains label values; resolve them before deletion"))
		}
	}
	out.Effect = "Delete this empty shared label category; Tableau enforces built-in restrictions."
	if preview {
		out.Status = "planned"
		return out, nil
	}
	current, e := reader.GetLabelCategory(ctx, in.Name)
	if e != nil {
		return out, deleteFailure(in, "recheck", e)
	}
	if current != before {
		return out, deleteFailure(in, "conflict", fmt.Errorf("definition changed since baseline read"))
	}
	if status, err := writer.DeleteLabelCategory(ctx, in.Name); err != nil {
		failure := errs.MutationFailure(*deleteFailure(in, "submission", err), status)
		if failure.Outcome == errs.OutcomeNotApplied {
			failure.CorrectiveAction = "Review the Tableau rejection and correct its cause before retrying deletion."
		}
		out.Status = string(failure.Outcome)
		return out, failure
	}
	out.Status = "deleted"
	return out, nil
}
func deleteUsage(s string) error {
	return &errs.Error{ID: "admin.label.category.delete.usage", Kind: errs.KindUsage, Operation: "admin.label.category.delete", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Select an exact shared label definition name and preview deletion."}
}
func deleteFailure(in DeleteInput, step string, cause error) *errs.Error {
	return &errs.Error{
		ID: "admin.label.category.delete." + step, Kind: errs.KindOperation, Operation: "admin.label.category.delete",
		Environment: in.Environment, Site: in.Site, Resource: in.Name,
		Summary: "Label category deletion failed.", Cause: cause, Retryable: errs.Bool(false),
		CorrectiveAction: "Inspect the shared definition and its uses before retrying deletion.",
		Phase:            errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, TableauRequestID: errs.TableauRequestID(cause),
	}
}
