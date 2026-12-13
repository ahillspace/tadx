package artifact

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAcquisitionPreviewPreservesMissingRootsAndDirtyGuards(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow", "lineage", "pulse-definition"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			root := newLineageWorkspace(t)
			input := PullPreview{Workspace: root, Kind: kind, ResourceKind: "flow", Name: "Example", LUID: "item-1", ServerOrigin: "https://tableau.example.test", SiteLUID: "site-1"}
			before := previewTree(t, root)
			plan, err := PreviewPull(ctx, input)
			if err != nil || plan.Exists || !strings.HasPrefix(plan.Path, "artifacts/"+kind+"/") {
				t.Fatalf("plan=%#v error=%v", plan, err)
			}
			if after := previewTree(t, root); !reflect.DeepEqual(before, after) {
				t.Fatal("preview created an artifact root")
			}
			canonical := createPreviewArtifact(t, input)
			before = previewTree(t, root)
			// A renamed source must still resolve its previously acquired identity.
			if kind != "lineage" {
				input.Name = "Renamed"
			}
			existing, err := PreviewPull(ctx, input)
			if err != nil || !existing.Exists || existing.Path != plan.Path {
				t.Fatalf("existing=%#v error=%v", existing, err)
			}
			if after := previewTree(t, root); !reflect.DeepEqual(before, after) {
				t.Fatal("preview changed a clean artifact")
			}
			if err := os.WriteFile(canonical, []byte("local edit"), 0o600); err != nil {
				t.Fatal(err)
			}
			before = previewTree(t, root)
			if _, err := PreviewPull(ctx, input); err == nil || !strings.Contains(err.Error(), "dirty") || !strings.Contains(err.Error(), "--overwrite") {
				t.Fatalf("expected overwrite guidance for dirty target: %v", err)
			}
			input.Overwrite = true
			if _, err := PreviewPull(ctx, input); err != nil {
				t.Fatal(err)
			}
			if after := previewTree(t, root); !reflect.DeepEqual(before, after) {
				t.Fatal("preview modified a dirty artifact")
			}
		})
	}
}

func TestAcquisitionPreviewRejectsUnmanagedCollision(t *testing.T) {
	root := newLineageWorkspace(t)
	input := PullPreview{Workspace: root, Kind: "workbook", Name: "Example", LUID: "item-1", ServerOrigin: "https://tableau.example.test", SiteLUID: "site-1", Overwrite: true}
	plan, err := PreviewPull(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(plan.Path)), 0o700); err != nil {
		t.Fatal(err)
	}
	before := previewTree(t, root)
	if _, err := PreviewPull(context.Background(), input); err == nil {
		t.Fatal("unmanaged target accepted with overwrite")
	}
	if after := previewTree(t, root); !reflect.DeepEqual(before, after) {
		t.Fatal("collision preview wrote files")
	}
}

func TestPullRejectsOccupiedPathForDifferentSource(t *testing.T) {
	for _, kind := range []string{"flow", "pulse-definition"} {
		for _, overwrite := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/overwrite=%t", kind, overwrite), func(t *testing.T) {
				root := newLineageWorkspace(t)
				input := PullPreview{Workspace: root, Kind: kind, Name: "Example", LUID: "item-1", ServerOrigin: "https://tableau.example.test", SiteLUID: "site-1", Overwrite: overwrite}
				occupant := filepath.Dir(createPreviewArtifact(t, input))
				input.LUID = "incoming"
				plan, err := PreviewPull(t.Context(), input)
				if err != nil || plan.Exists {
					t.Fatalf("plan=%+v err=%v", plan, err)
				}
				// Another managed identity moves into the selected path after preview.
				target := filepath.Join(root, filepath.FromSlash(plan.Path))
				if err := os.Rename(occupant, target); err != nil {
					t.Fatal(err)
				}
				before := previewTree(t, target)
				const collision = "prospective artifact path is occupied"
				if _, err := PreviewPull(t.Context(), input); err == nil || !strings.Contains(err.Error(), collision) {
					t.Fatalf("preview error=%v, want occupied path", err)
				}
				switch kind {
				case "flow":
					_, err = NewFlowManager(nil).Pull(t.Context(), FlowPull{
						Workspace: root, Filename: "Example.tfl", PayloadPath: PayloadFile(t, []byte("incoming flow")), Overwrite: overwrite,
						Metadata: FlowMetadata{Name: input.Name, TableauID: input.LUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test", SourceProjectName: "Shared", SourceProjectID: "project-1"},
						Lineage:  LineageDocument{Direction: "both", Depth: 1},
					})
				case "pulse-definition":
					_, err = NewPulseDefinitionManager(nil).Pull(t.Context(), PulseDefinitionPull{
						Workspace: root, ExpectedPath: plan.Path, Overwrite: overwrite,
						Configuration: []byte(`{"metadata":{"id":"incoming","name":"Example"},"specification":{"datasource":{"id":"datasource-1"}}}`),
						Metadata:      PulseDefinitionMetadata{Name: input.Name, TableauID: input.LUID, DatasourceLUID: "datasource-1", SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test"},
					})
				}
				if err == nil || !strings.Contains(err.Error(), collision) {
					t.Errorf("pull error=%v, want occupied path", err)
				}
				if after := previewTree(t, target); !reflect.DeepEqual(before, after) {
					t.Fatal("pull changed the occupying artifact")
				}
			})
		}
	}
}

