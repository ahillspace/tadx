package artifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMovePreservesBothTreesOnFailedInstallVerification(t *testing.T) {
	for _, fault := range []string{"missing payload", "edited sidecar", "invalid metadata", "restore failed"} {
		t.Run(fault, func(t *testing.T) {
			_, _, source, destination, created := moveSnapshotFixture(t)
			request := MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
			before, err := Resolve(t.Context(), source.Root, request.Selector)
			if err != nil {
				t.Fatal(err)
			}
			operations := defaultMoveOperations()
			rename := operations.rename
			var retained, installed, changedTree string
			operations.rename = func(from, to string) error {
				switch {
				case strings.HasPrefix(filepath.Base(from), moveStagePrefix):
					installed = to
					var changeErr error
					switch fault {
					case "missing payload":
						changeErr = os.Remove(filepath.Join(from, filepath.Base(created.CanonicalPath)))
					case "invalid metadata":
						changeErr = os.WriteFile(filepath.Join(from, "metadata.json"), []byte("{"), 0o600)
					default:
						changeErr = os.WriteFile(filepath.Join(from, "view.md"), []byte("local edit"), 0o600)
					}
					if changeErr != nil {
						t.Fatal(changeErr)
					}
					changedTree, changeErr = artifactTreeFingerprint(t.Context(), from)
					if changeErr != nil {
						t.Fatal(changeErr)
					}
				case strings.HasPrefix(filepath.Base(from), moveSourcePrefix) && fault == "restore failed":
					retained = from
					return errors.New("source unavailable")
				}
				return rename(from, to)
			}
			_, err = moveWithOperations(t.Context(), request, operations)
			if err == nil || !strings.Contains(err.Error(), "verify installed destination") || !strings.Contains(err.Error(), before.Path) {
				t.Fatalf("expected verification failure identifying destination, got %v", err)
			}
			original := created.ArtifactPath
			if fault == "restore failed" {
				if retained == "" || !strings.Contains(err.Error(), filepath.Base(retained)) {
					t.Fatalf("expected retained source location, got %v", err)
				}
				original = retained
			}
			for path, want := range map[string]string{original: before.TreeFingerprint, installed: changedTree} {
				if got, err := artifactTreeFingerprint(t.Context(), path); err != nil || got != want {
					t.Errorf("tree at %s = %q, %v, want %q", path, got, err, want)
				}
			}
		})
	}
}

