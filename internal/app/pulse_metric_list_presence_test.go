package app_test

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestPulseMetricListOnlyReportsObservedDefaults(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.29/auth/signin":
			_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case "/api/-/pulse/definitions/alpha/metrics":
			_, _ = io.WriteString(w, `{"metrics":[
                {"id":"unknown","definition_id":"alpha"},
                {"id":"variant","definition_id":"alpha","is_default":false},
                {"id":"default","definition_id":"alpha","is_default":true}
            ]}`)
		case "/api/-/pulse/definitions/beta/metrics":
			_, _ = io.WriteString(w, `{"metrics":[{"id":"other","definition_id":"beta"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	options := pulseEfficiencyOptions(t, server)
	for _, scope := range [][]string{nil, {"--definition-id", "beta"}, {"--cache"}, {"--cache", "--definition-id", "beta"}} {
		for _, flags := range [][]string{nil, {"--full"}, {"--json"}, {"--json", "--full"}} {
			args := append([]string{"pulse", "metric", "list", "--definition-id", "alpha"}, scope...)
			args = append(args, flags...)
			var out bytes.Buffer
			if app.Run(t.Context(), args, &out, options) != 0 {
				t.Fatalf("%v: %s", args, &out)
			}
			result := decodeAuditOutput(t, out.Bytes(), slices.Contains(flags, "--json"))
			if slices.Contains(scope, "--definition-id") {
				items, _ := result["items"].([]any)
				if len(items) != 2 {
					t.Fatalf("%v: %s", args, &out)
				}
				result = items[0].(map[string]any)["result"].(map[string]any)
			}
			rows, _ := result["metrics"].([]any)
			if len(rows) != 3 {
				t.Fatalf("%v: %s", args, &out)
			}
			metrics := make(map[string]map[string]any)
			for _, row := range rows {
				metric := row.(map[string]any)
				metrics[metric["luid"].(string)] = metric
			}
			_, present := metrics["unknown"]["is_default"]
			if metrics["unknown"] == nil || present || metrics["variant"]["is_default"] != false || metrics["default"]["is_default"] != true {
				t.Errorf("%v: unexpected default statuses in %v", args, rows)
			}
		}
	}
}
