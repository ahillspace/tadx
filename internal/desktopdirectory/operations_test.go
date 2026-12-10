package desktopdirectory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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

func TestPublishOptionsBindOnlyOneEligibleItem(t *testing.T) {
	selection := Selection{Action: "upload", Source: "workspace", ID: "local", Environment: "destination", Project: "project", PublishName: "Published name"}
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		item := Item{Kind: kind, Path: "artifacts/" + kind + "/fixture"}
		groups, err := operationGroups(selection, []Item{item})
		if err != nil || len(groups) != 1 || !slices.Contains(groups[0].command, "Published name") {
			t.Fatalf("%s rename: %v, %v", kind, groups, err)
		}
		if _, err := operationGroups(selection, []Item{item, item}); err == nil {
			t.Fatalf("renamed more than one %s", kind)
		}
		mapping := selection
		mapping.DatasourceBindings = []datasourceBinding{{Source: "Original", TargetLUID: "destination"}}
		groups, err = operationGroups(mapping, []Item{item})
		if kind == "workbook" {
			if err != nil || len(groups) != 1 || !slices.Contains(groups[0].command, "Original=destination") {
				t.Fatalf("workbook binding: %v, %v", groups, err)
			}
		} else if err == nil {
			t.Fatalf("mapped a %s publication", kind)
		}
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
	if _, err := localTarget("openPayload", it); err != nil {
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

func TestDownloadUsesCurrentSelectionWithoutPreview(t *testing.T) {
	root := t.TempDir()
	var pulls [][]string
	run := func(_ context.Context, args []string) (map[string]any, error) {
		if len(args) > 2 && args[2] == "pull" {
			pulls = append(pulls, args)
			return inventoryDoc(t, `{"status":"running","operation_id":"receipt","check_status":"internal command"}`), nil
		}
		switch args[0] {
		case "env":
			return inventoryDoc(t, `{"environments":[{"alias":"reports","server_url":"https://example.test","site_content_url":"sales"}],"page":{"more_available":false}}`), nil
		case "workspace":
			doc := inventoryDoc(t, `{"workspaces":[{"name":"Local","id":"fixture","available":true,"manifest_valid":true}],"page":{"more_available":false}}`)
			doc["workspaces"].([]any)[0].(map[string]any)["root"] = root
			return doc, nil
		case "cache":
			return inventoryDoc(t, `{"status":"ready","generation":{}}`), nil
		case "content":
			doc := inventoryDoc(t, `{"page":{"more_available":false},"source":{"coverage":"complete","mode":"cache"}}`)
			doc[args[1]+"s"] = []any{}
			if args[1] == "workbook" {
				doc["workbooks"] = []any{map[string]any{"luid": "sales-1", "name": "Sales"}}
			}
			return doc, nil
		default:
			t.Fatalf("unexpected command %v", args)
			return nil, nil
		}
	}
	d := NewDirectory(run)
	raw, err := d.Inventory(t.Context(), "site", "reports")
	if err != nil {
		t.Fatal(err)
	}
	row := raw.(InventoryView).Items[0]
	ops := NewOperations(d, nil)
	s := Selection{Action: "download", Source: "site", ID: "reports", Keys: []string{row.Key}, Workspace: "Local"}
	result, err := ops.Download(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	got := result.(operationResult).Groups[0]
	want := []string{"content", "workbook", "pull", "--environment", "reports", "--workspace", "Local", "--id", "sales-1", "--include-extract=true", "--no-wait"}
	if len(pulls) != 1 || !slices.Equal(pulls[0], want) || got.OperationID != "receipt" || !got.Watching || got.Result != nil {
		t.Fatalf("pull %v, result %#v", pulls, got)
	}
	for _, change := range []func(*Selection){
		func(s *Selection) { s.Action = "upload" },
		func(s *Selection) { s.Action = "delete" },
		func(s *Selection) { s.Workspace = "Other" },
		func(s *Selection) { s.Keys = []string{"stale"} },
	} {
		invalid := s
		change(&invalid)
		if _, err := ops.Download(t.Context(), invalid); err == nil {
			t.Fatalf("accepted %#v", invalid)
		}
	}
	if len(pulls) != 1 {
		t.Fatal("submitted an invalid selection")
	}
}

func TestInspectReportsEachDownloadAndItsVerifiedLocation(t *testing.T) {
	doc := inventoryDoc(t, `{"status":"partial_failure","operation":"workbook.pull","operation_id":"fixture","tracking":{"phase":"failed","worker_alive":false},"items":[{"selector":"one","status":"succeeded","result":{"status":"pulled","artifact":{"kind":"workbook","workspace":"Local","source_luid":"one","name":"Sales","path":"artifacts/workbook/sales","canonical_path":"private"}}},{"selector":"two","status":"failed","error":{"summary":"The workbook could not be downloaded.","corrective_action":"internal command"}}]}`)
	ops := NewOperations(NewDirectory(func(ctx context.Context, args []string) (map[string]any, error) {
		if !slices.Equal(args, []string{"job", "inspect", "--operation-id", "fixture"}) {
			t.Fatal(args)
		}
		return doc, nil
	}), nil)
	raw, err := ops.Inspect(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	r := raw.(groupResult)
	if r.State != "partial" || r.Watching || r.Kind != "workbook" || r.Action != "download" || len(r.Items) != 2 || r.Items[0].Path != "artifacts/workbook/sales" || r.Items[0].Workspace != "Local" || r.Items[1].State != "failed" || r.Items[1].Message != "The workbook could not be downloaded." {
		t.Fatalf("%#v", r)
	}
	doc["tracking"].(map[string]any)["worker_alive"] = true
	if !transferStatus(doc).Watching {
		t.Fatal("stopped watching a mixed batch that is still running")
	}
}

func TestWorkbookConnectionFailureOffersMappingRecovery(t *testing.T) {
	doc := inventoryDoc(t, `{"status":"failed","operation":"workbook.publish","error":{
		"id":"workbook.publish.failed","outcome":"not_applied","upstream_code":"403132",
		"summary":"Workbook publish failed.","upstream_detail":"private connection detail"
	}}`)
	status := transferStatus(doc)
	if status.State != "failed" || status.Problem != "datasourceConnection" ||
		!strings.Contains(status.Message, "connection credentials") || strings.Contains(status.Message, "private") {
		t.Fatalf("unexpected connection failure: %+v", status)
	}
}
