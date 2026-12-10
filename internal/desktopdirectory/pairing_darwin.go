package desktopdirectory

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

func approveConnection(ctx context.Context, code string) error {
	const dialog = `on run argv
        activate
        set answer to display dialog ("Connect the Tableau pane showing " & (item 1 of argv) & "?" & return & return & "Choose Connect only if you see this code in Tableau Desktop.") with title "TADX Workspace Extension" buttons {"Cancel", "Connect"} default button "Cancel" giving up after 120
        if gave up of answer then return "Cancel"
        return button returned of answer
    end run`
	result, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", dialog, code).Output()
	if err != nil {
		return errors.New("The Mac connection request closed. Try again or use the command below to connect.")
	}
	if strings.TrimSpace(string(result)) != "Connect" {
		return errors.New("Connection canceled.")
	}
	return nil
}
