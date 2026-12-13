package value

import "strings"

// CanonicalContentType maps documented native label target spellings to the
// stable command names while leaving unknown values unchanged.
func CanonicalContentType(s string) string {
	switch strings.ToLower(s) {
	case "database":
		return "database"
	case "table":
		return "table"
	case "column":
		return "column"
	case "datasource", "data_source", "data-source":
		return "datasource"
	case "flow":
		return "flow"
	default:
		return s
	}
}

type MetadataQuery struct {
	LUID, MetadataID, Name, Text, ParentLUID, Cursor string
	Limit                                            int
	OmitTags                                         bool
}

type MetadataUpdate struct{ Description, ContactLUID *string }

type MetadataDatasourceDescriptions struct {
	LUID             string
	Identity         MetadataIdentity
	Description      *string
	Tags             []string
	TagsObserved     bool
	Fields           []FieldDescription
	Complete         bool
	ObservedAt       string
	TableauRequestID string
}

// MetadataAuditCoverage describes one bounded connection in the published-source
// audit. Unknown provider coverage is encoded as null rather than zero.
type MetadataAuditCoverage struct {
	TotalCount  *int  `json:"total_count"`
	HasNextPage *bool `json:"has_next_page"`
	Omitted     *int  `json:"omitted"`
}

type MetadataAuditField struct {
	FieldDescription
	ReferencedFields         []MetadataIdentity     `json:"referenced_fields,omitempty"`
	Sheets                   []MetadataIdentity     `json:"sheets,omitempty"`
	UpstreamColumnsCoverage  MetadataAuditCoverage  `json:"upstream_columns_coverage"`
	ReferencedFieldsCoverage *MetadataAuditCoverage `json:"referenced_fields_coverage,omitempty"`
	SheetsCoverage           *MetadataAuditCoverage `json:"sheets_coverage,omitempty"`
}

type MetadataDatasourceAudit struct {
	Identity         MetadataIdentity      `json:"datasource"`
	Description      *string               `json:"description,omitempty"`
	Tags             []string              `json:"tags,omitempty"`
	TagsObserved     bool                  `json:"tags_observed"`
	Fields           []MetadataAuditField  `json:"fields"`
	FieldsCoverage   MetadataAuditCoverage `json:"fields_coverage"`
	Complete         bool                  `json:"provider_complete"`
	ObservedAt       string                `json:"observed_at"`
	TableauRequestID string                `json:"tableau_request_id,omitempty"`
}

type MetadataPage[T any] struct {
	Items            []T
	NextCursor       string
	Total            int
	Complete         bool
	ObservedAt       string
	TableauRequestID string
}

// MetadataIdentity preserves the distinct GraphQL and REST namespaces.
type MetadataIdentity struct {
	MetadataID string `json:"metadata_id,omitempty"`
	LUID       string `json:"luid,omitempty"`
	Name       string `json:"name"`
	Type       string `json:"type"`
}

type MetadataDatabase struct {
	MetadataIdentity
	Description    *string  `json:"description,omitempty"`
	ContactLUID    string   `json:"contact_luid,omitempty"`
	ConnectionType string   `json:"connection_type,omitempty"`
	FilePath       string   `json:"file_path,omitempty"`
	Embedded       bool     `json:"embedded"`
	Tags           []string `json:"tags,omitempty"`
	TagsObserved   bool     `json:"tags_observed"`
}

type MetadataTable struct {
	MetadataIdentity
	Description  *string          `json:"description,omitempty"`
	ContactLUID  string           `json:"contact_luid,omitempty"`
	Database     MetadataIdentity `json:"database"`
	FullName     string           `json:"full_name,omitempty"`
	Schema       string           `json:"schema,omitempty"`
	Tags         []string         `json:"tags,omitempty"`
	TagsObserved bool             `json:"tags_observed"`
}

type MetadataColumn struct {
	MetadataIdentity
	Description  *string          `json:"description,omitempty"`
	Table        MetadataIdentity `json:"table"`
	RemoteType   string           `json:"remote_type,omitempty"`
	Nullable     *bool            `json:"nullable,omitempty"`
	Tags         []string         `json:"tags,omitempty"`
	TagsObserved bool             `json:"tags_observed"`
}

type DescriptionObservation struct {
	Value            *string  `json:"value,omitempty"`
	SourceMetadataID string   `json:"source_metadata_id"`
	Attribute        string   `json:"attribute"`
	Distance         *int     `json:"distance,omitempty"`
	Edges            []string `json:"edges,omitempty"`
}

