package artifact

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/commitguard"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func TestWorkbookBundleRejectsLaterDirtyDependencyWithoutChangingAnyArtifact(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(func() time.Time { return time.Date(2026, 8, 31, 20, 0, 0, 0, time.UTC) })
	initial, err := manager.Pull(context.Background(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(initial.Workbook.CanonicalPath, []byte("local workbook edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(initial.Datasources[1].CanonicalPath, []byte("local datasource edit"), 0o600); err != nil {
		t.Fatal(err)
	}

	refresh := validWorkbookBundle(t, workspace, "v2")
	refresh.Workbook.Overwrite = true
	_, err = manager.Pull(context.Background(), refresh)
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("Pull error = %v, want dirty dependency rejection", err)
	}
	assertFileContent(t, initial.Workbook.CanonicalPath, "local workbook edit")
	assertFileContent(t, initial.Datasources[0].CanonicalPath, "datasource-1-v1")
	assertFileContent(t, initial.Datasources[1].CanonicalPath, "local datasource edit")
}

func TestWorkbookBundlePersistsWorkbookLineageInSameTransaction(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	input := validWorkbookBundle(t, workspace, "v1")
	input.Workbook.Lineage = LineageDocument{
		Complete: true, Direction: "both", Depth: 1,
		Nodes: []LineageNode{{MetadataID: "meta-wb-1", Kind: "workbook", RESTLUID: "wb-1"}},
		Edges: []LineageEdge{},
	}
	input.Workbook.LineageCountsKnown = true

	result, err := NewWorkbookBundleManager(time.Now).Pull(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Workbook.LineageStatus != LineageStatusComplete || result.Workbook.LineagePath != filepath.Join(result.Workbook.ArtifactPath, "lineage.json") {
		t.Fatalf("workbook result = %#v", result.Workbook)
	}
	for _, name := range []string{"metadata.json", "lineage.json", "view.md", "Finance.twbx"} {
		if _, err := os.Stat(filepath.Join(result.Workbook.ArtifactPath, name)); err != nil {
			t.Fatalf("missing workbook bundle file %q: %v", name, err)
		}
	}
	metadata, err := readMetadata(result.Workbook.ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.LineageNodeCount == nil || *metadata.LineageNodeCount != 1 || metadata.LineageEdgeCount == nil || *metadata.LineageEdgeCount != 0 {
		t.Fatalf("metadata = %#v", metadata)
	}
}

func TestWorkbookBundleClassifiesAcquiredDatasourceForRepublish(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	input := validWorkbookBundle(t, workspace, "v1")
	input.Workbook.Metadata.PublishedDatasources = input.Workbook.Metadata.PublishedDatasources[:1]
	input.Datasources = input.Datasources[:1]
	input.Datasources[0].Filename = "Sales.tds"
	input.Datasources[0].PayloadPath = PayloadFile(t, []byte(`<datasource><connection class="sqlserver"/></datasource>`))

	result, err := NewWorkbookBundleManager(time.Now).Pull(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := NewDatasourceManager(time.Now).Read(context.Background(), result.Datasources[0].ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CompositionStatus != CompositionStatusOrdinary || len(stored.ParentDataSourceURLs) != 0 {
		t.Fatalf("acquired datasource composition = %q, parents = %#v", stored.CompositionStatus, stored.ParentDataSourceURLs)
	}
	if installed, err := os.ReadFile(result.Datasources[0].CanonicalPath); err != nil || string(installed) != `<datasource><connection class="sqlserver"/></datasource>` {
		t.Fatal("dependency classification changed native datasource bytes")
	}
}

func TestWorkbookBundleRestoresEveryArtifactWhenLaterInstallFails(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(time.Now)
	initial, err := manager.Pull(context.Background(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}

	realRename := os.Rename
	renames := 0
	manager.operations.rename = func(oldPath, newPath string) error {
		renames++
		if renames == 5 {
			return errors.New("injected later install failure")
		}
		return realRename(oldPath, newPath)
	}
	_, err = manager.Pull(context.Background(), validWorkbookBundle(t, workspace, "v2"))
	if err == nil || !strings.Contains(err.Error(), "injected later install failure") {
		t.Fatalf("Pull error = %v", err)
	}
	assertFileContent(t, initial.Workbook.CanonicalPath, "workbook-v1")
	assertFileContent(t, initial.Datasources[0].CanonicalPath, "datasource-1-v1")
	assertFileContent(t, initial.Datasources[1].CanonicalPath, "datasource-2-v1")
	for _, root := range []string{filepath.Join(workspace, "artifacts", "workbook"), filepath.Join(workspace, "artifacts", "datasource")} {
		entries, readErr := os.ReadDir(root)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".tadx-") {
				t.Fatalf("transaction residue remains at %q", filepath.Join(root, entry.Name()))
			}
		}
	}
}

func TestWorkbookBundleCleansEveryStageWhenPreflightRejectsDuplicateDatasource(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(time.Now)
	input := validWorkbookBundle(t, workspace, "v1")
	input.Datasources[1].Metadata.TableauID = input.Datasources[0].Metadata.TableauID

	_, err := manager.Pull(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("Pull error = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "datasource"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), datasourceStagePrefix) {
			t.Fatalf("staging directory remains at %q", entry.Name())
		}
	}
}

func TestWorkbookBundleRecoveryRollsBackPreparedTransactionAfterProcessExit(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	root := filepath.Join(workspace, "artifacts", "datasource")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	oldTarget := filepath.Join(root, "Sales")
	oldBackup := filepath.Join(root, datasourceBackupPrefix+"Sales-test")
	newTarget := filepath.Join(root, "Inventory")
	writeBundleFixture(t, oldTarget, "old")
	if err := os.Rename(oldTarget, oldBackup); err != nil {
		t.Fatal(err)
	}
	writeBundleFixture(t, oldTarget, "new")
	writeBundleFixture(t, newTarget, "new inventory")
	journal := bundleJournal{State: bundleStatePrepared, Entries: []bundleJournalEntry{
		{Target: oldTarget, Backup: oldBackup, HadTarget: true},
		{Target: newTarget, HadTarget: false},
	}}
	for index := range journal.Entries {
		entry := &journal.Entries[index]
		entry.Owner = "recovery-owner-" + filepath.Base(entry.Target)
		if err := os.WriteFile(filepath.Join(entry.Target, bundleOwnerFile), []byte(entry.Owner), 0o600); err != nil {
			t.Fatal(err)
		}
		fingerprint, err := artifactTreeFingerprint(t.Context(), entry.Target)
		if err != nil {
			t.Fatal(err)
		}
		entry.Fingerprint = fingerprint
	}
	if err := writeBundleJournal(workspace, journal, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}

	if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(oldTarget, "payload"), "old")
	if _, err := os.Stat(newTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new target remains after rollback: %v", err)
	}
	if _, err := os.Stat(bundleJournalPath(workspace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal remains after recovery: %v", err)
	}
}

func TestWorkbookBundleRecoveryCompletesCommittedTransactionAfterProcessExit(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	root := filepath.Join(workspace, "artifacts", "workbook")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "Finance")
	backup := filepath.Join(root, ".tadx-workbook-backup-Finance-test")
	writeBundleFixture(t, target, "new")
	writeBundleFixture(t, backup, "old")
	journal := bundleJournal{State: bundleStateCommitted, Entries: []bundleJournalEntry{{Target: target, Backup: backup, HadTarget: true}}}
	if err := writeBundleJournal(workspace, journal, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}

	if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(target, "payload"), "new")
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup remains after committed recovery: %v", err)
	}
}

func TestWorkbookBundleRecoveryKeepsCommittedJournalUntilCleanupFinishes(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	root := filepath.Join(workspace, "artifacts", "workbook")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "Finance")
	writeBundleFixture(t, target, "new")
	prepared := bundleJournal{State: bundleStatePrepared, Entries: []bundleJournalEntry{{Target: target, HadTarget: false}}}
	if err := writeBundleJournal(workspace, prepared, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	committed := prepared
	committed.State = bundleStateCommitted
	if err := writeBundleJournal(workspace, committed, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	operations := defaultDirectoryOperations()
	realRemoveAll := operations.removeAll
	operations.removeAll = func(path string) error {
		if path == bundleCommittedPath(workspace) {
			return errors.New("injected cleanup interruption")
		}
		return realRemoveAll(path)
	}
	if err := recoverBundleTransaction(workspace, operations); err == nil || !strings.Contains(err.Error(), "injected cleanup interruption") {
		t.Fatalf("recovery error = %v", err)
	}
	if _, err := os.Stat(bundleCommittedPath(workspace)); err != nil {
		t.Fatalf("committed recovery journal was removed early: %v", err)
	}
	if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(target, "payload"), "new")
}

func TestWorkbookBundleCleanupRemovesPreparedBeforeCommittedJournal(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	var events []string
	operations := defaultDirectoryOperations()
	operations.removeAll = func(path string) error {
		events = append(events, "remove "+path)
		return nil
	}
	operations.syncDir = func(path string) error {
		events = append(events, "sync "+path)
		return nil
	}

	if err := removeBundleJournal(workspace, operations); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"remove " + bundleJournalPath(workspace),
		"sync " + filepath.Join(workspace, "artifacts"),
		"remove " + bundleCommittedPath(workspace),
		"sync " + filepath.Join(workspace, "artifacts"),
	}
	if strings.Join(events, "\n") != strings.Join(want, "\n") {
		t.Fatalf("cleanup events = %#v, want %#v", events, want)
	}
}

