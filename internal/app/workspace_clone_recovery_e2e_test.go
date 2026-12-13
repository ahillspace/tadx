package app_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/workspace"
)

func TestWorkspaceClonePreservesUnresolvedFlowReplacementBeforeCreatingDestination(t *testing.T) {
	parent := t.TempDir()
	configPath := filepath.Join(parent, "config.yaml")
	manager := workspace.NewManager(configPath, nil)
	source, err := manager.Create(t.Context(), "source", filepath.Join(parent, "source"))
	if err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"flow":"original"}`)
	payload := filepath.Join(parent, "flow.tfl")
	if err := os.WriteFile(payload, content, 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := artifact.NewFlowManager(nil).Pull(t.Context(), artifact.FlowPull{Workspace: source.Root, Filename: "flow.tfl", PayloadPath: payload, Metadata: artifact.FlowMetadata{Name: "Flow", TableauID: "flow-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "fixture", SourceSite: "fixture", SourceProjectName: "Project", SourceProjectID: "project-1"}, Lineage: artifact.LineageDocument{Complete: true, Direction: "both", Depth: 1}})
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(filepath.Dir(first.ArtifactPath), ".tadx-workbook-backup-interrupted-flow")
	if err := os.Rename(first.ArtifactPath, backup); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(parent, "clone")
	var output bytes.Buffer
	code := app.Run(t.Context(), []string{"workspace", "clone", "source", "--name", "clone", "--path", destination, "--full", "--json"}, &output, app.Options{ConfigPath: configPath})
	if code == 0 || !strings.Contains(output.String(), "unresolved artifact recovery evidence") {
		t.Fatalf("clone accepted an unresolved source replacement: code=%d output=%s", code, output.String())
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed source snapshot created a destination: %v", err)
	}
	current, err := config.Load(configPath)
	if err != nil || len(current.Workspaces) != 1 || current.Workspaces["source"].ID != source.ID {
		t.Fatalf("failed source snapshot changed registrations: %+v, %v", current.Workspaces, err)
	}
	bytes, err := os.ReadFile(filepath.Join(backup, "flow.tfl"))
	if err != nil || string(bytes) != string(content) {
		t.Fatalf("unresolved replacement evidence was changed: %s, %v", bytes, err)
	}
}

func TestWorkspaceCloneDestinationAndRootVisibilityThroughCLI(t *testing.T) {
	parent := t.TempDir()
	opts := app.Options{ConfigPath: filepath.Join(parent, "config.yaml")}
	if _, err := workspace.NewManager(opts.ConfigPath, nil).Create(t.Context(), "source", filepath.Join(parent, "source")); err != nil {
		t.Fatal(err)
	}
	run := func(name, root string, flags ...string) (int, string) {
		var output bytes.Buffer
		args := []string{"workspace", "clone", "source", "--name", name, "--path", root, "--json"}
		code := app.Run(t.Context(), append(args, flags...), &output, opts)
		return code, output.String()
	}
	occupied := filepath.Join(parent, "occupied")
	if err := os.Mkdir(occupied, 0700); err != nil {
		t.Fatal(err)
	}
	if code, out := run("copy", occupied); code == 0 || !strings.Contains(out, "destination path that does not exist") {
		t.Fatalf("existing destination: %s", out)
	}
	if entries, err := os.ReadDir(occupied); err != nil || len(entries) != 0 {
		t.Fatalf("existing destination changed: %v, %v", entries, err)
	}
	for _, name := range []string{"copy", "expanded"} {
		root := filepath.Join(parent, name)
		code, out := run(name, root, "--full="+strconv.FormatBool(name == "expanded"))
		var result struct {
			Workspace struct {
				Root *string `json:"root"`
				Name string  `json:"name"`
			} `json:"workspace"`
		}
		if err := json.Unmarshal([]byte(out), &result); err != nil || code != 0 || result.Workspace.Name != name {
			t.Fatalf("clone: %s", out)
		}
		if name == "expanded" {
			if result.Workspace.Root == nil || *result.Workspace.Root != root {
				t.Fatalf("full root: %s", out)
			}
		} else if result.Workspace.Root != nil {
			t.Fatalf("compact root: %s", out)
		}
	}
}
