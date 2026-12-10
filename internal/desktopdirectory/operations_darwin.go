package desktopdirectory

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
)

func hostOpen(action, target string) (string, error) {
	if action == "openWorkbook" {
		// Ask Launch Services which bundle owns this document. A separate app
		// instance opens the workbook without replacing the author's current one.
		const lookup = `ObjC.import('AppKit');
function run(argv) {
  const ws = $.NSWorkspace.sharedWorkspace;
  function desktopPath(url) {
    const path = url && ObjC.unwrap(url.path);
    return path && /\/Tableau Desktop(?: [^/]+)?\.app$/.test(path) ? path : '';
  }
  const registered = desktopPath(ws.URLForApplicationToOpenURL($.NSURL.fileURLWithPath(argv[0])));
  if (registered) return registered;
  const front = desktopPath(ws.frontmostApplication.bundleURL);
  if (front) return front;
  const apps = ws.runningApplications;
  const matches = new Set();
  for (let i = 0; i < apps.count; i++) {
    const path = desktopPath(apps.objectAtIndex(i).bundleURL);
    if (path) matches.add(path);
  }
  return matches.size === 1 ? [...matches][0] : '';
}`
		out, err := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", lookup, target).Output()
		app := strings.TrimSpace(string(out))
		name := filepath.Base(app)
		if err != nil || !filepath.IsAbs(app) || filepath.Ext(name) != ".app" {
			return "", errors.New("Choose Tableau Desktop as the workbook’s Open With application in Finder.")
		}
		if err := exec.Command("/usr/bin/open", "-n", "-a", app, target).Run(); err != nil {
			return "", errors.New("macOS could not open this workbook in Tableau Desktop.")
		}
		return "Sent the workbook to Tableau Desktop.", nil
	}
	if action == "reveal" || action == "openRemote" {
		args := []string{target}
		if action == "reveal" {
			args = []string{"-a", "/System/Library/CoreServices/Finder.app", target}
		}
		if err := exec.Command("/usr/bin/open", args...).Run(); err != nil {
			return "", errors.New("macOS could not open the selected location")
		}
		return "Opened the selected location.", nil
	}
	// Quick Look selects a preview provider. Opening the file by association
	// could import its content into the user's open workbook.
	cmd := exec.Command("/usr/bin/qlmanage", "-p", target)
	if err := cmd.Start(); err != nil {
		return "", errors.New("Quick Look is unavailable")
	}
	go func() { _ = cmd.Wait() }()
	return "Opened the file in Quick Look. Preview availability depends on its file type.", nil
}
