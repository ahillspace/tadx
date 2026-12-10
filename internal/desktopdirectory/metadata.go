package desktopdirectory

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Only author-facing fields leave the helper. Keep provenance IDs, fingerprints,
// file locations and unknown fields from locally edited metadata out of the pane.
type metadataView struct {
	Kind       string   `json:"kind"`
	Site       string   `json:"site,omitempty"`
	Project    string   `json:"project,omitempty"`
	Downloaded string   `json:"downloaded,omitempty"`
	File       string   `json:"file,omitempty"`
	Resource   string   `json:"resource,omitempty"`
	NodeCount  *int     `json:"nodeCount,omitempty"`
	Sources    []string `json:"sources,omitempty"`
}

func readItemMetadata(item Item) (metadataView, error) {
	var view metadataView
	if !filepath.IsAbs(item.Root) || !relativeItemPath(item.Path) {
		return view, errors.New("The selected item is outside the workspace.")
	}
	root, err := os.OpenRoot(item.Root)
	if err != nil {
		return view, errors.New("The workspace is unavailable.")
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.FromSlash(item.Path))
	if err != nil {
		return view, errors.New("The item folder is unavailable.")
	}
	defer dir.Close()
	info, err := dir.Lstat("metadata.json")
	if err != nil || !info.Mode().IsRegular() {
		return view, errors.New("The metadata file is missing or unreadable.")
	}
	file, err := dir.Open("metadata.json")
	if err != nil {
		return view, errors.New("The metadata file cannot be read.")
	}
	defer file.Close()
	const maxBytes = 64 << 10 // Managed artifact metadata limit.
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return view, errors.New("The metadata file cannot be read.")
	}
	var record struct {
		Kind        string `json:"kind"`
		LUID        string `json:"tableau_id"`
		Site        string `json:"source_site"`
		Environment string `json:"source_environment"`
		Project     string `json:"source_project_name"`
		ProjectPath string `json:"project_path"`
		Downloaded  string `json:"pulled_at"`
		File        string `json:"canonical_payload"`
		Resource    string `json:"resource_kind"`
		NodeCount   *int   `json:"node_count"`
		Published   []struct {
			Name string `json:"name"`
		} `json:"published_datasources"`
	}
	if json.Unmarshal(data, &record) != nil || record.Kind != item.Kind || record.LUID != item.LUID {
		return view, errors.New("The metadata file is unreadable or no longer matches this item.")
	}
	view = metadataView{Kind: record.Kind, Site: record.Site, Project: record.Project, Downloaded: record.Downloaded, Resource: record.Resource, NodeCount: record.NodeCount}
	if view.Site == "" {
		view.Site = record.Environment
	}
	if view.Project == "" {
		view.Project = record.ProjectPath
	}
	if relativeItemPath(record.File) {
		view.File = filepath.Base(record.File)
	}
	for _, source := range record.Published {
		if source.Name != "" {
			view.Sources = append(view.Sources, source.Name)
		}
	}
	return view, nil
}
