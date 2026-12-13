package datasource

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ahillspace/tadx/internal/value"
)

const editDocumentPrefix = "target:\n  server: https://tableau.example.test\n  site_luid: 00000000-0000-4000-8000-000000000001\n  work_copy_luid: 00000000-0000-4000-8000-000000000002\n"
const editBody = "changes:\n  - op: set-field-description\n    field: '[Sales]'\n    description: 'Total sales'\n"

func TestTDSChangesStrict(t *testing.T) {
	good := editDocumentPrefix + editBody
	for _, bad := range []string{
		good + "---\n{}\n", strings.Replace(good, "'[Sales]'", "'*alias'\n    field: again", 1),
		strings.Replace(good, "field: '[Sales]'", "field: &column Sales\n    caption: *column", 1),
		strings.Replace(good, "field: '[Sales]'", "field: !!str Sales", 1),
		strings.Replace(good, "description: 'Total sales'", "description: 123", 1),
		strings.Replace(good, "description: 'Total sales'", "description: null", 1),
		strings.Replace(good, "description:", "extra:", 1),
		strings.Replace(good, "set-field-description", "set-price", 1),
		good + "    caption: Other\n", strings.Replace(good, "server: https://", "server: https://user:pass@", 1),
		good + "target: {}\n", strings.Replace(good, "site_luid: 0", "site_luid: invalid0", 1),
		editDocumentPrefix + "changes: []\n", good + strings.Repeat(" ", maxEditBytes),
		strings.Replace(good, "changes:\n", "changes: &batch\n", 1),
	} {
		if _, err := parseEditDocument([]byte(bad)); err == nil {
			t.Fatal("accepted malformed edit document")
		}
	}
	doc, err := parseEditDocument([]byte(good))
	if err != nil || len(doc.Changes) != 1 || doc.Changes[0].Description != "Total sales" {
		t.Fatalf("%#v %v", doc, err)
	}
	if err = doc.Target.Match(editTarget); err != nil {
		t.Fatal(err)
	}
	doc.Target.DatasourceLUID = "00000000-0000-4000-8000-000000000003"
	if err = doc.Target.Match(editTarget); err == nil {
		t.Fatal("unproven origin accepted")
	}
}

func TestTDSChangesRejectConflictingTargets(t *testing.T) {
	f := EditChange{Op: "set-field-description", Field: "Sales", Description: "A"}
	d := EditChange{Op: "delete-column", Field: "Sales"}
	for _, changes := range [][]EditChange{{f, f}, {f, d}, {d, f}, {f, {Op: "remove-field-description", Field: "Sales"}}} {
		if err := ValidateEditChanges(changes); err == nil {
			t.Fatal("conflicting plan accepted")
		}
	}
	if err := ValidateEditChanges([]EditChange{f, {Op: "set-column-role", Field: "Sales", Role: "MEASURE"}, {Op: "set-column-caption", Field: "Sales", Caption: "Total"}, {Op: "set-table-description", Table: "Sales", Description: "Summary"}}); err != nil {
		t.Fatal(err)
	}
}

