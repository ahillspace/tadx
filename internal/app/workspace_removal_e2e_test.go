package app_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
)

func TestWorkspaceRemovalRequiresDefaultReassignmentThroughCLI(t *testing.T) {
	for _, operation := range []string{"unregister", "delete"} {
		t.Run(operation, func(t *testing.T) {
			directory := t.TempDir()
			root := filepath.Join(directory, "development")
			options := app.Options{ConfigPath: filepath.Join(directory, "config.yaml")}
			run := func(args ...string) (int, string) {
				var output bytes.Buffer
				exit := app.Run(context.Background(), args, &output, options)
				return exit, output.String()
			}
			if exit, out := run("workspace", "create", "development", "--path", root); exit != 0 {
				t.Fatalf("create: %s", out)
			}
			if exit, out := run("workspace", "create", "other", "--path", filepath.Join(directory, "other")); exit != 0 {
				t.Fatalf("create other: %s", out)
			}
			if exit, out := run("workspace", operation, "development"); exit == 0 || !strings.Contains(out, "workspace set-default other") {
				t.Fatalf("removal: exit=%d %s", exit, out)
			}
			if _, err := os.Stat(filepath.Join(root, "tadx.yaml")); err != nil {
				t.Fatal(err)
			}
			if exit, out := run("workspace", "set-default", "other"); exit != 0 {
				t.Fatalf("set default: %s", out)
			}
			if exit, out := run("workspace", operation, "development"); exit != 0 {
				t.Fatalf("removal after reassignment: %s", out)
			}
			_, statErr := os.Stat(root)
			if operation == "delete" && !os.IsNotExist(statErr) {
				t.Fatalf("deleted workspace exists: %v", statErr)
			}
			if operation == "unregister" && statErr != nil {
				t.Fatalf("unregistered files changed: %v", statErr)
			}
		})
	}
}

