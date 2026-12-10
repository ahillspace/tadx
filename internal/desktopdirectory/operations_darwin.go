package desktopdirectory

import (
	"errors"
	"os/exec"
)

func hostOpen(action, target string) (string, error) {
	if action == "reveal" || action == "openRemote" {
		args := []string{target}
		if action == "reveal" {
			args = []string{"-a", "/System/Library/CoreServices/Finder.app", target}
		}
		if err := exec.Command("/usr/bin/open", args...).Run(); err != nil {
			return "", errors.New("macOS could not open the selected location")
		}
		return "Opened the selected location.", nil
	}
	// Quick Look selects a preview provider. Opening the file by association
	// could import its content into the user's open workbook.
	cmd := exec.Command("/usr/bin/qlmanage", "-p", target)
	if err := cmd.Start(); err != nil {
		return "", errors.New("Quick Look is unavailable")
	}
	go func() { _ = cmd.Wait() }()
	return "Opened the file in Quick Look. Preview availability depends on its file type.", nil
}
