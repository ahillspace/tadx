// Package project resolves exact Tableau project identities without HTTP behavior.
package project

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/ahillspace/tadx/internal/identity"
	tableauproject "github.com/ahillspace/tadx/internal/tableau/project"
)

const resolutionPageSize = 1000

// Client is the narrow docs-only Tableau project seam.
type Client interface {
	List(context.Context, tableauproject.ListRequest) (tableauproject.Page, error)
}

// ListRequest selects one bounded project page.
type ListRequest = tableauproject.ListRequest

// Project is one normalized authoritative project.
type Project struct {
	LUID string
	Name string
	// Path preserves names for display; selectors require a unique path match.
	Path                            string
	PathUnavailableReason           string
	Description                     string
	ParentLUID                      string
	OwnerLUID                       string
	TopLevel                        *bool
	ContentPermissions              string
	ControllingPermissionsProjectID string
	CreatedAt                       string
	UpdatedAt                       string
	ProjectCount                    *int
	WorkbookCount                   *int
	ViewCount                       *int
	DatasourceCount                 *int
	RequestID                       string
}

// Page is one bounded normalized project page.
type Page struct {
	Number    int
	Size      int
	Total     int
	Items     []Project
	RequestID string
}

// Adapter isolates project identity rules from actions.
type Adapter struct {
	client    Client
	discovery *resolutionPhase
}

// NewAdapter creates a project resource adapter.
func NewAdapter(client Client) *Adapter { return &Adapter{client: client} }

// DiscoveryPaths shares one lazy hierarchy across read-only lookups.
type DiscoveryPaths struct{ *Adapter }

// NewDiscoveryPaths creates a resolver for one discovery invocation.
// The original adapter continues to load fresh state for each resolution phase.
func NewDiscoveryPaths(adapter *Adapter) *DiscoveryPaths {
	if adapter == nil {
		return &DiscoveryPaths{}
	}
	return &DiscoveryPaths{&Adapter{client: adapter.client, discovery: &resolutionPhase{}}}
}

// ResolveProjectPath looks up a display path for an already selected resource.
// Keep a missing project from being reported as a missing content item.
func (d *DiscoveryPaths) ResolveProjectPath(ctx context.Context, luid string) (string, error) {
	luid = strings.TrimSpace(luid)
	if luid == "" {
		return "", errors.New("project path resolution requires authoritative LUIDs")
	}
	index, err := d.inventory(ctx)
	if err != nil {
		return "", err
	}
	return index.resolvePath(luid)
}

type resolutionPhaseKey struct{ adapter *Adapter }
type resolutionPhase struct {
	once  sync.Once
	index *pathIndex
	err   error
}

// BeginProjectResolution scopes related lookups to one lazy hierarchy snapshot.
// Every validation phase, including prewrite revalidation, needs a fresh context.
func (a *Adapter) BeginProjectResolution(ctx context.Context) context.Context {
	return context.WithValue(ctx, resolutionPhaseKey{a}, &resolutionPhase{})
}

