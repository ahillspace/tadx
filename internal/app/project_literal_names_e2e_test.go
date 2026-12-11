package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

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
