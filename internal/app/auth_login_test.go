package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	authops "github.com/ahillspace/tadx/actions/auth"
	coreauth "github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

type validLogin struct{}

func (validLogin) Authenticate(context.Context, authops.LoginTarget, authops.LoginCredential) (authops.LoginAuthentication, error) {
	return authops.LoginAuthentication{SiteLUID: "site", UserLUID: "user"}, nil
}

func TestAuthLoginMigrationConflict(t *testing.T) {
	t.Setenv("TADX_DEV_PAT_NAME", "")
	t.Setenv("TADX_DEV_PAT_SECRET", "")
	const ref coreauth.CredentialReference = "cred_11111111111111111111111111111111"
	denied := &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreDenied, Operation: "delete"}
	absent := &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreNotFound, Operation: "delete"}
	for _, tc := range []struct {
		name, original        string
		replaceErr, deleteErr error
		wantName              string
		wantOutcome           errs.Outcome
	}{
		{name: "replaced", original: string(ref), wantName: "private-name", wantOutcome: errs.OutcomeConfirmed},
		{name: "replacement failed", original: string(ref), replaceErr: errors.New("replace denied"), wantName: "old"},
		{name: "rollback failed", deleteErr: denied, wantName: "private-name", wantOutcome: errs.OutcomeUnknown},
		{name: "rollback succeeded"},
		{name: "already absent", deleteErr: absent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := authConfig(t, tc.original)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, []byte("\ndefault_workspace: "+filepath.ToSlash(filepath.Join(t.TempDir(), "dev"))+"\n")...)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".pre-workspace-migration-v1.bak", []byte("different backup\n"), 0600); err != nil {
				t.Fatal(err)
			}
			store := &fakePATStore{next: ref, deleteErr: tc.deleteErr, replaceErr: tc.replaceErr}
			if tc.original != "" {
				store.records = map[coreauth.CredentialReference]coreauth.PATCredentials{ref: {Name: "old", Secret: "old-secret"}}
			}
			runtime := &runtimeDependencies{configPath: path, patStore: store}
			action := authops.NewLogin(authCredentialResolver{runtime}, validLogin{}, authCredentialStore{runtime})
			_, err = action.Execute(t.Context(), authops.LoginInput{Environment: "dev", PATName: "private-name", PATSecret: "private-secret"})
			if tc.replaceErr != nil {
				if !errors.Is(err, tc.replaceErr) {
					t.Fatalf("missing replacement failure: %v", err)
				}
			} else if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "existing workspace migration backup differs") {
				t.Fatalf("missing migration failure: %v", err)
			}
			if errors.Is(err, denied) != (tc.deleteErr == denied) || errors.Is(err, absent) {
				t.Fatalf("wrong rollback cause: %v", err)
			}
			cfg, loadErr := config.Load(path)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if cfg.Environments["dev"].Auth.CredentialRef != tc.original || store.records[ref].Name != tc.wantName {
				t.Fatal("unexpected saved reference or credential")
			}
			p := errs.Structure(err).Error
			rendered, marshalErr := json.Marshal(p)
			if marshalErr != nil || strings.Contains(string(rendered), "private-") {
				t.Fatal("error did not render safely")
			}
			if p.ID != "auth.login.store" || p.Outcome != tc.wantOutcome {
				t.Fatalf("unexpected login error: %+v", p)
			}
			if tc.wantOutcome != "" && (p.Phase != errs.PhasePersistence || p.Retryable == nil || *p.Retryable) {
				t.Errorf("unsafe recovery: %+v", p)
			}
			if strings.Contains(p.CorrectiveAction, "not saved") != (tc.wantOutcome == "") || strings.Contains(p.CorrectiveAction, coreauth.CredentialStoreEntry(ref)) != (tc.deleteErr == denied) {
				t.Errorf("incorrect advice: %s", p.CorrectiveAction)
			}
			if tc.wantOutcome == errs.OutcomeConfirmed && (!strings.Contains(p.Summary, "replaced") || !strings.Contains(p.CorrectiveAction, "configuration")) {
				t.Errorf("missing replacement recovery: %+v", p)
			}
		})
	}
}
