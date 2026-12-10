//go:build !darwin && !windows

package desktopdirectory

import (
	"context"
	"errors"
)

func approveConnection(context.Context, string) error {
	return errors.New("The connection dialog is available on Windows and macOS. Use the command below to connect.")
}
