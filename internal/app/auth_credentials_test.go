package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	authops "github.com/ahillspace/tadx/actions/auth"
	coreauth "github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

type fakePATStore struct {
	mu         sync.Mutex
	next       coreauth.CredentialReference
	records    map[coreauth.CredentialReference]coreauth.PATCredentials
	deleted    []coreauth.CredentialReference
	deleteErr  error
	replaceErr error
	sessions   map[coreauth.CredentialReference]coreauth.SavedSession
}

func (s *fakePATStore) StorePAT(_ context.Context, _ coreauth.CredentialTarget, name, secret string) (coreauth.CredentialReference, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = make(map[coreauth.CredentialReference]coreauth.PATCredentials)
	}
	s.records[s.next] = coreauth.PATCredentials{Name: name, Secret: secret, Source: coreauth.CredentialSourceOSKeyring}
	return s.next, nil
}

func (s *fakePATStore) ReplacePAT(_ context.Context, reference coreauth.CredentialReference, _ coreauth.CredentialTarget, name, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaceErr != nil {
		return s.replaceErr
	}
	if s.records == nil {
		s.records = make(map[coreauth.CredentialReference]coreauth.PATCredentials)
	}
	s.records[reference] = coreauth.PATCredentials{Name: name, Secret: secret, Source: coreauth.CredentialSourceOSKeyring}
	delete(s.sessions, reference)
	return nil
}

func (s *fakePATStore) LoadPAT(_ context.Context, reference coreauth.CredentialReference, _ coreauth.CredentialTarget) (coreauth.PATCredentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	credential, ok := s.records[reference]
	if !ok {
		return coreauth.PATCredentials{}, &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreNotFound, Operation: "load"}
	}
	return credential, nil
}

func (s *fakePATStore) DeletePAT(_ context.Context, reference coreauth.CredentialReference) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteErr != nil {
		if failure, ok := s.deleteErr.(*coreauth.CredentialStoreError); ok && failure.Kind == coreauth.CredentialStoreNotFound {
			delete(s.records, reference)
		}
		return s.deleteErr
	}
	if _, ok := s.records[reference]; !ok {
		return &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreNotFound, Operation: "delete"}
	}
	delete(s.records, reference)
	delete(s.sessions, reference)
	s.deleted = append(s.deleted, reference)
	return nil
}

func (s *fakePATStore) LoadSession(_ context.Context, reference coreauth.CredentialReference, _ coreauth.CredentialTarget) (coreauth.SavedSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, ok := s.sessions[reference]
	if !ok {
		return coreauth.SavedSession{}, &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreNotFound, Operation: "session load"}
	}
	return saved, nil
}

func (s *fakePATStore) SaveSession(_ context.Context, reference coreauth.CredentialReference, _ coreauth.CredentialTarget, saved coreauth.SavedSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = make(map[coreauth.CredentialReference]coreauth.SavedSession)
	}
	s.sessions[reference] = saved
	return nil
}

