package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	workspacecli "github.com/ahillspace/tadx/internal/cli/workspace"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

func newWorkspaceCommands(runtime *runtimeDependencies) *workspacecli.Dependencies {
	shared := &workspaceRuntime{runtime: runtime}
	service := &workspaceaction.Service{
		Creator: shared, Registrar: shared, Cloner: shared, Lister: shared,
		Reader: shared, Mover: shared, ArtifactStore: shared, Cleaner: shared,
		Setter: shared, Registry: shared, WorkspaceStore: shared,
	}
	ids := []string{"workspace.create", "workspace.register", "workspace.clone", "workspace.list", "workspace.status", "workspace.set-default", "workspace.unregister", "workspace.delete", "workspace.move", "workspace.artifact.delete", "workspace.clean"}
	return &workspacecli.Dependencies{Creator: service, Registrar: service, Cloner: service, Lister: service, Statuser: service, DefaultSetter: service, Unregistrar: service, BatchUnregister: shared.prepareUnregister, WorkspaceDeleter: service, Mover: service, Deleter: service, Cleaner: service, Uses: registryUses(ids...), Shorts: registryShorts(ids...)}
}

type workspaceRuntime struct{ runtime *runtimeDependencies }

func (w *workspaceRuntime) manager() *workspacecore.Manager {
	return workspacecore.NewManager(w.runtime.configPath, nil)
}

func (w *workspaceRuntime) resolve(ctx context.Context, selector string) (workspacecore.Record, error) {
	return w.resolveForEnvironment(ctx, selector, "")
}

func (w *workspaceRuntime) resolveForEnvironment(ctx context.Context, selector, environmentAlias string) (workspacecore.Record, error) {
	configuration, err := w.runtime.configuration()
	if err != nil {
		return workspacecore.Record{}, err
	}
	return w.runtime.resolveWorkspace(ctx, configuration, selector, environmentAlias)
}

func (a *workspaceRuntime) Create(ctx context.Context, input workspaceaction.CreateInput) (workspaceaction.Registration, error) {
	root, err := a.creationRoot(input.Name, input.Path)
	if err != nil {
		return workspaceaction.Registration{}, err
	}
	operation := a.manager().Create
	if input.Preview {
		operation = a.manager().PreviewCreate
	}
	item, err := operation(ctx, input.Name, root)
	return workspaceRegistration(item), err
}

func (a *workspaceRuntime) Register(ctx context.Context, input workspaceaction.RegisterInput) (workspaceaction.Registration, error) {
	operation := a.manager().Register
	if input.Preview {
		operation = a.manager().PreviewRegister
	}
	item, err := operation(ctx, input.Name, input.Path)
	return workspaceRegistration(item), err
}

func (a *workspaceRuntime) Clone(ctx context.Context, input workspaceaction.CloneInput) (workspaceaction.Registration, error) {
	root, err := a.creationRoot(input.Name, input.Path)
	if err != nil {
		return workspaceaction.Registration{}, err
	}
	operation := a.manager().Clone
	if input.Preview {
		operation = a.manager().PreviewClone
	}
	item, err := operation(ctx, workspacecore.CloneRequest{Source: input.Source, Name: input.Name, Root: root, Reconcile: artifact.PrepareWorkspaceSnapshot, PreviewSnapshot: artifact.PreviewWorkspaceSnapshot})
	return workspaceRegistration(item), err
}

func (w *workspaceRuntime) creationRoot(name, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if err := config.ValidateWorkspaceName(name); err != nil {
		return "", fmt.Errorf("workspace name: %w", err)
	}
	home, err := w.runtime.userHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("resolve user home directory: path is empty")
	}
	return filepath.Join(home, "TADX", "workspaces", name), nil
}

