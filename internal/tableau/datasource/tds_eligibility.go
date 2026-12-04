package datasource

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
)

// TDSPrerequisites reports only locally observed negotiation. A successful
// native datasource GET or TDS read cannot qualify a later mutation.
func (c *Client) TDSPrerequisites(operation string) value.TDSEligibility {
	e := value.TDSEligibility{Operation: operation, Status: "unknown", Reason: "operation_not_observed", RESTStatus: "unknown", Permission: "unknown", Entitlement: "unknown"}
	if operation == "datasource.checkout" {
		e.SourceType, e.OpenCopyQuota = "unknown", "unknown"
	}
	if c == nil || c.transport == nil {
		return e
	}
	version := c.transport.APIVersion()
	supported, err := tableau.APIVersionAtLeast(version, 3, 30)
	if err != nil {
		e.Reason = "rest_version_unknown"
		return e
	}
	e.RESTVersion = version
	if !supported {
		e.RESTStatus, e.Status, e.Reason = "unsupported", "unsupported", "rest_version_too_low"
	} else {
		e.RESTStatus = "supported"
	}
	return e
}

func (c *Client) qualifyTDSReceipt(operation string, receipt *value.TDSReceipt, err error) {
	receipt.Eligibility = c.observedTDS(operation, receipt.Status == "acknowledged", receipt.Failure, err)
	// Checkout has explicit uncoded refusals. A malformed or contradictory
	// element/publish receipt must retain its original submission uncertainty.
	if operation == "datasource.checkout" && receipt.Status == "unknown" && (receipt.Eligibility.Reason == "open_work_copy_limit" || receipt.Eligibility.Reason == "permission_denied") {
		receipt.Status = "rejected"
	}
}

func (c *Client) observedTDS(operation string, accepted bool, failure *value.TDSStatus, err error) value.TDSEligibility {
	e := c.TDSPrerequisites(operation)
	if e.RESTStatus != "supported" {
		return e
	}
	if accepted {
		e.Status, e.Reason = "supported", "operation_confirmed"
		if strings.HasPrefix(operation, "datasource.tds.read.") {
			e.Reason = "read_confirmed"
			return e
		}
		e.Permission, e.Entitlement = "supported", "supported"
		if e.SourceType != "" {
			e.SourceType, e.OpenCopyQuota = "supported", "supported"
		}
		return e
	}
	if failure != nil && failure.Code == http.StatusForbidden {
		// The documented HTTP 403 failed-element record is specific to this element.
		e.Permission, e.Status, e.Reason = "unsupported", "unsupported", "element_permission_denied"
		return e
	}
	up, ok := errors.AsType[*tableau.UpstreamError](err)
	if !ok {
		if tableau.SubmissionAttempted(err) {
			e.Reason = "response_inconclusive"
		}
		return e
	}
	e.Reason = tdsRefusalReason(operation, up)
	switch e.Reason {
	case "composable_datasource", "semantic_data_model_datasource":
		e.SourceType, e.Status = "unsupported", "unsupported"
	case "missing_entitlement":
		e.Entitlement, e.Status = "unsupported", "unsupported"
	case "permission_denied":
		e.Permission, e.Status = "unsupported", "unsupported"
	case "open_work_copy_limit":
		e.OpenCopyQuota, e.Status = "unsupported", "unsupported"
	case "tds_edit_api_disabled_on_site", "method_unsupported_on_site":
		e.Status = "unsupported"
	}
	return e
}

func tdsRefusalReason(operation string, up *tableau.UpstreamError) string {
	// Codes 403004 and 405001 cover multiple conditions. Classify a
	// permission, entitlement or site limitation only when its details say so.
	describes := func(messages ...string) bool {
		for _, message := range messages {
			for _, detail := range []string{up.Summary, up.Detail} {
				if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(detail), "."), message) {
					return true
				}
			}
		}
		return false
	}
	switch {
	case operation == "datasource.checkout" && up.StatusCode == 405 && up.Code == "405003":
		return "composable_datasource"
	case operation == "datasource.checkout" && up.StatusCode == 405 && up.Code == "405004":
		return "semantic_data_model_datasource"
	case up.StatusCode == 405 && up.Code == "405001" && describes("The TDS Edit API is not enabled for this site. Contact your administrator to request access"):
		return "tds_edit_api_disabled_on_site"
	case up.StatusCode == 405 && up.Code == "405001" && describes("This method is not supported on this site", "Method not supported for this site"):
		return "method_unsupported_on_site"
	case up.StatusCode == 403 && up.Code == "403004" && describes("Unable to resolve tenant"):
		return "entitlement_check_unavailable"
	case up.StatusCode == 403 && up.Code == "403004" && describes("Data Management Bundle not licensed", "No cloud entitlements", "Subscription not entitled"):
		return "missing_entitlement"
	case up.StatusCode == 403 && (describes("Insufficient permissions") || up.Code != "403004" && describes("Permission denied")):
		return "permission_denied"
	case up.StatusCode == 403:
		return "forbidden_cause_unknown"
	case operation == "datasource.checkout" && up.StatusCode == 429 && up.Code == "" && describes("Work copy limit exceeded"):
		return "open_work_copy_limit"
	case up.StatusCode == 429 && up.Code == "429000":
		return "rate_limited"
	case up.StatusCode == 404:
		return "target_not_found_or_not_visible"
	case up.StatusCode >= 500:
		return "provider_unavailable"
	default:
		return "provider_refusal_unclassified"
	}
}

type tdsRefusal struct {
	error
	hint string
}

func (e tdsRefusal) Unwrap() error            { return e.error }
func (e tdsRefusal) Retryable() bool          { return false }
func (e tdsRefusal) TDSRefusalAdvice() string { return e.hint }
func (e tdsRefusal) CorrectiveAction() string { return e.hint }

// Preserve the original redacted Tableau error, HTTP status, code and request
// ID while adding advice specific to TDS targets and the observed refusal.
func tdsRefusalAdvice(operation string, err error) error {
	up, ok := errors.AsType[*tableau.UpstreamError](err)
	if !ok {
		return err
	}
	if up.StatusCode == http.StatusBadRequest && up.Code == "409004" {
		return tdsRefusal{error: err, hint: "Verify that the exact datasource or work-copy LUID is a valid UUID for the selected site."}
	}
	if !(up.StatusCode == 403 && up.Code == "403004" || up.StatusCode == 405 && up.Code == "405001") {
		return err
	}
	var hint string
	switch tdsRefusalReason(operation, up) {
	case "permission_denied":
		hint = "Check the caller's TDS permissions on the exact datasource or work copy."
	case "missing_entitlement", "entitlement_check_unavailable":
		hint = "Check the selected site's TDS entitlement with its Tableau administrator."
	case "tds_edit_api_disabled_on_site":
		hint = "Ask your Tableau administrator to request TDS Edit API access for this site."
	case "method_unsupported_on_site":
		hint = "Check TDS method availability for the selected Tableau site."
	default:
		if up.StatusCode == 403 {
			hint = "Verify the selected site, exact datasource or work-copy LUID and caller access. Tableau can return this refusal for a target that is not found or not accessible."
		} else {
			hint = "Check this TDS method for the selected site and target. The response leaves the scope of the restriction unknown."
		}
	}
	return tdsRefusal{error: err, hint: hint}
}