func TestTDSWorkspaceExportAndReopen(t *testing.T) {
	root := t.TempDir()
	names := []string{"[Sales]", "Date\nchanges:\n  - op: edit"}
	inspect := CopyInspection{EditTarget: editTarget, TargetKind: "workcopy", Observations: []EditObservation{{ElementType: "Column", Elements: []value.TDSElement{{Name: names[0], Column: &value.TDSColumn{}}, {Name: names[1], Column: &value.TDSColumn{}}}}}}
	inspect.Observations = append(inspect.Observations, EditObservation{ElementType: "FieldDescription", Complete: true})
	if err := ValidateEditExports(root, "audit.md", "changes.yaml"); err != nil {
		t.Fatal(err)
	}
	exported, err := ExportEditCopy(root, "audit.md", "changes.yaml", inspect, nil, identityRedactor)
	if err != nil || exported.AuditFile != "audit.md" || exported.ChangesFile != "changes.yaml" {
		t.Fatal(exported, err)
	}
	data, err := os.ReadFile(filepath.Join(root, exported.ChangesFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = LoadEditDocument(root, "changes.yaml"); err == nil {
		t.Fatal("starter unexpectedly active")
	}
	text := string(data)
	idx := strings.Index(text, "# changes:")
	if idx < 0 {
		t.Fatal(text)
	}
	text = strings.Split(text, "changes: []")[0] + strings.TrimPrefix(strings.ReplaceAll(text[idx:], "\n# ", "\n"), "# ")
	if err = os.WriteFile(filepath.Join(root, "activated.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	doc, err := LoadEditDocument(root, "activated.yaml")
	if err != nil || len(doc.Changes) != 2 || doc.Target.WorkCopyLUID != editTarget.WorkCopyLUID || doc.Target.DatasourceLUID != "" {
		t.Fatalf("%#v %v", doc, err)
	}
	if err = ValidateEditExports(root, "again.md", "changes.yaml"); err == nil {
		t.Fatal("existing output accepted")
	}
	partial, err := ExportEditCopy(root, "again.md", "changes.yaml", inspect, nil, identityRedactor)
	if err == nil || partial.AuditFile != "again.md" || partial.ChangesFile != "" {
		t.Fatal(partial, err)
	}
	check, _ := os.ReadFile(filepath.Join(root, "changes.yaml"))
	if string(check) != string(data) {
		t.Fatal("overwrote conflicting input")
	}
	for _, unsafe := range []string{"../outside", "/absolute", "a/../b", "C:/external", ".git/input", "bad\\name", "a/./b"} {
		if _, err = LoadEditDocument(root, unsafe); err == nil {
			t.Fatalf("read unsafe %q", unsafe)
		}
		if err = ValidateEditExports(root, unsafe, ""); err == nil {
			t.Fatalf("export unsafe %q", unsafe)
		}
	}
	if err := os.Link(filepath.Join(root, "activated.yaml"), filepath.Join(root, "alias.yaml")); err == nil {
		if _, err = LoadEditDocument(root, "alias.yaml"); err == nil {
			t.Fatal("hard-linked input accepted")
		}
	}
	outside := t.TempDir()
	if err = os.Symlink(outside, filepath.Join(root, "alias")); err == nil {
		if err = ValidateEditExports(root, "alias/report.md", ""); err == nil {
			t.Fatal("symlink directory accepted")
		}
	}
}

func TestTDSAtomicExportCollision(t *testing.T) {
	root := t.TempDir()
	errs := make(chan error, 2)
	var group sync.WaitGroup
	for _, body := range []string{"one", "two"} {
		group.Go(func() { errs <- createEditFile(root, "output", []byte(body)) })
	}
	group.Wait()
	close(errs)
	var ok, exists int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, os.ErrExist):
			exists++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || exists != 1 {
		t.Fatal(ok, exists)
	}
}

func TestTDSExplicitTemplateFieldIncomplete(t *testing.T) {
	root := t.TempDir()
	inspect := CopyInspection{EditTarget: editTarget}
	out, err := ExportEditCopy(root, "audit.md", "changes.yaml", inspect, []string{"absent"}, identityRedactor)
	if err == nil || out.AuditFile != "audit.md" || out.ChangesFile != "" {
		t.Fatal(out, err)
	}
}

func identityRedactor(v string) string { return v }

func TestTDSTemplateStartsFromObservedDescriptions(t *testing.T) {
	const existing = "Readable units\nchanges: []\n# A second line"
	inspect := CopyInspection{EditTarget: editTarget, Observations: []EditObservation{
		{ElementType: "Column", Complete: true, Elements: []value.TDSElement{
			{Name: "current", Column: &value.TDSColumn{}}, {Name: "empty", Column: &value.TDSColumn{}},
			{Name: "absent", Column: &value.TDSColumn{}},
		}},
		{ElementType: "FieldDescription", Complete: true, Elements: []value.TDSElement{
			{Name: "current", Description: new(existing)}, {Name: "empty", Description: new("")},
		}},
		{ElementType: "FieldDescription", Name: "absent", Complete: true, Absent: true},
	}}
	draft, err := editTemplate(inspect, []string{"current", "empty", "absent"}, identityRedactor)
	if err != nil {
		t.Fatal(err)
	}
	draftText := string(draft)
	start, examples, ok := strings.Cut(draftText, "# changes:\n")
	if !ok || strings.Contains(draftText, "delete-column") || strings.Contains(draftText, "\nchanges: []\n# A second line") {
		t.Fatal("inactive template instructions changed unexpectedly", draftText)
	}
	// Activate just the generated examples as a user would.
	doc, err := parseEditDocument([]byte(strings.Split(start, "changes: []")[0] + "changes:\n" + strings.ReplaceAll(strings.TrimPrefix(examples, "# "), "\n# ", "\n")))
	if err != nil || len(doc.Changes) != 3 || doc.Changes[0].Description != existing || !strings.HasPrefix(doc.Changes[1].Description, "TODO:") || !strings.HasPrefix(doc.Changes[2].Description, "TODO:") {
		t.Fatal(doc, err)
	}
	if data, err := editTemplate(inspect, []string{"current"}, func(s string) string { return strings.ReplaceAll(s, "units", "[REDACTED]") }); err == nil || len(data) != 0 {
		t.Fatal("protected starting text was exported")
	}
}

func TestTDSExportBudgetsFailExplicitly(t *testing.T) {
	root := t.TempDir()
	inspect := CopyInspection{EditTarget: editTarget, Observations: []EditObservation{
		{ElementType: "Column", Complete: true, Elements: []value.TDSElement{{Name: "Large", Column: &value.TDSColumn{}}, {Name: "Small", Column: &value.TDSColumn{}}}},
		{ElementType: "FieldDescription", Complete: true, Elements: []value.TDSElement{{Name: "Large", Description: new(strings.Repeat("x", 8<<20))}, {Name: "Small", Description: new("Small description")}}},
	}}
	out, err := ExportEditCopy(root, "audit.md", "small.yaml", inspect, []string{"Small"}, identityRedactor)
	if err == nil || out.AuditFile != "" || out.ChangesFile != "small.yaml" {
		t.Fatal("oversized audit did not retain the separate template", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "audit.md")); !os.IsNotExist(err) {
		t.Fatal("oversized audit created a partial file", err)
	}
	out, err = ExportEditCopy(root, "", "large.yaml", inspect, []string{"Large"}, identityRedactor)
	if err == nil || out.ChangesFile != "" || !strings.Contains(err.Error(), "256 KiB") {
		t.Fatal("oversized description silently truncated", out, err)
	}
}

func TestTDSRemovalIntendsPresentEmptyDescription(t *testing.T) {
	for _, tc := range []struct {
		op  string
		key string
	}{{"remove-field-description", "field"}, {"remove-table-description", "table"}} {
		doc, err := parseEditDocument([]byte(editDocumentPrefix + "changes:\n  - op: " + tc.op + "\n    " + tc.key + ": Sales\n"))
		if err != nil {
			t.Fatal(err)
		}
		if got := doc.Changes[0].Intended(); got != (EditState{Presence: "present", Value: ""}) {
			t.Fatalf("%s intended %+v", tc.op, got)
		}
	}
	for _, ch := range []EditChange{
		{Op: "set-field-description", Field: "Sales"}, {Op: "set-table-description", Table: "Sales", Description: " "},
		{Op: "set-column-caption", Field: "Sales", Caption: "\t"}, {Op: "remove-field-description", Field: "Sales", Description: "text"},
	} {
		if err := ValidateEditChanges([]EditChange{ch}); err == nil {
			t.Fatalf("accepted malformed change %+v", ch)
		}
	}
	deletion := EditChange{Op: "delete-column", Field: "Sales"}
	if err := ValidateEditChanges([]EditChange{deletion}); err != nil || deletion.Intended() != (EditState{Presence: "absent"}) {
		t.Fatal(deletion, err)
	}
}

func TestTDSGeneratedFieldsOmittedFromEditTemplates(t *testing.T) {
	const generated = "usr:Sales:qk"
	inspect := CopyInspection{EditTarget: editTarget, Observations: []EditObservation{
		{ElementType: "Column", Complete: true, Elements: []value.TDSElement{
			{Name: generated, Column: &value.TDSColumn{}}, {Name: "Sales", Column: &value.TDSColumn{}},
		}},
		{ElementType: "FieldDescription", Complete: true, Elements: []value.TDSElement{
			{Name: generated, Description: new("internal")}, {Name: "Sales", Description: new("Revenue")},
		}},
	}}
	draft, err := editTemplate(inspect, nil, identityRedactor)
	if err != nil || strings.Contains(string(draft), generated) || !strings.Contains(string(draft), "Revenue") {
		t.Fatal("unexpected default edit examples", string(draft), err)
	}
	missing := inspect.UnobservedTemplateFields([]string{generated, "usr:Unseen:qk", "Unseen"})
	if len(missing) != 1 || missing[0] != "Unseen" {
		t.Fatal("incorrect named lookup candidates", missing)
	}
	draft, err = editTemplate(inspect, []string{generated}, identityRedactor)
	if err == nil || !strings.Contains(err.Error(), "generated") || len(draft) != 0 {
		t.Fatal("explicit generated selector was not identified", string(draft), err)
	}
}
