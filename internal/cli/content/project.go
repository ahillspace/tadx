package content

import (
	"context"
	"errors"

	"github.com/ahillspace/tadx/actions/batchinput"
	projectops "github.com/ahillspace/tadx/actions/project"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/spf13/cobra"
)

type ProjectLister interface {
	ListProjects(context.Context, projectops.ListInput) (projectops.ListOutput, error)
}

type ProjectInspector interface {
	InspectProject(context.Context, projectops.InspectInput) (projectops.InspectOutput, error)
}

type ProjectCreator interface {
	CreateProject(context.Context, projectops.CreateInput, bool) (projectops.CreateOutput, error)
}

type ProjectUpdater interface {
	UpdateProject(context.Context, projectops.UpdateInput, bool) (projectops.UpdateOutput, error)
}

type ProjectDeleter interface {
	DeleteProject(context.Context, projectops.DeleteInput, bool) (projectops.DeleteOutput, error)
}

func newProject(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	command := &cobra.Command{Use: "project", Short: "Inspect Tableau projects"}
	selection.Add(command, "project.list", func() *cobra.Command { return newProjectList(deps) })
	selection.Add(command, "project.inspect", func() *cobra.Command { return newProjectInspect(deps) })
	if deps.ProjectCreator != nil {
		selection.Add(command, "project.create", func() *cobra.Command { return newProjectCreate(deps) })
	}
	if deps.ProjectUpdater != nil {
		selection.Add(command, "project.update", func() *cobra.Command { return newProjectUpdate(deps) })
	}
	if deps.ProjectDeleter != nil {
		selection.Add(command, "project.delete", func() *cobra.Command { return newProjectDelete(deps) })
	}
	if deps.ProjectMover != nil {
		selection.Add(command, "project.move", func() *cobra.Command { return newProjectMove(deps) })
	}
	return command
}