type FieldDescription struct {
	MetadataID         string                   `json:"metadata_id"`
	Name               string                   `json:"name"`
	FullyQualifiedName string                   `json:"fully_qualified_name"`
	Type               string                   `json:"type,omitempty"`
	Role               string                   `json:"role,omitempty"`
	DataType           string                   `json:"data_type,omitempty"`
	Aggregation        string                   `json:"aggregation,omitempty"`
	DefaultFormat      string                   `json:"default_format,omitempty"`
	SemanticRole       string                   `json:"semantic_role,omitempty"`
	Formula            string                   `json:"formula,omitempty"`
	FolderName         string                   `json:"folder_name,omitempty"`
	Hidden             *bool                    `json:"hidden,omitempty"`
	RemoteField        *MetadataIdentity        `json:"remote_field,omitempty"`
	Description        *string                  `json:"description,omitempty"`
	Inherited          []DescriptionObservation `json:"inherited,omitempty"`
	InheritedObserved  bool                     `json:"inherited_observed"`
	UpstreamColumns    []MetadataColumn         `json:"upstream_columns,omitempty"`
}

// MetadataWorkbookDatasources is one exact workbook observation from Metadata API.
type MetadataWorkbookDatasources struct {
	Identity         MetadataIdentity             `json:"identity"`
	Description      *string                      `json:"description,omitempty"`
	Tags             []string                     `json:"tags,omitempty"`
	TagsObserved     bool                         `json:"tags_observed"`
	Datasources      []MetadataWorkbookDatasource `json:"datasources"`
	Complete         bool                         `json:"complete"`
	ObservedAt       string                       `json:"observed_at,omitempty"`
	TableauRequestID string                       `json:"tableau_request_id,omitempty"`
	Warnings         []string                     `json:"warnings,omitempty"`
}

type MetadataWorkbookDatasource struct {
	Identity                         MetadataIdentity   `json:"identity"`
	Kind                             string             `json:"kind"`
	Description                      *string            `json:"description,omitempty"`
	Tags                             []string           `json:"tags,omitempty"`
	TagsObserved                     bool               `json:"tags_observed"`
	Fields                           []FieldDescription `json:"fields,omitempty"`
	Parents                          []MetadataIdentity `json:"parents,omitempty"`
	Tables                           []MetadataTable    `json:"tables,omitempty"`
	Databases                        []MetadataDatabase `json:"databases,omitempty"`
	Flows                            []MetadataIdentity `json:"flows,omitempty"`
	Sheets                           []MetadataIdentity `json:"sheets,omitempty"`
	HasExtracts                      *bool              `json:"has_extracts,omitempty"`
	HasUserReference                 *bool              `json:"has_user_reference,omitempty"`
	ContainsUnsupportedCustomSQL     *bool              `json:"contains_unsupported_custom_sql,omitempty"`
	ExtractLastUpdateTime            string             `json:"extract_last_update_time,omitempty"`
	ExtractLastRefreshTime           string             `json:"extract_last_refresh_time,omitempty"`
	ExtractLastIncrementalUpdateTime string             `json:"extract_last_incremental_update_time,omitempty"`
	Complete                         bool               `json:"complete"`
	Warnings                         []string           `json:"warnings,omitempty"`
}

type LabelTarget struct {
	Type string `json:"type"`
	LUID string `json:"luid"`
}
type LabelUpdate struct {
	Value    string `json:"value"`
	Message  string `json:"message"`
	Active   bool   `json:"active"`
	Elevated bool   `json:"elevated"`
}

type ContentLabel struct {
	LUID       string `json:"luid"`
	TargetLUID string `json:"target_luid"`
	Type       string `json:"type"`
	Value      string `json:"value"`
	Category   string `json:"category"`
	Message    string `json:"message,omitempty"`
	Active     bool   `json:"active"`
	Elevated   bool   `json:"elevated"`
	OwnerLUID  string `json:"owner_luid,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

type LabelValue struct {
	Name            string `json:"name"`
	Category        string `json:"category"`
	Description     string `json:"description"`
	Internal        bool   `json:"internal"`
	ElevatedDefault bool   `json:"elevated_default"`
	BuiltIn         bool   `json:"built_in"`
}

type LabelCategory struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}
