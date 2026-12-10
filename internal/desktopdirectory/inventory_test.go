package desktopdirectory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func inventoryDoc(t *testing.T, raw string) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestDirectoryUsesConfiguredIdentityAndCachedActions(t *testing.T) {
	site := "retail"
	var commands []string
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		commands = append(commands, strings.Join(args, " "))
		switch strings.Join(args[:2], " ") {
		case "env list":
			doc := inventoryDoc(t, `{"page":{"more_available":false},"environments":[{"alias":"reports","default":true,"server_url":"https://example.test","pat_secret_env":"private-name"}]}`)
			doc["environments"].([]any)[0].(map[string]any)["site_content_url"] = site
			return doc, nil
		case "workspace list":
			return nil, errors.New("Registry is unavailable.")
		case "cache status":
			return inventoryDoc(t, `{"status":"ready","generation":{"stale":true,"generated_at":"yesterday"}}`), nil
		case "cache refresh":
			return map[string]any{"status": "success", "private": "do not return"}, nil
		}
		if args[0] != "content" || !slices.Contains(args, "--cache") {
			t.Fatalf("unexpected command %q", args)
		}
		doc := inventoryDoc(t, `{"page":{"more_available":false},"source":{"coverage":"complete","stale":false,"mode":"cache"}}`)
		switch args[1] {
		case "project":
			doc["projects"] = inventoryDoc(t, `{"rows":[{"name":"A","luid":"A","parent_luid":"B"},{"name":"B","luid":"B","parent_luid":"A"}]}`)["rows"]
		case "datasource":
			doc["datasources"] = inventoryDoc(t, `{"rows":[{"luid":"ds","name":"Sales","project_luid":"A","webpage_url":"https://EXAMPLE.test:443/#/site/retail/datasources/1"},{"luid":"other","name":"Sales","project_luid":"gone","webpage_url":"https://elsewhere.test/secret"}]}`)["rows"]
		case "flow":
			return nil, errors.New("The cached flow scope is unavailable.")
		default:
			doc[args[1]+"s"] = []any{}
		}
		return doc, nil
	}
	d := NewDirectory(run)
	ctx := t.Context()
	roots, err := d.Roots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := roots.(RootView)
	if len(r.Sites) != 1 || r.Sites[0].Site != site || len(r.Warnings) != 1 {
		t.Fatalf("roots %#v", r)
	}
	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "private-name") {
		t.Fatal("Returned CLI configuration internals")
	}
	result, err := d.Inventory(ctx, "site", "reports")
	if err != nil {
		t.Fatal(err)
	}
	v := result.(InventoryView)
	if len(v.Items) != 2 || len(v.Projects) != 3 || len(v.Warnings) == 0 {
		t.Fatalf("site view %#v", v)
	}
	item := v.Items[0]
	if !slices.Contains(item.Actions, "openRemote") || slices.Contains(v.Items[1].Actions, "openRemote") || item.State != "Cached, stale" {
		t.Fatalf("item actions %#v", v.Items)
	}
	if v.Projects[0].Parent != "" && v.Projects[1].Parent != "" {
		t.Fatalf("inaccessible project cycle %#v", v.Projects)
	}
	if _, err = d.RequireProject(ctx, "reports", "gone"); err == nil {
		t.Fatal("synthetic project accepted for upload")
	}
	if _, err = d.Resolve(ctx, "site", "reports", "download", []string{item.Key, item.Key}); err == nil {
		t.Fatal("duplicate selection accepted")
	}
	selected, err := d.Resolve(ctx, "site", "reports", "openRemote", []string{item.Key})
	if err != nil || selected[0].URL == "" || selected[0].LUID != "ds" {
		t.Fatalf("selection %v %v", selected, err)
	}
	site = "other"
	if _, err = d.Resolve(ctx, "site", "reports", "download", []string{item.Key}); err == nil {
		t.Fatal("old selection accepted on a different site")
	}
	if _, err = d.Inventory(ctx, "site", " reports "); err == nil {
		t.Fatal("inexact alias accepted")
	}
	for _, cmd := range commands {
		if strings.Contains(cmd, "cache refresh") {
			t.Fatalf("browsing refreshed remote inventory %q", cmd)
		}
	}
	if _, err = d.Refresh(ctx, "reports"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(commands, "cache refresh --environment reports --scope projects,workbooks,datasources,flows") {
		t.Fatal("missing scoped refresh")
	}
}

