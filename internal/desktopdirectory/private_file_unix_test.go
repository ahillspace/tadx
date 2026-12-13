//go:build unix

package desktopdirectory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledAuthorizationFilesHavePrivateModes(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(repo, "Extensions", manifestName), filepath.Join(state, markerName)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s has mode %o, want 600", filepath.Base(path), info.Mode().Perm())
		}
	}
}
