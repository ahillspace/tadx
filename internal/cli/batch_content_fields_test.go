package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/capability"
	"github.com/ahillspace/tadx/internal/cli"
)

func TestContentBatchReplacementFields(t *testing.T) {
	for _, tc := range []struct{ operation, rows, problem string }{
		{"project create", `{"name":"First"},{"name":"Bad/Name"}`, "slash"},
		{"project create", `{"name":"First"},{"name":"Second","content-permissions":"bad"}`, "permissions"},
		{"project update", `{"id":"one","description":""},{"id":"two","new-name":"Bad/Name"}`, "slash"},
		{"project update", `{"id":"one","description":""},{"id":"two","content-permissions":"bad"}`, "permissions"},
		{"workbook update", `{"id":"one","description":""},{"id":"two","new-name":""}`, "empty"},
		{"workbook update", `{"id":"one","description":""},{"id":"two","owner-id":"bad owner"}`, "whitespace"},
		{"datasource update", `{"id":"one","new-name":"First"},{"id":"two","new-name":" Second"}`, "whitespace"},
		{"datasource update", `{"id":"one","new-name":"First"},{"id":"two","owner-id":"bad owner"}`, "whitespace"},
		{"flow update", `{"id":"one","owner-id":"owner"},{"id":"two","owner-id":"bad owner"}`, "whitespace"},
		{"project move", `{"id":"one","parent":"Target"},{"id":"two","parent":"   "}`, "parent"},
		{"project move", `{"id":"one","parent-id":"Target"},{"id":"two","parent-id":"   "}`, "whitespace"},
		{"workbook move", `{"id":"one","destination-project":"Target"},{"id":"two","destination-project":"   "}`, "destination"},
		{"workbook move", `{"id":"one","destination-project-id":"Target"},{"id":"two","destination-project-id":"   "}`, "whitespace"},
		{"datasource move", `{"id":"one","destination-project":"Target"},{"id":"two","destination-project":"   "}`, "destination"},
		{"datasource move", `{"id":"one","destination-project-id":"Target"},{"id":"two","destination-project-id":"   "}`, "whitespace"},
		{"flow move", `{"id":"one","destination-project":"Target"},{"id":"two","destination-project":"   "}`, "destination"},
		{"flow move", `{"id":"one","destination-project-id":"Target"},{"id":"two","destination-project-id":"   "}`, "whitespace"},
		{"project update", `{"id":"one","description":""}`, ""},
		{"workbook update", `{"id":"one","description":""}`, ""},
	} {
		t.Run(tc.operation+"/"+tc.problem, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "batch.json")
			if err := os.WriteFile(file, []byte(`{"items":[`+tc.rows+`]}`), 0600); err != nil {
				t.Fatal(err)
			}
			spy := &previewActionSpy{}
			deps := previewDependencies(spy)
			deps.BatchOptions = capability.BatchOptions()
			root := cli.NewRoot(deps)
			root.SetArgs(append(strings.Fields("content "+tc.operation), "--environment", "test", "--preview", "--batch-file", file))
			err := root.ExecuteContext(t.Context())
			if tc.problem == "" {
				if err != nil || spy.calls != 1 {
					t.Fatalf("clear description: calls=%d err=%v", spy.calls, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "batch item 2") || !strings.Contains(err.Error(), tc.problem) || spy.calls != 0 {
				t.Fatalf("calls=%d err=%v", spy.calls, err)
			}
		})
	}
}
