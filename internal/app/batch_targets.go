package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	resourceadmin "github.com/ahillspace/tadx/internal/resources/admin"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

// batchTargetResolver uses the same exact resource adapters as the actions.
// Prepared inputs retain IDs; the actions still revalidate current state.
type batchTargetResolver struct{ runtime *runtimeDependencies }

func resolvePullWorkspace(ctx context.Context, runtime *runtimeDependencies, operation, environment, selector, expectedID, expectedRoot string) (workspacecore.Record, error) {
	workspace, err := (&workspaceRuntime{runtime: runtime}).resolveForEnvironment(ctx, selector, environment)
	if err == nil {
		workspace.Root, err = workspacecore.CanonicalRoot(workspace.Root)
	}
	if err != nil {
		return workspacecore.Record{}, capabilitySetupError(operation+".workspace", operation, environment, "", "Artifact workspace resolution failed.", "Select or configure an exact workspace, then retry.", err)
	}
	if expectedID != "" && (workspace.ID != expectedID || workspace.Root != expectedRoot) {
		return workspacecore.Record{}, pullWorkspaceChanged(operation, environment)
	}
	return workspace, nil
}

func pullWorkspaceChanged(operation, environment string) error {
	return &errs.Error{ID: operation + ".workspace_changed", Kind: errs.KindOperation, Operation: operation, Environment: environment, Summary: "The artifact workspace changed after batch preparation.", Retryable: errs.Bool(false), Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, CorrectiveAction: "Review a new batch plan before pulling."}
}

func (r batchTargetResolver) AuthorizeBatchPreparation(ctx context.Context, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.runtime.checkManagedCapability(batchinput.Operation(ctx))
}

// ResolveBatchRegistration uses the same starting registry as the action.
// Unresolved selectors cannot mutate a workspace. Leave their errors to the
// individual rows so independent operations can still run.
func (r batchTargetResolver) ResolveBatchRegistration(ctx context.Context, selector string) (workspaceaction.Workspace, error) {
	if err := batchinput.Authorize(ctx, r, ""); err != nil {
		return workspaceaction.Workspace{}, err
	}
	cfg, err := r.runtime.configuration()
	if err != nil {
		return workspaceaction.Workspace{}, err
	}
	name, entry, err := cfg.ResolveWorkspace(selector)
	if err != nil {
		return workspaceaction.Workspace{}, nil
	}
	return workspaceaction.Workspace{Name: name, ID: entry.ID, Root: entry.Path}, nil
}

func (r batchTargetResolver) ResolveBatchArtifact(ctx context.Context, input workspaceaction.DeleteArtifactInput) (workspaceaction.Workspace, workspaceaction.ArtifactTarget, error) {
	if err := batchinput.Authorize(ctx, r, ""); err != nil {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, err
	}
	workspace, err := (&workspaceRuntime{runtime: r.runtime}).resolve(ctx, input.Workspace)
	if err != nil {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, batchPreparationError(ctx, "", "", err)
	}
	workspace.Root, err = workspacecore.CanonicalRoot(workspace.Root)
	if err != nil {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, batchPreparationError(ctx, "", "", err)
	}
	item, err := artifact.ResolveRemovalSource(ctx, workspace.Root, artifact.Selector{Kind: input.Kind, LUID: input.LUID, Path: input.Path, ExpectedWorkspaceID: workspace.ID})
	if err != nil {
		return workspaceaction.Workspace{}, workspaceaction.ArtifactTarget{}, batchPreparationError(ctx, "", "", mapArtifactResolutionError(batchinput.Operation(ctx), workspace.Name, input.LUID, err))
	}
	target := deleteArtifact(item)
	target.WorkspaceID = workspace.ID
	return workspaceIdentity(workspace), target, nil
}

