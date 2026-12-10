package desktopdirectory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/desktopdirectory"
)

// Exercise the same command output used by the installed helper, including two
// independent copies with matching LUIDs and names.
func TestInventoryReadsRealWorkspaceAndTargetCache(t *testing.T) {
	sandbox := t.TempDir()
	configFile := filepath.Join(sandbox, "config.yaml")
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		var out bytes.Buffer
		if code := app.Run(ctx, append(args, "--full", "--json"), &out, app.Options{ConfigPath: configFile}); code != 0 {
			return nil, fmt.Errorf("%s", out.String())
		}
		var doc map[string]any
		err := json.Unmarshal(out.Bytes(), &doc)
		return doc, err
	}
	const server = "https://tableau.example.test"
	const site = "catalog"
	ctx := t.Context()
	workspace := filepath.Join(sandbox, "workspace")
	for _, args := range [][]string{{"env", "add", "reports", "--url", server, "--site", site}, {"workspace", "create", "books", "--path", workspace}} {
		if _, err := run(ctx, args); err != nil {
			t.Fatal(err)
		}
	}
	payload := filepath.Join(sandbox, "source.twb")
	if err := os.WriteFile(payload, []byte("<workbook/>"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := artifact.NewWorkbookManager(nil).Pull(ctx, artifact.WorkbookPull{Workspace: workspace, Filename: "Sales.twb", PayloadPath: payload, Metadata: artifact.WorkbookMetadata{
		Name: "Sales", TableauID: "book-1", SourceServerOrigin: server, SourceSiteLUID: "site-1", SourceEnvironment: "reports", SourceSite: site, SourceProjectName: "Operations", SourceProjectID: "project-1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	scopes := []string{"projects", "workbooks", "datasources", "flows"}
	writer, err := cache.NewTargetStore(sandbox, server, site, time.Now).BeginGeneration(ctx, cache.GenerationMetadata{Environment: "reports", Site: site, Source: "tableau-rest", GeneratedAt: time.Now(), RequestedScopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	for _, b := range []cache.Batch{
		{Scope: "projects", Columns: []string{"id", "name", "parent_project_id", "description", "owner_id", "list_payload"}, Rows: [][]any{{"project-1", "Operations", "", "", "", "{}"}}},
		{Scope: "workbooks", Columns: []string{"id", "name", "project_id", "owner_id", "size", "updated_at", "list_payload"}, Rows: [][]any{{"book-1", "Sales", "project-1", "", nil, "", "{}"}}},
	} {
		if err := writer.WriteBatch(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.CompleteScopes(ctx, scopes); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Publish(ctx); err != nil {
		t.Fatal(err)
	}

	d := desktopdirectory.NewDirectory(run)
	roots, err := d.Roots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := roots.(desktopdirectory.RootView)
	if len(r.Warnings) != 0 || len(r.Sites) != 1 || len(r.Workspaces) != 1 {
		t.Fatalf("roots %#v", r)
	}
	var keys []string
	for _, source := range []struct{ kind, id, action string }{{"site", "reports", "download"}, {"workspace", "books", "upload"}} {
		got, err := d.Inventory(ctx, source.kind, source.id)
		if err != nil {
			t.Fatal(err)
		}
		v := got.(desktopdirectory.InventoryView)
		if len(v.Items) != 1 || len(v.Warnings) != 0 {
			t.Fatalf("%s inventory %#v", source.kind, v)
		}
		item := v.Items[0]
		if item.LUID != "book-1" || item.Name != "Sales" || !slices.Contains(item.Actions, source.action) {
			t.Fatalf("%s row %#v", source.kind, item)
		}
		if source.kind == "workspace" && (item.File != "Sales.twb" || item.Fingerprint == "" || item.SourceSite != site) {
			t.Fatalf("local payload %#v", item)
		}
		keys = append(keys, item.Key)
	}
	if keys[0] == keys[1] {
		t.Fatal("remote and local selection keys collided")
	}
}
