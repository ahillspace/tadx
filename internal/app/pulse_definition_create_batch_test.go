package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestPulseCreateBatchNames(t *testing.T) {
	args := []string{"pulse", "definition", "create", "--environment", "test", "--datasource-id", "ds-1", "--measure-field", "Revenue", "--date-field", "Order Date", "--dimension", "Region", "--json"}
	batch := func(rows string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "definitions.json")
		if err := os.WriteFile(path, []byte(`{"items":`+rows+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	distinct := batch(`[{"name":"West","filter":["Region=West"]},{"name":"East","filter":["Region=East"]}]`)
	duplicate := batch(`[{"name":"West","filter":["Region=West"]},{"name":"West","filter":["Region=East"]}]`)
	for _, tc := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"execute", []string{"--name", "West", "--name=East"}, "specify --name once or use --batch-file"},
		{"preview", []string{"--preview", "--name", "West", "--name", "East"}, "specify --name once or use --batch-file"},
		{"with file", []string{"--batch-file", distinct, "--name=", "--name=East"}, "specify --name once or use --batch-file"},
		{"equivalent definitions", []string{"--batch-file", batch(`[{"name":"West"},{"name":"East","aggregation":"sum","temporality":"over_time","description":"Different"}]`)}, "duplicates batch item 1"},
		{"equivalent filters", []string{"--preview", "--batch-file", batch(`[{"name":"West","filter":["Region=W","Region=E"]},{"name":"East","filter":["Region=E","Region=W","Region=W"]}]`)}, "duplicates batch item 1"},
		{"duplicate names", []string{"--batch-file", duplicate}, "duplicates batch item 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("invalid batch reached Tableau: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer server.Close()
			var out bytes.Buffer
			code := app.Run(t.Context(), append(args, tc.flags...), &out, diagnosticOptions(t, server))
			if code != 2 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("code=%d output=%s", code, out.String())
			}
		})
	}

	t.Run("distinct specifications", func(t *testing.T) {
		server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if diagnosticSignIn(w, r) {
				return
			}
			switch r.Method + " " + r.URL.Path {
			case "GET /api/3.29/sites/site-1/datasources/ds-1":
				_, _ = io.WriteString(w, `<tsResponse><datasource id="ds-1" name="Orders"><project id="project-1" name="Test"/></datasource></tsResponse>`)
			case "GET /api/3.29/sites/site-1/datasources/ds-2":
				_, _ = io.WriteString(w, `<tsResponse><datasource id="ds-2" name="Returns"><project id="project-1" name="Test"/></datasource></tsResponse>`)
			case "POST /api/v1/vizql-data-service/read-metadata":
				_, _ = io.WriteString(w, `{"data":[{"fieldName":"Revenue","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Profit","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Order Date","dataType":"DATE","fieldRole":"DIMENSION"},{"fieldName":"Region","dataType":"STRING","fieldRole":"DIMENSION"}]}`)
			case "GET /api/-/pulse/definitions":
				_, _ = io.WriteString(w, `{"definitions":[]}`)
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()
		for _, tc := range []struct{ file, secondName string }{
			{distinct, "East"},
			{batch(`[{"name":"West"},{"name":"East","measure-field":"Profit"}]`), "East"},
			{batch(`[{"name":"West","filter":["Region=W"]},{"name":"East","filter":["Region=W "]}]`), "East"},
			{batch(`[{"name":"West"},{"name":"West","datasource-id":"ds-2"}]`), "West"},
		} {
			var out bytes.Buffer
			code := app.Run(t.Context(), append(args, "--batch-file", tc.file, "--preview"), &out, diagnosticOptions(t, server))
			var result struct {
				Succeeded int
				Items     []struct {
					Result struct{ Plan struct{ Name string } }
				}
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || code != 0 || result.Succeeded != 2 || len(result.Items) != 2 || result.Items[0].Result.Plan.Name != "West" || result.Items[1].Result.Plan.Name != tc.secondName {
				t.Fatalf("code=%d output=%s", code, out.String())
			}
		}
	})
}

func TestPulseDefinitionBatchRejectsInvalidSecondRowBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		verb       string
		flags      []string
		rows, want string
	}{
		{"create", []string{"--datasource-id", "ds-1", "--measure-field", "Revenue", "--date-field", "Order Date", "--dimension", "Region"}, `[{"name":"West"},{"name":"East","aggregation":"INVALID"}]`, "Pulse definition intent is invalid"},
		{"publish", []string{"--workspace", "local"}, `[{"id":"first","datasource-map":["a=b"]},{"id":"second","datasource-map":["invalid"]}]`, "Invalid explicit datasource mapping"},
	} {
		for _, mode := range []string{"execute", "preview"} {
			t.Run(tc.verb+"/"+mode, func(t *testing.T) {
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					t.Errorf("invalid batch reached Tableau: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				defer server.Close()
				args := []string{"pulse", "definition", tc.verb, "--environment", "test", "--json", "--batch-file", writePullIdentityBatch(t, tc.rows)}
				if mode == "preview" {
					args = append(args, "--preview")
				}
				var out bytes.Buffer
				code := app.Run(t.Context(), append(args, tc.flags...), &out, diagnosticOptions(t, server))
				if code != 2 || !strings.Contains(out.String(), "batch item 2: "+tc.want) {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
			})
		}
	}
}
