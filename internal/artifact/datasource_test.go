package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/lock"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func TestDatasourceManagerPullPreservesNativePayloadAndRecordsProvenance(t *testing.T) {
	fixed := time.Date(2026, 8, 31, 17, 0, 0, 123, time.UTC)
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(func() time.Time { return fixed })

	for _, extension := range []string{".tds", ".tdsx"} {
		t.Run(extension, func(t *testing.T) {
			content := []byte("native" + extension + "\x00payload")
			metadata := validDatasourceMetadata("Finance", "ds-"+extension)
			result, err := manager.Pull(context.Background(), DatasourcePull{
				Workspace:   workspace,
				Filename:    "Finance" + extension,
				PayloadPath: PayloadFile(t, content),
				Metadata:    metadata,
			})
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := workspacecore.CanonicalRoot(workspace)
			if err != nil {
				t.Fatal(err)
			}
			wantRoot := filepath.Join(canonical, "artifacts", "datasource") + string(filepath.Separator)
			if !strings.HasPrefix(result.ArtifactPath, wantRoot) || filepath.Dir(result.ArtifactPath) != strings.TrimSuffix(wantRoot, string(filepath.Separator)) {
				t.Fatalf("artifact path = %q", result.ArtifactPath)
			}
			wantRelative, err := filepath.Rel(canonical, result.ArtifactPath)
			if err != nil {
				t.Fatal(err)
			}
			wantRelative = filepath.ToSlash(wantRelative)
			if result.WorkspaceRelativePath != wantRelative || strings.Contains(result.WorkspaceRelativePath, "\\") {
				t.Fatalf("workspace-relative path = %q, want %q", result.WorkspaceRelativePath, wantRelative)
			}
			got, err := os.ReadFile(result.CanonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(content) {
				t.Fatalf("canonical payload changed: %q", got)
			}

			data, err := os.ReadFile(filepath.Join(result.ArtifactPath, "metadata.json"))
			if err != nil {
				t.Fatal(err)
			}
			var stored DatasourceMetadata
			if err := json.Unmarshal(data, &stored); err != nil {
				t.Fatal(err)
			}
			if stored.Kind != "datasource" || stored.Name != metadata.Name || stored.TableauID != metadata.TableauID ||
				stored.SourceServerOrigin != "https://tableau.example.com" || stored.SourceSiteLUID != metadata.SourceSiteLUID ||
				stored.SourceEnvironment != metadata.SourceEnvironment || stored.SourceSite != metadata.SourceSite ||
				stored.SourceProjectName != metadata.SourceProjectName || stored.SourceProjectID != metadata.SourceProjectID ||
				stored.PulledAt != fixed.Format(time.RFC3339Nano) || stored.CanonicalPayload != "Finance"+extension ||
				stored.LocalBaselineFingerprint != fingerprint(content) || stored.CompositionStatus != CompositionStatusUnknown {
				t.Fatalf("stored metadata = %#v", stored)
			}
			if _, err := os.Stat(filepath.Join(result.ArtifactPath, "view.md")); err != nil {
				t.Fatalf("view.md: %v", err)
			}
		})
	}
}

func TestDatasourceManagerUsesNormalizedSourceIdentityForRefresh(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	first := validDatasourceMetadata("Finance", "ds-1")
	first.SourceServerOrigin = " HTTPS://TABLEAU.EXAMPLE.COM:443/path?ignored=yes "
	initial, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("v1")), Metadata: first})
	if err != nil {
		t.Fatal(err)
	}
	refresh := validDatasourceMetadata("Finance Renamed", "ds-1")
	refresh.SourceServerOrigin = "https://tableau.example.com"
	updated, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Renamed.tds", PayloadPath: PayloadFile(t, []byte("v2")), Metadata: refresh})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ArtifactPath != initial.ArtifactPath {
		t.Fatalf("refresh moved artifact from %q to %q", initial.ArtifactPath, updated.ArtifactPath)
	}
	if len(updated.Warnings) != 1 || !strings.Contains(updated.Warnings[0], "clean") {
		t.Fatalf("warnings = %#v", updated.Warnings)
	}
	entries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "datasource"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("datasource artifact entries = %d", len(entries))
	}
}