func TestWorkbookBundleJournalDoesNotReplaceExistingRecoveryOwner(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	root := filepath.Join(workspace, "artifacts", "datasource")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	first := bundleJournal{State: bundleStatePrepared, Entries: []bundleJournalEntry{{
		Target: filepath.Join(root, "Sales"), Staging: filepath.Join(root, ".tadx-stage-first"),
	}}}
	second := bundleJournal{State: bundleStatePrepared, Entries: []bundleJournalEntry{{
		Target: filepath.Join(root, "Inventory"), Staging: filepath.Join(root, ".tadx-stage-second"),
	}}}
	if err := writeBundleJournal(workspace, first, defaultDirectoryOperations()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(bundleJournalPath(workspace))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBundleJournal(workspace, second, defaultDirectoryOperations()); err == nil {
		t.Fatal("second transaction replaced the active recovery journal")
	}
	after, err := os.ReadFile(bundleJournalPath(workspace))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("active recovery journal changed:\n%s", after)
	}
}

func writeBundleFixture(t *testing.T, directory, content string) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "payload"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func validWorkbookBundle(t testing.TB, workspace, version string) WorkbookBundlePull {
	workbookMetadata := WorkbookMetadata{
		Kind: "workbook", Name: "Finance", TableauID: "wb-1",
		SourceServerOrigin: "https://tableau.example.com", SourceSiteLUID: "site-1",
		SourceEnvironment: "dev", SourceSite: "test-site", SourceProjectName: "Ops", SourceProjectID: "project-1",
		Portability: PortabilitySourceSiteBound, DependenciesAcquired: true,
		PublishedDatasources: []PublishedDatasourceRef{{LUID: "ds-1", Name: "Sales"}, {LUID: "ds-2", Name: "Inventory"}},
	}
	datasource := func(name, luid string) DatasourcePull {
		metadata := validDatasourceMetadata(name, luid)
		return DatasourcePull{Workspace: workspace, Filename: name + ".tdsx", PayloadPath: PayloadFile(t, []byte("datasource-"+strings.TrimPrefix(luid, "ds-")+"-"+version)), Metadata: metadata}
	}
	return WorkbookBundlePull{
		Workbook:    WorkbookPull{Workspace: workspace, Filename: "Finance.twbx", PayloadPath: PayloadFile(t, []byte("workbook-"+version)), Metadata: workbookMetadata},
		Datasources: []DatasourcePull{datasource("Sales", "ds-1"), datasource("Inventory", "ds-2")},
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != want {
		t.Fatalf("%s = %q, want %q", path, content, want)
	}
}

func TestWorkbookBundlePreservesConcurrentSave(t *testing.T) {
	for _, kind := range []string{"dependency", "workbook"} {
		for _, phase := range []string{"admission", "displacement"} {
			t.Run(kind+"/"+phase, func(t *testing.T) {
				workspace := createDatasourceWorkspace(t)
				manager := NewWorkbookBundleManager(nil)
				first, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
				if err != nil {
					t.Fatal(err)
				}
				input := validWorkbookBundle(t, workspace, "v2")
				path := first.Workbook.CanonicalPath
				if kind == "dependency" {
					path = first.Datasources[1].CanonicalPath
					input.Workbook.Overwrite = true
				}
				root := filepath.Dir(filepath.Dir(first.Workbook.ArtifactPath))
				want := previewTree(t, root)
				rel, err := filepath.Rel(root, path)
				if err != nil {
					t.Fatal(err)
				}
				want[rel] = "saved"
				save := func() error { return os.WriteFile(path, []byte("saved"), 0o600) }
				ctx := t.Context()
				if phase == "admission" {
					ctx = commitguard.WithAdmission(ctx, func(context.Context) error { return save() })
				} else {
					rename := manager.operations.rename
					manager.operations.rename = func(from, to string) error {
						if from == filepath.Dir(path) {
							if err := save(); err != nil {
								return err
							}
						}
						return rename(from, to)
					}
				}
				if _, err := manager.Pull(ctx, input); err == nil || !strings.Contains(err.Error(), "changed") {
					t.Errorf("save conflict = %v", err)
				}
				assertFileContent(t, path, "saved")
				if !maps.Equal(want, previewTree(t, root)) {
					t.Fatal("bundle changed another file or left transaction state")
				}
			})
		}
	}
}

func TestWorkbookBundleRollbackPreservesReplacementFile(t *testing.T) {
	for _, state := range []string{"restored dependency", "untouched workbook"} {
		t.Run(state, func(t *testing.T) {
			workspace := createDatasourceWorkspace(t)
			manager := NewWorkbookBundleManager(nil)
			initial, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
			if err != nil {
				t.Fatal(err)
			}
			first, second := initial.Datasources[0], initial.Datasources[1]
			moved := filepath.Join(workspace, "moved")
			replaced := second.ArtifactPath
			secondPath := filepath.Join(moved, filepath.Base(second.CanonicalPath))
			workbookPath := initial.Workbook.CanonicalPath
			if state == "untouched workbook" {
				replaced = initial.Workbook.ArtifactPath
				secondPath = second.CanonicalPath
				workbookPath = filepath.Join(moved, filepath.Base(workbookPath))
			}
			rename := manager.operations.rename
			manager.operations.rename = func(from, to string) error {
				installing := strings.HasPrefix(filepath.Base(from), datasourceStagePrefix)
				if installing && to == second.ArtifactPath && state == "untouched workbook" {
					return errors.New("second install failed")
				}
				if err := rename(from, to); err != nil {
					return err
				}
				if installing && to == first.ArtifactPath {
					assertFileContent(t, first.CanonicalPath, "datasource-1-v2")
					if err := os.Rename(replaced, moved); err != nil {
						t.Fatal(err)
					}
					return os.WriteFile(replaced, []byte("saved"), 0o600)
				}
				return nil
			}
			_, err = manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2"))
			if err == nil || strings.Contains(err.Error(), "rollback failed") {
				t.Errorf("pull error = %v", err)
			}
			assertFileContent(t, replaced, "saved")
			assertFileContent(t, first.CanonicalPath, "datasource-1-v1")
			assertFileContent(t, secondPath, "datasource-2-v1")
			assertFileContent(t, workbookPath, "workbook-v1")
			assertNoArtifactStaging(t, workspace)
			if _, err := os.Stat(bundleJournalPath(workspace)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal remains: %v", err)
			}
		})
	}
}

func TestWorkbookBundleRejectsNewlyOccupiedDestination(t *testing.T) {
	for _, phase := range []string{"admission", "journal", "file at journal", "file at rename"} {
		t.Run(phase, func(t *testing.T) {
			workspace := createDatasourceWorkspace(t)
			input := validWorkbookBundle(t, workspace, "v1")
			item := input.Datasources[1].Metadata
			plan, err := PreviewPull(t.Context(), PullPreview{Workspace: workspace, Kind: "datasource", Name: item.Name, LUID: item.TableauID, ServerOrigin: item.SourceServerOrigin, SiteLUID: item.SourceSiteLUID})
			if err != nil {
				t.Fatal(err)
			}
			// The rename hook sees the physical root held by the bundle transaction.
			root, err := workspacecore.CanonicalRoot(workspace)
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, filepath.FromSlash(plan.Path))
			manager := NewWorkbookBundleManager(nil)
			ctx := t.Context()
			saved := filepath.Join(target, "payload")
			if strings.HasPrefix(phase, "file") {
				saved = target
			}
			occupied := false
			occupy := func() {
				if saved == target {
					if err := os.WriteFile(target, []byte("saved"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					writeBundleFixture(t, target, "saved")
				}
				occupied = true
			}
			switch phase {
			case "file at rename":
				rename := manager.operations.rename
				manager.operations.rename = func(from, to string) error {
					if to == target {
						occupy()
					}
					return rename(from, to)
				}
			case "admission":
				ctx = commitguard.WithAdmission(ctx, func(context.Context) error {
					occupy()
					return nil
				})
			default:
				link := manager.operations.link
				manager.operations.link = func(from, to string) error {
					if filepath.Base(to) == filepath.Base(bundleJournalPath(workspace)) {
						occupy()
					}
					return link(from, to)
				}
			}
			_, err = manager.Pull(ctx, input)
			if !occupied {
				t.Fatal("the competing entry was never created at the bundle destination")
			}
			if err == nil {
				t.Error("bundle took a path occupied after preparation")
			}
			assertFileContent(t, saved, "saved")
			assertNoArtifactStaging(t, workspace)
			if _, err := os.Stat(bundleJournalPath(workspace)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal remains: %v", err)
			}
			entries, err := os.ReadDir(filepath.Dir(target))
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected only the occupying entry: %v %v", entries, err)
			}
		})
	}
}

func TestWorkbookBundlePreservesChangedCommittedBackup(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(nil)
	first, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	var backup string
	rename := manager.operations.rename
	manager.operations.rename = func(from, to string) error {
		if from == first.Datasources[0].ArtifactPath {
			backup = to
		}
		return rename(from, to)
	}
	link := manager.operations.link
	manager.operations.link = func(from, to string) error {
		if filepath.Base(to) == filepath.Base(bundleCommittedPath(workspace)) {
			if err := os.WriteFile(filepath.Join(backup, "Sales.tdsx"), []byte("saved"), 0o600); err != nil {
				return err
			}
		}
		return link(from, to)
	}
	result, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2"))
	if err != nil || !strings.Contains(strings.Join(result.Workbook.Warnings, " "), "cleanup is incomplete") {
		t.Errorf("committed cleanup: warnings=%v, err=%v", result.Workbook.Warnings, err)
	}
	assertFileContent(t, first.Datasources[0].CanonicalPath, "datasource-1-v2")
	assertFileContent(t, filepath.Join(backup, "Sales.tdsx"), "saved")
	if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err == nil || !strings.Contains(err.Error(), "recovery conflict") {
		t.Fatalf("restart discarded changed backup: %v", err)
	}
	assertFileContent(t, filepath.Join(backup, "Sales.tdsx"), "saved")
}

func TestWorkbookBundleRetainsSaveWhenRestoreFails(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	manager := NewWorkbookBundleManager(nil)
	first, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	item := first.Datasources[0]
	var backup string
	rename := manager.operations.rename
	manager.operations.rename = func(from, to string) error {
		if from == item.ArtifactPath {
			backup = to
			if err := os.WriteFile(item.CanonicalPath, []byte("saved"), 0o600); err != nil {
				return err
			}
		} else if from == backup {
			return errors.New("restore denied")
		}
		return rename(from, to)
	}
	_, err = manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2"))
	if err == nil || backup == "" || !strings.Contains(err.Error(), "restore denied") || !strings.Contains(err.Error(), filepath.Base(backup)) || strings.Contains(err.Error(), workspace) {
		t.Fatalf("failed restore = %v", err)
	}
	if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err == nil || !strings.Contains(err.Error(), "recovery conflict") {
		t.Fatalf("restart lost the conflict = %v", err)
	}
	assertFileContent(t, filepath.Join(backup, filepath.Base(item.CanonicalPath)), "saved")
	if _, err := os.Stat(bundleJournalPath(workspace)); err != nil {
		t.Fatalf("missing recovery journal: %v", err)
	}
}

func TestWorkbookBundleProtectsUnmanagedEntries(t *testing.T) {
	for _, kind := range []string{"workbook", "dependency"} {
		t.Run(kind, func(t *testing.T) {
			workspace := createDatasourceWorkspace(t)
			manager := NewWorkbookBundleManager(nil)
			initial, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
			if err != nil {
				t.Fatal(err)
			}
			refresh := validWorkbookBundle(t, workspace, "v2")
			dir := initial.Workbook.ArtifactPath
			if kind == "dependency" {
				dir = initial.Datasources[1].ArtifactPath
				refresh.Workbook.Overwrite = true
			}
			if err := os.WriteFile(filepath.Join(dir, "notes"), []byte("local"), 0o600); err != nil {
				t.Fatal(err)
			}
			if kind == "dependency" {
				m := refresh.Workbook.Metadata
				if _, id, err := PreviewDatasourceDependencies(t.Context(), workspace, m.SourceServerOrigin, m.SourceSiteLUID, m.PublishedDatasources); err == nil || id != "ds-2" || strings.Contains(err.Error(), "--overwrite") {
					t.Errorf("dependency preview = %q, %v", id, err)
				}
			}
			root := filepath.Join(workspace, "artifacts")
			before := previewTree(t, root)
			if _, err := manager.Pull(t.Context(), refresh); err == nil || !strings.Contains(err.Error(), "dirty") {
				t.Errorf("bundle conflict = %v", err)
			}
			if !maps.Equal(before, previewTree(t, root)) {
				t.Fatal("bundle changed artifacts")
			}
		})
	}
}

func TestWorkbookBundleCommitJournalFailure(t *testing.T) {
	for _, phase := range []string{"link", "sync"} {
		t.Run(phase, func(t *testing.T) {
			workspace := createDatasourceWorkspace(t)
			manager := NewWorkbookBundleManager(nil)
			first, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v1"))
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("injected journal failure")
			link, syncDir := manager.operations.link, manager.operations.syncDir
			manager.operations.link = func(from, to string) error {
				if phase == "link" && filepath.Base(to) == filepath.Base(bundleCommittedPath(workspace)) {
					return failure
				}
				return link(from, to)
			}
			manager.operations.syncDir = func(path string) error {
				if phase == "sync" {
					if _, err := os.Stat(filepath.Join(path, filepath.Base(bundleCommittedPath(workspace)))); err == nil {
						return failure
					}
				}
				return syncDir(path)
			}
			got, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2"))
			if !errors.Is(err, failure) {
				t.Fatalf("lost journal failure: %v", err)
			}
			if phase == "link" {
				if got.Workbook.ArtifactPath != "" || len(got.Datasources) != 0 {
					t.Fatalf("reported rolled-back bundle: %+v", got)
				}
				assertFileContent(t, first.Workbook.CanonicalPath, "workbook-v1")
				assertFileContent(t, first.Datasources[0].CanonicalPath, "datasource-1-v1")
				return
			}
			assertFileContent(t, first.Workbook.CanonicalPath, "workbook-v2")
			if _, err := os.Stat(bundleCommittedPath(workspace)); err != nil {
				t.Fatalf("committed journal unavailable for recovery: %v", err)
			}
			if got.Workbook.CanonicalPath != first.Workbook.CanonicalPath || len(got.Datasources) != 2 {
				t.Fatalf("missing installed bundle: %+v", got)
			}
			if err := recoverBundleTransaction(workspace, defaultDirectoryOperations()); err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, got.Workbook.CanonicalPath, "workbook-v2")
			assertFileContent(t, got.Datasources[0].CanonicalPath, "datasource-1-v2")
			assertFileContent(t, got.Datasources[1].CanonicalPath, "datasource-2-v2")
		})
	}
}
