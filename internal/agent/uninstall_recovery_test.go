package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUninstallReportsPackageStateWhenRollbackIsIncomplete(t *testing.T) {
	const tadxPath, pulsePath = ".codex/skills/tadx", ".codex/skills/tadx-pulse"
	home := t.TempDir()
	if _, err := (Installer{Home: func() (string, error) { return home, nil }}).Install(context.Background(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	in.rename = func(root *os.Root, from, to string) error {
		// Staging the pulse package fails, and restoring the already staged
		// tadx package fails too, so the rollback stops with tadx staged.
		if from == pulsePath && strings.Contains(to, ".tadx-skill-staging") || to == tadxPath && strings.Contains(from, ".tadx-skill-staging") {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.New("sharing violation")}
		}
		return root.Rename(from, to)
	}
	result, err := in.Uninstall(context.Background(), "codex", false, false)
	if err == nil || !strings.Contains(err.Error(), "rollback is incomplete") {
		t.Fatalf("error = %v", err)
	}
	if result.Status != "partial" || len(result.Skills) != 2 {
		t.Fatalf("result = %#v", result)
	}
	want := map[string]string{"tadx": "backed-up", "tadx-pulse": "unchanged"}
	for _, skill := range result.Skills {
		if skill.Status != want[skill.Name] {
			t.Fatalf("%s status = %q, want %q (%#v)", skill.Name, skill.Status, want[skill.Name], result)
		}
		if skill.Status == "unchanged" {
			if skill.Backup != "" {
				t.Fatalf("%s package still in place reports backup %q", skill.Name, skill.Backup)
			}
			if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(skill.Path), "SKILL.md")); err != nil {
				t.Fatalf("%s not in place: %v", skill.Name, err)
			}
			continue
		}
		// A package left out of discovery names where its files are kept.
		if strings.HasPrefix(skill.Backup, "/") || !strings.HasPrefix(skill.Backup, ".codex/.tadx-skill-staging/"+skill.Name+"-") {
			t.Fatalf("%s backup = %q", skill.Name, skill.Backup)
		}
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(skill.Backup), "SKILL.md")); err != nil {
			t.Fatalf("%s package not at its reported backup: %v", skill.Name, err)
		}
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(skill.Path))); !os.IsNotExist(err) {
			t.Fatalf("%s reported as backed up but still discoverable: %v", skill.Name, err)
		}
	}
}

func TestUninstallRollbackThatCompletesReturnsOnlyTheCause(t *testing.T) {
	const pulsePath = ".codex/skills/tadx-pulse"
	home := t.TempDir()
	if _, err := (Installer{Home: func() (string, error) { return home, nil }}).Install(context.Background(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	in.rename = func(root *os.Root, from, to string) error {
		if from == pulsePath && strings.Contains(to, ".tadx-skill-staging") {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.New("sharing violation")}
		}
		return root.Rename(from, to)
	}
	result, err := in.Uninstall(context.Background(), "codex", false, false)
	if err == nil || strings.Contains(err.Error(), "rollback is incomplete") {
		t.Fatalf("error = %v", err)
	}
	if result.Status != "" || result.Skills != nil {
		t.Fatalf("restored uninstall reported package state: %#v", result)
	}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		if _, err := os.Stat(filepath.Join(home, ".codex", "skills", name, "SKILL.md")); err != nil {
			t.Fatalf("%s not restored: %v", name, err)
		}
	}
}

