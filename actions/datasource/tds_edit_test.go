package datasource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

var editTarget = EditTarget{Server: "https://tableau.example.test", SiteLUID: "00000000-0000-4000-8000-000000000001", WorkCopyLUID: "00000000-0000-4000-8000-000000000002"}

type editFixture struct {
	values     map[string]value.TDSElement
	writes     []string
	reads      []string
	collection func(string) (value.TDSRead, error)
	afterWrite func()
	failWrite  bool
}

func (f *editFixture) ReadTDSElements(_ context.Context, _, _, kind, name string) (value.TDSRead, error) {
	f.reads = append(f.reads, kind+" "+name)
	if name == "" {
		if f.collection != nil {
			return f.collection(kind)
		}
		read := value.TDSRead{}
		for k, e := range f.values {
			if k == kind+e.Name {
				read.Elements = append(read.Elements, e)
			}
		}
		return read, nil
	}
	e, ok := f.values[kind+name]
	if !ok {
		return value.TDSRead{Absent: true}, nil
	}
	return value.TDSRead{Elements: []value.TDSElement{e}}, nil
}
func (f *editFixture) EditTDSElement(_ context.Context, _ string, verb string, e value.TDSElement) (value.TDSReceipt, error) {
	f.writes = append(f.writes, verb+" "+e.Name)
	if verb == "delete" {
		delete(f.values, e.ElementType+e.Name)
	} else {
		f.values[e.ElementType+e.Name] = e
	}
	if f.afterWrite != nil {
		f.afterWrite()
	}
	if f.failWrite {
		return value.TDSReceipt{Status: "unknown"}, errors.New("response lost")
	}
	return value.TDSReceipt{Status: "acknowledged", TableauRequestID: fmt.Sprintf("write-%d", len(f.writes))}, nil
}
func editFields(names ...string) *editFixture {
	f := &editFixture{values: map[string]value.TDSElement{}}
	for _, name := range names {
		f.values["Column"+name] = value.TDSElement{Name: name, Column: &value.TDSColumn{Caption: new(name)}}
	}
	return f
}
func TestTDSEditOrderedEffects(t *testing.T) {
	f := editFields("Sales", "Date")
	changes := []EditChange{{Op: "set-field-description", Field: "Sales", Description: "Amount"}, {Op: "set-field-description", Field: "Date", Description: "Placed on"}}
	preview, err := Edit(t.Context(), f, editTarget, "demo", changes, true, "")
	if err != nil || len(f.writes) > 0 || preview.PreviewToken == "" {
		t.Fatalf("preview %#v %v", preview, err)
	}
	f.afterWrite = func() {
		f.values["FieldDescriptionDate"] = value.TDSElement{Name: "Date", Description: new("competing edit")}
	}
	out, err := Edit(t.Context(), f, editTarget, "demo", changes, false, preview.PreviewToken)
	if err == nil || strings.Join(f.writes, ",") != "add Sales" || out.Items[0].Status != "verified" || out.Items[1].Status != "stale" {
		t.Fatalf("apply %#v writes %v err %v", out, f.writes, err)
	}
}
func TestTDSEditUnknownIsNeverReplayed(t *testing.T) {
	f := editFields("outside collection", "B")
	f.failWrite = true
	out, err := Edit(t.Context(), f, editTarget, "demo", []EditChange{{Op: "set-field-description", Field: "outside collection", Description: "value"}, {Op: "set-field-description", Field: "B", Description: "next"}}, false, "")
	if err == nil || len(f.writes) != 1 || out.Items[0].Status != "unknown" || out.Items[0].Observed.Value != "value" || out.Items[1].Status != "unattempted" || !strings.Contains(out.Help[0], "--field") {
		t.Fatalf("uncertainty %#v %v", out, err)
	}
}

