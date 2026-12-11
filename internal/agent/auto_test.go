package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAutoInstallDetectsTargetsPreservesOtherSkillsAndRefreshesOwned(t *testing.T) {
	home := t.TempDir()
	agentDirs := []string{".codex", ".config/opencode", "Documents/My Tableau Repository/Tableau Agent"}
	for _, base := range agentDirs {
		other := filepath.Join(home, filepath.FromSlash(base), "skills", "my-skill")
		if err := os.MkdirAll(other, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "SKILL.md"), []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	preview, err := in.Install(context.Background(), "auto", true, false)
	if err != nil || !reflect.DeepEqual(preview.Targets, []string{"codex", "opencode", "tableau-studio"}) {
		t.Fatalf("preview: %#v %v", preview, err)
	}
	for _, base := range agentDirs {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(base), "skills", "tadx")); !os.IsNotExist(err) {
			t.Fatal("preview wrote package")
		}
	}
	result, err := in.Install(context.Background(), "auto", false, false)
	if err != nil || result.Status != "installed" || len(result.Skills) != 2*len(agentDirs) {
		t.Fatalf("install: %#v %v", result, err)
	}
	for _, base := range agentDirs {
		if err := os.WriteFile(filepath.Join(home, filepath.FromSlash(base), "skills", "tadx", "SKILL.md"), []byte("edited"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err = in.Install(context.Background(), "auto", false, false)
	if err != nil || result.Status != "installed" {
		t.Fatalf("refresh: %#v %v", result, err)
	}
	for _, base := range agentDirs {
		data, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(base), "skills", "my-skill", "SKILL.md"))
		if err != nil || string(data) != "untouched" {
			t.Fatalf("unrelated skill changed: %q %v", data, err)
		}
	}
}

func TestAutoInstallPortableFallbackAndPartialFailure(t *testing.T) {
	t.Run("fallback", func(t *testing.T) {
		home := t.TempDir()
		// A Tableau Desktop repository alone does not indicate Studio is configured.
		if err := os.MkdirAll(filepath.Join(home, "Documents", "My Tableau Repository"), 0700); err != nil {
			t.Fatal(err)
		}
		in := Installer{Home: func() (string, error) { return home, nil }}
		result, err := in.Install(context.Background(), "auto", false, false)
		if err != nil || !reflect.DeepEqual(result.Targets, []string{"generic"}) || len(result.Warnings) != 1 {
			t.Fatalf("fallback: %#v %v", result, err)
		}
		if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "tadx", "SKILL.md")); err != nil {
			t.Fatal(err)
		}
	})
	for _, test := range []struct{ completed, locked, directory string }{
		{"claude", "codex", ".codex/skills"},
		{"codex", "generic", ".agents/skills"},
	} {
		t.Run("locked "+test.locked, func(t *testing.T) {
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, "."+test.completed), 0700); err != nil {
				t.Fatal(err)
			}
			writeTestBundle(t, home, test.directory, "tadx")
			holdPackageLock(t, filepath.Join(home, test.directory))
			in := Installer{Home: func() (string, error) { return home, nil }}
			result, err := in.Install(t.Context(), "auto", false, false)
			if err == nil || result.Status != "partial" || len(result.Skills) != 2 || !strings.Contains(err.Error(), test.locked+": cannot acquire") {
				t.Fatalf("partial: %#v %v", result, err)
			}
			for _, skill := range result.Skills {
				if skill.Target != test.completed || skill.Status != "installed" {
					t.Fatalf("unexpected package state: %#v", skill)
				}
			}
		})
	}
}

