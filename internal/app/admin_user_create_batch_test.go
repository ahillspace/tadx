package app_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestAdminUserCreateRejectsInvalidBatchBeforeConnecting(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid batch reached Tableau: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "users.json")
	batch := `{"items":[
		{"name":"alex","site-role":"Viewer","auth-setting":"SAML"},
		{"name":"beth","site-role":"Viewer","auth-setting":"bogus"}
	]}`
	if err := os.WriteFile(path, []byte(batch), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	args := []string{"admin", "user", "create", "--environment", "test", "--batch-file", path, "--json"}
	code := app.Run(t.Context(), args, &output, diagnosticOptions(t, server))
	if code != 2 || !strings.Contains(output.String(), "batch item 2") || !strings.Contains(output.String(), "--auth-setting") {
		t.Fatalf("code=%d output=%s", code, output.String())
	}
}
