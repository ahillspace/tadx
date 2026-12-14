package desktopdirectory

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func documentsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	profile, err := windows.GetCurrentProcessToken().GetUserProfileDirectory()
	if err != nil {
		return "", err
	}
	// An isolated USERPROFILE must never install into the signed-in user's
	// Documents folder. For the active profile, follow Windows redirection.
	if !strings.EqualFold(filepath.Clean(home), filepath.Clean(profile)) {
		return filepath.Join(home, "Documents"), nil
	}
	return windows.KnownFolderPath(windows.FOLDERID_Documents, 0)
}
