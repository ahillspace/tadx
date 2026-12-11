package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNativeBatchPublishPreviewPlansEachFileOnce(t *testing.T) {
	for _, tc := range []struct{ kind, extension, definition string }{
		{"workbook", ".twb", "<workbook/>"},
		{"datasource", ".tds", "<datasource/>"},
		{"flow", ".tfl", `{"nodes":{}}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var projects, collisions atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
					projects.Add(1)
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+tc.kind+"s"):
					collisions.Add(1)
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="0"/><%ss/></tsResponse>`, r.URL.Query().Get("pageSize"), tc.kind)
				default:
					t.Errorf("unexpected %s %s during preview", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			runtime, _ := datasourceLifecycleRuntime(t, server)
			args := []string{"content", tc.kind, "publish", "--environment", "production", "--project-id", "project-1", "--preview", "--json", "--full"}
			if tc.kind == "datasource" {
				args = append(args, "--create")
			}
			names := []string{"Weekly", "Daily"}
			for _, name := range names {
				file := filepath.Join(t.TempDir(), name+tc.extension)
				if err := os.WriteFile(file, []byte(tc.definition), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--file", file)
			}
			var out bytes.Buffer
			if exit := Run(t.Context(), args, &out, Options{ConfigPath: runtime.configPath, HTTPClient: server.Client()}); exit != 0 {
				t.Fatalf("exit=%d %s", exit, out.String())
			}
			var batch struct {
				Items []struct {
					Status string
					Result struct{ Plan map[string]any }
				}
			}
			if err := json.Unmarshal(out.Bytes(), &batch); err != nil || len(batch.Items) != len(names) {
				t.Fatalf("batch preview: %v %s", err, out.String())
			}
			for i, item := range batch.Items {
				if item.Status != "succeeded" || item.Result.Plan[tc.kind+"_name"] != names[i] {
					t.Fatalf("item %d should preview %s: %s", i, names[i], out.String())
				}
			}
			if collisions.Load() != 2 || projects.Load() != 2 {
				t.Fatalf("two previews requested projects %d times and checked collisions %d times", projects.Load(), collisions.Load())
			}
		})
	}
}
