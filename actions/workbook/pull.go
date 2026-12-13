package workbook

import "github.com/ahillspace/tadx/internal/value"

import (
	"context"
	"errors"
	"fmt"
	"github.com/ahillspace/tadx/internal/commandhint"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/pathspec"
)

// ErrUnreadableWorkbook distinguishes an invalid download from a failed datasource lookup.
var ErrUnreadableWorkbook = errors.New("downloaded workbook could not be read")

// PullReader owns remote workbook resolution and download.
type PullReader interface {
	Resolver
	DownloadWorkbook(context.Context, string, *bool) (Download, error)
	CaptureWorkbookLineage(context.Context, LineageRequest) (LineageCapture, error)
	// PublishedDatasources resolves the published datasources the downloaded
	// workbook file references, returning each once with its authoritative LUID.
	PublishedDatasources(context.Context, Download) ([]PublishedDatasource, error)
	DownloadPublishedDatasource(context.Context, string) (DatasourceDownload, error)
}

// ArtifactWriter owns canonical local persistence and dirty-state protection.
type ArtifactWriter interface {
	WriteWorkbook(context.Context, PullArtifact) (PullArtifactResult, error)
	// WriteBundle returns a populated artifact only after installation, even if the final sync fails.
	WriteBundle(context.Context, PullArtifact, []DatasourceArtifact) (PullArtifactResult, error)
}

