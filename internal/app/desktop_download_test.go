package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/desktopdirectory"
)

// Start at the pane selection and finish at the materialized workbook. Only the
// cached site listing is supplied here; the worker and job inspector are real.
func TestDesktopTracksCompletedAndFailedWorkbooksInTheSameDownload(t *testing.T) {
	const contents = "<workbook/>"
	fixture := newDownloadWorkerFixture(t, "workbook", "ready", "gone", contents, ".twb")
	defer fixture.close()
	runtime, workspace := datasourceLifecycleRuntime(t, fixture.server)
	opts, done := downloadWorkerOptions(runtime, fixture.server, t.TempDir(), t.TempDir())
	d := desktopdirectory.NewDirectory(func(ctx context.Context, args []string) (map[string]any, error) {
		if args[0] == "cache" {
			return map[string]any{"status": "ready", "generation": map[string]any{}}, nil
		}
		if args[0] == "content" && slices.Contains(args, "--cache") {
			rows := []any{}
			if args[1] == "workbook" {
				rows = append(rows, map[string]any{"name": "Weekly sales", "luid": "ready"}, map[string]any{"name": "Old sales", "luid": "gone"})
			}
			return map[string]any{
				args[1] + "s": rows, "source": map[string]any{"mode": "cache", "coverage": "complete"},
				"page": map[string]any{"more_available": false},
			}, nil
		}
		return runDesktopCommand(ctx, args, opts)
	})
	ctx := t.Context()
	view, err := d.Inventory(ctx, "site", "production")
	if err != nil {
		t.Fatal(err)
	}
	items := view.(desktopdirectory.InventoryView).Items
	if len(items) != 2 {
		t.Fatalf("inventory: %#v", view)
	}
	o := desktopdirectory.NewOperations(d, nil)
	response, err := o.Download(ctx, desktopdirectory.Selection{Action: "download", Source: "site", ID: "production", Workspace: "analytics", Keys: []string{items[0].Key, items[1].Key}})
	if err != nil {
		t.Fatal(err)
	}
	var submitted struct {
		Groups []struct {
			OperationID string
			Watching    bool
		}
	}
	decode := func(value any, v any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, v); err != nil {
			t.Fatal(err)
		}
	}
	decode(response, &submitted)
	if len(submitted.Groups) != 1 || submitted.Groups[0].OperationID == "" || !submitted.Groups[0].Watching {
		t.Fatalf("submission: %#v", submitted)
	}
	select {
	case <-fixture.contentStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	type downloadUpdate struct {
		State    string
		Watching bool
		Items    []struct{ Selector, State, Path, Workspace, LUID, Message string }
	}
	inspect := func() downloadUpdate {
		t.Helper()
		out, err := o.Inspect(ctx, submitted.Groups[0].OperationID)
		if err != nil {
			t.Fatal(err)
		}
		var progress downloadUpdate
		decode(out, &progress)
		return progress
	}
	if update := inspect(); !update.Watching {
		t.Fatalf("stopped watching an active download: %#v", update)
	}
	fixture.release()
	if code := waitDownloadWorker(t, done); code == 0 {
		t.Fatal("mixed download succeeded completely")
	}
	update := inspect()
	if update.State != "partial" || update.Watching || len(update.Items) != 2 {
		t.Fatalf("completed download: %#v", update)
	}
	for _, item := range update.Items {
		switch item.Selector {
		case "ready":
			if item.State != "succeeded" || item.Workspace != "analytics" || item.LUID != "ready" {
				t.Fatalf("downloaded item: %#v", item)
			}
			assertNativeDownload(t, workspace, item.Path, "workbook", ".twb", contents)
		case "gone":
			if item.State != "failed" || item.Message == "" {
				t.Fatalf("failed item: %#v", item)
			}
		default:
			t.Fatalf("unexpected item: %#v", item)
		}
	}
}
