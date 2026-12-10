package desktopdirectory

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func hostOpen(action, target string) (string, error) {
	var args *uint16
	message := "Opened the selected location."
	if action != "openRemote" {
		dir, err := windows.GetWindowsDirectory()
		if err != nil {
			return "", errors.New("File Explorer is unavailable")
		}
		// Native Windows paths cannot contain a quote. Pass the file as a
		// selected item in Explorer, never as a document to ShellExecute.
		argument := `"` + target + `"`
		if action != "reveal" {
			argument = "/select," + argument
			message = "Selected the file in File Explorer. Its Preview pane shows formats with an installed preview handler."
		}
		args, err = windows.UTF16PtrFromString(argument)
		if err != nil {
			return "", errors.New("invalid file location")
		}
		target = filepath.Join(dir, "explorer.exe")
	}
	location, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return "", errors.New("invalid location")
	}
	verb, _ := windows.UTF16PtrFromString("open")
	if err := windows.ShellExecute(0, verb, location, args, nil, windows.SW_SHOWNORMAL); err != nil {
		return "", errors.New("Windows could not open the selected location")
	}
	return message, nil
}