func TestWorkspaceDeletionProtectsUnmanagedArtifactFilesThroughCLI(t *testing.T) {
	for _, extra := range []string{"", "clean-pulled", ".tadx/notes.txt", ".tadx/extra/notes.txt", ".tadx/cache", ".tadx/tmp.lock", "artifacts/lineage/notes.txt", "artifacts/lineage/workbook/notes.txt", "artifacts/.tadx-personal/notes.txt", "artifacts/workbook/.tadx-personal/notes.txt", "artifact-notes", "artifact-nested", "artifact-lock", ".tadx.lock", ".tadx.lock.bak", ".tadx.lock/notes.txt", ".tadx-workspace-" + strings.Repeat("a", 64) + ".lock"} {
		t.Run(extra, func(t *testing.T) {
			directory := t.TempDir()
			root := filepath.Join(directory, "development")
			options := app.Options{ConfigPath: filepath.Join(directory, "config.yaml")}
			run := func(args ...string) (int, string) {
				var output bytes.Buffer
				exit := app.Run(context.Background(), args, &output, options)
				return exit, output.String()
			}
			for _, args := range [][]string{
				{"workspace", "create", "development", "--path", root},
				{"workspace", "create", "other", "--path", filepath.Join(directory, "other")},
				{"workspace", "set-default", "other"},
			} {
				if exit, out := run(args...); exit != 0 {
					t.Fatalf("setup: %s", out)
				}
			}
			pulled, err := artifact.NewWorkbookManager(nil).Pull(context.Background(), artifact.WorkbookPull{
				Workspace: root, Filename: "Finance.twb", PayloadPath: app.PayloadFile(t, []byte("<workbook/>")),
				Metadata: artifact.WorkbookMetadata{Kind: "workbook", Name: "Finance", TableauID: "wb-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "dev", SourceSite: "sandbox", SourceProjectName: "Ops", SourceProjectID: "project-1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := artifact.NewLineageManager(nil).Pull(context.Background(), artifact.LineagePull{
				Workspace: root,
				Metadata:  artifact.LineageMetadata{ResourceKind: "published_datasource", Name: "Sales", TableauID: "ds-1", MetadataID: "metadata-ds-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "dev", SourceSite: "sandbox"},
				Lineage:   artifact.LineageDocument{Complete: true, Direction: "both", Depth: 1, Nodes: []artifact.LineageNode{{MetadataID: "metadata-ds-1", Kind: "published_datasource", RESTLUID: "ds-1"}}},
			}); err != nil {
				t.Fatal(err)
			}
			// A copied workspace can contain artifacts without a local mutation lock.
			if extra != "clean-pulled" {
				if err := os.Remove(filepath.Join(root, ".tadx.lock")); err != nil {
					t.Fatal(err)
				}
			}
			hasExtra := extra != "" && extra != "clean-pulled"
			var extraPath string
			if hasExtra {
				extraPath = filepath.Join(root, filepath.FromSlash(extra))
				if extra == "artifact-notes" {
					extraPath = filepath.Join(pulled.ArtifactPath, "notes.txt")
				} else if extra == "artifact-nested" {
					extraPath = filepath.Join(pulled.ArtifactPath, "drafts", "notes.txt")
				} else if extra == "artifact-lock" {
					extraPath = filepath.Join(pulled.ArtifactPath, ".tadx.lock")
				}
				if err := os.MkdirAll(filepath.Dir(extraPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(extraPath, []byte("keep these local notes"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if exit, out := run("workspace", "delete", "development", "--preview"); exit != 0 || !strings.Contains(out, "dirty: "+strconv.FormatBool(hasExtra)) || (hasExtra && (!strings.Contains(out, "--force") || strings.Contains(out, "Run without --preview"))) {
				t.Errorf("deletion preview: exit=%d %s", exit, out)
			}
			exit, out := run("workspace", "delete", "development")
			if !hasExtra {
				if exit != 0 {
					t.Fatalf("clean artifact deletion: %s", out)
				}
				return
			}
			if exit == 0 || !strings.Contains(out, "workspace.delete.dirty") {
				t.Errorf("unmanaged files must require force: exit=%d %s", exit, out)
			}
			if data, err := os.ReadFile(extraPath); err != nil || string(data) != "keep these local notes" {
				t.Fatalf("unmanaged file was lost: %q, %v", data, err)
			}
			if exit, out := run("workspace", "delete", "development", "--force"); exit != 0 {
				t.Fatalf("forced deletion: %s", out)
			}
		})
	}
}

func TestArtifactDeletionProtectsUnmanagedFilesThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		missing     bool
	}{
		{"clean", "", false},
		{"notes", "notes.txt", false},
		{"nested", "drafts/view.md", false},
		{"missing payload", ".tadx.lock", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := tc.extra
			options := app.Options{ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
			root := createNamedWorkspace(t, options.ConfigPath, "development")
			pulled, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
				Workspace: root, Filename: "Finance.twb", PayloadPath: app.PayloadFile(t, []byte("<workbook/>")),
				Metadata: artifact.WorkbookMetadata{Name: "Finance", TableauID: "wb-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "dev", SourceSite: "sandbox", SourceProjectName: "Ops", SourceProjectID: "project-1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			note := filepath.Join(pulled.ArtifactPath, filepath.FromSlash(extra))
			if extra != "" {
				if err := os.MkdirAll(filepath.Dir(note), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(note, []byte("local work"), 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.missing {
					if err := os.Remove(pulled.CanonicalPath); err != nil {
						t.Fatal(err)
					}
				}
			}
			run := func(flags ...string) (int, string) {
				args := []string{"workspace", "artifact", "delete", "--workspace", "development", "--kind", "workbook", "--id", "wb-1"}
				var out bytes.Buffer
				code := app.Run(t.Context(), append(args, flags...), &out, options)
				return code, out.String()
			}
			if code, out := run("--preview"); code != 0 || !strings.Contains(out, "dirty: "+strconv.FormatBool(extra != "")) || (extra != "" && !strings.Contains(out, "--force")) {
				t.Errorf("preview: exit=%d %s", code, out)
			}
			if extra != "" {
				if code, out := run(); code == 0 || !strings.Contains(out, "workspace.artifact.delete.dirty") {
					t.Errorf("unmanaged files must require force: exit=%d %s", code, out)
				}
				if data, err := os.ReadFile(note); err != nil || string(data) != "local work" {
					t.Fatalf("local work lost: %q, %v", data, err)
				}
				if code, out := run("--force"); code != 0 {
					t.Fatalf("forced deletion: %s", out)
				}
			} else if code, out := run(); code != 0 {
				t.Fatalf("clean deletion: %s", out)
			}
			if _, err := os.Stat(pulled.ArtifactPath); !os.IsNotExist(err) {
				t.Fatalf("deleted artifact still present: %v", err)
			}
		})
	}
}
