package artifact

import (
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