func TestTDSEditMethodsAndReview(t *testing.T) {
	for _, tc := range []struct {
		change   EditChange
		previous *string
		want     string
	}{
		{EditChange{Op: "set-field-description", Field: "X", Description: "new"}, nil, "add"},
		{EditChange{Op: "set-field-description", Field: "X", Description: "new"}, new(""), "update"},
		{EditChange{Op: "set-table-description", Table: "X", Description: "new"}, nil, "add"},
		{EditChange{Op: "set-table-description", Table: "X", Description: "new"}, new(""), "update"},
		{EditChange{Op: "set-table-description", Table: "X", Description: "new"}, new("old"), "update"},
		{EditChange{Op: "set-table-description", Table: "X", Description: "new"}, new("new"), "unchanged"},
		{EditChange{Op: "remove-table-description", Table: "X"}, new("old"), "delete"},
		{EditChange{Op: "remove-field-description", Field: "X"}, new("old"), "delete"},
		{EditChange{Op: "remove-field-description", Field: "X"}, nil, "unchanged"},
		{EditChange{Op: "set-column-caption", Field: "X", Caption: "new"}, new("old"), "update"},
		{EditChange{Op: "set-column-type", Field: "X", Type: "NOMINAL"}, new("CONTINUOUS"), "update"},
		{EditChange{Op: "set-column-role", Field: "X", Role: "DIMENSION"}, new("MEASURE"), "update"},
	} {
		t.Run(tc.change.Op+"/"+tc.want, func(t *testing.T) {
			f := editFields("X")
			s := tc.change.Selector()
			if tc.previous != nil {
				if s.ElementType == "Column" {
					f.values["ColumnX"] = value.TDSElement{Name: "X", Column: &value.TDSColumn{Caption: new("old"), Role: new("MEASURE"), Type: new("CONTINUOUS")}}
				} else {
					f.values[s.ElementType+"X"] = value.TDSElement{Name: "X", Description: tc.previous}
				}
			}
			ops := []EditChange{tc.change}
			out, err := Edit(t.Context(), f, editTarget, "demo", ops, false, "")
			if err != nil || out.Items[0].Action != tc.want || out.Items[0].Status != "verified" && out.Items[0].Status != "unchanged" {
				t.Fatal(out, err)
			}
			n := 1
			if tc.want == "unchanged" {
				n = 0
			}
			if len(f.writes) != n {
				t.Fatal(f.writes)
			}
			review, err := ReviewEdits(t.Context(), f, editTarget, "demo", ops)
			if err != nil || review.Items[0].Status != "matched" || len(f.writes) != n {
				t.Fatal(review, err, f.writes)
			}
		})
	}
}
func TestTDSEditInitialStalenessAndMissingSuffix(t *testing.T) {
	f := editFields("X", "Y")
	changes := []EditChange{{Op: "set-field-description", Field: "X", Description: "next"}, {Op: "set-table-description", Table: "Y", Description: "next table"}}
	preview, err := Edit(t.Context(), f, editTarget, "demo", changes, true, "")
	if err != nil {
		t.Fatal(err)
	}
	f.values["FieldDescriptionX"] = value.TDSElement{Name: "X", Description: new("")}
	out, err := Edit(t.Context(), f, editTarget, "demo", changes, false, preview.PreviewToken)
	if err == nil || len(f.writes) != 0 {
		t.Fatal(out, err)
	}
	changes[1] = EditChange{Op: "set-field-description", Field: "Missing", Description: "new"}
	out, err = Edit(t.Context(), f, editTarget, "demo", changes, false, "")
	if err == nil || len(f.writes) != 0 || out.Items[1].Status != "unreadable" {
		t.Fatal(out, err)
	}
	f.values["TableDescriptionY"] = value.TDSElement{Name: "Y", Description: new("matches")}
	changes = []EditChange{{Op: "set-field-description", Field: "X", Description: "next"}, {Op: "set-table-description", Table: "Y", Description: "matches"}}
	review, err := ReviewEdits(t.Context(), f, editTarget, "demo", changes)
	if err == nil || review.Items[0].Status != "different" || review.Items[1].Status != "matched" {
		t.Fatal(review, err)
	}
}

type refusal struct {
	*editFixture
	status string
}

