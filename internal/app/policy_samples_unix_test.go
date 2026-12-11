//go:build unix

package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"syscall"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
)

func TestPolicySamplesWithoutDirectoryReadPermission(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("drop", 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod("drop", 0700); err != nil {
			t.Error(err)
		}
	})
	r := &runtimeDependencies{}
	out, err := r.WriteSamples(t.Context(), "drop/")
	want := []string{"drop/read-only.json", "drop/read-write-no-admin.json", "drop/superuser.json"}
	if err != nil || out.Status != "created" || !slices.Equal(out.Files, want) {
		t.Fatalf("output=%+v error=%v", out, err)
	}
	for _, path := range want {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPolicySamplesFollowsDirectoryTraversal(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dir := range []string{"actual/child", "shadow/out"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../actual/child", "shadow/link"); err != nil {
		t.Fatal(err)
	}
	r := &runtimeDependencies{}
	const directory = "shadow/link/../out"
	out, err := r.WriteSamples(t.Context(), directory)
	if err != nil || out.Status != "created" || len(out.Files) != 3 {
		t.Fatalf("output=%+v error=%v", out, err)
	}
	for i, name := range []string{"read-only.json", "read-write-no-admin.json", "superuser.json"} {
		want, err := os.Stat("actual/out/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Stat(out.Files[i])
		if err != nil || !os.SameFile(got, want) {
			t.Fatalf("reported path %q does not address %s: %v", out.Files[i], name, err)
		}
		if i < 2 {
			if err := os.Remove(out.Files[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	// An existing final target must prevent even the first creation.
	out, err = r.WriteSamples(t.Context(), directory)
	if err == nil || out.Status != "not_created" || len(out.Files) != 0 {
		t.Fatalf("rerun output=%+v error=%v", out, err)
	}
	for dir, count := range map[string]int{"shadow/out": 0, "actual/out": 1} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != count {
			t.Fatalf("%s entries=%v error=%v", dir, entries, err)
		}
	}
}

type limitSampleWrites struct {
	context.Context
	t         *testing.T
	remaining int
}

// WriteSamples checks cancellation immediately before each candidate.
func (c *limitSampleWrites) Err() error {
	if c.remaining == 0 {
		var original syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			c.t.Fatal(err)
		}
		c.t.Cleanup(func() {
			if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
				c.t.Error(err)
			}
		})
		limited := original
		limited.Cur = 128
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
			c.t.Fatal(err)
		}
	}
	c.remaining--
	return c.Context.Err()
}

func TestPolicySamplesReportsIncompleteWrite(t *testing.T) {
	// Confine the file size limit and signal handling to a child process.
	if os.Getenv("TADX_TEST_LIMIT_SAMPLE_WRITES") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPolicySamplesReportsIncompleteWrite$")
		cmd.Env = append(os.Environ(), "TADX_TEST_LIMIT_SAMPLE_WRITES=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return
	}
	t.Chdir(t.TempDir())
	signal.Ignore(syscall.SIGXFSZ)
	r := &runtimeDependencies{}
	for _, test := range []struct {
		dir       string
		completed []string
		failed    string
	}{
		{"first", nil, "first/read-only.json"},
		{"later", []string{"later/read-only.json"}, "later/read-write-no-admin.json"},
	} {
		t.Run(test.dir, func(t *testing.T) {
			ctx := &limitSampleWrites{t.Context(), t, len(test.completed)}
			out, err := r.WriteSamples(ctx, test.dir)
			failure, ok := errors.AsType[*errs.Error](err)
			if !ok || out.Status != "partial" || failure.Resource != test.failed || !slices.Equal(out.Files, test.completed) || !slices.Equal(failure.Completed, test.completed) {
				t.Fatalf("output=%+v failure=%+v", out, failure)
			}
			if info, err := os.Stat(test.failed); err != nil || info.Size() != 128 {
				t.Fatalf("incomplete file=%v error=%v", info, err)
			}
			if retry, err := r.WriteSamples(t.Context(), test.dir); err == nil || retry.Status != "not_created" {
				t.Fatalf("rerun output=%+v error=%v", retry, err)
			}
		})
	}
}
