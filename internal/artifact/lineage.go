package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxStandaloneLineageMetadataBytes = 64 * 1024

// LineageSelection records both the user request and the effective result types.
type LineageSelection struct {
	Include       []string `json:"include,omitempty"`
	Exclude       []string `json:"exclude,omitempty"`
	Effective     []string `json:"effective"`
	InstanceTypes []string `json:"instance_types,omitempty"`
	Filtered      bool     `json:"filtered"`
}

// LineageTypeCoverage records the observed matches for one requested type.
type LineageTypeCoverage struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// LineageMetadata records source provenance for a metadata-only artifact.
type LineageMetadata struct {
	Selection          *LineageSelection `json:"selection,omitempty"`
	Kind               string            `json:"kind"`
	ResourceKind       string            `json:"resource_kind"`
	Name               string            `json:"name"`
	TableauID          string            `json:"tableau_id"`
	MetadataID         string            `json:"metadata_id,omitempty"`
	ProjectPath        string            `json:"project_path,omitempty"`
	SourceServerOrigin string            `json:"source_server_origin"`
	SourceSiteLUID     string            `json:"source_site_luid"`
	SourceEnvironment  string            `json:"source_environment"`
	SourceSite         string            `json:"source_site,omitempty"`
	PulledAt           string            `json:"pulled_at"`
	Direction          string            `json:"direction"`
	Depth              int               `json:"depth"`
	Fields             bool              `json:"fields,omitzero"`
	Complete           bool              `json:"complete"`
	NodeCount          *int              `json:"node_count,omitempty"`
	EdgeCount          *int              `json:"edge_count,omitempty"`
	LineagePath        string            `json:"lineage_path"`
	Fingerprint        string            `json:"fingerprint"`
}

// LineagePull describes one metadata-only lineage snapshot.
type LineagePull struct {
	Workspace           string
	ExpectedWorkspaceID string
	ExpectedPath        string
	Metadata            LineageMetadata
	Lineage             LineageDocument
	// CountsKnown distinguishes an observed empty graph from unavailable counts.
	CountsKnown bool
	Overwrite   bool
}

// LineagePullResult identifies one materialized metadata-only artifact.
type LineagePullResult struct {
	Path        string
	LineagePath string
	Fingerprint string
	Warnings    []string
}

// LineageManager owns metadata-only lineage persistence.
type LineageManager struct {
	now        func() time.Time
	operations directoryOperations
}

// NewLineageManager creates a metadata-only lineage manager.
func NewLineageManager(now func() time.Time) *LineageManager {
	if now == nil {
		now = time.Now
	}
	return &LineageManager{now: now, operations: defaultDirectoryOperations()}
}

