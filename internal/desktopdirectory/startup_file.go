package desktopdirectory

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/ahillspace/tadx/internal/fsreplace"
)

func stagePrivateFile(dir string, data []byte) (string, error) {
	f, err := privateTempFile(dir)
	if err != nil {
		return "", err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}

// Link only a fully written file into the installation. If a file with the
// same destination appears concurrently, it wins and is left untouched.
func writeNewFile(target string, data []byte) error {
	name, err := stagePrivateFile(filepath.Dir(target), data)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if err = os.Link(name, target); err != nil {
		return err
	}
	return fsreplace.SyncDir(filepath.Dir(target))
}
