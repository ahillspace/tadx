package desktopdirectory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPaneReadsSelectedMetadataWithoutOpeningAnExternalFile(t *testing.T) {
	root := t.TempDir()
	item := Item{Kind: "workbook", LUID: "book", Root: root, Path: "item"}
	dir := filepath.Join(root, item.Path)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "metadata.json")
	doc := `{"kind":"workbook","tableau_id":"book","name":"Book","source_server_origin":"https://reports.example.test","source_environment":"finance-connection","source_site":"finance","source_project_name":"Finance","canonical_payload":"Book.twb","portability":"source-site-bound","dependencies_acquired":true,"published_datasources":[{"name":"Orders","luid":"private-source-id","local_artifact_path":"artifacts/datasource/private-path"}],"lineage_status":"incomplete","lineage_direction":"both","lineage_depth":1,"lineage_node_count":4,"lineage_edge_count":3,"local_baseline_fingerprint":"private-sha","unknown_support_field":"not-for-display"}`
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readItemMetadata(item)
	if err != nil || got.Project != "Finance" || got.File != "Book.twb" || len(got.Sources) != 1 || got.Sources[0] != "Orders" {
		t.Fatalf("metadata = %+v, %v", got, err)
	}
	body, _ := json.Marshal(got)
	for _, text := range []string{`"server":"https://reports.example.test"`, `"environment":"finance-connection"`, `"fileType":"twb"`, `"portability":"source-site-bound"`, `"dependenciesAcquired":true`, `"lineageStatus":"incomplete"`, `"lineageDirection":"both"`, `"lineageDepth":1`, `"nodeCount":4`, `"edgeCount":3`} {
		if !strings.Contains(string(body), text) {
			t.Errorf("metadata is missing %s: %s", text, body)
		}
	}
	if strings.Contains(string(body), "not-for-display") || strings.Contains(string(body), "private-") {
		t.Fatalf("displayed unrelated fields: %s", body)
	}
	item.LUID = "other"
	if _, err := readItemMetadata(item); err == nil {
		t.Fatal("read a replaced item")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := readItemMetadata(item); err == nil {
		t.Fatal("accepted missing metadata")
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), path); err == nil {
		if _, err := readItemMetadata(item); err == nil {
			t.Fatal("accepted a linked metadata file")
		}
	}
}
