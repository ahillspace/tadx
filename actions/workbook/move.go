package workbook

import (
	"context"
	"errors"
	"github.com/ahillspace/tadx/internal/commandhint"
	"strings"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
)

type MoveResolver interface {
	ProjectResolver
	ResolveWorkbookMoveSource(context.Context, identity.Selector) (Record, func(projectLUID string) (bool, error), error)
}

type Mover interface {
	MoveWorkbook(context.Context, string, string) (MoveResult, error)
}

func Move(ctx context.Context, resolver MoveResolver, mover Mover, input MoveInput, preview bool) (MoveOutput, error) {
	ctx = beginProjectResolution(ctx, resolver)
	if resolver == nil || mover == nil {
		return MoveOutput{}, moveRuntimeError()
	}
	if err := moveValidate(input); err != nil {
		return MoveOutput{}, err
	}
	source, destination, err := moveResolve(ctx, resolver, input, nil)
	if err != nil {
		return MoveOutput{}, err
	}
	out := MoveOutput{Plan: MovePlan{Mode: "preview", Operation: "workbook.move", Environment: input.Environment, Site: input.Site, Source: moveIdentity(source), Destination: destination, NoOp: source.ProjectLUID == destination.LUID}, Help: []string{"Run without --preview to move this exact workbook."}}
	if preview {
		return out, nil
	}
	out.Plan.Mode = "execute"
	out.Help = nil
	ctx = beginProjectResolution(ctx, resolver)
	if _, _, err := moveResolve(ctx, resolver, input, &out.Plan); err != nil {
		return MoveOutput{}, err
	}
	if out.Plan.NoOp {
		out.Result = &MoveResult{Status: "unchanged", WorkbookLUID: source.LUID, ProjectLUID: destination.LUID}
		return out, nil
	}
	result, err := mover.MoveWorkbook(ctx, source.LUID, destination.LUID)
	if result != (MoveResult{}) {
		out.Result = &result
	}
	if err != nil {
		return out, errs.MutationFailure(errs.Error{ID: "workbook.move.failed", Kind: errs.KindOperation, Operation: "workbook.move", Resource: source.LUID, Environment: input.Environment, Site: input.Site, Summary: "Workbook move failed.", Cause: err, CorrectiveAction: "Inspect the exact workbook before attempting another move: " + commandhint.Environment(input.Environment, "content", "workbook", "inspect", "--id", source.LUID)}, result.Status)
	}
	out.Result = &result
	out.Help = []string{commandhint.Environment(input.Environment, "content", "workbook", "inspect", "--id", source.LUID)}
	return out, nil
}

func moveResolve(ctx context.Context, resolver MoveResolver, input MoveInput, plan *MovePlan) (Record, Project, error) {
	if plan != nil {
		input.WorkbookSelector = identity.Selector{LUID: identity.LUID(plan.Source.LUID)}
		input.ProjectSelector = identity.Selector{LUID: identity.LUID(plan.Destination.LUID)}
	}
	source, occupied, err := resolver.ResolveWorkbookMoveSource(ctx, input.WorkbookSelector)
	if err != nil {
		return Record{}, Project{}, moveOperationError("workbook.move.resolve", input, "", "Workbook resolution failed.", "Review the exact workbook selector, then retry.", err)
	}
	destination, err := resolver.ResolveProject(ctx, input.ProjectSelector)
	if err != nil {
		return Record{}, Project{}, moveOperationError("workbook.move.project", input, source.LUID, "Destination project resolution failed.", "Review the exact destination project, then retry.", err)
	}
	if plan != nil && (source.Name != plan.Source.Name || source.ProjectLUID != plan.Source.ProjectLUID || source.OwnerLUID != plan.Source.OwnerLUID || destination.LUID != plan.Destination.LUID) {
		return Record{}, Project{}, moveOperationError("workbook.move.target_changed", input, plan.Source.LUID, "The workbook move source or destination changed during revalidation.", "Review a new preview before moving.", errors.New("workbook move identity changed during revalidation"))
	}
	if source.ProjectLUID != destination.LUID {
		collision, err := occupied(destination.LUID)
		if err != nil {
			return Record{}, Project{}, moveOperationError("workbook.move.collision", input, source.LUID, "Workbook collision check failed.", "Review the exact destination before moving.", err)
		}
		if collision {
			return Record{}, Project{}, moveOperationError("workbook.move.collision", input, source.LUID, "The destination already contains this workbook name.", "Rename the workbook or choose another destination.", errors.New("exact workbook name collision in destination project"))
		}
	}
	return source, destination, nil
}

func moveValidate(input MoveInput) error {
	if strings.TrimSpace(input.Environment) == "" || (strings.TrimSpace(input.Site) == "" && !input.TargetResolved) {
		return moveUsage("environment", "workbook move requires an explicit resolved environment and site")
	}
	return ValidateMoveInput(input)
}

func moveRuntimeError() error {
	return &errs.Error{ID: "workbook.move.unconfigured", Kind: errs.KindRuntime, Operation: "workbook.move", Summary: "Workbook move is not configured.", Retryable: new(false), CorrectiveAction: "Configure workbook move before retrying."}
}

func moveUsage(field, message string) error {
	return &errs.Error{ID: "workbook.move.usage", Kind: errs.KindUsage, Operation: "workbook.move", Summary: message, Retryable: new(false), CorrectiveAction: "Correct the workbook move input and review a new preview.", Validation: []errs.ValidationDetail{{Field: field, Code: "required", Message: message}}}
}

func moveOperationError(id string, input MoveInput, resource, summary, fallback string, cause error) error {
	retryable, action := errs.CompleteRetryAdvice(cause, fallback)
	return &errs.Error{ID: id, Kind: errs.KindOperation, Operation: "workbook.move", Resource: resource, Environment: input.Environment, Site: input.Site, Summary: summary, Cause: cause, Retryable: retryable, CorrectiveAction: action, TableauRequestID: errs.TableauRequestID(cause)}
}

// ValidateMoveInput checks caller-controlled arguments before local or remote setup.
func ValidateMoveInput(input MoveInput) error {
	if strings.TrimSpace(input.Environment) == "" {
		return moveUsage("environment", "workbook move requires an explicit environment")
	}
	if input.WorkbookSelector.LUID == "" && (strings.TrimSpace(input.WorkbookSelector.Name) == "" || strings.TrimSpace(input.WorkbookSelector.ProjectPath) == "") {
		return moveUsage("selector", "workbook move requires a LUID or exact name and project path")
	}
	if input.WorkbookSelector.LUID != "" && (strings.TrimSpace(input.WorkbookSelector.Name) != "" || strings.TrimSpace(input.WorkbookSelector.ProjectPath) != "") {
		return moveUsage("selector", "a workbook LUID cannot be combined with name or project path")
	}
	if input.ProjectSelector.LUID == "" && strings.TrimSpace(input.ProjectSelector.ProjectPath) == "" {
		return moveUsage("project", "workbook move requires a destination project LUID or exact path")
	}
	if input.ProjectSelector.LUID != "" {
		if strings.TrimSpace(input.ProjectSelector.ProjectPath) != "" {
			return moveUsage("project", "a project LUID cannot be combined with a project path")
		}
		if err := identity.ValidateLUIDShape("destination project", string(input.ProjectSelector.LUID)); err != nil {
			return moveUsage("project", err.Error())
		}
	}
	return nil
}