func newProjectCreate(deps Dependencies) *cobra.Command {
	var input projectops.CreateInput
	var parentLUID, parentPath string
	var preview bool
	command := &cobra.Command{
		Use: "create", Short: "Create one project.",
		Annotations: map[string]string{"tadx.capability": "project.create"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noContentArgs("project.create")(command, args); err != nil {
				return err
			}
			if input.Environment == "" || input.Name == "" {
				return clierr.Usage("project.create", errors.New("--environment and --name are required"))
			}
			hasID, hasPath := command.Flags().Changed("parent-id"), command.Flags().Changed("parent")
			if hasID && hasPath {
				return clierr.Usage("project.create", errors.New("use at most one of --parent-id or --parent"))
			}
			if batchinput.Active(command.Context()) {
				if err := projectops.ValidateCreateInput(input); err != nil {
					return err
				}
			}
			input.SetParentSelector(parentLUID, parentPath)
			if hasID || hasPath {
				if err := input.ValidateParentSelector(); err != nil {
					return err
				}
				if err := batchinput.Reference(command.Context(), deps.BatchTargets, input.Environment, "project", &input.ParentSelector); err != nil {
					return err
				}
			}
			batchinput.Record(command.Context(), batchinput.NamedTarget(input.Environment, input.Site, "project", string(input.ParentSelector.LUID), input.Name))
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.ProjectCreator.CreateProject(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.Name, "name", "", "exact new project name")
	command.Flags().StringVar(&input.Description, "description", "", "project description")
	command.Flags().StringVar(&input.ContentPermissions, "content-permissions", "", "explicit Tableau content permission mode")
	command.Flags().StringVar(&parentLUID, "parent-id", "", "authoritative parent project LUID")
	command.Flags().StringVar(&parentPath, "parent", "", "exact slash-delimited parent project path")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newProjectUpdate(deps Dependencies) *cobra.Command {
	var input projectops.UpdateInput
	var projectLUID, projectPath, name, description, contentPermissions string
	var preview bool
	command := &cobra.Command{
		Use: "update", Short: "Update one exact project.",
		Annotations: map[string]string{"tadx.capability": "project.update"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noContentArgs("project.update")(command, args); err != nil {
				return err
			}
			if input.Environment == "" || (projectLUID == "") == (projectPath == "") {
				return clierr.Usage("project.update", errors.New("--environment and exactly one of --id or --project are required"))
			}
			if !(command.Flags().Changed("name") || command.Flags().Changed("new-name")) && !command.Flags().Changed("description") && !command.Flags().Changed("content-permissions") {
				return clierr.Usage("project.update", errors.New("at least one metadata change is required"))
			}
			input.SetSelector(projectLUID, projectPath)
			if command.Flags().Changed("name") || command.Flags().Changed("new-name") {
				input.Name = &name
			}
			if command.Flags().Changed("description") {
				input.Description = &description
			}
			if command.Flags().Changed("content-permissions") {
				input.ContentPermissions = &contentPermissions
			}
			if batchinput.Active(command.Context()) {
				if err := projectops.ValidateUpdateInput(input); err != nil {
					return err
				}
			}
			return batchinput.Resource(command.Context(), deps.BatchTargets, input.Environment, "project", &input.Selector)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.ProjectUpdater.UpdateProject(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&projectLUID, "id", "", "authoritative project LUID")
	command.Flags().StringVar(&projectLUID, "project-id", "", "legacy alias for --id")
	command.MarkFlagsMutuallyExclusive("id", "project-id")
	command.Flags().StringVar(&projectPath, "project", "", "exact slash-delimited project path")
	command.Flags().StringVar(&name, "new-name", "", "replacement project name")
	command.Flags().StringVar(&name, "name", "", "legacy alias for --new-name")
	command.MarkFlagsMutuallyExclusive("new-name", "name")
	command.Flags().StringVar(&description, "description", "", "replacement project description")
	command.Flags().StringVar(&contentPermissions, "content-permissions", "", "replacement Tableau content permission mode")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newProjectDelete(deps Dependencies) *cobra.Command {
	var input projectops.DeleteInput
	var preview bool
	command := &cobra.Command{
		Use: "delete", Short: "Delete one exact project.",
		Annotations: map[string]string{"tadx.capability": "project.delete"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noContentArgs("project.delete")(command, args); err != nil {
				return err
			}
			if input.Environment == "" || input.ProjectLUID == "" {
				return clierr.Usage("project.delete", errors.New("--environment and --id are required"))
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.ProjectDeleter.DeleteProject(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.ProjectLUID, "id", "", "authoritative project LUID")
	command.Flags().StringVar(&input.ProjectLUID, "project-id", "", "legacy alias for --id")
	command.MarkFlagsMutuallyExclusive("id", "project-id")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newProjectList(deps Dependencies) *cobra.Command {
	var input projectops.ListInput
	var topLevel bool
	command := &cobra.Command{
		Use: "list", Short: "List projects with bounded live reads or explicit --all.", Annotations: map[string]string{"tadx.capability": "project.list"}, Args: noContentArgs("project.list"),
		RunE: func(command *cobra.Command, _ []string) error {
			if command.Flags().Changed("top-level") {
				input.TopLevel = &topLevel
			}
			result, err := deps.ProjectLister.ListProjects(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(&input.Name, "name", "", "exact project-name filter")
	command.Flags().StringVar(&input.ParentLUID, "parent-id", "", "authoritative direct parent project LUID filter")
	command.Flags().StringVar(&input.OwnerName, "owner", "", "exact owner name or listed owner LUID filter")
	command.Flags().BoolVar(&topLevel, "top-level", false, "filter by top-level project status")
	command.Flags().BoolVar(&input.All, "all", false, "return all matching records, up to 10000; cannot combine with --limit")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum projects to render, from 1 to 10000 (default 25)")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	command.Flags().BoolVar(&input.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return command
}

func newProjectInspect(deps Dependencies) *cobra.Command {
	var input projectops.InspectInput
	var projectLUID, projectPath string
	command := &cobra.Command{
		Use: "inspect", Short: "Inspect one exact project.", Annotations: map[string]string{"tadx.capability": "project.inspect"},
		Args: func(command *cobra.Command, args []string) error {
			if err := noContentArgs("project.inspect")(command, args); err != nil {
				return err
			}
			if (projectLUID == "") == (projectPath == "") {
				return clierr.Usage("project.inspect", errors.New("use exactly one of --id or --project"))
			}
			input.SetSelector(projectLUID, projectPath)
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.ProjectInspector.InspectProject(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(&projectLUID, "id", "", "authoritative project LUID")
	command.Flags().StringVar(&projectLUID, "project-id", "", "legacy alias for --id")
	command.MarkFlagsMutuallyExclusive("id", "project-id")
	command.Flags().StringVar(&projectPath, "project", "", "exact slash-delimited project path")
	command.Flags().BoolVar(&input.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return command
}
func noContentArgs(operation string) cobra.PositionalArgs {
	return func(command *cobra.Command, args []string) error {
		if err := cobra.NoArgs(command, args); err != nil {
			return clierr.Usage(operation, err)
		}
		return nil
	}
}