// Pull resolves, downloads, and materializes one workbook artifact.
func Pull(ctx context.Context, reader PullReader, writer ArtifactWriter, input PullInput) (PullOutput, error) {
	selector, err := pullSelector(input)
	if err != nil {
		return PullOutput{}, err
	}
	if reader == nil || writer == nil {
		return PullOutput{}, &errs.Error{ID: "workbook.pull.unconfigured", Kind: errs.KindRuntime, Operation: "workbook.pull", Summary: "Workbook pull is not configured.", Retryable: new(false), CorrectiveAction: "Configure workbook pulling before retrying."}
	}
	workbook, err := reader.ResolveWorkbook(ctx, selector)
	if err != nil {
		retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Review the exact workbook selector and target, then retry.")
		return PullOutput{}, &errs.Error{ID: "workbook.pull.resolve", Kind: errs.KindOperation, Operation: "workbook.pull", Environment: input.Environment, Site: input.Site, Summary: "Workbook resolution failed.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(err)}
	}
	if input.Preview {
		var references []PublishedDatasource
		if input.IncludePDS {
			// Detection reads the workbook file, so the preview downloads it
			// without extracts and writes nothing.
			download, err := reader.DownloadWorkbook(ctx, workbook.LUID, new(false))
			if err != nil {
				return PullOutput{}, pullDownloadError(workbook, input, download, err)
			}
			references, err = reader.PublishedDatasources(ctx, download)
			if err != nil {
				return PullOutput{}, pullReferencesError(workbook, input, err)
			}
			sort.Slice(references, func(left, right int) bool { return references[left].LUID < references[right].LUID })
		}
		previewer, ok := writer.(interface {
			PreviewWorkbook(context.Context, PullInput, Record, []PublishedDatasource) (value.AcquisitionPlan, error)
		})
		if !ok {
			return PullOutput{}, &errs.Error{ID: "workbook.pull.preview", Kind: errs.KindRuntime, Operation: "workbook.pull", Summary: "Acquisition preview is not configured.", Retryable: new(false), CorrectiveAction: "Configure read-only artifact preflight."}
		}
		plan, err := previewer.PreviewWorkbook(ctx, input, workbook, references)
		if err != nil {
			return PullOutput{}, err
		}
		return PullOutput{Status: "preview", Workspace: input.WorkspaceName, Workbook: workbook, Preview: &plan}, nil
	}
	download, err := reader.DownloadWorkbook(ctx, workbook.LUID, input.IncludeExtract)
	if err != nil {
		return PullOutput{}, pullDownloadError(workbook, input, download, err)
	}
	lineage, lineageCountsKnown, lineageStatus, lineageWarnings := pullCaptureAutomaticLineage(ctx, reader, workbook.LUID)
	references, detectionErr := reader.PublishedDatasources(ctx, download)
	warnings := append([]string(nil), lineageWarnings...)
	compactWarnings := make([]string, 0)
	portability := "unknown"
	if detectionErr != nil {
		if input.IncludePDS {
			return PullOutput{}, pullReferencesError(workbook, input, detectionErr)
		}
		if errors.Is(detectionErr, ErrUnreadableWorkbook) {
			return PullOutput{}, pullDownloadError(workbook, input, download, detectionErr)
		}
		warnings = append(warnings, "Published datasource detection was incomplete; workbook portability remains unknown. "+pullReferencesAdvice)
		references = nil
	} else {
		sort.Slice(references, func(left, right int) bool { return references[left].LUID < references[right].LUID })
		portability = "portable"
		if len(references) > 0 {
			portability = "source-site-bound"
		}
	}

	provenance := make([]PublishedDatasourceRef, len(references))
	for index, reference := range references {
		provenance[index] = PublishedDatasourceRef{LUID: reference.LUID, Name: reference.Name, ContentURL: reference.ContentURL, SourceSite: input.Site}
	}
	var datasourceArtifacts []DatasourceArtifact
	if input.IncludePDS {
		for index, reference := range references {
			dependency, downloadErr := reader.DownloadPublishedDatasource(ctx, reference.LUID)
			if downloadErr != nil {
				retryable, correctiveAction := errs.CompleteRetryAdvice(downloadErr, "Review published datasource access and retry the workbook pull.")
				return PullOutput{}, &errs.Error{ID: "workbook.pull.dependency-download", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: reference.LUID, Environment: input.Environment, Site: input.Site, Summary: "Published datasource dependency download failed.", Cause: downloadErr, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(downloadErr)}
			}
			if dependency.LUID == "" || dependency.LUID != reference.LUID {
				return PullOutput{}, &errs.Error{ID: "workbook.pull.dependency-identity", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: reference.LUID, Environment: input.Environment, Site: input.Site, Summary: "Published datasource dependency returned an invalid authoritative identity.", Cause: fmt.Errorf("datasource download returned LUID %q, expected %q", dependency.LUID, reference.LUID), Retryable: new(false), CorrectiveAction: "Refresh Tableau metadata and retry the workbook pull."}
			}
			datasourceArtifacts = append(datasourceArtifacts, DatasourceArtifact{
				Workspace: input.Workspace, Filename: dependency.Filename, Path: dependency.Path,
				Name: dependency.Name, TableauID: dependency.LUID, Environment: input.Environment, Site: input.Site,
				ServerOrigin: input.ServerOrigin, SiteLUID: input.SiteLUID, ProjectName: dependency.ProjectPath,
				ProjectID: dependency.ProjectLUID, Overwrite: false, TableauRequestID: dependency.TableauRequestID,
			})
			provenance[index].Name = dependency.Name
		}
	}
	dependenciesAcquired := input.IncludePDS && len(references) > 0
	workbookArtifact := PullArtifact{
		Workspace: input.Workspace, Filename: download.Filename, Path: download.Path,
		Name: workbook.Name, TableauID: workbook.LUID, Environment: input.Environment, Site: input.Site,
		ServerOrigin: input.ServerOrigin, SiteLUID: input.SiteLUID,
		ProjectName: workbook.ProjectPath, ProjectID: workbook.ProjectLUID, Portability: portability,
		PublishedDatasources: provenance, DependenciesAcquired: dependenciesAcquired,
		Lineage: lineage, LineageCountsKnown: lineageCountsKnown,
		Overwrite: input.Overwrite, TableauRequestID: download.TableauRequestID,
	}
	var artifact PullArtifactResult
	var writeErr error
	if dependenciesAcquired {
		artifact, writeErr = writer.WriteBundle(ctx, workbookArtifact, datasourceArtifacts)
	} else {
		artifact, writeErr = writer.WriteWorkbook(ctx, workbookArtifact)
	}
	if writeErr != nil && (!dependenciesAcquired || artifact.Path == "") {
		retryable, correctiveAction := errs.CompleteRetryAdvice(writeErr, "Resolve local artifact conflicts, then retry the complete workbook pull.")
		failure := &errs.Error{ID: "workbook.pull.write", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: workbook.LUID, Environment: input.Environment, Site: input.Site, Summary: "Workbook artifact transaction failed.", Cause: writeErr, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: download.TableauRequestID}
		if denied, ok := errors.AsType[interface {
			error
			NotAttempted() bool
		}](writeErr); ok && denied.NotAttempted() {
			failure.Phase, failure.Outcome = errs.PhaseSetup, errs.OutcomeNotAttempted
		}
		return PullOutput{}, failure
	}
	dependencies := artifact.Dependencies
	if dependenciesAcquired {
		if len(dependencies) != len(provenance) {
			return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("bundle returned %d datasource artifacts, expected %d", len(dependencies), len(provenance)))
		}
		dependencyByLUID := make(map[string]DependencyArtifactResult, len(dependencies))
		for index := range dependencies {
			dependency := &dependencies[index]
			dependency.LUID = strings.TrimSpace(dependency.LUID)
			dependency.Path, err = pullWorkspaceRelativePath(input.Workspace, dependency.Path)
			if err != nil {
				return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("project datasource artifact path: %w", err))
			}
			dependency.CanonicalPath, err = pullWorkspaceRelativePath(input.Workspace, dependency.CanonicalPath)
			if err != nil {
				return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("project datasource canonical path: %w", err))
			}
			if dependency.LUID == "" || dependency.Path == "" {
				return PullOutput{}, pullInvalidBundleResult(workbook, input, errors.New("bundle datasource result requires LUID and path"))
			}
			if _, exists := dependencyByLUID[dependency.LUID]; exists {
				return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("bundle returned duplicate datasource LUID %q", dependency.LUID))
			}
			dependencyByLUID[dependency.LUID] = *dependency
			warnings = append(warnings, dependency.Warnings...)
			compactWarnings = append(compactWarnings, dependency.Warnings...)
		}
		for index := range provenance {
			dependency, exists := dependencyByLUID[provenance[index].LUID]
			if !exists {
				return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("bundle omitted datasource LUID %q", provenance[index].LUID))
			}
			provenance[index].LocalArtifactPath = dependency.Path
			provenance[index].CanonicalPath = dependency.CanonicalPath
			provenance[index].BaselineFingerprint = dependency.BaselineFingerprint
		}
	}
	artifact.Portability = portability
	artifact.PublishedDatasources = provenance
	artifact.DependenciesAcquired = dependenciesAcquired
	artifact.LineageStatus = lineageStatus
	if lineageCountsKnown {
		nodeCount, edgeCount := len(lineage.Nodes), len(lineage.Edges)
		artifact.LineageNodeCount = &nodeCount
		artifact.LineageEdgeCount = &edgeCount
	}
	artifact.Dependencies = dependencies
	artifact.Path, err = pullWorkspaceRelativePath(input.Workspace, artifact.Path)
	if err != nil {
		return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("project workbook artifact path: %w", err))
	}
	artifact.CanonicalPath, err = pullWorkspaceRelativePath(input.Workspace, artifact.CanonicalPath)
	if err != nil {
		return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("project workbook canonical path: %w", err))
	}
	artifact.LineagePath, err = pullWorkspaceRelativePath(input.Workspace, artifact.LineagePath)
	if err != nil {
		return PullOutput{}, pullInvalidBundleResult(workbook, input, fmt.Errorf("project workbook lineage path: %w", err))
	}
	warnings = append(warnings, artifact.Warnings...)
	compactWarnings = append(compactWarnings, artifact.Warnings...)
	out := PullOutput{Source: &value.SourceContext{Environment: input.Environment, Site: input.Site}, Workspace: input.WorkspaceName, Status: "pulled", Workbook: workbook, Artifact: artifact, Warnings: warnings, compactWarnings: compactWarnings, RequestID: download.TableauRequestID, Help: []string{commandhint.SourceUpdate(input.Environment, input.WorkspaceName, "workbook", workbook.LUID, workbook.ProjectLUID)}}
	if writeErr != nil {
		out.Help = nil
		return out, &errs.Error{
			ID: "workbook.pull.write", Kind: errs.KindOperation, Operation: "workbook.pull",
			Resource: workbook.LUID, Environment: input.Environment, Site: input.Site, TableauRequestID: download.TableauRequestID,
			Phase: errs.PhasePersistence, Outcome: errs.OutcomeConfirmed, Retryable: new(false),
			Summary: "The workbook bundle was installed, but its durability could not be confirmed.", Cause: writeErr,
			CorrectiveAction: "Check local storage and inspect the installed workbook and datasource files before making further changes.",
		}
	}
	return out, nil
}

