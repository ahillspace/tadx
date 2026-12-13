package workspace

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
)

type BatchArtifactResolver interface {
	ResolveBatchArtifact(context.Context, workspaceaction.DeleteArtifactInput) (workspaceaction.Workspace, workspaceaction.ArtifactTarget, error)
}

func prepareArtifactTarget(ctx context.Context, deps Dependencies, input workspaceaction.DeleteArtifactInput) (workspaceaction.Workspace, workspaceaction.ArtifactTarget, error) {
	if err := batchinput.Authorize(ctx, deps.BatchTargets, ""); err != nil {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, err
	}
	resolver, ok := deps.BatchTargets.(BatchArtifactResolver)
	if !ok {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, errors.New("authoritative local artifact batch preparation is not configured")
	}
	workspace, artifact, err := resolver.ResolveBatchArtifact(ctx, input)
	if err != nil {
		return workspace, artifact, err
	}
	if workspace.Name == "" || workspace.ID == "" || workspace.Root == "" || artifact.Path == "" || artifact.Kind == "" || artifact.LUID == "" {
		return workspace, artifact, errors.New("local artifact batch preparation returned an incomplete target")
	}
	batchinput.Record(ctx, batchinput.Target{WorkspaceID: workspace.ID, WorkspaceRoot: workspace.Root, ResourceKind: artifact.Kind, ResourceID: artifact.Path})
	return workspace, artifact, nil
}

type batchRegistrationResolver interface {
	ResolveBatchRegistration(context.Context, string) (workspaceaction.Workspace, error)
}

func batchRegistration(ctx context.Context, deps Dependencies, selector string) (workspaceaction.Workspace, error) {
	resolver, ok := deps.BatchTargets.(batchRegistrationResolver)
	if !ok {
		return workspaceaction.Workspace{}, errors.New("workspace batch registration resolution is not configured")
	}
	return resolver.ResolveBatchRegistration(ctx, selector)
}

func prepareArtifactMove(ctx context.Context, deps Dependencies, input *workspaceaction.MoveInput) error {
	if !batchinput.Active(ctx) {
		return nil
	}
	workspace, artifact, err := prepareArtifactTarget(ctx, deps, workspaceaction.DeleteArtifactInput{Workspace: input.SourceWorkspace, Kind: input.Kind, LUID: input.LUID, Path: input.Path})
	if err != nil {
		return err
	}
	destination, err := batchRegistration(ctx, deps, input.DestinationWorkspace)
	if err != nil {
		return err
	}
	if destination.Name != "" {
		target := batchinput.Target{WorkspaceID: destination.ID, WorkspaceRoot: destination.Root, ResourceKind: "destination." + artifact.Kind, ResourceID: artifact.Path}
		batchinput.Record(ctx, target)
		target.Environment, target.Site, target.ResourceID = artifact.ServerOrigin, artifact.SiteLUID, artifact.LUID
		if artifact.Kind == "lineage" {
			// Standalone captures are grouped by resource kind under artifacts/lineage.
			target.Collection = path.Dir(artifact.Path)
		}
		batchinput.Record(ctx, target)
	}
	input.SourceWorkspace, input.Path = workspace.Name, artifact.Path
	input.Kind, input.LUID = "", ""
	input.ExpectedWorkspaceID, input.ExpectedArtifact = workspace.ID, &artifact
	return nil
}

func prepareArtifactDelete(ctx context.Context, deps Dependencies, input *workspaceaction.DeleteArtifactInput) error {
	if !batchinput.Active(ctx) {
		return nil
	}
	workspace, artifact, err := prepareArtifactTarget(ctx, deps, *input)
	if err != nil {
		return err
	}
	input.Workspace, input.Path = workspace.Name, artifact.Path
	input.Kind, input.LUID = "", ""
	input.ExpectedWorkspaceID, input.ExpectedArtifact = workspace.ID, &artifact
	return nil
}

func prepareUnregister(ctx context.Context, deps Dependencies, input *workspaceaction.UnregisterInput) error {
	if !batchinput.Active(ctx) {
		return nil
	}
	if err := batchinput.Authorize(ctx, deps.BatchTargets, ""); err != nil {
		return err
	}
	if deps.BatchUnregister == nil {
		return errors.New("workspace unregister batch preparation is not configured")
	}
	target := deps.BatchUnregister(ctx, input.Name, input.Preview)
	input.Prepared = &target
	recordWorkspaceRemoval(ctx, input.Name, target.Name, "")
	return nil
}

func prepareWorkspaceClean(ctx context.Context, deps Dependencies, input workspaceaction.CleanInput) error {
	classes, err := input.Classes()
	if err != nil || !batchinput.Active(ctx) {
		return err
	}
	workspace, err := batchRegistration(ctx, deps, input.Workspace)
	if err != nil {
		return err
	}
	for _, class := range classes {
		recordWorkspaceRemoval(ctx, input.Workspace, workspace.Name, class)
	}
	return nil
}

func prepareWorkspaceDelete(ctx context.Context, deps Dependencies, selector string) error {
	if !batchinput.Active(ctx) {
		return nil
	}
	workspace, err := batchRegistration(ctx, deps, selector)
	if err != nil {
		return err
	}
	recordWorkspaceRemoval(ctx, selector, workspace.Name, "")
	return nil
}

func recordWorkspaceRemoval(ctx context.Context, selector, name, class string) {
	// Retain the positional duplicate check for unresolved rows and file
	// selectors with surrounding whitespace. A protected default still has a key.
	batchinput.Record(ctx, batchinput.Target{ResourceKind: "workspace.selector", ResourceID: strings.TrimSpace(selector), Collection: class})
	if name != "" {
		batchinput.Record(ctx, batchinput.Target{ResourceKind: "workspace.registration", ResourceID: name, Collection: class})
	}
}
