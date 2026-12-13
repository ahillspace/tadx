package project

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/paging"
	"github.com/ahillspace/tadx/internal/readsource"
)

const (
	defaultLimit    = 25
	maxLimit        = 10000
	cursorVersion   = 1
	maxCursorLength = 2048
)

var ownerLUIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

const ownerLUIDCursor = "owner_luid"

// Reader is the action-owned project listing seam.
type Reader interface {
	ListProjects(context.Context, PageRequest) (Page, error)
}

// ListAction lists one bounded project page.
type ListAction struct{ reader Reader }

// NewList creates a project list action.
func NewList(reader Reader) *ListAction { return &ListAction{reader: reader} }

// ValidateListInput validates bounds and continuation identity without a reader.
func ValidateListInput(input ListInput) error {
	_, err := parseInput(input)
	return err
}

// ListUsesCache validates the request before choosing a reader. Legacy snapshot
// tokens and the live owner lookup marker share the same cursor field.
func ListUsesCache(input ListInput) (bool, error) {
	selected, err := parseInput(input)
	if err != nil {
		return false, err
	}
	return input.Cache || (selected.snapshot != "" && selected.snapshot != ownerLUIDCursor), nil
}

type selection struct {
	fingerprint string
	pageNumber  int
	pageSize    int
	snapshot    string
}

func parseInput(input ListInput) (selection, error) {
	if input.All {
		if input.Limit != 0 || input.Cursor != "" {
			return selection{}, errs.New(errs.KindUsage, "--all cannot be combined with --limit or --cursor")
		}
		return selection{}, nil
	}
	fingerprint := projectFilterFingerprint(input)
	pageNumber, pageSize, snapshot, err := pageSelection(input.Cursor, input.Limit, fingerprint)
	if err != nil {
		return selection{}, errs.New(errs.KindUsage, err.Error())
	}
	return selection{fingerprint: fingerprint, pageNumber: pageNumber, pageSize: pageSize, snapshot: snapshot}, nil
}

// Execute lists one page without hidden continuation reads.
func (a *ListAction) Execute(ctx context.Context, input ListInput) (ListOutput, error) {
	selected, err := parseInput(input)
	if err != nil {
		return ListOutput{}, err
	}
	if input.All {
		out, err := a.collectAll(ctx, input)
		if err == nil && len(out.Projects) == 0 && ownerLUIDPattern.MatchString(input.OwnerName) {
			return a.listByOwnerLUID(ctx, input, selected)
		}
		return out, err
	}
	if a == nil || a.reader == nil {
		return ListOutput{}, errors.New("project list reader is not configured")
	}
	if selected.snapshot == ownerLUIDCursor && ownerLUIDPattern.MatchString(input.OwnerName) {
		return a.listByOwnerLUID(ctx, input, selected)
	}
	request := PageRequest{PageNumber: selected.pageNumber, PageSize: selected.pageSize, Name: input.Name, ParentLUID: input.ParentLUID, OwnerName: input.OwnerName, TopLevel: input.TopLevel, SnapshotCursor: selected.snapshot}
	page, err := a.readWindow(ctx, request, input.Cache)
	if err != nil {
		return ListOutput{}, err
	}
	if page.Number != selected.pageNumber || page.Size <= 0 || page.Total < 0 || len(page.Projects) > page.Size {
		return ListOutput{}, errors.New("project list reader returned inconsistent pagination")
	}
	next := ""
	if !page.SuppressContinuation && (page.SnapshotCursor != "" || page.Number*page.Size < page.Total) {
		next = encodeCursor(page.Number+1, page.Size, selected.fingerprint, page.SnapshotCursor)
	}
	out := ListOutput{
		Status: "listed", Environment: input.Environment, Site: input.Site, Projects: page.Projects,
		Page:      OutputPage{Returned: len(page.Projects), Total: page.Total, Limit: page.Size, NextCursor: next, MoreAvailable: next != "" || (page.SuppressContinuation && len(page.Projects) < page.Total)},
		RequestID: page.RequestID,
		Help:      listHelp(input.Environment, page.Projects),
	}
	if page.Total == 0 && ownerLUIDPattern.MatchString(input.OwnerName) {
		return a.listByOwnerLUID(ctx, input, selected)
	}
	return out, nil
}

