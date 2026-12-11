package labelcategory

import (
	"context"
	"errors"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type deleteDeleteStub struct {
	writes           int
	writeErr         bool
	members          bool
	reads            int
	missing, changed bool
}

func (s *deleteDeleteStub) GetLabelCategory(context.Context, string) (value.LabelCategory, error) {
	s.reads++
	if s.missing {
		return value.LabelCategory{}, errors.New("missing")
	}
	item := value.LabelCategory{Name: "Definition"}
	if s.changed && s.reads > 1 {
		item.Description = "new"
	}
	return item, nil
}

func (s *deleteDeleteStub) ListLabelValues(context.Context) ([]value.LabelValue, error) {
	if s.members {
		return []value.LabelValue{{Name: "Member", Category: "Definition"}}, nil
	}
	return nil, nil
}
func (s *deleteDeleteStub) DeleteLabelCategory(context.Context, string) (string, error) {
	s.writes++
	if s.writeErr {
		return "unknown", errors.New("connection lost")
	}
	return "succeeded", nil
}
func TestDeletePreviewPerformAndUnknownSubmission(t *testing.T) {
	in := DeleteInput{Environment: "test", Name: "Definition"}
	s := &deleteDeleteStub{}
	out, e := Delete(t.Context(), s, s, in, true)
	if e != nil || s.writes != 0 || out.Mode != "preview" || out.Status != "planned" {
		t.Fatalf("preview: %+v %v", out, e)
	}
	out, e = Delete(t.Context(), s, s, in, false)
	if e != nil || s.writes != 1 || out.Mode != "perform" || out.Status != "deleted" {
		t.Fatalf("delete: %+v %v", out, e)
	}
	s.writeErr = true
	out, e = Delete(t.Context(), s, s, in, false)
	var classified *errs.Error
	if !errors.As(e, &classified) || classified.Outcome != errs.OutcomeUnknown || out.Status != "unknown" {
		t.Fatalf("unknown: %+v %v", out, e)
	}
}
func TestDeleteInvalidInputCannotWrite(t *testing.T) {
	s := &deleteDeleteStub{}
	if e := ValidateDeleteInput(DeleteInput{}); e == nil || s.writes != 0 {
		t.Fatal("invalid write")
	}
}

func TestDeleteValidationReceipts(t *testing.T) {
	in := DeleteInput{Name: "Definition"}
	for _, tc := range []struct {
		step, mode string
	}{
		{"read", "preview"}, {"read", "perform"},
		{"members", "preview"}, {"members", "perform"},
		{"conflict", "perform"},
	} {
		t.Run(tc.step+"/"+tc.mode, func(t *testing.T) {
			s := &deleteDeleteStub{missing: tc.step == "read", members: tc.step == "members", changed: tc.step == "conflict"}
			out, err := Delete(t.Context(), s, s, in, tc.mode == "preview")
			if err == nil || s.writes != 0 || out.Mode != tc.mode || out.Status != "not_attempted" {
				t.Fatalf("out=%+v err=%v writes=%d", out, err, s.writes)
			}
			failure := errs.Structure(err).Error
			if failure.ID != out.Operation+"."+tc.step || failure.Phase != errs.PhaseValidation || failure.Outcome != errs.OutcomeNotAttempted {
				t.Fatalf("failure=%+v", failure)
			}
			if s.missing {
				if out.Item != nil || out.Effect != "" {
					t.Fatalf("unobserved item: %+v", out)
				}
			} else if out.Item == nil || out.Item.Name != in.Name || out.Item.Description != "" {
				t.Fatalf("missing baseline: %+v", out.Item)
			}
		})
	}
}