func TestMoveChecksRenamedDestinationIdentity(t *testing.T) {
	for _, site := range []string{"site-1", "site-2"} {
		t.Run(site, func(t *testing.T) {
			_, _, source, destination, created := moveSnapshotFixture(t)
			request := MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
			if _, err := PreviewMove(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			metadata := moveTestMetadata()
			metadata.Name = "Renamed"
			metadata.SourceSiteLUID = site
			other, err := NewWorkbookManager(nil).Pull(t.Context(), WorkbookPull{Workspace: destination.Root, Filename: "Renamed.twbx", PayloadPath: PayloadFile(t, []byte("other")), Metadata: metadata})
			if err != nil {
				t.Fatal(err)
			}
			_, previewErr := PreviewMove(t.Context(), request)
			_, moveErr := Move(t.Context(), request)
			if site == "site-1" {
				for _, err := range []error{previewErr, moveErr} {
					if err == nil || !strings.Contains(err.Error(), "source identity") {
						t.Fatalf("expected identity collision, got %v", err)
					}
				}
				if data, err := os.ReadFile(created.CanonicalPath); err != nil || string(data) != "move payload" {
					t.Fatalf("source payload = %q, %v", data, err)
				}
			} else if previewErr != nil || moveErr != nil {
				t.Fatalf("different site rejected: preview=%v move=%v", previewErr, moveErr)
			}
			if data, err := os.ReadFile(other.CanonicalPath); err != nil || string(data) != "other" {
				t.Fatalf("destination payload = %q, %v", data, err)
			}
		})
	}
}

func TestMoveRejectsRenamedDatasource(t *testing.T) {
	source := createMoveTestWorkspace(t, "source")
	destination := createMoveTestWorkspace(t, "destination")
	manager := NewDatasourceManager(nil)
	for _, root := range []string{source, destination} {
		name := "Original"
		if root == destination {
			name = "Renamed"
		}
		_, err := manager.Pull(t.Context(), DatasourcePull{Workspace: root, Filename: name + ".tds", PayloadPath: PayloadFile(t, []byte("payload")), Metadata: validDatasourceMetadata(name, "ds-1")})
		if err != nil {
			t.Fatal(err)
		}
	}
	request := MoveRequest{SourceWorkspace: source, DestinationWorkspace: destination, Selector: Selector{Kind: "datasource", LUID: "ds-1"}}
	_, previewErr := PreviewMove(t.Context(), request)
	_, moveErr := Move(t.Context(), request)
	for _, err := range []error{previewErr, moveErr} {
		if err == nil || !strings.Contains(err.Error(), "source identity") {
			t.Fatalf("expected identity collision, got %v", err)
		}
	}
	if _, err := Resolve(t.Context(), source, request.Selector); err != nil {
		t.Fatalf("source not preserved: %v", err)
	}
}

func TestMovePreservesInterruptedWorkbookReplacement(t *testing.T) {
	for _, site := range []string{"site-1", "site-2"} {
		t.Run(site, func(t *testing.T) {
			_, _, source, destination, created := moveSnapshotFixture(t)
			manager := NewWorkbookManager(nil)
			pull := func(name, id string) WorkbookPullResult {
				t.Helper()
				metadata := moveTestMetadata()
				metadata.Name, metadata.TableauID, metadata.SourceSiteLUID = name, id, site
				result, err := manager.Pull(t.Context(), WorkbookPull{Workspace: destination.Root, Filename: name + ".twbx", PayloadPath: PayloadFile(t, []byte(name)), Metadata: metadata})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			prior := pull("Earlier", "wb-1")
			stage, err := os.MkdirTemp(filepath.Dir(prior.ArtifactPath), stagePrefix)
			if err != nil {
				t.Fatal(err)
			}
			if err := copyManagedDirectory(t.Context(), created.ArtifactPath, stage); err != nil {
				t.Fatal(err)
			}
			var backup string
			ops := directoryOperations{rename: interruptReplacement(prior.ArtifactPath, &backup)}
			if _, err := replaceTestDirectory(t, stage, prior.ArtifactPath, ops); err == nil || backup == "" {
				t.Fatalf("expected interrupted replacement, got %v", err)
			}

			request := MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
			for _, move := range []func(context.Context, MoveRequest) (Item, error){PreviewMove, Move} {
				_, err := move(t.Context(), request)
				if site == "site-1" {
					if err == nil || !strings.Contains(err.Error(), "recover") {
						t.Errorf("expected recovery conflict, got %v", err)
					}
					checkMovePayload(t, created.CanonicalPath, "move payload")
				} else if err != nil {
					t.Fatalf("different site rejected: %v", err)
				}
				checkMovePayload(t, filepath.Join(backup, filepath.Base(prior.CanonicalPath)), "Earlier")
			}
			pull("Other", "wb-2")
			checkMovePayload(t, prior.CanonicalPath, "Earlier")
		})
	}
}

func TestMovePreservesInterruptedDatasourceReplacement(t *testing.T) {
	source, destination := createMoveTestWorkspace(t, "source"), createMoveTestWorkspace(t, "destination")
	input := func(root, name, id string) DatasourcePull {
		return DatasourcePull{Workspace: root, Filename: name + ".tds", PayloadPath: PayloadFile(t, []byte(name)), Metadata: validDatasourceMetadata(name, id)}
	}
	manager := NewDatasourceManager(nil)
	created, err := manager.Pull(t.Context(), input(source, "Incoming", "ds-1"))
	if err != nil {
		t.Fatal(err)
	}
	prior, err := manager.Pull(t.Context(), input(destination, "Earlier", "ds-1"))
	if err != nil {
		t.Fatal(err)
	}
	var backup string
	manager.operations.rename = interruptReplacement(prior.ArtifactPath, &backup)
	if _, err := manager.Pull(t.Context(), input(destination, "Replacement", "ds-1")); err == nil || !strings.HasSuffix(backup, datasourcePendingSuffix) {
		t.Fatalf("expected pending backup, got %v", err)
	}

	if _, err := NewDatasourceManager(nil).Pull(t.Context(), input(source, "Distinct", "ds-3")); err != nil {
		t.Fatal(err)
	}
	request := MoveRequest{SourceWorkspace: source, DestinationWorkspace: destination, Selector: Selector{Kind: "datasource", LUID: "ds-3"}}
	if _, err := Move(t.Context(), request); err != nil {
		t.Fatalf("different datasource rejected: %v", err)
	}
	request.Selector.LUID = "ds-1"
	for _, move := range []func(context.Context, MoveRequest) (Item, error){PreviewMove, Move} {
		if _, err := move(t.Context(), request); err == nil || !strings.Contains(err.Error(), "recover") {
			t.Errorf("expected recovery conflict, got %v", err)
		}
		checkMovePayload(t, created.CanonicalPath, "Incoming")
		checkMovePayload(t, filepath.Join(backup, filepath.Base(prior.CanonicalPath)), "Earlier")
	}
	if _, err := NewDatasourceManager(nil).Pull(t.Context(), input(destination, "Other", "ds-2")); err != nil {
		t.Fatal(err)
	}
	checkMovePayload(t, prior.CanonicalPath, "Earlier")
}

func interruptReplacement(target string, backup *string) func(string, string) error {
	return func(from, to string) error {
		if *backup != "" {
			return errors.New("interrupted install and rollback")
		}
		if from == target {
			*backup = to
		}
		return os.Rename(from, to)
	}
}

func checkMovePayload(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("payload at %s = %q, %v, want %q", path, got, err, want)
	}
}

func TestMovePreservesLateSourceSaveDuringInstallation(t *testing.T) {
	_, _, source, destination, created := moveSnapshotFixture(t)
	request := MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
	operations := defaultMoveOperations()
	rename := operations.rename
	var retained, installed string
	operations.rename = func(from, to string) error {
		if err := rename(from, to); err != nil {
			return err
		}
		if strings.HasPrefix(filepath.Base(to), moveSourcePrefix) {
			retained = to
		}
		if strings.HasPrefix(filepath.Base(from), moveStagePrefix) {
			installed = filepath.Join(to, filepath.Base(created.CanonicalPath))
			// Write the same file an editor opened before the source rename.
			return os.WriteFile(filepath.Join(retained, filepath.Base(created.CanonicalPath)), []byte("late save"), 0o600)
		}
		return nil
	}
	_, err := moveWithOperations(t.Context(), request, operations)
	if err == nil || !strings.Contains(err.Error(), "source artifact changed") {
		t.Errorf("expected source change error, got %v", err)
	}
	checkMovePayload(t, created.CanonicalPath, "late save")
	checkMovePayload(t, installed, "move payload")
}

func TestMoveChecksRenamedLineageIdentity(t *testing.T) {
	for _, site := range []string{"site-1", "site-2"} {
		t.Run(site, func(t *testing.T) {
			source, destination := newLineageWorkspace(t), newLineageWorkspace(t)
			original := pullSampleLineage(t, source)
			manager := NewLineageManager(nil)
			input := LineagePull{
				Workspace: destination,
				Metadata:  LineageMetadata{ResourceKind: "flow", Name: "Renamed", TableauID: "flow-1", MetadataID: "meta-flow", SourceServerOrigin: "https://tableau.example.com", SourceSiteLUID: site, SourceEnvironment: "dev"},
				Lineage:   LineageDocument{Complete: true, Direction: "both", Depth: 1, Nodes: []LineageNode{{MetadataID: "meta-flow", Kind: "flow", RESTLUID: "flow-1"}}},
			}
			other, err := manager.Pull(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			request := MoveRequest{SourceWorkspace: source, DestinationWorkspace: destination, Selector: Selector{Path: original.Path}}
			_, previewErr := PreviewMove(t.Context(), request)
			_, moveErr := Move(t.Context(), request)
			if site == "site-1" {
				for _, err := range []error{previewErr, moveErr} {
					if err == nil || !strings.Contains(err.Error(), "source identity") {
						t.Errorf("expected identity collision, got %v", err)
					}
				}
				if _, err := Resolve(t.Context(), source, request.Selector); err != nil {
					t.Errorf("source not preserved: %v", err)
				}
			} else if previewErr != nil || moveErr != nil {
				t.Fatalf("different site rejected: preview=%v move=%v", previewErr, moveErr)
			}
			if refreshed, err := manager.Pull(t.Context(), input); err != nil || refreshed.Path != other.Path {
				t.Fatalf("refresh destination: path=%q error=%v", refreshed.Path, err)
			}
		})
	}
}