// PrepareBatchPull pins the destination workspace and the exact source ID.
// Explicit LUIDs need no remote lookup until the action reads the source.
func (r batchTargetResolver) PrepareBatchPull(ctx context.Context, environment, workspace, luid, name, projectPath string) (batchinput.Target, error) {
	if err := batchinput.Authorize(ctx, r, environment); err != nil {
		return batchinput.Target{}, err
	}
	destination, err := resolvePullWorkspace(ctx, r.runtime, batchinput.Operation(ctx), environment, workspace, "", "")
	// Keep a slot even for unresolved destinations so rows cannot shift at handoff.
	if scopes, ok := ctx.Value(publicationScopesKey{}).(*publicationScopes); ok {
		scopes.mu.Lock()
		scopes.pullWorkspaces = append(scopes.pullWorkspaces, [2]string{destination.ID, destination.Root})
		scopes.mu.Unlock()
	}
	if err != nil {
		return batchinput.Target{}, err
	}
	kind := strings.TrimSuffix(batchinput.Operation(ctx), ".pull")
	selector := identity.Selector{LUID: identity.LUID(luid), Name: name, ProjectPath: projectPath}
	if err := batchinput.Reference(ctx, r, environment, kind, &selector); err != nil {
		return batchinput.Target{}, err
	}
	return batchinput.Target{WorkspaceID: destination.ID, WorkspaceRoot: destination.Root, ResourceKind: kind, ResourceID: string(selector.LUID)}, nil
}

func (r batchTargetResolver) ResolveBatchResource(ctx context.Context, environment, kind string, selector identity.Selector) (identity.LUID, error) {
	if err := batchinput.Authorize(ctx, r, environment); err != nil {
		return "", err
	}
	if kind == "user" {
		connection, err := newRemoteAdminCommands(r.runtime).connect(ctx, environment, true)
		if err != nil {
			return "", remoteSetupError(batchinput.Operation(ctx), environment, "", connection.environment, err)
		}
		user, err := connection.adapter.ResolveUser(ctx, resourceadmin.UserSelector{LUID: string(selector.LUID), Username: selector.Name})
		return identity.LUID(user.LUID), batchPreparationError(ctx, environment, connection.environment.SiteContentURL, err)
	}
	// Pulls honor the configured read environment. Mutations require an explicit alias.
	explicit := batchinput.Operation(ctx) != kind+".pull"
	connection, err := newRemoteContentCommands(r.runtime).connect(ctx, environment, explicit)
	if err != nil {
		return "", remoteSetupError(batchinput.Operation(ctx), environment, "", connection.environment, err)
	}
	ctx = connection.projects.BeginProjectResolution(ctx)
	switch kind {
	case "workbook":
		item, err := connection.workbooks.ResolveWorkbook(ctx, selector)
		return identity.LUID(item.LUID), batchPreparationError(ctx, environment, connection.environment.SiteContentURL, err)
	case "datasource":
		item, err := connection.datasources.ResolveDatasource(ctx, selector)
		return identity.LUID(item.LUID), batchPreparationError(ctx, environment, connection.environment.SiteContentURL, err)
	case "flow":
		item, err := connection.flows.ResolveFlow(ctx, selector)
		return identity.LUID(item.LUID), batchPreparationError(ctx, environment, connection.environment.SiteContentURL, err)
	case "project":
		item, err := connection.projects.ResolveProject(ctx, selector)
		return identity.LUID(item.LUID), batchPreparationError(ctx, environment, connection.environment.SiteContentURL, err)
	default:
		return "", fmt.Errorf("unsupported batch resource kind %q", kind)
	}
}

func batchPreparationError(ctx context.Context, environment, site string, cause error) error {
	if cause == nil {
		return nil
	}
	if _, ok := errors.AsType[*errs.Error](cause); ok {
		return cause
	}
	retryable, corrective := errs.CompleteRetryAdvice(cause, "Review the exact selected target and its current availability, then retry.")
	operation := batchinput.Operation(ctx)
	return &errs.Error{ID: operation + ".batch.prepare", Kind: errs.KindOperation, Operation: operation, Environment: environment, Site: site,
		Summary: "Batch target preparation failed before any mutation was attempted.", Cause: cause, Retryable: retryable, CorrectiveAction: corrective,
		TableauRequestID: errs.TableauRequestID(cause), Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted}
}
