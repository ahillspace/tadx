package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProjectDiscoveryAcrossInspectBatch(t *testing.T) {
	var reads atomic.Int32
	var renamed atomic.Bool
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/projects") {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		name := "Original"
		if renamed.Load() {
			name = "Renamed"
		}
		page := r.URL.Query().Get("pageNumber")
		item := fmt.Sprintf(`<project id="root" name="%s"/>`, name)
		if page == "2" {
			item = `<project id="child" name="Operations" parentProjectId="root"/>`
		}
		fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%s" pageSize="1" totalAvailable="2"/><projects>%s</projects></tsResponse>`, page, item)
	}))
	defer server.Close()
	opts := diagnosticOptions(t, server)
	for _, root := range []string{"Original", "Renamed"} {
		renamed.Store(root == "Renamed")
		code, doc := resultContractJSON(t, []string{"content", "project", "inspect", "--env", "test", "--id", "child", "--id", "missing", "--id", "root"}, opts)
		items, _ := doc["items"].([]any)
		if code != 1 || len(items) != 3 {
			t.Fatalf("exit=%d batch=%v", code, doc)
		}
		child := contractObject(t, contractObject(t, items[0])["result"])
		failure := contractObject(t, contractObject(t, items[1])["error"])
		parent := contractObject(t, contractObject(t, items[2])["result"])
		if contractObject(t, child["project"])["path"] != root+"/Operations" || failure["id"] != "project.inspect.resolve" || contractObject(t, parent["project"])["path"] != root {
			t.Fatalf("batch=%v", doc)
		}
		if n := reads.Swap(0); n != 2 {
			t.Errorf("%s project reads=%d, want two pages once", root, n)
		}
	}
}

func TestProjectDiscoveryForContentSelectors(t *testing.T) {
	var reads atomic.Int32
	fixture := projectSelectorFixture(t)
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects") {
			reads.Add(1)
			writeProjectSelectorPage(w, r, "projects", `<project id="project-1" name="Operations"/><project id="child" name="Sales" parentProjectId="project-1"/><project id="literal" name="Operations/Sales"/>`, 3)
			return
		}
		fixture(w, r)
	}))
	defer server.Close()
	opts := diagnosticOptions(t, server)
	for _, test := range []struct{ kind, name, id string }{
		{"workbook", "Shared Workbook", "wb-1"},
		{"flow", "Shared Flow", "flow-1"},
		{"datasource", "Shared Datasource", "ds-1"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			args := []string{"content", test.kind, "inspect", "--env", "test"}
			code, doc := resultContractJSON(t, append(args, "--name", test.name, "--project", "Operations"), opts)
			if code != 0 || contractObject(t, doc[test.kind])["luid"] != test.id {
				t.Fatalf("exit=%d inspect=%v", code, doc)
			}
			if n := reads.Swap(0); n != 1 {
				t.Errorf("single inspect project reads=%d, want one", n)
			}

			batch := writePullIdentityBatch(t, fmt.Sprintf(`[{"name":%q,"project":"Operations"},{"name":"Other","project":"Operations/Sales"}]`, test.name))
			code, doc = resultContractJSON(t, append(args, "--batch-file", batch), opts)
			items, _ := doc["items"].([]any)
			if code != 1 || len(items) != 2 {
				t.Fatalf("exit=%d batch=%v", code, doc)
			}
			success := contractObject(t, contractObject(t, items[0])["result"])
			failure := contractObject(t, contractObject(t, items[1])["error"])
			cause, _ := failure["upstream_cause"].(string)
			if contractObject(t, success[test.kind])["luid"] != test.id || !strings.Contains(cause, "ambiguous") {
				t.Fatalf("batch=%v", doc)
			}
			if n := reads.Swap(0); n != 1 {
				t.Errorf("batch project reads=%d, want one", n)
			}
		})
	}
}

func TestProjectDiscoveryMissingDisplayPathPreservesContentFailure(t *testing.T) {
	fixture := projectSelectorFixture(t)
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects") {
			writeProjectSelectorPage(w, r, "projects", "", 0)
			return
		}
		fixture(w, r)
	}))
	defer server.Close()
	code, doc := resultContractJSON(t, []string{"content", "flow", "inspect", "--env", "test", "--id", "flow-1"}, diagnosticOptions(t, server))
	failure := contractObject(t, doc["error"])
	if code != 1 || failure["id"] != "flow.inspect.resolve" {
		t.Fatalf("missing project misclassified as missing flow: exit=%d result=%v", code, doc)
	}
}
