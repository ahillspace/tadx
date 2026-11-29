package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
)

func TestWorkbookPublishRejectsConflictingProjectSelectorsBeforeSetup(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("conflicting project selectors reached Tableau: %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer server.Close()
	options := unmappedOptions(t, server.URL, server.Client())
	workspace := createNamedWorkspace(t, options.ConfigPath, "analytics")
	for _, id := range []string{"first", "second"} {
		_, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
			Workspace: workspace, Filename: id + ".twb", PayloadPath: app.PayloadFile(t, []byte("<workbook/>")),
			Metadata: artifact.WorkbookMetadata{Name: id, TableauID: id, SourceServerOrigin: server.URL, SourceSiteLUID: "site-1", SourceEnvironment: "production", SourceSite: "target-site", SourceProjectID: "project-1", SourceProjectName: "Finance"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, selection := range [][]string{
		{"--file", writeWorkbook(t, "<workbook/>")},
		{"--id", "first", "--id", "second", "--workspace", "analytics"},
	} {
		t.Run(selection[0], func(t *testing.T) {
			args := []string{"content", "workbook", "publish", "--environment", "production", "--project-id", "project-1", "--project", "Unrelated/Path", "--preview"}
			var output strings.Builder
			exit := app.Run(t.Context(), append(args, selection...), &output, options)
			if exit != 2 || !strings.Contains(output.String(), "project LUID cannot be combined with a project path") {
				t.Fatalf("exit=%d output=%s", exit, output.String())
			}
		})
	}
}
