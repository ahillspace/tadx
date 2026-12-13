package datasource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/value"
)

type inspectionReader func(kind, id, typ, name string) (value.TDSRead, error)

func (read inspectionReader) ReadTDSElements(_ context.Context, kind, id, typ, name string) (value.TDSRead, error) {
	return read(kind, id, typ, name)
}

func TestTDSInspectionCollectionCoverage(t *testing.T) {
	const count = 2048
	const last = "Field 2047"
	var queries []string
	read := inspectionReader(func(kind, id, typ, name string) (value.TDSRead, error) {
		if kind != "workcopy" || id != editTarget.WorkCopyLUID {
			t.Fatalf("target %s %s", kind, id)
		}
		queries = append(queries, typ+":"+name)
		response := value.TDSRead{TableauRequestID: "request-" + typ}
		switch typ {
		case "Column":
			for i := range count {
				response.Elements = append(response.Elements, value.TDSElement{Name: fmt.Sprintf("Field %04d", i), Column: &value.TDSColumn{Caption: new("label")}})
			}
		case "FieldDescription":
			for i := range count {
				response.Elements = append(response.Elements, value.TDSElement{Name: fmt.Sprintf("Field %04d", i), Description: new("existing description")})
			}
			response.Elements[150] = value.TDSElement{Name: "Field 0150", Error: &value.TDSStatus{Code: 7, Message: "Unreadable"}}
			slices.Reverse(response.Elements)
			return response, errors.New("partial descriptions")
		}
		slices.Reverse(response.Elements)
		return response, nil
	})
	out, err := InspectTDSElements(t.Context(), read, "workcopy", editTarget, "demo", nil, nil)
	if err == nil || out.Complete || len(queries) != 3 || len(out.Observations[0].Elements) != count || !out.Observations[0].Complete || out.Observations[1].Complete {
		t.Fatalf("collection coverage: queries %v, complete %t, err %v", queries, out.Complete, err)
	}
	for _, tc := range []struct {
		limit                 int
		all                   bool
		columns, descriptions int
	}{{0, false, 10, 11}, {141, false, 141, 142}, {count + 1, false, count, count}, {0, true, count, count}} {
		out.Limit, out.All = tc.limit, tc.all
		for _, full := range []bool{false, true} {
			var doc bytes.Buffer
			if err := output.RenderWithOptions(&doc, out, output.Options{Full: full, JSON: true}); err != nil {
				t.Fatal(err)
			}
			var shown CopyInspection
			if err := json.Unmarshal(doc.Bytes(), &shown); err != nil {
				t.Fatal(err)
			}
			if len(shown.Observations) != 3 || shown.Complete {
				t.Fatalf("projection lost partial result")
			}
			for i, want := range []int{tc.columns, tc.descriptions, 0} {
				o := shown.Observations[i]
				total := len(out.Observations[i].Elements)
				if o.Total != total || o.Shown != want || o.Omitted != total-want || o.MoreAvailable != (want < total) || len(o.Elements) != want || (o.TableauRequestID != "") != full {
					t.Fatalf("limit %d all %v full %v type %s coverage %+v", tc.limit, tc.all, full, o.ElementType, o.TDSDisplayCoverage)
				}
			}
			desc := shown.Observations[1]
			broken := desc.Elements[min(tc.descriptions-1, 150)]
			if desc.Complete || desc.Problem != "partial descriptions" || broken.Name != "Field 0150" || broken.Error == nil || broken.Error.Code != 7 || desc.Elements[0].Name != "Field 0000" {
				t.Fatal("failed record or successful prefix was lost")
			}
			if (shown.Observations[0].Elements[tc.columns-1].Name == last) != (tc.columns == count) {
				t.Fatal("unexpected collection boundary")
			}
		}
	}
	out.All, out.Limit = false, 1
	if missing := out.UnobservedTemplateFields([]string{last, "Field 0150"}); len(missing) != 1 || missing[0] != "Field 0150" {
		t.Fatalf("unexpected named fallback %q", missing)
	}
	starter, err := editTemplate(out, []string{last}, identityRedactor)
	if err != nil || !bytes.Contains(starter, []byte("existing description")) || !bytes.Contains(starter, []byte(last)) {
		t.Fatal("template lost trailing field", err)
	}
	audit, err := editAudit(out, identityRedactor)
	if err != nil || !bytes.Contains(audit, []byte(last)) || !bytes.Contains(audit, []byte("Unreadable")) {
		t.Fatal("audit was limited by display", err)
	}
	out.All = true
	if _, err := output.Snapshot(out, 1024); err == nil {
		t.Fatal("oversized --all snapshot silently truncated")
	}
}