func TestDirectoryLocalFilesAndActionsStayWithinWorkspace(t *testing.T) {
	root := t.TempDir()
	status := inventoryDoc(t, `{"workspace":{"name":"Studio","id":"ws"},"artifacts":{"scan_complete":true,"more_available":false,"artifacts":[
	{"kind":"datasource","luid":"ds-1","name":"Sales","path":"artifacts/datasource/Sales","canonical_path":"artifacts/datasource/Sales/Sales.tdsx","state":"dirty","source_site":"Retail"},
	{"kind":"lineage","luid":"ds-1","name":"Sales","path":"artifacts/lineage/Sales","state":"clean"},
	{"kind":"flow","luid":"fl","name":"Flow","path":"artifacts/flow/Flow","state":"missing","reason":"missing_payload"},
	{"kind":"workbook","luid":"wb","name":"Book","path":"artifacts/workbook/Book","state":"clean","canonical_path":"artifacts/datasource/Sales/Sales.tdsx"},
	{"kind":"workbook","luid":"bad","name":"Bad","path":"../../outside","state":"clean"}]}}`)
	status["workspace"].(map[string]any)["root"] = root
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		switch strings.Join(args, " ") {
		case "workspace list --all":
			doc := inventoryDoc(t, `{"page":{"more_available":false},"workspaces":[{"name":"Studio","id":"ws","available":true,"manifest_valid":true,"default":true}]}`)
			doc["workspaces"].([]any)[0].(map[string]any)["root"] = root
			return doc, nil
		case "workspace status --workspace Studio --all":
			return status, nil
		default:
			t.Fatalf("unexpected args %q", args)
			return nil, nil
		}
	}
	d := NewDirectory(run)
	result, err := d.Inventory(t.Context(), "workspace", "Studio")
	if err != nil {
		t.Fatal(err)
	}
	v := result.(InventoryView)
	if len(v.Items) != 5 {
		t.Fatalf("local items %v", v.Items)
	}
	first, lineage, missing, foreign, unsafe := v.Items[0], v.Items[1], v.Items[2], v.Items[3], v.Items[4]
	if !slices.Contains(first.Actions, "upload") || !slices.Contains(first.Actions, "openPayload") || first.File != "Sales.tdsx" || first.SourceSite != "Retail" {
		t.Fatalf("local source %v", first)
	}
	if !slices.Contains(lineage.Actions, "openMetadata") || slices.Contains(lineage.Actions, "upload") || slices.Contains(lineage.Actions, "openPayload") {
		t.Fatalf("lineage actions %v", lineage)
	}
	if len(missing.Actions) != 0 || missing.Detail == "" || slices.Contains(foreign.Actions, "openPayload") || len(unsafe.Actions) != 0 {
		t.Fatalf("unmanageable rows %#v", v.Items)
	}
	out, _ := json.Marshal(v)
	if strings.Contains(string(out), root) || strings.Contains(string(out), "../../outside") {
		t.Fatalf("exposed unsafe path %s", out)
	}
	if _, err = d.Resolve(t.Context(), "workspace", "Studio", "upload", []string{lineage.Key}); err == nil {
		t.Fatal("resolved disallowed action")
	}
	rows, err := d.Resolve(t.Context(), "workspace", "Studio", "openPayload", []string{first.Key})
	if err != nil || !reflect.DeepEqual(rows, []Item{first}) {
		t.Fatalf("local selection %v %v", rows, err)
	}
	status["workspace"].(map[string]any)["root"] = filepath.Join(root, "rebound")
	if _, err = d.Resolve(t.Context(), "workspace", "Studio", "openPayload", []string{first.Key}); err == nil {
		t.Fatal("workspace rebinding accepted")
	}
}