// Tableau's project list supports ownerName but not owner LUID filtering.
// When the documented name filter finds no rows, a UUID-shaped selector is
// resolved against a complete inventory using authoritative owner LUIDs.
func (a *ListAction) listByOwnerLUID(ctx context.Context, input ListInput, selected selection) (ListOutput, error) {
	if a == nil || a.reader == nil {
		return ListOutput{}, errors.New("project list reader is not configured")
	}
	if input.Cache {
		return ListOutput{}, errs.New(errs.KindUsage, "owner LUID filtering requires live project inventory; remove --cache")
	}
	requestID := ""
	items, err := paging.Collect(ctx, func(ctx context.Context, state paging.State) (paging.Page[ListProject], error) {
		page, readErr := a.reader.ListProjects(ctx, PageRequest{PageNumber: state.Number, PageSize: state.Size, SnapshotCursor: state.Token, Name: input.Name, ParentLUID: input.ParentLUID, TopLevel: input.TopLevel})
		requestID = page.RequestID
		return paging.Page[ListProject]{Number: page.Number, Size: page.Size, Total: page.Total, Items: page.Projects, Token: page.SnapshotCursor}, readErr
	}, func(item ListProject) string { return item.LUID })
	if err != nil {
		return ListOutput{}, err
	}
	owned := make([]ListProject, 0)
	for _, item := range items {
		if item.OwnerLUID == input.OwnerName {
			owned = append(owned, item)
		}
	}
	if input.All {
		return ListOutput{Status: "listed", Environment: input.Environment, Site: input.Site, Projects: owned, Page: OutputPage{Returned: len(owned), Total: len(owned), Limit: maxLimit}, RequestID: requestID, Help: listHelp(input.Environment, owned)}, nil
	}
	start := len(owned)
	if selected.pageNumber <= len(owned)/selected.pageSize+1 {
		start = min((selected.pageNumber-1)*selected.pageSize, len(owned))
	}
	end := min(start+selected.pageSize, len(owned))
	page := owned[start:end]
	next := ""
	if end < len(owned) {
		next = encodeCursor(selected.pageNumber+1, selected.pageSize, selected.fingerprint, ownerLUIDCursor)
	}
	return ListOutput{Status: "listed", Environment: input.Environment, Site: input.Site, Projects: page, Page: OutputPage{Returned: len(page), Total: len(owned), Limit: selected.pageSize, NextCursor: next, MoreAvailable: next != ""}, RequestID: requestID, Help: listHelp(input.Environment, page)}, nil
}

func pageSelection(value string, requested int, expectedFilter string) (int, int, string, error) {
	if value == "" {
		if requested == 0 {
			requested = defaultLimit
		}
		if requested < 1 || requested > maxLimit {
			return 0, 0, "", fmt.Errorf("project list limit must be between 1 and %d", maxLimit)
		}
		return 1, requested, "", nil
	}
	if len(value) > maxCursorLength {
		return 0, 0, "", errs.New(errs.KindUsage, "invalid project continuation cursor")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return 0, 0, "", errs.New(errs.KindUsage, "invalid project continuation cursor")
	}
	var cursor cursorValue
	if json.Unmarshal(data, &cursor) != nil || cursor.Version != cursorVersion || cursor.Page < 2 || cursor.Size < 1 || cursor.Size > maxLimit || cursor.Filter == "" || len(cursor.Snapshot) > 1024 {
		return 0, 0, "", errs.New(errs.KindUsage, "invalid project continuation cursor")
	}
	if requested != 0 && requested != cursor.Size {
		return 0, 0, "", errs.New(errs.KindUsage, "project list limit must match the continuation cursor")
	}
	if cursor.Filter != expectedFilter {
		return 0, 0, "", errs.New(errs.KindUsage, "project continuation cursor does not match the current filters")
	}
	return cursor.Page, cursor.Size, cursor.Snapshot, nil
}

