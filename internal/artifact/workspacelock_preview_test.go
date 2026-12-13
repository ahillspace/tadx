package artifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewWorkspaceSnapshotScopesRecoveryEntries(t *testing.T) {
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{"workbook/.tadx-workbook-stage-a", true},
		{"datasource/.tadx-datasource-stage-a", true},
		{"workbook/.tadx-workbook-backup-a", true},
		{"workbook/content/.tadx-delete-a", true},
		{"flow/.tadx-workbook-backup-a", false},
		{"lineage/workbook/.tadx-workbook-stage-a", false},
		{"lineage/flow/.tadx-move-source-a", false},
		{".tadx-delete-a", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			root := t.TempDir()
			entry := filepath.Join(root, "artifacts", filepath.FromSlash(tc.path))
			if err := os.MkdirAll(entry, 0700); err != nil {
				t.Fatal(err)
			}
			err := PreviewWorkspaceSnapshot(t.Context(), root)
			if tc.allowed && err != nil || !tc.allowed && (err == nil || !strings.Contains(err.Error(), "artifacts/"+tc.path)) {
				t.Fatalf("allowed=%v, error=%v", tc.allowed, err)
			}
			if _, err := os.Stat(entry); err != nil {
				t.Fatalf("preview changed recovery entry: %v", err)
			}
		})
	}
}

func TestPreviewWorkspaceSnapshotRequiresManagedDirectories(t *testing.T) {
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{"artifacts", false},
		{"artifacts/workbook", false},
		{"artifacts/lineage", false},
		{"artifacts/lineage/flow", false},
		{"artifacts/notes.txt", true},
		{"artifacts/lineage/notes.txt", true},
		{"artifacts/workbook/content/flow", true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("content"), 0600); err != nil {
				t.Fatal(err)
			}
			err := PreviewWorkspaceSnapshot(t.Context(), root)
			if tc.allowed && err != nil || !tc.allowed && (err == nil || !strings.Contains(err.Error(), "real directory")) {
				t.Fatalf("allowed=%v, error=%v", tc.allowed, err)
			}
		})
	}
}
