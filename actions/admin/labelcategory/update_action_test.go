package labelcategory

import (
	"context"
	"errors"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type updateDefinitionStub struct {
	item        value.LabelCategory
	writes      int
	readbackErr bool
}

func (s *updateDefinitionStub) ListLabelCategories(context.Context) ([]value.LabelCategory, error) {
	if s.item.Name == "" {
		return nil, nil
	}
	return []value.LabelCategory{s.item}, nil
}
func (s *updateDefinitionStub) GetLabelCategory(context.Context, string) (value.LabelCategory, error) {
	if s.writes > 0 && s.readbackErr {
		return value.LabelCategory{}, errors.New("readback unavailable")
	}
	return s.item, nil
}
func (s *updateDefinitionStub) UpdateLabelCategory(_ context.Context, _ string, v value.LabelCategory) (value.LabelCategory, error) {
	s.writes++
	s.item = v
	return v, nil
}
func TestUpdatePreviewAndConfirmedReceipt(t *testing.T) {
	for _, preview := range []bool{true, false} {
		s := &updateDefinitionStub{item: value.LabelCategory{Name: "Definition", Description: "old"}, readbackErr: true}
		description := "new"
		in := UpdateInput{Environment: "test", Name: "Definition", Description: &description}
		out, e := Update(t.Context(), s, s, in, preview)
		if preview {
			if e != nil || s.writes != 0 || out.Result != nil {
				t.Fatalf("preview: %+v %v", out, e)
			}
		} else {
			var classified *errs.Error
			if !errors.As(e, &classified) || classified.Outcome != errs.OutcomeConfirmed || out.Result == nil || out.Result.Item.Name != "Definition" || s.writes != 1 {
				t.Fatalf("receipt: %+v %v", out, e)
			}
		}
	}
}
func TestUpdateValidation(t *testing.T) {
	s := &updateDefinitionStub{}
	if e := ValidateUpdateInput(UpdateInput{}); e == nil || s.writes != 0 {
		t.Fatal("invalid input accepted")
	}
}

func TestUpdateRenameDescription(t *testing.T) {
	for _, preview := range []bool{true, false} {
		for _, tc := range []struct {
			name, oldDescription, newName string
			repair                        *string
			want                          string
		}{
			{"unchanged legacy", "", "Legacy", nil, ""},
			{"preserve valid", "Meaning", "New", nil, "Meaning"},
			{"repair legacy", "", "New", new("Reviewed"), "Reviewed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stub := &updateDefinitionStub{item: value.LabelCategory{Name: "Legacy", Description: tc.oldDescription}}
				in := UpdateInput{Name: "Legacy", NewName: &tc.newName, Description: tc.repair}
				out, err := Update(t.Context(), stub, stub, in, preview)
				want := value.LabelCategory{Name: tc.newName, Description: tc.want}
				if err != nil || out.Plan.Desired != want || out.Plan.NoOp != (tc.newName == "Legacy") {
					t.Fatalf("preview=%v out=%+v err=%v", preview, out, err)
				}
				if preview {
					if stub.writes != 0 || out.Result != nil {
						t.Fatalf("preview wrote: %+v", out)
					}
					return
				}
				status, writes := "updated", 1
				if out.Plan.NoOp {
					status, writes = "unchanged", 0
				}
				if stub.writes != writes || out.Result == nil || out.Result.Status != status || out.Result.Item != want {
					t.Fatalf("writes=%d result=%+v", stub.writes, out.Result)
				}
			})
		}
	}
}

func TestUpdateReservedDestinations(t *testing.T) {
	for _, name := range []string{"Certi-fication", "WARNING", "sen_sitivity", "Warn ing"} {
		if err := ValidateUpdateInput(UpdateInput{Name: "Legacy", NewName: &name}); err == nil {
			t.Errorf("accepted reserved rename to %q", name)
		}
	}
	for _, in := range []UpdateInput{
		{Name: "warning", NewName: new("warning")},
		{Name: "sensitivity", Description: new("Reviewed")},
		{Name: "Legacy", NewName: new("Warning Signs")},
	} {
		if err := ValidateUpdateInput(in); err != nil {
			t.Errorf("rejected %+v: %v", in, err)
		}
	}
}