func (a *Adapter) inventory(ctx context.Context) (*pathIndex, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	phase, _ := ctx.Value(resolutionPhaseKey{a}).(*resolutionPhase)
	if phase == nil && a != nil {
		phase = a.discovery
	}
	if phase == nil {
		return a.loadHierarchy(ctx)
	}
	phase.once.Do(func() {
		phase.index, phase.err = a.loadHierarchy(ctx)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return phase.index, phase.err
}

// ListProjects returns exactly one validated upstream page.
func (a *Adapter) ListProjects(ctx context.Context, input ListRequest) (Page, error) {
	if a == nil || a.client == nil {
		return Page{}, errors.New("project resource adapter is not configured")
	}
	upstream, err := a.client.List(ctx, input)
	if err != nil {
		return Page{}, err
	}
	if err := validatePage(upstream, input.PageNumber, input.PageSize); err != nil {
		return Page{}, err
	}
	items := make([]Project, len(upstream.Items))
	seen := make(map[string]tableauproject.Project, len(upstream.Items))
	for index, item := range upstream.Items {
		if err := recordProject(seen, item); err != nil {
			return Page{}, err
		}
		items[index] = normalize(item, "")
	}
	return Page{Number: upstream.Number, Size: upstream.Size, Total: upstream.Total, Items: items, RequestID: upstream.TableauRequestID}, nil
}

// ResolveProject resolves one LUID or exact slash-delimited path.
func (a *Adapter) ResolveProject(ctx context.Context, selector identity.Selector) (Project, error) {
	return a.resolveProject(ctx, selector, false)
}

// ValidateProjectPath requires a unique literal hierarchy path before content selection.
func (a *Adapter) ValidateProjectPath(ctx context.Context, path string) error {
	_, err := a.ResolveProject(ctx, identity.Selector{ProjectPath: path})
	return err
}

// ResolveProjectSelectorPath accepts the Imported display label only when no real
// top-level project occupies that label. The returned path retains Tableau's name.
func (a *Adapter) ResolveProjectSelectorPath(ctx context.Context, path string) (string, error) {
	project, err := a.resolveProject(ctx, identity.Selector{ProjectPath: path}, true)
	return project.Path, err
}

func (a *Adapter) resolveProject(ctx context.Context, selector identity.Selector, importedAlias bool) (Project, error) {
	if selector.LUID == "" && strings.TrimSpace(selector.ProjectPath) == "" {
		return Project{}, errors.New("project LUID or exact project path is required")
	}
	index, err := a.inventory(ctx)
	if err != nil {
		return Project{}, err
	}
	if item, exists := index.byID[string(selector.LUID)]; exists {
		path, err := index.resolvePath(item.LUID)
		if err != nil {
			return Project{}, err
		}
		project := normalize(item, path)
		project.RequestID = index.requestID
		return project, nil
	}
	if err := index.requireComplete(); err != nil {
		return Project{}, err
	}
	if selector.LUID != "" {
		_, err := identity.Resolve(selector, nil)
		return Project{}, err
	}
	// Validate paths in LUID order so the first hierarchy error is deterministic.
	candidates := make([]identity.Candidate, 0, len(index.byID))
	for _, id := range slices.Sorted(maps.Keys(index.byID)) {
		path, pathErr := index.resolvePath(id)
		if pathErr != nil {
			return Project{}, pathErr
		}
		candidates = append(candidates, identity.Candidate{LUID: identity.LUID(id), Name: index.byID[id].Name, ProjectPath: path})
	}
	if importedAlias && strings.EqualFold(selector.ProjectPath, "Imported") {
		occupied := false
		for _, candidate := range candidates {
			if strings.EqualFold(candidate.ProjectPath, "Imported") {
				occupied = true
				break
			}
		}
		if !occupied {
			selector.ProjectPath = "(imported)"
		}
	}
	resolved, err := identity.Resolve(selector, candidates)
	if err != nil {
		return Project{}, err
	}
	project := normalize(index.byID[string(resolved.LUID)], resolved.ProjectPath)
	project.RequestID = index.requestID
	return project, nil
}

// ResolveProjectPath returns the hierarchy display path for one authoritative LUID.
// Literal slash names can produce identical paths for distinct project LUIDs.
func (a *Adapter) ResolveProjectPath(ctx context.Context, luid string) (string, error) {
	project, err := a.ResolveProject(ctx, identity.Selector{LUID: identity.LUID(luid)})
	return project.Path, err
}

// ResolveProjectPaths returns hierarchy display paths for authoritative LUIDs
// from one project inventory traversal.
func (a *Adapter) ResolveProjectPaths(ctx context.Context, luids []string) (map[string]string, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("project resource adapter is not configured")
	}
	if len(luids) == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return map[string]string{}, nil
	}
	for _, id := range luids {
		if strings.TrimSpace(id) == "" {
			return nil, errors.New("project path resolution requires authoritative LUIDs")
		}
	}
	index, err := a.inventory(ctx)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]string, len(luids))
	for _, luid := range luids {
		luid = strings.TrimSpace(luid)
		if _, exists := paths[luid]; exists {
			continue
		}
		path, pathErr := index.resolvePath(luid)
		if pathErr != nil {
			return nil, pathErr
		}
		paths[luid] = path
	}
	return paths, nil
}

// FindProjectCollisions returns case-insensitive sibling-name collisions.
func (a *Adapter) FindProjectCollisions(ctx context.Context, name, parentLUID string) ([]Project, error) {
	nameKey := identity.CollisionNameKey(name)
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("project collision check requires a name")
	}
	index, err := a.inventory(ctx)
	if err != nil {
		return nil, err
	}
	if err := index.requireComplete(); err != nil {
		return nil, err
	}
	var ids []string
	for id, item := range index.byID {
		if identity.CollisionNameKey(item.Name) != nameKey {
			continue
		}
		possibleSibling := item.ParentLUID == parentLUID
		if item.MissingParent() {
			// A nested row may belong to any parent, but never to the root.
			// Keep it for path validation in deterministic LUID order.
			possibleSibling = parentLUID != ""
		}
		if possibleSibling {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	matches := make([]Project, 0, len(ids))
	for _, id := range ids {
		path, pathErr := index.resolvePath(id)
		if pathErr != nil {
			return nil, pathErr
		}
		project := normalize(index.byID[id], path)
		project.RequestID = index.requestID
		matches = append(matches, project)
	}
	return matches, nil
}

// NormalizeMutationProject builds a canonical path from the authoritative
// mutation response without waiting for the new identity to enter the search index.
func (a *Adapter) NormalizeMutationProject(ctx context.Context, item tableauproject.Project) (Project, error) {
	item.LUID = strings.TrimSpace(item.LUID)
	if item.LUID == "" || strings.TrimSpace(item.Name) == "" {
		return Project{}, errors.New("project mutation returned an incomplete authoritative identity")
	}
	if item.MissingParent() {
		return Project{}, fmt.Errorf("nested project %q omitted its parent identity", item.LUID)
	}
	path := item.Name
	if item.ParentLUID != "" {
		parentPath, err := a.ResolveProjectPath(ctx, item.ParentLUID)
		if err != nil {
			return Project{}, fmt.Errorf("resolve project mutation parent %q: %w", item.ParentLUID, err)
		}
		path = parentPath + "/" + item.Name
	}
	return normalize(item, path), nil
}

func (a *Adapter) loadHierarchy(ctx context.Context) (*pathIndex, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("project resource adapter is not configured")
	}
	byLUID := make(map[string]tableauproject.Project)
	expectedTotal, expectedSize := -1, -1
	for pageNumber := 1; pageNumber <= 1000; pageNumber++ {
		page, err := a.client.List(ctx, tableauproject.ListRequest{PageNumber: pageNumber, PageSize: resolutionPageSize})
		if err != nil {
			return nil, err
		}
		if err := validatePage(page, pageNumber, resolutionPageSize); err != nil {
			return nil, err
		}
		if expectedTotal < 0 {
			expectedTotal, expectedSize = page.Total, page.Size
		} else if page.Total != expectedTotal {
			return nil, fmt.Errorf("project pagination total changed from %d to %d", expectedTotal, page.Total)
		} else if page.Size != expectedSize {
			return nil, fmt.Errorf("project pagination size changed from %d to %d", expectedSize, page.Size)
		}
		for _, item := range page.Items {
			if err := recordProject(byLUID, item); err != nil {
				return nil, err
			}
		}
		if pageNumber*page.Size >= page.Total {
			return &pathIndex{byID: byLUID, total: expectedTotal, paths: make(map[string]string), requestID: page.TableauRequestID}, nil
		}
	}
	return nil, errors.New("project hierarchy exceeded the 1000-page resolution bound")
}

