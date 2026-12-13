package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// editInstalledPackages installs both packages for codex and then edits each
// one, so the next install must back up and replace both.
func editInstalledPackages(t *testing.T, home string) {
	t.Helper()
	in := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := in.Install(context.Background(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		location := filepath.Join(home, ".codex", "skills", name, "SKILL.md")
		if err := os.WriteFile(location, []byte("edited "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstallReportsPackageStateWhenRollbackIsIncomplete(t *testing.T) {
	const tadxPath, pulsePath = ".codex/skills/tadx", ".codex/skills/tadx-pulse"
	commitsPulse := func(from, to string) bool { return to == pulsePath && strings.Contains(from, ".tadx-stage-") }
	for _, test := range []struct {
		name string
		// fail selects the rollback rename that fails after the pulse commit fails.
		fail       func(from, to string) bool
		wantStatus map[string]string
	}{
		{
			name:       "committed package cannot be withdrawn",
			fail:       func(from, to string) bool { return from == tadxPath && strings.Contains(to, ".tadx-skill-staging") },
			wantStatus: map[string]string{"tadx": "replaced", "tadx-pulse": "unchanged"},
		},
		{
			name:       "previous package cannot be restored",
			fail:       func(from, to string) bool { return to == pulsePath && strings.Contains(from, ".tadx-skill-backups") },
			wantStatus: map[string]string{"tadx": "replaced", "tadx-pulse": "backed-up"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			editInstalledPackages(t, home)
			in := Installer{Home: func() (string, error) { return home, nil }}
			in.rename = func(root *os.Root, from, to string) error {
				if commitsPulse(from, to) || test.fail(from, to) {
					return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.New("sharing violation")}
				}
				return root.Rename(from, to)
			}
			result, err := in.Install(context.Background(), "codex", false, false)
			if err == nil || !strings.Contains(err.Error(), "rollback is incomplete") {
				t.Fatalf("error = %v", err)
			}
			if result.Status != "partial" || len(result.Skills) != 2 {
				t.Fatalf("result = %#v", result)
			}
			for _, skill := range result.Skills {
				if skill.Status != test.wantStatus[skill.Name] {
					t.Fatalf("%s status = %q, want %q (%#v)", skill.Name, skill.Status, test.wantStatus[skill.Name], result)
				}
				if skill.Status == "unchanged" {
					if skill.Backup != "" {
						t.Fatalf("%s restored package still reports backup %q", skill.Name, skill.Backup)
					}
					data, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(skill.Path), "SKILL.md"))
					if err != nil || string(data) != "edited "+skill.Name {
						t.Fatalf("%s not restored: %q %v", skill.Name, data, err)
					}
					continue
				}
				// Every package left changed names where its previous version is kept.
				if strings.HasPrefix(skill.Backup, "/") || !strings.HasPrefix(skill.Backup, ".codex/.tadx-skill-backups/"+skill.Name+"-") {
					t.Fatalf("%s backup = %q", skill.Name, skill.Backup)
				}
				data, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(skill.Backup), "SKILL.md"))
				if err != nil || string(data) != "edited "+skill.Name {
					t.Fatalf("%s previous package not at its reported backup: %q %v", skill.Name, data, err)
				}
			}
		})
	}
}

func TestAutoInstallKeepsPackageStateOfATargetWithIncompleteRollback(t *testing.T) {
	home := t.TempDir()
	editInstalledPackages(t, home)
	in := Installer{Home: func() (string, error) { return home, nil }}
	in.rename = func(root *os.Root, from, to string) error {
		committingPulse := to == ".codex/skills/tadx-pulse" && strings.Contains(from, ".tadx-stage-")
		withdrawingTadx := from == ".codex/skills/tadx" && strings.Contains(to, ".tadx-skill-staging")
		if committingPulse || withdrawingTadx {
			return errors.New("sharing violation")
		}
		return root.Rename(from, to)
	}
	result, err := in.Install(context.Background(), "auto", false, false)
	if err == nil || result.Status != "partial" {
		t.Fatalf("result = %#v, error = %v", result, err)
	}
	got := map[string]string{}
	for _, skill := range result.Skills {
		if skill.Target != "codex" {
			t.Fatalf("skill without its target: %#v", skill)
		}
		if _, duplicate := got[skill.Name]; duplicate {
			t.Fatalf("duplicate %s entries: %#v", skill.Name, result.Skills)
		}
		got[skill.Name] = skill.Status
	}
	if got["tadx"] != "replaced" || got["tadx-pulse"] != "unchanged" || len(got) != 2 {
		t.Fatalf("statuses = %v", got)
	}
}

