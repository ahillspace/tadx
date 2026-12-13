//go:build !windows

package desktopdirectory

import "os"

func privateTempFile(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".tadx-install-*")
}
