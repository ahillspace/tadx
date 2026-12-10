//go:build !darwin && !windows

package desktopdirectory

import (
	"context"
	"errors"
)

func configureStartup(context.Context, bool, installation) error {
	return errors.New("Desktop login startup is available on macOS and Windows")
}
