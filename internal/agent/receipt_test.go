package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func seedOldInstalledSkill(t *testing.T, home, target string) string {
	t.Helper()
	directory := filepath.Join(home, "."+target, "skills", "tadx")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("untouched previous bundled release"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	digest, err := fingerprint(root, "."+target+"/skills/tadx")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"version": 1, "packages": map[string]string{"tadx": digest}})
	if err := os.WriteFile(filepath.Join(home, "."+target, ".tadx-skill-receipt.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestIdenticalInstallSeedsReceiptOutsideSkillDiscovery(t *testing.T) {
	home := t.TempDir()
	installer := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := installer.Install(context.Background(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	location := filepath.Join(home, ".codex", ".tadx-skill-receipt.json")
	if err := os.Remove(location); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.Install(context.Background(), "codex", true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(location); !os.IsNotExist(err) {
		t.Fatal("preview wrote a receipt")
	}
	result, err := installer.Install(context.Background(), "codex", false, false)
	if err != nil || result.Status != "unchanged" {
		t.Fatalf("identical install: %#v %v", result, err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	receipt, err := readReceipt(root, ".codex/skills")
	if err != nil || len(receipt.Packages) != 2 {
		t.Fatalf("receipt: %#v %v", receipt, err)
	}
	installer.commitReceipt = func(*os.Root, string, string) error {
		t.Fatal("identical refresh tried to commit a current receipt")
		return nil
	}
	if result, err := installer.Install(t.Context(), "codex", false, false); err != nil || result.Status != "unchanged" {
		t.Fatalf("repeat install: %#v %v", result, err)
	}
	for name, digest := range receipt.Packages {
		installed, err := fingerprint(root, ".codex/skills/"+name)
		if err != nil || installed != digest {
			t.Fatalf("receipt does not match %s", name)
		}
	}
	entries, err := os.ReadDir(filepath.Join(home, ".codex", "skills"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("receipt leaked into skill discovery: %v %v", entries, err)
	}
}

func TestReceiptCommitFailureRollsBackInstallAndUninstall(t *testing.T) {
	for _, operation := range []string{"install", "uninstall", "force-edited"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			seedOldInstalledSkill(t, home, "codex")
			if operation == "force-edited" {
				if err := os.WriteFile(filepath.Join(home, ".codex", "skills", "tadx", "notes.txt"), []byte("keep local change"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(home)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			before, err := fingerprint(root, ".codex/skills/tadx")
			if err != nil {
				t.Fatal(err)
			}
			receiptBefore, err := root.ReadFile(".codex/.tadx-skill-receipt.json")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			installer := Installer{Home: func() (string, error) { return home, nil }, commitReceipt: func(root *os.Root, from, to string) error {
				calls++
				if _, err := root.Stat(".codex/skills/.tadx-install.lock"); err != nil {
					t.Error("receipt commit occurred without package lock")
				}
				return errors.New("injected atomic receipt failure")
			}}
			if operation == "uninstall" {
				_, err = installer.Uninstall(context.Background(), "codex", false, false)
			} else {
				_, err = installer.Install(context.Background(), "codex", false, operation == "force-edited")
			}
			if err == nil || calls != 1 {
				t.Fatalf("failure seam calls=%d err=%v", calls, err)
			}
			after, err := fingerprint(root, ".codex/skills/tadx")
			if err != nil || before != after {
				t.Fatalf("package not restored: %s %s %v", before, after, err)
			}
			if _, err := root.Stat(".codex/skills/tadx-pulse"); !os.IsNotExist(err) {
				t.Fatalf("new package survived failed transaction: %v", err)
			}
			receiptAfter, err := root.ReadFile(".codex/.tadx-skill-receipt.json")
			if err != nil || !bytes.Equal(receiptBefore, receiptAfter) {
				t.Fatal("failed transaction changed ownership receipt")
			}
			entries, err := os.ReadDir(filepath.Join(home, ".codex", "skills"))
			if err != nil || len(entries) != 1 || entries[0].Name() != "tadx" {
				t.Fatalf("transaction left discovery debris: %v %v", entries, err)
			}
		})
	}
}

func TestInstallUpgradesUntouchedPreviousBundleWithoutForce(t *testing.T) {
	for _, target := range []string{"codex", "claude", "cursor"} {
		t.Run(target, func(t *testing.T) {
			home := t.TempDir()
			seedOldInstalledSkill(t, home, target)
			installer := Installer{Home: func() (string, error) { return home, nil }}
			if _, err := installer.Install(context.Background(), target, false, false); err != nil {
				t.Fatalf("untouched upgrade requires force: %v", err)
			}
			if _, err := installer.Uninstall(context.Background(), target, false, false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUninstallRecognizesUntouchedPreviousBundleReceipt(t *testing.T) {
	home := t.TempDir()
	seedOldInstalledSkill(t, home, "codex")
	installer := Installer{Home: func() (string, error) { return home, nil }}
	if _, err := installer.Uninstall(context.Background(), "codex", false, false); err != nil {
		t.Fatalf("untouched old uninstall requires force: %v", err)
	}
}

func TestLocallyEditedOwnedPackageRefreshesWithoutForce(t *testing.T) {
	home := t.TempDir()
	seedOldInstalledSkill(t, home, "codex")
	if err := os.WriteFile(filepath.Join(home, ".codex", "skills", "tadx", "notes.txt"), []byte("local edits"), 0o600); err != nil {
		t.Fatal(err)
	}
	installer := Installer{Home: func() (string, error) { return home, nil }}
	result, err := installer.Install(context.Background(), "codex", false, false)
	if err != nil || result.Skills[0].Backup == "" {
		t.Fatalf("forced replacement omitted backup: %#v %v", result, err)
	}
}

func TestCodexRejectsDamagedPortableReceipt(t *testing.T) {
	for _, data := range []string{"null", "{}", `{"version":1}`, `{"version":1,"packages":null}`, `{"packages":{}}`} {
		for _, operation := range []string{"install", "uninstall"} {
			t.Run(operation+"/"+data, func(t *testing.T) {
				home := t.TempDir()
				in := Installer{Home: func() (string, error) { return home, nil }}
				if _, err := in.Install(t.Context(), "generic", false, false); err != nil {
					t.Fatal(err)
				}
				location := filepath.Join(home, ".agents", ".tadx-skill-receipt.json")
				if err := os.WriteFile(location, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				if result, err := runOperation(in, operation, false, false); err == nil {
					t.Errorf("accepted damaged receipt: %#v", result)
				}
				for _, name := range []string{"tadx", "tadx-pulse"} {
					if _, err := os.Stat(filepath.Join(home, ".agents", "skills", name, "SKILL.md")); err != nil {
						t.Errorf("portable %s removed: %v", name, err)
					}
				}
			})
		}
	}
}

func TestEmptyPortableReceiptAllowsLegacyRemoval(t *testing.T) {
	home := t.TempDir()
	in := Installer{Home: func() (string, error) { return home, nil }}
	writeTestBundle(t, home, legacyCodexBase, "tadx")
	location := filepath.Join(home, ".agents", ".tadx-skill-receipt.json")
	if err := os.WriteFile(location, []byte(`{"version":1,"packages":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Uninstall(t.Context(), "codex", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "tadx")); !os.IsNotExist(err) {
		t.Fatalf("legacy package removal: %v", err)
	}
}

func TestRemovalPreservesEditsDuringReceiptCommit(t *testing.T) {
	for _, operation := range []string{"uninstall", "install"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			in := Installer{Home: func() (string, error) { return home, nil }}
			base := legacyCodexBase
			if operation == "uninstall" {
				if _, err := runOperation(in, "install", false, false); err != nil {
					t.Fatal(err)
				}
				base = ".codex/skills"
			} else {
				writeTestBundle(t, home, base, "tadx")
			}
			// Open the file after the move so the test also works on systems
			// that prevent renaming a directory with open files.
			var staged string
			in.rename = func(root *os.Root, from, to string) error {
				if from == base+"/tadx" {
					staged = to
				}
				return root.Rename(from, to)
			}
			const edit = "saved during receipt commit"
			in.commitReceipt = func(root *os.Root, from, to string) error {
				file, err := root.OpenFile(staged+"/SKILL.md", os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.WriteString(edit); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				return root.Rename(from, to)
			}
			result, err := runOperation(in, operation, false, false)
			if err != nil || len(result.Warnings) != 1 {
				t.Fatalf("removal result = %#v, %v", result, err)
			}
			for _, skill := range result.Skills {
				if skill.Path != base+"/tadx" {
					continue
				}
				if skill.Status != "backed-up" || skill.Backup == "" {
					t.Fatalf("missing recovery path: %#v", skill)
				}
				data, err := os.ReadFile(filepath.Join(home, skill.Backup, "SKILL.md"))
				if err != nil || !bytes.HasSuffix(data, []byte(edit)) {
					t.Fatalf("edit missing from backup %s: %v", skill.Backup, err)
				}
				return
			}
			t.Fatalf("missing package in %#v", result)
		})
	}
}