func TestAcquisitionPreviewProtectsPulseBundleSeparatelyFromDefinition(t *testing.T) {
	root := newLineageWorkspace(t)
	definition := json.RawMessage(`{"metadata":{"id":"definition-1","name":"Revenue"},"specification":{"datasource":{"id":"datasource-1"}}}`)
	bundle := PulseBundle{Version: 1, SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", DefinitionLUID: "definition-1", DatasourceReferences: []string{"datasource-1"}, Definition: definition, Metrics: []PulseBundleMetric{{LUID: "metric-1", DefinitionLUID: "definition-1", Specification: json.RawMessage(`{"measurement_period":{"granularity":"GRANULARITY_BY_DAY","last_n":17},"filters":[]}`)}}}
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	result, err := NewPulseDefinitionManager(nil).Pull(context.Background(), PulseDefinitionPull{Workspace: root, Configuration: definition, Bundle: data, Metadata: PulseDefinitionMetadata{Name: "Revenue", TableauID: "definition-1", DatasourceLUID: "datasource-1", SourceServerOrigin: bundle.SourceServerOrigin, SourceSiteLUID: bundle.SourceSiteLUID, SourceEnvironment: "dev", SourceSite: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(result.WorkspaceRelativePath), "bundle.json")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), `"last_n":17`, `"last_n":19`)), 0o600); err != nil {
		t.Fatal(err)
	}
	before := previewTree(t, root)
	input := PullPreview{Workspace: root, Kind: "pulse-definition", Name: "Revenue", LUID: "definition-1", ServerOrigin: bundle.SourceServerOrigin, SiteLUID: bundle.SourceSiteLUID}
	if _, err := PreviewPull(context.Background(), input); err == nil || !strings.Contains(err.Error(), "bundle is dirty") {
		t.Fatalf("dirty bundle accepted: %v", err)
	}
	input.Overwrite = true
	if _, err := PreviewPull(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if after := previewTree(t, root); !reflect.DeepEqual(before, after) {
		t.Fatal("preview replaced Pulse bundle")
	}
}

