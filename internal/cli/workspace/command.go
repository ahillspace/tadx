// Package workspace contains thin Cobra plumbing for named workspace commands.
package workspace

import (
	"context"
	"errors"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/ahillspace/tadx/internal/pathspec"
	"github.com/spf13/cobra"
)

type Creator interface {
	Create(context.Context, workspaceaction.CreateInput) (workspaceaction.CreateOutput, error)
}
type Registrar interface {
	Register(context.Context, workspaceaction.RegisterInput) (workspaceaction.RegisterOutput, error)
}
type Cloner interface {
	Clone(context.Context, workspaceaction.CloneInput) (workspaceaction.CloneOutput, error)
}
type Lister interface {
	List(context.Context, workspaceaction.ListInput) (workspaceaction.ListOutput, error)
}
type Statuser interface {
	Status(context.Context, workspaceaction.StatusInput) (workspaceaction.StatusOutput, error)
}
type Mover interface {
	Move(context.Context, workspaceaction.MoveInput) (workspaceaction.MoveOutput, error)
}
type Deleter interface {
	DeleteArtifact(context.Context, workspaceaction.DeleteArtifactInput, bool) (workspaceaction.DeleteArtifactOutput, error)
}
type Cleaner interface {
	Clean(context.Context, workspaceaction.CleanInput) (workspaceaction.CleanOutput, error)
}
type DefaultSetter interface {
	SetDefault(context.Context, workspaceaction.SetDefaultInput) (workspaceaction.SetDefaultOutput, error)
}
type Unregistrar interface {
	Unregister(context.Context, workspaceaction.UnregisterInput) (workspaceaction.UnregisterOutput, error)
}
type WorkspaceDeleter interface {
	DeleteWorkspace(context.Context, workspaceaction.DeleteWorkspaceInput, bool) (workspaceaction.DeleteWorkspaceOutput, error)
}
type Renderer interface{ Render(any) error }

type Dependencies struct {
	Creator          Creator
	Registrar        Registrar
	Cloner           Cloner
	Lister           Lister
	Statuser         Statuser
	Mover            Mover
	Deleter          Deleter
	Cleaner          Cleaner
	DefaultSetter    DefaultSetter
	Unregistrar      Unregistrar
	BatchUnregister  func(context.Context, string, bool) workspaceaction.UnregisterTarget
	WorkspaceDeleter WorkspaceDeleter
	Renderer         Renderer
	BatchTargets     batchinput.Resolver
	Uses             map[string]string
	Shorts           map[string]string
}

func New(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	command := &cobra.Command{Use: "workspace", Short: "Manage named local workspaces"}
	selection.Add(command, "workspace.create", func() *cobra.Command { return newCreate(deps) })
	selection.Add(command, "workspace.register", func() *cobra.Command { return newRegister(deps) })
	selection.Add(command, "workspace.clone", func() *cobra.Command { return newClone(deps) })
	selection.Add(command, "workspace.list", func() *cobra.Command { return newList(deps) })
	selection.Add(command, "workspace.status", func() *cobra.Command { return newStatus(deps) })
	selection.Add(command, "workspace.set-default", func() *cobra.Command { return newSetDefault(deps) })
	selection.Add(command, "workspace.unregister", func() *cobra.Command { return newUnregister(deps) })
	selection.Add(command, "workspace.delete", func() *cobra.Command { return newDeleteWorkspace(deps) })
	selection.Add(command, "workspace.clean", func() *cobra.Command { return newClean(deps) })
	if selection == "" {
		command.AddCommand(newMove(deps, true))
	}
	if selection.Wants("workspace.move") || selection.Wants("workspace.artifact") {
		command.AddCommand(newArtifact(deps, selected...))
	}
	return command
}