func TestPackageRenameFailurePreservesCauseAndRollsBack(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := in.Install(context.Background(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	location := filepath.Join(home, ".codex", "skills", "tadx", "SKILL.md")
	if err := os.WriteFile(location, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("The process cannot access the file because it is being used by another process")
	in.rename = func(_ *os.Root, from, to string) error {
		return &os.LinkError{Op: "rename", Old: filepath.Join(home, from), New: filepath.Join(home, to), Err: cause}
	}
	_, err := in.Install(context.Background(), "codex", false, false)
	if err == nil || !errors.Is(err, cause) || !strings.Contains(err.Error(), "close programs") || strings.Contains(err.Error(), home) {
		t.Fatalf("diagnostic: %v", err)
	}
	data, readErr := os.ReadFile(location)
	if readErr != nil || string(data) != "original" {
		t.Fatalf("original lost: %q %v", data, readErr)
	}
}

func TestCodexLeavesModernPortableInstallationIntact(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := in.Install(context.Background(), "generic", false, false); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"install", "uninstall"} {
		if _, err := runOperation(in, operation, false, false); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"tadx", "tadx-pulse"} {
			if _, err := os.Stat(filepath.Join(home, ".agents", "skills", name, "SKILL.md")); err != nil {
				t.Fatalf("portable %s removed by Codex %s: %v", name, operation, err)
			}
		}
	}
}

func TestAutoInstallWithRedirectedDocuments(t *testing.T) {
	home, documents := t.TempDir(), t.TempDir()
	if err := os.Symlink(documents, filepath.Join(home, "Documents")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	result, err := in.Install(context.Background(), "auto", false, false)
	if err != nil || result.Status != "installed" || !reflect.DeepEqual(result.Targets, []string{"codex"}) {
		t.Fatalf("auto install: %#v %v", result, err)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "Tableau Studio") {
		t.Fatalf("missing Studio detection warning: %v", result.Warnings)
	}
	if _, err := in.Install(context.Background(), "tableau-studio", false, false); err == nil {
		t.Fatal("explicit installation accepted a linked Documents directory")
	}
	if entries, err := os.ReadDir(documents); err != nil || len(entries) != 0 {
		t.Fatalf("redirected Documents changed: %v %v", entries, err)
	}
}

func TestAutoInstallRejectsLinkedAgentConfig(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".codex")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := in.Install(context.Background(), "auto", false, false); err == nil {
		t.Fatal("auto followed agent link")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside target changed: %v %v", entries, err)
	}
}

func TestAutoInstallKeepsMatchingPortablePackagesInPlace(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	portable := map[string]os.FileInfo{}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		writeTestBundle(t, home, legacyCodexBase, name)
		location := legacyCodexBase + "/" + name
		info, err := os.Stat(filepath.Join(home, location))
		if err != nil {
			t.Fatal(err)
		}
		portable[location] = info
	}
	for _, preview := range []bool{true, false} {
		result, err := in.Install(t.Context(), "auto", preview, false)
		if err != nil || len(result.Skills) != 4 {
			t.Fatalf("preview=%t: %#v %v", preview, result, err)
		}
		seen := map[string]bool{}
		for _, skill := range result.Skills {
			if seen[skill.Path] {
				t.Fatalf("duplicate destination %s", skill.Path)
			}
			seen[skill.Path] = true
			if portable[skill.Path] != nil && (skill.Target != "generic" || skill.Status != "unchanged") {
				t.Fatalf("unexpected portable plan: %#v", skill)
			}
		}
		for location, before := range portable {
			after, err := os.Stat(filepath.Join(home, location))
			if !seen[location] || err != nil || !os.SameFile(before, after) {
				t.Fatalf("portable package %s missing or replaced: %v", location, err)
			}
		}
	}
}

func TestAutoInstallIdentifiesFailedPackage(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "tadx-pulse"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	want := []Skill{{Target: "claude", Name: "tadx-pulse", Path: ".claude/skills/tadx-pulse", Status: "failed"}}
	for _, preview := range []bool{true, false} {
		result, err := in.Install(t.Context(), "auto", preview, false)
		if err == nil || result.Status != "partial" || !reflect.DeepEqual(result.Skills, want) {
			t.Fatalf("preview=%t: %#v %v", preview, result, err)
		}
	}
}
