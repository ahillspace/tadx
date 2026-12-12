package content

import (
	"context"
	"errors"
	flowops "github.com/ahillspace/tadx/actions/flow"

	"github.com/ahillspace/tadx/actions/batchinput"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/spf13/cobra"
)

type FlowLister interface {
	ListFlows(context.Context, flowops.ListInput) (flowops.ListOutput, error)
}
type FlowInspector interface {
	InspectFlow(context.Context, flowops.InspectInput) (flowops.InspectOutput, error)
}
type FlowPuller interface {
	PullFlow(context.Context, flowops.PullInput) (flowops.PullOutput, error)
}
type FlowPublisher interface {
	PublishFlow(context.Context, flowops.PublishInput, bool) (flowops.PublishOutput, error)
}
type FlowMover interface {
	MoveFlow(context.Context, flowops.MoveInput, bool) (flowops.MoveOutput, error)
}
type FlowDeleter interface {
	DeleteFlow(context.Context, flowops.DeleteInput, bool) (flowops.DeleteOutput, error)
}

func newFlow(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	command := &cobra.Command{Use: "flow", Short: "Operate Tableau flows"}
	selection.Add(command, "flow.list", func() *cobra.Command { return newFlowList(deps) })
	selection.Add(command, "flow.inspect", func() *cobra.Command { return newFlowInspect(deps) })
	selection.Add(command, "flow.pull", func() *cobra.Command { return newFlowPull(deps) })
	selection.Add(command, "flow.publish", func() *cobra.Command { return newFlowPublish(deps) })
	selection.Add(command, "flow.move", func() *cobra.Command { return newFlowMove(deps) })
	selection.Add(command, "flow.delete", func() *cobra.Command { return newFlowDelete(deps) })
	if deps.FlowUpdater != nil {
		selection.Add(command, "flow.update", func() *cobra.Command { return newFlowUpdate(deps) })
	}
	return command
}

