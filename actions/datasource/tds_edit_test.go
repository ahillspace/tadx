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
	requests   [][]value.TDSElement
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
func (f *editFixture) EditTDSElements(_ context.Context, _ string, verb string, elements []value.TDSElement) (value.TDSReceipt, []value.TDSElementFailure, error) {
	f.requests = append(f.requests, elements)
	for _, e := range elements {
		f.writes = append(f.writes, verb+" "+e.Name)
		key := e.ElementType + e.Name
		if verb == "delete" && e.ElementType == "Column" {
			delete(f.values, key)
		} else if verb == "delete" {
			e.Description = new("")
			f.values[key] = e
		} else if patch := e.Column; patch != nil {
			col := *f.values[key].Column
			if patch.Caption != nil {
				col.Caption = patch.Caption
			}
			if patch.Role != nil {
				col.Role = patch.Role
				col.Type = new("ORDINAL")
				if *patch.Role == "MEASURE" {
					col.Type = new("CONTINUOUS")
				}
			}
			if patch.Type != nil {
				col.Type = patch.Type
			}
			e.Column = &col
			f.values[key] = e
		} else {
			f.values[key] = e
		}
	}
	if f.afterWrite != nil {
		f.afterWrite()
	}
	if f.failWrite {
		return value.TDSReceipt{Status: "unknown"}, nil, errors.New("response lost")
	}
	return value.TDSReceipt{Status: "acknowledged", TableauRequestID: fmt.Sprintf("write-%d", len(f.requests))}, nil, nil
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
	f.values["FieldDescriptionDate"] = value.TDSElement{Name: "Date", Description: new("old")}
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
	if err == nil || len(f.requests) != 1 || len(f.requests[0]) != 2 || out.Items[0].Status != "unknown" || out.Items[0].Observed.Value != "value" || out.Items[1].Status != "unknown" || !strings.Contains(out.Help[0], "--field") {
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

func (r refusal) EditTDSElements(_ context.Context, _, _ string, elements []value.TDSElement) (value.TDSReceipt, []value.TDSElementFailure, error) {
	r.requests = append(r.requests, elements)
	return value.TDSReceipt{Status: r.status, TableauRequestID: "request-1"}, []value.TDSElementFailure{
		{ElementType: "FieldDescription", Name: "Y", Status: value.TDSStatus{Code: 403, Message: "denied"}},
		{ElementType: "FieldDescription", Name: "Z", Status: value.TDSStatus{Code: 403, Message: "unsupported"}},
	}, errors.New("insufficient rights")
}

func TestTDSEditRejectionRetainsReceipt(t *testing.T) {
	for _, status := range []string{"rejected", "unknown"} {
		client := refusal{editFields("X", "Y", "Z"), status}
		ops := []EditChange{
			{Op: "set-field-description", Field: "X", Description: "x"},
			{Op: "set-field-description", Field: "Y", Description: "y"},
			{Op: "set-field-description", Field: "Z", Description: "z"},
			{Op: "set-column-caption", Field: "X", Caption: "later"},
		}
		out, err := Edit(t.Context(), client, editTarget, "test", ops, false, "")
		failure, ok := errors.AsType[*errs.Error](err)
		wantOutcome := errs.OutcomeNotApplied
		if status == "unknown" {
			wantOutcome = errs.OutcomeUnknown
		}
		if !ok || failure.Outcome != wantOutcome || failure.Failed != "2: set-field-description" || len(client.requests) != 1 || len(client.requests[0]) != 3 || len(failure.Completed) > 0 {
			t.Fatal(out, err, client.requests)
		}
		if out.Items[0].Failure != nil || out.Items[1].Failure.Message != "denied" || out.Items[2].Failure.Message != "unsupported" || out.Items[3].Status != "unattempted" {
			t.Fatal(out)
		}
		for _, row := range out.Items[:3] {
			if row.Status != status || row.Submission != status || row.Observed == nil || *row.Observed != row.Before || row.TableauRequestID != "request-1" {
				t.Fatal(row)
			}
		}
		wantReads := []string{"Column X", "FieldDescription X", "Column Y", "FieldDescription Y", "Column Z", "FieldDescription Z"}
		if !slices.Equal(client.reads[len(client.reads)-len(wantReads):], wantReads) {
			t.Fatal(client.reads)
		}
	}
}

func TestTDSEditOrdersRoleBeforeType(t *testing.T) {
	for _, tc := range []struct {
		role, initialRole, initialType, intendedType, resetType string
		writes                                                  int
	}{
		{"DIMENSION", "MEASURE", "CONTINUOUS", "NOMINAL", "ORDINAL", 2},
		{"DIMENSION", "MEASURE", "NOMINAL", "NOMINAL", "ORDINAL", 2},
		{"DIMENSION", "MEASURE", "CONTINUOUS", "ORDINAL", "ORDINAL", 1},
		{"MEASURE", "DIMENSION", "ORDINAL", "CONTINUOUS", "CONTINUOUS", 1},
	} {
		f := editFields("Sales")
		f.values["ColumnSales"] = value.TDSElement{Name: "Sales", Column: &value.TDSColumn{Type: &tc.initialType, Role: &tc.initialRole}}
		ops := []EditChange{{Op: "set-column-type", Field: "Sales", Type: tc.intendedType}, {Op: "set-column-role", Field: "Sales", Role: tc.role}}
		preview, err := Edit(t.Context(), f, editTarget, "demo", ops, true, "")
		if err != nil || preview.Items[0].Index != 2 || preview.Items[0].Warning == "" || preview.Items[1].Action != "check_after_role" || preview.Items[1].ExpectedAfterRole.Value != tc.resetType || preview.Items[0].RequestGroup == preview.Items[1].RequestGroup {
			t.Fatal(preview, err)
		}
		out, err := Edit(t.Context(), f, editTarget, "demo", ops, false, preview.PreviewToken)
		role, typ := out.Items[0], out.Items[1]
		if err != nil || len(f.requests) != tc.writes || role.Status != "verified" || role.Observed.Value != tc.role || typ.Observed.Value != tc.intendedType || typ.Before.Value != tc.initialType || f.requests[0][0].Column.Role == nil {
			t.Fatal(out, err, f.requests)
		}
		if tc.writes == 1 && (typ.Status != "unchanged" || typ.Action != "unchanged" || typ.TableauRequestID != "" || typ.Submission != "") || tc.writes == 2 && (typ.Status != "verified" || typ.Submission != "acknowledged" || f.requests[1][0].Column.Type == nil) {
			t.Fatal(typ)
		}
	}
}

func TestTDSEditRoleDoesNotAuthorizeUnexpectedType(t *testing.T) {
	f := editFields("Sales")
	f.values["ColumnSales"].Column.Type = new("CONTINUOUS")
	f.values["ColumnSales"].Column.Role = new("MEASURE")
	f.afterWrite = func() { f.values["ColumnSales"].Column.Type = new("NOMINAL") }
	ops := []EditChange{{Op: "set-column-type", Field: "Sales", Type: "NOMINAL"}, {Op: "set-column-role", Field: "Sales", Role: "DIMENSION"}}
	out, err := Edit(t.Context(), f, editTarget, "demo", ops, false, "")
	if err == nil || len(f.requests) != 1 || out.Items[0].Status != "verified" || out.Items[1].Status != "stale" || out.Items[1].Observed.Value != "NOMINAL" {
		t.Fatal(out, err, f.requests)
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
	const n = 50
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
	expected := slices.Repeat(collections, 3)
	if err != nil || !slices.Equal(f.reads, expected) || len(f.requests) != 1 || len(f.requests[0]) != n || out.PreviewToken != "" {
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
	f.values["TableDescriptionTwo"] = value.TDSElement{Name: "Two", Description: new("old")}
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
	f.values["TableDescriptionTwo"] = value.TDSElement{Name: "Two", Description: new("old")}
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

func TestTDSEditAcknowledgedReadback(t *testing.T) {
	for _, tc := range []struct{ mode, status, presence string }{
		{"different", "not_applied", "present"},
		{"absent", "not_applied", "absent"},
		{"missing property", "unverified", "unknown"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := editFields()
			f.afterWrite = func() {
				switch tc.mode {
				case "absent":
					delete(f.values, "TableDescriptionX")
				case "different":
					f.values["TableDescriptionX"] = value.TDSElement{Name: "X", Description: new("different")}
				case "missing property":
					f.values["TableDescriptionX"] = value.TDSElement{Name: "X"}
				}
			}
			out, err := Edit(t.Context(), f, editTarget, "demo", []EditChange{
				{Op: "set-table-description", Table: "X", Description: "x"},
				{Op: "set-table-description", Table: "Y", Description: "y"},
			}, false, "")
			failure, ok := errors.AsType[*errs.Error](err)
			if !ok || failure.Outcome != errs.OutcomeConfirmed || failure.Phase != errs.PhaseVerification || len(f.requests) != 1 || len(failure.Completed) != 1 {
				t.Fatal(out, err)
			}
			x, y := out.Items[0], out.Items[1]
			if x.Status != tc.status || x.Observed.Presence != tc.presence || x.Submission != "acknowledged" || x.TableauRequestID != "write-1" || y.Status != "verified" || y.TableauRequestID != x.TableauRequestID {
				t.Fatal(x, y)
			}
			if x.Status == "not_applied" && !strings.Contains(failure.Summary, "requested value was not applied") {
				t.Fatal(failure)
			}
		})
	}
}

func TestTDSEditRejectsGeneratedFieldBeforeWrites(t *testing.T) {
	f := editFields("ordinary", "usr:Total:qk")
	ops := []EditChange{
		{Op: "set-column-caption", Field: "ordinary", Caption: "new"},
		{Op: "set-column-caption", Field: "usr:Total:qk", Caption: "unsupported"},
	}
	for _, preview := range []bool{true, false} {
		out, err := Edit(t.Context(), f, editTarget, "test", ops, preview, "")
		if err == nil || len(f.requests) != 0 || out.Items[0].Status != "unattempted" || out.Items[1].Status != "non_editable" {
			t.Fatal(out, err)
		}
	}
}

func TestTDSEditAcknowledgementDoesNotVerifyAbsentRemoval(t *testing.T) {
	f := editFields("X")
	f.values["FieldDescriptionX"] = value.TDSElement{Name: "X", Description: new("old")}
	f.afterWrite = func() { delete(f.values, "FieldDescriptionX") }
	ops := []EditChange{{Op: "remove-field-description", Field: "X"}}
	out, err := Edit(t.Context(), f, editTarget, "test", ops, false, "")
	if err == nil || len(f.requests) != 1 || out.Items[0].Status != "not_applied" || out.Items[0].Observed.Presence != "absent" || out.Items[0].Intended != (EditState{"present", ""}) {
		t.Fatal(out, err)
	}
	out, err = Edit(t.Context(), f, editTarget, "test", ops, false, "")
	if err == nil || len(f.requests) != 1 || out.Items[0].Status != "unreadable" || out.Items[0].Before.Presence != "absent" {
		t.Fatal(out, err)
	}
}

func TestTDSEditCoalescesAroundNoopsAndSplitsRepeatedColumns(t *testing.T) {
	f := editFields("X", "Y", "Z")
	for _, name := range []string{"X", "Y"} {
		f.values["Column"+name].Column.Role = new("MEASURE")
	}
	ops := []EditChange{
		{Op: "set-column-caption", Field: "X", Caption: "updated"},
		{Op: "set-column-caption", Field: "Z", Caption: "Z"},
		{Op: "set-column-role", Field: "X", Role: "DIMENSION"},
		{Op: "set-column-role", Field: "Y", Role: "DIMENSION"},
	}
	out, err := Edit(t.Context(), f, editTarget, "test", ops, false, "")
	if err != nil || len(f.requests) != 2 || len(f.requests[0]) != 2 || len(f.requests[1]) != 1 || f.requests[0][0].Column.Caption == nil || f.requests[0][1].Name != "Y" || f.requests[1][0].Name != "X" || f.requests[1][0].Column.Role == nil || out.Items[1].Status != "unchanged" {
		t.Fatal(out, err, f.requests)
	}
}

// Tableau rejects the second HTTP request. A different reader can still
// change the work copy between a rejection and its diagnostic readback.
type refusedSecondGroup struct {
	*editFixture
	readback string
}

func (f refusedSecondGroup) EditTDSElements(ctx context.Context, copyID, verb string, elements []value.TDSElement) (value.TDSReceipt, []value.TDSElementFailure, error) {
	if len(f.requests) == 0 {
		return f.editFixture.EditTDSElements(ctx, copyID, verb, elements)
	}
	f.requests = append(f.requests, elements)
	switch f.readback {
	case "different":
		f.values["ColumnX"].Column.Type = new("NOMINAL")
	case "unknown":
		f.values["ColumnX"].Column.Type = nil
	}
	return value.TDSReceipt{Status: "rejected", TableauRequestID: "refused"}, []value.TDSElementFailure{
		{ElementType: "Column", Name: "Y", Status: value.TDSStatus{Code: 400}},
	}, errors.New("provider refusal")
}

func TestTDSEditRejectionComparedWithFreshBeforeAndEarlierGroupRetained(t *testing.T) {
	for _, readback := range []string{"unchanged", "different", "unknown"} {
		f := refusedSecondGroup{editFields("X", "Y"), readback}
		var ops []EditChange
		for _, name := range []string{"X", "Y"} {
			f.values["Column"+name].Column.Role = new("MEASURE")
			f.values["Column"+name].Column.Type = new("CONTINUOUS")
			ops = append(ops, EditChange{Op: "set-column-role", Field: name, Role: "DIMENSION"}, EditChange{Op: "set-column-type", Field: name, Type: "NOMINAL"})
		}
		out, err := Edit(t.Context(), f, editTarget, "test", ops, false, "")
		failure, ok := errors.AsType[*errs.Error](err)
		if !ok || len(f.requests) != 2 || len(f.requests[1]) != 2 || len(failure.Completed) != 2 || out.Items[0].Status != "verified" || out.Items[1].Status != "verified" || out.Items[0].TableauRequestID != "write-1" || out.Items[3].Failure == nil || out.Items[3].Failure.Code != 400 || failure.Failed != "4: set-column-type" {
			t.Fatal(out, err)
		}
		want := "unknown"
		wantOutcome := errs.OutcomeUnknown
		if readback == "unchanged" {
			want, wantOutcome = "rejected", errs.OutcomeNotApplied
		}
		for _, row := range out.Items[2:] {
			if row.Before.Value != "CONTINUOUS" || row.BeforeSubmission == nil || row.BeforeSubmission.Value != "ORDINAL" || row.Status != want || row.Submission != "rejected" || row.TableauRequestID != "refused" || failure.Outcome != wantOutcome {
				t.Fatal(readback, row, failure)
			}
		}
	}
}

type typeDriftBeforeRole struct{ *editFixture }

func (f typeDriftBeforeRole) ReadTDSElements(ctx context.Context, kind, id, typ, name string) (value.TDSRead, error) {
	if len(f.reads) == 2 {
		f.values["ColumnX"].Column.Type = new("NOMINAL")
	}
	return f.editFixture.ReadTDSElements(ctx, kind, id, typ, name)
}

func TestTDSEditChecksDependentTypeBeforeRoleCanMaskDrift(t *testing.T) {
	f := typeDriftBeforeRole{editFields("X")}
	f.values["ColumnX"].Column.Role = new("MEASURE")
	f.values["ColumnX"].Column.Type = new("CONTINUOUS")
	ops := []EditChange{{Op: "set-column-role", Field: "X", Role: "DIMENSION"}, {Op: "set-column-type", Field: "X", Type: "ORDINAL"}}
	out, err := Edit(t.Context(), f, editTarget, "test", ops, false, "")
	if err == nil || len(f.requests) != 0 || out.Items[0].Status != "unattempted" || out.Items[1].Status != "stale" || out.Items[1].Observed.Value != "NOMINAL" {
		t.Fatal(out, err)
	}
}

type deniedEdit struct{ *editFixture }

func (f deniedEdit) EditTDSElements(context.Context, string, string, []value.TDSElement) (value.TDSReceipt, []value.TDSElementFailure, error) {
	return value.TDSReceipt{Status: "not_attempted"}, nil, errors.New("consent changed before dispatch")
}

func TestTDSEditAdmissionDeniedBeforeGroupDispatch(t *testing.T) {
	f := deniedEdit{editFields("X", "Y")}
	out, err := Edit(t.Context(), f, editTarget, "test", []EditChange{
		{Op: "set-column-caption", Field: "X", Caption: "first"},
		{Op: "set-column-caption", Field: "Y", Caption: "second"},
	}, false, "")
	failure, ok := errors.AsType[*errs.Error](err)
	if !ok || failure.Outcome != errs.OutcomeNotAttempted || failure.Phase != errs.PhaseSetup || failure.Failed != "request group 1" || len(f.requests) != 0 {
		t.Fatal(out, err)
	}
	for _, row := range out.Items {
		if row.Submission != "not_attempted" || row.Status != "unattempted" || row.Observed != nil {
			t.Fatal(row)
		}
	}
}