func TestInstallRemovesAbandonedStagingDirectories(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	base := filepath.Join(home, ".codex", "skills")
	abandoned := filepath.Join(base, ".tadx-stage-ABANDONED")
	if err := os.MkdirAll(filepath.Join(abandoned, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abandoned, "nested", "SKILL.md"), []byte("name: tadx\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".tadx-stage-FILE"), []byte("not a stage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(outside, filepath.Join(base, ".tadx-stage-LINK")) == nil
	other := filepath.Join(base, "other-skill")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}

	in := Installer{Home: func() (string, error) { return home, nil }}
	result, err := in.Install(context.Background(), "codex", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(abandoned); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned stage remains: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("unrelated skill removed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "keep")); err != nil || string(data) != "outside" {
		t.Fatalf("linked stage target changed: %q %v", data, err)
	}
	leftInPlace := []string{".tadx-stage-FILE"}
	if linked {
		leftInPlace = append(leftInPlace, ".tadx-stage-LINK")
	}
	for _, name := range leftInPlace {
		if _, err := os.Lstat(filepath.Join(base, name)); err != nil {
			t.Fatalf("%s removed: %v", name, err)
		}
		warned := false
		for _, warning := range result.Warnings {
			warned = warned || (strings.Contains(warning, name) && !strings.Contains(warning, home))
		}
		if !warned {
			t.Fatalf("no home-relative warning for %s: %v", name, result.Warnings)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tadx-stage-") && entry.Type().IsDir() {
			t.Fatalf("stage directory remains after install: %s", entry.Name())
		}
	}
}

func TestInstallRollbackPreservesConcurrentSave(t *testing.T) {
	const destination = ".codex/skills/tadx"
	for _, timing := range []string{"receipt failure", "withdrawal"} {
		t.Run(timing, func(t *testing.T) {
			home := t.TempDir()
			old := seedOldInstalledSkill(t, home, "codex")
			in := Installer{Home: func() (string, error) { return home, nil }}
			save := func(root *os.Root) {
				if err := root.WriteFile(destination+"/notes.txt", []byte("new notes"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			in.commitReceipt = func(root *os.Root, _, _ string) error {
				if timing == "receipt failure" {
					save(root)
				}
				return errors.New("receipt unavailable")
			}
			in.rename = func(root *os.Root, from, to string) error {
				if timing == "withdrawal" && from == destination && !strings.Contains(to, ".tadx-skill-backups") {
					save(root)
				}
				return root.Rename(from, to)
			}
			result, err := in.Install(t.Context(), "codex", false, false)
			data, readErr := os.ReadFile(filepath.Join(home, destination, "notes.txt"))
			if readErr != nil || string(data) != "new notes" {
				t.Errorf("saved notes = %q, %v", data, readErr)
			}
			if err == nil || !strings.Contains(err.Error(), "rollback is incomplete") || result.Status != "partial" || len(result.Skills) != 2 {
				t.Fatalf("result = %#v, error = %v", result, err)
			}
			root, err := os.OpenRoot(home)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			skill := result.Skills[0]
			if got, err := fingerprint(root, skill.Backup); err != nil || got != old {
				t.Fatalf("previous package = %q, %v", got, err)
			}
			if got, err := fingerprint(root, destination); err != nil || got != skill.SHA256 || skill.Files != 0 || skill.Status != "replaced" || result.Skills[1].Status != "absent" {
				t.Fatalf("package state = %#v, fingerprint = %q, %v", result, got, err)
			}
		})
	}
}

func TestInstallRollbackReportsSavedPackageWhenReturnFails(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	const destination = ".codex/skills/tadx"
	var retained string
	in.rename = func(root *os.Root, from, to string) error {
		switch {
		case to == destination+"-pulse":
			if err := root.WriteFile(destination+"/notes.txt", []byte("new notes"), 0o600); err != nil {
				t.Fatal(err)
			}
			return errors.New("pulse commit failed")
		case from == destination:
			retained = to
		case from == retained:
			return errors.New("return failed")
		}
		return root.Rename(from, to)
	}
	result, err := in.Install(t.Context(), "codex", false, false)
	if err == nil || result.Status != "partial" || len(result.Skills) != 2 || result.Skills[0].Status != "absent" {
		t.Fatalf("result = %#v, error = %v", result, err)
	}
	if !strings.HasPrefix(retained, ".codex/.tadx-skill-staging/") || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], retained) {
		t.Fatalf("recovery path = %q, warnings = %v", retained, result.Warnings)
	}
	// A later install cleans abandoned stages but must leave recovery files intact.
	in.rename = nil
	if _, err := in.Install(t.Context(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, retained, "notes.txt"))
	if err != nil || string(data) != "new notes" {
		t.Fatalf("saved notes = %q, %v", data, err)
	}
}

func TestInstallRollbackChecksWithdrawalsAfterBackupRestore(t *testing.T) {
	const destination = ".codex/skills/tadx"
	for _, test := range []struct {
		name        string
		edit        string
		move        bool
		failRestore bool
	}{
		{name: "clean"},
		{name: "withdrawal moved away", move: true},
		{name: "withdrawal moved away before restore failure", move: true, failRestore: true},
		{name: "edited replacement", edit: destination},
		{name: "earlier withdrawal edited before restore failure", edit: destination + "-pulse", failRestore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			old := seedOldInstalledSkill(t, home, "codex")
			in := Installer{Home: func() (string, error) { return home, nil }}
			in.commitReceipt = func(*os.Root, string, string) error { return errors.New("receipt unavailable") }
			withdrawn := map[string]string{}
			in.rename = func(root *os.Root, from, to string) error {
				if strings.HasPrefix(to, ".codex/.tadx-skill-staging/") {
					withdrawn[from] = to
				}
				if to == destination && strings.Contains(from, ".tadx-skill-backups") {
					if test.move {
						if err := root.Rename(withdrawn[destination], "moved"); err != nil {
							t.Fatal(err)
						}
					}
					if test.edit != "" {
						if err := root.WriteFile(withdrawn[test.edit]+"/SKILL.md", []byte("late save"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if test.failRestore {
						return errors.New("restore failed")
					}
				}
				return root.Rename(from, to)
			}
			result, err := in.Install(t.Context(), "codex", false, false)
			if err == nil || len(withdrawn) != 2 {
				t.Fatalf("withdrawals = %v, error = %v", withdrawn, err)
			}
			for source, location := range withdrawn {
				if source != test.edit {
					if _, err := os.Stat(filepath.Join(home, location)); !os.IsNotExist(err) {
						t.Errorf("clean withdrawal remains at %s: %v", location, err)
					}
					continue
				}
				data, err := os.ReadFile(filepath.Join(home, location, "SKILL.md"))
				if err != nil || string(data) != "late save" {
					t.Errorf("saved package = %q, %v", data, err)
				}
			}
			if test.edit == "" && len(result.Warnings) != 0 {
				t.Fatalf("unexpected recovery advice: %v", result.Warnings)
			}
			if test.edit == "" && !test.failRestore {
				if !strings.Contains(err.Error(), "cannot commit skill ownership receipt") || len(result.Skills) != 0 {
					t.Fatalf("clean rollback = %#v, %v", result, err)
				}
				return
			}
			if test.edit != "" && (len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], withdrawn[test.edit])) {
				t.Fatalf("missing recovery advice: %v", result.Warnings)
			}
			if result.Status != "partial" || len(result.Skills) != 2 {
				t.Fatalf("rollback = %#v, %v", result, err)
			}
			skill := result.Skills[0]
			wantStatus := "unchanged"
			if test.failRestore {
				wantStatus = "backed-up"
			}
			if skill.SHA256 != old || skill.Status != wantStatus || (skill.Backup != "") != test.failRestore || result.Skills[1].Status != "absent" {
				t.Fatalf("package state = %#v", result.Skills)
			}
		})
	}
}

func TestInstallRollbackRestoresBothBackupsWhenWithdrawalDisappears(t *testing.T) {
	home := t.TempDir()
	editInstalledPackages(t, home)
	const base = ".codex/skills"
	if err := os.Remove(filepath.Join(home, receiptPath(base))); err != nil {
		t.Fatal(err)
	}
	in := Installer{Home: func() (string, error) { return home, nil }}
	in.commitReceipt = func(*os.Root, string, string) error { return errors.New("receipt unavailable") }
	var withdrawn string
	in.rename = func(root *os.Root, from, to string) error {
		if err := root.Rename(from, to); err != nil {
			return err
		}
		if from == base+"/tadx-pulse" && strings.HasPrefix(to, ".codex/.tadx-skill-staging/") {
			withdrawn = to
			return root.Rename(to, "moved")
		}
		// Reuse the missing path after inspection. Cleanup no longer owns it,
		// even when the contents match the bundle.
		if to == base+"/tadx-pulse" && strings.Contains(from, ".tadx-skill-backups") {
			return root.Rename("moved", withdrawn)
		}
		return nil
	}
	result, err := in.Install(t.Context(), "codex", false, false)
	if err == nil || !strings.Contains(err.Error(), "cannot commit skill ownership receipt") || len(result.Warnings) != 0 || len(result.Skills) != 0 {
		t.Errorf("rollback = %#v, %v", result, err)
	}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		data, err := os.ReadFile(filepath.Join(home, base, name, "SKILL.md"))
		if err != nil || string(data) != "edited "+name {
			t.Errorf("%s backup was not restored: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, withdrawn, "SKILL.md")); err != nil {
		t.Errorf("reused withdrawal path missing: %v", err)
	}
}

func TestInstallRollbackOmitsRecoveryPathWhenEditedWithdrawalDisappears(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	const destination = ".codex/skills/tadx"
	in.commitReceipt = func(root *os.Root, _, _ string) error {
		if err := root.WriteFile(destination+"/SKILL.md", []byte("saved"), 0o600); err != nil {
			t.Fatal(err)
		}
		return errors.New("receipt unavailable")
	}
	in.rename = func(root *os.Root, from, to string) error {
		if to == destination && strings.Contains(from, ".tadx-skill-staging") {
			if err := root.Rename(from, "moved"); err != nil {
				t.Fatal(err)
			}
		}
		return root.Rename(from, to)
	}
	result, err := in.Install(t.Context(), "codex", false, false)
	if err == nil || result.Status != "partial" || len(result.Warnings) != 0 || len(result.Skills) != 2 || result.Skills[0].Status != "absent" {
		t.Fatalf("rollback = %#v, %v", result, err)
	}
	if data, err := os.ReadFile(filepath.Join(home, "moved", "SKILL.md")); err != nil || string(data) != "saved" {
		t.Fatalf("moved edit = %q, %v", data, err)
	}
}
