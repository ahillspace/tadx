package app

import (
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/toon"
)

func runStructure(t *testing.T, options Options, args ...string) (int, map[string]any, string) {
	t.Helper()
	code, out := runPreviewCommand(t, append([]string{"content"}, args...), options)
	decoded, err := toon.Decode([]byte(out))
	if err != nil {
		t.Fatalf("%v output is not TOON: %v\n%s", args, err, out)
	}
	document, _ := decoded.(map[string]any)
	return code, document, out
}

func structureField(t *testing.T, document map[string]any, path ...string) any {
	t.Helper()
	var current any = document
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("%v: %v is not an object in %#v", path, key, document)
		}
		current = object[key]
	}
	return current
}

// An agent asks the schema what an element holds before writing it, with no
// package, credential, or network involved.
func TestStructureDescribesWhatAnElementHolds(t *testing.T) {
	options := overviewOptions(t, t.TempDir())
	options.managedPolicy = indirectTestPolicy{}
	code, document, out := runStructure(t, options, "workbook", "structure", "worksheet > table")
	if code != 0 || structureField(t, document, "schema") != "2026.3" || !strings.HasSuffix(structureField(t, document, "details").(string), "--full") {
		t.Fatalf("workbook structure: code=%d\n%s", code, out)
	}
	elements, _ := structureField(t, document, "elements").([]any)
	if len(elements) != 1 {
		t.Fatalf("elements = %#v\n%s", elements, out)
	}
	table := elements[0].(map[string]any)
	if children, _ := table["children"].(string); !strings.HasPrefix(children, "(view, style, panes, mark-layout?, rows, cols,") {
		t.Fatalf("table children = %q\n%s", children, out)
	}
	if paths, _ := table["paths"].([]any); len(paths) != 1 || paths[0] != "workbook > worksheets > worksheet > table" {
		t.Fatalf("table paths = %#v\n%s", table["paths"], out)
	}

	code, document, out = runStructure(t, options, "datasource", "structure", "aliases", "--attribute", "enabled", "--schema-version", "2025.1", "--full")
	if code != 0 || structureField(t, document, "schema") != "2025.1" {
		t.Fatalf("datasource structure: code=%d\n%s", code, out)
	}
	elements, _ = structureField(t, document, "elements").([]any)
	if len(elements) != 1 {
		t.Fatalf("elements = %#v\n%s", elements, out)
	}
	attributes, _ := elements[0].(map[string]any)["attributes"].([]any)
	if len(attributes) != 1 || attributes[0].(map[string]any)["name"] != "enabled" || attributes[0].(map[string]any)["type"] != "one of: yes, no" {
		t.Fatalf("aliases attributes = %#v\n%s", attributes, out)
	}

	code, document, out = runStructure(t, options, "datasource", "structure", "worksheet")
	if code != 2 || structureField(t, document, "error", "id") != "datasource.structure.not_found" || structureField(t, document, "error", "summary") != "a Tableau 2026.3 datasource has no element <worksheet>" {
		t.Fatalf("unknown element: code=%d\n%s", code, out)
	}
	code, document, out = runStructure(t, options, "workbook", "structure", "table", "--schema-version", "2017.1")
	if code != 2 || structureField(t, document, "error", "id") != "workbook.structure.usage" || !strings.Contains(structureField(t, document, "error", "summary").(string), "no Tableau schema for \"2017.1\"; available: 2018.1,") {
		t.Fatalf("unknown version: code=%d\n%s", code, out)
	}
}

func TestStructureLookupRecovery(t *testing.T) {
	options := overviewOptions(t, t.TempDir())
	options.managedPolicy = indirectTestPolicy{}
	for _, tt := range []struct {
		root, element, attribute, field, summary, advice string
	}{
		{"workbook", "field", "bogus", "attribute", "no attribute bogus", "without --attribute"},
		{"datasource", "semantic-values", "bogus", "attribute", "no attribute bogus", "without --attribute"},
		{"workbook", "mark", "colour", "attribute", "it takes class", "without --attribute"},
		{"datasource", "aliases", "bad", "attribute", "no attribute bad", "without --attribute"},
		{"datasource", "datasource > aliases", "bad", "attribute", "it takes enabled", "without --attribute"},
		{"workbook", "missing", "name", "element", "no element <missing>", "parent element"},
		{"datasource", "missing", "name", "element", "no element <missing>", "parent element"},
	} {
		t.Run(tt.root+"/"+tt.element, func(t *testing.T) {
			code, document, out := runStructure(t, options, tt.root, "structure", tt.element, "--attribute", tt.attribute)
			validation, _ := structureField(t, document, "error", "validation").([]any)
			summary := structureField(t, document, "error", "summary").(string)
			if code != 2 || structureField(t, document, "error", "id") != tt.root+".structure.not_found" ||
				len(validation) != 1 || validation[0].(map[string]any)["field"] != tt.field ||
				!strings.Contains(summary, tt.summary) || strings.Contains(summary, "no attributes") ||
				!strings.Contains(structureField(t, document, "error", "corrective_action").(string), tt.advice) {
				t.Fatalf("code=%d\n%s", code, out)
			}
		})
	}
}

func TestStructureAttributeInAlternativeDeclaration(t *testing.T) {
	options := overviewOptions(t, t.TempDir())
	options.managedPolicy = indirectTestPolicy{}
	for _, tt := range []struct{ root, element, attribute string }{
		{"datasource", "semantic-values", "semantic-role"},
		{"workbook", "field", "name"},
	} {
		code, document, out := runStructure(t, options, tt.root, "structure", tt.element, "--attribute", tt.attribute)
		elements, _ := structureField(t, document, "elements").([]any)
		if code != 0 || len(elements) == 0 {
			t.Fatalf("%s structure: code=%d\n%s", tt.root, code, out)
		}
		for _, element := range elements {
			attrs := element.(map[string]any)["attributes"].([]any)
			if len(attrs) != 1 || attrs[0].(map[string]any)["name"] != tt.attribute {
				t.Fatalf("expected only %s in each result\n%s", tt.attribute, out)
			}
		}
	}
}

func TestStructureHelpExamplesResolve(t *testing.T) {
	options := overviewOptions(t, t.TempDir())
	options.managedPolicy = indirectTestPolicy{}
	for root, chain := range map[string]string{"workbook": "worksheet > table", "datasource": "column > aliases"} {
		code, help := runPreviewCommand(t, []string{"content", root, "structure", "--help"}, options)
		if code != 0 || !strings.Contains(help, chain) {
			t.Errorf("%s help missing %q: code=%d\n%s", root, chain, code, help)
		}
		if code, _, out := runStructure(t, options, root, "structure", chain); code != 0 {
			t.Errorf("%s structure %q: code=%d\n%s", root, chain, code, out)
		}
	}
}
