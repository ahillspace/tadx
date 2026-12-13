package contentlabel

import (
	"context"
	"fmt"
	"strings"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type DeleteInput struct {
	Environment, Site, ID, Type, TargetID string
}
type DeleteReader interface {
	GetLabel(context.Context, string) (value.ContentLabel, error)
	GetLabelValue(context.Context, string) (value.LabelValue, error)
}
type DeleteWriter interface {
	DeleteLabel(context.Context, string) (status string, err error)
}
type DeleteOutput struct {
	Mode        string              `json:"mode"`
	Operation   string              `json:"operation"`
	Environment string              `json:"environment"`
	Site        string              `json:"site"`
	Item        *value.ContentLabel `json:"item,omitempty"`
	Status      string              `json:"status"`
}

func (o DeleteOutput) CompactOutput() any { return o }
func (o DeleteOutput) FullOutput() any    { return o }
func ValidateDeleteInput(in DeleteInput) error {
	if strings.TrimSpace(in.ID) == "" || strings.TrimSpace(in.ID) != in.ID {
		return deleteUsage("an exact attachment --id is required")
	}
	if (in.Type == "") != (in.TargetID == "") {
		return deleteUsage("--type and --target-id must be supplied together")
	}
	if in.Type != "" && !supportedKind(in.Type) {
		return deleteUsage("labels support database, table, column, datasource, or flow")
	}
	if strings.TrimSpace(in.TargetID) != in.TargetID {
		return deleteUsage("related asset ID must be exact")
	}
	return nil
}
func Delete(ctx context.Context, reader DeleteReader, writer DeleteWriter, in DeleteInput, preview bool) (DeleteOutput, error) {
	out := DeleteOutput{Mode: "perform", Operation: "content.label.delete", Environment: in.Environment, Site: in.Site, Status: "not_attempted"}
	if preview {
		out.Mode = "preview"
	}
	if reader == nil {
		return out, deleteUsage("label delete reader is not configured")
	}
	v, e := reader.GetLabel(ctx, in.ID)
	if e != nil {
		return out, deleteFailure(in, "read", e)
	}
	v.Type = value.CanonicalContentType(v.Type)
	if v.LUID != in.ID || v.TargetLUID == "" || !supportedKind(v.Type) || (in.Type != "" && (v.Type != in.Type || v.TargetLUID != in.TargetID)) {
		return out, deleteFailure(in, "identity", fmt.Errorf("label identity mismatch: requested attachment=%q type=%q target=%q, returned attachment=%q type=%q target=%q", in.ID, in.Type, in.TargetID, v.LUID, v.Type, v.TargetLUID))
	}
	out.Item = &v
	definition, e := reader.GetLabelValue(ctx, v.Value)
	if e != nil {
		return out, deleteFailure(in, "value", e)
	}
	if definition.Name != v.Value || definition.Internal {
		return out, deleteFailure(in, "value", fmt.Errorf("system-managed or mismatched label value cannot be deleted here"))
	}
	if preview {
		out.Status = "planned"
		return out, nil
	}
	if writer == nil {
		return out, deleteUsage("label delete writer is not configured")
	}
	current, e := reader.GetLabel(ctx, in.ID)
	if e != nil {
		return out, deleteFailure(in, "recheck", e)
	}
	if current != v {
		return out, deleteFailure(in, "conflict", fmt.Errorf("label changed since baseline read"))
	}
	if status, err := writer.DeleteLabel(ctx, in.ID); err != nil {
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
	return &errs.Error{ID: "content.label.delete.usage", Kind: errs.KindUsage, Operation: "content.label.delete", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Select an exact label attachment ID and preview deletion."}
}
func deleteFailure(in DeleteInput, step string, cause error) *errs.Error {
	return &errs.Error{
		ID: "content.label.delete." + step, Kind: errs.KindOperation, Operation: "content.label.delete",
		Environment: in.Environment, Site: in.Site, Resource: in.ID,
		Summary: "Label deletion failed.", Cause: cause, Retryable: errs.Bool(false),
		CorrectiveAction: "Inspect the attachment before retrying deletion.",
		Phase:            errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, TableauRequestID: errs.TableauRequestID(cause),
	}
}
