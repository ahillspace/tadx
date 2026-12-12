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
