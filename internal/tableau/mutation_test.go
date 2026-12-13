package tableau

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
)

func TestMutationUncertainRequiresSubmissionAndDefinitiveRejectionEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		status string
	}{
		{"not submitted", errors.New("invalid destination"), "not_attempted"},
		{"request transport failure", &requestError{cause: errors.New("connection closed")}, "unknown"},
		{"unavailable service", &UpstreamError{StatusCode: 503}, "unknown"},
		{"upstream server failure", &UpstreamError{StatusCode: 500}, "unknown"},
		{"definite rejection", &UpstreamError{StatusCode: 403}, "not_applied"},
		{"invalid successful response", NewProtocolError("mutation", Response{StatusCode: 200}, errors.New("invalid receipt"), false), "unknown"},
		{"incomplete rejection body", &responseReadError{statusCode: 403, cause: errors.New("body truncated")}, "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if actual := MutationFailureStatus(test.err); actual != test.status {
				t.Fatalf("MutationFailureStatus(%v)=%q want %q", test.err, actual, test.status)
			}
			if MutationUncertain(test.err) != (test.status == "unknown") {
				t.Fatalf("incorrect uncertainty for %s", test.status)
			}
		})
	}
}

func TestMutationFailureRequiresCompleteRejectionWithoutReceipt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "request-403")
		if r.URL.Path == "/truncated" {
			w.Header().Set("Content-Length", "100")
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("forbidden"))
	}))
	defer server.Close()
	transport := NewTransport(server.Client(), "3.29", nil)
	rejection := func(path string) error {
		_, err := transport.Do(t.Context(), nil, Request{
			Method: http.MethodDelete, ServerURL: server.URL, Path: path, Operation: "pulse.metric.delete",
		})
		if err == nil {
			t.Fatal("expected DELETE rejection")
		}
		return fmt.Errorf("delete metric: %w", err)
	}
	complete, truncated := rejection("/complete"), rejection("/truncated")
	for _, test := range []struct {
		name, receipt string
		cause         error
		outcome       errs.Outcome
	}{
		{"complete", "", complete, errs.OutcomeNotApplied},
		{"truncated", "", truncated, errs.OutcomeUnknown},
		{"secondary read failure", "", errors.Join(complete, truncated), errs.OutcomeNotApplied},
		{"explicit receipt", "not_applied", truncated, errs.OutcomeNotApplied},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := errs.MutationFailure(errs.Error{Cause: test.cause}, test.receipt)
			payload := errs.Structure(failure).Error
			if payload.Outcome != test.outcome || payload.Phase != errs.PhaseSubmission || payload.Retryable == nil || *payload.Retryable ||
				payload.UpstreamStatus != http.StatusForbidden || payload.TableauRequestID != "request-403" {
				t.Fatalf("failure = %+v", payload)
			}
		})
	}
}
