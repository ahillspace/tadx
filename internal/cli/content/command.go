// Package content contains thin Cobra plumbing for content lifecycle commands.
package content

import (
	"context"
	"errors"
	"fmt"
	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	flowops "github.com/ahillspace/tadx/actions/flow"
	projectops "github.com/ahillspace/tadx/actions/project"
	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"path"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/pathspec"
	"github.com/spf13/cobra"
)

// Puller executes workbook.pull.
type Puller interface {
	Execute(context.Context, workbookops.PullInput) (workbookops.PullOutput, error)
}

// Publisher executes workbook.publish or returns a preview.
type Publisher interface {
	Execute(context.Context, workbookops.PublishInput, bool) (workbookops.PublishOutput, error)
}

type WorkbookMover interface {
	MoveWorkbook(context.Context, workbookops.MoveInput, bool) (workbookops.MoveOutput, error)
}
type WorkbookUpdater interface {
	UpdateWorkbook(context.Context, workbookops.UpdateInput, bool) (workbookops.UpdateOutput, error)
}
type DatasourceMover interface {
	MoveDatasource(context.Context, datasourceops.MoveInput, bool) (datasourceops.MoveOutput, error)
}
type DatasourceUpdater interface {
	UpdateDatasource(context.Context, datasourceops.UpdateInput, bool) (datasourceops.UpdateOutput, error)
}
type FlowUpdater interface {
	UpdateFlow(context.Context, flowops.UpdateInput, bool) (flowops.UpdateOutput, error)
}
type ProjectMover interface {
	MoveProject(context.Context, projectops.MoveInput, bool) (projectops.MoveOutput, error)
}

// Renderer writes one structured result.
type Renderer interface{ Render(any) error }

// Dependencies contains content command wiring.
type Dependencies struct {
	DatasourceEditor      DatasourceEditor
	DatasourceEditBlocker func(string) string
	Puller                Puller
	Publisher             Publisher
	WorkbookLister        WorkbookLister
	WorkbookInspector     WorkbookInspector
	WorkbookSchema        WorkbookSchemaGetter
	WorkbookDeleter       WorkbookDeleter
	WorkbookMover         WorkbookMover
	WorkbookUpdater       WorkbookUpdater
	DatasourceLister      DatasourceLister
	DatasourceInspector   DatasourceInspector
	DatasourceSchema      DatasourceSchemaGetter
	DatasourcePuller      DatasourcePuller
	DatasourcePublisher   DatasourcePublisher
	DatasourceDeleter     DatasourceDeleter
	DatasourceMover       DatasourceMover
	DatasourceUpdater     DatasourceUpdater
	WorkbookValidator     WorkbookValidator
	WorkbookStructure     StructureDescriber
	DatasourceStructure   StructureDescriber
	ProjectLister         ProjectLister
	ProjectInspector      ProjectInspector
	ProjectCreator        ProjectCreator
	ProjectUpdater        ProjectUpdater
	ProjectDeleter        ProjectDeleter
	ProjectMover          ProjectMover
	FlowLister            FlowLister
	FlowInspector         FlowInspector
	FlowPuller            FlowPuller
	FlowPublisher         FlowPublisher
	FlowMover             FlowMover
	FlowDeleter           FlowDeleter
	FlowUpdater           FlowUpdater
	LineagePuller         LineagePuller
	Renderer              Renderer
	BatchTargets          batchinput.Resolver
	MutationsEnabled      bool
	PullUse               string
	PullShort             string
	PublishUse            string
	PublishShort          string
}

