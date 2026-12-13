package cache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/cache"
)

func TestStatusInspectsExistingCatalogWithoutInitialization(t *testing.T) {
	root := t.TempDir()
	store := cache.NewTargetStore(root, "https://unused.example", "marketing", nil)
	path := filepath.Join(root, store.RelativePath())
	sel := cache.Selection{Environment: "production", Site: "marketing", SiteSelected: true}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Status(ctx, sel); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspection: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	query := cache.ResourceQuery{Environment: sel.Environment, Site: sel.Site, Kind: "project", Limit: 1}
	if _, err := store.ReadResources(t.Context(), query); err == nil {
		t.Fatal("resource read accepted an existing file with no schema")
	}
	if _, err := store.Status(t.Context(), sel); err == nil {
		t.Fatal("status accepted an existing file with no schema")
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("status changed empty file: %v, %v", info, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := store.Status(t.Context(), sel); err == nil {
		t.Fatal("status treated a dangling database symlink as a missing cache")
	}
}

func TestStatusSeesCommittedWAL(t *testing.T) {
	root := t.TempDir()
	store := cache.NewStore(root, nil)
	publishRecords(t, store, time.Now().UTC(), "A")
	db := openRaw(t, filepath.Join(root, store.RelativePath()))
	defer db.Close()
	if _, err := db.Exec(`UPDATE generations SET id='in-wal'`); err != nil {
		t.Fatal(err)
	}
	status, err := store.Status(t.Context(), cache.Selection{Environment: "production", Site: "marketing", SiteSelected: true})
	if err != nil || status.GenerationID != "in-wal" {
		t.Fatalf("generation = %q, err = %v", status.GenerationID, err)
	}
}

func TestFirstInventoryReadsLeaveCatalogAbsent(t *testing.T) {
	root := t.TempDir()
	store := cache.NewTargetStore(root, "https://unused.example", "marketing", nil)
	sel := cache.Selection{Environment: "production", Site: "marketing", SiteSelected: true}
	var reads sync.WaitGroup
	for _, kind := range []string{"project", "workbook", "datasource", "flow"} {
		reads.Go(func() {
			_, err := store.ReadResources(t.Context(), cache.ResourceQuery{Environment: sel.Environment, Site: sel.Site, Kind: kind, Limit: 25})
			var missing interface{ CacheUninitialized() bool }
			if !errors.As(err, &missing) || !missing.CacheUninitialized() {
				t.Errorf("%s: %v", kind, err)
			}
		})
	}
	status, err := store.Status(t.Context(), sel)
	reads.Wait()
	if err != nil || status.GenerationID != "" || status.Path != store.RelativePath() {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	if _, err := os.Lstat(filepath.Join(root, store.RelativePath())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absent catalog, got %v", err)
	}
}
