package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"

	"github.com/ahillspace/tadx/internal/agenttarget"
)

// installAuto refreshes only supported agent homes already present, or installs
// portable Guidance when no client can be detected. It never writes client config.
func (in Installer) installAuto(ctx context.Context, root *os.Root, preview bool) (Result, error) {
	result := Result{Status: "unchanged"}
	for _, target := range agenttarget.SupportedTargets() {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		base, _ := agenttarget.TargetPath(target)
		config := path.Dir(base)
		if target == "pi" {
			config = ".pi"
		}
		_, err := root.Lstat(config)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			// A protected or redirected Documents folder can be unreadable even
			// when Studio is absent. Keep other agent installs available.
			if target == "tableau-studio" && (errors.Is(err, fs.ErrPermission) || checkParents(root, path.Dir(config)) != nil) {
				result.Warnings = append(result.Warnings, "Tableau Studio detection skipped because its default repository could not be inspected inside the user home.")
				continue
			}
			return Result{}, packageFilesystemError("inspect agent configuration", target, err)
		}
		// Reject links even when they point back inside home. Never silently change
		// the detection set in response to an unsafe existing target.
		if err := checkParents(root, config); err != nil {
			return Result{}, fmt.Errorf("%s: %w", target, err)
		}
		result.Targets = append(result.Targets, target)
	}
	if len(result.Targets) == 0 {
		result.Targets = []string{"generic"}
		result.Warnings = append(result.Warnings, "No supported agent configuration detected; portable Guidance uses .agents/skills. Select --target explicitly if your agent does not discover that directory.")
	}
	var failures []error
	for _, target := range result.Targets {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		// Auto detects .agents as generic, so only explicit Codex installs
		// migrate legacy packages from that directory.
		base, _ := agenttarget.TargetPath(target)
		installed, err := in.installTarget(ctx, root, base, preview, false)
		for _, skill := range installed.Skills {
			skill.Target = target
			result.Skills = append(result.Skills, skill)
		}
		result.Warnings = append(result.Warnings, installed.Warnings...)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", target, err))
		} else if installed.Status == "installed" {
			result.Status = "installed"
		}
	}
	if len(failures) > 0 {
		result.Status = "partial"
		return result, errors.Join(failures...)
	}
	if preview {
		result.Status = "preview"
	}
	return result, nil
}
