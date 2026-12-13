package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/managedpolicy"
	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
)

func (r *runtimeDependencies) ReadMutationStatus(_ context.Context, alias string) (value.MutationStatus, error) {
	out := value.MutationStatus{Sites: []value.MutationConsent{}, Restriction: r.mutationRestriction()}
	appendSetting := func(setting value.MutationSetting) {
		out.Sites = append(out.Sites, value.MutationConsent{Environment: setting.Environment, Enabled: setting.Enabled, ServerURL: setting.ServerURL, SiteContentURL: setting.SiteContentURL, Source: setting.Source})
	}
	if alias != "" {
		cfg, environment, err := r.environment(alias, false)
		if err != nil {
			return out, err
		}
		setting, err := siteMutationSetting(cfg, environment)
		if err != nil {
			return out, err
		}
		appendSetting(setting)
		return out, nil
	}
	cfg, err := r.configuration()
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	index, err := config.IndexSiteMutations(cfg.SiteMutations)
	if err != nil {
		return out, err
	}
	out.Sites = make([]value.MutationConsent, 0, len(cfg.Environments))
	for _, name := range slices.Sorted(maps.Keys(cfg.Environments)) {
		environment := cfg.Environments[name]
		environment.Alias = name
		setting, err := indexedMutationSetting(index, environment)
		if err != nil {
			return out, err
		}
		appendSetting(setting)
	}
	return out, nil
}

func (r *runtimeDependencies) mutationRestriction() string {
	if r.managedPolicy != nil && errors.Is(r.managedPolicy.CheckRemoteMutation(), managedpolicy.ErrRemoteMutationDenied) {
		return "Administrator-managed policy blocks remote mutations; enabled reports site consent only."
	}
	return ""
}

func (r *runtimeDependencies) ReadMutationSetting(_ context.Context, alias string) (value.MutationSetting, error) {
	_, environment, err := r.environment(alias, false)
	if err != nil {
		return value.MutationSetting{}, err
	}
	// Target selection belongs to the invocation snapshot, while saved consent
	// is mutable and must be current when a prepared mutation is dispatched.
	cfg, err := config.Load(r.configPath)
	if err != nil {
		return value.MutationSetting{}, err
	}
	return siteMutationSetting(cfg, environment)
}

func siteMutationSetting(cfg config.Config, environment config.Environment) (value.MutationSetting, error) {
	index, err := config.IndexSiteMutations(cfg.SiteMutations)
	if err != nil {
		return value.MutationSetting{}, err
	}
	return indexedMutationSetting(index, environment)
}

func indexedMutationSetting(index config.MutationIndex, environment config.Environment) (value.MutationSetting, error) {
	server, saved, err := index.Lookup(environment)
	if err != nil {
		return value.MutationSetting{}, err
	}
	return mutationSettingValue(environment.Alias, server, environment.SiteContentURL, saved), nil
}

func mutationSettingValue(alias, server, site string, saved *bool) value.MutationSetting {
	state := value.MutationSetting{Source: "default_disabled", Scope: "site", Environment: alias, ServerURL: server, SiteContentURL: site, Saved: saved}
	if saved != nil {
		state.Enabled = *saved
		state.Source = "saved_site_setting"
		state.SourceSetting = "site_mutations"
	}
	return state
}

func (r *runtimeDependencies) WriteMutationSetting(_ context.Context, alias string, enabled bool) (value.MutationSetting, error) {
	var record config.SiteMutation
	_, err := config.Update(r.configPath, false, func(cfg config.Config) (config.Config, error) {
		environment, err := cfg.ResolveWriteEnvironment(alias)
		if err != nil {
			if len(cfg.Environments) == 0 && len(cfg.InvalidEnvironments) == 0 {
				return cfg, missingMutationEnvironment(alias, err)
			}
			return cfg, &errs.Error{ID: "mutation.set.environment", Kind: errs.KindUsage, Operation: "mutation.set", Environment: alias, Summary: "Select one configured environment before changing site consent.", Cause: err, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false)}
		}
		alias = environment.Alias
		record, err = cfg.SetMutationSetting(environment, enabled)
		return cfg, err
	})
	// A missing staging or restoration file after selection is a write failure.
	if pathErr, ok := errors.AsType[*os.PathError](err); ok && record.ServerURL == "" && pathErr.Path == r.configPath && errors.Is(pathErr, os.ErrNotExist) {
		return value.MutationSetting{}, missingMutationEnvironment(alias, err)
	}
	return mutationWriteResult(alias, record, err)
}

