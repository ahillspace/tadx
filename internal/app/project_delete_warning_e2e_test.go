package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/errs"
)

// The fixture reads both streams from its HTTP handler while Run is active.
type projectDeleteStream struct {
	mu   sync.Mutex
	text strings.Builder
}

func (s *projectDeleteStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(p)
}

func (s *projectDeleteStream) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

func TestProjectDeleteCascadeWarningThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name              string
		extra             []string
		consent           bool
		deletes, warnings int
	}{
		{"single", nil, true, 1, 1},
		{"batch", []string{"--id", "b"}, true, 2, 2},
		{"preview", []string{"--preview"}, false, 0, 1},
		{"denied", nil, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr projectDeleteStream
			var deletes atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/projects"):
					fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="2"/><projects><project id="a" name="A"/><project id="b" name="B"/></projects></tsResponse>`, r.URL.Query().Get("pageSize"))
				case r.Method == http.MethodDelete:
					n := deletes.Add(1)
					if stdout.String() != "" || strings.Count(stderr.String(), project.CascadeWarning) != 1 {
						t.Errorf("at DELETE %d stdout=%q stderr=%q", n, stdout.String(), stderr.String())
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			opts := diagnosticOptions(t, server)
			if !tc.consent {
				opts = withSiteMutationConsent(t, opts, false)
			}
			opts.Stderr = &stderr
			args := append([]string{"content", "project", "delete", "--environment", "test", "--id", "a", "--json"}, tc.extra...)
			code := app.Run(t.Context(), args, &stdout, opts)
			server.Close()
			doc := stdout.String()
			if (code == 0) != (tc.warnings > 0) || !json.Valid([]byte(doc)) {
				t.Fatalf("expected one JSON result, code=%d stdout=%s", code, doc)
			}
			if int(deletes.Load()) != tc.deletes || strings.Count(doc, project.CascadeWarning) != tc.warnings || strings.Count(stderr.String(), project.CascadeWarning) != min(tc.deletes, 1) {
				t.Fatalf("code=%d deletes=%d stdout=%s stderr=%q", code, deletes.Load(), doc, stderr.String())
			}
		})
	}
}

func TestProjectDeleteStopsIfWarningCannotBeWritten(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	opts := diagnosticOptions(t, server)
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()
	opts.Stderr = writer
	var stdout strings.Builder
	code := app.Run(t.Context(), []string{"content", "project", "delete", "--environment", "test", "--id", "a", "--id", "b", "--json"}, &stdout, opts)
	doc := stdout.String()
	var batch contentbatch.Output
	if code == 0 || json.Unmarshal([]byte(doc), &batch) != nil || len(batch.Items) != 2 {
		t.Fatalf("code=%d stdout=%s", code, doc)
	}
	for i, id := range []string{"a", "b"} {
		failure := batch.Items[i].Error
		if failure == nil || failure.ID != "project.delete.warning" || failure.Resource != id || failure.Outcome != errs.OutcomeNotAttempted {
			t.Fatalf("project %s error=%+v", id, failure)
		}
	}
}

func TestProjectDeleteBatchRejectsBlankIDBeforeDispatch(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "batch.json")
	if err := os.WriteFile(path, []byte(`{"items":[{"id":"a"},{"id":"   "}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	opts := diagnosticOptions(t, server)
	opts.Stderr = &stderr
	code := app.Run(t.Context(), []string{"content", "project", "delete", "--environment", "test", "--batch-file", path, "--json"}, &stdout, opts)
	if code != 2 || !strings.Contains(stdout.String(), "batch item 2") || strings.Contains(stderr.String(), project.CascadeWarning) {
		t.Fatalf("code=%d stdout=%s stderr=%q", code, stdout.String(), stderr.String())
	}
}
