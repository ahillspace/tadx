package app_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLabelCategoryWriteValidation(t *testing.T) {
	var calls, reads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if catalogMetadataSignIn(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/3.29/sites/site-1/labelCategories" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		reads.Add(1)
		io.WriteString(w, `<tsResponse><labelCategoryList><labelCategory name="Legacy" description=""/><labelCategory name="warning" description="Built in"/></labelCategoryList></tsResponse>`)
	}))
	defer server.Close()
	opts := catalogMetadataOptions(t, server, true)
	for _, mode := range []string{"preview", "perform"} {
		run := func(args ...string) (int, map[string]any) {
			t.Helper()
			calls.Store(0)
			reads.Store(0)
			argv := append([]string{"admin", "label-category"}, args...)
			if mode == "preview" {
				argv = append(argv, "--preview")
			}
			return resultContractJSON(t, append(argv, "--environment", "production"), opts)
		}
		for _, args := range [][]string{
			{"create", "--name", "Data\nQuality", "--description", "Reviewed"},
			{"update", "--name", "Data\rQuality", "--description", "Reviewed"},
			{"update", "--name", "Legacy", "--new-name", "Data\x00Quality"},
		} {
			code, doc := run(args...)
			if code == 0 || calls.Load() != 0 || contractObject(t, doc["error"])["id"] != "admin.label.category."+args[0]+".usage" {
				t.Errorf("%s %q exit=%d requests=%d output=%v", mode, args, code, calls.Load(), doc)
			}
		}
		if mode == "preview" {
			code, doc := run("create", "--name", "Warning Signs", "--description", "Reviewed")
			if code != 0 || contractObject(t, contractObject(t, doc["plan"])["desired"])["name"] != "Warning Signs" {
				t.Errorf("custom name exit=%d output=%v", code, doc)
			}
		}
		for _, name := range []string{"Certi-fication", "WARNING", "sen_sitivity", "Warn ing", "warning"} {
			code, doc := run("create", "--name", name, "--description", "Reviewed")
			want := "admin.label.category.create.reserved"
			if name == "warning" {
				want = "admin.label.category.create.exists"
			}
			if code != 1 || reads.Load() != 1 || contractObject(t, doc["error"])["id"] != want || contractObject(t, contractObject(t, doc["output"])["plan"])["mode"] != mode {
				t.Errorf("%s %q exit=%d reads=%d output=%v", mode, name, code, reads.Load(), doc)
			}
		}
		code, doc := run("update", "--name", "Legacy", "--new-name", "Renamed")
		failure := contractObject(t, doc["error"])
		advice, _ := failure["corrective_action"].(string)
		if code != 1 || reads.Load() != 1 || failure["phase"] != "validation" || failure["outcome"] != "not_attempted" || !strings.Contains(advice, "--description") || contractObject(t, contractObject(t, doc["output"])["plan"])["mode"] != mode {
			t.Errorf("%s rename exit=%d reads=%d output=%v", mode, code, reads.Load(), doc)
		}
	}
}
