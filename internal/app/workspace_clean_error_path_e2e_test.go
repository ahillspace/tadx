package app_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestWorkspaceCleanLockFailureDoesNotRenderAbsoluteWorkspacePaths(t *testing.T) {
	directory := t.TempDir()
	root := filepath.Join(directory, "private workspace")
	options := app.Options{ConfigPath: filepath.Join(directory, "config.yaml")}
	var created bytes.Buffer
	if code := app.Run(t.Context(), []string{"workspace", "create", "example", "--path", root}, &created, options); code != 0 {
		t.Fatalf("create: %s", created.String())
	}
	blocked := filepath.Join(root, ".tadx", "tmp.lock")
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, class := range []string{"temporary", "all"} {
		for _, format := range []string{"toon", "json"} {
			t.Run(class+"/"+format, func(t *testing.T) {
				args := []string{"workspace", "clean", "--workspace", "example", "--class", class}
				if format == "json" {
					args = append(args, "--json")
				}
				var output bytes.Buffer
				if code := app.Run(t.Context(), args, &output, options); code != 1 {
					t.Fatalf("exit=%d, output=%s", code, output.String())
				}
				for _, private := range []string{root, filepath.ToSlash(root), strings.Trim(strconv.Quote(root), `"`)} {
					if strings.Contains(output.String(), private) {
						t.Fatalf("rendered absolute workspace path %q: %s", private, output.String())
					}
				}
				if !strings.Contains(output.String(), "workspace.clean.failed") || !strings.Contains(output.String(), ".tadx/tmp.lock") {
					t.Fatalf("lost the cleanup error or relative lock path: %s", output.String())
				}
				for _, preserved := range []string{blocked, filepath.Join(root, "tadx.yaml")} {
					if _, err := os.Stat(preserved); err != nil {
						t.Fatalf("failed cleanup changed %q: %v", preserved, err)
					}
				}
			})
		}
	}
}

func TestWorkspaceCleanReportsOnlyCompletedRemovals(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX directory permissions enforced for a non-root user")
	}
	directory := t.TempDir()
	root := filepath.Join(directory, "work")
	options := app.Options{ConfigPath: filepath.Join(directory, "config.yaml")}
	runGroupOneCLI(t, options, "workspace", "create", "example", "--path", root)
	control := filepath.Join(root, ".tadx")
	for _, name := range []string{"tmp", "staging", "cache"} {
		if err := os.MkdirAll(filepath.Join(control, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tmp", "cache"} {
		if err := os.WriteFile(filepath.Join(control, name, "file"), []byte("ab"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(control, "cache")
	if err := os.Chmod(cache, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cache, 0o700) })

	for _, class := range []string{"all", "cache"} {
		args := []string{"workspace", "clean", "--workspace", "example", "--class", class, "--json"}
		var output bytes.Buffer
		if code := app.Run(t.Context(), args, &output, options); code != 1 {
			t.Fatalf("exit=%d, output=%s", code, output.String())
		}
		var response struct {
			Error  errs.Payload
			Output *workspaceaction.CleanResult
		}
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		failure, receipt := response.Error, response.Output
		if failure.ID != "workspace.clean.failed" || !strings.Contains(failure.UpstreamCause, ".tadx/cache") || strings.Contains(output.String(), root) {
			t.Fatalf("missing or unsafe cleanup error: %s", output.String())
		}
		if class == "cache" {
			if receipt != nil || failure.Outcome == errs.OutcomeConfirmed || len(failure.Completed) != 0 {
				t.Fatalf("claimed removal on first failure: %s", output.String())
			}
			continue
		}
		want := []string{".tadx/staging", ".tadx/tmp"}
		if receipt == nil || receipt.Status != "partial" || receipt.EntriesRemoved != 3 || receipt.BytesRemoved != 2 || !slices.Equal(receipt.Removed, want) ||
			failure.Outcome != errs.OutcomeConfirmed || !slices.Equal(failure.Completed, want) || !strings.Contains(failure.CorrectiveAction, "--preview") {
			t.Fatalf("incorrect partial cleanup: %s", output.String())
		}
	}
	if data, err := os.ReadFile(filepath.Join(cache, "file")); err != nil || string(data) != "ab" {
		t.Fatalf("cache file = %q, error = %v", data, err)
	}
}
