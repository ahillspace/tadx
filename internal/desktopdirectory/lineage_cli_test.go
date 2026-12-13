package desktopdirectory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/desktopdirectory"
)

func TestDesktopReadsLineageAndMetadataFromAManagedDownload(t *testing.T) {
	sandbox := t.TempDir()
	opts := app.Options{ConfigPath: filepath.Join(sandbox, "config.yaml")}
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		var stdout bytes.Buffer
		if code := app.Run(ctx, append(args, "--full", "--json"), &stdout, opts); code != 0 {
			return nil, fmt.Errorf("%s", stdout.String())
		}
		var doc map[string]any
		err := json.Unmarshal(stdout.Bytes(), &doc)
		return doc, err
	}
	ctx := t.Context()
	workspace := filepath.Join(sandbox, "workspace")
	if _, err := run(ctx, []string{"workspace", "create", "books", "--path", workspace}); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(sandbox, "input.twb")
	if err := os.WriteFile(payload, []byte("<workbook/>"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.NewWorkbookManager(nil).Pull(ctx, artifact.WorkbookPull{
		Workspace: workspace, Filename: "Sales.twb", PayloadPath: payload, LineageCountsKnown: true,
		Metadata: artifact.WorkbookMetadata{Name: "Sales", TableauID: "book-1", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "reports", SourceSite: "site", SourceProjectName: "Operations", SourceProjectID: "project-1"},
		Lineage: artifact.LineageDocument{Complete: true, Direction: "both", Depth: 1,
			Nodes: []artifact.LineageNode{{MetadataID: "private-book", Kind: "workbook", RESTLUID: "book-1", Name: "Sales"}, {MetadataID: "private-source", Kind: "embedded_datasource", Name: "Sales extract"}},
			Edges: []artifact.LineageEdge{{FromMetadataID: "private-book", ToMetadataID: "private-source", Relationship: "contains"}}},
	}); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(sandbox, "offline.twb")
	if err := os.WriteFile(legacy, []byte(`<workbook><datasources>
		<datasource name="federated.internal" caption="Local extract"><connection class="federated"/></datasource>
		<datasource name="Parameters"/>
		<datasource name="sqlproxy.internal" caption="Shared source"><connection class="sqlproxy" dbname="shared"/></datasource>
		</datasources><worksheets><datasources><datasource name="Worksheet source"><connection class="federated"/></datasource></datasources></worksheets></workbook>`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.NewWorkbookManager(nil).Pull(ctx, artifact.WorkbookPull{
		Workspace: workspace, Filename: "Offline.twb", PayloadPath: legacy,
		Metadata: artifact.WorkbookMetadata{Name: "Offline", TableauID: "book-2", SourceServerOrigin: "https://tableau.example.test", SourceSiteLUID: "site-1", SourceEnvironment: "reports", SourceSite: "site", SourceProjectName: "Operations", SourceProjectID: "project-1"},
	}); err != nil {
		t.Fatal(err)
	}
	d := desktopdirectory.NewDirectory(run)
	inventory, err := d.Inventory(ctx, "workspace", "books")
	if err != nil {
		t.Fatal(err)
	}
	items := inventory.(desktopdirectory.InventoryView).Items
	sales := slices.IndexFunc(items, func(item desktopdirectory.Item) bool { return item.Name == "Sales" })
	offline := slices.IndexFunc(items, func(item desktopdirectory.Item) bool { return item.Name == "Offline" })
	if sales == -1 || offline == -1 {
		t.Fatalf("workspace inventory = %+v", items)
	}
	graph, err := d.LocalLineage(ctx, "books", items[sales].Key)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := desktopdirectory.NewOperations(d, nil).Open(ctx, desktopdirectory.Selection{Action: "openMetadata", Source: "workspace", ID: "books", Keys: []string{items[sales].Key}})
	if err != nil {
		t.Fatal(err)
	}
	graphJSON, _ := json.Marshal(graph)
	metaJSON, _ := json.Marshal(meta)
	if !strings.Contains(string(graphJSON), `"name":"Sales extract"`) ||
		!strings.Contains(string(metaJSON), `"nodeCount":2`) ||
		!strings.Contains(string(metaJSON), `"project":"Operations"`) ||
		!strings.Contains(string(metaJSON), `"tableauId":"book-1"`) ||
		strings.Contains(string(graphJSON), "private-") || strings.Contains(string(graphJSON), "book-1") ||
		strings.Contains(string(metaJSON), "site-1") || strings.Contains(string(metaJSON), "project-1") {
		t.Fatalf("desktop graph = %s; metadata = %s", graphJSON, metaJSON)
	}
	fallback, err := d.LocalLineage(ctx, "books", items[offline].Key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(fallback)
	raw := string(body)
	if !strings.Contains(raw, `"kind":"embedded_datasource","name":"Local extract"`) ||
		!strings.Contains(raw, `"relationship":"contains"`) ||
		strings.Contains(raw, "federated.internal") || strings.Contains(raw, "Parameters") ||
		strings.Contains(raw, "Shared source") || strings.Contains(raw, "Worksheet source") {
		t.Fatalf("offline workbook lineage = %s", raw)
	}
}
