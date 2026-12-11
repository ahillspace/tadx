package artifact_test

import (
	"context"
	"errors"
	"syscall"
	"testing"

	"github.com/ahillspace/tadx/internal/artifact"
)

type cancelOnPayloadRead struct {
	context.Context
	cancel context.CancelFunc
	fd     int
}

func (c cancelOnPayloadRead) Err() error {
	var event [syscall.SizeofInotifyEvent]byte
	if n, _ := syscall.Read(c.fd, event[:]); n > 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestInventoryCanceledDuringPayloadRead(t *testing.T) {
	root := createWorkspace(t)
	created, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
		Workspace: root, Filename: "Finance.twb", PayloadPath: artifact.PayloadFile(t, []byte("remote")), Metadata: validMetadata("Finance", "wb-1"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cancel on the next context check after an actual payload read, without
	// relying on a timer or a particular number of metadata checks.
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, created.CanonicalPath, syscall.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	page, err := artifact.Inventory(cancelOnPayloadRead{ctx, cancel, fd}, root, artifact.InventoryOptions{Limit: 1})
	if !errors.Is(err, context.Canceled) || page.ScanComplete || page.Invalid != 0 {
		t.Fatalf("interrupted inventory returned page=%+v err=%v", page, err)
	}
}
