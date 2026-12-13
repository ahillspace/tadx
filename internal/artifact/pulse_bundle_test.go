package artifact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/artifact"
)

func pulseBundleFixture() artifact.PulseBundle {
	return artifact.PulseBundle{Version: 1, SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", DefinitionLUID: "definition-1", DatasourceReferences: []string{"datasource-1"}, Definition: json.RawMessage(`{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`), Metrics: []artifact.PulseBundleMetric{{LUID: "metric-1", DefinitionLUID: "definition-1", Specification: json.RawMessage(`{"measurement_period":{"granularity":"GRANULARITY_BY_DAY","last_n":17},"filters":[]}`)}}}
}

func pulseBundlePull(t *testing.T, workspace string) artifact.PulseDefinitionPull {
	t.Helper()
	bundle := pulseBundleFixture()
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return artifact.PulseDefinitionPull{Workspace: workspace, Configuration: bundle.Definition, Bundle: data, Metadata: artifact.PulseDefinitionMetadata{Name: "Revenue", TableauID: bundle.DefinitionLUID, DatasourceLUID: "datasource-1", SourceServerOrigin: bundle.SourceServerOrigin, SourceSiteLUID: bundle.SourceSiteLUID, SourceEnvironment: "test", SourceSite: "test"}}
}

func TestPulseBundleMissingCompanionPreservesDirtyState(t *testing.T) {
	for _, tc := range []struct{ missing, survivor string }{
		{"resource.json", "bundle.json"},
		{"bundle.json", "resource.json"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			ctx := t.Context()
			workspace := pulseWorkspace(t)
			result, err := artifact.NewPulseDefinitionManager(nil).Pull(ctx, pulseBundlePull(t, workspace))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(workspace, filepath.FromSlash(result.WorkspaceRelativePath))
			if err := os.Remove(filepath.Join(path, tc.missing)); err != nil {
				t.Fatal(err)
			}
			check := func(want string) artifact.Item {
				t.Helper()
				page, err := artifact.Inventory(ctx, workspace, artifact.InventoryOptions{Limit: 1})
				if err != nil || len(page.Items) != 1 || page.Items[0].State != want {
					t.Fatalf("want %s, inventory=%#v err=%v", want, page, err)
				}
				item, err := artifact.Resolve(ctx, workspace, artifact.Selector{Path: result.WorkspaceRelativePath})
				if err != nil || item.State != want {
					t.Fatalf("want %s, resolved=%#v err=%v", want, item, err)
				}
				return item
			}
			check(artifact.StateMissing)
			survivor := filepath.Join(path, tc.survivor)
			if err := os.WriteFile(survivor, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			item := check(artifact.StateDirty)
			if err := os.WriteFile(survivor, []byte("[]"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := artifact.Delete(ctx, artifact.DeleteRequest{Workspace: workspace, Expected: item}); err == nil {
				t.Fatal("deleted a file changed after planning")
			}
			if _, err := artifact.Delete(ctx, artifact.DeleteRequest{Workspace: workspace, Expected: check(artifact.StateDirty)}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPulseBundleManagedDirtyProtectionAndCompleteRead(t *testing.T) {
	ctx := context.Background()
	workspace := pulseWorkspace(t)
	input := pulseBundlePull(t, workspace)
	manager := artifact.NewPulseDefinitionManager(nil)
	result, err := manager.Pull(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workspace, filepath.FromSlash(result.WorkspaceRelativePath))
	loaded, err := artifact.ReadPulseBundle(ctx, path)
	if err != nil || len(loaded.Metrics) != 1 {
		t.Fatalf("loaded=%#v err=%v", loaded, err)
	}
	page, err := artifact.Inventory(ctx, workspace, artifact.InventoryOptions{Limit: 20})
	if err != nil || page.Clean != 1 {
		t.Fatalf("inventory=%#v err=%v", page, err)
	}
	found := false
	for _, managed := range page.ManagedPaths {
		if strings.HasSuffix(managed, "/bundle.json") {
			found = true
		}
	}
	if !found {
		t.Fatal("bundle not recognized as managed")
	}
	dirty := bytes.Replace(input.Bundle, []byte(`"last_n":17`), []byte(`"last_n":19`), 1)
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), dirty, 0600); err != nil {
		t.Fatal(err)
	}
	page, err = artifact.Inventory(ctx, workspace, artifact.InventoryOptions{Limit: 20})
	if err != nil || page.Dirty != 1 {
		t.Fatalf("dirty=%#v err=%v", page, err)
	}
	if _, err := manager.Pull(ctx, input); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("overwrite protection=%v", err)
	}
	before, _ := os.ReadFile(filepath.Join(path, "bundle.json"))
	if !bytes.Equal(before, dirty) {
		t.Fatal("failed pull replaced edited bundle")
	}
	input.Overwrite = true
	if result, err := manager.Pull(ctx, input); err != nil || len(result.Warnings) == 0 {
		t.Fatalf("overwrite=%#v err=%v", result, err)
	}
	input.Bundle = nil
	if _, err := manager.Pull(ctx, input); err == nil {
		t.Fatal("accepted downgrade to snapshot only")
	}
}

func TestPulseBundleRejectsVersionIdentityIncompleteAndOversizedDocuments(t *testing.T) {
	for _, change := range []func(*artifact.PulseBundle){func(b *artifact.PulseBundle) { b.Version = 2 }, func(b *artifact.PulseBundle) { b.DefinitionLUID = "other" }, func(b *artifact.PulseBundle) { b.DatasourceReferences = []string{"other"} }, func(b *artifact.PulseBundle) { b.Metrics = nil }, func(b *artifact.PulseBundle) { b.Metrics = append(b.Metrics, b.Metrics[0]) }, func(b *artifact.PulseBundle) { b.Metrics[0].Specification = json.RawMessage(`{"filters":[]}`) }} {
		bundle := pulseBundleFixture()
		change(&bundle)
		data, _ := json.Marshal(bundle)
		if _, err := artifact.DecodePulseBundle(data); err == nil {
			t.Fatalf("accepted invalid bundle %s", data)
		}
	}
	if _, err := artifact.DecodePulseBundle(make([]byte, artifact.MaxPulseBundleBytes+1)); err == nil {
		t.Fatal("accepted oversized bundle")
	}
	data, _ := json.Marshal(pulseBundleFixture())
	if _, err := artifact.DecodePulseBundle(append(data, []byte(` {}`)...)); err == nil {
		t.Fatal("accepted trailing document")
	}
}

func TestPulseRefreshPreservesSaveDuringStaging(t *testing.T) {
	for _, name := range []string{"resource.json", "bundle.json"} {
		t.Run(name, func(t *testing.T) {
			input := pulseBundlePull(t, pulseWorkspace(t))
			first, err := artifact.NewPulseDefinitionManager(nil).Pull(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(first.ArtifactPath, name)
			manager := artifact.NewPulseDefinitionManager(func() time.Time {
				if err := os.WriteFile(path, []byte("saved"), 0o600); err != nil {
					t.Fatal(err)
				}
				return time.Now()
			})
			if _, err := manager.Pull(t.Context(), input); err == nil || !strings.Contains(err.Error(), "changed") {
				t.Errorf("save conflict = %v", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "saved" {
				t.Fatalf("saved data = %q, %v", data, err)
			}
		})
	}
}
