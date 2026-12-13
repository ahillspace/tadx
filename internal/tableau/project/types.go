// Package project implements the released Tableau project REST client family.
package project

// Project is one authoritative project row from Tableau REST.
type Project struct {
	LUID                            string
	Name                            string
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
}

// MissingParent reports an explicitly nested project without its parent identity.
func (p Project) MissingParent() bool {
	return p.ParentLUID == "" && p.TopLevel != nil && !*p.TopLevel
}

// ListRequest selects one bounded REST page.
type ListRequest struct {
	PageNumber int
	PageSize   int
	Name       string
	ParentLUID string
	OwnerName  string
	TopLevel   *bool
}

// Page is one normalized classic REST page.
type Page struct {
	Number           int
	Size             int
	Total            int
	Items            []Project
	TableauRequestID string
}

// CreateRequest describes one exact project create request.
type CreateRequest struct {
	Name               string
	Description        string
	ParentLUID         string
	ContentPermissions string
}

// UpdateRequest describes explicit bounded project metadata changes.
type UpdateRequest struct {
	LUID               string
	Name               *string
	Description        *string
	ContentPermissions *string
	ParentLUID         *string
}

// MutationResult is one authoritative project mutation result.
type MutationResult struct {
	Status           string
	Project          Project
	TableauRequestID string
}

// DeleteResult is one authoritative project deletion result.
type DeleteResult struct {
	Status           string
	ProjectLUID      string
	TableauRequestID string
}
