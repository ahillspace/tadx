//go:build windows

package fsreplace

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// retryLimit bounds how long a rename waits for other handles to close.
const retryLimit = 2 * time.Second

// Rename renames from to to.
//
// os.Rename uses MoveFileEx with MOVEFILE_REPLACE_EXISTING, which fails with
// ERROR_ACCESS_DENIED or ERROR_SHARING_VIOLATION while any other handle to the
// destination file, or to a file inside a directory being renamed, is open.
// Concurrent TADX processes read local state outside the writer's lock, and
// antivirus and indexing services open newly written files briefly. Callers
// hold the lock that serializes their writers, and a failed rename leaves both
// paths unchanged, so retrying cannot reorder or duplicate updates. A handle
// that outlasts the bound still fails the rename.
func Rename(from, to string) error {
	return retrySharing(func() error { return os.Rename(from, to) })
}

// RenameStaged moves a staged entry to a destination expected to be vacant.
// Windows allows os.Rename to replace a file with a directory. Omit the
// replacement flag so a file created after the last check survives the move.
func RenameStaged(from, to string) error {
	source, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	target, err := windows.UTF16PtrFromString(to)
	if err == nil {
		err = retrySharing(func() error { return windows.MoveFileEx(source, target, 0) })
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// CrossDevice reports whether err is a rename that failed because its paths
// are on different volumes.
func CrossDevice(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE)
}

// RenameIn renames from to to within root, with the same bounded retry as
// Rename, for writers that confine every path to an opened directory.
func RenameIn(root *os.Root, from, to string) error {
	return retrySharing(func() error { return root.Rename(from, to) })
}

func retrySharing(rename func() error) error {
	deadline := time.Now().Add(retryLimit)
	delay := time.Millisecond
	for {
		err := rename()
		transient := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
		if !transient || time.Now().Add(delay).After(deadline) {
			return err
		}
		time.Sleep(delay)
		delay = min(2*delay, 100*time.Millisecond)
	}
}

// SyncDir is a no-op on Windows. NTFS orders directory metadata changes
// (creations and renames) through its journal, and the Win32 FlushFileBuffers
// call is not supported on directory handles opened by the standard library.
// Writers still flush each staged file before renaming it into place.
func SyncDir(string) error { return nil }
