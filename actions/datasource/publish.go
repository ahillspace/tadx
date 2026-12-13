package datasource

import (
	"context"
	"errors"
	"fmt"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/value"
	"path/filepath"
	"slices"
	"strings"
)

type ArtifactReader interface {
	ReadDatasource(context.Context, string) (PublishArtifact, error)
}
type PublishResolver interface {
	ProjectResolver
	CollisionReader
}
type PublishPreparer interface {
	Prepare(context.Context, PublishRequest) (PreparedPublish, error)
}
type Publisher struct {
	artifacts ArtifactReader
	resolver  PublishResolver
	publisher PublishPreparer
}

func NewPublish(artifacts ArtifactReader, resolver PublishResolver, publisher PublishPreparer) *Publisher {
	return &Publisher{artifacts: artifacts, resolver: resolver, publisher: publisher}
}

func (a *Publisher) Execute(ctx context.Context, input PublishInput, preview bool) (PublishOutput, error) {
	if err := ValidatePublishInput(input); err != nil {
		return PublishOutput{}, err
	}
	if a != nil {
		ctx = beginProjectResolution(ctx, a.resolver)
	}
	if a == nil || a.artifacts == nil || a.resolver == nil || a.publisher == nil {
		return PublishOutput{}, publishRuntimeError("datasource.publish.unconfigured", "Datasource publish is not configured.", nil)
	}
	plan, err := a.plan(ctx, input)
	if err != nil {
		return PublishOutput{}, err
	}
	plan.SourceKind = "managed_artifact"
	if input.File != "" {
		plan.SourceKind = "native_file"
	}
	out := PublishOutput{Plan: plan, Help: []string{"Run without --preview to publish this exact plan."}}
	if preview {
		return out, nil
	}
	out.Plan.Mode = "execute"
	out.Help = nil
	ctx = beginProjectResolution(ctx, a.resolver)
	artifact, err := a.artifacts.ReadDatasource(ctx, input.ArtifactPath)
	if err != nil {
		return PublishOutput{}, publishOperationError("datasource.publish.reread", "Datasource artifact revalidation failed.", input, err)
	}
	if artifact.Fingerprint != plan.ArtifactFingerprint || artifact.CompositionStatus != plan.CompositionStatus || !slices.Equal(artifact.ParentDataSourceURLs, plan.ParentDataSourceURLs) {
		return PublishOutput{}, publishOperationError("datasource.publish.artifact_changed", "The datasource artifact changed during revalidation.", input, errors.New("datasource artifact or composition references changed during revalidation"))
	}
	if err := a.verifyDestination(ctx, input, artifact, plan); err != nil {
		return out, err
	}
	prepared, err := a.publisher.Prepare(ctx, plan.request)
	if err != nil {
		failure := publishOperationError("datasource.publish.prepare", "Datasource publish preparation failed.", input, err)
		return out, errs.MutationFailure(*failure, "not_attempted")
	}
	if prepared == nil {
		return out, &errs.Error{ID: "datasource.publish.prepare", Kind: errs.KindRuntime, Operation: "datasource.publish", Summary: "Datasource publish preparation returned no commit operation.", Retryable: new(false), Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	defer func() { _ = prepared.Close() }()
	ctx = beginProjectResolution(ctx, a.resolver)
	if err := a.verifyDestination(ctx, input, artifact, plan); err != nil {
		return out, err
	}
	result, err := prepared.Commit(ctx)
	if err != nil {
		if denied, ok := errors.AsType[interface {
			error
			NotAttempted() bool
		}](err); ok && denied.NotAttempted() {
			return out, &errs.Error{ID: "datasource.publish.not_attempted", Kind: errs.KindOperation, Operation: "datasource.publish", Environment: input.Environment, Site: input.Site, Summary: "Publication was not submitted.", Cause: err, Retryable: new(false), Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
		}
		requestID := result.TableauRequestID
		if requestID == "" {
			requestID = errs.TableauRequestID(err)
		}
		errorID, summary := "datasource.publish.failed", "Datasource publish failed."
		correctiveAction := "Review the upstream error before publishing again."
		if result.Status == "unknown" {
			errorID, summary = "datasource.publish.outcome_unknown", "The datasource publish outcome could not be determined."
			correctiveAction = "Inspect the target site and Tableau request before attempting another publish."
		}
		if hint := publishPublishInspectionHint(plan, result); hint != "" {
			correctiveAction += " Run " + hint + "."
		}
		if result != (PublishResult{}) {
			out.Result = &result
		}
		return out, errs.MutationFailure(errs.Error{ID: errorID, Kind: errs.KindOperation, Operation: "datasource.publish", Resource: plan.Target.ExistingLUID, Environment: input.Environment, Site: input.Site, Summary: summary, Cause: err, CorrectiveAction: correctiveAction, TableauRequestID: requestID}, result.Status)
	}
	out.Result = &result
	return a.Complete(out)
}

func (a *Publisher) verifyDestination(ctx context.Context, input PublishInput, artifact PublishArtifact, plan PublishPlan) error {
	project, err := a.resolveProject(ctx, input, artifact)
	if err == nil && (project.LUID != plan.Target.ProjectLUID || project.Path != plan.Target.ProjectPath) {
		err = publishOperationError("datasource.publish.target_changed", "The datasource publish destination changed during revalidation.", input, errors.New("datasource publish destination changed during revalidation"))
	}
	if err == nil {
		var existing string
		existing, err = publishCollision(ctx, a.resolver, plan.DatasourceName, project.LUID, input, artifact)
		if err == nil && existing != plan.Target.ExistingLUID {
			err = publishOperationError("datasource.publish.collision_changed", "The datasource publish collision changed during revalidation.", input, errors.New("datasource publish collision changed during revalidation"))
		}
	}
	if failure, ok := errors.AsType[*errs.Error](err); ok {
		return errs.MutationFailure(*failure, "not_attempted")
	}
	return err
}

// Complete confirms the publish destination without ever repeating its write.
func (a *Publisher) Complete(out PublishOutput) (PublishOutput, error) {
	out.Help = nil
	if out.Result == nil {
		return out, nil
	}
	plan, result := out.Plan, *out.Result
	out.Result = &result
	if result.Status != "succeeded" {
		return out, nil
	}
	input := PublishInput{Environment: plan.Target.Environment, Site: plan.Target.Site}
	if result.DatasourceName != plan.DatasourceName || result.ProjectLUID != plan.Target.ProjectLUID || ((plan.PublishMode == ModeAppend || plan.PublishMode == ModeReplace) && result.DatasourceLUID != plan.Target.ExistingLUID) {
		result.Verification = "destination_mismatch"
		return out, publishUnknownOutcomeError(plan, input, result, errors.New("datasource publish returned identity conflicting with the exact publish target"))
	}
	result.Verification = "confirmed"
	if plan.contentURL != "" && result.ContentURL != "" && result.ContentURL != plan.contentURL {
		result.RenamedFrom = plan.contentURL
		out.Help = []string{fmt.Sprintf("Tableau assigned content URL %s instead of %s, the URL recorded in this file. Workbooks that reference %s need --datasource-binding %s=%s when published here.", result.ContentURL, plan.contentURL, plan.contentURL, plan.contentURL, result.DatasourceLUID)}
	}
	return out, nil
}

func publishUnknownOutcomeError(plan PublishPlan, input PublishInput, result PublishResult, cause error) error {
	correctiveAction := "Inspect the target site and Tableau request before attempting another publish."
	if hint := publishPublishInspectionHint(plan, result); hint != "" {
		correctiveAction += " Run " + hint + "."
	}
	return &errs.Error{
		ID:               "datasource.publish.destination_unavailable",
		Kind:             errs.KindOperation,
		Operation:        "datasource.publish",
		Resource:         plan.Target.ExistingLUID,
		Environment:      input.Environment,
		Site:             input.Site,
		Summary:          "The datasource publish completed, but its authoritative datasource identity could not be determined safely.",
		Cause:            cause,
		Retryable:        new(false),
		CorrectiveAction: correctiveAction,
		TableauRequestID: result.TableauRequestID,
		Phase:            errs.PhaseVerification,
		Outcome:          errs.OutcomeConfirmed,
	}
}

func (a *Publisher) plan(ctx context.Context, input PublishInput) (PublishPlan, error) {
	if strings.TrimSpace(input.Environment) == "" || (strings.TrimSpace(input.Site) == "" && !input.TargetResolved) {
		return PublishPlan{}, publishUsage("environment", "datasource publish requires an explicit resolved environment and site")
	}
	if !publishValidMode(input.Mode) {
		return PublishPlan{}, publishUsage("mode", "datasource publish requires an explicit create, overwrite, append, or replace mode")
	}
	artifact, err := a.artifacts.ReadDatasource(ctx, input.ArtifactPath)
	if err != nil {
		return PublishPlan{}, publishOperationError("datasource.publish.read", "Datasource artifact read failed.", input, err)
	}
	if (input.Mode == ModeAppend || input.Mode == ModeReplace) && !strings.EqualFold(filepath.Ext(artifact.Filename), ".hyper") {
		return PublishPlan{}, publishUsage("file", "append and replace require a prepared .hyper file; TADX does not unpack or edit datasource packages")
	}
	parents := append([]string(nil), artifact.ParentDataSourceURLs...)
	if artifact.CompositionStatus == "ordinary" && len(parents) != 0 {
		return PublishPlan{}, publishOperationError("datasource.publish.composition", "Ordinary datasource metadata contains parent references.", input, errors.New("ordinary datasource cannot contain parent datasource URLs"))
	}
	if artifact.CompositionStatus == "composed" && len(parents) == 0 {
		return PublishPlan{}, publishOperationError("datasource.publish.composition", "Composed datasource metadata omitted parent references.", input, errors.New("composed datasource requires parent datasource URLs"))
	}
	if artifact.CompositionStatus != "ordinary" && artifact.CompositionStatus != "composed" {
		return PublishPlan{}, publishOperationError("datasource.publish.composition_unknown", "Datasource composition could not be classified safely.", input, errors.New("datasource composition status must be ordinary or composed"))
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = artifact.Name
	}
	if name == "" {
		return PublishPlan{}, publishUsage("name", "datasource publish requires a datasource name")
	}
	project, err := a.resolveProject(ctx, input, artifact)
	if err != nil {
		return PublishPlan{}, err
	}
	existing, err := publishCollision(ctx, a.resolver, name, project.LUID, input, artifact)
	if err != nil {
		return PublishPlan{}, err
	}
	destination := value.PublishDestination{Environment: input.Environment, Site: input.Site, ProjectLUID: project.LUID, Name: name, ExistingLUID: existing}
	if expected := input.ExpectedDestination; expected != nil && *expected != destination {
		return PublishPlan{}, &errs.Error{ID: "datasource.publish.destination_changed", Kind: errs.KindOperation, Operation: "datasource.publish", Environment: input.Environment, Site: input.Site, Resource: expected.ExistingLUID, Summary: "The datasource publish destination changed after batch preparation.", Retryable: new(false), CorrectiveAction: "Review a new batch plan before publishing.", Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted}
	}
	req := PublishRequest{Name: name, ProjectLUID: project.LUID, Filename: artifact.Filename, ContentPath: artifact.PayloadPath, ContentSize: artifact.Size, ExpectedFingerprint: artifact.Fingerprint, Mode: input.Mode, ParentDataSourceURLs: parents}
	return PublishPlan{Workspace: input.WorkspaceName, SourceLUID: artifact.TableauID, Mode: "preview", PublishMode: input.Mode, Operation: "datasource.publish", ArtifactPath: artifact.Path, ArtifactFingerprint: artifact.Fingerprint, Filename: artifact.Filename, DatasourceName: name, CompositionStatus: artifact.CompositionStatus, ParentDataSourceURLs: parents, Target: PublishTarget{Environment: input.Environment, Site: input.Site, ProjectLUID: project.LUID, ProjectPath: project.Path, ExistingLUID: existing}, Substeps: []string{"resolve exact destination", "check datasource collision", "revalidate artifact and destination", "upload prepared datasource input", "publish datasource", "confirm destination"}, request: req, contentURL: artifact.ContentURL}, nil
}

func (a *Publisher) resolveProject(ctx context.Context, input PublishInput, artifact PublishArtifact) (Project, error) {
	selector := input.ProjectSelector
	if input.SourceDefaulted {
		selector = identity.Selector{LUID: identity.LUID(artifact.SourceProjectID), ProjectPath: artifact.SourceProjectName}
	}
	project, err := a.resolver.ResolveProject(ctx, selector)
	if err != nil {
		return Project{}, publishOperationError("datasource.publish.project", "Publish project resolution failed.", input, err)
	}
	return project, nil
}

func publishCollision(ctx context.Context, resolver PublishResolver, name, project string, input PublishInput, artifact PublishArtifact) (string, error) {
	items, err := resolver.FindDatasources(ctx, name, project)
	if err != nil {
		return "", publishOperationError("datasource.publish.collision", "Datasource collision check failed.", input, err)
	}
	if len(items) > 1 {
		return "", publishOperationError("datasource.publish.ambiguous", "Datasource publish target is ambiguous.", input, fmt.Errorf("%d authoritative datasource matches", len(items)))
	}
	if len(items) == 0 {
		if input.Mode == ModeAppend || input.Mode == ModeReplace || input.SourceDefaulted {
			return "", publishOperationError("datasource.publish.target_missing", "The requested datasource target does not exist.", input, errors.New("publish mode requires an existing datasource"))
		}
		return "", nil
	}
	item := items[0]
	if item.LUID == "" || item.ProjectLUID != project {
		return "", publishOperationError("datasource.publish.collision_identity", "Datasource collision omitted authoritative identity.", input, errors.New("datasource collision omitted authoritative identity"))
	}
	if input.SourceDefaulted && item.LUID != artifact.TableauID {
		return "", publishOperationError("datasource.publish.source_changed", "The recorded source datasource identity changed.", input, errors.New("recorded source LUID no longer matches the exact collision"))
	}
	if input.Mode == ModeCreate {
		return "", publishOperationError("datasource.publish.conflict", "A datasource with this name already exists.", input, errors.New("create mode cannot overwrite an existing datasource"))
	}
	return item.LUID, nil
}

func publishValidMode(mode Mode) bool {
	return mode == ModeCreate || mode == ModeOverwrite || mode == ModeAppend || mode == ModeReplace
}
func publishUsage(field, summary string) error {
	return &errs.Error{ID: "datasource.publish.usage", Kind: errs.KindUsage, Operation: "datasource.publish", Summary: summary, Retryable: new(false), CorrectiveAction: "Correct the datasource publish input and review a new preview.", Validation: []errs.ValidationDetail{{Field: field, Code: "required", Message: summary}}}
}
func publishRuntimeError(id, summary string, cause error) error {
	return &errs.Error{ID: id, Kind: errs.KindRuntime, Operation: "datasource.publish", Summary: summary, Cause: cause, Retryable: new(false), CorrectiveAction: "Configure datasource publishing before retrying."}
}
func publishOperationError(id, summary string, input PublishInput, cause error) *errs.Error {
	retryable, action := errs.CompleteRetryAdvice(cause, "Review the exact artifact, destination, and upstream error, then review a new preview.")
	return &errs.Error{ID: id, Kind: errs.KindOperation, Operation: "datasource.publish", Environment: input.Environment, Site: input.Site, Summary: summary, Cause: cause, Retryable: retryable, CorrectiveAction: action, TableauRequestID: errs.TableauRequestID(cause)}
}

// ValidatePublishInput checks caller-controlled arguments before dependency setup.
func ValidatePublishInput(input PublishInput) error {
	if strings.TrimSpace(input.ArtifactPath) == "" && strings.TrimSpace(input.File) == "" && strings.TrimSpace(input.ArtifactID) == "" && strings.TrimSpace(input.ArtifactName) == "" {
		return publishUsage("artifact", "an explicit datasource artifact is required")
	}
	if !publishValidMode(input.Mode) {
		return publishUsage("mode", "datasource publish requires an explicit create, overwrite, append, or replace mode")
	}
	if (input.Mode == ModeAppend || input.Mode == ModeReplace) && input.File != "" && !strings.EqualFold(filepath.Ext(input.File), ".hyper") {
		return publishUsage("file", "append and replace require a prepared .hyper file; TADX does not unpack or edit datasource packages")
	}
	if input.ProjectSelector.LUID != "" && input.ProjectSelector.ProjectPath != "" && !input.SourceDefaulted {
		return publishUsage("project", "a project LUID cannot be combined with a project path")
	}
	return nil
}
