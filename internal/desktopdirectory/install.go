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
	"net"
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
const installationKeyBytes = 32

// PublisherEmail may be set by the packager at link time. The public source tree
// contains no personal contact address.
var PublisherEmail string

type installation struct {
	ID             string `json:"id"`
	Config         string `json:"config"`
	Repository     string `json:"repository"`
	Executable     string `json:"executable"`
	Digest         string `json:"manifest_sha256"`
	PreviousDigest string `json:"previous_manifest_sha256,omitempty"`
	Manifest       string `json:"manifest,omitempty"`
	AuthKey        string `json:"auth_key,omitempty"`
	Manual         bool   `json:"manual"`
}

func StateDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "tadx", "desktop"), nil
}

func manifest(contact, key string) ([]byte, error) {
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
	sourceURL := localOrigin + "/"
	if key != "" {
		if _, err := decodeInstallationKey(key); err != nil {
			return nil, err
		}
		sourceURL += "#tadx=" + key
	}
	return []byte(`<?xml version="1.0" encoding="utf-8"?>
<manifest manifest-version="0.1" xmlns="http://www.tableau.com/xml/extension_manifest">
  <workspace-extension id="org.tadx.desktop.directory" extension-version="0.1.0">
    <default-locale>en_US</default-locale>
    <name resource-id="name"/>
    <description>Browse TADX sites and local workspaces.</description>
    <author name="TADX" email="` + email.String() + `" website="https://github.com/ahillspace/tadx"/>
    <min-api-version>1.1</min-api-version>
    <source-location><url>` + sourceURL + `</url></source-location>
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

func decodeInstallationKey(key string) ([]byte, error) {
	if len(key) != base64.RawURLEncoding.EncodedLen(installationKeyBytes) {
		return nil, errors.New("invalid Desktop installation authorization")
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(data) != installationKeyBytes {
		return nil, errors.New("invalid Desktop installation authorization")
	}
	return data, nil
}

func saveState(target string, b []byte) error {
	name, err := stagePrivateFile(filepath.Dir(target), b)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	return fsreplace.Replace(name, target)
}

func saveInstallation(state string, i installation) error {
	b, err := json.Marshal(i)
	if err != nil {
		return err
	}
	return saveState(filepath.Join(state, markerName), b)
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
	if err == nil && i.AuthKey != "" {
		_, err = decodeInstallationKey(i.AuthKey)
	}
	if err == nil && i.PreviousDigest != "" && (len(i.PreviousDigest) != 64 || i.AuthKey == "" || i.Manifest != manifestName || i.PreviousDigest == i.Digest) {
		err = errors.New("invalid Desktop installation migration record")
	}
	return i, err
}
func stateLock(ctx context.Context, state string) (*lock.Handle, error) {
	if err := os.MkdirAll(state, 0700); err != nil {
		return nil, err
	}
	return lock.AcquireContext(ctx, filepath.Join(state, "setup.lock"))
}

type manifestStatus uint8

const (
	manifestMissing manifestStatus = iota
	manifestCurrent
	manifestPrevious
)

func inspectManifest(target string, i installation) (manifestStatus, error) {
	fi, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return manifestMissing, nil
	}
	if err != nil {
		return manifestMissing, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 16384 {
		return manifestMissing, errors.New("the existing Desktop manifest is not owned by this installation")
	}
	b, err := os.ReadFile(target)
	if err != nil {
		return manifestMissing, err
	}
	switch digest(b) {
	case i.Digest:
		return manifestCurrent, nil
	case i.PreviousDigest:
		return manifestPrevious, nil
	default:
		return manifestMissing, errors.New("the existing Desktop manifest differs from this installation")
	}
}
func Install(ctx context.Context, state, repo, contact string, manual bool, configPath string) (any, error) {
	if !manual && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return nil, errors.New("login startup requires Windows or macOS; use --no-startup for a manual installation")
	}
	legacyData, err := manifest(contact, "")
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
		i = installation{ID: rand.Text(), Config: configPath, Repository: repo, Executable: exe, Manifest: manifestName, Manual: manual}
	} else if i.Manifest != manifestName || i.Config != configPath || i.Repository != repo || i.Executable != exe || i.Manual != manual {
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
	legacy := !fresh && i.AuthKey == ""
	if legacy && i.Digest != digest(legacyData) {
		return nil, errors.New("a different Desktop installation exists; use its original publisher contact to update it")
	}
	if fresh || legacy {
		if _, err = inspectManifest(target, i); err != nil {
			return nil, err
		}
		var key [installationKeyBytes]byte
		if _, err := rand.Read(key[:]); err != nil {
			return nil, err
		}
		i.AuthKey = base64.RawURLEncoding.EncodeToString(key[:])
		if legacy {
			i.PreviousDigest = i.Digest
			// The previous helper observes this change and releases the port.
			i.ID = rand.Text()
		}
	}
	data, err := manifest(contact, i.AuthKey)
	if err != nil {
		return nil, err
	}
	if fresh || legacy {
		i.Digest = digest(data)
		// Record both owned versions before replacing the manifest to allow
		// safe retry or uninstall after either file write.
		if err = saveInstallation(state, i); err != nil {
			return nil, err
		}
	} else if i.Digest != digest(data) {
		return nil, errors.New("a different Desktop installation exists; use its original publisher contact to update it")
	}
	status, err := inspectManifest(target, i)
	if err != nil {
		return nil, err
	}
	switch status {
	case manifestMissing:
		if err = writeNewFile(target, data); err != nil {
			return nil, err
		}
	case manifestPrevious:
		if err = replaceOldManifest(target, data, i); err != nil {
			return nil, err
		}
	}
	if i.PreviousDigest != "" {
		if !manual {
			if err = awaitDesktopPort(ctx); err != nil {
				return nil, fmt.Errorf("manifest updated; login startup incomplete: %w", err)
			}
		}
		i.PreviousDigest = ""
		if err = saveInstallation(state, i); err != nil {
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

func replaceOldManifest(target string, data []byte, i installation) error {
	name, err := stagePrivateFile(filepath.Dir(target), data)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	status, err := inspectManifest(target, i)
	if err != nil {
		return err
	}
	if status != manifestPrevious {
		return errors.New("the previous Desktop manifest changed during the update; retry installation")
	}
	return fsreplace.Replace(name, target)
}

// An existing launchd job would treat kickstart as a no-op while the old
// helper is exiting. Wait until its listener releases the shared port.
func awaitDesktopPort(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ticks := time.Tick(50 * time.Millisecond)
	var config net.ListenConfig
	for {
		l, err := config.Listen(ctx, "tcp4", listenAddress)
		if err == nil {
			return l.Close()
		}
		select {
		case <-ctx.Done():
			return errors.New("the Desktop helper port did not become available; retry installation")
		case <-ticks:
		}
	}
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
	i, err := readInstallation(state)
	if err != nil {
		return nil, errors.New("install the TADX Workspace Extension before pairing")
	}
	if i.AuthKey != "" {
		return nil, errors.New("this Desktop installation authorizes panes through its installed manifest")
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
	status, err := inspectManifest(target, i)
	if err != nil {
		return nil, err
	}
	if !i.Manual {
		if err = configureStartup(ctx, false, i); err != nil {
			return nil, err
		}
	}
	if status != manifestMissing {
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
func installedContext(parent context.Context, state string) (context.Context, context.CancelFunc, installation, error) {
	i, err := readInstallation(state)
	if err != nil {
		return nil, nil, installation{}, errors.New("install the TADX Workspace Extension before starting the helper")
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
	return ctx, cancel, i, nil
}
