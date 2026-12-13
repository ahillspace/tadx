package contentlabel_test

import (
	"context"
	"errors"
	"github.com/ahillspace/tadx/actions/contentlabel"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
	"testing"
)

type labelStub struct {
	item                  value.ContentLabel
	writes                int
	readbackErr, conflict bool
	reads                 int
	internal              bool
	writeErr              error
}

func (s *labelStub) GetLabel(context.Context, string) (value.ContentLabel, error) {
	s.reads++
	if s.writes > 0 && s.readbackErr {
		return value.ContentLabel{}, errors.New("readback unavailable")
	}
	v := s.item
	if s.conflict && s.reads > 1 {
		v.Message = "concurrent change"
	}
	return v, nil
}
func (s *labelStub) GetLabels(context.Context, value.LabelTarget, []string) ([]value.ContentLabel, error) {
	if s.item.LUID == "" {
		return nil, nil
	}
	return []value.ContentLabel{s.item}, nil
}
func (s *labelStub) GetLabelValue(_ context.Context, n string) (value.LabelValue, error) {
	return value.LabelValue{Name: n, Internal: s.internal, ElevatedDefault: true}, nil
}
func (s *labelStub) SetLabel(_ context.Context, target value.LabelTarget, u value.LabelUpdate) (value.ContentLabel, error) {
	s.writes++
	if _, rejected := s.writeErr.(interface{ HTTPStatus() int }); rejected {
		return value.ContentLabel{}, s.writeErr
	}
	s.item = value.ContentLabel{LUID: "label-1", Type: target.Type, TargetLUID: target.LUID, Value: u.Value, Message: u.Message, Active: u.Active, Elevated: u.Elevated}
	return s.item, s.writeErr
}
func (s *labelStub) UpdateLabel(ctx context.Context, _ string, u value.LabelUpdate) (value.ContentLabel, error) {
	return s.SetLabel(ctx, value.LabelTarget{Type: s.item.Type, LUID: s.item.TargetLUID}, u)
}
func fixture() *labelStub {
	return &labelStub{item: value.ContentLabel{LUID: "label-1", Type: "table", TargetLUID: "table-1", Value: "Warning", Message: "old", Active: true, Elevated: true}}
}

type acknowledgedWriteError struct{}

func (acknowledgedWriteError) Error() string           { return "Write acknowledged but response invalid" }
func (acknowledgedWriteError) WriteAcknowledged() bool { return true }

func TestWriteResponseFailureDistinguishesAcknowledgementFromTransport(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		s := fixture()
		s.writeErr = errors.New("connection lost")
		if confirmed {
			s.writeErr = acknowledgedWriteError{}
		}
		msg := "new"
		out, e := contentlabel.Update(context.Background(), s, s, contentlabel.UpdateInput{Environment: "test", ID: "label-1", Message: &msg}, false)
		var classified *errs.Error
		if !errors.As(e, &classified) || out.Result == nil || s.writes != 1 {
			t.Fatalf("missing outcome: %+v %v", out, e)
		}
		want := errs.OutcomeUnknown
		status := "unknown"
		if confirmed {
			want = errs.OutcomeConfirmed
			status = "verification_pending"
		}
		if classified.Outcome != want || out.Result.Status != status {
			t.Fatalf("confirmed=%v: %+v %v", confirmed, out, e)
		}
	}
}

func TestPreviewPreservesOmittedFlagsAndExplicitClear(t *testing.T) {
	s := fixture()
	empty := ""
	in := contentlabel.UpdateInput{Environment: "test", ID: "label-1", Message: &empty}
	out, e := contentlabel.Update(context.Background(), s, s, in, true)
	if e != nil || s.writes != 0 || out.Plan.Desired.Message != "" || !out.Plan.Desired.Active || !out.Plan.Desired.Elevated {
		t.Fatalf("preview: %+v %v", out, e)
	}
}
func TestAcknowledgedWriteSurvivesReadbackFailure(t *testing.T) {
	s := fixture()
	s.readbackErr = true
	msg := "new"
	out, e := contentlabel.Update(context.Background(), s, s, contentlabel.UpdateInput{Environment: "test", ID: "label-1", Message: &msg}, false)
	var classified *errs.Error
	if !errors.As(e, &classified) || classified.Outcome != errs.OutcomeConfirmed || out.Result == nil || out.Result.Item.LUID != "label-1" || s.writes != 1 {
		t.Fatalf("receipt: %+v %v", out, e)
	}
}
func TestConflictAndSystemManagedValueNeverWrite(t *testing.T) {
	for _, mode := range []string{"conflict", "internal"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture()
			s.conflict = mode == "conflict"
			s.internal = mode == "internal"
			msg := "new"
			_, e := contentlabel.Update(context.Background(), s, s, contentlabel.UpdateInput{Environment: "test", ID: "label-1", Message: &msg}, false)
			if e == nil || s.writes != 0 {
				t.Fatalf("unsafe write: %v", e)
			}
		})
	}
}
func TestNewAttachmentDefaults(t *testing.T) {
	s := &labelStub{}
	name := "Warning"
	in := contentlabel.UpdateInput{Environment: "test", Type: "table", TargetID: "table-1", Value: &name}
	out, e := contentlabel.Update(context.Background(), s, s, in, false)
	if e != nil || out.Result == nil || !out.Result.Item.Active || !out.Result.Item.Elevated {
		t.Fatalf("create: %+v %v", out, e)
	}
}

type labelRejection struct{}

func (labelRejection) Error() string   { return "forbidden" }
func (labelRejection) HTTPStatus() int { return 403 }

type incompleteLabelRejection struct{ labelRejection }

func (incompleteLabelRejection) IncompleteResponse() {}

func TestLabelWriteRejection(t *testing.T) {
	name, msg := "Warning", "new"
	for _, in := range []contentlabel.UpdateInput{
		{Environment: "test", Type: "table", TargetID: "table-1", Value: &name},
		{Environment: "test", ID: "label-1", Message: &msg},
	} {
		for cause, want := range map[error]errs.Outcome{labelRejection{}: errs.OutcomeNotApplied, incompleteLabelRejection{}: errs.OutcomeUnknown} {
			s := fixture()
			if in.ID == "" {
				s.item = value.ContentLabel{}
			}
			s.writeErr = cause
			out, err := contentlabel.Update(context.Background(), s, s, in, false)
			var failure *errs.Error
			if !errors.As(err, &failure) || failure.Phase != errs.PhaseSubmission || failure.Outcome != want || s.writes != 1 || out.Result == nil || out.Result.Status != string(want) || len(out.Result.Completed) != 0 {
				t.Errorf("id=%q want=%s result=%+v failure=%+v", in.ID, want, out.Result, failure)
			}
		}
	}
}