func TestAuthCredentialStoreLogoutRestoresReferenceWhenDeletionFails(t *testing.T) {
	reference := coreauth.CredentialReference("cred_55555555555555555555555555555555")
	path := authConfig(t, string(reference))
	store := &fakePATStore{
		records: map[coreauth.CredentialReference]coreauth.PATCredentials{
			reference: {Name: "name", Secret: "secret", Source: coreauth.CredentialSourceOSKeyring},
		},
		deleteErr: &coreauth.CredentialStoreError{Kind: coreauth.CredentialStoreDenied, Operation: "delete"},
	}
	service := authCredentialStore{runtime: &runtimeDependencies{configPath: path, patStore: store}}

	if _, err := service.Remove(context.Background(), authops.LogoutTarget{Environment: "dev"}); err == nil {
		t.Fatal("Remove() error = nil")
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := loaded.Environments["dev"].Auth.CredentialRef; got != string(reference) {
		t.Fatalf("CredentialRef = %q, want restored %q", got, reference)
	}
}

func TestAuthCredentialStorePersistsOpaqueReferenceAndReplacesOldPAT(t *testing.T) {
	oldReference := coreauth.CredentialReference("cred_00000000000000000000000000000000")
	path := authConfig(t, string(oldReference))
	store := &fakePATStore{
		records: map[coreauth.CredentialReference]coreauth.PATCredentials{
			oldReference: {Name: "old", Secret: "old-secret", Source: coreauth.CredentialSourceOSKeyring},
		},
	}
	service := authCredentialStore{runtime: &runtimeDependencies{configPath: path, patStore: store}}

	_, err := service.Store(context.Background(), authops.LoginTarget{Environment: "dev", ServerURL: "https://tableau.example.test", SiteContentURL: "test-site"}, authops.LoginCredential{PATName: "new", PATSecret: "new-secret"})
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := loaded.Environments["dev"].Auth.CredentialRef; got != string(oldReference) {
		t.Fatalf("CredentialRef = %q, want stable %q", got, oldReference)
	}
	credential := store.records[oldReference]
	if credential.Name != "new" || credential.Secret != "new-secret" {
		t.Fatal("stored credential was not replaced in place")
	}
}

func TestAuthCredentialStoreLogoutDeletesPATAndReference(t *testing.T) {
	reference := coreauth.CredentialReference("cred_22222222222222222222222222222222")
	path := authConfig(t, string(reference))
	store := &fakePATStore{
		records: map[coreauth.CredentialReference]coreauth.PATCredentials{
			reference: {Name: "name", Secret: "secret", Source: coreauth.CredentialSourceOSKeyring},
		},
	}
	service := authCredentialStore{runtime: &runtimeDependencies{configPath: path, patStore: store}}

	result, err := service.Remove(context.Background(), authops.LogoutTarget{Environment: "dev"})
	if err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if !result.Removed {
		t.Fatal("Remove() reported unchanged")
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := loaded.Environments["dev"].Auth.CredentialRef; got != "" {
		t.Fatalf("CredentialRef = %q, want empty", got)
	}
	if _, exists := store.records[reference]; exists {
		t.Fatal("stored credential was not deleted")
	}
}

func TestAuthCredentialStoreLogoutClearsStaleReference(t *testing.T) {
	reference := coreauth.CredentialReference("cred_44444444444444444444444444444444")
	path := authConfig(t, string(reference))
	store := &fakePATStore{records: make(map[coreauth.CredentialReference]coreauth.PATCredentials)}
	service := authCredentialStore{runtime: &runtimeDependencies{configPath: path, patStore: store}}

	result, err := service.Remove(context.Background(), authops.LogoutTarget{Environment: "dev"})
	if err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if !result.Removed {
		t.Fatal("Remove() reported unchanged")
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := loaded.Environments["dev"].Auth.CredentialRef; got != "" {
		t.Fatalf("CredentialRef = %q, want empty", got)
	}
}

func authConfig(t *testing.T, credentialReference string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := config.Save(path, config.Config{
		Version: config.CurrentVersion,
		Environments: map[string]config.Environment{
			"dev": {
				URL:            "https://tableau.example.test",
				SiteContentURL: "test-site",
				Auth:           config.Auth{Type: config.AuthTypePAT, CredentialRef: credentialReference},
			},
		},
	})
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	return path
}

func TestAuthCredentialStoreNamesOrphanedEntryWhenDeletionFailsAfterInstall(t *testing.T) {
	reference := coreauth.CredentialReference("cred_88888888888888888888888888888888")
	failed := orphanedCredentialError(&config.InstalledError{Err: errors.New("sync failed"), ExternalErr: errors.New("delete denied")}, reference)
	_, advice := errs.RetryAdvice(failed)
	session := strings.Index(advice, "session:v1:88888888888888888888888888888888")
	pat := strings.Index(advice, coreauth.CredentialStoreEntry(reference))
	if session < 0 || pat <= session || !strings.Contains(advice, "if present") {
		t.Fatalf("corrective action = %q, want the optional session before the PAT", advice)
	}
	for _, err := range []error{errors.New("plain failure"), &config.InstalledError{Err: errors.New("sync failed")}} {
		if got := orphanedCredentialError(err, reference); got != err {
			t.Fatalf("orphanedCredentialError(%v) = %v, want unchanged", err, got)
		}
	}
}

func TestLogoutRejectsSharedCredential(t *testing.T) {
	const reference coreauth.CredentialReference = "cred_33333333333333333333333333333333"
	for _, peer := range []string{"copy", ""} {
		t.Run(strconv.Quote(peer), func(t *testing.T) {
			field := "      credential_ref: " + string(reference) + "\n"
			path := resilienceConfig(t, field)
			store := &fakePATStore{records: map[coreauth.CredentialReference]coreauth.PATCredentials{reference: {}}}
			runtime := &runtimeDependencies{configPath: path, patStore: store}
			target, err := (authLogoutResolver{runtime: runtime}).Resolve(t.Context(), "broken", true)
			if err != nil || !target.StoredCredentialReferencePresent {
				t.Fatalf("unique credential resolution: %+v, %v", target, err)
			}
			resilienceReplace(t, path, field, field+"  "+strconv.Quote(peer)+":\n    url: https://tableau.example.test\n    auth:\n      type: pat\n"+field)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"--preview", "--preview=false"} {
				for _, args := range [][]string{
					{"auth", "logout", "--environment", "broken", mode, "--json"},
					{"env", "remove", "broken", mode, "--json"},
					{"env", "update", "broken", "--site", "other", mode, "--json"},
				} {
					code, out := resilienceRun(t, Options{ConfigPath: path, PATStore: store}, args...)
					if code == 0 || !strings.Contains(out, "shared credential_ref") || strings.Contains(out, "auth logout") || strings.Contains(out, string(reference)) {
						t.Errorf("%v, want safe recovery for a shared reference: %s", args, out)
					}
				}
			}
			if _, err := (authCredentialStore{runtime: runtime}).Remove(t.Context(), target); err == nil {
				t.Error("locked logout accepted a reference shared after resolution")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || len(store.deleted) != 0 || len(store.records) != 1 {
				t.Error("blocked command changed the configuration or deleted a shared credential")
			}
		})
	}
}