// New creates the content workbook command tree.
func New(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	content := &cobra.Command{
		Use:   "content",
		Short: "Operate Tableau content lifecycle",
		Long: "Operate workbook, datasource, flow, and project lifecycle with TADX.\n\n" +
			"TADX supports content discovery and schema inspection; it does not query datasource values or render views.",
	}
	workbook := &cobra.Command{Use: "workbook", Short: "Operate Tableau workbooks"}
	selection.Add(workbook, "workbook.pull", func() *cobra.Command { return newPull(deps) })
	selection.Add(workbook, "workbook.publish", func() *cobra.Command { return newPublish(deps) })
	if deps.WorkbookSchema != nil {
		selection.Add(workbook, "workbook.schema", func() *cobra.Command { return newWorkbookSchema(deps.WorkbookSchema, deps.Renderer) })
	}
	if deps.WorkbookLister != nil && deps.WorkbookInspector != nil {
		selection.Add(workbook, "workbook.list", func() *cobra.Command { return newWorkbookList(deps.WorkbookLister, deps.Renderer) })
		selection.Add(workbook, "workbook.inspect", func() *cobra.Command { return newWorkbookInspect(deps.WorkbookInspector, deps.Renderer) })
	}
	if deps.WorkbookDeleter != nil {
		selection.Add(workbook, "workbook.delete", func() *cobra.Command {
			return newWorkbookDelete(deps.WorkbookDeleter, deps.Renderer, deps.BatchTargets)
		})
	}
	if deps.WorkbookMover != nil {
		selection.Add(workbook, "workbook.move", func() *cobra.Command { return newWorkbookMove(deps) })
	}
	if deps.WorkbookUpdater != nil {
		selection.Add(workbook, "workbook.update", func() *cobra.Command { return newWorkbookUpdate(deps) })
	}
	if deps.WorkbookValidator != nil {
		selection.Add(workbook, "workbook.validate", func() *cobra.Command { return newWorkbookValidate(deps.WorkbookValidator, deps.Renderer) })
	}
	if deps.WorkbookStructure != nil {
		selection.Add(workbook, "workbook.structure", func() *cobra.Command { return newStructure(deps.WorkbookStructure, deps.Renderer, "workbook") })
	}
	content.AddCommand(workbook)
	if deps.DatasourceLister != nil && deps.DatasourceInspector != nil && selection.Wants("datasource") {
		datasource := newDatasourceInventory(deps.DatasourceLister, deps.DatasourceInspector, deps.Renderer, selected...)
		if deps.DatasourceSchema != nil {
			selection.Add(datasource, "datasource.schema", func() *cobra.Command { return newDatasourceSchema(deps.DatasourceSchema, deps.Renderer) })
		}
		if deps.DatasourcePuller != nil && deps.DatasourcePublisher != nil && deps.DatasourceDeleter != nil {
			addDatasourceLifecycle(datasource, datasourceLifecycleDependencies{puller: deps.DatasourcePuller, publisher: deps.DatasourcePublisher, deleter: deps.DatasourceDeleter, renderer: deps.Renderer, mutationsEnabled: deps.MutationsEnabled, batchTargets: deps.BatchTargets}, selected...)
		}
		if deps.DatasourceMover != nil {
			selection.Add(datasource, "datasource.move", func() *cobra.Command { return newDatasourceMove(deps) })
		}
		if deps.DatasourceUpdater != nil {
			selection.Add(datasource, "datasource.update", func() *cobra.Command { return newDatasourceUpdate(deps) })
		}
		if deps.DatasourceStructure != nil {
			selection.Add(datasource, "datasource.structure", func() *cobra.Command { return newStructure(deps.DatasourceStructure, deps.Renderer, "datasource") })
		}
		if deps.DatasourceEditor != nil && deps.DatasourceEditBlocker != nil {
			addDatasourceEditCommands(datasource, deps, selection)
		}
		content.AddCommand(datasource)
	}
	if deps.ProjectLister != nil && deps.ProjectInspector != nil && selection.Wants("project") {
		content.AddCommand(newProject(deps, selected...))
	}
	if deps.FlowLister != nil && deps.FlowInspector != nil && deps.FlowPuller != nil && deps.FlowPublisher != nil && deps.FlowMover != nil && deps.FlowDeleter != nil && selection.Wants("flow") {
		content.AddCommand(newFlow(deps, selected...))
	}
	return content
}

