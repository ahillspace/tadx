//go:build unix

package artifact

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMovePreservesPermissionsUnderRestrictiveUmask(t *testing.T) {
	if os.Getenv("TADX_MOVE_UMASK_CHILD") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMovePreservesPermissionsUnderRestrictiveUmask$")
		cmd.Env = append(os.Environ(), "TADX_MOVE_UMASK_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child move: %v\n%s", err, out)
		}
		return
	}
	syscall.Umask(0o077)
	_, _, source, destination, created := moveSnapshotFixture(t)
	notes := filepath.Join(created.ArtifactPath, "notes.md")
	if err := os.WriteFile(notes, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(notes, 0o664); err != nil {
		t.Fatal(err)
	}
	request := MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, Selector: Selector{Kind: "workbook", LUID: "wb-1"}}
	preview, err := PreviewMove(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := Move(t.Context(), request)
	if err != nil || moved.TreeFingerprint != preview.TreeFingerprint {
		t.Fatalf("move changed preview snapshot: %v", err)
	}
	target := filepath.Join(destination.Root, filepath.FromSlash(moved.Path), "notes.md")
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o664 {
		t.Fatalf("sidecar permissions: %v, %v", info, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "notes" {
		t.Fatalf("sidecar = %q, %v", data, err)
	}
}
