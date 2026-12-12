package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestOverlappingProjectPagesRequireExactIdentityThroughCLI(t *testing.T) {
	var creates atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/projects") {
			creates.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `<tsResponse><project id="new" name="East"/></tsResponse>`)
			return
		}
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/projects") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%s" pageSize="1" totalAvailable="2"/><projects><project id="ops" name="Operations" topLevelProject="true"/></projects></tsResponse>`, r.URL.Query().Get("pageNumber"))
	}))
	defer server.Close()
	options := diagnosticOptions(t, server)
	base := []string{"content", "project", "--environment", "test", "--json"}
	for _, args := range [][]string{
		{"create", "--name", "East", "--preview"},
		{"create", "--name", "East"},
		{"inspect", "--project", "Operations"},
		{"inspect", "--project-id", "missing"},
	} {
		var output strings.Builder
		if code := app.Run(t.Context(), append(base, args...), &output, options); code == 0 || !strings.Contains(output.String(), "project hierarchy is incomplete") {
			t.Errorf("%v exit=%d output=%s", args, code, output.String())
		}
	}
	if creates.Load() != 0 {
		t.Errorf("sent %d creates without a complete collision check", creates.Load())
	}
	known := runGroupOneCLI(t, options, append(base, "inspect", "--project-id", "ops")...)
	if !strings.Contains(known, `"luid":"ops"`) {
		t.Errorf("lost known project: %s", known)
	}
}

func TestProjectLiteralNamesThroughCLI(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/projects") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="2"/><projects><project id="root" name=" Root "/><project id="child" name=" Ops " parentProjectId="root"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
	}))
	defer server.Close()
	options := diagnosticOptions(t, server)
	list := runGroupOneCLI(t, options, "content", "project", "list", "--environment", "test", "--json")
	if !strings.Contains(list, `"name":" Ops "`) {
		t.Errorf("list lost original name: %s", list)
	}
	inspect := runGroupOneCLI(t, options, "content", "project", "inspect", "--environment", "test", "--project", " Root / Ops ", "--json")
	if !strings.Contains(inspect, `"luid":"child"`) || !strings.Contains(inspect, `"path":" Root / Ops "`) {
		t.Errorf("inspect lost literal path: %s", inspect)
	}
	update := runGroupOneCLI(t, options, "content", "project", "update", "--environment", "test", "--id", "child", "--new-name", " Ops ", "--json")
	if !strings.Contains(update, `"status":"unchanged"`) || !strings.Contains(update, `"no_op":true`) {
		t.Errorf("identical rename: %s", update)
	}
}

func TestNamedPullMatchesOnlyTheValidatedProject(t *testing.T) {
	for _, kind := range []string{"flow", "datasource", "workbook"} {
		t.Run(kind, func(t *testing.T) {
			var reads atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				switch {
				case strings.HasSuffix(r.URL.Path, "/projects"):
					first, second := "Target", "Other"
					if reads.Add(1) > 1 {
						first, second = second, first
					}
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="a" name="%s"/><project id="b" name="%s"/></projects></tsResponse>`, first, second)
				case strings.HasSuffix(r.URL.Path, "/"+kind+"s"):
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><%[1]ss><%[1]s id="correct-id" name="Daily" fileType="tfl"><project id="a" name="Target"/></%[1]s><%[1]s id="wrong-id" name="Daily" fileType="tfl"><project id="b" name="Other"/></%[1]s></%[1]ss></tsResponse>`, kind)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			createNamedWorkspace(t, options.ConfigPath, "work")
			var out strings.Builder
			code := app.Run(t.Context(), []string{"content", kind, "pull", "--environment", "test", "--workspace", "work", "--name", "Daily", "--project", "Target", "--preview", "--json"}, &out, options)
			if code != 0 || !strings.Contains(out.String(), `"luid":"correct-id"`) || reads.Load() != 1 {
				t.Fatalf("code=%d reads=%d output=%s", code, reads.Load(), out.String())
			}
		})
	}
}

func TestLineagePullRechecksProjectAmbiguityBetweenBatchItems(t *testing.T) {
	base, _ := newGroupOneTableauServer(t)
	defer base.Close()
	var reads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects") && reads.Add(1) > 1 {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="3"/><projects><project id="root" name="Department"/><project id="project-ops" name="Operations" parentProjectId="root"/><project id="other" name="Operations" parentProjectId="root"/></projects></tsResponse>`)
			return
		}
		base.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	options := diagnosticOptions(t, server)
	createNamedWorkspace(t, options.ConfigPath, "first")
	createNamedWorkspace(t, options.ConfigPath, "second")
	batch := writePullIdentityBatch(t, `[{"name":"Daily Prep","project":"Department/Operations","workspace":"first"},{"name":"Daily Prep","project":"Department/Operations","workspace":"second"}]`)
	var out strings.Builder
	code := app.Run(t.Context(), []string{"catalog", "lineage", "pull", "--kind", "flow", "--environment", "test", "--batch-file", batch, "--preview", "--json"}, &out, options)
	if code == 0 || !strings.Contains(out.String(), "ambiguous") || reads.Load() != 2 {
		t.Fatalf("code=%d reads=%d output=%s", code, reads.Load(), out.String())
	}
}
