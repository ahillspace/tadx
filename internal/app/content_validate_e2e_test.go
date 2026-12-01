package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/workbook"
)

func TestWorkbookValidateChecksOnlyTheEdit(t *testing.T) {
	dir := t.TempDir()
	options := overviewOptions(t, dir)
	options.managedPolicy = indirectTestPolicy{}
	// A warning already present in an untouched file is not actionable.
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name+".twb")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	before := write("before", `<workbook source-build="2026.1" old-unknown="true"/>`)
	same := write("same", "\n"+`<workbook source-build="2026.1" old-unknown="true"/>`)
	code, _, out := runStructure(t, options, "workbook", "validate", "--file", same, "--original", before)
	if code != 0 || !strings.Contains(out, "no_new_issues") || strings.Contains(out, "old-unknown") {
		t.Fatalf("comparison: %d %s", code, out)
	}
	edit := write("added", `<workbook source-build="2026.1" old-unknown="true" new-unknown="true"/>`)
	code, _, out = runStructure(t, options, "workbook", "validate", "--file", edit, "--original", before)
	if code != 0 || !strings.Contains(out, "new-unknown") || strings.Contains(out, "old-unknown") {
		t.Fatalf("new finding: %d %s", code, out)
	}
	code, _, out = runStructure(t, options, "workbook", "validate", "--file", edit)
	if code != 0 || !strings.Contains(out, "xml_checked") || strings.Contains(out, "new-unknown") || strings.Contains(out, "new_issues:") {
		t.Fatalf("file only: %d %s", code, out)
	}
	several := write("several", `<workbook source-build="2026.1" old-unknown="true" a-new="a" b-new="b"/>`)
	for _, extra := range [][]string{nil, {"--full"}} {
		args := append([]string{"workbook", "validate", "--file", several, "--original", before, "--limit", "1"}, extra...)
		code, _, out = runStructure(t, options, args...)
		if code != 0 || !strings.Contains(out, "issues_omitted: 1") || !strings.Contains(out, "new_issues: 2") {
			t.Fatalf("bounded report = %d %s", code, out)
		}
	}
	for _, body := range []string{`<workbook/><workbook/>`, `<workbook version="1" version="2"/>`, `<datasource/>`, `<workbook>`} {
		bad := write("invalid", body)
		code, _, out = runStructure(t, options, "workbook", "validate", "--file", bad)
		if code == 0 {
			t.Fatalf("malformed document accepted: %s", out)
		}
	}
}

func TestWorkbookValidateWarnsWhenAProblemChangesColumns(t *testing.T) {
	dir := t.TempDir()
	options := overviewOptions(t, dir)
	options.managedPolicy = indirectTestPolicy{}
	write := func(file, body string) string {
		t.Helper()
		path := filepath.Join(dir, file+".twb")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	column := func(name, role string) string {
		return fmt.Sprintf("<column name=%q role=%q type=\"nominal\" datatype=\"string\"/>", name, role)
	}
	wrap := func(source, columns string) string {
		return fmt.Sprintf("<workbook source-build=\"2026.1\"><datasources><datasource name=%q>\n%s\n</datasource></datasources></workbook>", source, columns)
	}
	check := func(before, after string) workbook.ValidationReport {
		t.Helper()
		code, out := runPreviewCommand(t, []string{"content", "workbook", "validate", "--file", write("edited", after), "--original", write("original", before), "--json"}, options)
		var report workbook.ValidationReport
		if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("validation failed: %s", out)
		}
		return report
	}
	a := column("[A]", "INVALID")
	b := column("[B]", "dimension")
	before := wrap("ds", a+"\n"+b)
	moved := wrap("ds", column("[A]", "dimension")+"\n"+column("[B]", "INVALID"))
	if out := check(before, moved); len(out.Issues) != 1 || out.Issues[0].Attribution != "uncertain" || out.Issues[0].Line != 3 || !strings.Contains(out.Issues[0].Path, "[B]") {
		t.Fatalf("moved warning: %+v", out)
	}
	// Without names, the XML position distinguishes these two siblings.
	anonymous := strings.NewReplacer(` name="[A]"`, "", ` name="[B]"`, "")
	if out := check(anonymous.Replace(before), anonymous.Replace(moved)); len(out.Issues) != 1 || out.Issues[0].Attribution != "uncertain" || out.Issues[0].Line != 3 {
		t.Fatalf("anonymous siblings: %+v", out)
	}
	if out := check(before, wrap("ds", b+"\n"+a)); out.Status != "no_new_issues" {
		t.Fatalf("reordered inherited warning: %+v", out)
	}
	prefix := strings.Repeat("n", 45)
	if out := check(wrap(prefix+"A", a), wrap(prefix+"B", a)); len(out.Issues) != 1 || out.Issues[0].Attribution != "uncertain" {
		t.Fatalf("colliding display names: %+v", out)
	}
}
