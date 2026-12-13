package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
)

func TestPulseMetricSubmissionFailuresThroughCLI(t *testing.T) {
	for _, op := range []struct {
		verb, flag, value, endpoint, recovery string
	}{
		{"follow", "--user-id", "user-1", "subscriptions:batchCreate", "pulse metric followers --id metric-1"},
		{"fork", "--period", "LAST_30_DAYS", "metrics:getOrCreate", "pulse metric list --definition-id definition-1 --all"},
	} {
		for _, tc := range []struct {
			status  int
			outcome errs.Outcome
		}{
			{http.StatusConflict, errs.OutcomeNotApplied},
			{http.StatusServiceUnavailable, errs.OutcomeUnknown},
		} {
			t.Run(op.verb+"/"+http.StatusText(tc.status), func(t *testing.T) {
				writes := 0
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "POST /api/3.29/auth/signin":
						_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"admin-1"}}}`)
					case "GET /api/-/pulse/metrics/metric-1":
						_, _ = io.WriteString(w, `{"id":"metric-1","definition_id":"definition-1","specification":{"measurement_period":{"granularity":"GRANULARITY_BY_DAY","range":"RANGE_CURRENT_PARTIAL"}}}`)
					case "GET /api/3.29/sites/site-1/users/user-1":
						w.Header().Set("Content-Type", "application/xml")
						_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="analyst@example.test" siteRole="Explorer"/></tsResponse>`)
					case "GET /api/-/pulse/definitions/definition-1":
						_, _ = io.WriteString(w, `{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}},"extension_options":{"allowed_granularities":["GRANULARITY_BY_DAY"]}}`)
					case "POST /api/-/pulse/" + op.endpoint:
						writes++
						w.Header().Set("X-Tableau-Request-Id", "request-1")
						w.WriteHeader(tc.status)
						_, _ = io.WriteString(w, `{"error":{"summary":"unrelated refusal"}}`)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				var out bytes.Buffer
				args := []string{"pulse", "metric", op.verb, "--environment", "production", "--id", "metric-1", op.flag, op.value, "--json"}
				code := Run(t.Context(), args, &out, pulseFollowOptions(t, server.URL, server.Client()))
				var envelope errs.Envelope
				if code != 1 || writes != 1 || json.Unmarshal(out.Bytes(), &envelope) != nil {
					t.Fatalf("code=%d writes=%d output=%s", code, writes, out.String())
				}
				got := envelope.Error
				if got.Phase != errs.PhaseSubmission || got.Outcome != tc.outcome || got.TableauRequestID != "request-1" || got.Resource != "metric-1" || got.Retryable == nil || *got.Retryable {
					t.Fatalf("unexpected submission failure %s", out.String())
				}
				if tc.outcome == errs.OutcomeUnknown && (!strings.Contains(got.CorrectiveAction, op.recovery) || !strings.Contains(got.CorrectiveAction, "--environment production")) {
					t.Errorf("missing reconciliation command %q", got.CorrectiveAction)
				}
				if tc.outcome == errs.OutcomeNotApplied && strings.Contains(out.String(), "outcome is unknown") {
					t.Errorf("contradictory recovery %s", out.String())
				}
			})
		}
	}
}
