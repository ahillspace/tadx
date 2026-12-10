package desktopdirectory

import (
	"os"
	"path/filepath"
)

// Link only a fully written file into the installation. If a file with the
// same destination appears concurrently, it wins and is left untouched.
func writeNewFile(target string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(target), ".tadx-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(f.Name(), target)
}
