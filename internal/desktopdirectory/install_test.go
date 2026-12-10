package desktopdirectory

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualInstallationPreservesForeignFiles(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	contact := strings.Join([]string{"maintainer", "example.invalid"}, "@")
	dir := filepath.Join(repo, "Extensions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, manifestName)
	if err := os.WriteFile(target, []byte("existing user's file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err == nil {
		t.Fatal("overwrote a foreign manifest")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "existing user's file" {
		t.Fatal("foreign contents changed")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err = xml.Unmarshal(data, new(any)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"workspace-extension", `email="` + contact + `"`, localOrigin, "<side-pane/>"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(data), "<permissions>") {
		t.Fatal("unsupported permissions")
	}
	if _, err = Install(context.Background(), state, repo, contact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(target, append(data, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Uninstall(context.Background(), state); err == nil {
		t.Fatal("removed an edited manifest")
	}
	if err = os.WriteFile(target, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Uninstall(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("manifest remained")
	}
}
