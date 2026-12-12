package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
)

func TestDatasourcePullAuthoritativeIdentityThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		test, name, projectID, projectName    string
		byID, preview, drift, batch, retarget bool
	}{
		{test: "id", name: "Sales", projectID: "child", projectName: "Ops", byID: true},
		{test: "name", name: "Sales", projectID: "child", projectName: "Ops"},
		{test: "preview", preview: true},
		{test: "renamed", name: "Orders", projectID: "child", projectName: "Ops", drift: true},
		{test: "moved", name: "Sales", projectID: "other", projectName: "Ops", drift: true},
		{test: "batch changed LUID", batch: true, retarget: true},
		{test: "batch moved", name: "Sales", projectID: "other", projectName: "Ops", drift: true, batch: true},
		{test: "project renamed", name: "Sales", projectID: "child", projectName: "New", drift: true},
	} {
		t.Run(tc.test, func(t *testing.T) {
			var lists, details, downloads atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch r.URL.Path {
				case "/api/3.29/sites/site-1/projects":
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="3"/><projects><project id="root" name="Department"/><project id="child" name="Ops" parentProjectId="root"/><project id="other" name="Ops"/></projects></tsResponse>`)
				case "/api/3.29/sites/site-1/datasources":
					id := "ds-1"
					if tc.retarget && lists.Add(1) > 1 {
						id = "ds-2"
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><datasources><datasource id="%s" name="Sales"><project id="child" name="Ops"/></datasource></datasources></tsResponse>`, id)
				case "/api/3.29/sites/site-1/datasources/ds-1":
					details.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "detail-request")
					_, _ = fmt.Fprintf(w, `<tsResponse><datasource id="ds-1" name="%s"><project id="%s" name="%s"/></datasource></tsResponse>`, tc.name, tc.projectID, tc.projectName)
				case "/api/3.29/sites/site-1/datasources/ds-1/content":
					downloads.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "content-request")
					w.Header().Set("Content-Disposition", `attachment; filename="Sales.tds"`)
					_, _ = io.WriteString(w, `<datasource/>`)
				default:
					http.Error(w, "metadata unavailable", http.StatusNotFound)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			root := createNamedWorkspace(t, options.ConfigPath, "work")
			before := acquisitionSnapshot(t, root)
			args := []string{"content", "datasource", "pull", "--environment", "test", "--workspace", "work", "--full", "--json"}
			if tc.byID {
				args = append(args, "--id", "ds-1")
			} else {
				args = append(args, "--name", "Sales", "--project", "Department/Ops")
			}
			if tc.batch {
				args = append(args, "--batch-file", writePullIdentityBatch(t, `[{}]`))
			}
			if tc.preview {
				args = append(args, "--preview")
			}
			var output strings.Builder
			exit := app.Run(t.Context(), args, &output, options)
			if tc.preview || tc.drift || tc.retarget {
				if tc.retarget && (exit == 0 || details.Load() != 0 || !strings.Contains(output.String(), "datasource.pull.target_changed")) {
					t.Fatalf("retarget details=%d output=%s", details.Load(), output.String())
				}
				if tc.preview && (exit != 0 || details.Load() != 0 || !strings.Contains(output.String(), "preview")) {
					t.Fatalf("preview details=%d output=%s", details.Load(), output.String())
				}
				if tc.drift && (exit == 0 || details.Load() != 1 || !strings.Contains(output.String(), "datasource.pull.target_changed") || !strings.Contains(output.String(), "detail-request")) {
					t.Fatalf("drift details=%d output=%s", details.Load(), output.String())
				}
				if downloads.Load() != 0 || !maps.Equal(before, acquisitionSnapshot(t, root)) {
					t.Fatal("unexpected content acquisition")
				}
				return
			}
			if exit != 0 || details.Load() != 1 || downloads.Load() != 1 {
				t.Fatalf("exit=%d details=%d downloads=%d output=%s", exit, details.Load(), downloads.Load(), output.String())
			}
			var result datasourceops.PullFullResult
			if err := json.Unmarshal([]byte(output.String()), &result); err != nil {
				t.Fatal(err)
			}
			ds := result.Datasource
			if ds.LUID != "ds-1" || ds.Name != "Sales" || ds.ProjectPath != "Department/Ops" || ds.ProjectLUID != "child" || result.RequestID != "content-request" || !strings.Contains(strings.Join(result.Help, " "), "--project-id child") {
				t.Fatalf("output=%s", output.String())
			}
			stored, err := artifact.NewDatasourceManager(nil).Read(t.Context(), filepath.Join(root, filepath.FromSlash(result.Artifact.Path)))
			if err != nil {
				t.Fatal(err)
			}
			if stored.TableauID != ds.LUID || stored.Name != ds.Name || stored.SourceProjectID != ds.ProjectLUID || stored.SourceProjectName != ds.ProjectPath {
				t.Fatalf("stored identity = %#v", stored)
			}
		})
	}
}
