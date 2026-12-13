package app_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/readsource"
)

func TestContentCacheListFreshness(t *testing.T) {
	server, requests := cacheRecoveryServer(t, "project")
	defer server.Close()
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	recent, old := now.Add(-time.Hour), now.Add(-48*time.Hour)
	for _, kind := range []string{"project", "workbook", "datasource", "flow"} {
		t.Run(kind, func(t *testing.T) {
			options := diagnosticOptions(t, server)
			options.Now = func() time.Time { return now }
			store := targetCacheFixture(t, options.ConfigPath, options.Now)
			entries := make([]cache.ResourceEntry, 1002)
			for i := range entries {
				id := fmt.Sprintf("item-%04d", i)
				entries[i] = cache.ResourceEntry{Environment: "test", Kind: kind, LUID: id, Name: id, Coverage: "summary", ObservedAt: recent}
			}
			check := func(flag []string, returned int, stale bool, observed time.Time) {
				t.Helper()
				args := []string{"content", kind, "list", "--environment", "test", "--cache", "--json"}
				out := runGroupOneCLI(t, options, append(args, flag...)...)
				var got struct {
					Source readsource.Metadata
					Page   struct{ Returned int }
				}
				if err := json.Unmarshal([]byte(out), &got); err != nil {
					t.Fatal(err)
				}
				if got.Page.Returned != returned || got.Source.Stale != stale || got.Source.ObservedAt != observed.Format(time.RFC3339) {
					t.Errorf("%v returned %d, source %+v, want %d stale=%t observed=%s", flag, got.Page.Returned, got.Source, returned, stale, observed)
				}
			}
			entries[0].ObservedAt = old
			entries[1001].ObservedAt = now
			if err := store.UpsertResources(t.Context(), entries); err != nil {
				t.Fatal(err)
			}
			check([]string{"--limit", "1001"}, 1001, true, recent)
			// The next window needs an older last row, so seed a separate cache.
			options.ConfigPath = diagnosticOptions(t, server).ConfigPath
			store = targetCacheFixture(t, options.ConfigPath, options.Now)
			entries[0].ObservedAt = now
			entries[1001].ObservedAt = old
			if err := store.UpsertResources(t.Context(), entries); err != nil {
				t.Fatal(err)
			}
			check([]string{"--limit", "1001"}, 1001, false, now)
			if _, err := store.ReplaceResourceScope(t.Context(), cache.ResourceScopeReplacement{Environment: "test", Kind: kind, Source: "test", GeneratedAt: now, Entries: entries}); err != nil {
				t.Fatal(err)
			}
			check([]string{"--all"}, 1002, false, now)
		})
	}
	if requests.Load() != 0 {
		t.Fatal("cache list contacted Tableau")
	}
}