func newFlowList(deps Dependencies) *cobra.Command {
	var input flowops.ListInput
	command := &cobra.Command{Use: "list", Short: "List flows with bounded live reads or explicit --all.", Annotations: map[string]string{"tadx.capability": "flow.list"}, Args: noContentArgs("flow.list"), RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.FlowLister.ListFlows(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(&input.Name, "name", "", "exact flow-name filter")
	command.Flags().StringVar(&input.OwnerName, "owner", "", "exact owner-name filter")
	command.Flags().StringVar(&input.ProjectLUID, "project-id", "", "authoritative project LUID filter")
	command.Flags().StringVar(&input.ProjectName, "project-name", "", "exact leaf project name filter; not a project path")
	command.Flags().BoolVar(&input.All, "all", false, "return all matching records, up to 10000; cannot combine with --limit")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum flows to render, from 1 to 10000 (default 25)")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	command.Flags().BoolVar(&input.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return command
}

func newFlowInspect(deps Dependencies) *cobra.Command {
	var input flowops.InspectInput
	var luid, name, projectPath, projectID string
	command := &cobra.Command{Use: "inspect", Short: "Inspect one exact flow.", Annotations: map[string]string{"tadx.capability": "flow.inspect"}, Args: selectorArgsWithProjectID("flow.inspect", &luid, &name, &projectPath, &projectID, input.SetSelectorWithProjectLUID), RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.FlowInspector.InspectFlow(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(&luid, "id", "", "authoritative flow LUID")
	command.Flags().StringVar(&name, "name", "", "exact flow name")
	command.Flags().StringVar(&projectPath, "project", "", "exact slash-delimited project path")
	command.Flags().StringVar(&projectID, "project-id", "", "authoritative project LUID")
	command.Flags().BoolVar(&input.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return command
}

func newFlowPull(deps Dependencies) *cobra.Command {
	var input flowops.PullInput
	var selection pullSelection
	command := &cobra.Command{Use: "pull", Short: "Pull unchanged native flow artifacts in parallel.", Annotations: map[string]string{"tadx.capability": "flow.pull"}, Args: func(command *cobra.Command, args []string) error {
		return selection.bind(command, args, deps.BatchTargets, "flow", input.Environment, input.Workspace)
	},
		RunE: func(command *cobra.Command, _ []string) error {
			return runContentSelection(command.Context(), "flow.pull", selection.ids, deps.Renderer, func(ctx context.Context, id string) (flowops.PullOutput, error) {
				prepared := selection.prepared[id]
				if prepared.err != nil {
					return flowops.PullOutput{}, prepared.err
				}
				item := input
				item.ExpectedWorkspaceID, item.ExpectedWorkspaceRoot = prepared.target.WorkspaceID, prepared.target.WorkspaceRoot
				item.SetSelector(id, selection.name, selection.projectPath)
				return deps.FlowPuller.PullFlow(ctx, item)
			})
		}}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringArrayVar(&selection.ids, "id", nil, "authoritative flow LUID; repeat for up to 100 items, processed in parallel")
	command.Flags().StringVar(&selection.name, "name", "", "exact flow name")
	command.Flags().StringVar(&selection.projectPath, "project", "", "exact slash-delimited project path")
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace a dirty local flow artifact")
	command.Flags().BoolVar(&input.Preview, "preview", false, "resolve acquisition scope and local conflicts without writing artifacts")
	command.Flags().Bool("no-wait", false, "start the local download in the background and return one check-status command without polling")
	command.MarkFlagsMutuallyExclusive("preview", "no-wait")
	return command
}

func newFlowPublish(deps Dependencies) *cobra.Command {
	var input flowops.PublishInput
	var prepared map[string]flowops.PublishOutput
	var artifacts []string
	var projectLUID, projectPath string
	var preview bool
	command := &cobra.Command{Use: "publish", Short: "Publish native flow artifacts in parallel.", Annotations: map[string]string{"tadx.capability": "flow.publish"}, Args: func(command *cobra.Command, args []string) error {
		if err := noContentArgs("flow.publish")(command, args); err != nil {
			return err
		}
		var err error
		artifacts, err = publishSelections(artifacts, "flow", input.Name, input.File, input.ArtifactID, input.ArtifactName)
		if err != nil {
			return clierr.Usage("flow.publish", err)
		}
		input.ArtifactPath = artifacts[0]
		input.SetProjectSelector(projectLUID, projectPath)
		if err := flowops.ValidatePublishInput(input); err != nil {
			return err
		}
		prepared, err = prepareFlowPublications(command, deps, input, artifacts)
		return err
	}, RunE: func(command *cobra.Command, _ []string) error {
		reporter := progress.New(command.ErrOrStderr())
		return runPublishSelection(command.Context(), "flow.publish", "flow", artifacts, preview, deps.Renderer, reporter, func(ctx context.Context, artifact string) (flowops.PublishOutput, error) {
			item := input
			item.ArtifactPath = artifact
			if prepared != nil {
				out := prepared[artifact]
				if preview {
					return out, nil
				}
				item = out.Plan.PrepareInput(item)
			}
			return deps.FlowPublisher.PublishFlow(ctx, item, preview)
		})
	}}
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().StringArrayVar(&artifacts, "artifact", nil, managedArtifactFlagHelp("flow", "DailyPrep--identity")+"; repeat for up to 100 items, processed in parallel")
	command.Flags().StringVar(&input.File, "file", "", "standalone native .tfl or .tflx file; no managed artifact required")
	command.Flags().StringVar(&input.ArtifactID, "id", "", "exact source flow LUID within the resolved workspace")
	command.Flags().StringVar(&input.ArtifactName, "artifact-name", "", "unique exact managed flow name within the resolved workspace")
	command.Flags().StringVar(&input.Environment, "environment", "", "write environment alias; may be omitted when exactly one environment is configured")
	command.Flags().StringVar(&input.Name, "name", "", "published flow name; defaults to artifact name")
	command.Flags().StringVar(&projectLUID, "project-id", "", "authoritative destination project LUID")
	command.Flags().StringVar(&projectPath, "project", "", "exact destination project path")
	command.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace the exact colliding flow")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	command.Flags().Bool("no-wait", false, "start publication in the background and return a check-status command without polling")
	command.MarkFlagsMutuallyExclusive("preview", "no-wait")
	return command
}

func newFlowMove(deps Dependencies) *cobra.Command {
	var input flowops.MoveInput
	var flowLUID, name, sourceProject, projectLUID, projectPath string
	var preview bool
	command := &cobra.Command{Use: "move", Short: "Move one exact flow.", Annotations: map[string]string{"tadx.capability": "flow.move"}, Args: func(command *cobra.Command, args []string) error {
		if err := selectorArgs("flow.move", &flowLUID, &name, &sourceProject, input.SetFlowSelector)(command, args); err != nil {
			return err
		}
		if input.Environment == "" {
			return clierr.Usage("flow.move", errors.New("--environment is required for a remote move"))
		}
		if (projectLUID == "") == (projectPath == "") {
			return clierr.Usage("flow.move", errors.New("use exactly one of --destination-project-id or --destination-project"))
		}
		input.SetProjectSelector(projectLUID, projectPath)
		if batchinput.Active(command.Context()) {
			if err := flowops.ValidateMoveInput(input); err != nil {
				return err
			}
		}
		return batchinput.Resource(command.Context(), deps.BatchTargets, input.Environment, "flow", &input.FlowSelector)
	}, RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.FlowMover.MoveFlow(command.Context(), input, preview)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	readTargetFlags(command, &input.Environment, &flowLUID, &name, &sourceProject)
	command.Flags().StringVar(&projectLUID, "destination-project-id", "", "authoritative destination project LUID")
	command.Flags().StringVar(&projectPath, "destination-project", "", "exact destination project path")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newFlowDelete(deps Dependencies) *cobra.Command {
	var input flowops.DeleteInput
	var luid, name, projectPath string
	var preview bool
	command := &cobra.Command{Use: "delete", Short: "Delete one exact remote flow.", Annotations: map[string]string{"tadx.capability": "flow.delete"}, Args: func(command *cobra.Command, args []string) error {
		if err := selectorArgs("flow.delete", &luid, &name, &projectPath, input.SetSelector)(command, args); err != nil {
			return err
		}
		if input.Environment == "" {
			return clierr.Usage("flow.delete", errors.New("--environment is required for remote deletion"))
		}
		return batchinput.Resource(command.Context(), deps.BatchTargets, input.Environment, "flow", &input.Selector)
	}, RunE: func(command *cobra.Command, _ []string) error {
		result, err := deps.FlowDeleter.DeleteFlow(command.Context(), input, preview)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	}}
	readTargetFlags(command, &input.Environment, &luid, &name, &projectPath)
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote deletion without performing it")
	return command
}

func readTargetFlags(command *cobra.Command, environment, luid, name, projectPath *string) {
	command.Flags().StringVar(environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(luid, "id", "", "authoritative flow LUID")
	command.Flags().StringVar(name, "name", "", "exact flow name")
	command.Flags().StringVar(projectPath, "project", "", "exact slash-delimited project path")
}

func selectorArgs(operation string, luid, name, projectPath *string, set func(string, string, string)) cobra.PositionalArgs {
	return func(command *cobra.Command, args []string) error {
		if err := noContentArgs(operation)(command, args); err != nil {
			return err
		}
		if *luid != "" {
			if *name != "" || *projectPath != "" {
				return clierr.Usage(operation, errors.New("use either --id or exact --name and --project"))
			}
			set(*luid, "", "")
			return nil
		}
		if *name == "" || *projectPath == "" {
			return clierr.Usage(operation, errors.New("use --id or both --name and --project"))
		}
		set("", *name, *projectPath)
		return nil
	}
}

func selectorArgsWithProjectID(operation string, luid, name, projectPath, projectID *string, set func(string, string, string, string)) cobra.PositionalArgs {
	return func(command *cobra.Command, args []string) error {
		if err := noContentArgs(operation)(command, args); err != nil {
			return err
		}
		if *luid != "" {
			if *name != "" || *projectPath != "" || *projectID != "" {
				return clierr.Usage(operation, errors.New("use either --id or exact --name with --project or --project-id"))
			}
			set(*luid, "", "", "")
			return nil
		}
		if *name == "" || (*projectPath == "" && *projectID == "") {
			return clierr.Usage(operation, errors.New("use --id or exact --name with --project or --project-id"))
		}
		if *projectPath != "" && *projectID != "" {
			return clierr.Usage(operation, errors.New("use exactly one of --project or --project-id"))
		}
		set("", *name, *projectPath, *projectID)
		return nil
	}
}
