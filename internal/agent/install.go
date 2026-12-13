// Package agent installs embedded agent skills into bounded global directories.
package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ahillspace/tadx/internal/agenttarget"
	"github.com/ahillspace/tadx/internal/fsreplace"
	"github.com/ahillspace/tadx/internal/value"
)

//go:embed skills
var bundles embed.FS

// Skill describes one package without exposing machine-specific paths.
type Skill = value.AgentGuidanceSkill

// Result describes both packages and any recoverable backups.
type Result = value.AgentGuidanceResult

// Installer resolves the user home directory at runtime.
type Installer struct {
	Home func() (string, error)
	// removeAll permits deterministic testing of cleanup failures after commit.
	removeAll func(*os.Root, string) error
	// commitReceipt permits deterministic failure injection at the atomic commit.
	commitReceipt func(*os.Root, string, string) error
	// rename permits deterministic reproduction of filesystem sharing failures.
	rename func(*os.Root, string, string) error
}

type packagePlan struct {
	skill     Skill
	files     map[string][]byte
	before    string
	stage     string
	withdrawn string
	backup    string
	committed bool
	remove    bool
	hidden    bool
}

// Share current bundle fingerprints across both roots in a single operation.
type bundleDigests map[string]string

func (digests bundleDigests) removalStatus(name, before string, known bool) (string, error) {
	if before == "" {
		return "absent", nil
	}
	if known {
		return "remove", nil
	}
	if _, ok := digests[name]; !ok {
		files, err := readBundle(name)
		if err != nil {
			return "", err
		}
		digests[name] = bundleFingerprint(files)
	}
	if before == digests[name] {
		return "remove", nil
	}
	return "divergent", nil
}

// Uninstall removes bundled packages from one supported agent target.
// Edited TADX-owned packages move to recoverable backups without requiring force.
func (in Installer) Uninstall(ctx context.Context, target string, preview, force bool) (Result, error) {
	base, ok := agenttarget.TargetPath(target)
	if !ok {
		return Result{}, errors.New("unsupported agent target")
	}
	if in.Home == nil {
		return Result{}, errors.New("user home resolution is not configured")
	}
	home, err := in.Home()
	if err != nil || strings.TrimSpace(home) == "" || !filepath.IsAbs(home) {
		return Result{}, errors.New("cannot resolve an absolute user home directory")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return Result{}, errors.New("cannot open the user home directory")
	}
	defer root.Close()
	if err := checkParents(root, base); err != nil {
		return Result{}, err
	}
	receipt, err := readReceipt(root, base)
	if err != nil {
		return Result{}, err
	}
	var plans []*packagePlan
	digests := bundleDigests{}
	result := Result{Status: "unchanged"}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		destination := path.Join(base, name)
		before, err := fingerprint(root, destination)
		if err != nil {
			return Result{}, fmt.Errorf("cannot inspect %s: %s", name, err)
		}
		status, err := digests.removalStatus(name, before, before == receipt.Packages[name])
		if err != nil {
			return Result{}, err
		}
		plans = append(plans, &packagePlan{skill: Skill{Name: name, Status: status, Path: destination, SHA256: before}, before: before})
	}
	if target == "codex" {
		legacy, err := legacyPlans(ctx, root, digests)
		if err != nil {
			return Result{}, err
		}
		plans = append(plans, legacy...)
	}
	if preview {
		result.Status = "preview"
		for _, plan := range plans {
			if !plan.hidden {
				result.Skills = append(result.Skills, plan.skill)
			}
		}
		return result, nil
	}
	changed := false
	for _, plan := range plans {
		changed = changed || plan.before != ""
	}
	unlock, warnings, err := lockPackagesAndCleanStages(root, base, changed && target == "codex")
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	result.Warnings = warnings
	if !changed {
		for _, plan := range plans {
			if !plan.hidden {
				result.Skills = append(result.Skills, plan.skill)
			}
		}
		return result, nil
	}
	if err := legacyOwnershipUnchanged(root, plans); err != nil {
		return Result{}, err
	}
	if err := receiptUnchanged(root, base, receipt); err != nil {
		return Result{}, err
	}
	for _, plan := range plans {
		current, err := fingerprint(root, plan.skill.Path)
		if err != nil || current != plan.before {
			return Result{}, errors.New("installed skills changed during preparation; retry after reviewing them")
		}
	}
	rollback := func(cause error) (Result, error) {
		for index := len(plans) - 1; index >= 0; index-- {
			plan := plans[index]
			if plan.stage != "" {
				if err := in.renamePackage(root, plan.stage, plan.skill.Path); err != nil {
					return Result{Status: "partial", Skills: uninstallRollbackStates(root, plans), Warnings: result.Warnings}, errors.New("uninstall failed and rollback is incomplete; inspect target packages")
				}
				plan.stage = ""
			}
		}
		return Result{}, cause
	}
	for _, plan := range plans {
		if plan.before == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		stage, err := removalDestination(root, plan)
		if err != nil {
			return rollback(err)
		}
		if err := in.renamePackage(root, plan.skill.Path, stage); err != nil {
			return rollback(packageFilesystemError("stage the installed skill for removal", plan.skill.Name, err))
		}
		plan.stage = stage
		current, err := fingerprint(root, stage)
		if err != nil || current != plan.before {
			return rollback(errors.New("installed skill changed before removal; previous package restored"))
		}
	}
	if len(receipt.raw) > 0 {
		if err := in.writeReceipt(root, base, map[string]string{}); err != nil {
			return rollback(err)
		}
	}
	for _, plan := range plans {
		if plan.before == "" {
			if !plan.hidden {
				result.Skills = append(result.Skills, plan.skill)
			}
			continue
		}
		if plan.skill.Status == "divergent" {
			plan.skill.Status = "backed-up"
			plan.skill.Backup = plan.stage
			plan.stage = ""
			result.Warnings = append(result.Warnings, "Divergent "+plan.skill.Name+" package retained as a backup; use --full for its home-relative path")
		} else {
			in.cleanupRemoval(root, plan, plan.stage, &result)
			plan.stage = ""
		}
		result.Skills = append(result.Skills, plan.skill)
	}
	result.Status = "uninstalled"
	return result, nil
}

