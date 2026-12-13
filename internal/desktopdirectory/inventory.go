// Package desktopdirectory provides the Tableau Desktop pane's directory over TADX's public command results.
package desktopdirectory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/actions/env/profile"
	"github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/artifact"
)

// Run executes a fully constructed command in-process and returns its expanded JSON document.
type Run func(context.Context, []string) (map[string]any, error)

type Directory struct {
	run Run
}

func NewDirectory(run Run) *Directory { return &Directory{run: run} }

type Root struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Server   string `json:"server,omitempty"`
	Site     string `json:"site,omitempty"`
	Default  bool   `json:"default"`
	Problem  string `json:"problem,omitempty"`
	Identity string `json:"-"`
	Root     string `json:"-"`
}

type RootView struct {
	Sites      []Root   `json:"sites"`
	Workspaces []Root   `json:"workspaces"`
	Warnings   []string `json:"warnings"`
}

type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Parent      string `json:"parent,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type Item struct {
	Key               string   `json:"key"`
	Name              string   `json:"name"`
	Kind              string   `json:"kind"`
	LUID              string   `json:"luid,omitempty"`
	Project           string   `json:"project,omitempty"`
	Path              string   `json:"path,omitempty"`
	State             string   `json:"state,omitempty"`
	File              string   `json:"file,omitempty"`
	Detail            string   `json:"detail,omitempty"`
	SourceSite        string   `json:"sourceSite,omitempty"`
	SourceSiteLUID    string   `json:"sourceSiteLuid,omitempty"`
	SourceServer      string   `json:"sourceServer,omitempty"`
	SourceEnvironment string   `json:"sourceEnvironment,omitempty"`
	Observation       string   `json:"observation,omitempty"`
	Updated           string   `json:"updated,omitempty"`
	Actions           []string `json:"actions"`
	Root              string   `json:"-"`
	Canonical         string   `json:"-"`
	Fingerprint       string   `json:"-"`
	URL               string   `json:"-"`
}

type InventoryView struct {
	Projects []Project `json:"projects"`
	Items    []Item    `json:"items"`
	Warnings []string  `json:"warnings"`
}

func emptyInventory() InventoryView {
	return InventoryView{Projects: []Project{}, Items: []Item{}, Warnings: []string{}}
}

// decodeFields imports only the fields needed for the pane. In particular, expanded CLI
// documents can contain absolute paths and credential-store references which stay in TADX.
func decodeFields(v any, target any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, target)
}

func (d *Directory) Roots(ctx context.Context) (any, error) {
	view := RootView{Sites: []Root{}, Workspaces: []Root{}, Warnings: []string{}}
	sites, err := d.roots(ctx, "site")
	if err != nil {
		view.Warnings = append(view.Warnings, "Sites: "+err.Error())
	} else {
		view.Sites = sites
	}
	workspaces, err := d.roots(ctx, "workspace")
	if err != nil {
		view.Warnings = append(view.Warnings, "Local workspaces: "+err.Error())
	} else {
		view.Workspaces = workspaces
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return view, nil
}

func (d *Directory) CreateWorkspace(ctx context.Context, name string) (any, error) {
	doc, err := d.run(ctx, []string{"workspace", "create", "--", name})
	if err != nil {
		failure, _ := doc["error"].(map[string]any)
		if failure["outcome"] != "confirmed" {
			return nil, err
		}
		return map[string]string{"name": name, "warning": err.Error()}, nil
	}
	workspace, _ := doc["workspace"].(map[string]any)
	created, _ := workspace["name"].(string)
	if doc["status"] != "created" || created == "" {
		return nil, errors.New("Workspace creation could not be confirmed. Reload the inventory before trying again.")
	}
	return map[string]string{"name": created}, nil
}

func (d *Directory) roots(ctx context.Context, source string) ([]Root, error) {
	var command, field string
	switch source {
	case "site":
		command, field = "env", "environments"
	case "workspace":
		command, field = "workspace", "workspaces"
	default:
		return nil, errors.New("Unknown directory.")
	}
	doc, err := d.run(ctx, []string{command, "list", "--all"})
	if err != nil {
		return nil, err
	}
	page, _ := doc["page"].(map[string]any)
	if more, ok := page["more_available"].(bool); !ok || more {
		return nil, errors.New("The directory listing is incomplete.")
	}
	value, ok := doc[field]
	if !ok {
		return nil, fmt.Errorf("Missing %s listing.", field)
	}
	roots := []Root{}
	if source == "site" {
		var entries []profile.Profile
		if err := decodeFields(value, &entries); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			root := Root{ID: entry.Alias, Name: entry.Alias, Site: entry.SiteContentURL, Default: entry.Default, Problem: strings.Join(entry.Violations, " ")}
			// Use a sanitized configured endpoint for identity. Keep any configured path
			// prefix, since two environments can otherwise appear interchangeable.
			root.Server = siteEndpoint(entry.ServerURL)
			if root.Problem == "" && (entry.Status == "invalid" || root.Server == "") {
				root.Problem = "Invalid site configuration."
			}
			roots = append(roots, root)
		}
	} else {
		var entries []workspace.ListedWorkspace
		if err := decodeFields(value, &entries); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			root := Root{ID: entry.Name, Name: entry.Name, Root: entry.Root, Identity: entry.ID, Default: entry.Default, Problem: strings.Join(entry.Violations, " ")}
			if root.Problem == "" && (!entry.Available || !entry.ManifestValid || !filepath.IsAbs(entry.Root) || entry.ID == "") {
				root.Problem = "The registered workspace is unavailable."
			}
			roots = append(roots, root)
		}
	}
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		if root.ID == "" || seen[root.ID] {
			return nil, fmt.Errorf("The %s listing contains a missing or duplicate identity.", source)
		}
		seen[root.ID] = true
	}
	return roots, nil
}

func siteEndpoint(server string) string {
	u, err := url.Parse(server)
	origin, originErr := artifact.NormalizeServerOrigin(server)
	if err != nil || originErr != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(server, `\`) {
		return ""
	}
	return origin + u.EscapedPath()
}

func (d *Directory) RequireRoot(ctx context.Context, source, id string) (Root, error) {
	if id == "" || strings.TrimSpace(id) != id {
		return Root{}, errors.New("Select an exact registered directory entry.")
	}
	roots, err := d.roots(ctx, source)
	if err != nil {
		return Root{}, err
	}
	for _, root := range roots {
		if root.ID == id {
			if root.Problem != "" {
				return Root{}, errors.New(root.Problem)
			}
			return root, nil
		}
	}
	return Root{}, errors.New("The selected entry is no longer registered.")
}

func (d *Directory) Inventory(ctx context.Context, source, id string) (any, error) {
	return d.inventory(ctx, source, id)
}

func (d *Directory) inventory(ctx context.Context, source, id string) (InventoryView, error) {
	root, err := d.RequireRoot(ctx, source, id)
	if err != nil {
		return InventoryView{}, err
	}
	if source == "site" {
		return d.site(ctx, root)
	}
	return d.local(ctx, root)
}

func (d *Directory) Refresh(ctx context.Context, id string) (any, error) {
	root, err := d.RequireRoot(ctx, "site", id)
	if err != nil {
		return nil, err
	}
	_, err = d.run(ctx, []string{"cache", "refresh", "--environment", root.ID, "--scope", "projects,workbooks,datasources,flows"})
	if err != nil {
		return nil, err
	}
	return d.Inventory(ctx, "site", id)
}

func (d *Directory) RequireProject(ctx context.Context, site, id string) (Project, error) {
	root, err := d.RequireRoot(ctx, "site", site)
	if err != nil {
		return Project{}, err
	}
	// Only the real project list can supply a destination. A display folder for
	// artifacts whose project is absent from the cache can never authorize upload.
	view := emptyInventory()
	if err := d.cachedKind(ctx, root, "project", "", false, &view); err != nil {
		return Project{}, err
	}
	for _, p := range view.Projects {
		if p.ID == id {
			return p, nil
		}
	}
	return Project{}, errors.New("The selected destination project is unavailable.")
}

// Resolve binds UI keys to a fresh, single-source inventory. The caller never supplies
// CLI selectors, URLs, or local paths on behalf of a displayed item.
func (d *Directory) Resolve(ctx context.Context, source, id, action string, keys []string) ([]Item, error) {
	if len(keys) < 1 || len(keys) > 100 {
		return nil, errors.New("Select 1 to 100 items.")
	}
	wanted := make(map[string]int, len(keys))
	for i, key := range keys {
		if _, duplicate := wanted[key]; duplicate || key == "" {
			return nil, errors.New("Select unique items.")
		}
		wanted[key] = i
	}
	view, err := d.inventory(ctx, source, id)
	if err != nil {
		return nil, err
	}
	rows := make([]Item, len(keys))
	for _, item := range view.Items {
		i, found := wanted[item.Key]
		if !found {
			continue
		}
		if rows[i].Key != "" {
			return nil, errors.New("The selected item identity is ambiguous.")
		}
		if !slices.Contains(item.Actions, action) {
			return nil, errors.New("This operation is unavailable for the selected item.")
		}
		rows[i] = item
	}
	for _, row := range rows {
		if row.Key == "" {
			return nil, errors.New("A selected item is unavailable. Reload the inventory.")
		}
	}
	return rows, nil
}

func directoryKey(root Root, kind, selector, luid string) string {
	// Include the registration identity so renaming/rebinding an alias cannot
	// retarget a displayed action. The digest keeps filesystem roots off the wire.
	b, _ := json.Marshal([8]string{root.ID, root.Root, root.Identity, root.Server, root.Site, kind, selector, luid})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func relativeItemPath(value string) bool {
	return value != "." && fs.ValidPath(value) && !strings.ContainsAny(value, "\\:\x00") && filepath.IsLocal(filepath.FromSlash(value))
}

func (d *Directory) local(ctx context.Context, root Root) (InventoryView, error) {
	doc, err := d.run(ctx, []string{"workspace", "status", "--workspace", root.ID, "--all"})
	if err != nil {
		return InventoryView{}, err
	}
	if _, ok := doc["artifacts"].(map[string]any); !ok {
		return InventoryView{}, errors.New("Missing workspace artifact inventory.")
	}
	var status workspace.StatusOutput
	if err := decodeFields(doc, &status); err != nil {
		return InventoryView{}, err
	}
	if status.Workspace.Name != root.Name || root.Identity != status.Workspace.ID || filepath.Clean(status.Workspace.Root) != filepath.Clean(root.Root) {
		return InventoryView{}, errors.New("The workspace registration changed. Reload the inventory.")
	}
	view := emptyInventory()
	view.Warnings = append(view.Warnings, status.Warnings...)
	if !status.Inventory.ScanComplete || status.Inventory.MoreAvailable {
		view.Warnings = append(view.Warnings, "The workspace inventory is incomplete.")
	}
	for _, row := range status.Inventory.Items {
		item := Item{Name: row.Name, Kind: row.Kind, LUID: row.LUID, State: row.State, Detail: row.Diagnostic, Root: root.Root, Actions: []string{},
			SourceSite: row.SourceSite, SourceEnvironment: row.SourceEnvironment, SourceSiteLUID: row.SourceSiteLUID, Fingerprint: row.CurrentFingerprint}
		if row.SourceServerOrigin != "" {
			item.SourceServer, _ = artifact.NormalizeServerOrigin(row.SourceServerOrigin)
		}
		if item.Detail == "" {
			item.Detail = row.Reason
		}
		if relativeItemPath(row.Path) {
			item.Path = row.Path
		}
		if item.Name == "" {
			item.Name = item.Path
		}
		if item.Name == "" {
			item.Name = "Unidentified artifact"
		}
		item.Key = directoryKey(root, item.Kind, row.Path, item.LUID)
		if item.Path != "" && (item.State == "clean" || item.State == "dirty") {
			if item.Kind == "workbook" || item.Kind == "datasource" || item.Kind == "flow" {
				item.Actions = append(item.Actions, "upload")
			}
			item.Actions = append(item.Actions, "move", "delete", "reveal", "openMetadata")
			if relativeItemPath(row.CanonicalPath) && strings.HasPrefix(row.CanonicalPath, item.Path+"/") {
				item.Canonical = row.CanonicalPath
				item.File = path.Base(item.Canonical)
				item.Actions = append(item.Actions, "openPayload")
			}
		}
		if row.Path != "" && item.Path == "" {
			item.Detail = "The artifact path is outside its managed workspace."
		}
		view.Items = append(view.Items, item)
	}
	if err := distinctItems(view.Items); err != nil {
		return InventoryView{}, err
	}
	return view, nil
}

func distinctItems(items []Item) error {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.Key] {
			return errors.New("The inventory contains duplicate item identities.")
		}
		seen[item.Key] = true
	}
	return nil
}
