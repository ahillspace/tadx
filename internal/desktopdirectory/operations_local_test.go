package desktopdirectory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/desktopdirectory"
)

// Use two real temporary workspaces and the public CLI projection. This also
// exercises move and delete's different result document shapes.
func TestDesktopMovesAndDeletesAnExactManagedCopy(t *testing.T) {
	base := t.TempDir()
	opts := app.Options{ConfigPath: filepath.Join(base, "config.yaml"), UserHomeDir: func() (string, error) { return base, nil }}
	ctx := t.Context()
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		var buf bytes.Buffer
		code := app.Run(ctx, append(args, "--full", "--json"), &buf, opts)
		var doc map[string]any
		if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
			return nil, err
		}
		if code != 0 {
			return doc, errors.New(buf.String())
		}
		return doc, nil
	}
	for _, name := range []string{"authoring", "delivery"} {
		if _, err := run(ctx, []string{"workspace", "create", name, "--path", filepath.Join(base, name)}); err != nil {
			t.Fatal(err)
		}
	}
	payload := filepath.Join(base, "fixture.twb")
	if err := os.WriteFile(payload, []byte("<workbook/>"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := artifact.NewWorkbookManager(nil).Pull(ctx, artifact.WorkbookPull{
		Workspace: filepath.Join(base, "authoring"), Filename: "Sales.twb", PayloadPath: payload,
		Metadata: artifact.WorkbookMetadata{Name: "Sales", TableauID: "wb-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "example", SourceSite: "example", SourceProjectName: "Example", SourceProjectID: "p1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := desktopdirectory.NewDirectory(run)
	ops := desktopdirectory.NewOperations(dir)

	inventory := func(workspace string) []desktopdirectory.Item {
		t.Helper()
		raw, err := dir.Inventory(ctx, "workspace", workspace)
		if err != nil {
			t.Fatal(err)
		}
		return raw.(desktopdirectory.InventoryView).Items
	}
	expectCount := func(workspace string, want int) {
		t.Helper()
		if got := len(inventory(workspace)); got != want {
			t.Fatalf("%s items = %d, want %d", workspace, got, want)
		}
	}
	preview := func(s desktopdirectory.Selection) string {
		t.Helper()
		raw, err := ops.Preview(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(raw)
		var p struct {
			Ticket      string
			Restriction string
		}
		if err := json.Unmarshal(b, &p); err != nil || p.Ticket == "" {
			t.Fatalf("preview %s: %v", b, err)
		}
		return p.Ticket
	}
	confirm := func(ticket string) {
		t.Helper()
		raw, err := ops.Confirm(ctx, ticket)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(raw)
		var p struct{ Groups []struct{ State string } }
		if err := json.Unmarshal(b, &p); err != nil || len(p.Groups) != 1 || p.Groups[0].State != "succeeded" {
			t.Fatalf("confirm %s: %v", b, err)
		}
		if _, err := ops.Confirm(ctx, ticket); err == nil {
			t.Fatal("confirmation reused")
		}
	}

	items := inventory("authoring")
	if len(items) != 1 {
		t.Fatalf("source items = %v", items)
	}
	move := desktopdirectory.Selection{Action: "move", Source: "workspace", ID: "authoring", Workspace: "delivery", Keys: []string{items[0].Key}}
	ticket := preview(move)
	expectCount("delivery", 0)
	confirm(ticket)
	expectCount("authoring", 0)
	items = inventory("delivery")
	if len(items) != 1 {
		t.Fatalf("destination items = %v", items)
	}
	del := desktopdirectory.Selection{Action: "delete", Source: "workspace", ID: "delivery", Keys: []string{items[0].Key}}
	ticket = preview(del)
	if err := os.WriteFile(filepath.Join(base, "delivery", filepath.FromSlash(items[0].Path), items[0].File), []byte("<workbook><!-- edit --></workbook>"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Confirm(ctx, ticket); err == nil {
		t.Fatal("deleted a changed payload using the earlier preview")
	}
	expectCount("delivery", 1)
	if _, err := ops.Preview(ctx, del); err == nil {
		t.Fatal("accepted dirty deletion without acknowledgement")
	}
	del.IncludeChanges = true
	confirm(preview(del))
	expectCount("delivery", 0)
}