func (r refusal) EditTDSElement(_ context.Context, _ string, _ string, _ value.TDSElement) (value.TDSReceipt, error) {
	return value.TDSReceipt{Status: r.status, TableauRequestID: "request-1", Failure: &value.TDSStatus{Code: 403}}, errors.New("insufficient rights")
}
func TestTDSEditRejectionRetainsReceipt(t *testing.T) {
	for _, tc := range []struct{ wire, want string }{{"rejected", "rejected"}, {"not_attempted", "unattempted"}} {
		client := refusal{editFields("X", "Y"), tc.wire}
		out, err := Edit(t.Context(), client, editTarget, "test", []EditChange{{Op: "set-field-description", Field: "X", Description: "amount"}, {Op: "set-field-description", Field: "Y", Description: "later"}}, false, "")
		if err == nil || out.Items[0].Status != tc.want || out.Items[0].Failure.Code != 403 || out.Items[0].TableauRequestID != "request-1" || out.Items[1].Status != "unattempted" {
			t.Fatal(out, err)
		}
	}
}

func TestTDSEditRoleResetsEarlierType(t *testing.T) {
	for _, initialNoop := range []bool{false, true} {
		f := editFields("Sales")
		typ := "CONTINUOUS"
		if initialNoop {
			typ = "ORDINAL"
		}
		col := value.TDSColumn{Type: &typ, Role: new("MEASURE")}
		f.values["ColumnSales"] = value.TDSElement{Name: "Sales", Column: &col}
		f.afterWrite = func() {
			e := f.values["ColumnSales"]
			if e.Column.Role != nil {
				col.Role = e.Column.Role
				col.Type = new("NOMINAL")
			} else {
				col.Type = e.Column.Type
			}
			e.Column = &col
			f.values["ColumnSales"] = e
		}
		ops := []EditChange{{Op: "set-column-type", Field: "Sales", Type: "ORDINAL"}, {Op: "set-column-role", Field: "Sales", Role: "DIMENSION"}}
		out, err := Edit(t.Context(), f, editTarget, "demo", ops, false, "")
		if err == nil || out.Items[0].Status != "unverified" || out.Items[0].Observed.Value != "NOMINAL" || out.Items[1].Status != "verified" || out.Items[1].TableauRequestID == "" {
			t.Fatalf("initialNoop=%v out=%#v err=%v", initialNoop, out, err)
		}
		wantWrites := 2
		if initialNoop {
			wantWrites = 1
		}
		if len(f.writes) != wantWrites {
			t.Fatal(f.writes)
		}
		review, err := ReviewEdits(t.Context(), f, editTarget, "demo", ops)
		if err == nil || review.Items[0].Status != "different" || review.Items[1].Status != "matched" {
			t.Fatal(review, err)
		}
	}
}

func TestTDSRemovalMatchesClearedDescription(t *testing.T) {
	for _, change := range []EditChange{{Op: "remove-field-description", Field: "Sales"}, {Op: "remove-table-description", Table: "Sales"}} {
		f := editFields("Sales")
		key := change.Selector().ElementType + "Sales"
		f.values[key] = value.TDSElement{Name: "Sales", Description: new("old")}
		f.afterWrite = func() { f.values[key] = value.TDSElement{Name: "Sales", Description: new("")} }
		for _, status := range []string{"verified", "unchanged"} {
			out, err := Edit(t.Context(), f, editTarget, "demo", []EditChange{change}, false, "")
			if err != nil || out.Items[0].Status != status || *out.Items[0].Observed != (EditState{Presence: "present", Value: ""}) || len(f.writes) != 1 {
				t.Fatal(out, err, f.writes)
			}
		}
		review, err := ReviewEdits(t.Context(), f, editTarget, "demo", []EditChange{change})
		if err != nil || review.Items[0].Status != "matched" {
			t.Fatal(review, err)
		}
	}
}

