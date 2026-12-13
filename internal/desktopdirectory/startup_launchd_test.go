//go:build !windows

package desktopdirectory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchAgentRegistrationOwnsOnlyItsFileAndService(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "LaunchAgents", agentLabel+".plist")
	executable := filepath.Join(dir, "App & Tools", "tadx")
	var loaded bool
	var calls []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "print":
			if !loaded {
				return nil, fs.ErrNotExist
			}
			return []byte(fmt.Sprintf("summary {\n  path = %s\n  program = %s\n}\n", file, executable)), nil
		case "bootstrap":
			loaded = true
		case "bootout":
			loaded = false
		case "kickstart":
		default:
			t.Fatalf("unexpected launchctl call %v", args)
		}
		return nil, nil
	}
	setup := func(enable bool) error {
		return configureLaunchAgent(t.Context(), enable, executable, file, "gui/501", run)
	}
	if err := setup(true); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil || !bytes.Contains(b, []byte("App &amp; Tools")) || !strings.Contains(string(b), "<key>RunAtLoad</key><true/>") {
		t.Fatalf("plist: %s %v", b, err)
	}
	if err := setup(true); err != nil {
		t.Fatal(err)
	}
	if strings.Count(strings.Join(calls, " "), "bootstrap") != 1 {
		t.Fatalf("reloaded a live agent %q", calls)
	}
	original := append([]byte{}, b...)
	if err := os.WriteFile(file, []byte("some other service"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := setup(false); err == nil {
		t.Fatal("removed another registration")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "some other service" || !loaded {
		t.Fatalf("foreign registration changed: %q %v", got, err)
	}
	if err := setup(true); err == nil {
		t.Fatal("overwrote another registration")
	}
	if err := os.WriteFile(file, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setup(false); err != nil {
		t.Fatal(err)
	}
	if loaded {
		t.Fatal("owned launch agent still loaded")
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("file remains: %v", err)
	}
	if err := setup(false); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchAgentRejectsForeignLoadedLabelAndRollsBackFailedBootstrap(t *testing.T) {
	file := filepath.Join(t.TempDir(), "LaunchAgents", agentLabel+".plist")
	run := func(context.Context, ...string) ([]byte, error) {
		return []byte("path = /another/registration.plist\n"), nil
	}
	if err := configureLaunchAgent(t.Context(), true, "/applications/tadx", file, "gui/501", run); err == nil {
		t.Fatal("replaced loaded service")
	}
	run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "print" {
			return nil, fs.ErrNotExist
		}
		return nil, errors.New("bootstrap failed")
	}
	if err := configureLaunchAgent(t.Context(), true, "/applications/tadx", file, "gui/501", run); err == nil {
		t.Fatal("ignored bootstrap failure")
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("orphaned login agent on failed install: %v", err)
	}
}
