package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/capability"
	"github.com/ahillspace/tadx/internal/cli"
)

func TestMetricBatchValidatesBeforeDispatch(t *testing.T) {
	for _, tc := range []struct{ operation, rows string }{
		{"fork", `{"id":"one","period":"LAST_30_DAYS"},{"id":"two","period":"INVALID"}`},
		{"fork", `{"id":"one","period":"LAST_30_DAYS"},{"id":"two","filter":["Region=` + strings.Repeat("x", 257) + `"]}`},
		{"follow", `{"id":"one","user-id":"user"},{"id":"two","user-id":"bad user"}`},
		{"unfollow", `{"subscription-id":"one"},{"subscription-id":"bad subscription"}`},
		{"unfollow", `{"id":"one","group-id":"group"},{"id":"two","group-id":"bad group"}`},
		{"delete", `{"id":"one"},{"id":"bad metric"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "batch.json")
			if err := os.WriteFile(file, []byte(`{"items":[`+tc.rows+`]}`), 0600); err != nil {
				t.Fatal(err)
			}
			spy := &previewActionSpy{}
			deps := previewDependencies(spy)
			deps.BatchOptions = capability.BatchOptions()
			root := cli.NewRoot(deps)
			root.SetArgs([]string{"pulse", "metric", tc.operation, "--environment", "test", "--preview", "--batch-file", file})
			err := root.ExecuteContext(t.Context())
			if err == nil || !strings.Contains(err.Error(), "batch item 2") || spy.calls != 0 {
				t.Fatalf("calls=%d err=%v", spy.calls, err)
			}
		})
	}
}
