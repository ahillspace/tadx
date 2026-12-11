package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/releasenotice"
	"github.com/ahillspace/tadx/internal/version"
)

func TestRunWithReleaseNoticePreservesOutputAndStatus(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		notice bool
	}{
		{"success", 0, true},
		{"failure", 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			cache := t.TempDir()
			options := releasenotice.Options{
				Current:  "1.0.0",
				Env:      func(string) string { return "" },
				CacheDir: func() (string, error) { return cache, nil },
				Latest: func(context.Context) (version.Release, error) {
					return version.Release{Version: "1.1.0", URL: "https://github.com/ahillspace/tadx/releases/tag/v1.1.0"}, nil
				},
			}
			options.Args = []string{"capability", "list"}
			check := releasenotice.Start(t.Context(), options)
			<-check.Done()
			check.Finish(false)
			got := runWithReleaseNotice(t.Context(), []string{"capability", "list"}, &stderr, options, func() int {
				_, _ = stdout.WriteString("command result\n")
				return test.status
			})
			if got != test.status || stdout.String() != "command result\n" ||
				strings.Contains(stderr.String(), "1.1.0") != test.notice {
				t.Fatalf("status=%d stdout=%q stderr=%q", got, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRunWithReleaseNoticeDoesNotDelayFastCommand(t *testing.T) {
	var stderr bytes.Buffer
	options := releasenotice.Options{
		Current:  "1.0.0",
		Env:      func(string) string { return "" },
		CacheDir: func() (string, error) { return t.TempDir(), nil },
		Latest: func(ctx context.Context) (version.Release, error) {
			<-ctx.Done()
			return version.Release{}, ctx.Err()
		},
	}
	start := time.Now()
	got := runWithReleaseNotice(t.Context(), []string{"capability", "list"}, &stderr, options, func() int { return 0 })
	if got != 0 || stderr.Len() != 0 || time.Since(start) > time.Second {
		t.Fatalf("status=%d stderr=%q elapsed=%s", got, stderr.String(), time.Since(start))
	}
}

type releaseTransport struct{ calls int }

func (r *releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	body := `{"tag_name":"v1.1.0","html_url":"https://github.com/ahillspace/tadx/releases/tag/v1.1.0"}`
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestVersionOnlyChecksReleasesOnRequest(t *testing.T) {
	t.Setenv("CI", "")
	previous := version.BuildVersion
	version.BuildVersion = "1.0.0"
	t.Cleanup(func() { version.BuildVersion = previous })
	for _, test := range []struct {
		args   []string
		optOut string
		calls  int
	}{
		{[]string{"version"}, "", 0},
		{[]string{"ver"}, "", 0},
		{[]string{"version", "--check"}, "", 1},
		{[]string{"ver", "--check"}, "", 1},
		{[]string{"version", "--check"}, "1", 1},
	} {
		t.Run(strings.Join(test.args, " ")+"/optOut="+test.optOut, func(t *testing.T) {
			t.Setenv("TADX_NO_UPDATE_NOTIFIER", test.optOut)
			var stdout, stderr bytes.Buffer
			transport := &releaseTransport{}
			options := releasenotice.Options{
				Current: version.Current(),
				CacheDir: func() (string, error) {
					t.Error("version started a passive release check")
					return "", nil
				},
			}
			exit := runWithReleaseNotice(t.Context(), test.args, &stderr, options, func() int {
				return app.Run(t.Context(), test.args, &stdout, app.Options{
					ConfigPath: filepath.Join(t.TempDir(), "config.yaml"),
					HTTPClient: &http.Client{Transport: transport},
					Stderr:     &stderr,
				})
			})
			if exit != 0 || transport.calls != test.calls || stderr.Len() != 0 ||
				strings.Contains(stdout.String(), "update-available") != (test.calls == 1) {
				t.Fatalf("exit=%d requests=%d stdout=%q stderr=%q", exit, transport.calls, stdout.String(), stderr.String())
			}
		})
	}
}
