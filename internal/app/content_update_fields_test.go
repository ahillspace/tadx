package app_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestContentUpdateChecksRequestedUnchangedFields(t *testing.T) {
	for _, tc := range []struct {
		resource, flag, value string
		wantError             bool
	}{
		{"workbook", "--new-name", "Finance", true},
		{"datasource", "--new-name", "Finance", true},
		{"datasource", "--new-name", "Other", false},
		{"workbook", "--description", "Before", true},
		{"workbook", "--description", "After", false},
	} {
		t.Run(tc.resource+tc.flag+tc.value, func(t *testing.T) {
			var puts atomic.Int64
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				switch r.URL.Path {
				case "/api/3.29/auth/signin":
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1","contentUrl":""},"user":{"id":"user-1"}}}`)
				case "/api/3.29/sites/site-1/projects":
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><projects><project id="project-1" name="Operations"/></projects></tsResponse>`)
				case "/api/3.29/sites/site-1/" + tc.resource + "s/item-1":
					name, owner, description := "Finance", "user-1", "Before"
					if tc.flag == "--new-name" {
						name = tc.value
					} else {
						description = tc.value
					}
					if r.Method == http.MethodPut {
						puts.Add(1)
						body, err := io.ReadAll(r.Body)
						if err != nil || strings.Contains(string(body), "name=") || strings.Contains(string(body), "description=") || !strings.Contains(string(body), "user-2") {
							t.Errorf("unexpected update %s err=%v", body, err)
						}
						name, owner, description = "Other", "user-2", "After"
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><%[1]s id="item-1" name="%[2]s" description="%[3]s"><project id="project-1" name="Operations"/><owner id="%[4]s"/></%[1]s></tsResponse>`, tc.resource, name, description, owner)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()
			config := writePhaseOneConfig(t, server.URL)
			t.Setenv("PROD_PAT_NAME", "fixture-name")
			t.Setenv("PROD_PAT_SECRET", "fixture-secret")
			var output strings.Builder
			code := app.Run(t.Context(), []string{"content", tc.resource, "update", "--environment", "production", "--id", "item-1", "--owner-id", "user-2", tc.flag, tc.value, "--json"}, &output, withSiteMutationConsent(t, app.Options{ConfigPath: config, HTTPClient: server.Client()}, true))
			if puts.Load() != 1 || (code != 0) != tc.wantError || (tc.wantError && !strings.Contains(output.String(), `"status":"unknown"`)) {
				t.Fatalf("code=%d writes=%d output=%s", code, puts.Load(), output.String())
			}
		})
	}
}