func validatePage(page tableauproject.Page, requestedNumber, requestedSize int) error {
	if requestedNumber <= 0 || requestedSize <= 0 {
		return errors.New("project page number and size must be positive")
	}
	if page.Number != requestedNumber || page.Size <= 0 || page.Size > requestedSize || page.Total < 0 {
		return fmt.Errorf("project list returned inconsistent pagination number=%d size=%d total=%d", page.Number, page.Size, page.Total)
	}
	offset := (page.Number - 1) * page.Size
	if offset > page.Total || len(page.Items) > page.Size || offset+len(page.Items) > page.Total {
		return fmt.Errorf("project list returned inconsistent page item count %d", len(page.Items))
	}
	return nil
}

func recordProject(items map[string]tableauproject.Project, item tableauproject.Project) error {
	item.LUID = strings.TrimSpace(item.LUID)
	if item.LUID == "" || strings.TrimSpace(item.Name) == "" {
		return errors.New("project list returned an incomplete authoritative identity")
	}
	if current, exists := items[item.LUID]; exists && !reflect.DeepEqual(current, item) {
		return fmt.Errorf("Tableau project list returned conflicting records for LUID %q", item.LUID)
	}
	items[item.LUID] = item
	return nil
}

type pathIndex struct {
	requestID string
	mu        sync.Mutex
	byID      map[string]tableauproject.Project
	total     int
	paths     map[string]string
}

// Agreeing duplicates establish a known LUID, but can hide another project
// when checking for a unique path, a missing ID or an available sibling name.
func (i *pathIndex) requireComplete() error {
	if len(i.byID) != i.total {
		return fmt.Errorf("project hierarchy is incomplete: received %d distinct projects, expected %d", len(i.byID), i.total)
	}
	return nil
}

func (i *pathIndex) resolvePath(luid string) (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.path(luid, make(map[string]bool))
}

func (i *pathIndex) path(luid string, visiting map[string]bool) (string, error) {
	if path, exists := i.paths[luid]; exists {
		return path, nil
	}
	item, exists := i.byID[luid]
	if !exists {
		if err := i.requireComplete(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("project %q references a missing parent", luid)
	}
	if visiting[luid] {
		return "", fmt.Errorf("project hierarchy contains a cycle at %q", luid)
	}
	if item.MissingParent() {
		return "", fmt.Errorf("nested project %q omitted its parent identity", luid)
	}
	visiting[luid] = true
	path := item.Name
	if item.ParentLUID != "" {
		parent, err := i.path(item.ParentLUID, visiting)
		if err != nil {
			return "", err
		}
		path = parent + "/" + item.Name
	}
	delete(visiting, luid)
	i.paths[luid] = path
	return path, nil
}

func normalize(item tableauproject.Project, path string) Project {
	topLevel := item.TopLevel
	if topLevel == nil && item.ParentLUID == "" {
		topLevel = new(true)
	}
	return Project{
		LUID: item.LUID, Name: item.Name, Path: path, Description: item.Description,
		ParentLUID: item.ParentLUID, OwnerLUID: item.OwnerLUID, TopLevel: topLevel,
		ContentPermissions: item.ContentPermissions, ControllingPermissionsProjectID: item.ControllingPermissionsProjectID,
		CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, ProjectCount: item.ProjectCount,
		WorkbookCount: item.WorkbookCount, ViewCount: item.ViewCount, DatasourceCount: item.DatasourceCount,
	}
}
