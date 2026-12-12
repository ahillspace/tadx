package profile_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/actions/env/profile"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestProfileWriteReportsInstalledConfiguration(t *testing.T) {
	installed := &config.InstalledError{Err: errors.New("directory sync failed")}
	cause := fmt.Errorf("save: %w", installed)
	ctx := t.Context()
	_, add := profile.NewAdd(&addTestStore{err: cause}).Execute(ctx, profile.AddInput{Alias: "dev", ServerURL: "https://example.test"})
	_, update := profile.NewUpdate(&updateTestStore{err: cause}).Execute(ctx, profile.UpdateInput{Alias: "dev", Patch: profile.Patch{SiteContentURL: profile.StringField{Set: true, Value: "site"}}})
	_, remove := profile.NewRemove(&removeTestStore{err: cause}).Execute(ctx, profile.RemoveInput{Alias: "dev"})
	_, setDefault := profile.NewSetDefault(&defaultTestStore{err: cause}).Execute(ctx, profile.SetDefaultInput{Alias: "dev"})
	for op, err := range map[string]error{"add": add, "update": update, "remove": remove, "set-default": setDefault} {
		p := errs.Structure(err).Error
		if !errors.Is(err, installed) || p.ID != "env.profile."+op+".write" || p.Environment != "dev" || p.Phase != errs.PhasePersistence || p.Outcome != errs.OutcomeConfirmed ||
			p.Retryable == nil || *p.Retryable || !strings.Contains(p.Summary, "took effect") || !strings.Contains(p.CorrectiveAction, "tadx env list --all --full") || strings.Contains(p.CorrectiveAction, "rerun") {
			t.Errorf("%s failure = %+v", op, p)
		}
	}
}

func TestProfileWriteDoesNotConfirmPreviewOrOrdinaryFailure(t *testing.T) {
	for _, preview := range []bool{true, false} {
		cause, suffix := errors.New("write denied"), ".write"
		if preview {
			cause, suffix = &config.InstalledError{Err: cause}, ".preview"
		}
		_, err := profile.NewRemove(&removeTestStore{err: cause}).Execute(t.Context(), profile.RemoveInput{Alias: "dev", Preview: preview})
		p := errs.Structure(err).Error
		if !errors.Is(err, cause) || p.ID != "env.profile.remove"+suffix || p.Outcome == errs.OutcomeConfirmed || p.Phase == errs.PhasePersistence {
			t.Errorf("preview=%t failure = %+v", preview, p)
		}
	}
}
