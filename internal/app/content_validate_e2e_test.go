package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