// Install stages complete packages before replacing destinations.
// Replacements retain the previous directory as a recoverable backup.
func (in Installer) Install(ctx context.Context, target string, preview, force bool) (Result, error) {
	base, ok := agenttarget.TargetPath(target)
	if target != "auto" && !ok {
		return Result{}, errors.New("unsupported agent target")
	}
	if in.Home == nil {
		return Result{}, errors.New("user home resolution is not configured")
	}
	home, err := in.Home()
	if err != nil || strings.TrimSpace(home) == "" || !filepath.IsAbs(home) {
		return Result{}, errors.New("cannot resolve an absolute user home directory")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return Result{}, errors.New("cannot open the user home directory")
	}
	defer root.Close()
	if target == "auto" {
		return in.installAuto(ctx, root, preview)
	}
	return in.installTarget(ctx, root, base, preview, target == "codex")
}

func (in Installer) installTarget(ctx context.Context, root *os.Root, base string, preview, migrateLegacy bool) (Result, error) {
	if err := checkParents(root, base); err != nil {
		return Result{}, err
	}
	receipt, err := readReceipt(root, base)
	if err != nil {
		return Result{}, err
	}
	var plans []*packagePlan
	digests := bundleDigests{}
	for _, name := range []string{"tadx", "tadx-pulse"} {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		files, err := readBundle(name)
		if err != nil {
			return Result{}, err
		}
		destination := path.Join(base, name)
		before, err := fingerprint(root, destination)
		if err != nil {
			failed := Skill{Name: name, Path: destination, Status: "failed"}
			return Result{Status: "failed", Skills: []Skill{failed}}, fmt.Errorf("cannot inspect %s: %s", name, err)
		}
		digest := bundleFingerprint(files)
		digests[name] = digest
		status := "install"
		if before == digest {
			status = "unchanged"
		} else if before != "" {
			status = "replace"
			if before == receipt.Packages[name] {
				status = "upgrade"
			}
		}
		plans = append(plans, &packagePlan{skill: Skill{Name: name, Status: status, Path: destination, SHA256: digest, Files: len(files)}, files: files, before: before})
	}
	if migrateLegacy {
		legacy, err := legacyPlans(ctx, root, digests)
		if err != nil {
			return Result{}, err
		}
		plans = append(plans, legacy...)
	}
	result := Result{Status: "unchanged"}
	if preview {
		result.Status = "preview"
		for _, plan := range plans {
			if !plan.hidden {
				result.Skills = append(result.Skills, plan.skill)
			}
		}
		return result, nil
	}
	changed := false
	for _, plan := range plans {
		changed = changed || (!plan.remove && plan.skill.Status != "unchanged") || (plan.remove && plan.before != "")
	}
	if err := root.MkdirAll(base, 0o755); err != nil {
		return Result{}, errors.New("cannot create the target skill directory")
	}
	if err := checkParents(root, base); err != nil {
		return Result{}, err
	}
	unlock, warnings, err := lockPackagesAndCleanStages(root, base, migrateLegacy)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	result.Warnings = warnings
	if err := legacyOwnershipUnchanged(root, plans); err != nil {
		return Result{}, err
	}
	if err := receiptUnchanged(root, base, receipt); err != nil {
		return Result{}, err
	}
	defer func() {
		for _, plan := range plans {
			if plan.stage != "" {
				_ = root.RemoveAll(plan.stage)
			}
		}
	}()
	for _, plan := range plans {
		if plan.skill.Status == "unchanged" || plan.remove {
			continue
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		plan.stage = path.Join(base, stagePrefix+rand.Text())
		if err := root.Mkdir(plan.stage, 0o700); err != nil {
			return Result{}, errors.New("cannot create a skill staging directory")
		}
		for name, data := range plan.files {
			location := path.Join(plan.stage, name)
			if err := root.MkdirAll(path.Dir(location), 0o755); err != nil {
				return Result{}, errors.New("cannot create a staged skill directory")
			}
			if err := root.WriteFile(location, data, 0o644); err != nil {
				return Result{}, errors.New("cannot write a staged skill file")
			}
		}
		if err := root.Chmod(plan.stage, 0o755); err != nil {
			return Result{}, errors.New("cannot set staged skill permissions")
		}
	}
	// Validate every destination before the first commit, including unchanged skills.
	for _, plan := range plans {
		current, err := fingerprint(root, plan.skill.Path)
		if err != nil || current != plan.before {
			return Result{}, errors.New("installed skills changed during preparation; retry after reviewing them")
		}
	}
	rollback := func(cause error) (Result, error) {
		incomplete := false
		for index := len(plans) - 1; index >= 0; index-- {
			plan := plans[index]
			if plan.committed {
				// Withdraw outside automatic stage cleanup until we know the
				// package still contains only the files we installed.
				withdrawn, err := removalDestination(root, plan)
				if err != nil || in.renamePackage(root, plan.skill.Path, withdrawn) != nil {
					incomplete = true
					break
				}
				current, err := fingerprint(root, withdrawn)
				// A missing withdrawal needs neither return nor later cleanup.
				if err == nil && current == plan.skill.SHA256 {
					plan.withdrawn = withdrawn
				} else if err != nil || current != "" {
					plan.skill.SHA256, plan.skill.Files = current, 0
					if err := in.renamePackage(root, withdrawn, plan.skill.Path); err != nil {
						plan.committed = false
						if _, err := root.Lstat(withdrawn); !errors.Is(err, fs.ErrNotExist) {
							result.Warnings = append(result.Warnings, "Inspect the retained "+plan.skill.Name+" package at "+withdrawn)
						}
					}
					incomplete = true
					break
				}
				plan.committed = false
			}
			if plan.backup != "" {
				if err := in.renamePackage(root, plan.backup, plan.skill.Path); err != nil {
					incomplete = true
					break
				}
				plan.backup = ""
			}
		}
		// Open files can still be saved while restoring this or another package.
		// Recheck each withdrawal just before disposal even if rollback stopped early.
		for _, plan := range plans {
			if plan.withdrawn == "" {
				continue
			}
			current, err := fingerprint(root, plan.withdrawn)
			if err == nil && current == "" {
				continue
			}
			if err == nil && current == plan.skill.SHA256 && root.RemoveAll(plan.withdrawn) == nil {
				continue
			}
			result.Warnings = append(result.Warnings, "Inspect the retained "+plan.skill.Name+" package at "+plan.withdrawn)
			incomplete = true
		}
		if incomplete {
			return Result{Status: "partial", Skills: rollbackStates(plans), Warnings: result.Warnings}, errors.New("installation failed and rollback is incomplete; inspect target packages and .tadx-skill-backups")
		}
		return Result{}, cause
	}
	for _, plan := range plans {
		if plan.skill.Status == "unchanged" {
			continue
		}
		if plan.remove {
			if plan.before == "" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return rollback(err)
			}
			backup, err := removalDestination(root, plan)
			if err != nil {
				return rollback(err)
			}
			if err := in.renamePackage(root, plan.skill.Path, backup); err != nil {
				return rollback(packageFilesystemError("stage legacy skill removal", plan.skill.Name, err))
			}
			plan.backup = backup
			current, err := fingerprint(root, backup)
			if err != nil || current != plan.before {
				return rollback(errors.New("legacy skill changed before removal; previous package restored"))
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		if plan.before != "" {
			backupBase := path.Join(path.Dir(base), ".tadx-skill-backups")
			if err := checkParents(root, backupBase); err != nil {
				return rollback(err)
			}
			if err := root.MkdirAll(backupBase, 0o700); err != nil {
				return rollback(errors.New("cannot create the skill backup directory"))
			}
			backup := path.Join(backupBase, plan.skill.Name+"-"+rand.Text())
			if err := in.renamePackage(root, plan.skill.Path, backup); err != nil {
				return rollback(packageFilesystemError("preserve the existing skill package", plan.skill.Name, err))
			}
			plan.backup = backup
			current, err := fingerprint(root, backup)
			if err != nil || current != plan.before {
				return rollback(errors.New("installed skill changed before replacement; previous package restored"))
			}
		}
		if err := in.renamePackage(root, plan.stage, plan.skill.Path); err != nil {
			return rollback(packageFilesystemError("commit the staged skill package", plan.skill.Name, err))
		}
		plan.stage = ""
		plan.committed = true
		plan.skill.Status = "installed"
		if plan.backup != "" {
			plan.skill.Status = "replaced"
			plan.skill.Backup = plan.backup
		}
	}
	if !maps.Equal(receipt.Packages, digests) {
		if err := in.writeReceipt(root, base, digests); err != nil {
			return rollback(err)
		}
	}
	if changed {
		result.Status = "installed"
	}
	for _, plan := range plans {
		if plan.remove && plan.before != "" {
			if plan.skill.Status == "divergent" {
				plan.skill.Status = "backed-up"
				plan.skill.Backup = plan.backup
				result.Warnings = append(result.Warnings, "Divergent legacy "+plan.skill.Name+" retained as a backup; use --full for its home-relative path")
			} else {
				in.cleanupRemoval(root, plan, plan.backup, &result)
			}
		}
		if !plan.hidden {
			result.Skills = append(result.Skills, plan.skill)
		}
	}
	return result, nil
}

func (in Installer) renamePackage(root *os.Root, from, to string) error {
	if in.rename != nil {
		return in.rename(root, from, to)
	}
	return fsreplace.RenameIn(root, from, to)
}

// rollbackStates reports where each visible package stands when a rollback
// stops early: its new version is live, its previous version survives only as
// a backup, or it matches what was there before the install began.
func rollbackStates(plans []*packagePlan) []Skill {
	var skills []Skill
	for _, plan := range plans {
		if plan.hidden {
			continue
		}
		skill := plan.skill
		switch {
		case plan.committed:
			// The commit already recorded installed or replaced and its backup.
		case plan.backup != "":
			skill.Status, skill.Backup, skill.SHA256, skill.Files = "backed-up", plan.backup, plan.before, 0
		case plan.before == "":
			skill.Status, skill.Backup, skill.SHA256, skill.Files = "absent", "", "", 0
		default:
			skill.Status, skill.Backup, skill.SHA256, skill.Files = "unchanged", "", plan.before, 0
		}
		skills = append(skills, skill)
	}
	return skills
}

// Report visible packages at their current locations after an incomplete rollback.
func uninstallRollbackStates(root *os.Root, plans []*packagePlan) []Skill {
	var skills []Skill
	for _, plan := range plans {
		if plan.hidden {
			continue
		}
		skill := plan.skill
		if plan.stage != "" {
			// Only confirmed absence rules out the recovery path. A failed
			// inspection leaves the path useful but the digest unknown.
			if digest, err := fingerprint(root, plan.stage); err != nil || digest != "" {
				skill.Status, skill.Backup, skill.SHA256 = "backed-up", plan.stage, digest
				skills = append(skills, skill)
				continue
			}
		}
		digest, err := fingerprint(root, skill.Path)
		skill.Status, skill.SHA256 = "unchanged", digest
		if err == nil && digest == "" {
			skill.Status = "absent"
		}
		skills = append(skills, skill)
	}
	return skills
}

// stagePrefix names install staging directories inside a skill directory.
const stagePrefix = ".tadx-stage-"

// removeAbandonedStages deletes staging directories left in a skill directory
// by an interrupted install. The caller holds the package lock, so no other
// installer owns them. Entries that are not plain directories, including links
// and Windows junctions, are left in place and reported.
func removeAbandonedStages(root *os.Root, base string) []string {
	directory, err := root.Open(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{"cannot inspect " + base + " for abandoned staging directories"}
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return []string{"cannot inspect " + base + " for abandoned staging directories"}
	}
	var warnings []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), stagePrefix) {
			continue
		}
		location := path.Join(base, entry.Name())
		if entry.Type() != fs.ModeDir {
			warnings = append(warnings, location+" is not a real directory and was left in place")
			continue
		}
		if err := root.RemoveAll(location); err != nil {
			warnings = append(warnings, "abandoned staging directory "+location+" could not be removed")
		}
	}
	return warnings
}

