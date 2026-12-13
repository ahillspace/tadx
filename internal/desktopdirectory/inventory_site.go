package desktopdirectory

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ahillspace/tadx/actions/cache"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/readsource"
)

func (d *Directory) site(ctx context.Context, root Root) (InventoryView, error) {
	doc, err := d.run(ctx, []string{"cache", "status", "--environment", root.ID})
	if err != nil {
		return InventoryView{}, err
	}
	status, _ := doc["status"].(string)
	view := emptyInventory()
	var generation cache.StatusGeneration
	switch {
	case status == "uninitialized":
		view.Warnings = append(view.Warnings, "The site cache has not been initialized.")
	case status == "" || doc["generation"] == nil:
		return InventoryView{}, errors.New("The site cache status is unavailable.")
	default:
		if err := decodeFields(doc["generation"], &generation); err != nil {
			return InventoryView{}, err
		}
		if generation.Stale {
			view.Warnings = append(view.Warnings, "The site cache is stale.")
		}
	}
	for _, kind := range []string{"project", "workbook", "datasource", "flow"} {
		if err := d.cachedKind(ctx, root, kind, generation.GeneratedAt, generation.Stale, &view); err != nil {
			if err := ctx.Err(); err != nil {
				return InventoryView{}, err
			}
			view.Warnings = append(view.Warnings, fmt.Sprintf("%s inventory: %s", kind, err))
		}
	}
	connectProjects(&view)
	return view, nil
}

type datasourceSearchResult struct {
	Items []datasourceChoice `json:"items"`
	More  bool               `json:"more,omitempty"`
}

type datasourceChoice struct {
	LUID       string `json:"luid"`
	Name       string `json:"name"`
	ProjectID  string `json:"projectId,omitempty"`
	Project    string `json:"project,omitempty"`
	ContentURL string `json:"contentUrl,omitempty"`
}

func (d *Directory) searchDatasources(ctx context.Context, id, name string) (datasourceSearchResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return datasourceSearchResult{}, errors.New("Enter the published data source name.")
	}
	root, err := d.RequireRoot(ctx, "site", id)
	if err != nil {
		return datasourceSearchResult{}, err
	}
	doc, err := d.run(ctx, []string{"content", "datasource", "list", "--environment", root.ID, "--name=" + name, "--limit", "25"})
	if err != nil {
		return datasourceSearchResult{}, err
	}
	var rows []struct {
		LUID        string `json:"luid"`
		Name        string `json:"name"`
		ProjectLUID string `json:"project_luid"`
		ProjectName string `json:"project_name"`
		ProjectPath string `json:"project_path"`
		ContentURL  string `json:"content_url"`
	}
	if err := decodeFields(doc["datasources"], &rows); err != nil {
		return datasourceSearchResult{}, err
	}
	result := datasourceSearchResult{Items: make([]datasourceChoice, 0, len(rows))}
	for _, row := range rows {
		if row.LUID == "" || row.Name == "" {
			continue
		}
		project := row.ProjectPath
		if project == "" {
			project = row.ProjectName
		}
		result.Items = append(result.Items, datasourceChoice{
			LUID: row.LUID, Name: row.Name, ProjectID: row.ProjectLUID, Project: project, ContentURL: row.ContentURL,
		})
	}
	page, _ := doc["page"].(map[string]any)
	result.More, _ = page["more_available"].(bool)
	return result, nil
}