func (a *workspaceRuntime) List(ctx context.Context, limit int, cursor string) (workspaceaction.ListPage, error) {
	offset := 0
	if cursor != "" {
		value, err := strconv.Atoi(cursor)
		if err != nil || value < 0 {
			return workspaceaction.ListPage{}, fmt.Errorf("workspace cursor must be a non-negative integer")
		}
		offset = value
	}
	page, err := a.manager().List(ctx, limit, offset)
	if err != nil {
		return workspaceaction.ListPage{}, err
	}
	items := make([]workspaceaction.ListedWorkspace, len(page.Items))
	for index, item := range page.Items {
		items[index] = workspaceaction.ListedWorkspace{Workspace: workspaceIdentity(item), Default: item.Default, Available: item.Available, ManifestValid: item.ManifestValid}
	}
	return workspaceaction.ListPage{Returned: page.Returned, Total: page.Total, Limit: page.Limit, NextCursor: page.NextCursor, Items: items}, nil
}

func (a *workspaceRuntime) Status(ctx context.Context, input workspaceaction.StatusInput) (workspaceaction.Workspace, workspaceaction.StatusInventory, error) {
	resolved, err := a.resolve(ctx, input.Workspace)
	if err != nil {
		return workspaceaction.Workspace{}, workspaceaction.StatusInventory{}, err
	}
	page, err := artifact.Inventory(ctx, resolved.Root, artifact.InventoryOptions{Limit: input.Limit, Cursor: input.Cursor})
	if err != nil {
		return workspaceaction.Workspace{}, workspaceaction.StatusInventory{}, err
	}
	items := make([]workspaceaction.StatusArtifact, len(page.Items))
	for index, item := range page.Items {
		items[index] = statusArtifact(item)
	}
	return workspaceIdentity(resolved), workspaceaction.StatusInventory{Returned: page.Returned, Total: page.Total, Limit: page.Limit, NextCursor: page.NextCursor, ScanComplete: page.ScanComplete, Clean: page.Clean, Dirty: page.Dirty, Missing: page.Missing, Invalid: page.Invalid, Items: items, Warnings: append([]string(nil), page.Warnings...)}, nil
}

func (a *workspaceRuntime) Move(ctx context.Context, input workspaceaction.MoveInput) (workspaceaction.MoveArtifact, error) {
	source, err := a.resolve(ctx, input.SourceWorkspace)
	if err != nil {
		return workspaceaction.MoveArtifact{}, err
	}
	destination, err := a.resolve(ctx, input.DestinationWorkspace)
	if err != nil {
		return workspaceaction.MoveArtifact{}, err
	}
	operation := artifact.Move
	if input.Preview {
		operation = artifact.PreviewMove
	}
	selector := artifact.Selector{Kind: input.Kind, LUID: input.LUID, Path: input.Path, ExpectedWorkspaceID: cmp.Or(input.ExpectedWorkspaceID, source.ID)}
	if input.ExpectedArtifact != nil {
		selector.Expected = new(artifactItem(*input.ExpectedArtifact))
	}
	item, err := operation(ctx, artifact.MoveRequest{SourceWorkspace: source.Root, DestinationWorkspace: destination.Root, DestinationWorkspaceID: destination.ID, Selector: selector})
	if err != nil {
		return moveArtifact(item), mapArtifactResolutionError("workspace.move", input.SourceWorkspace, input.LUID, err)
	}
	return moveArtifact(item), err
}

func (a *workspaceRuntime) SetDefault(ctx context.Context, input workspaceaction.SetDefaultInput) (workspaceaction.Workspace, error) {
	operation := a.manager().SetDefault
	if input.Preview {
		operation = a.manager().PreviewSetDefault
	}
	item, err := operation(ctx, input.Name)
	return workspaceIdentity(item), err
}

func (a *workspaceRuntime) prepareUnregister(ctx context.Context, name string, preview bool) workspaceaction.UnregisterTarget {
	cfg, err := a.runtime.configuration()
	if err != nil {
		return workspaceaction.UnregisterTarget{Err: err}
	}
	item, entry, err := workspacecore.PrepareUnregister(ctx, cfg, name, preview)
	return workspaceaction.UnregisterTarget{Workspace: workspaceIdentity(item), Expected: entry, Err: err}
}

func (a *workspaceRuntime) Unregister(ctx context.Context, input workspaceaction.UnregisterInput) (workspaceaction.Workspace, error) {
	target := input.Prepared
	if target == nil && input.Preview {
		target = new(a.prepareUnregister(ctx, input.Name, input.Preview))
	}
	var expected *config.WorkspaceRegistration
	if target != nil {
		if target.Err != nil || input.Preview {
			return target.Workspace, target.Err
		}
		input.Name = target.Name
		expected = &target.Expected
	}
	item, err := a.manager().Unregister(ctx, input.Name, expected)
	return workspaceIdentity(item), err
}

