package desktopdirectory

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/artifact"
)

// Only author-facing fields leave the helper. The Tableau content ID is useful
// provenance; internal IDs, fingerprints and local paths stay in the helper.
type metadataView struct {
	Kind                 string   `json:"kind"`
	TableauID            string   `json:"tableauId,omitempty"`
	Site                 string   `json:"site,omitempty"`
	Server               string   `json:"server,omitempty"`
	Environment          string   `json:"environment,omitempty"`
	Project              string   `json:"project,omitempty"`
	Downloaded           string   `json:"downloaded,omitempty"`
	File                 string   `json:"file,omitempty"`
	FileType             string   `json:"fileType,omitempty"`
	Resource             string   `json:"resource,omitempty"`
	Portability          string   `json:"portability,omitempty"`
	DependenciesAcquired *bool    `json:"dependenciesAcquired,omitzero"`
	Sources              []string `json:"sources,omitempty"`
	Composition          string   `json:"composition,omitempty"`
	ParentSources        []string `json:"parentSources,omitempty"`
	LineageStatus        string   `json:"lineageStatus,omitempty"`
	LineageDirection     string   `json:"lineageDirection,omitempty"`
	LineageDepth         int      `json:"lineageDepth,omitzero"`
	NodeCount            *int     `json:"nodeCount,omitzero"`
	EdgeCount            *int     `json:"edgeCount,omitzero"`
	IncludesFields       *bool    `json:"includesFields,omitzero"`
}

type itemMetadata struct {
	Kind                 string                            `json:"kind"`
	LUID                 string                            `json:"tableau_id"`
	MetadataID           string                            `json:"metadata_id"`
	Site                 string                            `json:"source_site"`
	SiteLUID             string                            `json:"source_site_luid"`
	Server               string                            `json:"source_server_origin"`
	Environment          string                            `json:"source_environment"`
	Project              string                            `json:"source_project_name"`
	ProjectPath          string                            `json:"project_path"`
	Downloaded           string                            `json:"pulled_at"`
	File                 string                            `json:"canonical_payload"`
	FileType             string                            `json:"file_type"`
	Resource             string                            `json:"resource_kind"`
	Portability          string                            `json:"portability"`
	DependenciesAcquired *bool                             `json:"dependencies_acquired"`
	Published            []artifact.PublishedDatasourceRef `json:"published_datasources"`
	Composition          string                            `json:"composition_status"`
	ParentSources        []string                          `json:"parent_datasource_urls"`
	DatasourceLUID       string                            `json:"datasource_luid"`
	LineageSidecar       string                            `json:"lineage_sidecar"`
	LineagePath          string                            `json:"lineage_path"`
	LineageStatus        string                            `json:"lineage_status"`
	LineageDirection     string                            `json:"lineage_direction"`
	LineageDepth         int                               `json:"lineage_depth"`
	LineageComplete      *bool                             `json:"lineage_complete"`
	LineageNodeCount     *int                              `json:"lineage_node_count"`
	LineageEdgeCount     *int                              `json:"lineage_edge_count"`
	Direction            string                            `json:"direction"`
	Depth                int                               `json:"depth"`
	Complete             *bool                             `json:"complete"`
	Fields               *bool                             `json:"fields"`
	NodeCount            *int                              `json:"node_count"`
	EdgeCount            *int                              `json:"edge_count"`
}

func openItemDirectory(item Item) (*os.Root, error) {
	if !filepath.IsAbs(item.Root) || !relativeItemPath(item.Path) {
		return nil, errors.New("The selected item is outside the workspace.")
	}
	root, err := os.OpenRoot(item.Root)
	if err != nil {
		return nil, errors.New("The workspace is unavailable.")
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.FromSlash(item.Path))
	if err != nil {
		return nil, errors.New("The item folder is unavailable.")
	}
	return dir, nil
}

func openItemFile(dir *os.Root, name string) (*os.File, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("artifact file is not a regular file")
	}
	file, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		file.Close()
		return nil, errors.New("artifact file changed while opening it")
	}
	return file, nil
}

func readItemFile(dir *os.Root, name string, maxBytes int64) ([]byte, error) {
	file, err := openItemFile(dir, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, errors.New("artifact file could not be read within its limit")
	}
	return data, nil
}

func readMetadataRecord(dir *os.Root, item Item) (itemMetadata, error) {
	const maxMetadataBytes = 64 << 10
	var record itemMetadata
	data, err := readItemFile(dir, "metadata.json", maxMetadataBytes)
	if err != nil {
		return record, errors.New("The metadata file is missing or unreadable.")
	}
	if json.Unmarshal(data, &record) != nil || record.Kind != item.Kind || record.LUID != item.LUID {
		return record, errors.New("The metadata file is unreadable or no longer matches this item.")
	}
	return record, nil
}

func readItemMetadata(item Item) (metadataView, error) {
	dir, err := openItemDirectory(item)
	if err != nil {
		return metadataView{}, err
	}
	defer dir.Close()
	record, err := readMetadataRecord(dir, item)
	if err != nil {
		return metadataView{}, err
	}
	server, _ := artifact.NormalizeServerOrigin(record.Server)
	view := metadataView{
		Kind: record.Kind, TableauID: record.LUID, Site: cmp.Or(record.Site, record.Environment), Server: server, Environment: record.Environment,
		Project: cmp.Or(record.ProjectPath, record.Project), Downloaded: record.Downloaded, Resource: record.Resource,
		Portability: record.Portability, DependenciesAcquired: record.DependenciesAcquired, Composition: record.Composition,
		LineageStatus: record.LineageStatus, LineageDirection: cmp.Or(record.LineageDirection, record.Direction),
		LineageDepth: cmp.Or(record.LineageDepth, record.Depth), IncludesFields: record.Fields,
		NodeCount: cmp.Or(record.LineageNodeCount, record.NodeCount), EdgeCount: cmp.Or(record.LineageEdgeCount, record.EdgeCount),
	}
	if view.LineageStatus == "" {
		if complete := cmp.Or(record.LineageComplete, record.Complete); complete != nil {
			view.LineageStatus = artifact.LineageStatusIncomplete
			if *complete {
				view.LineageStatus = artifact.LineageStatusComplete
			}
		}
	}
	if file := cmp.Or(record.File, record.LineagePath); relativeItemPath(file) {
		view.File = path.Base(file)
		view.FileType = cmp.Or(record.FileType, strings.TrimPrefix(strings.ToLower(path.Ext(view.File)), "."))
	}
	for _, source := range record.Published {
		if name := cmp.Or(strings.TrimSpace(source.Name), datasourceReferenceName(source.ContentURL)); name != "" {
			view.Sources = append(view.Sources, name)
		}
	}
	for _, source := range record.ParentSources {
		if name := datasourceReferenceName(source); name != "" && !slices.Contains(view.ParentSources, name) {
			view.ParentSources = append(view.ParentSources, name)
		}
	}
	return view, nil
}

// The stored reference can be a content name or a URL. Keep the final name and
// discard credentials, hostnames, query parameters and other link details.
func datasourceReferenceName(reference string) string {
	ref, err := url.Parse(strings.TrimSpace(reference))
	if err != nil || ref.Opaque != "" || ref.Path == "" || strings.ContainsAny(ref.Path, "\\\x00") {
		return ""
	}
	name := path.Base(ref.Path)
	if name == "." || name == ".." || name == "/" {
		return ""
	}
	return name
}