func TestDatasourceManagerPersistsCompositionReferencesAndLineageSidecar(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	lineage := LineageDocument{Complete: true, Direction: "both", Depth: 1, Nodes: []LineageNode{{MetadataID: "metadata-ds-1", Kind: "published_datasource", RESTLUID: "ds-1"}}}
	content := []byte(`<datasource><repository-location id="Sales" path="/datasources" revision="1.0"/><relation datasource-url="parent-b"/><relation datasource-url="parent-a"/></datasource>`)
	result, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Sales.tds", PayloadPath: PayloadFile(t, content), Metadata: validDatasourceMetadata("Sales", "ds-1"), Lineage: lineage})
	if err != nil {
		t.Fatal(err)
	}
	if result.CompositionStatus != CompositionStatusComposed || strings.Join(result.ParentDataSourceURLs, ",") != "parent-a,parent-b" || !strings.HasSuffix(result.LineagePath, "/lineage.json") {
		t.Fatalf("result = %#v", result)
	}
	artifact, err := manager.Read(context.Background(), result.ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.CompositionStatus != CompositionStatusComposed || strings.Join(artifact.ParentDataSourceURLs, ",") != "parent-a,parent-b" || artifact.ContentURL != "Sales" || len(artifact.Lineage.Nodes) != 1 || !artifact.Lineage.Complete {
		t.Fatalf("artifact = %#v", artifact)
	}
	got, err := os.ReadFile(artifact.PayloadPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatal("artifact manager rewrote native datasource bytes")
	}
}

func TestDatasourceManagerKeepsSameLUIDFromDifferentSitesDistinct(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	first := validDatasourceMetadata("Finance", "ds-1")
	second := validDatasourceMetadata("Finance", "ds-1")
	second.SourceSiteLUID = "site-2"

	one, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("one")), Metadata: first})
	if err != nil {
		t.Fatal(err)
	}
	two, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("two")), Metadata: second})
	if err != nil {
		t.Fatal(err)
	}
	if one.ArtifactPath == two.ArtifactPath {
		t.Fatalf("different sites share artifact path %q", one.ArtifactPath)
	}
}

func TestDatasourceManagerProtectsDirtyRefreshUnlessOverwrite(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	input := DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("remote-v1")), Metadata: validDatasourceMetadata("Finance", "ds-1")}
	first, err := manager.Pull(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.CanonicalPath, []byte("local edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	input.PayloadPath = PayloadFile(t, []byte("remote-v2"))
	if _, err := manager.Pull(context.Background(), input); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("dirty refresh error = %v", err)
	}
	unchanged, _ := os.ReadFile(first.CanonicalPath)
	if string(unchanged) != "local edit" {
		t.Fatalf("dirty payload changed to %q", unchanged)
	}
	input.Overwrite = true
	input.PayloadPath = PayloadFile(t, []byte("remote-v2"))
	updated, err := manager.Pull(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Warnings) != 1 || !strings.Contains(updated.Warnings[0], "overwrite") {
		t.Fatalf("warnings = %#v", updated.Warnings)
	}
	content, _ := os.ReadFile(updated.CanonicalPath)
	if string(content) != "remote-v2" {
		t.Fatalf("payload = %q", content)
	}
}

func TestDatasourceManagerRestoresPreviousArtifactWhenReplacementInstallFails(t *testing.T) {
	manager, input, first := datasourceRefresh(t)
	rename := manager.operations.rename
	manager.operations.rename = func(from, to string) error {
		if to == first.ArtifactPath && strings.HasPrefix(filepath.Base(from), datasourceStagePrefix) {
			return errors.New("install denied")
		}
		return rename(from, to)
	}
	syncDir := manager.operations.syncDir
	var synced bool
	manager.operations.syncDir = func(path string) error {
		if path == filepath.Dir(first.ArtifactPath) {
			synced = true
		}
		return syncDir(path)
	}
	if _, err := manager.Pull(t.Context(), input); err == nil || !strings.Contains(err.Error(), "install denied") || !synced {
		t.Fatalf("install failure = %v, synced = %t", err, synced)
	}
	assertFileContent(t, first.CanonicalPath, "original")
}

func TestDatasourceManagerHonorsWorkspaceLock(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	handle, err := lock.Acquire(filepath.Join(workspace, ".tadx.lock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, pullErr := NewDatasourceManager(time.Now).Pull(context.Background(), DatasourcePull{
			Workspace:   workspace,
			Filename:    "Finance.tds",
			PayloadPath: PayloadFile(t, []byte("remote")),
			Metadata:    validDatasourceMetadata("Finance", "ds-1"),
		})
		done <- pullErr
	}()
	select {
	case pullErr := <-done:
		_ = handle.Release()
		t.Fatalf("Pull mutated the workspace while another process held the lock: %v", pullErr)
	case <-time.After(300 * time.Millisecond):
		// Expected: the pull is serialized behind the advisory workspace lock.
	}
	if err := handle.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case pullErr := <-done:
		if pullErr != nil {
			t.Fatal(pullErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Pull did not proceed after the workspace lock was released")
	}
}

func TestDatasourceManagerRejectsOversizedMetadata(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	result, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("remote")), Metadata: validDatasourceMetadata("Finance", "ds-1")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result.ArtifactPath, "metadata.json"), make([]byte, maxDatasourceMetadataBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Read(context.Background(), result.ArtifactPath); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("Read error = %v", err)
	}
}

