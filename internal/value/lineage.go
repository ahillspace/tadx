package value

// Expanded command output limits are independent of the larger capture bounds.
const (
	LineageFullNodeLimit = 100
	LineageFullEdgeLimit = 200
)

// LineageRequest asks for bounded relationships around an exact Tableau REST identity.
type LineageRequest struct {
	Kind, RESTLUID, Direction string
	Depth                     int
	Fields                    bool
	// Inspect and automatic pulls leave Selection nil to request asset lineage.
	Selection *LineageSelection
}

// LineageGraph retains confirmed observations when a capture is incomplete.
type LineageGraph struct {
	RootRESTLUID, RootMetadataID string
	Direction                    string
	Depth                        int
	Fields, Complete             bool
	RootFieldsComplete           bool
	MatchIDs                     []string
	Coverage                     []LineageTypeCoverage
	Failure                      *LineageFailure
	Nodes                        []LineageNode
	Edges                        []LineageEdge
	Warnings, RequestIDs         []string
	RequestIDsOmitted            int
}

// LineageNode preserves distinct Metadata and optional REST identities.
type LineageNode struct {
	MetadataID         string `json:"metadata_id"`
	TableauType        string `json:"tableau_type,omitempty"`
	FullyQualifiedName string `json:"fully_qualified_name,omitempty"`
	Kind               string `json:"kind"`
	RESTLUID           string `json:"rest_luid,omitempty"`
	Name               string `json:"name,omitempty"`
}

// LineageEdge is one factual directed relationship between Metadata identities.
type LineageEdge struct {
	FromMetadataID   string `json:"from_metadata_id"`
	ToMetadataID     string `json:"to_metadata_id"`
	Relationship     string `json:"relationship"`
	ProviderRelation string `json:"provider_relation,omitempty"`
}

// LineageFailure records bounded, sanitized provider failure context.
type LineageFailure struct {
	Provider     string `json:"provider"`
	Relation     string `json:"relation,omitempty"`
	RootKind     string `json:"root_kind"`
	RootRESTLUID string `json:"root_rest_luid"`
	RequestID    string `json:"request_id,omitempty"`
}
