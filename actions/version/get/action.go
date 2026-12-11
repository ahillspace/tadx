// Package get implements version.get.
package get

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/errs"
	"golang.org/x/mod/semver"
)

type Input struct{ Check bool }
type Release struct {
	Version     string
	URL         string
	PublishedAt time.Time
}
type Output struct {
	Status          string   `json:"status"`
	Version         string   `json:"version"`
	LatestVersion   string   `json:"latest_version,omitempty"`
	UpdateAvailable bool     `json:"update_available,omitempty"`
	ReleaseURL      string   `json:"release_url,omitempty"`
	PublishedAt     string   `json:"published_at,omitempty"`
	Help            []string `json:"help,omitempty"`
}

func (o Output) CompactOutput() any { return o }
func (o Output) FullOutput() any    { return o }

type ReleaseChecker interface {
	Latest(context.Context) (Release, error)
}
type Action struct {
	current string
	checker ReleaseChecker
}

func New(current string, checker ReleaseChecker) *Action {
	return &Action{current: current, checker: checker}
}
func (a *Action) Execute(ctx context.Context, in Input) (Output, error) {
	current := a.current
	out := Output{Status: "installed", Version: current, Help: []string{"tadx version --check"}}
	if !in.Check {
		return out, nil
	}
	out.Status, out.Help = "check_unavailable", nil
	release, err := a.checker.Latest(ctx)
	if err != nil {
		return out, &errs.Error{ID: "version.get.check.failed", Kind: errs.KindOperation, Operation: "version.get", Summary: "Release check failed; installed version is retained in the result.", Cause: err, Retryable: errs.Bool(true), CorrectiveAction: "Retry the release check later if current release information is needed."}
	}
	out.LatestVersion = release.Version
	out.ReleaseURL = release.URL
	if !release.PublishedAt.IsZero() {
		out.PublishedAt = release.PublishedAt.UTC().Format(time.RFC3339)
	}
	out.UpdateAvailable = current != "dev" && compare(current, release.Version) < 0
	if out.UpdateAvailable {
		out.Status, out.Help = "update-available", []string{"tadx update"}
	} else {
		out.Status = "current"
	}
	return out, nil
}

func compare(left, right string) int {
	left = strings.TrimPrefix(left, "v")
	right = strings.TrimPrefix(right, "v")
	a, b := "v"+left, "v"+right
	if semver.IsValid(a) && semver.IsValid(b) {
		return semver.Compare(a, b)
	}
	// Custom builds can carry non-SemVer labels. Keep comparing their numeric prefixes.
	parse := func(value string) [3]int {
		var out [3]int
		parts := strings.SplitN(value, ".", 4)
		for i := 0; i < len(parts) && i < 3; i++ {
			for _, r := range parts[i] {
				if r < '0' || r > '9' {
					break
				}
				out[i] = out[i]*10 + int(r-'0')
			}
		}
		return out
	}
	l, r := parse(left), parse(right)
	return slices.Compare(l[:], r[:])
}