func newPull(deps Dependencies) *cobra.Command {
	use := deps.PullUse
	if use == "" {
		use = "pull"
	}
	short := deps.PullShort
	if short == "" {
		short = "Pull workbook artifacts in parallel."
	}
	var input workbookops.PullInput
	var ids []string
	var name, project string
	var includeExtract bool
	command := &cobra.Command{
		Use: use, Short: short, Annotations: map[string]string{"tadx.capability": "workbook.pull"},
		Args: func(command *cobra.Command, args []string) error {
			if err := cobra.NoArgs(command, args); err != nil {
				return clierr.Usage("workbook.pull", err)
			}
			if len(ids) == 0 && name == "" {
				return clierr.Usage("workbook.pull", errors.New("one of --id or --name is required"))
			}
			if len(ids) > 0 {
				if err := contentbatch.Validate(ids); err != nil {
					return clierr.Usage("workbook.pull", err)
				}
			}
			if len(ids) > 1 {
				if err := batchPullArgs("workbook.pull", &ids, &name, &project, func(id, name, project string) { input.LUID, input.Name, input.ProjectPath = id, name, project })(command, args); err != nil {
					return err
				}
			} else {
				input.Name, input.ProjectPath = name, project
				if len(ids) == 1 {
					input.LUID = ids[0]
				}
			}
			if command.Flags().Changed("include-extract") {
				value := includeExtract
				input.IncludeExtract = &value
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			return runContentSelection(command.Context(), "workbook.pull", ids, deps.Renderer, func(ctx context.Context, id string) (workbookops.PullOutput, error) {
				item := input
				if id != "" {
					item.LUID = id
				}
				return deps.Puller.Execute(ctx, item)
			})
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to configured read environment")
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().StringArrayVar(&ids, "id", nil, "authoritative workbook LUID; repeat for up to 100 items, processed in parallel")
	command.Flags().StringVar(&name, "name", "", "exact workbook name")
	command.Flags().StringVar(&project, "project", "", "exact slash-delimited project path")
	command.Flags().BoolVar(&includeExtract, "include-extract", true, "include workbook extracts")
	command.Flags().BoolVar(&input.IncludePDS, "include-pds", false, "acquire direct published datasource dependencies as sibling artifacts without recursion")
	command.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace a dirty local artifact")
	command.Flags().BoolVar(&input.Preview, "preview", false, "resolve acquisition scope and local conflicts without writing artifacts")
	command.Flags().Bool("no-wait", false, "start the local download in the background and return one check-status command without polling")
	command.MarkFlagsMutuallyExclusive("preview", "no-wait")
	return command
}

func newPublish(deps Dependencies) *cobra.Command {
	use := deps.PublishUse
	if use == "" {
		use = "publish"
	}
	short := deps.PublishShort
	if short == "" {
		short = "Publish workbook artifacts in parallel."
	}
	var input workbookops.PublishInput
	var prepared map[string]workbookops.PublishInput
	var artifacts, bindings []string
	var projectID, projectPath string
	var preview bool
	command := &cobra.Command{
		Use: use, Short: short, Annotations: map[string]string{"tadx.capability": "workbook.publish"},
		Args: func(command *cobra.Command, args []string) error {
			if err := cobra.NoArgs(command, args); err != nil {
				return clierr.Usage("workbook.publish", err)
			}
			var err error
			artifacts, err = publishSelections(artifacts, "workbook", input.Name, input.File, input.ArtifactID, input.ArtifactName)
			if err != nil {
				return clierr.Usage("workbook.publish", err)
			}
			input.ArtifactPath = artifacts[0]
			// The command root resolves the write environment independently of
			// artifact provenance. The destination project remains explicit.
			if input.Environment != "" && projectID == "" && projectPath == "" {
				return clierr.Usage("workbook.publish", errors.New("choose a destination with --project-id or --project"))
			}
			input.SetProjectSelector(projectID, projectPath)
			if err := workbookops.ValidatePublishInput(input); err != nil {
				return err
			}
			input.DatasourceBindings, err = datasourceBindings(bindings)
			if err != nil {
				return clierr.Usage("workbook.publish", err)
			}
			prepared, err = prepareWorkbookPublications(command, deps, input, artifacts)
			return err
		},
		RunE: func(command *cobra.Command, _ []string) error {
			reporter := progress.New(command.ErrOrStderr())
			return runPublishSelection(command.Context(), "workbook.publish", "workbook", artifacts, preview, deps.Renderer, reporter, func(ctx context.Context, artifact string) (workbookops.PublishOutput, error) {
				item := input
				item.ArtifactPath = artifact
				if prepared != nil {
					item = prepared[artifact]
				}
				return deps.Publisher.Execute(ctx, item, preview)
			})
		},
	}
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().StringArrayVar(&artifacts, "artifact", nil, managedArtifactFlagHelp("workbook", "Finance--identity")+"; repeat for up to 100 items, processed in parallel")
	command.Flags().StringVar(&input.File, "file", "", "standalone native .twb or .twbx file; no managed artifact required")
	command.Flags().StringVar(&input.ArtifactID, "id", "", "exact source workbook LUID within the resolved workspace")
	command.Flags().StringVar(&input.ArtifactName, "artifact-name", "", "unique exact managed workbook name within the resolved workspace")
	command.Flags().StringVar(&input.Environment, "environment", "", "write environment alias; may be omitted when exactly one environment is configured")
	command.Flags().StringVar(&input.Name, "name", "", "explicit published workbook name; defaults to artifact name")
	command.Flags().StringVar(&projectID, "project-id", "", "authoritative destination project LUID")
	command.Flags().StringVar(&projectPath, "project", "", "exact slash-delimited destination project path")
	command.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace the exact colliding workbook")
	command.Flags().StringArrayVar(&bindings, "datasource-binding", nil, "bind a workbook published data source to a destination LUID as <source>=<luid>; exact content URL takes precedence over unique exact caption; case-sensitive and literal; repeatable")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	command.Flags().Bool("no-wait", false, "start publication in the background and return a check-status command without polling")
	command.MarkFlagsMutuallyExclusive("preview", "no-wait")
	return command
}

// datasourceBindings splits at the last equals sign because captions may
// contain one and LUIDs never do.
func datasourceBindings(values []string) ([]workbookops.DatasourceBinding, error) {
	var bindings []workbookops.DatasourceBinding
	for _, value := range values {
		index := strings.LastIndex(value, "=")
		if index <= 0 || index == len(value)-1 {
			return nil, fmt.Errorf("--datasource-binding %q must use <source name or content URL>=<target LUID>", value)
		}
		bindings = append(bindings, workbookops.DatasourceBinding{Source: value[:index], TargetLUID: value[index+1:]})
	}
	return bindings, nil
}

func managedArtifactFlagHelp(kind, exampleName string) string {
	return "managed " + kind + " directory relative to the logical workspace, using forward slashes; for example, artifacts/" + kind + "/" + exampleName
}

func validateManagedArtifactPath(value, kind string) error {
	if pathspec.IsAbs(value) || strings.Contains(value, `\`) || path.Clean(value) != value {
		return errors.New("--artifact must be a workspace-relative slash-delimited managed " + kind + " path")
	}
	parts := strings.Split(value, "/")
	if len(parts) != 3 || parts[0] != "artifacts" || parts[1] != kind || parts[2] == "" {
		return errors.New("--artifact must identify one managed " + kind + " directory under artifacts/" + kind)
	}
	return nil
}