func TestTDSColumnAuthoringTokens(t *testing.T) {
	for _, tc := range []struct {
		property  string
		good, bad []string
	}{
		{"type", []string{"CONTINUOUS", "ORDINAL", "NOMINAL"}, []string{"INTEGER", "FIELD_TYPE_STRING", "FIELD_TYPE_UNKNOWN", "continuous", "UNRECOGNIZED"}},
		{"role", []string{"DIMENSION", "MEASURE"}, []string{"FIELD_ROLE_DIMENSION", "FIELD_ROLE_UNKNOWN", "measure", "UNRECOGNIZED"}},
	} {
		for _, token := range append(tc.good, tc.bad...) {
			change := EditChange{Op: "set-column-" + tc.property, Field: "Sales"}
			if tc.property == "type" {
				change.Type = token
			} else {
				change.Role = token
			}
			if err := ValidateEditChanges([]EditChange{change}); (err == nil) != slices.Contains(tc.good, token) {
				t.Errorf("%s %q: %v", tc.property, token, err)
			}
		}
	}
}

func TestTDSMultiEditReadCounts(t *testing.T) {
	const n = 35
	f := editFields()
	var changes []EditChange
	for i := range n {
		name := fmt.Sprintf("field-%02d", i)
		f.values["Column"+name] = value.TDSElement{Name: name, Column: &value.TDSColumn{}}
		f.values["FieldDescription"+name] = value.TDSElement{Name: name, Description: new("old")}
		changes = append(changes, EditChange{Op: "set-field-description", Field: name, Description: "new"})
	}
	// The authoring projection is bounded by the selected names, even if the
	// complete provider collection is larger than a display page.
	for i := range 120 {
		name := fmt.Sprintf("unselected-%03d", i)
		f.values["Column"+name] = value.TDSElement{Name: name, Column: &value.TDSColumn{}}
		f.values["FieldDescription"+name] = value.TDSElement{Name: name, Description: new("other")}
	}
	collections := []string{"Column ", "FieldDescription "}
	preview, err := Edit(t.Context(), f, editTarget, "demo", changes, true, "")
	if err != nil || !slices.Equal(f.reads, collections) || preview.PreviewToken == "" {
		t.Fatal(f.reads, preview, err)
	}
	f.reads = nil
	out, err := Edit(t.Context(), f, editTarget, "demo", changes, false, preview.PreviewToken)
	expected := slices.Clone(collections)
	for _, ch := range changes {
		named := []string{"Column " + ch.Field, "FieldDescription " + ch.Field}
		expected = append(expected, named...)
		expected = append(expected, named...)
	}
	expected = append(expected, collections...)
	if err != nil || !slices.Equal(f.reads, expected) || len(f.writes) != n || out.PreviewToken != "" {
		t.Fatal(f.reads, out, err)
	}
	f.reads = nil
	if _, err := ReviewEdits(t.Context(), f, editTarget, "demo", changes); err != nil || !slices.Equal(f.reads, collections) {
		t.Fatal(f.reads, err)
	}
	f.reads = nil
	if _, err := ReviewEdits(t.Context(), f, editTarget, "demo", changes[:1]); err != nil || !slices.Equal(f.reads, []string{"Column field-00", "FieldDescription field-00"}) {
		t.Fatal(f.reads, err)
	}
}

func TestTDSCollectionFallsBackToNamedObservation(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		wantNamed []string
	}{
		{"omitted", []string{"Column B"}},
		{"unknown property", []string{"Column B"}},
		{"duplicate", []string{"Column A", "Column B", "Column C"}},
		{"partial", []string{"Column A", "Column B", "Column C"}},
		{"record error", []string{"Column A", "Column B", "Column C"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := editFields("A", "B", "C")
			var changes []EditChange
			for _, name := range []string{"A", "B", "C"} {
				changes = append(changes, EditChange{Op: "set-column-caption", Field: name, Caption: name})
			}
			f.collection = func(string) (value.TDSRead, error) {
				es := []value.TDSElement{f.values["ColumnA"], f.values["ColumnC"]}
				switch tc.mode {
				case "unknown property":
					es = append(es, value.TDSElement{Name: "B", Column: &value.TDSColumn{}})
				case "duplicate":
					es = append(es, es[0])
				case "partial":
					return value.TDSRead{Elements: es}, errors.New("incomplete response")
				case "record error":
					es = append(es, value.TDSElement{Name: "B", Error: &value.TDSStatus{Code: 5}})
				}
				return value.TDSRead{Elements: es}, nil
			}
			out, err := ReviewEdits(t.Context(), f, editTarget, "demo", changes)
			if err != nil || !slices.Equal(f.reads, append([]string{"Column "}, tc.wantNamed...)) {
				t.Fatal(f.reads, out, err)
			}
		})
	}
}

