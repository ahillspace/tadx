package desktopdirectory

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureDesktopContact = "maintainer@example.invalid"

func TestInstallAuthorizesEveryPaneFromTheSameManifest(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	config := filepath.Join(state, "config")
	install := func() []byte {
		t.Helper()
		if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, config); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(repo, "Extensions", manifestName))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	first := install()
	if key := manifestFixtureKey(t, first); len(key) != 32 {
		t.Fatal("installed manifest has no installation authorization")
	}
	if second := install(); !bytes.Equal(first, second) {
		t.Fatal("re-running setup changed the installed pane URL")
	}
}

// Install records the resolved repository even when setup uses a path alias.
func recordedRepository(t *testing.T, repo string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestLegacyManifestMigratesAndStopsItsHelper(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(repo, "Extensions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := manifest(fixtureDesktopContact, "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, manifestName)
	if err := os.WriteFile(target, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(state, "config")
	record := installation{ID: "old-helper", Config: config, Repository: recordedRepository(t, repo), Executable: executable,
		Digest: digest(legacy), Manifest: manifestName, Manual: true}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, markerName), data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel, _, err := installedContext(t.Context(), state)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, config); err != nil {
		t.Fatal(err)
	}
	migrated, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if key := manifestFixtureKey(t, migrated); len(key) != 32 {
		t.Fatal("migration did not authorize the pane through its manifest")
	}
	updated, err := readInstallation(state)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Config != record.Config || updated.Repository != record.Repository || updated.Executable != record.Executable ||
		updated.Manual != record.Manual || updated.PreviousDigest != "" || updated.Digest != digest(migrated) {
		t.Fatal("migration did not preserve the recorded installation")
	}
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("old helper survived authorization migration")
	}
}

func TestInstallResumesAnInterruptedManifestMigration(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(repo, "Extensions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := manifest(fixtureDesktopContact, "")
	if err != nil {
		t.Fatal(err)
	}
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))
	updated, err := manifest(fixtureDesktopContact, key)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(state, "config")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := installation{ID: "pending-update", Config: config, Repository: recordedRepository(t, repo), Executable: executable,
		Digest: digest(updated), PreviousDigest: digest(legacy), AuthKey: key, Manifest: manifestName, Manual: true}
	if err := saveInstallation(state, record); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, manifestName)
	edited := append(bytes.Clone(legacy), ' ')
	if err := os.WriteFile(target, edited, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, config); err == nil {
		t.Fatal("interrupted migration overwrote a modified manifest")
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, edited) {
		t.Fatal("edited manifest did not survive interrupted migration retry")
	}
	if err := os.WriteFile(target, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, config); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, updated) {
		t.Fatal("resumed migration did not install the recorded authorization")
	}
}

func manifestFixtureKey(t *testing.T, data []byte) []byte {
	t.Helper()
	_, fragment, ok := strings.Cut(string(data), localOrigin+"/#tadx=")
	if !ok {
		return nil
	}
	fragment, _, _ = strings.Cut(fragment, "</url>")
	key, err := base64.RawURLEncoding.Strict().DecodeString(fragment)
	if err != nil {
		t.Fatal("invalid installation authorization encoding")
	}
	return key
}

func TestManualInstallationPreservesForeignFiles(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	contact := strings.Join([]string{"maintainer", "example.invalid"}, "@")
	dir := filepath.Join(repo, "Extensions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, manifestName)
	if err := os.WriteFile(target, []byte("existing user's file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err == nil {
		t.Fatal("overwrote a foreign manifest")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "existing user's file" {
		t.Fatal("foreign contents changed")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err = xml.Unmarshal(data, new(any)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"workspace-extension", `email="` + contact + `"`, localOrigin, "<side-pane/>", `<resource id="name"><text locale="en_US">TADX Workspace Extension</text></resource>`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(data), "<permissions>") {
		t.Fatal("unsupported permissions")
	}
	if _, err = Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(target, append(data, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Uninstall(context.Background(), state); err == nil {
		t.Fatal("removed an edited manifest")
	}
	if err = os.WriteFile(target, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Uninstall(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("manifest remained")
	}
}

func TestUninstallUsesRecordedManifestName(t *testing.T) {
	for _, tt := range []struct {
		name, recorded string
		wantError      bool
	}{
		{"prior installation", "", false},
		{"unrecognized filename", "different.trex", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(repo, "Extensions")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(dir, legacyManifestName)
			other := filepath.Join(dir, "different.trex")
			data := []byte("unchanged manifest")
			for _, file := range []string{old, other} {
				if err := os.WriteFile(file, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			record := installation{ID: "fixture", Config: filepath.Join(state, "config"), Executable: filepath.Join(state, "tadx"), Repository: repo, Manual: true, Digest: digest(data), Manifest: tt.recorded}
			b, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, markerName), b, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Uninstall(t.Context(), state); (err != nil) != tt.wantError {
				t.Fatalf("uninstall error = %v", err)
			}
			_, err = os.Stat(old)
			if tt.wantError && err != nil || !tt.wantError && !os.IsNotExist(err) {
				t.Fatalf("unexpected previous manifest state: %v", err)
			}
			if _, err := os.Stat(other); err != nil {
				t.Fatalf("unrelated manifest: %v", err)
			}
		})
	}
}