// Keep the operating-system cause, but not machine-specific absolute paths.
func packageFilesystemError(operation, name string, err error) error {
	var link *os.LinkError
	var file *os.PathError
	if errors.As(err, &link) {
		err = link.Err
	} else if errors.As(err, &file) {
		err = file.Err
	}
	return fmt.Errorf("cannot %s %s: %w; close programs holding the package open and check directory permissions before retrying", operation, name, err)
}

func checkParents(root *os.Root, base string) error {
	current := ""
	for _, component := range strings.Split(base, "/") {
		current = path.Join(current, component)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("target skill directory must contain only real directories inside the user home")
		}
	}
	return nil
}

func readBundle(name string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	prefix := "skills/" + name
	err := fs.WalkDir(bundles, prefix, func(location string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("cannot read bundled skill")
		}
		if entry.IsDir() {
			return nil
		}
		relative := strings.TrimPrefix(location, prefix+"/")
		if !fs.ValidPath(relative) || strings.Contains(relative, "\\") || strings.Contains(relative, ":") || !entry.Type().IsRegular() {
			return errors.New("bundled skill contains an unsafe path")
		}
		data, err := bundles.ReadFile(location)
		if err != nil {
			return errors.New("cannot read bundled skill file")
		}
		files[relative] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files["SKILL.md"]) == 0 {
		return nil, errors.New("bundled skill is missing SKILL.md")
	}
	return files, nil
}

