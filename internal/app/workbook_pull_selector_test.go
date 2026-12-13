package app_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestWorkbookPullRejectsMixedSelectorsBeforeBatchSetup(t *testing.T) {
	for _, row := range []string{`{"id":"second","name":"Finance"}`, `{"id":"second","project":"Ops"}`} {
		file := writePullIdentityBatch(t, `[{"id":"first"},`+row+`]`)
		var output bytes.Buffer
		code := app.Run(t.Context(), []string{"content", "workbook", "pull", "--preview", "--batch-file", file, "--json"}, &output, app.Options{ConfigPath: filepath.Join(t.TempDir(), "missing.yaml")})
		var result struct {
			Error struct{ Kind, Summary string }
			Items []any
		}
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if code == 0 || result.Error.Kind != "usage" || !strings.Contains(result.Error.Summary, "batch item 2: --id") || result.Items != nil {
			t.Errorf("row %s, exit %d, output %s", row, code, output.String())
		}
	}
}