func (a *workspaceRuntime) ResolveWorkspace(ctx context.Context, name string, preview bool) (workspaceaction.DeletionTarget, error) {
	cfg, err := a.runtime.configuration()
	if err != nil {
		return workspaceaction.DeletionTarget{}, err
	}
	item, err := a.manager().ResolveForDeletion(ctx, cfg, name, preview)
	if err != nil {
		return workspaceaction.DeletionTarget{}, err
	}
	return workspaceDeletionTarget(ctx, item)
}

func workspaceDeletionTarget(ctx context.Context, item workspacecore.Record) (workspaceaction.DeletionTarget, error) {
	page, err := artifact.Inventory(ctx, item.Root, artifact.InventoryOptions{Limit: 1})
	if err != nil {
		return workspaceaction.DeletionTarget{}, err
	}
	unmanaged, err := workspaceHasUnmanagedEntries(ctx, item.Root, page.ManagedPaths)
	if err != nil {
		return workspaceaction.DeletionTarget{}, err
	}
	return workspaceaction.DeletionTarget{Workspace: workspaceIdentity(item), Dirty: page.Dirty > 0 || page.Invalid > 0 || page.Missing > 0 || unmanaged, DirtyArtifacts: page.Dirty, InvalidArtifacts: page.Invalid + page.Missing}, nil
}
func (a *workspaceRuntime) DeleteWorkspace(ctx context.Context, request workspaceaction.WorkspaceDeleteRequest) error {
	expected := workspacecore.Record{Name: request.Expected.Name, ID: request.Expected.ID, Root: request.Expected.Root}
	_, err := a.manager().Delete(ctx, workspacecore.DeleteRequest{Expected: expected, Revalidate: func(ctx context.Context, mutation *workspacecore.Mutation) error {
		if err := artifact.RecoverWorkspace(ctx, mutation); err != nil {
			return err
		}
		current, err := workspaceDeletionTarget(ctx, expected)
		if err != nil {
			return err
		}
		if current.Dirty && !request.Force {
			return errors.New("workspace became dirty during deletion revalidation")
		}
		return nil
	}})
	return err
}

func workspaceHasUnmanagedEntries(ctx context.Context, root string, managedPaths []string) (bool, error) {
	const maxEntries = 10000
	entries := 0
	managedKinds := map[string]bool{"workbook": true, "datasource": true, "flow": true, "pulse-definition": true, "lineage": true}
	managedFiles := map[string]bool{}
	managedDirectories := map[string]bool{}
	for _, relative := range managedPaths {
		managedFiles[relative] = true
		for directory := filepath.ToSlash(filepath.Dir(filepath.FromSlash(relative))); directory != "."; directory = filepath.ToSlash(filepath.Dir(filepath.FromSlash(directory))) {
			managedDirectories[directory] = true
		}
	}
	dirty := false
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		entries++
		if entries > maxEntries {
			return errors.New("workspace deletion inspection exceeds its bounded entry limit")
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		parts := strings.Split(relative, "/")
		if entry.Type()&os.ModeSymlink != 0 {
			dirty = true
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch parts[0] {
		case config.WorkspaceConfigName:
			if len(parts) != 1 || !entry.Type().IsRegular() {
				dirty = true
			}
		case ".tadx":
			if len(parts) == 1 && !entry.IsDir() {
				dirty = true
			}
			if len(parts) == 2 {
				managed, err := workspacecore.IsManagedControlEntry(entry)
				if err != nil {
					return err
				}
				if !managed {
					dirty = true
					if entry.IsDir() {
						return filepath.SkipDir
					}
				}
			}
		case "artifacts":
			if len(parts) == 1 && entry.IsDir() {
				return nil
			}
			if len(parts) >= 2 && managedKinds[parts[1]] {
				if len(parts) == 2 && entry.IsDir() {
					return nil
				}
				if parts[1] == "lineage" && len(parts) == 3 && entry.IsDir() && (parts[2] == "workbook" || parts[2] == "published_datasource" || parts[2] == "flow") {
					return nil
				}
				if managedDirectories[relative] && entry.IsDir() {
					return nil
				}
				if managedFiles[relative] && entry.Type().IsRegular() {
					return nil
				}
			}
			dirty = true
			if entry.IsDir() {
				return filepath.SkipDir
			}
		default:
			if len(parts) == 1 {
				control, err := workspacecore.IsManagedRootLock(entry)
				if err != nil {
					return err
				}
				if control {
					return nil
				}
			}
			dirty = true
			if entry.IsDir() && len(parts) == 1 {
				return filepath.SkipDir
			}
		}
		return nil
	})
	return dirty, err
}