func TestDatasourceManagerRejectsSymlinkedArtifactRoot(t *testing.T) {
	container := t.TempDir()
	workspace := filepath.Join(container, "workspace")
	outside := filepath.Join(container, "outside")
	if err := os.MkdirAll(filepath.Join(workspace, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "tadx.yaml"), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, "artifacts", "datasource")); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
	_, err := NewDatasourceManager(time.Now).Pull(context.Background(), DatasourcePull{
		Workspace:   workspace,
		Filename:    "Finance.tds",
		PayloadPath: PayloadFile(t, []byte("remote")),
		Metadata:    validDatasourceMetadata("Finance", "ds-1"),
	})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("Pull error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "metadata.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside path changed: %v", err)
	}
}

func TestDatasourceManagerRejectsSymlinkedCanonicalPayload(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewDatasourceManager(time.Now)
	result, err := manager.Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tds", PayloadPath: PayloadFile(t, []byte("remote")), Metadata: validDatasourceMetadata("Finance", "ds-1")})
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(workspace, "outside.tds")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(result.CanonicalPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, result.CanonicalPath); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
	if _, err := manager.Read(context.Background(), result.ArtifactPath); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("Read error = %v", err)
	}
}

func TestDatasourceManagerRejectsIncompleteMetadata(t *testing.T) {
	metadata := validDatasourceMetadata("Finance", "ds-1")
	metadata.SourceProjectID = ""
	_, err := NewDatasourceManager(time.Now).Pull(context.Background(), DatasourcePull{
		Workspace:   createDatasourceWorkspace(t),
		Filename:    "Finance.tds",
		PayloadPath: PayloadFile(t, []byte("remote")),
		Metadata:    metadata,
	})
	if err == nil || !strings.Contains(err.Error(), "source_project_id") {
		t.Fatalf("Pull error = %v", err)
	}
}

func createDatasourceWorkspace(t *testing.T) string {
	t.Helper()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "tadx.yaml"), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func validDatasourceMetadata(name, tableauID string) DatasourceMetadata {
	return DatasourceMetadata{
		Name:               name,
		TableauID:          tableauID,
		SourceServerOrigin: "https://tableau.example.com",
		SourceSiteLUID:     "site-1",
		SourceEnvironment:  "production",
		SourceSite:         "primary",
		SourceProjectName:  "Department/Ops",
		SourceProjectID:    "project-1",
	}
}

func TestDatasourceManagerInstallsTheDownloadedPayloadByRename(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	download := filepath.Join(workspace, ".tadx", "tmp", "pull", "payload")
	if err := os.MkdirAll(filepath.Dir(download), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(download, []byte("native-package"), 0o600); err != nil {
		t.Fatal(err)
	}
	downloaded := downloadedPayloadIdentity(t, download)
	result, err := NewDatasourceManager(time.Now).Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tdsx", PayloadPath: download, Metadata: validDatasourceMetadata("Finance", "ds-1")})
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.Stat(result.CanonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(downloaded, installed) {
		t.Fatal("the downloaded payload was copied instead of renamed into the artifact")
	}
	if _, err := os.Stat(download); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("downloaded payload still present: %v", err)
	}
	if result.BaselineFingerprint != fingerprint([]byte("native-package")) {
		t.Fatalf("baseline = %q", result.BaselineFingerprint)
	}
}

func TestDatasourceManagerLeavesNoStagingWhenThePayloadCannotBeRead(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	_, err := NewDatasourceManager(time.Now).Pull(context.Background(), DatasourcePull{Workspace: workspace, Filename: "Finance.tdsx", PayloadPath: filepath.Join(workspace, "missing"), Metadata: validDatasourceMetadata("Finance", "ds-1")})
	if err == nil || !strings.Contains(err.Error(), "fingerprint downloaded datasource") {
		t.Fatalf("error = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "datasource"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Fatalf("unexpected entry %q after a failed pull", entry.Name())
	}
}

func TestDatasourceManagerPreservesInvalidDefinitionsAsUnknown(t *testing.T) {
	for _, content := range []string{
		"plain text",
		"  ",
		"<workbook/>",
		"<datasource/><datasource/>",
		`<datasource><repository-location id="Sales"/><relation datasource-url="parent"/></datasource>extra`,
	} {
		t.Run(content, func(t *testing.T) {
			manager := NewDatasourceManager(time.Now)
			result, err := manager.Pull(t.Context(), DatasourcePull{
				Workspace:   createDatasourceWorkspace(t),
				Filename:    "Sales.tds",
				PayloadPath: PayloadFile(t, []byte(content)),
				Metadata:    validDatasourceMetadata("Sales", "ds-1"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.CompositionStatus != CompositionStatusUnknown || len(result.ParentDataSourceURLs) != 0 {
				t.Errorf("pull classified invalid definition as %q with parents %v", result.CompositionStatus, result.ParentDataSourceURLs)
			}
			artifact, err := manager.Read(t.Context(), result.ArtifactPath)
			if err != nil {
				t.Fatal(err)
			}
			if artifact.CompositionStatus != CompositionStatusUnknown || len(artifact.ParentDataSourceURLs) != 0 || artifact.ContentURL != "" {
				t.Fatalf("read retained invalid definition metadata: %#v", artifact)
			}
		})
	}
}
