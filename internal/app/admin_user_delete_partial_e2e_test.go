package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	userops "github.com/ahillspace/tadx/actions/admin/user"
	"github.com/ahillspace/tadx/internal/app"
)

func TestAdminUserDeleteRetainsUnlicensedPartialOutcomeThroughCLI(t *testing.T) {
	var gets, deletes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/auth/signin":
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"admin-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/users/user-1":
			gets.Add(1)
			role := "Viewer"
			if gets.Load() == 3 {
				role = "Unlicensed"
			}
			_, _ = fmt.Fprintf(writer, `<tsResponse><user id="user-1" name="alex@example.com" siteRole="%s"/></tsResponse>`, role)
		case request.Method == http.MethodDelete && request.URL.Path == "/api/3.29/sites/site-1/users/user-1":
			deletes.Add(1)
			writer.Header().Set("X-Tableau-Request-Id", "delete-request")
			writer.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(writer, `<tsResponse><error code="409003"><summary>User asset conflict</summary><detail>The specified user still owns content and cannot be deleted.</detail></error></tsResponse>`)
		default:
			t.Errorf("unexpected Tableau request: %s %s", request.Method, request.URL.Path)
			http.Error(writer, "unexpected request", http.StatusNotFound)
		}
	}))
	defer server.Close()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := fmt.Sprintf("version: 1\ndefault_environment: production\nenvironments:\n  production:\n    url: %s\n    site_content_url: team-site\n    auth:\n      type: pat\n      pat_name_env: PROD_DELETE_PAT_NAME\n      pat_secret_env: PROD_DELETE_PAT_SECRET\n", server.URL)
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROD_DELETE_PAT_NAME", "pat-name")
	t.Setenv("PROD_DELETE_PAT_SECRET", "pat-secret")

	var output bytes.Buffer
	code := app.Run(context.Background(), []string{"admin", "user", "delete", "--environment", "production", "--id", "user-1", "--json"}, &output, withSiteMutationConsent(t, app.Options{ConfigPath: configPath, HTTPClient: server.Client()}, true))
	if code == 0 || deletes.Load() != 1 || gets.Load() != 3 || !json.Valid(output.Bytes()) {
		t.Fatalf("code=%d gets=%d deletes=%d output=%s", code, gets.Load(), deletes.Load(), output.String())
	}
	var document struct {
		Output struct {
			Details string `json:"details"`
			Result  struct {
				Status        string `json:"status"`
				UserLUID      string `json:"user_luid"`
				RemovalStatus string `json:"removal_status"`
				LicenseStatus string `json:"license_status"`
			} `json:"result"`
			Help []string `json:"help"`
		} `json:"output"`
		Error struct {
			ID               string `json:"id"`
			UpstreamCode     string `json:"upstream_code"`
			Phase            string `json:"phase"`
			Outcome          string `json:"outcome"`
			CorrectiveAction string `json:"corrective_action"`
		} `json:"error"`
	}
	if err := json.Unmarshal(output.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(document.Output.Details, "last --full --json") || !strings.Contains(document.Output.Details, "--config") {
		t.Fatalf("saved partial result lacks contextual expansion: %s", output.String())
	}
	result := document.Output.Result
	if result.Status != "unlicensed" || result.UserLUID != "user-1" || result.RemovalStatus != "refused" || result.LicenseStatus != "unlicensed" {
		t.Fatalf("result=%#v output=%s", result, output.String())
	}
	if document.Error.ID != "admin.user.delete.partial" || document.Error.UpstreamCode != "409003" || document.Error.Phase != "verification" || document.Error.Outcome != "confirmed" || !strings.Contains(document.Error.CorrectiveAction, "admin user inspect") || strings.Contains(document.Error.CorrectiveAction, "Run without --preview") {
		t.Fatalf("error=%#v output=%s", document.Error, output.String())
	}
}

