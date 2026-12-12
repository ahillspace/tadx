// Package profile implements environment profile operations.
package profile

import (
	"errors"

	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

// Profile is the non-secret record shared by get and list projections.
type Profile struct {
	Alias               string   `json:"alias"`
	Default             bool     `json:"default"`
	Status              string   `json:"status,omitempty"`
	Violations          []string `json:"violations,omitempty"`
	ServerURL           string   `json:"server_url,omitempty"`
	SiteContentURL      string   `json:"site_content_url,omitempty"`
	AuthType            string   `json:"auth_type,omitempty"`
	PATNameEnv          string   `json:"pat_name_env,omitempty"`
	PATSecretEnv        string   `json:"pat_secret_env,omitempty"`
	DefaultWorkspace    string   `json:"default_workspace,omitempty"`
	CacheMaxConcurrency int      `json:"cache_max_concurrency,omitempty"`
}

func writeError(operation, alias string, preview bool, cause error, summary, fallback string) error {
	failure := &errs.Error{ID: operation + ".write", Kind: errs.KindOperation, Operation: operation, Environment: alias, Summary: summary, Cause: cause}
	if preview {
		failure.ID, failure.Summary = operation+".preview", "Environment profile preview failed."
	} else if _, installed := errors.AsType[*config.InstalledError](cause); installed {
		failure.Summary = "The environment profile change took effect but may not survive power loss."
		failure.Phase, failure.Outcome = errs.PhasePersistence, errs.OutcomeConfirmed
		failure.Retryable = errs.Bool(false)
		failure.CorrectiveAction = "Repair access to the configuration directory, then verify the change with tadx env list --all --full."
		return failure
	}
	failure.Retryable, failure.CorrectiveAction = errs.CompleteRetryAdvice(cause, fallback)
	return failure
}