func (a *workspaceRuntime) Clean(ctx context.Context, request workspaceaction.CleanInput) (workspaceaction.CleanResult, error) {
	resolved, err := a.resolve(ctx, request.Workspace)
	if err != nil {
		return workspaceaction.CleanResult{}, err
	}
	operation := workspacecore.Clean
	if request.Preview {
		operation = workspacecore.PreviewClean
	}
	result, err := operation(ctx, resolved, request.Class)
	return workspaceaction.CleanResult{EntriesRemoved: result.EntriesRemoved, BytesRemoved: result.BytesRemoved, Removed: result.Removed}, err
}

func (a *workspaceRuntime) ResolveArtifact(ctx context.Context, input workspaceaction.DeleteArtifactInput) (workspaceaction.ArtifactTarget, error) {
	workspace, err := a.resolve(ctx, input.Workspace)
	if err != nil {
		return workspaceaction.ArtifactTarget{}, err
	}
	selector := artifact.Selector{Kind: input.Kind, LUID: input.LUID, Path: input.Path, ExpectedWorkspaceID: cmp.Or(input.ExpectedWorkspaceID, workspace.ID)}
	if input.ExpectedArtifact != nil {
		selector.Expected = new(artifactItem(*input.ExpectedArtifact))
	}
	item, err := artifact.ResolveRemovalSource(ctx, workspace.Root, selector)
	if err != nil {
		return workspaceaction.ArtifactTarget{}, mapArtifactResolutionError("workspace.artifact.delete", workspace.Name, input.LUID, err)
	}
	if preview, ok := ctx.Value(desktopDeletePreviewKey{}).(*artifact.DeleteRequest); ok {
		*preview = artifact.DeleteRequest{Workspace: workspace.Root, ExpectedWorkspaceID: workspace.ID, Expected: item}
	}
	target := deleteArtifact(item)
	target.WorkspaceID = workspace.ID
	return target, nil
}

func mapArtifactResolutionError(operation, workspace, resource string, cause error) error {
	ambiguous, ok := errors.AsType[*artifact.AmbiguousSelectorError](cause)
	if !ok {
		return cause
	}
	ambiguous.FullStatusCommand = commandhint.Command("workspace", "status", "--workspace", workspace, "--full")
	structured := &errs.Error{
		ID:               operation + ".ambiguous",
		Kind:             errs.KindUsage,
		Operation:        operation,
		Resource:         resource,
		Summary:          "The managed artifact selector matched more than one exact artifact.",
		Cause:            cause,
		Retryable:        errs.Bool(false),
		CorrectiveAction: "Review the bounded candidates with " + ambiguous.FullStatusCommand + ", then select one exact workspace-relative artifact path.",
		Phase:            errs.PhaseValidation,
		Outcome:          errs.OutcomeNotAttempted,
	}
	return clierr.WithOutput(ambiguousArtifactOutput{
		Status:            "ambiguous",
		Workspace:         workspace,
		Kind:              ambiguous.Kind,
		Name:              ambiguous.Name,
		LUID:              ambiguous.LUID,
		Candidates:        append([]artifact.AmbiguousCandidate(nil), ambiguous.Candidates...),
		Truncated:         ambiguous.Truncated,
		FullStatusCommand: ambiguous.FullStatusCommand,
	}, structured)
}

