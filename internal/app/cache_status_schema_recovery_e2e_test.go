package app_test

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/commandhint"
)

func TestCacheStatusSchemaRecoveryThroughCLI(t *testing.T) {
	config := writePhaseOneConfig(t, "https://unused.example")
	store := targetCacheFixture(t, config, nil)
	if _, err := store.ReplaceResourceScope(t.Context(), cache.ResourceScopeReplacement{
		Environment: "production", Kind: "project", Source: "fixture", GeneratedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(config), store.RelativePath()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE catalog_schema SET version=5,signature='tadx-catalog-v5'; PRAGMA user_version=5`); err != nil {
		t.Fatal(err)
	}
	want := commandhint.Command("--config", config, "cache", "refresh", "--environment", "production")
	for _, args := range [][]string{{"cache", "status", "--config", config}, {"cache", "status", "--config", config, "--full"}} {
		failure := cacheDiagnosticFailure(t, app.Options{}, args)
		if failure.ID != "cache.status.schema_refresh_required" || !strings.Contains(failure.CorrectiveAction, want) ||
			!strings.Contains(failure.CorrectiveAction, "replaces") || strings.Contains(failure.UpstreamCause, "<alias>") {
			t.Errorf("old schema recovery for %v: %#v", args, failure)
		}
	}
	var version, userVersion int
	var signature string
	if err := db.QueryRow(`SELECT version,signature,user_version FROM catalog_schema,pragma_user_version`).Scan(&version, &signature, &userVersion); err != nil {
		t.Fatal(err)
	}
	if version != 5 || signature != "tadx-catalog-v5" || userVersion != 5 {
		t.Fatalf("status changed schema markers: %d %q %d", version, signature, userVersion)
	}
	if _, err := db.Exec(`PRAGMA user_version=6`); err != nil {
		t.Fatal(err)
	}
	failure := cacheDiagnosticFailure(t, app.Options{}, []string{"cache", "status", "--config", config})
	if failure.ID != "cache.status.schema_incompatible" || !strings.Contains(failure.CorrectiveAction, "Preserve") || strings.Contains(failure.CorrectiveAction, "cache refresh") {
		t.Fatalf("inconsistent schema recovery: %#v", failure)
	}
}
