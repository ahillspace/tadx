package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFlowInspectNamedDetail(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	for _, tc := range []struct {
		label                     string
		selector                  []string
		detailName, detailProject string
		wantError                 string
		wantGets                  int32
	}{
		{label: "project ID", selector: []string{"--name", "Shared Flow", "--project-id", "project-1"}, detailName: "Shared Flow", detailProject: "project-1", wantGets: 2},
		{label: "path", selector: []string{"--name", "Shared Flow", "--project", "Operations"}, detailName: "Shared Flow", detailProject: "project-1", wantGets: 2},
		{label: "ambiguous", selector: []string{"--name", "Duplicate", "--project-id", "project-1"}, wantError: "ambiguous", wantGets: 1},
		{label: "renamed", selector: []string{"--name", "Shared Flow", "--project-id", "project-1"}, detailName: "Renamed", detailProject: "project-1", wantError: "flow name or project changed during inspection", wantGets: 2},
		{label: "moved", selector: []string{"--name", "Shared Flow", "--project", "Operations"}, detailName: "Shared Flow", detailProject: "project-2", wantError: "flow name or project changed during inspection", wantGets: 2},
		{label: "missing", selector: []string{"--name", "Shared Flow", "--project-id", "project-1"}, wantError: "flow.inspect.resolve", wantGets: 2},
	} {
		t.Run(tc.label, func(t *testing.T) {
			base := projectSelectorFixture(t)
			var gets atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/flows/") && gets.Add(1) > 1 {
					if tc.detailName != "" {
						_, _ = fmt.Fprintf(w, `<tsResponse><flow id="flow-1" name="%s" fileType="tflx"><project id="%s" name="Operations"/><owner id="user-1"/></flow><flowOutputSteps><flowOutputStep id="step-2" name="Updated"/></flowOutputSteps></tsResponse>`, tc.detailName, tc.detailProject)
						return
					}
					http.NotFound(w, r)
					return
				}
				base(w, r)
			}))
			defer server.Close()
			config := writePhaseOneConfig(t, server.URL)
			inspect := func(client *http.Client, wantError, wantStep string, selector ...string) {
				t.Helper()
				args := append([]string{"content", "flow", "inspect", "--environment", "production", "--full", "--json"}, selector...)
				var output strings.Builder
				exit := runProjectSelectorCLI(t, config, client, args, &output)
				if wantError != "" {
					if exit == 0 || !strings.Contains(output.String(), wantError) {
						t.Fatalf("exit=%d output=%s, want %s", exit, output.String(), wantError)
					}
				} else if exit != 0 || !strings.Contains(output.String(), wantStep) {
					t.Fatalf("exit=%d output=%s, want flow detail", exit, output.String())
				}
			}
			inspect(server.Client(), "", "step-1", "--id", "flow-1")
			if got := gets.Load(); got != 1 {
				t.Fatalf("by-ID detail requests = %d, want 1", got)
			}
			wantCachedStep := "step-2"
			if tc.wantError != "" {
				wantCachedStep = "step-1"
			}
			inspect(server.Client(), tc.wantError, "step-2", tc.selector...)
			inspect(&http.Client{Transport: projectSelectorFailingTransport{}}, "", wantCachedStep, "--cache", "--id", "flow-1")
			if got := gets.Load(); got != tc.wantGets {
				t.Fatalf("flow detail requests = %d, want %d", got, tc.wantGets)
			}
		})
	}
}