type ambiguousArtifactOutput struct {
	Status            string                        `json:"status"`
	Workspace         string                        `json:"workspace"`
	Kind              string                        `json:"kind"`
	Name              string                        `json:"name,omitempty"`
	LUID              string                        `json:"luid,omitempty"`
	Candidates        []artifact.AmbiguousCandidate `json:"candidates"`
	Truncated         int                           `json:"truncated"`
	FullStatusCommand string                        `json:"full_status_command"`
}

func (a *workspaceRuntime) DeleteArtifact(ctx context.Context, request workspaceaction.ArtifactDeleteRequest) (workspaceaction.ArtifactTarget, error) {
	workspace, err := a.resolve(ctx, request.Workspace)
	if err != nil {
		return workspaceaction.ArtifactTarget{}, err
	}
	target := artifact.DeleteRequest{Workspace: workspace.Root, ExpectedWorkspaceID: request.Expected.WorkspaceID, Expected: artifactItem(request.Expected)}
	if reviewed, ok := ctx.Value(desktopDeleteConfirmationKey{}).(artifact.DeleteRequest); ok {
		if reviewed.Workspace != target.Workspace || reviewed.Expected.Path != target.Expected.Path {
			return workspaceaction.ArtifactTarget{}, errors.New("the deletion target changed after the preview")
		}
		target = reviewed
	}
	item, err := artifact.Delete(ctx, target)
	return deleteArtifact(item), err
}

func artifactItem(target workspaceaction.ArtifactTarget) artifact.Item {
	return artifact.Item{Kind: target.Kind, LUID: target.LUID, Name: target.Name, Path: target.Path, CanonicalPath: target.CanonicalPath, State: target.State, ServerOrigin: target.ServerOrigin, SiteLUID: target.SiteLUID, BaselineFingerprint: target.BaselineFingerprint, CurrentFingerprint: target.CurrentFingerprint, TreeFingerprint: target.TreeFingerprint}
}

func statusArtifact(item artifact.Item) workspaceaction.StatusArtifact {
	diagnostic := ""
	if len(item.Warnings) > 0 {
		diagnostic = item.Warnings[0]
	}
	return workspaceaction.StatusArtifact{
		Kind: item.Kind, LUID: item.LUID, Name: item.Name, Path: item.Path, State: item.State,
		Reason: item.Reason, Diagnostic: diagnostic, CanonicalPath: item.CanonicalPath,
		SourceServerOrigin: item.ServerOrigin, SourceSiteLUID: item.SiteLUID,
		SourceEnvironment: item.SourceEnvironment, SourceSite: item.SourceSite,
		BaselineFingerprint: item.BaselineFingerprint, CurrentFingerprint: item.CurrentFingerprint,
	}
}
func moveArtifact(item artifact.Item) workspaceaction.MoveArtifact {
	return workspaceaction.MoveArtifact{Kind: item.Kind, LUID: item.LUID, Name: item.Name, Path: item.Path, State: item.State, ServerOrigin: item.ServerOrigin, SiteLUID: item.SiteLUID, BaselineFingerprint: item.BaselineFingerprint, CurrentFingerprint: item.CurrentFingerprint, Warnings: append([]string(nil), item.Warnings...)}
}
func deleteArtifact(item artifact.Item) workspaceaction.ArtifactTarget {
	return workspaceaction.ArtifactTarget{Kind: item.Kind, LUID: item.LUID, Name: item.Name, Path: item.Path, State: item.State, CanonicalPath: item.CanonicalPath, ServerOrigin: item.ServerOrigin, SiteLUID: item.SiteLUID, BaselineFingerprint: item.BaselineFingerprint, CurrentFingerprint: item.CurrentFingerprint, TreeFingerprint: item.TreeFingerprint, HasUnmanagedEntries: item.HasUnmanagedEntries, Warnings: append([]string(nil), item.Warnings...)}
}

func workspaceIdentity(item workspacecore.Record) workspaceaction.Workspace {
	return workspaceaction.Workspace{Name: item.Name, ID: item.ID, Root: item.Root, Status: item.Status, Violations: item.Violations}
}

func workspaceRegistration(item workspacecore.Record) workspaceaction.Registration {
	return workspaceaction.Registration{Workspace: workspaceIdentity(item), ManifestVersion: 1, Registered: item.Available && item.ManifestValid, Default: item.Default}
}
