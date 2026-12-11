package labelvalue

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type deleteDeleteStub struct {
	writes           int
	writeErr         bool
	internal         bool
	reads            int
	missing, changed bool
}

func (s *deleteDeleteStub) GetLabelValue(context.Context, string) (value.LabelValue, error) {
	s.reads++
	if s.missing {
		return value.LabelValue{}, errors.New("missing")
	}
	item := value.LabelValue{Name: "Definition", BuiltIn: true, Internal: s.internal}
	if s.changed && s.reads > 1 {
		item.Description = "new"
	}
	return item, nil
}

func (s *deleteDeleteStub) DeleteLabelValue(context.Context, string) (string, error) {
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
	if s.reads != 1 || !strings.Contains(out.Effect, "if customized") || !strings.Contains(out.Effect, "rejects") {
		t.Fatalf("built-in preview: reads=%d effect=%q", s.reads, out.Effect)
	}
	out, e = Delete(t.Context(), s, s, in, false)
	if e != nil || s.writes != 1 || out.Mode != "perform" || out.Status != "reset" {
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
		{"value", "preview"}, {"value", "perform"},
		{"conflict", "perform"},
	} {
		t.Run(tc.step+"/"+tc.mode, func(t *testing.T) {
			s := &deleteDeleteStub{missing: tc.step == "read", internal: tc.step == "value", changed: tc.step == "conflict"}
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
