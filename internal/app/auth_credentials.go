package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	authops "github.com/ahillspace/tadx/actions/auth"
	coreauth "github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

type authCredentialResolver struct{ runtime *runtimeDependencies }

func (r authCredentialResolver) Resolve(_ context.Context, alias string) (authops.LoginTarget, error) {
	_, environment, err := r.runtime.environment(alias, true)
	if err != nil {
		return authops.LoginTarget{}, err
	}
	if strings.TrimSpace(os.Getenv(environment.Auth.PATNameEnv)) != "" || strings.TrimSpace(os.Getenv(environment.Auth.PATSecretEnv)) != "" {
		return authops.LoginTarget{}, &errs.Error{ID: "auth.login.environment_override", Kind: errs.KindOperation, Operation: "auth.login", Environment: environment.Alias, Summary: "Configured PAT environment variables override stored-credential login.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false), CorrectiveAction: fmt.Sprintf("Clear %s and %s from the calling process before stored-credential login. No PAT was requested, validated, or saved.", environment.Auth.PATNameEnv, environment.Auth.PATSecretEnv)}
	}
	return authops.LoginTarget{
		Environment:    environment.Alias,
		ServerURL:      environment.URL,
		SiteContentURL: environment.SiteContentURL,
	}, nil
}

type authLogoutResolver struct{ runtime *runtimeDependencies }

func (r authLogoutResolver) Resolve(_ context.Context, alias string, explicit bool) (authops.LogoutTarget, error) {
	// Resolve the credential reference from the current persisted configuration.
	configuration, err := config.Load(r.runtime.configPath)
	if err != nil {
		return authops.LogoutTarget{}, err
	}
	if alias == "" && !explicit {
		aliases := configuration.EnvironmentAliases()
		if len(aliases) != 1 {
			_, err := configuration.ResolveWriteEnvironment(alias)
			return authops.LogoutTarget{}, err
		}
		alias = aliases[0]
	}
	environment, invalidReference, err := configuration.EnvironmentForLogout(alias)
	if err != nil {
		return authops.LogoutTarget{}, err
	}
	defaultName, defaultSecret := config.DefaultPATVariableNames(environment.Alias)
	nameVariable := cmp.Or(environment.Auth.PATNameEnv, defaultName)
	secretVariable := cmp.Or(environment.Auth.PATSecretEnv, defaultSecret)
	available := config.ValidVariableReference(nameVariable) &&
		config.ValidVariableReference(secretVariable) &&
		strings.TrimSpace(os.Getenv(nameVariable)) != "" &&
		strings.TrimSpace(os.Getenv(secretVariable)) != ""
	return authops.LogoutTarget{
		Environment:                      environment.Alias,
		StoredCredentialReferencePresent: environment.Auth.CredentialRef != "",
		StoredCredentialReferenceInvalid: invalidReference,
		EnvironmentCredentialsAvailable:  available,
	}, nil
}

type loginAuthenticator struct{ runtime *runtimeDependencies }

func (a loginAuthenticator) Authenticate(ctx context.Context, target authops.LoginTarget, credential authops.LoginCredential) (authops.LoginAuthentication, error) {
	session, err := a.runtime.commandSessions().AuthenticateCredentials(ctx, coreauth.Target{
		Environment:    target.Environment,
		ServerURL:      target.ServerURL,
		SiteContentURL: target.SiteContentURL,
		Operation:      "auth.login",
	}, coreauth.PATCredentials{Name: credential.PATName, Secret: credential.PATSecret}, commandSigner{runtime: a.runtime})
	if err != nil {
		return authops.LoginAuthentication{}, err
	}
	return authops.LoginAuthentication{SiteLUID: session.SiteLUID(), UserLUID: session.UserLUID()}, nil
}

type authCredentialStore struct{ runtime *runtimeDependencies }

func (s authCredentialStore) Store(ctx context.Context, target authops.LoginTarget, credential authops.LoginCredential) (authops.LoginStoreResult, error) {
	if s.runtime == nil || s.runtime.patStore == nil {
		return authops.LoginStoreResult{}, errors.New("native credential storage is not configured")
	}
	var result authops.LoginStoreResult
	_, err := config.UpdateWithRollback(s.runtime.configPath, false, func(configuration config.Config) (config.Config, func() error, error) {
		environment, resolveErr := configuration.EnvironmentForRepair(target.Environment)
		if resolveErr != nil {
			return config.Config{}, nil, resolveErr
		}
		if environment.URL != target.ServerURL || environment.SiteContentURL != target.SiteContentURL {
			return config.Config{}, nil, errors.New("environment target changed after PAT validation")
		}
		resolved, resolveErr := configuration.ResolveEnvironment(target.Environment)
		if resolveErr != nil {
			return config.Config{}, nil, resolveErr
		}
		name, namePresent := os.LookupEnv(resolved.Auth.PATNameEnv)
		secret, secretPresent := os.LookupEnv(resolved.Auth.PATSecretEnv)
		result.EnvironmentVariablesOverride = namePresent && strings.TrimSpace(name) != "" && secretPresent && strings.TrimSpace(secret) != ""
		if environment.Auth.CredentialRef != "" {
			reference := coreauth.CredentialReference(environment.Auth.CredentialRef)
			replaceErr := s.runtime.patStore.ReplacePAT(ctx, reference, coreauth.CredentialTarget{ServerURL: target.ServerURL, SiteContentURL: target.SiteContentURL}, credential.PATName, credential.PATSecret)
			if replaceErr != nil {
				return config.Config{}, nil, replaceErr
			}
			// A pending configuration migration can still fail after replacement.
			result.Replaced = true
			return configuration, nil, config.ErrNoChange
		}
		stored, storeErr := s.runtime.patStore.StorePAT(ctx, coreauth.CredentialTarget{ServerURL: target.ServerURL, SiteContentURL: target.SiteContentURL}, credential.PATName, credential.PATSecret)
		if storeErr != nil {
			return config.Config{}, nil, storeErr
		}
		environment.Auth.CredentialRef = string(stored)
		configuration.Environments[target.Environment] = environment
		return configuration, func() error {
			deleteErr := s.runtime.patStore.DeletePAT(context.WithoutCancel(ctx), stored)
			if deleteErr == nil || credentialNotFound(deleteErr) {
				return nil
			}
			return &authops.LoginCleanupError{Entry: coreauth.CredentialStoreEntry(stored), Cause: deleteErr}
		}, nil
	})
	return result, err
}

func (s authCredentialStore) Remove(ctx context.Context, target authops.LogoutTarget) (authops.LogoutRemoveResult, error) {
	if s.runtime == nil || s.runtime.patStore == nil {
		return authops.LogoutRemoveResult{}, errors.New("native credential storage is not configured")
	}
	removed := false
	var reference coreauth.CredentialReference
	_, err := config.UpdateWithPostSave(s.runtime.configPath, false, func(configuration config.Config) (config.Config, func() error, error) {
		environment, _, resolveErr := configuration.EnvironmentForLogout(target.Environment)
		if resolveErr != nil {
			return config.Config{}, nil, resolveErr
		}
		if environment.Auth.CredentialRef == "" {
			return config.Config{}, nil, config.ErrNoChange
		}
		reference = coreauth.CredentialReference(environment.Auth.CredentialRef)
		if err := configuration.ClearCredentialReference(target.Environment); err != nil {
			return config.Config{}, nil, err
		}
		removed = true
		return configuration, func() error {
			deleteErr := s.runtime.patStore.DeletePAT(ctx, reference)
			if credentialNotFound(deleteErr) {
				return nil
			}
			return deleteErr
		}, nil
	})
	if err != nil {
		return authops.LogoutRemoveResult{}, orphanedCredentialError(err, reference)
	}
	return authops.LogoutRemoveResult{Removed: removed}, nil
}

// Session deletion precedes PAT deletion, so either or both entries may remain
// when the cleared reference took effect but deletion failed.
func orphanedCredentialError(err error, reference coreauth.CredentialReference) error {
	var installed *config.InstalledError
	if !errors.As(err, &installed) || installed.ExternalCommitConfirmed() {
		return err
	}
	return &errs.Error{
		Kind: errs.KindOperation, Summary: "The stored PAT could not be deleted after its reference was cleared.",
		Cause: err, Retryable: errs.Bool(false),
		CorrectiveAction: fmt.Sprintf("In the OS credential store, remove the saved session (%s) if present, then remove the PAT (%s). Logout no longer references these entries.", coreauth.SessionStoreEntry(reference), coreauth.CredentialStoreEntry(reference)),
	}
}

func credentialNotFound(err error) bool {
	var storeError *coreauth.CredentialStoreError
	return errors.As(err, &storeError) && storeError.Kind == coreauth.CredentialStoreNotFound
}