func TestUninstallReportsOnlyVerifiedBackupDigest(t *testing.T) {
	for _, change := range []string{"edited", "oversized"} {
		t.Run(change, func(t *testing.T) {
			home := t.TempDir()
			writeTestBundle(t, home, ".codex/skills", "tadx")
			in := Installer{Home: func() (string, error) { return home, nil }}
			in.rename = func(root *os.Root, from, to string) error {
				if to == ".codex/skills/tadx" {
					return errors.New("sharing violation")
				}
				if change == "edited" {
					if err := root.WriteFile(from+"/SKILL.md", []byte("concurrent edit"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Truncate(filepath.Join(home, from, "SKILL.md"), 16<<20+1); err != nil {
					t.Fatal(err)
				}
				return root.Rename(from, to)
			}
			result, err := in.Uninstall(t.Context(), "codex", false, false)
			if err == nil || result.Status != "partial" || len(result.Skills) != 2 {
				t.Fatalf("uninstall = %#v, %v", result, err)
			}
			skill := result.Skills[0]
			if skill.Status != "backed-up" || skill.Backup == "" {
				t.Fatalf("backup = %#v", skill)
			}
			root, err := os.OpenRoot(home)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			want, err := fingerprint(root, skill.Backup)
			if (err != nil) != (change == "oversized") || skill.SHA256 != want {
				t.Fatalf("reported digest %q, backup fingerprint = %q, %v", skill.SHA256, want, err)
			}
		})
	}
}

func TestUninstallCleansInterruptedFirstInstallUnderLock(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	base := filepath.Join(home, ".codex", "skills")
	if _, err := in.Uninstall(t.Context(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("uninstall created missing root: %v", err)
	}
	writeTestBundle(t, home, ".codex/skills", "tadx")
	stage := filepath.Join(base, ".tadx-stage-abandoned")
	if err := os.Rename(filepath.Join(base, "tadx"), stage); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"other", ".tadx-stage-file"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("active install", func(t *testing.T) {
		holdPackageLock(t, base)
		if _, err := in.Uninstall(t.Context(), "codex", true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Uninstall(t.Context(), "codex", false, false); err == nil {
			t.Fatal("ignored held lock")
		}
	})
	if _, err := os.Stat(filepath.Join(stage, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	result, err := in.Uninstall(t.Context(), "codex", false, false)
	if err != nil || result.Status != "unchanged" || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], ".tadx-stage-file") {
		t.Fatalf("uninstall = %#v, %v", result, err)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("abandoned stage remains: %v", err)
	}
	for _, name := range []string{"other", ".tadx-stage-file"} {
		if data, err := os.ReadFile(filepath.Join(base, name)); err != nil || string(data) != "keep" {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
}

func TestUninstallReportsRetainedPackagesAfterReceiptFailure(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := in.Install(t.Context(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	staged := make(map[string]string)
	in.rename = func(root *os.Root, from, to string) error {
		if to == ".codex/skills/tadx-pulse" {
			return errors.New("cannot restore pulse")
		}
		staged[from] = to
		return root.Rename(from, to)
	}
	in.commitReceipt = func(root *os.Root, _, _ string) error {
		if err := root.WriteFile(staged[".codex/skills/tadx"]+"/SKILL.md", []byte("late save"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(filepath.Join(home, staged[".codex/skills/tadx-pulse"], "SKILL.md"), 16<<20+1); err != nil {
			t.Fatal(err)
		}
		return errors.New("receipt unavailable")
	}
	result, err := in.Uninstall(t.Context(), "codex", false, false)
	if err == nil || result.Status != "partial" || len(result.Skills) != 2 {
		t.Fatalf("uninstall = %#v, %v", result, err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, skill := range result.Skills {
		if skill.Status != "backed-up" || skill.Backup == "" || skill.Backup != staged[skill.Path] {
			t.Fatalf("backup = %#v", skill)
		}
		want, err := fingerprint(root, skill.Backup)
		if (err != nil) != (skill.Name == "tadx-pulse") || skill.SHA256 != want {
			t.Errorf("%s reported digest %q, backup fingerprint = %q, %v", skill.Name, skill.SHA256, want, err)
		}
	}
}

func TestUninstallRollbackAfterStageDisappears(t *testing.T) {
	const destination = ".codex/skills/tadx"
	for _, status := range []string{"absent", "unchanged"} {
		t.Run(status, func(t *testing.T) {
			home := t.TempDir()
			in := Installer{Home: func() (string, error) { return home, nil }}
			installed, err := in.Install(t.Context(), "codex", false, false)
			if err != nil {
				t.Fatal(err)
			}
			var stage string
			in.rename = func(root *os.Root, from, to string) error {
				if from == destination {
					stage = to
				}
				return root.Rename(from, to)
			}
			var wantDigest string
			in.commitReceipt = func(root *os.Root, _, _ string) error {
				if status == "unchanged" {
					if err := root.Rename(stage, destination); err != nil {
						t.Fatal(err)
					}
					wantDigest = installed.Skills[0].SHA256
				} else if err := root.RemoveAll(stage); err != nil {
					t.Fatal(err)
				}
				return errors.New("receipt unavailable")
			}
			result, err := in.Uninstall(t.Context(), "codex", false, false)
			if err == nil || result.Status != "partial" || len(result.Skills) != 2 {
				t.Fatalf("uninstall = %#v, %v", result, err)
			}
			if skill := result.Skills[0]; skill.Path != destination || skill.Status != status || skill.Backup != "" || skill.SHA256 != wantDigest {
				t.Errorf("missing stage = %#v", skill)
			}
			if pulse := result.Skills[1]; pulse.Status != "unchanged" || pulse.Backup != "" || pulse.SHA256 != installed.Skills[1].SHA256 {
				t.Errorf("restored pulse = %#v", pulse)
			}
		})
	}
}