// Pull creates or replaces one identity-bound metadata-only lineage artifact.
func (m *LineageManager) Pull(ctx context.Context, input LineagePull) (_ LineagePullResult, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, input.Workspace) }()
	if err := ctx.Err(); err != nil {
		return LineagePullResult{}, err
	}
	if m == nil {
		return LineagePullResult{}, errors.New("lineage artifact manager is not configured")
	}
	if err := validateLineagePull(input); err != nil {
		return LineagePullResult{}, err
	}
	origin, err := NormalizeServerOrigin(input.Metadata.SourceServerOrigin)
	if err != nil {
		return LineagePullResult{}, err
	}
	input.Metadata.SourceServerOrigin = origin
	input.Metadata.SourceSiteLUID = strings.TrimSpace(input.Metadata.SourceSiteLUID)
	workspace, err := filepath.Abs(input.Workspace)
	if err != nil {
		return LineagePullResult{}, err
	}
	if _, err := os.Stat(filepath.Join(workspace, "tadx.yaml")); err != nil {
		return LineagePullResult{}, fmt.Errorf("workspace %q does not contain tadx.yaml", workspace)
	}
	handle, err := lockWorkspace(ctx, workspace, defaultDirectoryOperations())
	if err != nil {
		return LineagePullResult{}, err
	}
	defer func() { _ = handle.Release() }()
	workspace = handle.Root()
	input.Workspace = workspace
	if err := requireWorkspaceIdentity(workspace, input.ExpectedWorkspaceID); err != nil {
		return LineagePullResult{}, err
	}
	root, err := ensureArtifactRoot(workspace, "lineage", input.Metadata.ResourceKind)
	if err != nil {
		return LineagePullResult{}, err
	}
	scope := input.Lineage.Selection.scope(input.Lineage.Direction, input.Lineage.Depth)
	target, existing, err := findStandaloneLineage(root, input.Metadata.ResourceKind, origin, input.Metadata.SourceSiteLUID, input.Metadata.TableauID, scope)
	if err != nil {
		return LineagePullResult{}, err
	}
	if existing == nil {
		target = filepath.Join(root, lineageIdentityComponent(input.Metadata.Name, origin, input.Metadata.SourceSiteLUID, input.Metadata.ResourceKind, input.Metadata.TableauID, scope))
	}
	if err := requirePullDestination(workspace, target, input.ExpectedPath); err != nil {
		return LineagePullResult{}, err
	}
	if err := validateArtifactDirectory(workspace, "lineage", target); err != nil {
		return LineagePullResult{}, err
	}
	var original string
	if existing == nil {
		if err := requireVacantPullDestination(target); err != nil {
			return LineagePullResult{}, err
		}
	} else {
		var dirty bool
		original, dirty, err = pullSnapshot(ctx, filepath.Join(target, existing.LineagePath), "", existing.Fingerprint)
		if err != nil {
			return LineagePullResult{}, err
		}
		if dirty && !input.Overwrite {
			return LineagePullResult{}, errors.New("lineage artifact is dirty; use --overwrite to replace local edits")
		}
	}

	input.Lineage = normalizedLineage(input.Lineage)
	lineageData, err := json.MarshalIndent(input.Lineage, "", "  ")
	if err != nil {
		return LineagePullResult{}, fmt.Errorf("encode lineage graph: %w", err)
	}
	lineageData = append(lineageData, '\n')
	if len(lineageData) > maxLineageBytes {
		return LineagePullResult{}, errors.New("lineage sidecar exceeds its byte limit")
	}
	fingerprintValue := fingerprint(lineageData)
	metadata := input.Metadata
	metadata.Kind = "lineage"
	metadata.Selection = input.Lineage.Selection
	metadata.PulledAt = m.now().UTC().Format(time.RFC3339Nano)
	metadata.Direction = input.Lineage.Direction
	metadata.Depth = input.Lineage.Depth
	metadata.Fields = input.Lineage.Fields
	metadata.Complete = input.Lineage.Complete
	if input.CountsKnown || input.Lineage.Complete {
		nodeCount, edgeCount := len(input.Lineage.Nodes), len(input.Lineage.Edges)
		metadata.NodeCount = &nodeCount
		metadata.EdgeCount = &edgeCount
	} else {
		metadata.NodeCount = nil
		metadata.EdgeCount = nil
	}
	metadata.LineagePath = "lineage.json"
	metadata.Fingerprint = fingerprintValue
	metadataData, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return LineagePullResult{}, fmt.Errorf("encode lineage metadata: %w", err)
	}
	metadataData = append(metadataData, '\n')
	if len(metadataData) > maxStandaloneLineageMetadataBytes {
		return LineagePullResult{}, errors.New("lineage artifact metadata exceeds its byte limit")
	}

	staging, err := os.MkdirTemp(root, ".tadx-lineage-stage-")
	if err != nil {
		return LineagePullResult{}, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	files := map[string][]byte{
		"metadata.json": metadataData,
		"lineage.json":  lineageData,
		"view.md":       []byte(standaloneLineageView(metadata)),
	}
	if err := writeStagedArtifact(staging, files, m.operations); err != nil {
		return LineagePullResult{}, err
	}
	warnings, err := replaceDirectory(ctx, workspace, staging, target, original, m.operations)
	if err != nil {
		return LineagePullResult{}, err
	}
	relative, err := filepath.Rel(workspace, target)
	if err != nil {
		return LineagePullResult{}, err
	}
	path := filepath.ToSlash(relative)
	return LineagePullResult{Path: path, LineagePath: filepath.ToSlash(filepath.Join(relative, "lineage.json")), Fingerprint: fingerprintValue, Warnings: warnings}, nil
}

// isLineageResourceKind reports whether kind is a supported standalone lineage
// resource kind. It is the single source of truth for both persistence and the
// artifacts/lineage/<resourceKind> layout recognized during inventory.
func isLineageResourceKind(kind string) bool {
	return kind == "workbook" || kind == "published_datasource" || kind == "flow"
}

// normalizedLineage returns a copy whose Nodes and Edges are non-nil so an
// empty graph serializes as JSON [] rather than null.
func normalizedLineage(document LineageDocument) LineageDocument {
	if document.Nodes == nil {
		document.Nodes = []LineageNode{}
	}
	if document.Edges == nil {
		document.Edges = []LineageEdge{}
	}
	return document
}

