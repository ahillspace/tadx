package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestAdminUserLookupRequestIDOnlyInLiveFullOutput(t *testing.T) {
	var reads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/3.29/sites/site-1/users" || r.URL.Query().Get("filter") != "name:eq:alex" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if reads.Add(1) <= 3 {
			w.Header().Set("X-Tableau-Request-Id", "lookup-id")
		}
		_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><users><user id="user-2" name="alex"/></users></tsResponse>`)
	}))
	defer server.Close()
	opts := diagnosticOptions(t, server)
	for _, tc := range []struct {
		args   []string
		wantID string
	}{
		{[]string{"--username", "alex", "--full"}, `"lookup-id"`},
		{[]string{"--name", "alex", "--full"}, `"lookup-id"`},
		{[]string{"--name", "alex"}, ""},
		{[]string{"--cache", "--id", "user-2", "--full"}, ""},
		{[]string{"--name", "alex", "--full"}, ""},
	} {
		args := append([]string{"admin", "user", "inspect", "--environment", "test", "--json"}, tc.args...)
		var out bytes.Buffer
		code := app.Run(t.Context(), args, &out, opts)
		var result struct {
			User      struct{ LUID string }
			RequestID json.RawMessage `json:"tableau_request_id"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || code != 0 || result.User.LUID != "user-2" || string(result.RequestID) != tc.wantID {
			t.Fatalf("args=%v code=%d error=%v output=%s", args, code, err, out.String())
		}
	}
	if reads.Load() != 4 {
		t.Fatalf("user reads = %d, want 4", reads.Load())
	}
}
