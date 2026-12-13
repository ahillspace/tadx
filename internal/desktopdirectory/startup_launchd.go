//go:build !windows

package desktopdirectory

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const agentLabel = "org.tadx.desktop.directory"

func launchAgentData(executable string) ([]byte, error) {
	if !filepath.IsAbs(executable) || !utf8.ValidString(executable) || strings.ContainsAny(executable, "\x00\r\n") {
		return nil, errors.New("invalid executable location for the Desktop login agent")
	}
	var quoted bytes.Buffer
	if err := xml.EscapeText(&quoted, []byte(executable)); err != nil {
		return nil, err
	}
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + agentLabel + `</string>
  <key>ProgramArguments</key>
  <array><string>` + quoted.String() + `</string><string>desktop</string><string>serve</string></array>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
`), nil
}

func ownedAgentFile(file string, expected []byte) (bool, error) {
	info, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode().IsRegular() && info.Size() == int64(len(expected)) {
		got, err := os.ReadFile(file)
		if err != nil {
			return false, err
		}
		if bytes.Equal(got, expected) {
			return true, nil
		}
	}
	return false, errors.New("a different file occupies the Desktop launch agent location")
}

func configureLaunchAgent(ctx context.Context, enable bool, executable, file, domain string, run func(context.Context, ...string) ([]byte, error)) error {
	data, err := launchAgentData(executable)
	if err != nil {
		return err
	}
	exists, err := ownedAgentFile(file, data)
	if err != nil {
		return err
	}
	service := domain + "/" + agentLabel
	out, err := run(ctx, "print", service)
	loaded := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect the Desktop launch agent: %w", err)
	}
	if loaded {
		// launchctl can already have bootstrapped the same label from a different
		// plist. Never start or stop such a job.
		var ownedProgram, ownedFile bool
		for line := range strings.SplitSeq(string(out), "\n") {
			switch strings.TrimSpace(line) {
			case "program = " + executable:
				ownedProgram = true
			case "path = " + file:
				ownedFile = true
			}
		}
		if !ownedFile || !ownedProgram {
			return errors.New("another launch agent uses the Desktop service label")
		}
	}
	if !enable {
		if loaded {
			if _, err := run(ctx, "bootout", service); err != nil {
				return fmt.Errorf("stop the Desktop launch agent: %w", err)
			}
		}
		if exists {
			if _, err := ownedAgentFile(file, data); err != nil {
				return err
			}
			if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	if !exists {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return err
		}
		if err := writeNewFile(file, data); err != nil {
			return err
		}
	}
	if loaded {
		// Without -k, kickstart starts an idle job and leaves a running one alone.
		_, err = run(ctx, "kickstart", service)
	} else {
		_, err = run(ctx, "bootstrap", domain, file)
	}
	if err == nil {
		return nil
	}
	if !exists {
		// A failed bootstrap must not silently install a broken login item.
		owned, checkErr := ownedAgentFile(file, data)
		if checkErr != nil {
			return errors.Join(err, checkErr)
		}
		if owned {
			return errors.Join(err, os.Remove(file))
		}
	}
	return fmt.Errorf("start the Desktop launch agent: %w", err)
}

func prepareStartupConsole() {}
