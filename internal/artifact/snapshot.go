package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Managed artifacts are flat. Only a sidecar declared by the existing
// metadata belongs to the artifact being replaced.
func managedArtifactFiles(canonical, sidecar string) []string {
	files := []string{"metadata.json", "view.md", filepath.Base(canonical)}
	if sidecar != "" {
		files = append(files, sidecar)
	}
	return files
}

// Capture local additions in the same walk used to verify the replacement.
func pullSnapshot(ctx context.Context, canonical, sidecar, baseline string) (tree string, dirty bool, err error) {
	files := managedArtifactFiles(canonical, sidecar)
	tree, current, err := artifactSnapshotFingerprints(ctx, filepath.Dir(canonical), canonical, 0, func(name string, isDir bool) {
		if isDir || !slices.Contains(files, name) {
			dirty = true
		}
	})
	return tree, dirty || current != baseline, err
}

// Preview and displaced datasource checks need no tree digest. Inspect names
// without reading the contents of unrelated files or descending into directories.
func pullDirty(ctx context.Context, canonical, sidecar, baseline string) (bool, error) {
	current, err := fingerprintFile(ctx, canonical)
	if err != nil {
		return false, err
	}
	if current != baseline {
		return true, nil
	}
	entries, err := os.ReadDir(filepath.Dir(canonical))
	if err != nil {
		return false, err
	}
	files := managedArtifactFiles(canonical, sidecar)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !slices.Contains(files, entry.Name()) {
			return true, nil
		}
	}
	return false, nil
}

func artifactTreeFingerprint(ctx context.Context, root string) (string, error) {
	tree, _, err := artifactSnapshotFingerprints(ctx, root, "", 0, nil)
	return tree, err
}

// verifyPullSnapshot checks the tree captured with a pull's dirty check.
// The path may be a temporary backup, so callers report the live destination.
func verifyPullSnapshot(ctx context.Context, path, original string) error {
	actual, err := artifactTreeFingerprint(ctx, path)
	if err != nil {
		return fmt.Errorf("inspect existing artifact: %w", err)
	}
	if actual != original {
		return errors.New("artifact changed during pull; review local changes before retrying")
	}
	return nil
}

// artifactSnapshotFingerprints feeds the canonical file into both digests in
// the same read. The tree digest retains its existing byte-for-byte format.
func artifactSnapshotFingerprints(ctx context.Context, root, canonical string, maxEntries int, observe func(string, bool)) (string, string, error) {
	digest := sha256.New()
	canonicalDigest := sha256.New()
	canonicalFound := false
	var canonicalInfo os.FileInfo
	var canonicalErr error
	if canonical != "" {
		canonicalInfo, canonicalErr = canonicalPayloadInfo(canonical)
		if canonicalErr != nil && !errors.Is(canonicalErr, os.ErrNotExist) {
			return "", "", canonicalErr
		}
	}
	copyBuffer := make([]byte, 32*1024)
	err := walkArtifactTree(ctx, root, maxEntries, func(path string, entry os.DirEntry, name string) error {
		if observe != nil {
			observe(name, entry.IsDir())
		}
		if err := binary.Write(digest, binary.BigEndian, uint64(len(name))); err != nil {
			return err
		}
		_, _ = io.WriteString(digest, name)
		if entry.IsDir() {
			_, _ = digest.Write([]byte{'d'})
			return nil
		}
		_, _ = digest.Write([]byte{'f'})
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return err
		}
		if err := binary.Write(digest, binary.BigEndian, uint64(info.Size())); err != nil {
			_ = file.Close()
			return err
		}
		if err := binary.Write(digest, binary.BigEndian, uint32(info.Mode().Perm())); err != nil {
			_ = file.Close()
			return err
		}
		var writer io.Writer = digest
		if !canonicalFound && canonicalInfo != nil && os.SameFile(info, canonicalInfo) {
			canonicalFound = true
			writer = io.MultiWriter(digest, canonicalDigest)
		}
		copied, copyErr := io.CopyBuffer(writer, &contextReader{ctx: ctx, reader: file}, copyBuffer)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if copied != info.Size() {
			return errors.New("artifact file changed while its snapshot was read")
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	tree := "sha256:" + hex.EncodeToString(digest.Sum(nil))
	if canonicalErr != nil {
		return tree, "", canonicalErr
	}
	if canonical != "" && !canonicalFound {
		return "", "", errors.New("canonical artifact payload changed while its snapshot was read")
	}
	current := ""
	if canonicalFound {
		current = "sha256:" + hex.EncodeToString(canonicalDigest.Sum(nil))
	}
	return tree, current, nil
}

func canonicalPayloadInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("canonical artifact payload must not be a symbolic link")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("canonical artifact payload must be a regular file")
	}
	return info, nil
}

func walkArtifactTree(ctx context.Context, root string, maxEntries int, visit func(string, os.DirEntry, string) error) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("artifact snapshot root must be a real directory, not a symbolic link")
	}
	// WalkDir's lexical depth-first order is deterministic, so each entry can
	// be hashed immediately without retaining a complete tree index.
	entries := 0
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		entries++
		if maxEntries > 0 && entries > maxEntries {
			return fmt.Errorf("artifact move preview exceeds %d entries", maxEntries)
		}
		if path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("artifact entry %q must not be a symbolic link", entry.Name())
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("artifact entry %q must be a regular file", entry.Name())
		}
		relative, err := filepath.Rel(root, path)
		if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return errors.New("artifact snapshot path escapes its root")
		}
		if visit != nil {
			return visit(path, entry, filepath.ToSlash(relative))
		}
		return nil
	})
}

func sameArtifactSnapshot(left, right Item) bool {
	return left.Kind == right.Kind &&
		left.LUID == right.LUID &&
		left.Name == right.Name &&
		left.State == right.State &&
		left.ServerOrigin == right.ServerOrigin &&
		left.SiteLUID == right.SiteLUID &&
		left.BaselineFingerprint == right.BaselineFingerprint &&
		left.CurrentFingerprint == right.CurrentFingerprint &&
		left.TreeFingerprint != "" &&
		left.TreeFingerprint == right.TreeFingerprint
}
