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

func testRepository(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	repo := filepath.Join(home, "Documents", "My Tableau Repository")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestInstallRequiresAnExistingTableauRepository(t *testing.T) {
	repo := testRepository(t)
	if err := os.Remove(repo); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	_, err := Install(t.Context(), state, true, filepath.Join(state, "config"))
	if err == nil || !strings.Contains(err.Error(), "My Tableau Repository") {
		t.Fatalf("missing repository: %v", err)
	}
	for _, path := range []string{repo, filepath.Join(state, markerName)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected installation at %s: %v", path, err)
		}
	}
}

func TestInstallAuthorizesEveryPaneFromTheSameManifest(t *testing.T) {
	state, repo := t.TempDir(), testRepository(t)
	config := filepath.Join(state, "config")
	install := func() []byte {
		t.Helper()
		if _, err := Install(t.Context(), state, true, config); err != nil {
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

func TestInstallUpdatesOwnedMetadataWithoutChangingPaneURL(t *testing.T) {
	state, repo := t.TempDir(), testRepository(t)
	config := filepath.Join(state, "config")
	if _, err := Install(t.Context(), state, true, config); err != nil {
		t.Fatal(err)
	}
	record, err := readInstallation(state)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, "Extensions", manifestName)
	want, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	previous := bytes.Replace(want, []byte(`<author `), []byte(`<author organization="TADX" `), 1)
	if bytes.Equal(previous, want) {
		t.Fatal("expected author metadata")
	}
	record.Digest = digest(previous)
	if err := saveInstallation(state, record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, previous, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), state, true, config); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, want) {
		t.Fatal("metadata update did not preserve the authorized pane URL")
	}
	if _, err := Uninstall(t.Context(), state); err != nil {
		t.Fatalf("updated manifest was not recognized: %v", err)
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
	legacy := bytes.Replace(manifest(""), []byte("#tadx="), nil, 1)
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
	if _, err := Install(t.Context(), state, true, config); err != nil {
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
	legacy := bytes.Replace(manifest(""), []byte("#tadx="), nil, 1)
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))
	updated := manifest(key)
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
	if _, err := Install(t.Context(), state, true, config); err == nil {
		t.Fatal("interrupted migration overwrote a modified manifest")
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, edited) {
		t.Fatal("edited manifest did not survive interrupted migration retry")
	}
	if err := os.WriteFile(target, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), state, true, config); err != nil {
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
	state, repo := t.TempDir(), testRepository(t)
	dir := filepath.Join(repo, "Extensions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, manifestName)
	if err := os.WriteFile(target, []byte("existing user's file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, true, filepath.Join(state, "config")); err == nil {
		t.Fatal("overwrote a foreign manifest")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "existing user's file" {
		t.Fatal("foreign contents changed")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err = xml.Unmarshal(data, new(any)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"workspace-extension", `<author name="TADX" website="https://github.com/ahillspace/tadx"/>`, localOrigin, "<side-pane/>", `<resource id="name"><text locale="en_US">TADX Workspace Extension</text></resource>`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(data), "<permissions>") {
		t.Fatal("unsupported permissions")
	}
	if _, err = Install(context.Background(), state, true, filepath.Join(state, "config")); err != nil {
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
