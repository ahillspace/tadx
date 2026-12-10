package desktopdirectory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestTransferArgumentsSeparateResourceOptions(t *testing.T) {
	truth := true
	selection := Selection{Action: "download", Source: "site", ID: "retail", Workspace: "work", IncludeExtract: &truth, IncludePds: true}
	rows := []Item{{Kind: "workbook", LUID: "w"}, {Kind: "datasource", LUID: "d"}, {Kind: "workbook", LUID: "w2"}}
	groups, err := operationGroups(selection, rows)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups %v, err %v", groups, err)
	}
	want := []string{"content", "workbook", "pull", "--environment", "retail", "--workspace", "work", "--id", "w", "--id", "w2", "--include-extract=true", "--include-pds", "--preview"}
	if got := groups[0].args(true); !reflect.DeepEqual(got, want) {
		t.Fatalf("preview %q", got)
	}
	if got := groups[1].args(false); slices.Contains(got, "--include-pds") || slices.Contains(got, "--include-extract=true") || !slices.Contains(got, "--no-wait") {
		t.Fatalf("datasource execute %q", got)
	}
}

func TestBulkStopsAndKeepsUnknownReceipt(t *testing.T) {
	groups := []commandGroup{{kind: "flow", count: 1, transfer: true}, {kind: "datasource", count: 2, transfer: true}, {kind: "workbook", count: 1, transfer: true}}
	calls := 0
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		calls++
		if calls == 1 {
			return map[string]any{"status": "accepted", "operation_id": "run-a"}, nil
		}
		return map[string]any{"output": map[string]any{"status": "starting", "operation_id": "run-b"}, "error": map[string]any{"outcome": "unknown"}}, errors.New("worker acknowledgement pending")
	}
	got := executeGroups(t.Context(), run, groups)
	if calls != 2 || len(got) != 3 || got[0].State != "pending" || got[1].State != "unknown" || got[1].OperationID != "run-b" || got[2].State != "skipped" {
		t.Fatalf("%d calls: %#v", calls, got)
	}
}

func TestPreviewTicketIsConsumedOnce(t *testing.T) {
	o := NewOperations(nil, nil)
	key, err := o.save(operationPlan{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.take(key); err != nil {
		t.Fatal(err)
	}
	if _, err = o.take(key); err == nil {
		t.Fatal("reused confirmed preview")
	}
	key, err = o.save(operationPlan{})
	if err != nil {
		t.Fatal(err)
	}
	p := o.tickets[key]
	p.expires = time.Now().Add(-time.Minute)
	o.tickets[key] = p
	if _, err = o.take(key); err == nil {
		t.Fatal("accepted expired preview")
	}
}

func TestPreviewPathRequiresLocalArtifact(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "artifact"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "artifact", "metadata.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	it := Item{Root: root, Path: "artifact", Canonical: "artifact/metadata.json"}
	if _, err := localTarget("openMetadata", it); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"../outside", "/etc/passwd", "C:/Windows", "other/file", "artifact/../../other"} {
		it.Canonical = s
		if _, err := localTarget("openPayload", it); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "outside")); err == nil {
		if _, err := localTarget("reveal", Item{Root: root, Path: "outside"}); err == nil {
			t.Error("followed outside directory")
		}
	}
}

func TestConfirmRequiresAllItemPreviews(t *testing.T) {
	plan := map[string]any{"plan": map[string]any{"mode": "preview"}}
	good := map[string]any{"status": "succeeded", "result": plan}
	batch := map[string]any{"status": "succeeded", "items": []any{good, good}}
	if !completePreview(plan, 1) || !completePreview(batch, 2) {
		t.Fatal("rejected a complete preview")
	}
	if completePreview(batch, 3) || completePreview(map[string]any{"status": "unknown"}, 1) || completePreview(plan, 2) {
		t.Fatal("accepted incomplete preview")
	}
	batch["items"] = []any{good, map[string]any{"status": "succeeded", "result": map[string]any{"status": "published"}}}
	if completePreview(batch, 2) {
		t.Fatal("accepted a submitted result as a preview")
	}
}
