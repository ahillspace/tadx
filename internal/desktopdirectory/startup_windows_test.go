package desktopdirectory

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func TestWindowsStartupEntryInDisposableUserKey(t *testing.T) {
	testKey := fmt.Sprintf(`Software\TADX-test-directory-%d`, time.Now().UnixNano())
	key, opened, err := registry.CreateKey(registry.CURRENT_USER, testKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	if opened {
		key.Close()
		t.Fatal("disposable registry key already exists")
	}
	defer func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, testKey); err != nil {
			t.Error(err)
		}
	}()
	defer key.Close()

	executable := `C:\Program Files\Tableau Tools\tadx.exe`
	value, err := startupCommand(executable)
	if err != nil {
		t.Fatal(err)
	}
	args, err := windows.DecomposeCommandLine(value)
	if err != nil || !reflect.DeepEqual(args, []string{executable, "desktop", "serve"}) {
		t.Fatalf("Windows decoded %v: %v", args, err)
	}
	if _, err := startupCommand(`C:\Tools\has"quote.exe`); err == nil {
		t.Fatal("accepted a quoted path")
	}
	if added, err := setRunEntry(key, extensionName, true, value); !added || err != nil {
		t.Fatalf("new entry: %v %v", added, err)
	}
	if added, err := setRunEntry(key, extensionName, true, value); added || err != nil {
		t.Fatalf("identical entry: %v %v", added, err)
	}
	if _, err := setRunEntry(key, extensionName, false, value); err != nil {
		t.Fatal(err)
	}
	if _, _, err := key.GetStringValue(extensionName); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("entry still exists: %v", err)
	}
	for _, kind := range []string{"string", "expand"} {
		if kind == "expand" {
			err = key.SetExpandStringValue(extensionName, value)
		} else {
			err = key.SetStringValue(extensionName, "another app")
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, enable := range []bool{true, false} {
			if _, err := setRunEntry(key, extensionName, enable, value); err == nil {
				t.Fatal("changed foreign " + kind + " value")
			}
		}
	}
}
