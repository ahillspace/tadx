package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	pulsemetric "github.com/ahillspace/tadx/actions/pulse/metric"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/readsource"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
)

func TestPulseCacheListsKeepSnapshotAndFreshnessAcrossPages(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 500, time.UTC)
	old := now.Add(-24 * time.Hour)
	for _, kind := range []string{pulseDefinitionKind, pulseMetricKind} {
		for _, stamps := range []struct {
			name        string
			first, last time.Time
		}{
			{"stale-first", old, now},
			{"newest-first", now, old},
		} {
			t.Run(kind+"/"+stamps.name, func(t *testing.T) {
				testPulseCacheList(t, kind, now, stamps.first, stamps.last)
			})
		}
	}
}

func testPulseCacheList(t *testing.T, kind string, now, first, last time.Time) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`version: 1
default_environment: production
environments:
  production:
    url: https://tableau.invalid
    site_content_url: marketing
    auth:
      type: pat
      pat_name_env: MISSING_PULSE_PAT_NAME
      pat_secret_env: MISSING_PULSE_PAT_SECRET
`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := targetCacheFixture(t, path, func() time.Time { return now })
	entry := func(i int, stamp time.Time) cache.ResourceEntry {
		id := fmt.Sprintf("row-%03d", i)
		if kind == pulseDefinitionKind {
			return pulseCacheEntry(t, stamp, kind, id, id, "", "", tableaupulse.Definition{LUID: id, Name: id, DatasourceLUID: "ds"})
		}
		return pulseCacheEntry(t, stamp, kind, id, id, "def", "", tableaupulse.Metric{LUID: id, Name: id, DefinitionLUID: "def"})
	}
	rows := make([]cache.ResourceEntry, 101)
	for i := range 100 {
		rows[i] = entry(i+1, first)
	}
	rows[100] = entry(101, last)
	if err := store.UpsertResources(ctx, rows); err != nil {
		t.Fatal(err)
	}

	// Publish a new first row as the reader checks the first page's
	// freshness, after SQLite has established the snapshot.
	insert := false
	runtime, err := newRuntime(Options{ConfigPath: path, Now: func() time.Time {
		if insert {
			insert = false
			if err := store.UpsertResources(ctx, []cache.ResourceEntry{entry(0, now)}); err != nil {
				t.Fatal(err)
			}
		}
		return now
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	commands := newPulseCommands(runtime)
	insert = true
	for _, firstID := range []int{1, 0} {
		want := 102 - firstID
		var source *readsource.Metadata
		var ids []string
		if kind == pulseDefinitionKind {
			out, err := commands.ListPulseDefinitions(ctx, pulsedefinition.ListInput{Cache: true, All: true})
			if err != nil {
				t.Fatal(err)
			}
			source = out.Source
			for _, d := range out.Definitions {
				ids = append(ids, d.LUID)
			}
		} else {
			out, err := commands.ListPulseMetrics(ctx, pulsemetric.ListInput{Cache: true, All: true, DefinitionLUID: "def"})
			if err != nil {
				t.Fatal(err)
			}
			source = out.Source
			for _, m := range out.Metrics {
				ids = append(ids, m.LUID)
			}
		}
		if len(ids) != want {
			t.Fatalf("got %d rows, want %d", len(ids), want)
		}
		for i, id := range ids {
			if expected := fmt.Sprintf("row-%03d", i+firstID); id != expected {
				t.Fatalf("row %d = %q, want %q", i, id, expected)
			}
		}
		if source == nil || !source.Stale || source.ObservedAt != now.Format(time.RFC3339Nano) || source.Coverage != readsource.CoveragePartial {
			t.Fatalf("%d rows, source = %+v", want, source)
		}
	}
}
