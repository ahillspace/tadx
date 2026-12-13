package labelcategory

import (
	"context"
	"fmt"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type CreateInput struct {
	Environment, Site string
	Name, Description string
}
type CreateReader interface {
	ListLabelCategories(context.Context) ([]value.LabelCategory, error)
	GetLabelCategory(context.Context, string) (value.LabelCategory, error)
}
type CreateWriter interface {
	CreateLabelCategory(context.Context, value.LabelCategory) (value.LabelCategory, error)
}

func ValidateCreateInput(in CreateInput) error {
	if !validName(in.Name) {
		return createUsage("--name must contain 1 to 128 characters without surrounding whitespace, line breaks or NUL")
	}
	if !validDescription(in.Description) {
		return createUsage("description must contain 1 to 500 characters")
	}
	return nil
}
func Create(ctx context.Context, reader CreateReader, writer CreateWriter, in CreateInput, preview bool) (WriteOutput, error) {
	out := WriteOutput{Plan: WritePlan{Mode: "perform", Operation: "admin.label.category.create", Environment: in.Environment, Site: in.Site, Name: in.Name, Effect: "Creates a new shared category; an existing exact name is rejected."}}
	if preview {
		out.Plan.Mode = "preview"
	}
	before, err := createBaseline(ctx, reader, in)
	if err != nil {
		return out, out.Plan.failure("read", errs.OutcomeNotAttempted, err)
	}
	out.Plan.Before = before
	if before != nil {
		return out, out.Plan.failure("exists", errs.OutcomeNotAttempted, fmt.Errorf("category already exists; use update"))
	}
	if reservedName(in.Name) {
		failure := out.Plan.failure("reserved", errs.OutcomeNotAttempted, fmt.Errorf("category name matches a built-in Tableau category"))
		failure.CorrectiveAction = reservedNameAdvice
		return out, failure
	}
	desired := value.LabelCategory{Name: in.Name, Description: in.Description}
	out.Plan.Desired = desired
	if preview {
		return out, nil
	}
	current, err := createBaseline(ctx, reader, in)
	if err != nil {
		return out, out.Plan.failure("recheck", errs.OutcomeNotAttempted, err)
	}
	if current != nil {
		return out, out.Plan.failure("conflict", errs.OutcomeNotAttempted, fmt.Errorf("label category changed after its baseline was read"))
	}
	saved, err := writer.CreateLabelCategory(ctx, desired)
	return out.finishWrite(ctx, reader, saved, err, "created")
}
func createBaseline(ctx context.Context, reader CreateReader, in CreateInput) (*value.LabelCategory, error) {
	items, err := reader.ListLabelCategories(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range items {
		if v.Name == in.Name {
			copy := v
			return &copy, nil
		}
	}
	return nil, nil
}
func createUsage(s string) error {
	return &errs.Error{ID: "admin.label.category.create.usage", Kind: errs.KindUsage, Operation: "admin.label.category.create", Summary: s, Retryable: errs.Bool(false), CorrectiveAction: "Correct the shared label definition and preview its changes."}
}
