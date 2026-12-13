package app_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestProjectCreateRejectsExplicitBlankParentBeforeRemoteAccess(t *testing.T) {
	for _, test := range []struct {
		name  string
		flags []string
		row   string
	}{
		{name: "empty path", flags: []string{"--parent", ""}},
		{name: "blank path preview", flags: []string{"--parent", "  ", "--preview"}},
		{name: "empty ID", flags: []string{"--parent-id", ""}},
		{name: "blank ID", flags: []string{"--parent-id", "  "}},
		{name: "empty path with ID", flags: []string{"--parent=", "--parent-id", "p1"}},
		{name: "empty ID with path", flags: []string{"--parent-id=", "--parent", "Team"}},
		{name: "batch blank path", row: `"parent":"  "`},
		{name: "batch empty ID", row: `"parent-id":""`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "unexpected request", http.StatusBadRequest)
			}))
			defer server.Close()
			args := []string{"content", "project", "create", "--environment", "test", "--json"}
			if test.row != "" {
				batch := filepath.Join(t.TempDir(), "items.json")
				body := fmt.Sprintf(`{"items":[{"name":"Root"},{"name":"Child",%s}]}`, test.row)
				if err := os.WriteFile(batch, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--batch-file", batch)
			} else {
				args = append(args, "--name", "Child")
				args = append(args, test.flags...)
			}
			var out strings.Builder
			code := app.Run(t.Context(), args, &out, diagnosticOptions(t, server))
			if code != 2 || requests.Load() != 0 || !strings.Contains(out.String(), `"kind":"usage"`) || !strings.Contains(out.String(), "parent") {
				t.Fatalf("code=%d requests=%d output=%s", code, requests.Load(), out.String())
			}
		})
	}
}
