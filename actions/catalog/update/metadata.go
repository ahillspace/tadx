package update

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type Change struct {
	Property string  `json:"property"`
	Before   *string `json:"before"`
	After    string  `json:"after"`
}

func validateUpdateSelectors(id string, contact *string) string {
	if id == "" {
		return "an exact REST --id is required"
	}
	if contact != nil && strings.TrimSpace(*contact) == "" {
		return "contact clearing is not verified; supply an exact contact LUID"
	}
	exact := func(s string) bool {
		return s == strings.TrimSpace(s) && !strings.ContainsAny(s, "\x00\r\n")
	}
	if !exact(id) || (contact != nil && !exact(*contact)) {
		return "identities must be exact and contain no surrounding whitespace or control characters"
	}
	return ""
}

func validateTags(add, remove []string) string {
	if len(add)+len(remove) > 100 {
		return "at most 100 tag changes are allowed per item"
	}
	for _, tag := range add {
		if strings.TrimSpace(tag) == "" || utf8.RuneCountInString(tag) > 128 {
			return "added tags must contain 1 to 128 characters"
		}
	}
	for _, tag := range remove {
		if strings.TrimSpace(tag) == "" || tag != strings.TrimSpace(tag) || strings.ContainsAny(tag, "\x00\r\n") {
			return "removed tags must be exact nonempty selectors without surrounding whitespace or control characters"
		}
	}
	for _, tag := range add {
		if slices.Contains(remove, tag) {
			return "a tag cannot be both added and removed"
		}
	}
	return ""
}
func tagChanges(tags []string, observed bool, requestedAdd, requestedRemove []string) ([]Change, []string, []string) {
	changes := []Change{}
	add := []string{}
	remove := []string{}
	for _, tag := range requestedAdd {
		if !slices.Contains(add, tag) && (!observed || !slices.Contains(tags, tag)) {
			add = append(add, tag)
			changes = append(changes, Change{Property: "add_tag", After: tag})
		}
	}
	for _, tag := range requestedRemove {
		if !slices.Contains(remove, tag) && (!observed || slices.Contains(tags, tag)) {
			remove = append(remove, tag)
			changes = append(changes, Change{Property: "remove_tag", After: tag})
		}
	}
	return changes, add, remove
}

func tagAdditionReceipt(requested, acknowledged []string, cause error) (confirmed, unconfirmed []string, err error) {
	for _, tag := range requested {
		if slices.Contains(acknowledged, tag) {
			confirmed = append(confirmed, tag)
		} else {
			unconfirmed = append(unconfirmed, tag)
		}
	}
	if cause == nil && len(unconfirmed) > 0 {
		cause = &errs.Error{Kind: errs.KindOperation, Summary: "Tag response did not confirm every requested addition.", Phase: errs.PhaseVerification, Retryable: errs.Bool(false)}
	}
	return confirmed, unconfirmed, cause
}

func propertyReceipt(request value.MetadataUpdate, description *string, contact string, cause error) ([]string, error) {
	completed := []string{}
	if request.Description != nil {
		if description != nil && *description == *request.Description {
			completed = append(completed, "description")
		} else if cause == nil {
			cause = propertyVerification("description")
		}
	}
	if request.ContactLUID != nil {
		if contact == *request.ContactLUID {
			completed = append(completed, "contact")
		} else if cause == nil {
			cause = propertyVerification("contact")
		}
	}
	return completed, cause
}

func propertyVerification(property string) error {
	return &errs.Error{Kind: errs.KindOperation, Summary: "Property response did not confirm requested " + property + ".", Retryable: errs.Bool(false), Phase: errs.PhaseVerification}
}
func retainedIdentity(previous, observed value.MetadataIdentity) value.MetadataIdentity {
	observed.MetadataID = cmp.Or(observed.MetadataID, previous.MetadataID)
	observed.LUID = cmp.Or(observed.LUID, previous.LUID)
	observed.Name = cmp.Or(observed.Name, previous.Name)
	observed.Type = cmp.Or(observed.Type, previous.Type)
	return observed
}

func updateFailure(failure errs.Error) error {
	if failure.Outcome == errs.OutcomeNotAttempted {
		failure.Phase = errs.PhaseValidation
		failure.Retryable, failure.CorrectiveAction = errs.CompleteRetryAdvice(failure.Cause, failure.CorrectiveAction)
		failure.TableauRequestID = errs.TableauRequestID(failure.Cause)
		return &failure
	}

	write := errs.MutationFailure(failure, "")
	structured, ok := errors.AsType[*errs.Error](failure.Cause)
	var verification interface{ VerificationFailed() bool }
	if (ok && structured.Phase == errs.PhaseVerification) || (errors.As(failure.Cause, &verification) && verification.VerificationFailed()) {
		// A verification failure can have either a trusted receipt or no usable identity.
		write.Phase, write.Outcome = errs.PhaseVerification, failure.Outcome
	} else if failure.Outcome == errs.OutcomeConfirmed {
		write.Outcome = errs.OutcomeConfirmed
	} else if len(failure.Completed) > 0 && (write.Outcome == errs.OutcomeNotApplied || write.Outcome == errs.OutcomeNotAttempted) {
		// Rejection of a later step does not undo completed changes.
		write.Outcome = errs.OutcomeConfirmed
	}
	return write
}