func encodeCursor(page, size int, filter, snapshot string) string {
	data, _ := json.Marshal(cursorValue{Version: cursorVersion, Page: page, Size: size, Filter: filter, Snapshot: snapshot})
	return base64.RawURLEncoding.EncodeToString(data)
}

type cursorValue struct {
	Version  int    `json:"v"`
	Page     int    `json:"p"`
	Size     int    `json:"s"`
	Filter   string `json:"f"`
	Snapshot string `json:"c,omitempty"`
}

func projectFilterFingerprint(input ListInput) string {
	data, _ := json.Marshal(struct {
		Environment string `json:"environment"`
		Site        string `json:"site"`
		Name        string `json:"name"`
		ParentLUID  string `json:"parent_luid"`
		OwnerName   string `json:"owner_name"`
		TopLevel    *bool  `json:"top_level"`
		Cache       bool   `json:"cache"`
	}{Environment: input.Environment, Site: input.Site, Name: input.Name, ParentLUID: input.ParentLUID, OwnerName: input.OwnerName, TopLevel: input.TopLevel, Cache: input.Cache})
	sum := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// collectAll follows private bounded pages and fails closed on incomplete inventories.
func (a *ListAction) collectAll(ctx context.Context, input ListInput) (ListOutput, error) {
	if a == nil || a.reader == nil {
		return ListOutput{}, errors.New("inventory reader is not configured")
	}
	requestID := ""
	items, err := paging.CollectInventory(ctx, input.Cache, func(ctx context.Context, state paging.State) (paging.Page[ListProject], error) {
		page, err := a.reader.ListProjects(ctx, PageRequest{PageNumber: state.Number, PageSize: state.Size, SnapshotCursor: state.Token, Name: input.Name, ParentLUID: input.ParentLUID, OwnerName: input.OwnerName, TopLevel: input.TopLevel})
		requestID = page.RequestID
		return paging.Page[ListProject]{Number: page.Number, Size: page.Size, Total: page.Total, Items: page.Projects, Token: page.SnapshotCursor}, err
	}, func(item ListProject) string { return item.LUID })
	if err != nil {
		return ListOutput{}, err
	}
	return ListOutput{Status: "listed", Environment: input.Environment, Site: input.Site, Projects: items, Page: OutputPage{Returned: len(items), Total: len(items), Limit: 10000}, RequestID: requestID, Help: listHelp(input.Environment, items)}, nil
}

func listHelp(environment string, items []ListProject) []string {
	if len(items) == 0 {
		return nil
	}
	return []string{commandhint.Environment(environment, "content", "project", "inspect", "--project-id", items[0].LUID)}
}

func (a *ListAction) readWindow(ctx context.Context, request PageRequest, cached bool) (Page, error) {
	if request.PageSize <= 1000 {
		return a.reader.ListProjects(ctx, request)
	}
	requestID := ""
	page, err := paging.Window(ctx, paging.State{Number: request.PageNumber, Size: request.PageSize, Token: request.SnapshotCursor}, 1000, cached, func(ctx context.Context, state paging.State) (paging.Page[ListProject], error) {
		input := request
		input.PageNumber, input.PageSize, input.SnapshotCursor = state.Number, state.Size, state.Token
		page, err := a.reader.ListProjects(ctx, input)
		requestID = page.RequestID
		return paging.Page[ListProject]{Number: page.Number, Size: page.Size, Total: page.Total, Items: page.Projects, Token: page.SnapshotCursor}, err
	}, func(item ListProject) string { return item.LUID })
	return Page{Number: page.Number, Size: page.Size, Total: page.Total, Projects: page.Items, SnapshotCursor: "", SuppressContinuation: true, RequestID: requestID}, err
}

// ListInput selects one bounded project page.
type ListInput struct {
	All         bool
	Environment string
	Site        string
	Cursor      string
	Limit       int
	Name        string
	ParentLUID  string
	OwnerName   string
	TopLevel    *bool
	Cache       bool
}

// PageRequest is the action-owned read request.
type PageRequest struct {
	PageNumber     int
	PageSize       int
	Name           string
	ParentLUID     string
	OwnerName      string
	TopLevel       *bool
	SnapshotCursor string
}

// ListProject is one complete project projection.
type ListProject struct {
	LUID                            string `json:"luid"`
	Name                            string `json:"name"`
	ParentLUID                      string `json:"parent_luid"`
	Description                     string `json:"description"`
	OwnerLUID                       string `json:"owner_luid,omitempty"`
	TopLevel                        *bool  `json:"top_level,omitempty"`
	ContentPermissions              string `json:"content_permissions,omitempty"`
	ControllingPermissionsProjectID string `json:"controlling_permissions_project_luid,omitempty"`
	CreatedAt                       string `json:"created_at,omitempty"`
	UpdatedAt                       string `json:"updated_at,omitempty"`
	ProjectCount                    *int   `json:"project_count,omitempty"`
	WorkbookCount                   *int   `json:"workbook_count,omitempty"`
	ViewCount                       *int   `json:"view_count,omitempty"`
	DatasourceCount                 *int   `json:"datasource_count,omitempty"`
}

// Page is one complete page returned by the reader.
type Page struct {
	Number               int
	Size                 int
	Total                int
	Projects             []ListProject
	RequestID            string
	SnapshotCursor       string
	SuppressContinuation bool
}

// OutputPage is bounded continuation metadata.
type OutputPage = output.Page

// ListOutput is the complete result before projection.
type ListOutput struct {
	Status      string
	Environment string
	Site        string
	Page        OutputPage
	Projects    []ListProject
	RequestID   string
	Help        []string
	Source      *readsource.Metadata
}

// ListCompactProject identifies one project and its direct parent.
type ListCompactProject struct {
	LUID                            string `json:"luid"`
	Name                            string `json:"name"`
	ParentLUID                      string `json:"parent_luid"`
	ContentPermissions              string `json:"content_permissions,omitempty"`
	ControllingPermissionsProjectID string `json:"controlling_permissions_project_luid,omitempty"`
}

// ListCompactResult is the default bounded projection.
type ListCompactResult struct {
	Status      string               `json:"status"`
	Environment string               `json:"environment,omitempty"`
	Site        string               `json:"site,omitempty"`
	Page        OutputPage           `json:"page"`
	Projects    []ListCompactProject `json:"projects"`
	Details     string               `json:"details"`
	Help        []string             `json:"help"`
	Source      *readsource.Metadata `json:"source,omitempty"`
}

// ListFullResult is the bounded expanded current page.
type ListFullResult struct {
	Status      string               `json:"status"`
	Environment string               `json:"environment,omitempty"`
	Site        string               `json:"site,omitempty"`
	Page        OutputPage           `json:"page"`
	Projects    []ListProject        `json:"projects"`
	RequestID   string               `json:"tableau_request_id,omitempty"`
	Help        []string             `json:"help"`
	Source      *readsource.Metadata `json:"source,omitempty"`
}

// CompactOutput returns explicit compact fields.
func (o ListOutput) CompactOutput() any {
	projects := make([]ListCompactProject, len(o.Projects))
	for index, project := range o.Projects {
		projects[index] = ListCompactProject{LUID: project.LUID, Name: project.Name, ParentLUID: project.ParentLUID, ContentPermissions: project.ContentPermissions, ControllingPermissionsProjectID: project.ControllingPermissionsProjectID}
	}
	return ListCompactResult{Status: o.Status, Environment: o.Environment, Site: o.Site, Page: o.Page, Projects: projects, Details: "--full", Help: o.Help, Source: o.Source}
}

// FullOutput returns the same page with bounded lifecycle fields.
func (o ListOutput) FullOutput() any {
	projects := make([]ListProject, len(o.Projects))
	copy(projects, o.Projects)
	for index := range projects {
		if projects[index].TopLevel == nil && projects[index].ParentLUID == "" {
			projects[index].TopLevel = new(true)
		}
	}
	return ListFullResult{Status: o.Status, Environment: o.Environment, Site: o.Site, Page: o.Page, Projects: projects, RequestID: o.RequestID, Help: o.Help, Source: o.Source}
}