func missingMutationEnvironment(alias string, cause error) error {
	return &errs.Error{
		ID: "mutation.set.environment", Kind: errs.KindUsage, Operation: "mutation.set", Environment: alias,
		Summary: "Configure a Tableau environment before changing site consent.", Cause: cause,
		Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false),
		Prerequisite:     &errs.Prerequisite{Kind: "environment", Resource: alias, Summary: "Select a configured environment alias."},
		CorrectiveAction: "Run tadx env add --help to see how to configure a Tableau connection.",
	}
}

func mutationWriteResult(alias string, record config.SiteMutation, err error) (value.MutationSetting, error) {
	if _, installed := errors.AsType[*config.InstalledError](err); err != nil && !installed {
		return value.MutationSetting{}, err
	}
	state := mutationSettingValue(alias, record.ServerURL, record.SiteContentURL, &record.Enabled)
	if err != nil {
		return state, &errs.Error{
			ID: "mutation.set.durability", Kind: errs.KindOperation, Operation: "mutation.set", Environment: alias, Site: record.SiteContentURL,
			Summary: "The site setting took effect but may not survive power loss.", Cause: err,
			Phase: errs.PhasePersistence, Outcome: errs.OutcomeConfirmed, Retryable: errs.Bool(false),
			CorrectiveAction: "Repair access to the configuration directory and inspect the current setting with " + commandhint.Command("mutation", "status", "--environment", alias, "--full") + ".",
		}
	}
	state.Persisted = new(true)
	return state, nil
}

func (r *runtimeDependencies) mutationPolicy(alias string) (bool, string, error) {
	if alias == "" {
		cfg, err := r.configuration()
		if errors.Is(err, os.ErrNotExist) {
			return false, "site_selection_required", nil
		}
		if err != nil {
			return false, "unavailable", err
		}
		if _, err := cfg.ResolveEnvironment(""); err != nil {
			return false, "site_selection_required", nil
		}
	}
	state, err := r.ReadMutationSetting(context.Background(), alias)
	return state.Enabled, state.Source, err
}

// ValidateSelection checks explicitly requested settings even when the
// capability's availability does not depend on site consent.
func (s registrySource) ValidateSelection(alias string) error {
	if alias != "" {
		_, _, err := s.runtime.environment(alias, false)
		return err
	}
	_, err := s.runtime.configuration()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// MutationsEnabled describes the invocation snapshot for discovery only.
// Execution checks current saved consent through ReadMutationSetting.
func (s registrySource) MutationsEnabled(alias string) (bool, error) {
	cfg, environment, err := s.runtime.environment(alias, false)
	if err != nil {
		if alias == "" {
			if _, loadErr := errors.AsType[*config.LoadError](err); !loadErr || errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
		}
		return false, err
	}
	state, err := siteMutationSetting(cfg, environment)
	return state.Enabled, err
}

// Authoritative reads and field validation can outlive the initial consent check.
// Bind every dispatch to the environment selected for this command.
func (r *runtimeDependencies) mutationWriteContext(ctx context.Context, operation string, env config.Environment, preview bool) context.Context {
	if preview {
		return ctx
	}
	return tableau.WithSubmissionCheck(ctx, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		cfg, err := config.Load(r.configPath)
		if err == nil {
			var enabled value.MutationSetting
			enabled, err = siteMutationSetting(cfg, env)
			if err == nil && enabled.Enabled {
				return nil
			}
		}
		return &errs.Error{ID: "mutation.disabled", Operation: operation, Environment: env.Alias, Site: env.SiteContentURL, Kind: errs.KindOperation, Summary: "Site consent could not be confirmed at submission.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: new(false), Cause: err, CorrectiveAction: commandhint.Environment(env.Alias, "mutation", "status")}
	})
}
