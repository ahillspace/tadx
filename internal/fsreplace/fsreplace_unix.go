//go:build unix

package fsreplace

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// Rename renames from to to. POSIX rename replaces an existing destination
// atomically even while other descriptors keep it open, so it never retries.
func Rename(from, to string) error {
	return os.Rename(from, to)
}

// RenameStaged moves a staged entry to a destination expected to be vacant.
// POSIX already forbids replacing a file with a directory.
func RenameStaged(from, to string) error {
	return os.Rename(from, to)
}

// CrossDevice reports whether err is a rename that failed because its paths
// are on different filesystems.
func CrossDevice(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

// RenameIn renames from to to within root, which confines both paths to an
// opened directory. Like Rename, it never retries.
func RenameIn(root *os.Root, from, to string) error {
	return root.Rename(from, to)
}

// SyncDir flushes a directory's own metadata (its entry list) to stable
// storage so that renames and creations within it survive power loss.
// Filesystems that cannot sync a directory report EINVAL or ENOTSUP; those
// provide no stronger guarantee to wait for, so SyncDir accepts them.
func SyncDir(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for fsync %q: %w", path, err)
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOTSUP) {
		return fmt.Errorf("fsync directory %q: %w", path, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close directory after fsync %q: %w", path, closeErr)
	}
	return nil
}
