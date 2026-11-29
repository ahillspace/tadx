package tableau

import (
	"errors"
	"testing"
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
