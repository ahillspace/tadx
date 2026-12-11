package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/contentlabel"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/commandhint"
)

func TestLabelListContinuation(t *testing.T) {
	second := strings.NewReplacer("label-1", "label-2", "Warning", "Sensitive", "Custom", "Sensitivity").Replace(labelFixtureBefore)
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalogMetadataSignIn(w, r) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/3.29/sites/site-1/labels" || r.URL.Query().Get("categories") != "Custom,Sensitivity" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		io.WriteString(w, "<tsResponse><labelList>"+second+labelFixtureBefore+"</labelList></tsResponse>")
	}))
	defer server.Close()
	opts := catalogMetadataOptions(t, server, false)
	run := func(args ...string) contentlabel.ListOutput {
		t.Helper()
		var out bytes.Buffer
		var result contentlabel.ListOutput
		code := app.Run(t.Context(), append(args, "--json"), &out, opts)
		if code != 0 || json.Unmarshal(out.Bytes(), &result) != nil || result.Status != "listed" || result.Total != 2 || len(result.Items) != result.Returned {
			t.Fatalf("list exit %d: %s", code, &out)
		}
		return result
	}
	first := run("catalog", "label", "list", "--env", "production", "--type", "table", "--target-id", "table-1", "--category", "Custom", "--category", "Sensitivity", "--limit", "1")
	continuation := strings.TrimPrefix(first.NextCommand, commandhint.Command("--config", opts.ConfigPath)+" ")
	if first.Returned != 1 || first.Items[0].LUID != "label-1" || !first.MoreAvailable || continuation != "catalog label list --type table --target-id table-1 --limit 2 --category Custom --category Sensitivity --environment production" {
		t.Fatalf("bounded list: %+v", first)
	}
	all := run(append(strings.Fields(continuation), "--full")...)
	if all.Returned != 2 || all.Items[1].LUID != "label-2" || all.MoreAvailable || all.NextCommand != "" {
		t.Fatalf("continued list: %+v", all)
	}
}
