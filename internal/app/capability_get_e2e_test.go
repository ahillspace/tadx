package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	capabilityget "github.com/ahillspace/tadx/actions/capability/get"
	"github.com/ahillspace/tadx/internal/config"
)

func TestCapabilityGetPrioritizesExactLookupAndPreservesDetail(t *testing.T) {
	home := t.TempDir()
	bad := filepath.Join(home, "broken.yaml")
	if err := os.WriteFile(bad, []byte("bad yaml: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := withSiteMutationConsent(t, Options{UserHomeDir: func() (string, error) { return home, nil }}, true)
	for _, tt := range []struct {
		id, path, alias string
		code            int
		failure, detail string
		enabled         bool
	}{
		{" ", bad, "", 2, "capability.get.usage", "", false},
		{"missing", bad, "", 1, "capability.get.not_found", "", false},
		{"capability.list", bad, "", 1, "configuration.load", "capability.list", true},
		{"capability.list", opts.ConfigPath, "unknown", 2, "environment.resolve", "capability.list", true},
		{"workbook.publish", bad, "", 1, "configuration.load", "workbook.publish", false},
		{"workbook.publish", opts.ConfigPath, "unknown", 2, "environment.resolve", "workbook.publish", false},
	} {
		args := []string{"--config", tt.path, "capability", "get", tt.id, "--json"}
		if tt.alias != "" {
			args = append(args, "--environment", tt.alias)
		}
		var out bytes.Buffer
		code := Run(t.Context(), args, &out, opts)
		var result struct {
			Error  struct{ ID string }
			Output capabilityget.Output
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if code != tt.code || result.Error.ID != tt.failure || result.Output.Capability.ID != tt.detail || result.Output.Capability.ExecutionEnabled != tt.enabled {
			t.Errorf("%v exit=%d output=%s", args, code, &out)
		}
	}
}

func TestCapabilityDiscoveryKeepsSnapshotWhileExecutionRechecksConsent(t *testing.T) {
	opts := withSiteMutationConsent(t, Options{}, true)
	runtime := &runtimeDependencies{configPath: opts.ConfigPath}
	source := registrySource{runtime: runtime}
	cfg, err := runtime.configuration()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SiteMutations = nil
	if err := config.Save(opts.ConfigPath, cfg); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"", "production"} {
		if enabled, err := source.MutationsEnabled(alias); err != nil || !enabled {
			t.Errorf("discovery alias %q enabled=%t err=%v", alias, enabled, err)
		}
		if enabled, _, err := runtime.mutationPolicy(alias); err != nil || enabled {
			t.Errorf("execution alias %q enabled=%t err=%v", alias, enabled, err)
		}
	}
}