func TestAdminUserDeleteRevalidatesUsernameMatch(t *testing.T) {
	for _, tc := range []struct {
		name, detailName, detailRole         string
		missingRole, preview, changed, batch bool
		details                              int32
	}{
		{name: "stable batch", detailName: "selected", detailRole: "Viewer", batch: true, details: 2},
		{name: "renamed batch", detailName: "Selected", detailRole: "Viewer", batch: true, changed: true, details: 1},
		{name: "renamed batch preview", detailName: "other", detailRole: "Viewer", batch: true, preview: true, changed: true, details: 1},
		{name: "stable", detailName: "selected", detailRole: "Viewer", details: 1},
		{name: "renamed", detailName: "other", detailRole: "Viewer", changed: true, details: 1},
		{name: "role changed", detailName: "selected", detailRole: "Creator", changed: true, details: 1},
		{name: "missing role", detailName: "selected", detailRole: "Viewer", missingRole: true, details: 2},
		{name: "missing role preview", detailName: "selected", detailRole: "Viewer", missingRole: true, preview: true, details: 1},
		{name: "renamed before role lookup", detailName: "other", detailRole: "Viewer", missingRole: true, changed: true, details: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lists, details, deletes atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				const users = "/api/3.29/sites/site-1/users"
				switch {
				case r.Method == http.MethodGet && r.URL.Path == users:
					lists.Add(1)
					role := ` siteRole="Viewer"`
					if tc.missingRole {
						role = ""
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><users><user id="u" name="selected"%s/></users></tsResponse>`, r.URL.Query().Get("pageSize"), role)
				case r.Method == http.MethodGet && r.URL.Path == users+"/u":
					details.Add(1)
					_, _ = fmt.Fprintf(w, `<tsResponse><user id="u" name="%s" siteRole="%s"/></tsResponse>`, tc.detailName, tc.detailRole)
				case r.Method == http.MethodDelete && r.URL.Path == users+"/u":
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			args := []string{"admin", "user", "delete", "--environment", "test", "--json"}
			if tc.batch {
				path := filepath.Join(t.TempDir(), "users.json")
				if err := os.WriteFile(path, []byte(`{"items":[{"username":"selected"}]}`), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--batch-file", path)
			} else {
				args = append(args, "--username", "selected")
			}
			if tc.preview {
				args = append(args, "--preview")
			}
			var output bytes.Buffer
			code := app.Run(t.Context(), args, &output, diagnosticOptions(t, server))
			type failure struct{ ID, Resource, Phase, Outcome string }
			var document struct {
				Plan  userops.DeletePlan
				Error failure
				Items []struct {
					Result struct{ Plan userops.DeletePlan }
					Error  failure
				}
			}
			if err := json.Unmarshal(output.Bytes(), &document); err != nil {
				t.Fatal(err)
			}
			if tc.batch {
				if len(document.Items) != 1 {
					t.Fatalf("expected one item: %s", output.String())
				}
				document.Plan = document.Items[0].Result.Plan
				document.Error = document.Items[0].Error
			}
			if lists.Load() != 1 || details.Load() != tc.details {
				t.Fatalf("lists=%d details=%d deletes=%d output=%s", lists.Load(), details.Load(), deletes.Load(), output.String())
			}
			if tc.changed {
				failure := document.Error
				if code == 0 || deletes.Load() != 0 || failure.ID != "admin.user.delete.target_changed" || failure.Resource != "u" || failure.Phase != "validation" || failure.Outcome != "not_attempted" {
					t.Fatalf("code=%d deletes=%d output=%s", code, deletes.Load(), output.String())
				}
				return
			}
			wantDeletes := int32(1)
			if tc.preview {
				wantDeletes = 0
			}
			if code != 0 || deletes.Load() != wantDeletes || document.Plan.Target != (userops.DeleteUser{LUID: "u", Name: "selected", SiteRole: "Viewer"}) || document.Plan.OwnershipReassignment {
				t.Fatalf("code=%d deletes=%d output=%s", code, deletes.Load(), output.String())
			}
		})
	}
}
