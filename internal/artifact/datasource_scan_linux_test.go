package artifact

import (
	"encoding/binary"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDatasourceDiscoveryReadsUnrelatedMetadataOnce(t *testing.T) {
	workspace := createDatasourceWorkspace(t)
	// Watch an unrelated artifact so target fingerprinting and journal checks
	// cannot be mistaken for discovery reads.
	canonical := createPreviewArtifact(t, PullPreview{Workspace: workspace, Kind: "datasource", Name: "Other", LUID: "other", ServerOrigin: "https://tableau.example.com", SiteLUID: "site-1"})
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	defer syscall.Close(fd)
	// Interleaved closes prevent the kernel from merging consecutive opens.
	if _, err := syscall.InotifyAddWatch(fd, filepath.Join(filepath.Dir(canonical), "metadata.json"), syscall.IN_OPEN|syscall.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	check := func(operation string) {
		t.Helper()
		var buf [4096]byte
		n, err := syscall.Read(fd, buf[:])
		if err != nil {
			t.Fatal(err)
		}
		opens := 0
		for offset := 0; offset < n; offset += syscall.SizeofInotifyEvent {
			if binary.NativeEndian.Uint32(buf[offset+4:])&syscall.IN_OPEN != 0 {
				opens++
			}
		}
		if opens != 1 {
			t.Errorf("%s opened unrelated metadata %d times, want once", operation, opens)
		}
	}

	input := validWorkbookBundle(t, workspace, "v1")
	if _, err := NewDatasourceManager(nil).Pull(t.Context(), input.Datasources[0]); err != nil {
		t.Fatal(err)
	}
	check("standalone pull")
	metadata := input.Workbook.Metadata
	if _, _, err := PreviewDatasourceDependencies(t.Context(), workspace, metadata.SourceServerOrigin, metadata.SourceSiteLUID, metadata.PublishedDatasources); err != nil {
		t.Fatal(err)
	}
	check("dependency preview")
	manager := NewWorkbookBundleManager(nil)
	if _, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v2")); err != nil {
		t.Fatal(err)
	}
	check("bundle pull")
	if _, err := manager.Pull(t.Context(), validWorkbookBundle(t, workspace, "v3")); err != nil {
		t.Fatal(err)
	}
	check("bundle refresh")
}
