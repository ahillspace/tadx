package app

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"

	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

const pulseUpdateOperation = "pulse.definition.update"

// Each string admitted from the invocation or Tableau can become a credential
// if a later request renews this session. Recheck the same values before resend.
type pulseUpdateAdmission struct {
	redact   func(string) string
	admitted map[string]struct{}
}

func (a *pulseUpdateAdmission) admit(texts ...string) error {
	for _, s := range texts {
		if s == "" {
			continue
		}
		if a.redact(s) != s {
			return protectedPulseUpdate()
		}
		a.admitted[s] = struct{}{}
	}
	return nil
}

func (a *pulseUpdateAdmission) recheck() error {
	for s := range a.admitted {
		if a.redact(s) != s {
			return protectedPulseUpdate()
		}
	}
	return nil
}

func (a *pulseUpdateAdmission) configuration(v any) error {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			if err := a.admit(k); err != nil {
				return err
			}
			if err := a.configuration(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range v {
			if err := a.configuration(child); err != nil {
				return err
			}
		}
	case string:
		return a.admit(v)
	case json.Number:
		return a.admit(v.String())
	case bool:
		return a.admit(strconv.FormatBool(v))
	case nil:
		return a.admit("null")
	}
	return nil
}

func protectedPulseUpdate() *errs.Error {
	return &errs.Error{
		ID: pulseUpdateOperation + ".protected", Operation: pulseUpdateOperation, Kind: errs.KindOperation,
		Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, Retryable: new(false),
		Summary: "Pulse update arguments or returned data contain protected credential material.",
	}
}

// An error can follow an acknowledged write. Keep admitted identities and the
// observed mutation outcome when another value is unsafe to display or retain.
func (a *pulseUpdateAdmission) finish(out pulsedefinition.UpdateOutput, err error) (pulsedefinition.UpdateOutput, error) {
	safeOutput := a.admit(out.DefinitionName, out.DefinitionID, out.DatasourceID, out.Environment, out.Site, out.AppliesTo, out.RequestID) == nil && a.admit(out.Help...) == nil
	if err != nil {
		diagnostic := errs.Structure(err).Error
		safeOutput = safeOutput && a.admit(diagnostic.UpstreamCause, diagnostic.UpstreamCode, diagnostic.UpstreamSummary, diagnostic.UpstreamDetail, diagnostic.TableauRequestID, diagnostic.CorrectiveAction, diagnostic.Summary) == nil
	}
	if safeOutput && a.recheck() == nil {
		return out, err
	}
	safe := protectedPulseUpdate()
	if prior, ok := errors.AsType[*errs.Error](err); ok {
		safe.Phase, safe.Outcome = prior.Phase, prior.Outcome
		if a.redact(prior.Resource) == prior.Resource {
			safe.Resource = prior.Resource
		}
	} else if out.Status == "updated" {
		safe.Phase, safe.Outcome = errs.PhaseVerification, errs.OutcomeConfirmed
	}
	if out.DefinitionID != "" && a.redact(out.DefinitionID) == out.DefinitionID {
		safe.Resource = out.DefinitionID
	}
	return pulsedefinition.UpdateOutput{}, safe
}

// Parser, target selection and consent errors precede authenticated admission.
// Keep their classification without copying unchecked flag values into history.
func pulseUpdateBeforeAuthentication(err error) error {
	prior, ok := errors.AsType[*errs.Error](err)
	if ok && (prior.ID == "policy.denied" || prior.ID == pulseUpdateOperation+".usage") {
		// These diagnostics contain only a fixed capability ID and instructions.
		return err
	}
	safe := &errs.Error{
		ID: pulseUpdateOperation + ".setup", Operation: pulseUpdateOperation, Kind: errs.KindOperation,
		Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: new(false),
		Summary:          "Could not prepare the selected Tableau environment for Pulse update.",
		CorrectiveAction: "Check the configured environment and PAT with tadx auth check.",
	}
	if ok {
		if prior.ID != "" {
			safe.ID = prior.ID
		}
		if prior.Kind == errs.KindUsage {
			safe.Kind, safe.Phase = errs.KindUsage, errs.PhaseValidation
			safe.Summary = "Invalid Pulse definition update arguments."
			safe.CorrectiveAction = "Run tadx pulse definition update --help for supported flags and exact target selection."
		} else if prior.ID == "mutation.disabled" {
			safe.Summary = "Remote mutation execution is disabled."
			safe.CorrectiveAction = "Use --preview or inspect consent with tadx mutation status."
		}
	}
	return safe
}

// Configuration paths are bound into hints after the action returns.
func (c *pulseCommands) safeUpdateHint(path func() string) string {
	if path == nil || c.updateAdmission == nil {
		return ""
	}
	name := path()
	if name == "" {
		return ""
	}
	absolute, err := filepath.Abs(name)
	if err != nil || c.updateAdmission.redact(absolute) != absolute {
		return ""
	}
	return name
}

func (a *pulseUpdateAdmission) protectWarnings(warnings []config.EntryWarning) {
	for i, w := range warnings {
		if !a.allowWarning(w) {
			warnings[i] = config.EntryWarning{Kind: "configuration", Summary: "A configuration warning contains protected credential material."}
		}
	}
}

// Warning aliases and violation fields come from configuration after the
// action returns. Inspect them before formatting commands or quoting aliases.
func (a *pulseUpdateAdmission) allowWarning(w config.EntryWarning) bool {
	if a.admit(w.Name, w.Summary, w.Explanation) != nil || a.admit(w.Fields...) != nil {
		return false
	}
	for _, cmd := range w.Commands {
		if a.admit(cmd...) != nil {
			return false
		}
	}
	for _, v := range w.Violations {
		if a.admit(v.Field, v.Rule, v.OtherEntry) != nil {
			return false
		}
	}
	return true
}
