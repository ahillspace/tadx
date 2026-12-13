package pull

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/value"
)

const maxWarnings = 20

// Resolver resolves one authoritative REST resource identity.
type Resolver interface {
	ResolveLineageResource(context.Context, string, identity.Selector) (Resource, error)
}

// Reader captures bounded Metadata lineage for an exact REST LUID.
type Reader interface {
	CaptureLineage(context.Context, CaptureRequest) (Graph, error)
}

// Writer persists one metadata-only lineage artifact.
type Writer interface {
	WriteLineage(context.Context, Artifact) (ArtifactResult, error)
}

// Execute resolves, captures, and persists one metadata-only graph.
func Execute(ctx context.Context, resolver Resolver, reader Reader, writer Writer, input Input) (Output, error) {
	if resolver == nil || reader == nil || writer == nil {
		return Output{}, &errs.Error{ID: "lineage.pull.unconfigured", Kind: errs.KindRuntime, Operation: "lineage.pull", Summary: "Lineage pull is not configured.", Retryable: errs.Bool(false), CorrectiveAction: "Configure lineage pull before retrying."}
	}
	if strings.TrimSpace(input.Workspace) == "" {
		return Output{}, usage("workspace", "lineage pull requires a workspace")
	}
	resource, err := resolver.ResolveLineageResource(ctx, input.Kind, input.Selector)
	if err != nil {
		retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Review the exact lineage root selector, then retry.")
		return Output{}, &errs.Error{ID: "lineage.pull.resolve", Kind: errs.KindOperation, Operation: "lineage.pull", Environment: input.Environment, Site: input.Site, Summary: "Lineage root resolution failed.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(err)}
	}
	if err := validateResolvedResource(input, resource); err != nil {
		return Output{}, err
	}
	if input.Fields && resource.Kind == "flow" {
		return Output{}, usage("fields", "field lineage is supported only for workbook and datasource roots")
	}
	if input.Preview {
		previewer, ok := writer.(interface {
			PreviewLineage(context.Context, Input, Resource) (value.AcquisitionPlan, error)
		})
		if !ok {
			return Output{}, &errs.Error{ID: "lineage.pull.preview", Kind: errs.KindRuntime, Operation: "lineage.pull", Summary: "Acquisition preview is not configured.", Retryable: errs.Bool(false), CorrectiveAction: "Configure read-only artifact preflight."}
		}
		plan, err := previewer.PreviewLineage(ctx, input, resource)
		if err != nil {
			return Output{}, err
		}
		return Output{Status: "preview", Resource: resource, Preview: &plan}, nil
	}
	request := CaptureRequest{Kind: resource.Kind, RESTLUID: resource.LUID, Direction: input.Direction, Depth: input.Depth, Fields: input.Fields, Selection: input.Selection}
	graph, captureErr := reader.CaptureLineage(ctx, request)
	countsKnown := captureErr == nil
	if captureErr != nil {
		graph.Complete = false
		if input.Selection != nil && len(graph.Coverage) == 0 {
			// A failed root read has no per-type observations.
			for _, typ := range input.Selection.Types {
				graph.Coverage = append(graph.Coverage, value.LineageTypeCoverage{Type: typ, Status: "incomplete"})
			}
		}
		if graph.Failure == nil {
			failure := value.LineageFailure{Provider: "tableau-metadata", RootKind: request.Kind, RootRESTLUID: request.RESTLUID, RequestID: errs.TableauRequestID(captureErr)}
			graph.Failure = &failure
		}
		if graph.Direction == "" {
			graph.Direction = input.Direction
		}
		if graph.Depth == 0 {
			graph.Depth = input.Depth
		}
		if len(graph.Warnings) == 0 {
			graph.Warnings = []string{"Lineage capture was incomplete. Review the selected environment and Metadata API permissions; confirmed graph evidence was retained."}
		}
	}
	resource.MetadataID = strings.TrimSpace(graph.RootMetadataID)
	warnings, warningsOmitted := boundedStrings(graph.Warnings, maxWarnings)
	requestIDs, requestIDsOmitted := boundedStrings(graph.RequestIDs, maxWarnings)
	artifact := Artifact{Selection: input.Selection, Types: input.Types, ExcludeTypes: input.ExcludeTypes, MatchIDs: graph.MatchIDs, Coverage: graph.Coverage,
		Workspace: input.Workspace, Resource: resource, Environment: input.Environment, Site: input.Site,
		ExpectedWorkspaceID: input.ExpectedWorkspaceID, ExpectedPath: input.ExpectedArtifactPath,
		ServerOrigin: input.ServerOrigin, SiteLUID: input.SiteLUID, Direction: input.Direction, Depth: input.Depth, Fields: input.Fields,
		Complete: graph.Complete, CountsKnown: countsKnown, Nodes: graph.Nodes, Edges: graph.Edges,
		Failure:  graph.Failure,
		Warnings: warnings, WarningsOmitted: warningsOmitted, RequestIDs: requestIDs, Overwrite: input.Overwrite,
	}
	result, err := writer.WriteLineage(ctx, artifact)
	if err != nil {
		retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Review the workspace and artifact target, then pull again.")
		return Output{}, &errs.Error{ID: "lineage.pull.write", Kind: errs.KindOperation, Operation: "lineage.pull", Resource: resource.LUID, Environment: input.Environment, Site: input.Site, Summary: "Lineage artifact write failed.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction}
	}
	// Keep cleanup warnings visible even when capture filled the warning budget.
	if len(result.Warnings) > 0 {
		warnings = slices.Concat(result.Warnings, warnings)
		if len(warnings) > maxWarnings {
			warningsOmitted += len(warnings) - maxWarnings
			warnings = warnings[:maxWarnings]
		}
	}
	helpArgs := []string{"catalog", "lineage", "pull", "--kind", publicKind(resource.Kind), "--id", resource.LUID, "--direction", input.Direction, "--depth", fmt.Sprint(input.Depth)}
	for _, typ := range input.Types {
		helpArgs = append(helpArgs, "--type", typ)
	}
	for _, typ := range input.ExcludeTypes {
		helpArgs = append(helpArgs, "--exclude-type", typ)
	}
	if input.Fields {
		helpArgs = append(helpArgs, "--fields")
	}
	return Output{
		Selection: input.Selection, Types: input.Types, ExcludeTypes: input.ExcludeTypes, MatchIDs: graph.MatchIDs, Coverage: graph.Coverage, Status: "pulled", Resource: resource, Artifact: result, Direction: input.Direction, Depth: input.Depth, Fields: input.Fields,
		Complete: graph.Complete, CountsKnown: countsKnown, Nodes: graph.Nodes, Edges: graph.Edges, Failure: graph.Failure,
		Warnings: warnings, WarningsOmitted: warningsOmitted,
		Provenance: Provenance{Environment: input.Environment, Site: input.Site, ServerOrigin: input.ServerOrigin, SiteLUID: input.SiteLUID},
		RequestIDs: requestIDs, RequestIDsOmitted: graph.RequestIDsOmitted + requestIDsOmitted,
		Help: []string{commandhint.Target(input.Environment, input.WorkspaceName, helpArgs...)},
	}, nil
}

func validateResolvedResource(input Input, resource Resource) error {
	resource.Kind = strings.TrimSpace(resource.Kind)
	resource.LUID = strings.TrimSpace(resource.LUID)
	resource.Name = strings.TrimSpace(resource.Name)
	if (input.Kind != "" && resource.Kind != input.Kind) || (resource.Kind != "workbook" && resource.Kind != "published_datasource" && resource.Kind != "flow") || resource.LUID == "" || resource.Name == "" {
		return &errs.Error{ID: "lineage.pull.resolved_invariant", Kind: errs.KindOperation, Operation: "lineage.pull", Environment: input.Environment, Site: input.Site, Summary: "The resolved lineage root omitted or changed its authoritative identity.", Cause: errors.New("resolved lineage root omitted or changed its authoritative kind, LUID, or name"), Retryable: errs.Bool(false), CorrectiveAction: "Review the exact lineage root selector, then retry."}
	}
	if input.Selector.LUID != "" && resource.LUID != string(input.Selector.LUID) {
		return &errs.Error{ID: "lineage.pull.resolved_invariant", Kind: errs.KindOperation, Operation: "lineage.pull", Environment: input.Environment, Site: input.Site, Summary: "The resolved lineage root does not match the requested LUID.", Cause: errors.New("resolved lineage root does not match the requested authoritative LUID"), Retryable: errs.Bool(false), CorrectiveAction: "Review the exact lineage root LUID, then retry."}
	}
	return nil
}

func usage(field, message string) error {
	return &errs.Error{ID: "lineage.pull.usage", Kind: errs.KindUsage, Operation: "lineage.pull", Summary: message, Retryable: errs.Bool(false), CorrectiveAction: "Correct the lineage pull input, then retry.", Validation: []errs.ValidationDetail{{Field: field, Code: "invalid", Message: message}}}
}

func usageCause(field, message string, cause error) error {
	return &errs.Error{ID: "lineage.pull.usage", Kind: errs.KindUsage, Operation: "lineage.pull", Summary: message, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: "Correct the lineage pull input, then retry.", Validation: []errs.ValidationDetail{{Field: field, Code: "invalid", Message: message}}}
}

func boundedStrings(values []string, limit int) ([]string, int) {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	slices.Sort(result)
	omitted := 0
	if len(result) > limit {
		omitted = len(result) - limit
		result = result[:limit]
	}
	return result, omitted
}
