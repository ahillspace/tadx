package desktopdirectory

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/mail"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/fsreplace"
	"github.com/ahillspace/tadx/internal/lock"
)

const extensionName = "TADX Workspace Extension"
const manifestName = extensionName + ".trex"
const legacyManifestName = "org.tadx.desktop.directory.trex"
const markerName = "installation.json"

// PublisherEmail may be set by the packager at link time. The public source tree
// contains no personal contact address.
var PublisherEmail string

type installation struct {
	ID         string `json:"id"`
	Config     string `json:"config"`
	Repository string `json:"repository"`
	Executable string `json:"executable"`
	Digest     string `json:"manifest_sha256"`
	Manifest   string `json:"manifest,omitempty"`
	Manual     bool   `json:"manual"`
}

func StateDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "tadx", "desktop"), nil
}

func manifest(contact string) ([]byte, error) {
	if contact == "" {
		contact = PublisherEmail
	}
	a, err := mail.ParseAddress(contact)
	if err != nil || a.Address != contact || a.Name != "" || strings.ContainsAny(contact, "\r\n") {
		return nil, errors.New("provide the publisher’s contact address with --author-email")
	}
	var email bytes.Buffer
	if err := xml.EscapeText(&email, []byte(contact)); err != nil {
		return nil, err
	}
	return []byte(`<?xml version="1.0" encoding="utf-8"?>
<manifest manifest-version="0.1" xmlns="http://www.tableau.com/xml/extension_manifest">
  <workspace-extension id="org.tadx.desktop.directory" extension-version="0.1.0">
    <default-locale>en_US</default-locale>
    <name resource-id="name"/>
    <description>Browse TADX sites and local workspaces.</description>
    <author name="TADX" email="` + email.String() + `" website="https://github.com/ahillspace/tadx"/>
    <min-api-version>1.1</min-api-version>
    <source-location><url>` + localOrigin + `/</url></source-location>
    <entry-points>
      <authoring-toolbar region="primary"><label resource-id="name"/><icon><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#535353" stroke-width="1.6"><path d="M3 6h7l2 3h9v11H3zM3 12h18"/></svg></icon><on-click><side-pane/></on-click></authoring-toolbar>
      <authoring-menu><label resource-id="name"/><on-click><side-pane/></on-click></authoring-menu>
    </entry-points>
  </workspace-extension>
  <resources><resource id="name"><text locale="en_US">` + extensionName + `</text></resource></resources>
</manifest>
`), nil
}
func digest(data []byte) string { v := sha256.Sum256(data); return hex.EncodeToString(v[:]) }
func saveState(target string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(target), ".desktop-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return fsreplace.Replace(f.Name(), target)
}
func readInstallation(state string) (installation, error) {
	var i installation
	b, err := os.ReadFile(filepath.Join(state, markerName))
	if err != nil {
		return i, err
	}
	err = json.Unmarshal(b, &i)
	if i.Manifest == "" {
		// Earlier installations used one fixed filename and did not record it.
		i.Manifest = legacyManifestName
	}
	if err == nil && (i.ID == "" || !filepath.IsAbs(i.Repository) || !filepath.IsAbs(i.Executable) || !filepath.IsAbs(i.Config) || len(i.Digest) != 64 || (i.Manifest != manifestName && i.Manifest != legacyManifestName)) {
		err = errors.New("invalid Desktop installation record")
	}
	return i, err
}
func stateLock(ctx context.Context, state string) (*lock.Handle, error) {
	if err := os.MkdirAll(state, 0700); err != nil {
		return nil, err
	}
	return lock.AcquireContext(ctx, filepath.Join(state, "setup.lock"))
}
func inspectManifest(target string, expected string) (bool, error) {
	fi, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 16384 {
		return false, errors.New("the existing Desktop manifest is not owned by this installation")
	}
	b, err := os.ReadFile(target)
	if err != nil {
		return false, err
	}
	if digest(b) != expected {
		return false, errors.New("the existing Desktop manifest differs from this installation")
	}
	return true, nil
}
func Install(ctx context.Context, state, repo, contact string, manual bool, configPath string) (any, error) {
	if !manual && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return nil, errors.New("login startup requires Windows or macOS; use --no-startup for a manual installation")
	}
	data, err := manifest(contact)
	if err != nil {
		return nil, err
	}
	if repo == "" {
		return nil, errors.New("provide the path to My Tableau Repository with --repository")
	}
	repo, err = filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(repo)
	if err != nil || !info.IsDir() {
		return nil, errors.New("the Tableau repository directory must already exist")
	}
	l, err := stateLock(ctx, state)
	if err != nil {
		return nil, err
	}
	defer l.Release()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	i, err := readInstallation(state)
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}
	if fresh {
		i = installation{ID: rand.Text(), Config: configPath, Repository: repo, Executable: exe, Manifest: manifestName, Digest: digest(data), Manual: manual}
	} else if i.Manifest != manifestName || i.Config != configPath || i.Repository != repo || i.Executable != exe || i.Digest != digest(data) || i.Manual != manual {
		return nil, errors.New("a different Desktop installation exists; uninstall it before installing here")
	}
	dir := filepath.Join(repo, "Extensions")
	if err = os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	entry, err := os.Lstat(dir)
	if err != nil || !entry.IsDir() {
		return nil, errors.New("Extensions must be a directory inside the Tableau repository")
	}
	target := filepath.Join(dir, i.Manifest)
	exists, err := inspectManifest(target, i.Digest)
	if err != nil {
		return nil, err
	}
	if fresh && exists {
		return nil, errors.New("a Desktop manifest already exists without a matching installation record")
	}
	if fresh {
		b, err := json.Marshal(i)
		if err != nil {
			return nil, err
		}
		if err = saveState(filepath.Join(state, markerName), b); err != nil {
			return nil, err
		}
	}
	if !exists {
		if err = writeNewFile(target, data); err != nil {
			return nil, err
		}
	}
	if !manual {
		if err = configureStartup(ctx, true, i); err != nil {
			return nil, fmt.Errorf("manifest installed; login startup incomplete: %w", err)
		}
	}
	return map[string]any{"status": "installed", "manifest": manifestName, "login_startup": !manual}, nil
}
func Pair(ctx context.Context, state, key string) (any, error) {
	b, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil {
		return nil, errors.New("invalid pane public key")
	}
	if _, err = ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b); err != nil {
		return nil, errors.New("invalid pane public key")
	}
	l, err := stateLock(ctx, state)
	if err != nil {
		return nil, err
	}
	defer l.Release()
	if _, err = readInstallation(state); err != nil {
		return nil, errors.New("install the TADX Workspace Extension before pairing")
	}
	if err = saveState(filepath.Join(state, "pane.pub"), b); err != nil {
		return nil, err
	}
	return map[string]string{"status": "paired"}, nil
}
func Uninstall(ctx context.Context, state string) (any, error) {
	l, err := stateLock(ctx, state)
	if err != nil {
		return nil, err
	}
	defer l.Release()
	i, err := readInstallation(state)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{"status": "absent"}, nil
	}
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(i.Repository, "Extensions")
	if s, err := os.Lstat(dir); err == nil && !s.IsDir() {
		return nil, errors.New("the Extensions directory has changed")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	target := filepath.Join(dir, i.Manifest)
	exists, err := inspectManifest(target, i.Digest)
	if err != nil {
		return nil, err
	}
	if !i.Manual {
		if err = configureStartup(ctx, false, i); err != nil {
			return nil, err
		}
	}
	if exists {
		if err = os.Remove(target); err != nil {
			return nil, err
		}
	}
	if err = os.Remove(filepath.Join(state, "pane.pub")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err = os.Remove(filepath.Join(state, markerName)); err != nil {
		return nil, err
	}
	return map[string]string{"status": "uninstalled"}, nil
}

// A service started at Windows login has no service manager to stop it on
// uninstall. The installation ID also distinguishes a rapid reinstall.
func installedContext(parent context.Context, state string) (context.Context, context.CancelFunc, string, error) {
	i, err := readInstallation(state)
	if err != nil {
		return nil, nil, "", errors.New("install the TADX Workspace Extension before starting the helper")
	}
	ctx, cancel := context.WithCancel(parent)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				next, e := readInstallation(state)
				if e != nil || next.ID != i.ID {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel, i.Config, nil
}
