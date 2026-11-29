package tableau

import "errors"

// MutationUncertain reports an attempted write without a definitive rejection.
// A server or intermediary failure does not prove that Tableau applied nothing.
func MutationUncertain(err error) bool {
	return MutationFailureStatus(err) == "unknown"
}

// MutationFailureStatus classifies a failed REST write at the provider boundary.
// A rejected or unsubmitted request carries no acknowledgement of a mutation.
func MutationFailureStatus(err error) string {
	if !SubmissionAttempted(err) {
		return "not_attempted"
	}
	if rejected, ok := errors.AsType[*UpstreamError](err); ok && rejected.StatusCode >= 400 && rejected.StatusCode < 500 {
		return "not_applied"
	}
	return "unknown"
}
