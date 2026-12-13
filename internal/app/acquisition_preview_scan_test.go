package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestWorkbookPreviewKeepsDependencyOrderAndConflictIdentity(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "tadx.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writer := artifactWriter{}
	input := workbookops.PullInput{Workspace: root, ServerOrigin: "https://tableau.example.com", SiteLUID: "site-1", Overwrite: true, IncludePDS: true}
	item := workbookops.Record{Name: "Workbook", LUID: "wb-1"}
	refs := []workbookops.PublishedDatasource{{Name: "Second", LUID: "ds-2"}, {Name: "First", LUID: "ds-1"}}
	plan, err := writer.PreviewWorkbook(t.Context(), input, item, refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Dependencies) != len(refs) {
		t.Fatalf("dependencies = %#v", plan.Dependencies)
	}
	for i, dep := range plan.Dependencies {
		if dep.LUID != refs[i].LUID || dep.Name != refs[i].Name || dep.Overwrite || dep.Exists || dep.Kind != "datasource" {
			t.Fatalf("dependency %d = %#v", i, dep)
		}
	}
	collision := filepath.Join(root, filepath.FromSlash(plan.Dependencies[1].Path))
	if err := os.MkdirAll(collision, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = writer.PreviewWorkbook(t.Context(), input, item, refs)
	var conflict *errs.Error
	if !errors.As(err, &conflict) || conflict.Resource != refs[1].LUID || conflict.ID != "workbook.pull.preview" {
		t.Fatalf("preview conflict = %#v", err)
	}
}