func bundleFingerprint(files map[string][]byte) string {
	records := make([]string, 0, len(files))
	for name, data := range files {
		sum := sha256.Sum256(data)
		records = append(records, fingerprintRecord(name, sum[:]))
	}
	return fingerprintRecords(records)
}

func fingerprintRecord(name string, sum []byte) string {
	return fmt.Sprintf("%s\x00%x", name, sum)
}

func fingerprintRecords(records []string) string {
	// Sort the records independently of embedded or filesystem iteration order.
	sort.Strings(records)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(records, "\n"))))
}

func fingerprint(root *os.Root, directory string) (string, error) {
	info, err := root.Lstat(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("skill destination is not a readable real directory")
	}
	source := root.FS()
	var records []string
	buffer := make([]byte, 16<<10)
	digest := sha256.New()
	var total int64
	entries := 0
	err = fs.WalkDir(source, directory, func(location string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errors.New("cannot inspect an installed skill entry")
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("installed skills must not contain symbolic links")
		}
		entries++
		if entries > 2048 {
			return errors.New("installed skill exceeds inspection bounds")
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("installed skills must contain regular files")
		}
		total += info.Size()
		if total > 16<<20 {
			return errors.New("installed skill exceeds inspection bounds")
		}
		file, err := root.Open(location)
		if err != nil {
			return errors.New("cannot open an installed skill file")
		}
		digest.Reset()
		n, readErr := io.CopyBuffer(digest, io.LimitReader(file, info.Size()+1), buffer)
		closeErr := file.Close()
		if readErr != nil || closeErr != nil {
			return errors.New("cannot read an installed skill file")
		}
		if n != info.Size() {
			return errors.New("installed skill changed during inspection")
		}
		name := strings.TrimPrefix(location, directory+"/")
		records = append(records, fingerprintRecord(name, digest.Sum(buffer[:0])))
		return nil
	})
	if err != nil {
		return "", err
	}
	return fingerprintRecords(records), nil
}