func pullCaptureAutomaticLineage(ctx context.Context, reader PullReader, workbookLUID string) (LineageCapture, bool, string, []string) {
	request := LineageRequest{RESTLUID: workbookLUID, Direction: "both", Depth: 1}
	capture, err := reader.CaptureWorkbookLineage(ctx, request)
	capture.Direction = request.Direction
	capture.Depth = request.Depth
	capture.RootMetadataID = strings.TrimSpace(capture.RootMetadataID)
	if err != nil {
		capture.Complete = false
		if capture.Failure == nil {
			capture.Failure = &value.LineageFailure{Provider: "tableau-metadata", RootKind: "workbook", RootRESTLUID: workbookLUID, RequestID: errs.TableauRequestID(err)}
		}
	}
	validationErr := pullValidateLineageCapture(capture, workbookLUID)
	if err != nil && (validationErr != nil || len(capture.Nodes) == 0) {
		return pullUnavailableLineage(), false, "unavailable", []string{"Lineage capture was unavailable. The workbook download remains valid; retry after reviewing Metadata API access."}
	}
	if validationErr != nil {
		return pullUnavailableLineage(), false, "unavailable", []string{"Lineage capture returned an invalid or incomplete graph. The workbook download remains valid; retry after Tableau metadata refreshes."}
	}
	capture.Warnings = pullBoundedLineageWarnings(capture.Warnings)
	if capture.Complete {
		return capture, true, "complete", capture.Warnings
	}
	if len(capture.Warnings) == 0 {
		if err != nil {
			capture.Warnings = []string{"Lineage capture was incomplete. The workbook download remains valid; confirmed graph evidence was retained, but counts are unavailable."}
		} else {
			capture.Warnings = []string{"Lineage capture was incomplete. The workbook download remains valid; use lineage.pull after Tableau metadata refreshes."}
		}
	}
	return capture, err == nil, "incomplete", capture.Warnings
}

