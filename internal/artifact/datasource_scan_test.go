package artifact

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkbookBundleDiscoversRecoveredDependencies(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(nil)
	original, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	first, second := original.Datasources[0], original.Datasources[1]
	root := filepath.Dir(first.ArtifactPath)
	committed := filepath.Join(root, datasourceBackupPrefix+"committed")
	if err := os.CopyFS(committed, os.DirFS(first.ArtifactPath)); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(root, datasourceBackupPrefix+"orphan")
	if err := os.WriteFile(second.CanonicalPath, []byte("saved locally"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(second.ArtifactPath, orphan); err != nil {
		t.Fatal(err)
	}
	refresh := validWorkbookBundle(t, workspace, "v2")
	refresh.Datasources[1].Metadata.Name = "Renamed"
	_, err = manager.Pull(t.Context(), refresh)
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("recovered dependency conflict = %v", err)
	}
	assertFileContent(t, second.CanonicalPath, "saved locally")
	assertFileContent(t, first.CanonicalPath, "datasource-1-v1")
	if _, err := os.Stat(committed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("committed backup remains: %v", err)
	}
}

func TestDatasourceDiscoveryRejectsOnlyRequestedDuplicates(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(nil)
	original, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	path := original.Datasources[1].ArtifactPath
	if err := os.CopyFS(filepath.Join(filepath.Dir(path), "duplicate"), os.DirFS(path)); err != nil {
		t.Fatal(err)
	}
	refresh := validWorkbookBundle(t, workspace, "v2")
	metadata := refresh.Workbook.Metadata
	refs := metadata.PublishedDatasources
	if _, _, err := PreviewDatasourceDependencies(t.Context(), workspace, metadata.SourceServerOrigin, metadata.SourceSiteLUID, refs[:1]); err != nil {
		t.Fatal(err)
	}
	if _, luid, err := PreviewDatasourceDependencies(t.Context(), workspace, metadata.SourceServerOrigin, metadata.SourceSiteLUID, refs); err == nil || luid != refs[1].LUID || !strings.Contains(err.Error(), "multiple local") {
		t.Fatalf("duplicate preview conflict = %q, %v", luid, err)
	}
	if _, err := manager.Pull(t.Context(), refresh); err == nil || !strings.Contains(err.Error(), "multiple local") {
		t.Fatalf("duplicate install conflict = %v", err)
	}
	assertFileContent(t, original.Datasources[0].CanonicalPath, "datasource-1-v1")
}

func TestWorkbookBundleRechecksLaterDatasourceIdentity(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(nil)
	original, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	second := original.Datasources[1]
	metadata, err := readDatasourceMetadata(second.ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	metadata.SourceSiteLUID = "another-site"
	updated, err := encodeDatasourceMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	syncDir := manager.operations.syncDir
	manager.operations.syncDir = func(path string) error {
		if strings.HasPrefix(filepath.Base(path), datasourceStagePrefix) {
			if err := os.WriteFile(filepath.Join(second.ArtifactPath, "metadata.json"), updated, 0o600); err != nil {
				return err
			}
		}
		return syncDir(path)
	}
	_, err = manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2"))
	if err == nil || !strings.Contains(err.Error(), "different Tableau source identity") {
		t.Fatalf("changed identity conflict = %v", err)
	}
	assertFileContent(t, second.CanonicalPath, "datasource-2-v1")
	assertFileContent(t, original.Datasources[0].CanonicalPath, "datasource-1-v1")
}
