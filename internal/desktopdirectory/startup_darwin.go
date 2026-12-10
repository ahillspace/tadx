package desktopdirectory

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
)

func configureStartup(ctx context.Context, enable bool, executable string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	file := filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist")
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	return configureLaunchAgent(ctx, enable, executable, file, domain, func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "/bin/launchctl", args...)
		b, err := cmd.Output()
		var exit *exec.ExitError
		if args[0] == "print" && errors.As(err, &exit) && exit.ExitCode() == 113 {
			return nil, fs.ErrNotExist
		}
		// launchctl print can include inherited environment data. Only inspect its
		// output in-process and return the command's exit status on failure.
		return b, err
	})
}