func validateLineagePull(input LineagePull) error {
	if strings.TrimSpace(input.Workspace) == "" || strings.TrimSpace(input.Metadata.Name) == "" || strings.TrimSpace(input.Metadata.TableauID) == "" {
		return errors.New("lineage artifact requires workspace, name, and authoritative Tableau LUID")
	}
	if !isLineageResourceKind(input.Metadata.ResourceKind) {
		return fmt.Errorf("unsupported lineage resource kind %q", input.Metadata.ResourceKind)
	}
	if strings.TrimSpace(input.Metadata.SourceEnvironment) == "" || strings.TrimSpace(input.Metadata.SourceSiteLUID) == "" {
		return errors.New("lineage artifact requires source environment and site LUID")
	}
	if input.Lineage.Complete && strings.TrimSpace(input.Metadata.MetadataID) == "" {
		return errors.New("complete lineage artifact requires the root Metadata ID")
	}
	return validateLineage(input.Lineage)
}

// Unfiltered captures retain their original identity across direction and depth
// changes. Filtered captures use the effective types, independent of how the
// request spelled its includes and exclusions.
type lineageScope struct {
	direction                string
	depth                    int
	effective, instanceTypes []string
}

func (selection *LineageSelection) scope(direction string, depth int) *lineageScope {
	if selection == nil || !selection.Filtered {
		return nil
	}
	return &lineageScope{direction: direction, depth: depth, effective: selection.Effective, instanceTypes: selection.InstanceTypes}
}

func (scope *lineageScope) equal(other *lineageScope) bool {
	if scope == nil || other == nil {
		return scope == other
	}
	return scope.direction == other.direction && scope.depth == other.depth &&
		slices.Equal(scope.effective, other.effective) && slices.Equal(scope.instanceTypes, other.instanceTypes)
}

func findStandaloneLineage(root, kind, origin, site, luid string, scope *lineageScope) (string, *LineageMetadata, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, err
	}
	var target string
	var found *LineageMetadata
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || hiddenArtifactEntry(entry.Name()) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if err := validateManagedDirectory(root, path); err != nil {
			return "", nil, err
		}
		metadata, err := readStandaloneLineageMetadata(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if metadata.SourceServerOrigin != origin || metadata.SourceSiteLUID != site || metadata.ResourceKind != kind || metadata.TableauID != luid {
			continue
		}
		if !scope.equal(metadata.Selection.scope(metadata.Direction, metadata.Depth)) {
			continue
		}
		if found != nil {
			return "", nil, errors.New("multiple local lineage artifacts claim one Tableau source identity")
		}
		target, found = path, &metadata
	}
	return target, found, nil
}

func readStandaloneLineageMetadata(directory string) (LineageMetadata, error) {
	data, err := readBoundedFile(filepath.Join(directory, "metadata.json"), maxStandaloneLineageMetadataBytes)
	if err != nil {
		return LineageMetadata{}, err
	}
	var metadata LineageMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return LineageMetadata{}, err
	}
	if metadata.Kind != "lineage" || metadata.LineagePath != "lineage.json" || metadata.Fingerprint == "" {
		return LineageMetadata{}, errors.New("lineage artifact metadata is incomplete")
	}
	return metadata, nil
}

func lineageIdentityComponent(name, origin, site, kind, luid string, scope *lineageScope) string {
	if scope != nil {
		luid += "\x00" + scope.direction + "\x00" + strconv.Itoa(scope.depth) + "\x00" + strings.Join(scope.effective, "\x00")
		if len(scope.instanceTypes) > 0 {
			luid += "\x00instances\x00" + strings.Join(scope.instanceTypes, "\x00")
		}
	}
	sum := sha256.Sum256([]byte(origin + "\x00" + site + "\x00" + kind + "\x00" + luid))
	suffix := "--" + hex.EncodeToString(sum[:8])
	return portableComponent(name, "lineage", maxPortableComponentBytes-len(suffix)) + suffix
}

func standaloneLineageView(metadata LineageMetadata) string {
	return fmt.Sprintf("# %s lineage\n\n- Resource kind: `%s`\n- Tableau LUID: `%s`\n- Metadata ID: `%s`\n- Source environment: `%s`\n- Source project: `%s`\n- Direction: `%s`\n- Depth: `%d`\n- Complete: `%t`\n- Nodes: `%s`\n- Edges: `%s`\n", metadata.Name, metadata.ResourceKind, metadata.TableauID, metadata.MetadataID, metadata.SourceEnvironment, metadata.ProjectPath, metadata.Direction, metadata.Depth, metadata.Complete, optionalCount(metadata.NodeCount), optionalCount(metadata.EdgeCount))
}

func optionalCount(value *int) string {
	if value == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d", *value)
}
