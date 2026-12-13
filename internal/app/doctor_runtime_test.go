package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	doctorrun "github.com/ahillspace/tadx/actions/doctor/run"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/config"
)

func runDoctor(t *testing.T, options Options, wantExit int) []doctorrun.Check {
	t.Helper()
	var out bytes.Buffer
	code := Run(t.Context(), []string{"doctor", "--environment", "dev", "--full", "--json"}, &out, options)
	var result doctorrun.Output
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || code != wantExit || len(result.Checks) != 6 {
		t.Fatalf("exit=%d err=%v output=%s", code, err, out.String())
	}
	for _, forbidden := range []string{"fixture-name", "fixture-secret", "session-token", "private-rejection"} {
		if strings.Contains(out.String(), forbidden) {
			t.Fatal("doctor disclosed credential or server details")
		}
	}
	return result.Checks
}

type rejectDoctorSignIn struct {
	http.RoundTripper
	attempts int
}

func (r *rejectDoctorSignIn) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path != "/api/3.29/auth/signin" {
		return r.RoundTripper.RoundTrip(req)
	}
	r.attempts++
	return &http.Response{
		StatusCode: http.StatusUnauthorized, Request: req,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(`{"error":{"code":"401001","summary":"private-rejection","detail":"private-rejection"}}`)),
	}, nil
}

func TestDoctorValidatesStoredPATDespiteSavedSession(t *testing.T) {
	tableau := &sessionTableau{}
	options, store := storedPATEnvironment(t, tableau)
	t.Setenv("TADX_DEV_PAT_NAME", "  ")
	for _, secret := range []string{"", " \t"} {
		t.Setenv("TADX_DEV_PAT_SECRET", secret)
		checks := runDoctor(t, options, 0)
		if checks[1].PAT.Source != "credential_store_reference" || checks[2].Status != doctorrun.StatusPass || len(store.sessions) != 1 {
			t.Fatalf("stored PAT not selected: %+v", checks)
		}
	}
	tableau.expire()
	reject := &rejectDoctorSignIn{RoundTripper: options.HTTPClient.Transport}
	options.HTTPClient.Transport = reject
	checks := runDoctor(t, options, 1)
	if reject.attempts != 1 || checks[2].Status != doctorrun.StatusFail {
		t.Fatalf("sign-ins=%d checks=%+v", reject.attempts, checks)
	}
	t.Setenv("TADX_DEV_PAT_SECRET", "fixture-secret")
	checks = runDoctor(t, options, 1)
	if checks[1].PAT.Source != "incomplete_environment" || checks[2].Status != doctorrun.StatusBlocked || reject.attempts != 1 {
		t.Fatalf("partial environment used stored credentials: %+v", checks)
	}
}

func TestDoctorConfigurationSnapshot(t *testing.T) {
	path := authConfig(t, "")
	probes := doctorRuntime{runtime: &runtimeDependencies{configPath: path}}
	scope := doctorrun.Scope{Environment: "dev"}
	state, err := probes.CheckConfiguration(t.Context(), scope)
	if err != nil || !state.Present || state.SelectionInvalid {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	replacement := config.Config{
		Version:      config.CurrentVersion,
		Environments: map[string]config.Environment{"other": {URL: "https://other.example.test", Auth: config.Auth{Type: config.AuthTypePAT}}},
	}
	if err := config.Save(path, replacement); err != nil {
		t.Fatal(err)
	}
	pat, err := probes.CheckPATReferences(t.Context(), scope)
	if err != nil || pat.NameVariable != "TADX_DEV_PAT_NAME" {
		t.Fatalf("pat=%+v err=%v", pat, err)
	}
}

func TestDoctorConfigurationLoadDiagnostics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	missing := doctorRuntime{runtime: &runtimeDependencies{configPath: path}}
	if state, err := missing.CheckConfiguration(t.Context(), doctorrun.Scope{}); err != nil || state.Present {
		t.Fatalf("missing settings: state=%+v err=%v", state, err)
	}
	if err := os.WriteFile(path, []byte("version: ["), 0600); err != nil {
		t.Fatal(err)
	}
	_, want := config.Load(path)
	if want == nil {
		t.Fatal("expected invalid configuration")
	}
	probes := doctorRuntime{runtime: &runtimeDependencies{configPath: path}}
	state, err := probes.CheckConfiguration(t.Context(), doctorrun.Scope{})
	if err == nil || state.Cause != want.Error() || state.ConfigPath != path {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestDoctorInspectsCacheGenerations(t *testing.T) {
	t.Setenv("TADX_DEV_PAT_NAME", " ")
	t.Setenv("TADX_DEV_PAT_SECRET", " \t")
	options := Options{ConfigPath: authConfig(t, ""), HTTPClient: &http.Client{Transport: overviewForbiddenTransport{t}}}
	root := filepath.Dir(options.ConfigPath)
	store := cache.NewTargetStore(root, "https://tableau.example.test", "test-site", nil)
	path := filepath.Join(root, store.RelativePath())
	check := func(want doctorrun.Status, summary string) {
		t.Helper()
		checks := runDoctor(t, options, 1)
		if checks[1].PAT.Source != "unavailable" || checks[2].Status != doctorrun.StatusBlocked || checks[3].Status != want || !strings.Contains(checks[3].Summary, summary) {
			t.Fatalf("checks=%+v", checks)
		}
	}
	check(doctorrun.StatusInfo, "No current cache generation")
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected cache directory: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(doctorrun.StatusFail, "could not be read")
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("empty cache changed: %v %v", info, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected cache files: %v %v", entries, err)
	}

	ctx := t.Context()
	now := time.Now().UTC()
	metadata := cache.GenerationMetadata{Environment: "dev", Site: "test-site", GeneratedAt: now, RequestedScopes: []string{"permissions"}}
	writer, err := store.BeginGeneration(ctx, metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	check(doctorrun.StatusInfo, "No current cache generation")
	if err := store.UpsertResources(ctx, []cache.ResourceEntry{{Environment: "dev", Site: "test-site", Kind: "workbook", LUID: "wb-1", Name: "Report", Coverage: "summary", ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	check(doctorrun.StatusInfo, "No current cache generation")
	writer, err = store.BeginGeneration(ctx, metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if err := writer.MarkPermissionsIncomplete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Publish(ctx); err != nil {
		t.Fatal(err)
	}
	check(doctorrun.StatusWarn, "incomplete")
	if _, err := store.Replace(ctx, cache.Generation{Environment: "dev", Site: "test-site", GeneratedAt: now, Complete: true, Scopes: []string{"projects"}, Records: []cache.Record{}}); err != nil {
		t.Fatal(err)
	}
	check(doctorrun.StatusPass, "complete and fresh")
}
