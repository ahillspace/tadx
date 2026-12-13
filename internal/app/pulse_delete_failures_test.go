package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestPulseDeleteSubmissionFailures(t *testing.T) {
	for _, op := range []struct {
		operation, selector, resource, path, readBody string
	}{
		{"pulse.definition.delete", "--id", "definition-1", "definitions/definition-1", `{"metadata":{"id":"definition-1"}}`},
		{"pulse.metric.delete", "--id", "metric-1", "metrics/metric-1", `{"metadata":{"id":"metric-1"},"definition_id":"definition-1","specification":{}}`},
		{"pulse.metric.unfollow", "--subscription-id", "sub-1", "subscriptions/sub-1", ""},
	} {
		for _, tc := range []struct {
			status  int
			outcome errs.Outcome
			advice  string
		}{
			{http.StatusServiceUnavailable, errs.OutcomeUnknown, "Inspect"},
			{http.StatusForbidden, errs.OutcomeNotApplied, "permissions"},
		} {
			t.Run(op.operation+"/"+http.StatusText(tc.status), func(t *testing.T) {
				var reads, deletes int
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if diagnosticSignIn(w, r) {
						return
					}
					if r.URL.Path != "/api/-/pulse/"+op.path {
						t.Errorf("unexpected path %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					switch r.Method {
					case http.MethodGet:
						reads++
						_, _ = io.WriteString(w, op.readBody)
					case http.MethodDelete:
						deletes++
						w.Header().Set("X-Tableau-Request-Id", "delete-request")
						w.WriteHeader(tc.status)
					default:
						t.Errorf("unexpected method %s", r.Method)
					}
				}))

				args := append(strings.Split(op.operation, "."), op.selector, op.resource, "--environment", "test", "--json")
				var output bytes.Buffer
				code := app.Run(t.Context(), args, &output, diagnosticOptions(t, server))
				server.Close()
				var envelope errs.Envelope
				if code != 1 || json.Unmarshal(output.Bytes(), &envelope) != nil {
					t.Fatalf("code=%d output=%s", code, output.String())
				}
				failure := envelope.Error
				if failure.ID != op.operation+".failed" || failure.Resource != op.resource || failure.TableauRequestID != "delete-request" || failure.UpstreamStatus != tc.status {
					t.Fatalf("missing submission evidence: %+v", failure)
				}
				if failure.Phase != errs.PhaseSubmission || failure.Outcome != tc.outcome || failure.Retryable == nil || *failure.Retryable || !strings.Contains(failure.CorrectiveAction, tc.advice) {
					t.Fatalf("incorrect recovery: %+v", failure)
				}
				wantReads := 2
				if op.readBody == "" {
					wantReads = 0
				}
				if reads != wantReads || deletes != 1 {
					t.Fatalf("reads=%d deletes=%d", reads, deletes)
				}
			})
		}
	}
}
