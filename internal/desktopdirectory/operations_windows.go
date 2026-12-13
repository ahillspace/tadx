package desktopdirectory

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func hostOpen(action, target string) (string, error) {
	if action == "openWorkbook" {
		cmd, err := workbookCommand(target)
		if err != nil {
			return "", err
		}
		if err := cmd.Start(); err != nil {
			return "", errors.New("Windows could not launch Tableau Desktop for this workbook.")
		}
		go func() { _ = cmd.Wait() }()
		return "Sent the workbook to Tableau Desktop.", nil
	}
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

func workbookCommand(target string) (*exec.Cmd, error) {
	class := "Tableau.Workbook.2"
	if strings.EqualFold(filepath.Ext(target), ".twbx") {
		class = "Tableau.PackagedWorkbook.2"
	}
	key, err := registry.OpenKey(registry.CLASSES_ROOT, class+`\shell\open\command`, registry.QUERY_VALUE)
	if err != nil {
		return nil, errors.New("Windows could not find Tableau Desktop for this workbook type.")
	}
	defer key.Close()
	line, _, err := key.GetStringValue("")
	if err != nil {
		return nil, errors.New("Windows could not locate the application that opens this workbook.")
	}
	args, err := windows.DecomposeCommandLine(line)
	if err != nil || len(args) == 0 || !filepath.IsAbs(args[0]) || !strings.EqualFold(filepath.Base(args[0]), "tableau.exe") {
		return nil, errors.New("Windows could not locate Tableau Desktop for this workbook.")
	}
	// Launch Desktop with one document argument. Never execute the registry command as a shell expression.
	return exec.Command(args[0], target), nil
}
