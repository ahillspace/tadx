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
	doc := `{"kind":"workbook","tableau_id":"book","name":"Book","source_project_name":"Finance","canonical_payload":"Book.twb","published_datasources":[{"name":"Orders"}],"unknown_support_field":"not-for-display"}`
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readItemMetadata(item)
	if err != nil || got.Project != "Finance" || got.File != "Book.twb" || len(got.Sources) != 1 || got.Sources[0] != "Orders" {
		t.Fatalf("metadata = %+v, %v", got, err)
	}
	body, _ := json.Marshal(got)
	if strings.Contains(string(body), "not-for-display") {
		t.Fatal("displayed unrelated fields")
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
