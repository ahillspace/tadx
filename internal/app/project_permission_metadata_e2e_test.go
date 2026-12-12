package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestProjectPermissionMetadataRemainsVisibleLiveAndCache(t *testing.T) {
	var reads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if r.URL.Path != "/api/3.29/sites/site-1/projects" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", 500)
			return
		}
		reads.Add(1)
		_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="3"/><projects><project id="root" name="Root" contentPermissions="LockedToProject"/><project id="child" name="Child" parentProjectId="root" contentPermissions="LockedToProject" controllingPermissionsProjectId="root"/><project id="unknown" name="Unknown" parentProjectId="root"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
	}))
	defer server.Close()
	options := diagnosticOptions(t, server)
	for _, cached := range []bool{false, true} {
		if cached {
			runGroupOneCLI(t, options, "cache", "refresh", "--scope", "projects", "--environment", "test")
		}
		for _, operation := range []string{"list", "inspect"} {
			args := []string{"content", "project", operation, "--environment", "test"}
			if operation == "inspect" {
				args = append(args, "--project-id", "child")
			}
			if cached {
				args = append(args, "--cache")
			}
			before := reads.Load()
			output := runGroupOneCLI(t, options, args...)
			if !strings.Contains(output, "content_permissions") || !strings.Contains(output, "LockedToProject") || !strings.Contains(output, "controlling_permissions_project_luid") {
				t.Fatalf("permission metadata omitted (%v): %s", args, output)
			}
			if cached && reads.Load() != before {
				t.Fatal("cache metadata performed remote reads")
			}
			if !cached && reads.Load()-before != 1 {
				t.Fatalf("project metadata needs one inventory read, got %d", reads.Load()-before)
			}
		}
	}
	output := runGroupOneCLI(t, options, "content", "project", "inspect", "--project-id", "unknown", "--environment", "test", "--cache")
	if strings.Contains(output, "controlling_permissions_project_luid") || strings.Contains(output, "content_permissions") {
		t.Fatalf("invented inherited controller or mode: %s", output)
	}
}

func TestProjectUpdateReceiptShowsReturnedPermissionMode(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/3.29/sites/site-1/projects":
			_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><projects><project id="root" name="Root" contentPermissions="ManagedByOwner"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
		case r.Method == http.MethodPut && r.URL.Path == "/api/3.29/sites/site-1/projects/root":
			_, _ = io.WriteString(w, `<tsResponse><project id="root" name="Root" contentPermissions="LockedToProject" controllingPermissionsProjectId="root"/></tsResponse>`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", 500)
		}
	}))
	defer server.Close()
	output := runGroupOneCLI(t, diagnosticOptions(t, server), "content", "project", "update", "--project-id", "root", "--content-permissions", "LockedToProject", "--environment", "test")
	resultIndex := strings.Index(output, "result:")
	if resultIndex < 0 || !strings.Contains(output[resultIndex:], "content_permissions: LockedToProject") || !strings.Contains(output[resultIndex:], "controlling_permissions_project_luid: root") {
		t.Fatalf("compact receipt omitted returned change: %s", output)
	}
}

func TestProjectUpdateVerifiesUnchangedExplicitPermissions(t *testing.T) {
	var writes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
			fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><projects><project id="root" name="Root" contentPermissions="ManagedByOwner"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/projects/root"):
			writes.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), `name="Renamed"`) || strings.Contains(string(body), "contentPermissions") {
				t.Errorf("expected only a rename, got %s, err=%v", body, err)
			}
			w.Header().Set("X-Tableau-Request-Id", "update-receipt")
			io.WriteString(w, `<tsResponse><project id="root" name="Renamed" contentPermissions="LockedToProject"/></tsResponse>`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	var output strings.Builder
	code := app.Run(t.Context(), []string{"content", "project", "update", "--project-id", "root", "--new-name", "Renamed", "--content-permissions", "ManagedByOwner", "--environment", "test", "--json", "--full"}, &output, diagnosticOptions(t, server))
	var envelope struct {
		Output project.UpdateOutput
		Error  errs.Payload
	}
	if err := json.Unmarshal([]byte(output.String()), &envelope); err != nil {
		t.Fatal(err)
	}
	receipt, failure := envelope.Output.Result, envelope.Error
	if code == 0 || writes.Load() != 1 || receipt == nil || receipt.Status != "partial" || receipt.TableauRequestID != "update-receipt" || receipt.Project.ContentPermissions != "LockedToProject" {
		t.Fatalf("code=%d writes=%d output=%s", code, writes.Load(), output.String())
	}
	if failure.Resource != "root" || failure.Phase != "verification" || failure.Outcome != "confirmed" || failure.Retryable == nil || *failure.Retryable {
		t.Errorf("incorrect recovery guidance: %+v", failure)
	}
}
