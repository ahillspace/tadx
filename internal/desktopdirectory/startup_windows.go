package desktopdirectory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runRegistryPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	legacyRunValue  = "TADX Tableau Desktop Directory"
)

func startupCommand(executable string) (string, error) {
	if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\x00\r\n\"") {
		return "", errors.New("invalid executable location for Desktop login startup")
	}
	value := windows.ComposeCommandLine([]string{executable, "desktop", "serve"})
	utf16, err := windows.UTF16FromString(value)
	if err != nil {
		return "", err
	}
	// The Windows Run key accepts at most 260 characters, excluding the terminator.
	if len(utf16)-1 > 260 {
		return "", errors.New("the executable path exceeds the Windows login command length")
	}
	return value, nil
}

// Set or remove only the expected named value. The installer holds its
// per-user state lock across this operation and records the original path.
func setRunEntry(key registry.Key, name string, enable bool, value string) (created bool, err error) {
	got, typ, err := key.GetStringValue(name)
	switch {
	case errors.Is(err, registry.ErrNotExist):
		if !enable {
			return false, nil
		}
		if err := key.SetStringValue(name, value); err != nil {
			return false, err
		}
		return true, nil
	case errors.Is(err, registry.ErrUnexpectedType):
		return false, errors.New("a different registry value uses the Desktop startup name")
	case err != nil:
		return false, err
	case typ != registry.SZ || got != value:
		return false, errors.New("a different registry value uses the Desktop startup name")
	case !enable:
		return false, key.DeleteValue(name)
	default:
		return false, nil
	}
}

func configureStartup(ctx context.Context, enable bool, i installation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	value, err := startupCommand(i.Executable)
	if err != nil {
		return err
	}
	const access = registry.QUERY_VALUE | registry.SET_VALUE
	key, err := registry.OpenKey(registry.CURRENT_USER, runRegistryPath, access)
	if errors.Is(err, registry.ErrNotExist) {
		if !enable {
			return nil
		}
		key, _, err = registry.CreateKey(registry.CURRENT_USER, runRegistryPath, access)
	}
	if err != nil {
		return fmt.Errorf("open the current user's login entries: %w", err)
	}
	defer key.Close()
	name := extensionName
	if i.Manifest == legacyManifestName {
		name = legacyRunValue
	}
	created, err := setRunEntry(key, name, enable, value)
	if err != nil || !enable {
		return err
	}

	// Run directly under this user's account. The service lifetime is independent
	// of this installer and the installation marker controls its shutdown.
	cmd := exec.Command(i.Executable, "desktop", "serve")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		if created {
			_, removeErr := setRunEntry(key, name, false, value)
			return errors.Join(err, removeErr)
		}
		return err
	}
	return cmd.Process.Release()
}

// Explorer may allocate a console for a console-subsystem program at login.
// Detach only when this helper is its sole client, leaving ordinary shared
// interactive terminals available when the author runs the service manually.
func prepareStartupConsole() {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	var pid uint32
	count, _, _ := kernel.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pid)), 1)
	if count == 1 && pid == uint32(os.Getpid()) {
		kernel.NewProc("FreeConsole").Call()
	}
}