func TestTDSInspectionAllExactObservationsAndSharedRefusal(t *testing.T) {
	var names []string
	for i := range 25 {
		names = append(names, fmt.Sprintf("field %d", i))
	}
	var queries []string
	denied := errors.New("HTTP 405 code 405001")
	read := inspectionReader(func(kind, id, typ, name string) (value.TDSRead, error) {
		queries = append(queries, typ+":"+name)
		return value.TDSRead{TableauRequestID: fmt.Sprintf("request-%d", len(queries))}, denied
	})
	out, err := InspectTDSElements(t.Context(), read, "workcopy", editTarget, "demo", names, []string{"table"})
	if !errors.Is(err, denied) || strings.Count(err.Error(), "405001") != 1 || len(queries) != 51 {
		t.Fatal("lost or repeated refusal", queries, err)
	}
	out.Limit = 1
	for _, full := range []bool{false, true} {
		projection := out.project(full)
		if len(projection.Observations) != len(queries) || (projection.SharedProblem == denied.Error()) == full {
			t.Fatalf("unexpected %d observations or shared refusal %q in full=%t", len(projection.Observations), projection.SharedProblem, full)
		}
		for i, o := range projection.Observations {
			if o.ElementType+":"+o.Name != queries[i] || o.Complete || o.Total != 0 || o.Shown != 0 || o.MoreAvailable || (o.Problem != "") != full || (o.TableauRequestID == fmt.Sprintf("request-%d", i+1)) != full {
				t.Fatalf("lost exact outcome in full=%t row=%+v", full, o)
			}
		}
	}
	out.Observations[1].Problem = "different diagnostic"
	mixed := out.project(false)
	if mixed.SharedProblem != "" || mixed.Observations[0].Problem != denied.Error() || mixed.Observations[1].Problem != "different diagnostic" {
		t.Fatal("different refusal was collapsed")
	}
}

func TestTDSAuditRedactsCredentialsAndContainsMarkup(t *testing.T) {
	const credential = "private-fixture-marker"
	root := t.TempDir()
	inspect := CopyInspection{EditTarget: editTarget, Observations: []EditObservation{{ElementType: "Column", Elements: []value.TDSElement{{Name: credential, Column: &value.TDSColumn{Caption: new("<img>\n# injected")}}}}}, MetadataWarning: "upstream supplied " + credential}
	inspect.Observations = append(inspect.Observations, EditObservation{ElementType: "FieldDescription", Complete: true})
	out, err := ExportEditCopy(root, "audit.md", "edits.yaml", inspect, nil, func(v string) string { return strings.ReplaceAll(v, credential, "[REDACTED]") })
	if err == nil || out.AuditFile != "audit.md" || out.ChangesFile != "" {
		t.Fatal(out, err)
	}
	data, err := os.ReadFile(filepath.Join(root, out.AuditFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), credential) || strings.Contains(string(data), "\n# injected") || strings.Contains(string(data), "<img>") {
		t.Fatalf("unsafe audit %q", data)
	}
}

func TestTDSGeneratedFieldNames(t *testing.T) {
	for name, want := range map[string]bool{
		"usr:amount:qk": true, "usr:a:b:qk": true, "usr:Δ:qk": true,
		"usr::qk": false, "usr:qk": false, "usr:amount:QK": false, "Usr:amount:qk": false,
		" usr:amount:qk": false, "usr:amount:qk ": false, "[usr:amount:qk]": false, "Amount": false,
	} {
		if got := TDSGeneratedField(name); got != want {
			t.Errorf("TDSGeneratedField(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestTDSInspectGeneratedFieldEditability(t *testing.T) {
	const generated = "usr:amount:qk"
	var queries []string
	read := inspectionReader(func(kind, id, typ, name string) (value.TDSRead, error) {
		queries = append(queries, typ+":"+name)
		var elements []value.TDSElement
		switch typ {
		case "Column":
			elements = append(elements, value.TDSElement{Name: generated, Column: &value.TDSColumn{}})
			if name == "" {
				elements = append(elements, value.TDSElement{Name: "Amount", Column: &value.TDSColumn{}})
			}
		case "FieldDescription":
			elements = append(elements, value.TDSElement{Name: generated, Description: new("Readable")})
		}
		return value.TDSRead{Elements: elements}, nil
	})
	named, err := InspectTDSElements(t.Context(), read, "workcopy", editTarget, "demo", []string{generated}, nil)
	if err != nil || !slices.Equal(queries, []string{"Column:" + generated, "FieldDescription:" + generated}) {
		t.Fatalf("named read changed: %v %v", queries, err)
	}
	for _, full := range []bool{false, true} {
		shown := named.project(full)
		if !slices.Equal(shown.Observations[0].NonEditableFields, []string{generated}) || *shown.Observations[1].Elements[0].Description != "Readable" {
			t.Fatalf("lost generated field or editability marker: %+v", shown)
		}
	}
	collection, err := InspectTDSElements(t.Context(), read, "workcopy", editTarget, "demo", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	collection.Limit = 1
	for _, full := range []bool{false, true} {
		obs := collection.project(full).Observations[0]
		if len(obs.NonEditableFields) != 0 || len(obs.Elements) != 1 || obs.Elements[0].Name != "Amount" {
			t.Fatal("limited inspection exposed hidden names", obs)
		}
	}
	collection.All = true
	if obs := collection.project(false).Observations[0]; !slices.Equal(obs.NonEditableFields, []string{generated}) || len(obs.Elements) != 2 {
		t.Fatal("unbounded inspection lost generated column", obs)
	}
	audit, err := editAudit(collection, identityRedactor)
	if err != nil || !bytes.Contains(audit, []byte(`"non_editable_fields"`)) {
		t.Fatal("audit lost editability marker", err)
	}
}