func newSetDefault(deps Dependencies) *cobra.Command {
	var input workspaceaction.SetDefaultInput
	command := &cobra.Command{Use: use(deps, "workspace.set-default", "set-default <name>"), Short: short(deps, "workspace.set-default", "Set the default workspace."), Annotations: map[string]string{"tadx.capability": "workspace.set-default"}, Args: func(command *cobra.Command, args []string) error {
		if err := exactArgs("workspace.set-default", 1)(command, args); err != nil {
			return err
		}
		input.Name = args[0]
		return nil
	}, RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.DefaultSetter.SetDefault(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newUnregister(deps Dependencies) *cobra.Command {
	var input workspaceaction.UnregisterInput
	command := &cobra.Command{Use: use(deps, "workspace.unregister", "unregister <name>"), Short: short(deps, "workspace.unregister", "Unregister a workspace and preserve its files."), Annotations: map[string]string{"tadx.capability": "workspace.unregister"}, Args: func(command *cobra.Command, args []string) error {
		if err := exactArgs("workspace.unregister", 1)(command, args); err != nil {
			return err
		}
		input.Name = args[0]
		input.NameSet = true
		return prepareUnregister(command.Context(), deps, &input)
	}, RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.Unregistrar.Unregister(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newDeleteWorkspace(deps Dependencies) *cobra.Command {
	var input workspaceaction.DeleteWorkspaceInput
	var preview bool
	command := &cobra.Command{Use: use(deps, "workspace.delete", "delete <name>"), Short: short(deps, "workspace.delete", "Delete one exact registered workspace and its files."), Annotations: map[string]string{"tadx.capability": "workspace.delete"}, Args: func(command *cobra.Command, args []string) error {
		if err := exactArgs("workspace.delete", 1)(command, args); err != nil {
			return err
		}
		input.Name = args[0]
		return prepareWorkspaceDelete(command.Context(), deps, input.Name)
	}, RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.WorkspaceDeleter.DeleteWorkspace(command.Context(), input, preview)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	command.Flags().BoolVar(&input.Force, "force", false, "acknowledge deletion of dirty or invalid local artifacts")
	command.Flags().BoolVar(&preview, "preview", false, "preview the local deletion without performing it")
	return command
}

func newClean(deps Dependencies) *cobra.Command {
	var input workspaceaction.CleanInput
	command := &cobra.Command{
		Use: use(deps, "workspace.clean", "clean"), Short: short(deps, "workspace.clean", "Remove selected disposable workspace state."),
		Annotations: map[string]string{"tadx.capability": "workspace.clean"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("workspace.clean")(command, args); err != nil {
				return err
			}
			if input.Workspace == "" || input.Class == "" {
				return clierr.Usage("workspace.clean", errors.New("--workspace and --class are required"))
			}
			return prepareWorkspaceClean(command.Context(), deps, input)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Cleaner.Clean(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name")
	command.Flags().StringVar(&input.Class, "class", "", "disposable state class: temporary, cache, logs, or all")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newCreate(deps Dependencies) *cobra.Command {
	var input workspaceaction.CreateInput
	command := &cobra.Command{
		Use: use(deps, "workspace.create", "create <name>"), Short: short(deps, "workspace.create", "Create and register a named workspace."),
		Annotations: map[string]string{"tadx.capability": "workspace.create"},
		Args: func(command *cobra.Command, args []string) error {
			if err := exactArgs("workspace.create", 1)(command, args); err != nil {
				return err
			}
			input.Name = args[0]
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Creator.Create(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Path, "path", "", "new workspace root or existing empty real directory")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newRegister(deps Dependencies) *cobra.Command {
	var input workspaceaction.RegisterInput
	command := &cobra.Command{
		Use: use(deps, "workspace.register", "register [name]"), Short: short(deps, "workspace.register", "Adopt an existing workspace directory."),
		Annotations: map[string]string{"tadx.capability": "workspace.register"},
		Args: func(command *cobra.Command, args []string) error {
			if err := cobra.MaximumNArgs(1)(command, args); err != nil {
				return clierr.Usage("workspace.register", err)
			}
			if input.Path == "" {
				return clierr.Usage("workspace.register", errors.New("--path is required"))
			}
			if len(args) == 1 {
				input.Name = args[0]
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Registrar.Register(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Path, "path", "", "existing machine-local workspace root")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newClone(deps Dependencies) *cobra.Command {
	var input workspaceaction.CloneInput
	command := &cobra.Command{
		Use: use(deps, "workspace.clone", "clone <source>"), Short: short(deps, "workspace.clone", "Copy a workspace to a new root."),
		Annotations: map[string]string{"tadx.capability": "workspace.clone"},
		Args: func(command *cobra.Command, args []string) error {
			if err := exactArgs("workspace.clone", 1)(command, args); err != nil {
				return err
			}
			if input.Name == "" {
				return clierr.Usage("workspace.clone", errors.New("--name is required"))
			}
			input.Source = args[0]
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Cloner.Clone(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Name, "name", "", "new logical workspace name")
	command.Flags().StringVar(&input.Path, "path", "", "override the default root for the clone")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newList(deps Dependencies) *cobra.Command {
	var input workspaceaction.ListInput
	command := &cobra.Command{
		Use: use(deps, "workspace.list", "list"), Short: short(deps, "workspace.list", "List registered workspaces."),
		Annotations: map[string]string{"tadx.capability": "workspace.list"}, Args: noArgs("workspace.list"),
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Lister.List(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().BoolVar(&input.All, "all", false, "return all workspaces, up to 10000; cannot combine with --limit or --cursor")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum workspaces to return, up to 10000")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	return command
}

func newStatus(deps Dependencies) *cobra.Command {
	var input workspaceaction.StatusInput
	command := &cobra.Command{
		Use: use(deps, "workspace.status", "status"), Short: short(deps, "workspace.status", "Inspect a named workspace."),
		Annotations: map[string]string{"tadx.capability": "workspace.status"}, Args: noArgs("workspace.status"),
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Statuser.Status(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().BoolVar(&input.All, "all", false, "return all workspace artifacts, up to 10000; cannot combine with --limit or --cursor")
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum artifacts to inspect, up to 10000")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	return command
}

func newMove(deps Dependencies, hidden bool) *cobra.Command {
	var input workspaceaction.MoveInput
	command := &cobra.Command{
		Use: use(deps, "workspace.move", "move"), Short: short(deps, "workspace.move", "Move one exact managed artifact."),
		Hidden: hidden,
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("workspace.move")(command, args); err != nil {
				return err
			}
			if input.SourceWorkspace == "" || input.DestinationWorkspace == "" {
				return clierr.Usage("workspace.move", errors.New("--source and --destination are required"))
			}
			if err := validateSelector("workspace.move", input.Path, input.Kind, input.LUID); err != nil {
				return err
			}
			return prepareArtifactMove(command.Context(), deps, &input)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Mover.Move(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	if !hidden {
		command.Annotations = map[string]string{"tadx.capability": "workspace.move"}
	} else {
		command.Annotations = map[string]string{"tadx.alias": "true"}
	}
	command.Flags().StringVar(&input.SourceWorkspace, "source", "", "logical source workspace name")
	command.Flags().StringVar(&input.DestinationWorkspace, "destination", "", "logical destination workspace name")
	selectorFlags(command, &input.Path, &input.Kind, &input.LUID)
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview local changes without changing files or configuration")
	return command
}

func newArtifact(deps Dependencies, selected ...string) *cobra.Command {
	artifact := &cobra.Command{Use: "artifact", Short: "Manage exact local artifacts"}
	selection := commandset.Selected(selected)
	selection.Add(artifact, "workspace.move", func() *cobra.Command { return newMove(deps, false) })
	selection.Add(artifact, "workspace.artifact.delete", func() *cobra.Command { return newDeleteArtifact(deps) })
	return artifact
}

func newDeleteArtifact(deps Dependencies) *cobra.Command {
	var input workspaceaction.DeleteArtifactInput
	var preview bool
	command := &cobra.Command{
		Use: use(deps, "workspace.artifact.delete", "delete"), Short: short(deps, "workspace.artifact.delete", "Delete one exact managed artifact."),
		Annotations: map[string]string{"tadx.capability": "workspace.artifact.delete"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("workspace.artifact.delete")(command, args); err != nil {
				return err
			}
			if input.Workspace == "" {
				return clierr.Usage("workspace.artifact.delete", errors.New("--workspace is required"))
			}
			if err := validateSelector("workspace.artifact.delete", input.Path, input.Kind, input.LUID); err != nil {
				return err
			}
			return prepareArtifactDelete(command.Context(), deps, &input)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Deleter.DeleteArtifact(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name")
	selectorFlags(command, &input.Path, &input.Kind, &input.LUID)
	command.Flags().BoolVar(&input.Force, "force", false, "acknowledge deletion of a dirty artifact")
	command.Flags().BoolVar(&preview, "preview", false, "preview the local deletion without performing it")
	return command
}

func selectorFlags(command *cobra.Command, path, kind, luid *string) {
	command.Flags().StringVar(path, "artifact", "", "exact workspace-relative managed artifact path")
	command.Flags().StringVar(kind, "kind", "", "managed artifact kind")
	command.Flags().StringVar(luid, "id", "", "authoritative Tableau LUID")
}

func validateSelector(operation, path, kind, luid string) error {
	if path != "" {
		if pathspec.Escapes(path) {
			return clierr.Usage(operation, errors.New("--artifact must be a workspace-relative managed path"))
		}
		if kind != "" || luid != "" {
			return clierr.Usage(operation, errors.New("use either --artifact or both --kind and --id"))
		}
		return nil
	}
	if kind == "" || luid == "" {
		return clierr.Usage(operation, errors.New("both --kind and --id are required when --artifact is omitted"))
	}
	return nil
}

func noArgs(operation string) cobra.PositionalArgs { return exactArgs(operation, 0) }
func exactArgs(operation string, count int) cobra.PositionalArgs {
	return func(command *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(count)(command, args); err != nil {
			return clierr.Usage(operation, err)
		}
		return nil
	}
}
func use(deps Dependencies, id, fallback string) string {
	registered := deps.Uses[id]
	if registered == "" {
		return fallback
	}
	if _, arguments, found := strings.Cut(fallback, " "); found && !strings.Contains(registered, " ") {
		return registered + " " + arguments
	}
	return registered
}
func short(deps Dependencies, id, fallback string) string {
	if deps.Shorts[id] != "" {
		return deps.Shorts[id]
	}
	return fallback
}