func pullUnavailableLineage() LineageCapture {
	return LineageCapture{Complete: false, Direction: "both", Depth: 1, Nodes: []LineageNode{}, Edges: []LineageEdge{}}
}

func pullValidateLineageCapture(capture LineageCapture, workbookLUID string) error {
	if capture.Direction != "both" || capture.Depth != 1 {
		return errors.New("automatic lineage must use direction both and depth one")
	}
	if len(capture.Nodes) > pullMaxLineageNodes || len(capture.Edges) > pullMaxLineageEdges {
		return errors.New("lineage graph exceeds its artifact bound")
	}
	seen := make(map[string]LineageNode, len(capture.Nodes))
	for index := range capture.Nodes {
		node := &capture.Nodes[index]
		node.MetadataID = strings.TrimSpace(node.MetadataID)
		node.Kind = strings.TrimSpace(node.Kind)
		node.RESTLUID = strings.TrimSpace(node.RESTLUID)
		node.Name = strings.TrimSpace(node.Name)
		if node.MetadataID == "" || node.Kind == "" {
			return errors.New("lineage node omitted identity")
		}
		if _, exists := seen[node.MetadataID]; exists {
			return errors.New("lineage Metadata ID is duplicated")
		}
		seen[node.MetadataID] = *node
	}
	rootID := strings.TrimSpace(capture.RootMetadataID)
	if capture.Complete && rootID == "" {
		return errors.New("complete lineage omitted root Metadata ID")
	}
	if rootID != "" {
		root, exists := seen[rootID]
		if !exists || root.Kind != "workbook" || root.RESTLUID != workbookLUID {
			return errors.New("lineage root does not map to the authoritative workbook")
		}
	}
	for index := range capture.Edges {
		edge := &capture.Edges[index]
		edge.FromMetadataID = strings.TrimSpace(edge.FromMetadataID)
		edge.ToMetadataID = strings.TrimSpace(edge.ToMetadataID)
		edge.Relationship = strings.TrimSpace(edge.Relationship)
		if edge.Relationship == "" {
			return errors.New("lineage edge omitted relationship")
		}
		if _, exists := seen[edge.FromMetadataID]; !exists {
			return errors.New("lineage edge omitted source node")
		}
		if _, exists := seen[edge.ToMetadataID]; !exists {
			return errors.New("lineage edge omitted destination node")
		}
	}
	return nil
}

