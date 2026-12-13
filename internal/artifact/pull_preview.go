package artifact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PullPreview selects the same source identity and overwrite policy as acquisition.
type PullPreview struct {
	Lineage                                                           LineageDocument
	Workspace, Kind, ResourceKind, Name, LUID, ServerOrigin, SiteLUID string
	Overwrite                                                         bool
}

type PullPreviewResult struct {
	Path   string
	Exists bool
}

// PreviewPull checks existing managed artifacts without locks, recovery, or writes.
// Remote payload validation and write permissions remain execution prerequisites.
func PreviewPull(ctx context.Context, input PullPreview) (PullPreviewResult, error) {
	return previewPull(ctx, input, nil, "use --overwrite to replace local edits")
}

// PreviewDatasourceDependencies checks references in order and reports the LUID
// of the first conflict. Workbook overwrite permission never applies here.
func PreviewDatasourceDependencies(ctx context.Context, workspace, serverOrigin, siteLUID string, refs []PublishedDatasourceRef) ([]PullPreviewResult, string, error) {
	lookup := newDatasourceLookup()
	for _, ref := range refs {
		lookup.requested[ref.LUID] = true
	}
	results := make([]PullPreviewResult, 0, len(refs))
	for _, ref := range refs {
		input := PullPreview{Workspace: workspace, Kind: "datasource", Name: ref.Name, LUID: ref.LUID, ServerOrigin: serverOrigin, SiteLUID: siteLUID}
		result, err := previewPull(ctx, input, lookup, "resolve local datasource edits separately or retry without --include-pds")
		if err != nil {
			return nil, ref.LUID, err
		}
		results = append(results, result)
	}
	return results, "", nil
}

func previewPull(ctx context.Context, input PullPreview, lookup *datasourceLookup, dirtyAdvice string) (_ PullPreviewResult, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, input.Workspace) }()
	if err := ctx.Err(); err != nil {
		return PullPreviewResult{}, err
	}
	if input.Workspace == "" || input.Name == "" || input.LUID == "" || strings.TrimSpace(input.SiteLUID) == "" {
		return PullPreviewResult{}, errors.New("acquisition preview requires workspace and complete source identity")
	}
	origin, err := NormalizeServerOrigin(input.ServerOrigin)
	if err != nil {
		return PullPreviewResult{}, err
	}
	workspace, err := filepath.Abs(input.Workspace)
	if err != nil {
		return PullPreviewResult{}, err
	}
	if _, err := os.Stat(filepath.Join(workspace, "tadx.yaml")); err != nil {
		return PullPreviewResult{}, errors.New("acquisition preview requires an initialized workspace")
	}
	root := filepath.Join(workspace, "artifacts", input.Kind)
	component := ""
	var scope *lineageScope
	switch input.Kind {
	case "workbook":
		component = identityComponent(input.Name, origin, input.SiteLUID, input.LUID)
	case "datasource":
		component = datasourceIdentityComponent(input.Name, origin, input.SiteLUID, input.LUID)
	case "flow":
		component = flowIdentityComponent(input.Name, origin, input.SiteLUID, input.LUID)
	case "pulse-definition":
		component = pulseDefinitionIdentityComponent(input.Name, origin, input.SiteLUID, input.LUID)
	case "lineage":
		if !isLineageResourceKind(input.ResourceKind) {
			return PullPreviewResult{}, errors.New("unsupported lineage root kind")
		}
		root = filepath.Join(root, input.ResourceKind)
		scope = input.Lineage.Selection.scope(input.Lineage.Direction, input.Lineage.Depth)
		component = lineageIdentityComponent(input.Name, origin, input.SiteLUID, input.ResourceKind, input.LUID, scope)
	default:
		return PullPreviewResult{}, errors.New("unsupported acquisition artifact kind")
	}
	if err := validateArtifactDirectory(workspace, input.Kind, root); err != nil {
		return PullPreviewResult{}, err
	}
	target := filepath.Join(root, component)
	exists := false
	canonical, baseline, sidecar, bundleBaseline := "", "", "", ""
	if _, statErr := os.Stat(root); statErr == nil {
		switch input.Kind {
		case "workbook":
			var metadata *WorkbookMetadata
			var found string
			found, metadata, err = findBySourceIdentity(root, origin, input.SiteLUID, input.LUID)
			if err == nil && metadata != nil {
				target, exists = found, true
				canonical, err = canonicalWorkbookPath(target, metadata.CanonicalPayload)
				baseline, sidecar = metadata.LocalBaselineFingerprint, metadata.LineageSidecar
			}
		case "datasource":
			var metadata *DatasourceMetadata
			var found string
			if lookup == nil {
				lookup = newDatasourceLookup(input.LUID)
			}
			found, metadata, err = lookup.findManaged(ctx, root, origin, input.SiteLUID, input.LUID)
			if err == nil && metadata != nil {
				target, exists = found, true
				canonical, err = canonicalDatasourcePath(target, metadata.CanonicalPayload)
				baseline, sidecar = metadata.LocalBaselineFingerprint, metadata.LineageSidecar
			}
		case "flow":
			var metadata *FlowMetadata
			var found string
			found, metadata, err = findFlow(root, origin, input.SiteLUID, input.LUID)
			if err == nil && metadata != nil {
				target, exists = found, true
				canonical, err = canonicalFlowPath(target, metadata.CanonicalPayload)
				baseline, sidecar = metadata.LocalBaselineFingerprint, metadata.LineageSidecar
			}
		case "pulse-definition":
			var metadata *PulseDefinitionMetadata
			var found string
			found, metadata, err = findPulseDefinition(root, origin, input.SiteLUID, input.LUID)
			if err == nil && metadata != nil {
				target, exists = found, true
				canonical, err = canonicalPulseDefinitionPath(target, metadata.CanonicalPayload)
				baseline, bundleBaseline = metadata.LocalBaselineFingerprint, metadata.BundleFingerprint
				sidecar = metadata.bundleSidecar()
			}
		case "lineage":
			var metadata *LineageMetadata
			var found string
			found, metadata, err = findStandaloneLineage(root, input.ResourceKind, origin, input.SiteLUID, input.LUID, scope)
			if err == nil && metadata != nil {
				target, exists = found, true
				canonical, baseline = filepath.Join(target, metadata.LineagePath), metadata.Fingerprint
			}
		}
		if err != nil {
			return PullPreviewResult{}, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return PullPreviewResult{}, statErr
	}
	if !exists {
		if err := requireVacantPullDestination(target); err != nil {
			return PullPreviewResult{}, err
		}
	}
	if canonical != "" {
		dirty, err := pullDirty(ctx, canonical, sidecar, baseline)
		if err != nil {
			return PullPreviewResult{}, err
		}
		if dirty && !input.Overwrite {
			return PullPreviewResult{}, fmt.Errorf("%s artifact is dirty; %s", input.Kind, dirtyAdvice)
		}
	}
	if bundleBaseline != "" {
		bundle, err := readPulseBundleFile(filepath.Join(target, "bundle.json"))
		if err != nil {
			return PullPreviewResult{}, err
		}
		if fingerprint(bundle) != bundleBaseline && !input.Overwrite {
			return PullPreviewResult{}, errors.New("Pulse bundle is dirty; use --overwrite to replace local edits")
		}
	}
	relative, err := filepath.Rel(workspace, target)
	if err != nil || !pathContained(workspace, target) {
		return PullPreviewResult{}, errors.New("preview artifact path escapes workspace")
	}
	return PullPreviewResult{Path: filepath.ToSlash(relative), Exists: exists}, nil
}
