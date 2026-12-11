package cache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