func TestTDSEditUnknownPreservesFailureAndReconcilesPrefix(t *testing.T) {
	f := editFields()
	changes := []EditChange{{Op: "set-table-description", Table: "One", Description: "first"}, {Op: "set-table-description", Table: "Two", Description: "second"}, {Op: "set-table-description", Table: "Three", Description: "third"}}
	f.afterWrite = func() {
		if len(f.writes) == 2 {
			f.values["TableDescriptionOne"] = value.TDSElement{Name: "One", Description: new("changed")}
			f.failWrite = true
		}
	}
	out, err := Edit(t.Context(), f, editTarget, "demo", changes, false, "")
	failure, ok := errors.AsType[*errs.Error](err)
	if !ok || failure.Outcome != errs.OutcomeUnknown || failure.Failed != "2: set-table-description" || len(failure.Completed) != 0 || out.Items[0].Status != "unverified" || out.Items[0].Observed.Value != "changed" || out.Items[0].TableauRequestID != "write-1" || out.Items[1].Status != "unknown" || out.Items[2].Status != "unattempted" || len(f.writes) != 2 {
		t.Fatal(out, err, f.writes)
	}
}

type interruptedEditReads struct{ *editFixture }

func (f interruptedEditReads) ReadTDSElements(ctx context.Context, kind, id, typ, name string) (value.TDSRead, error) {
	if len(f.writes) == 2 && name == "One" {
		return value.TDSRead{}, errors.New("final read interrupted")
	}
	return f.editFixture.ReadTDSElements(ctx, kind, id, typ, name)
}
func TestTDSInterruptedFinalReadRetainsEarlierVerification(t *testing.T) {
	f := interruptedEditReads{editFields()}
	f.afterWrite = func() { f.failWrite = len(f.writes) == 2 }
	changes := []EditChange{{Op: "set-table-description", Table: "One", Description: "first"}, {Op: "set-table-description", Table: "Two", Description: "second"}, {Op: "set-table-description", Table: "Three", Description: "third"}}
	out, err := Edit(t.Context(), f, editTarget, "demo", changes, false, "")
	failure, ok := errors.AsType[*errs.Error](err)
	first := out.Items[0]
	if !ok || failure.Outcome != errs.OutcomeUnknown || failure.Failed != "2: set-table-description" || len(failure.Completed) != 0 || first.Status != "unverified" || first.Observed.Presence != "unknown" || first.PreviouslyVerified == nil || *first.PreviouslyVerified != (EditState{Presence: "present", Value: "first"}) || first.TableauRequestID != "write-1" || out.Items[2].Status != "unattempted" || len(f.writes) != 2 {
		t.Fatal(out, err)
	}
}

func TestTDSRemovalRequiresObservableDescription(t *testing.T) {
	for _, change := range []EditChange{{Op: "remove-field-description", Field: "Sales"}, {Op: "remove-table-description", Table: "Sales"}} {
		f := editFields("Sales")
		f.values[change.Selector().ElementType+"Sales"] = value.TDSElement{Name: "Sales"}
		out, err := Edit(t.Context(), f, editTarget, "demo", []EditChange{change}, false, "")
		if err == nil || out.Items[0].Status != "unreadable" || len(f.writes) != 0 {
			t.Fatal(out, err)
		}
		review, err := ReviewEdits(t.Context(), f, editTarget, "demo", []EditChange{change})
		if err == nil || review.Items[0].Status != "unknown" {
			t.Fatal(review, err)
		}
	}
}
