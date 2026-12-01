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

func (r *runtimeDependencies) ReadMutationStatus(ctx context.Context, alias string) (value.MutationStatus, error) {
	out := value.MutationStatus{Sites: []value.MutationConsent{}}
	appendSetting := func(setting value.MutationSetting) {
		out.Sites = append(out.Sites, value.MutationConsent{Environment: setting.Environment, Enabled: setting.Enabled, ServerURL: setting.ServerURL, SiteContentURL: setting.SiteContentURL, Source: setting.Source})
	}
	if alias != "" {
		setting, err := r.ReadMutationSetting(ctx, alias)
		if err != nil {
			return out, err
		}
		appendSetting(setting)
	} else {
		cfg, err := config.Load(r.configPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.Environments)) {
			environment := cfg.Environments[name]
			environment.Alias = name
			setting, err := siteMutationSetting(cfg, environment)
			if err != nil {
				return out, err
			}
			appendSetting(setting)
		}
	}
	if r.managedPolicy != nil && errors.Is(r.managedPolicy.CheckRemoteMutation(), managedpolicy.ErrRemoteMutationDenied) {
		out.Restriction = "Administrator-managed policy blocks remote mutations; enabled reports site consent only."
	}
	return out, nil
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
	server, err := config.CanonicalMutationServer(environment.URL)
	if err != nil {
		return value.MutationSetting{}, err
	}
	saved, err := cfg.MutationSetting(environment)
	if err != nil {
		return value.MutationSetting{}, err
	}
	state := value.MutationSetting{Source: "default_disabled", Scope: "site", Environment: environment.Alias, ServerURL: server, SiteContentURL: environment.SiteContentURL, Saved: saved}
	if saved != nil {
		state.Enabled = *saved
		state.Source = "saved_site_setting"
		state.SourceSetting = "site_mutations"
	}
	return state, nil
}
func (r *runtimeDependencies) WriteMutationSetting(_ context.Context, alias string, enabled bool) (value.MutationSetting, error) {
	var environment config.Environment
	cfg, err := config.Update(r.configPath, false, func(cfg config.Config) (config.Config, error) {
		var resolveErr error
		environment, resolveErr = cfg.ResolveWriteEnvironment(alias)
		if resolveErr != nil {
			return cfg, &errs.Error{ID: "mutation.set.environment", Kind: errs.KindUsage, Operation: "mutation.set", Environment: alias, Summary: "Select one configured environment before changing site consent.", Cause: resolveErr, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false)}
		}
		if err := cfg.SetMutationSetting(environment, enabled); err != nil {
			return cfg, err
		}
		return cfg, nil
	})
	if err != nil {
		return value.MutationSetting{}, err
	}
	state, err := siteMutationSetting(cfg, environment)
	state.Persisted = new(true)
	if err != nil {
		state.Saved = new(enabled)
		state.Source = "unavailable"
		state.Scope = "site"
		return state, &errs.Error{ID: "mutation.set.policy_unavailable", Kind: errs.KindOperation, Operation: "mutation.set", Summary: "The site setting was saved, but mutation policy could not be resolved.", Cause: err, Phase: errs.PhaseVerification, Outcome: errs.OutcomeConfirmed, Retryable: errs.Bool(false), CorrectiveAction: "Inspect mutation status for the selected environment; do not repeat the save."}
	}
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
