package contentlabel_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ahillspace/tadx/actions/contentlabel"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type deleteStub struct {
	writes           int
	writeErr         bool
	internal         bool
	reads            int
	missing, changed bool
}

func (s *deleteStub) GetLabel(context.Context, string) (value.ContentLabel, error) {
	s.reads++
	if s.missing {
		return value.ContentLabel{}, errors.New("missing")
	}
	item := value.ContentLabel{LUID: "label-1", Type: "table", TargetLUID: "table-1", Value: "Warning"}
	if s.changed && s.reads > 1 {
		item.Message = "new"
	}
	return item, nil
}
func (s *deleteStub) GetLabelValue(_ context.Context, n string) (value.LabelValue, error) {
	return value.LabelValue{Name: n, Internal: s.internal}, nil
}

func (s *deleteStub) DeleteLabel(context.Context, string) (string, error) {
	s.writes++
	if s.writeErr {
		return "unknown", errors.New("connection lost")
	}
	return "succeeded", nil
}
func TestPreviewPerformAndUnknownSubmission(t *testing.T) {
	in := contentlabel.DeleteInput{Environment: "test", ID: "label-1"}
	s := &deleteStub{}
	out, e := contentlabel.Delete(context.Background(), s, s, in, true)
	if e != nil || s.writes != 0 || out.Mode != "preview" || out.Status != "planned" {
		t.Fatalf("preview: %+v %v", out, e)
	}
	out, e = contentlabel.Delete(context.Background(), s, s, in, false)
	if e != nil || s.writes != 1 || out.Mode != "perform" || out.Status != "deleted" {
		t.Fatalf("delete: %+v %v", out, e)
	}
	s.writeErr = true
	out, e = contentlabel.Delete(context.Background(), s, s, in, false)
	var classified *errs.Error
	if !errors.As(e, &classified) || classified.Outcome != errs.OutcomeUnknown || out.Status != "unknown" {
		t.Fatalf("unknown: %+v %v", out, e)
	}
}
func TestInvalidInputCannotWrite(t *testing.T) {
	s := &deleteStub{}
	if e := contentlabel.ValidateDeleteInput(contentlabel.DeleteInput{}); e == nil || s.writes != 0 {
		t.Fatal("invalid write")
	}
}

func TestDeleteValidationReceipts(t *testing.T) {
	in := contentlabel.DeleteInput{ID: "label-1"}
	for _, tc := range []struct {
		step, mode string
	}{
		{"read", "preview"}, {"read", "perform"},
		{"value", "preview"}, {"value", "perform"},
		{"conflict", "perform"},
	} {
		t.Run(tc.step+"/"+tc.mode, func(t *testing.T) {
			s := &deleteStub{missing: tc.step == "read", internal: tc.step == "value", changed: tc.step == "conflict"}
			out, err := contentlabel.Delete(t.Context(), s, s, in, tc.mode == "preview")
			if err == nil || s.writes != 0 || out.Mode != tc.mode || out.Status != "not_attempted" {
				t.Fatalf("out=%+v err=%v writes=%d", out, err, s.writes)
			}
			failure := errs.Structure(err).Error
			if failure.ID != out.Operation+"."+tc.step || failure.Phase != errs.PhaseValidation || failure.Outcome != errs.OutcomeNotAttempted {
				t.Fatalf("failure=%+v", failure)
			}
			if s.missing {
				if out.Item != nil {
					t.Fatalf("unobserved item: %+v", out)
				}
			} else if out.Item == nil || out.Item.LUID != in.ID || out.Item.Message != "" {
				t.Fatalf("missing baseline: %+v", out.Item)
			}
		})
	}
}