func TestPullProtectsUnmanagedEntries(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow", "lineage", "pulse-definition"} {
		t.Run(kind, func(t *testing.T) {
			input := PullPreview{Workspace: newLineageWorkspace(t), Kind: kind, ResourceKind: "flow", Name: "Example", LUID: "item-1", ServerOrigin: "https://tableau.example.test", SiteLUID: "site-1"}
			dir := filepath.Dir(createPreviewArtifact(t, input))
			name := "notes.txt"
			if kind == "pulse-definition" {
				name = "bundle.json" // No companion is declared.
			}
			extra := filepath.Join(dir, name)
			if kind == "lineage" {
				if err := os.Mkdir(extra, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(extra, []byte("local"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := previewTree(t, dir)
			if _, err := PreviewPull(t.Context(), input); err == nil || !strings.Contains(err.Error(), "--overwrite") {
				t.Errorf("preview conflict = %v", err)
			}
			if _, err := pullPreviewArtifact(t, input); err == nil || !strings.Contains(err.Error(), "--overwrite") {
				t.Errorf("pull conflict = %v", err)
			}
			if !reflect.DeepEqual(before, previewTree(t, dir)) {
				t.Fatal("refused pull changed artifact")
			}
			input.Overwrite = true
			if _, err := PreviewPull(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			createPreviewArtifact(t, input)
			if _, err := os.Stat(extra); !os.IsNotExist(err) {
				t.Fatalf("extra after overwrite = %v", err)
			}
		})
	}
}

func createPreviewArtifact(t *testing.T, input PullPreview) string {
	t.Helper()
	path, err := pullPreviewArtifact(t, input)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func pullPreviewArtifact(t *testing.T, input PullPreview) (string, error) {
	t.Helper()
	ctx := t.Context()
	switch input.Kind {
	case "workbook":
		result, err := NewWorkbookManager(nil).Pull(ctx, WorkbookPull{Workspace: input.Workspace, Overwrite: input.Overwrite, Filename: "Example.twb", PayloadPath: PayloadFile(t, []byte("<workbook/>")), Metadata: WorkbookMetadata{Name: input.Name, TableauID: input.LUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test", SourceProjectName: "Shared", SourceProjectID: "project-1"}})
		return result.CanonicalPath, err
	case "datasource":
		result, err := NewDatasourceManager(nil).Pull(ctx, DatasourcePull{Workspace: input.Workspace, Overwrite: input.Overwrite, Filename: "Example.tds", PayloadPath: PayloadFile(t, []byte("<datasource/>")), Metadata: DatasourceMetadata{Name: input.Name, TableauID: input.LUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test", SourceProjectName: "Shared", SourceProjectID: "project-1"}, Lineage: LineageDocument{Direction: "both", Depth: 1}})
		return result.CanonicalPath, err
	case "flow":
		result, err := NewFlowManager(nil).Pull(ctx, FlowPull{Workspace: input.Workspace, Overwrite: input.Overwrite, Filename: "Example.tfl", PayloadPath: PayloadFile(t, []byte("native")), Metadata: FlowMetadata{Name: input.Name, TableauID: input.LUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test", SourceProjectName: "Shared", SourceProjectID: "project-1", FileType: "tfl"}, Lineage: LineageDocument{Direction: "both", Depth: 1}})
		return result.CanonicalPath, err
	case "lineage":
		result, err := NewLineageManager(nil).Pull(ctx, LineagePull{Workspace: input.Workspace, Overwrite: input.Overwrite, Metadata: LineageMetadata{ResourceKind: input.ResourceKind, Name: input.Name, TableauID: input.LUID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev"}, Lineage: LineageDocument{Direction: "both", Depth: 1}})
		return filepath.Join(input.Workspace, filepath.FromSlash(result.LineagePath)), err
	case "pulse-definition":
		result, err := NewPulseDefinitionManager(nil).Pull(ctx, PulseDefinitionPull{Workspace: input.Workspace, Overwrite: input.Overwrite, Configuration: []byte(`{"metadata":{"id":"item-1","name":"Example"},"specification":{"datasource":{"id":"datasource-1"}}}`), Metadata: PulseDefinitionMetadata{Name: input.Name, TableauID: input.LUID, DatasourceLUID: "datasource-1", SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: "dev", SourceSite: "test"}})
		return filepath.Join(input.Workspace, filepath.FromSlash(result.CanonicalPath)), err
	}
	t.Fatal("unsupported fixture kind")
	return "", nil
}

func previewTree(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			result[rel] = "directory"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPulseDefinitionPullRequiresUniqueSourceIdentity(t *testing.T) {
	preview := PullPreview{Workspace: newLineageWorkspace(t), Kind: "pulse-definition", Name: "Example", LUID: "item-1", ServerOrigin: "https://tableau.example.test", SiteLUID: "site-1"}
	first := filepath.Dir(createPreviewArtifact(t, preview))
	root := filepath.Dir(first)
	duplicate := filepath.Join(root, "Backup")
	if err := os.CopyFS(duplicate, os.DirFS(first)); err != nil {
		t.Fatal(err)
	}
	manager := NewPulseDefinitionManager(nil)
	input := PulseDefinitionPull{
		Workspace:     preview.Workspace,
		Configuration: []byte(`{"metadata":{"id":"item-1","name":"Example"},"specification":{"datasource":{"id":"datasource-1"}},"updated":true}`),
		Metadata:      PulseDefinitionMetadata{Name: preview.Name, TableauID: preview.LUID, DatasourceLUID: "datasource-1", SourceServerOrigin: preview.ServerOrigin, SourceSiteLUID: preview.SiteLUID, SourceEnvironment: "dev", SourceSite: "test"},
	}
	before := previewTree(t, root)
	for _, overwrite := range []bool{false, true} {
		input.Overwrite, preview.Overwrite = overwrite, overwrite
		const conflict = "multiple local Pulse definition artifacts"
		if _, err := PreviewPull(t.Context(), preview); err == nil || !strings.Contains(err.Error(), conflict) {
			t.Errorf("preview overwrite=%t error=%v", overwrite, err)
		}
		if _, err := manager.Pull(t.Context(), input); err == nil || !strings.Contains(err.Error(), conflict) {
			t.Errorf("pull overwrite=%t error=%v", overwrite, err)
		}
		if !reflect.DeepEqual(before, previewTree(t, root)) {
			t.Errorf("ambiguous pull changed an artifact with overwrite=%t", overwrite)
		}
	}

	input.Overwrite, preview.Overwrite = false, false
	input.Metadata.SourceSiteLUID, preview.SiteLUID = "site-2", "site-2"
	other, err := manager.Pull(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if plan, err := PreviewPull(t.Context(), preview); err != nil || !plan.Exists || plan.Path != other.WorkspaceRelativePath || other.ArtifactPath == first {
		t.Fatalf("other site preview=%#v error=%v", plan, err)
	}
	if err := os.Rename(duplicate, filepath.Join(root, ".hidden")); err != nil {
		t.Fatal(err)
	}
	preview.SiteLUID = "site-1"
	if plan, err := PreviewPull(t.Context(), preview); err != nil || !plan.Exists || filepath.Base(plan.Path) != filepath.Base(first) {
		t.Fatalf("hidden copy prevented exact selection: plan=%#v err=%v", plan, err)
	}
}
