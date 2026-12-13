package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/lock"
)

func TestEnvironmentConcurrencyRoundTripThroughCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	run := func(wantSuccess bool, args ...string) string {
		t.Helper()
		var out strings.Builder
		code := app.Run(context.Background(), args, &out, app.Options{ConfigPath: path})
		if (code == 0) != wantSuccess {
			t.Fatalf("args=%v exit=%d output=%s", args, code, out.String())
		}
		return out.String()
	}
	check := func(want int) {
		t.Helper()
		cfg, err := config.Load(path)
		if err != nil || cfg.Environments["test"].CacheMaxConcurrency != want {
			t.Fatalf("config=%+v err=%v want concurrency=%d", cfg.Environments, err, want)
		}
	}
	run(true, "env", "add", "test", "--url", "https://tableau.example.test", "--site", "test-site", "--cache-max-concurrency", "8")
	check(8)
	if got := run(true, "env", "get", "test", "--full"); !strings.Contains(got, "cache_max_concurrency: 8") {
		t.Fatalf("missing configured concurrency: %s", got)
	}
	run(true, "env", "update", "test", "--cache-max-concurrency", "3")
	check(3)
	run(false, "env", "update", "test", "--cache-max-concurrency", "257")
	check(3)
	run(true, "env", "update", "test", "--clear-cache-max-concurrency")
	check(0)
}

func TestEnvironmentUpdateUsesOrderedStoreChangesInBothProjections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(path, config.Config{Version: config.CurrentVersion, Environments: map[string]config.Environment{
		"test": {URL: "https://tableau.example.test", Auth: config.Auth{Type: config.AuthTypePAT}},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, full := range []bool{false, true} {
		args := []string{"env", "update", "test", "--site", "next", "--cache-max-concurrency", "8", "--preview", "--json"}
		if full {
			args = append(args, "--full")
		}
		var out strings.Builder
		if code := app.Run(t.Context(), args, &out, app.Options{ConfigPath: path}); code != 0 {
			t.Fatalf("full=%v exit=%d output=%s", full, code, out.String())
		}
		var result struct {
			ChangedFields []string       `json:"changed_fields"`
			Environment   map[string]any `json:"environment"`
		}
		if err := json.Unmarshal([]byte(out.String()), &result); err != nil {
			t.Fatal(err)
		}
		want := []string{"site_content_url", "cache_max_concurrency"}
		if !reflect.DeepEqual(result.ChangedFields, want) || result.Environment["cache_max_concurrency"] != float64(8) {
			t.Fatalf("full=%v result = %#v", full, result)
		}
	}
}

func TestEnvironmentAddCanceledWhileWaitingForConfigurationLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	holder, err := lock.Acquire(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var out strings.Builder
		done := make(chan int, 1)
		go func() {
			done <- app.Run(ctx, []string{"env", "add", "dev", "--url", "https://tableau.example.test"}, &out, app.Options{ConfigPath: path})
		}()
		synctest.Wait()
		cancel()
		if err := holder.Release(); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code == 0 {
			t.Errorf("canceled add succeeded: %s", out.String())
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("canceled add should leave configuration absent, stat error = %v", err)
		}
	})
}
