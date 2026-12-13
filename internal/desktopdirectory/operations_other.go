//go:build !darwin && !windows

package desktopdirectory

import "errors"

func hostOpen(action, target string) (string, error) {
	return "", errors.New("Tableau Desktop file and browser actions require Windows or macOS")
}