func pullBoundedLineageWarnings(input []string) []string {
	unique := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, warning := range input {
		warning = strings.TrimSpace(warning)
		if warning == "" {
			continue
		}
		if len(warning) > pullMaxLineageWarningBytes {
			cut := pullMaxLineageWarningBytes
			for cut > 0 && !utf8.RuneStart(warning[cut]) {
				cut--
			}
			warning = warning[:cut]
		}
		if _, exists := seen[warning]; exists {
			continue
		}
		seen[warning] = struct{}{}
		unique = append(unique, warning)
	}
	sort.Strings(unique)
	if len(unique) > pullMaxOutputWarnings {
		unique = unique[:pullMaxOutputWarnings]
	}
	return unique
}

func pullWorkspaceRelativePath(workspace, path string) (string, error) {
	workspace = strings.TrimSpace(workspace)
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	if !pathspec.IsAbs(path) {
		cleaned := filepath.ToSlash(filepath.Clean(path))
		if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return "", errors.New("artifact path escapes the resolved workspace")
		}
		return cleaned, nil
	}
	if workspace == "" {
		return "", errors.New("absolute artifact path requires a resolved workspace")
	}
	relative, err := filepath.Rel(workspace, path)
	if err != nil {
		return "", fmt.Errorf("resolve path relative to workspace: %w", err)
	}
	relative = filepath.ToSlash(filepath.Clean(relative))
	if relative == ".." || strings.HasPrefix(relative, "../") {
		return "", errors.New("artifact path escapes the resolved workspace")
	}
	return relative, nil
}

func pullInvalidBundleResult(workbook Record, input PullInput, cause error) error {
	return &errs.Error{ID: "workbook.pull.write", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: workbook.LUID, Environment: input.Environment, Site: input.Site, Summary: "Workbook artifact transaction returned an invalid result.", Cause: cause, Retryable: new(false), CorrectiveAction: "Inspect the local workspace and retry the complete workbook pull."}
}

const pullReferencesAdvice = "Verify access to the published datasources the workbook references, then retry."

func pullDownloadError(workbook Record, input PullInput, download Download, err error) error {
	retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Review workbook access and the exact target, then retry.")
	requestID := download.TableauRequestID
	if requestID == "" {
		requestID = errs.TableauRequestID(err)
	}
	return &errs.Error{ID: "workbook.pull.download", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: workbook.LUID, Environment: input.Environment, Site: input.Site, Summary: "Workbook download failed.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: requestID}
}

func pullReferencesError(workbook Record, input PullInput, err error) error {
	retryable, correctiveAction := errs.CompleteRetryAdvice(err, pullReferencesAdvice)
	return &errs.Error{ID: "workbook.pull.references", Kind: errs.KindOperation, Operation: "workbook.pull", Resource: workbook.LUID, Environment: input.Environment, Site: input.Site, Summary: "Published datasource detection was incomplete.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(err)}
}

// ValidatePullInput checks caller-controlled arguments before dependency setup.
func ValidatePullInput(input PullInput) error {
	_, err := pullSelector(input)
	return err
}

func pullSelector(input PullInput) (identity.Selector, error) {
	selector := input.Selector
	flat := identity.Selector{LUID: identity.LUID(input.LUID), Name: input.Name, ProjectPath: input.ProjectPath}
	if selector == (identity.Selector{}) {
		selector = flat
	} else if flat != (identity.Selector{}) && flat != selector {
		return identity.Selector{}, errs.New(errs.KindUsage, "conflicting workbook selectors")
	}
	if strings.TrimSpace(string(selector.LUID)) == "" && strings.TrimSpace(selector.Name) == "" {
		return identity.Selector{}, errs.New(errs.KindUsage, "one of workbook LUID or name is required")
	}
	if selector.LUID != "" && (selector.Name != "" || selector.ProjectPath != "" || selector.ProjectLUID != "") {
		return identity.Selector{}, errs.New(errs.KindUsage, "a LUID cannot be combined with name or project selectors")
	}
	return selector, nil
}