// cachedKind reads one resource type. A malformed scope cannot partially supply action targets.
func (d *Directory) cachedKind(ctx context.Context, root Root, kind, generatedAt string, stale bool, view *InventoryView) error {
	doc, err := d.run(ctx, []string{"content", kind, "list", "--environment", root.ID, "--cache", "--all"})
	if err != nil {
		return err
	}
	if env, ok := doc["environment"]; ok && env != root.ID {
		return errors.New("The cached environment changed.")
	}
	if site, ok := doc["site"]; ok && site != root.Site {
		return errors.New("The cached site changed.")
	}
	page, _ := doc["page"].(map[string]any)
	more, ok := page["more_available"].(bool)
	if !ok {
		return errors.New("Missing cached inventory coverage.")
	}
	var source readsource.Metadata
	if err := decodeFields(doc["source"], &source); err != nil {
		return err
	}
	if source.Mode != "" && source.Mode != readsource.Cache {
		return errors.New("Unexpected cache read mode.")
	}
	value, ok := doc[kind+"s"]
	if !ok {
		return errors.New("Missing cached resource list.")
	}
	var rows []struct {
		LUID        string `json:"luid"`
		Name        string `json:"name"`
		Parent      string `json:"parent_luid"`
		Project     string `json:"project_luid"`
		URL         string `json:"webpage_url"`
		Description string `json:"description"`
		Updated     string `json:"updated_at"`
	}
	if err := decodeFields(value, &rows); err != nil {
		return err
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.LUID == "" || strings.TrimSpace(row.LUID) != row.LUID || row.Name == "" || seen[row.LUID] {
			return errors.New("Invalid or duplicate cached item identity.")
		}
		seen[row.LUID] = true
	}
	if more || source.Coverage != readsource.CoverageComplete {
		view.Warnings = append(view.Warnings, kind+" inventory is incomplete.")
	}
	if source.Stale && !stale {
		view.Warnings = append(view.Warnings, kind+" inventory is stale.")
	}
	if source.CacheWarning != "" {
		view.Warnings = append(view.Warnings, source.CacheWarning)
	}
	var warnings []string
	if err := decodeFields(doc["warnings"], &warnings); err != nil {
		return err
	}
	view.Warnings = append(view.Warnings, warnings...)
	observed := source.ObservedAt
	if observed == "" {
		observed = generatedAt
	}
	state := "Cached"
	if stale || source.Stale {
		state = "Cached, stale"
	}
	serverOrigin, _ := artifact.NormalizeServerOrigin(root.Server)
	for _, row := range rows {
		if kind == "project" {
			view.Projects = append(view.Projects, Project{ID: row.LUID, Name: row.Name, Parent: row.Parent})
			continue
		}
		item := Item{Key: directoryKey(root, kind, "", row.LUID), Name: row.Name, Kind: kind, LUID: row.LUID, Project: row.Project,
			State: state, Detail: row.Description, Updated: row.Updated, Observation: observed, Actions: []string{"download", "lineage"}}
		if row.URL != "" && row.URL == strings.TrimSpace(row.URL) && !strings.Contains(row.URL, `\`) {
			origin, err := artifact.NormalizeServerOrigin(row.URL)
			if err == nil && origin == serverOrigin {
				item.URL = row.URL
				item.Actions = append(item.Actions, "openRemote")
			}
		}
		view.Items = append(view.Items, item)
	}
	return nil
}

func connectProjects(view *InventoryView) {
	byID := make(map[string]int, len(view.Projects))
	for i, p := range view.Projects {
		byID[p.ID] = i
	}
	// A cache can contain an accessible item without its project. Preserve the
	// item under a display-only folder. Keep missing project IDs out of upload.
	unknown := "(no project)"
	for _, item := range view.Items {
		if item.Project != "" {
			if _, exists := byID[item.Project]; !exists {
				byID[item.Project] = -1
			}
		}
	}
	for {
		if _, exists := byID[unknown]; !exists {
			break
		}
		unknown += "?"
	}
	for i := range view.Items {
		item := &view.Items[i]
		name := "Unknown project"
		if item.Project == "" {
			item.Project = unknown
		}
		if at, exists := byID[item.Project]; !exists || at < 0 {
			byID[item.Project] = len(view.Projects)
			view.Projects = append(view.Projects, Project{ID: item.Project, Name: name, Unavailable: true})
		}
	}
	// Sever a missing parent or one edge in a cycle so every project and its
	// items remain reachable. This affects display hierarchy only.
	done := make(map[string]bool, len(byID))
	for _, project := range view.Projects {
		if done[project.ID] {
			continue
		}
		chain := map[string]bool{}
		id := project.ID
		for id != "" && !done[id] {
			i := byID[id]
			p := &view.Projects[i]
			chain[id] = true
			parentIndex, known := byID[p.Parent]
			switch {
			case p.Parent == "":
			case !known || view.Projects[parentIndex].Unavailable:
				view.Warnings = append(view.Warnings, "Parent project unavailable for "+p.Name+".")
				p.Parent = ""
			case chain[p.Parent]:
				view.Warnings = append(view.Warnings, "Cyclic project hierarchy at "+p.Name+".")
				p.Parent = ""
			}
			id = p.Parent
		}
		for id := range chain {
			done[id] = true
		}
	}
}
