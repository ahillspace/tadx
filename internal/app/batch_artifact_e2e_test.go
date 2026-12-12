package app_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func TestLocalArtifactBatchesRejectPathAndIdentityAliasesBeforeChanges(t *testing.T) {
	for _, operation := range []string{"delete", "move"} {
		t.Run(operation, func(t *testing.T) {
			directory := t.TempDir()
			root := filepath.Join(directory, "source")
			options := app.Options{ConfigPath: filepath.Join(directory, "config.yaml")}
			run := func(args ...string) (int, string) {
				var output bytes.Buffer
				code := app.Run(t.Context(), args, &output, options)
				return code, output.String()
			}
			for _, name := range []string{"source", "first", "second"} {
				if code, output := run("workspace", "create", name, "--path", filepath.Join(directory, name)); code != 0 {
					t.Fatalf("create: %s", output)
				}
			}
			pulled, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
				Workspace: root, Filename: "Workbook.twb", PayloadPath: app.PayloadFile(t, []byte("<workbook/>")),
				Metadata: artifact.WorkbookMetadata{Name: "Workbook", TableauID: "w1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "example", SourceSite: "sandbox", SourceProjectName: "Examples", SourceProjectID: "p1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			canonicalRoot, err := workspacecore.CanonicalRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(canonicalRoot, pulled.ArtifactPath)
			if err != nil {
				t.Fatal(err)
			}
			relative = filepath.ToSlash(relative)
			body := fmt.Sprintf(`{"items":[{"artifact":%q},{"kind":"workbook","id":"w1"}]}`, relative)
			args := []string{"workspace", "artifact", operation, "--workspace", "source"}
			if operation == "move" {
				body = fmt.Sprintf(`{"items":[{"artifact":%q,"destination":"first"},{"kind":"workbook","id":"w1","destination":"second"}]}`, relative)
				args = []string{"workspace", "artifact", "move", "--source", "source"}
			}
			batch := filepath.Join(directory, "items.json")
			if err := os.WriteFile(batch, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--batch-file", batch)
			code, output := run(args...)
			_, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(relative)))
			if code == 0 || !strings.Contains(output, "batch item 2 duplicates batch item 1") || statErr != nil {
				t.Fatalf("code=%d artifact=%v output=%s", code, statErr, output)
			}
		})
	}
}

func TestLocalArtifactMoveBatchDestinations(t *testing.T) {
	for _, tc := range []struct {
		name, secondName, secondID, secondLineageKind string
		conflict                                      bool
	}{
		{"copies", "Workbook", "w1", "", true},
		{"renamed", "Renamed", "w1", "", true},
		{"distinct", "Other", "w2", "", false},
		{"renamed lineage", "Renamed", "w1", "workbook", true},
		{"distinct lineage kinds", "Other", "w1", "flow", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			options := app.Options{ConfigPath: filepath.Join(dir, "config.yaml")}
			run := func(args ...string) (int, string) {
				var output bytes.Buffer
				code := app.Run(t.Context(), args, &output, options)
				return code, output.String()
			}
			for _, name := range []string{"first", "second", "target"} {
				if code, out := run("workspace", "create", name, "--path", filepath.Join(dir, name)); code != 0 {
					t.Fatal(out)
				}
			}
			kind := "workbook"
			if tc.secondLineageKind != "" {
				kind = "lineage"
			}
			pull := func(workspace, name, id string) string {
				t.Helper()
				if kind == "lineage" {
					resource := "workbook"
					if workspace == "second" {
						resource = tc.secondLineageKind
					}
					item, err := artifact.NewLineageManager(nil).Pull(t.Context(), artifact.LineagePull{
						Workspace: filepath.Join(dir, workspace),
						Metadata:  artifact.LineageMetadata{ResourceKind: resource, Name: name, TableauID: id, MetadataID: "meta", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "example"},
						Lineage:   artifact.LineageDocument{Complete: true, Direction: "both", Depth: 1, Nodes: []artifact.LineageNode{{MetadataID: "meta", Kind: resource, RESTLUID: id}}},
					})
					if err != nil {
						t.Fatal(err)
					}
					return filepath.Join(dir, workspace, filepath.FromSlash(item.Path))
				}
				item, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
					Workspace: filepath.Join(dir, workspace), Filename: name + ".twb", PayloadPath: app.PayloadFile(t, []byte("<workbook/>")),
					Metadata: artifact.WorkbookMetadata{Name: name, TableauID: id, SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "example", SourceSite: "sandbox", SourceProjectName: "Examples", SourceProjectID: "p1"},
				})
				if err != nil {
					t.Fatal(err)
				}
				return item.ArtifactPath
			}
			first, second := pull("first", "Workbook", "w1"), pull("second", tc.secondName, tc.secondID)
			file := filepath.Join(dir, "rows.json")
			body := fmt.Sprintf(`{"items":[{"source":"first","destination":"target","kind":%[1]q,"id":"w1"},{"source":"second","destination":"TARGET","kind":%[1]q,"id":%[2]q}]}`, kind, tc.secondID)
			if err := os.WriteFile(file, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			for _, preview := range []string{"--preview", "--preview=false"} {
				code, out := run("workspace", "artifact", "move", "--batch-file", file, preview)
				if !tc.conflict {
					if code != 0 {
						t.Fatal(out)
					}
					continue
				}
				if code != 2 || !strings.Contains(out, "batch item 2 duplicates batch item 1") {
					t.Errorf("code=%d output=%s", code, out)
				}
				for _, path := range []string{first, second} {
					if _, err := os.Stat(path); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
