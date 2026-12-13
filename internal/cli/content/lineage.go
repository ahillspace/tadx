package content

import (
	"context"
	"errors"

	"github.com/ahillspace/tadx/actions/batchinput"
	inspect "github.com/ahillspace/tadx/actions/lineage"
	lineagepull "github.com/ahillspace/tadx/actions/lineage/pull"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/spf13/cobra"
)

type LineagePuller interface {
	PullLineage(context.Context, lineagepull.Input) (lineagepull.Output, error)
}

type LineageInspector interface {
	InspectLineage(context.Context, inspect.InspectInput) (inspect.Inspection, error)
}

type lineageBatchPreparer interface {
	PrepareLineagePull(context.Context, lineagepull.Input) (lineagepull.Input, batchinput.Target, error)
}

// NewLineage creates the lineage resource for the catalog command tree.
func NewLineage(puller LineagePuller, inspector LineageInspector, renderer Renderer) *cobra.Command {
	command := &cobra.Command{Use: "lineage", Short: "Capture bounded Tableau lineage"}
	if inspector != nil {
		var in inspect.InspectInput
		c := &cobra.Command{Use: "inspect", Short: "Show the upstream, downstream and contained items reported by Tableau.", Annotations: map[string]string{"tadx.capability": "lineage.inspect"}, Args: noContentArgs("lineage.inspect"), RunE: func(c *cobra.Command, _ []string) error {
			if err := in.Validate(); err != nil {
				return err
			}
			out, err := inspector.InspectLineage(c.Context(), in)
			if err != nil {
				return clierr.WithOutput(out, err)
			}
			return renderer.Render(out)
		}}
		c.Flags().StringVar(&in.Environment, "environment", "", "exact environment alias")
		c.Flags().StringVar(&in.Kind, "kind", "", "content type: workbook, datasource, or flow")
		c.Flags().StringVar(&in.LUID, "id", "", "authoritative REST LUID")
		command.AddCommand(c)
	}
	if puller == nil {
		return command
	}
	var input lineagepull.Input
	var luid, name, projectPath string
	var listTypes bool
	pull := &cobra.Command{Use: "pull", Short: "Save related Tableau items and their links.", Annotations: map[string]string{"tadx.capability": "lineage.pull"}, Args: func(command *cobra.Command, args []string) error {
		if err := noContentArgs("lineage.pull")(command, args); err != nil {
			return err
		}
		if listTypes {
			if luid != "" || name != "" || projectPath != "" || input.Kind != "" || len(input.Types)+len(input.ExcludeTypes) > 0 || input.Fields || input.Preview || input.Overwrite || command.Flags().Changed("depth") || command.Flags().Changed("direction") || batchinput.Active(command.Context()) {
				return clierr.Usage("lineage.pull", errors.New("--list-types is a standalone local lookup"))
			}
			return nil
		}
		if (input.Kind != "" || luid == "") && input.Kind != "workbook" && input.Kind != "datasource" && input.Kind != "published_datasource" && input.Kind != "flow" {
			return clierr.Usage("lineage.pull", errors.New("--kind must be workbook, datasource, or flow"))
		}
		if input.Depth == 0 {
			return clierr.Usage("lineage.pull", errors.New("--depth must be between 1 and 3"))
		}
		if luid != "" {
			if name != "" || projectPath != "" {
				return clierr.Usage("lineage.pull", errors.New("use either --id or an exact name selector"))
			}
			input.SetSelector(luid, "", "")
		} else {
			if name == "" || projectPath == "" {
				return clierr.Usage("lineage.pull", errors.New("name selection requires both --name and --project"))
			}
			input.SetSelector("", name, projectPath)
		}
		if batchinput.Active(command.Context()) {
			preparer, ok := puller.(lineageBatchPreparer)
			if !ok {
				return errors.New("authoritative lineage pull batch preparation is not configured")
			}
			prepared, target, err := preparer.PrepareLineagePull(command.Context(), input)
			if err != nil {
				return err
			}
			input = prepared
			batchinput.Record(command.Context(), target)
		}
		return nil
	}, RunE: func(command *cobra.Command, _ []string) error {
		if listTypes {
			return renderer.Render(lineagepull.TypeList())
		}
		result, err := puller.PullLineage(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return renderer.Render(result)
	}}
	pull.Long = "Save a graph of the relationships Tableau reports. An exact ID identifies the starting workbook, published datasource, or flow. For an exact name, supply --kind and --project. Use --full to inspect the saved relationships."
	pull.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	pull.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	pull.Flags().StringArrayVar(&input.Types, "type", nil, "include a type or group; repeat to combine (default all)")
	pull.Flags().StringArrayVar(&input.ExcludeTypes, "exclude-type", nil, "exclude a type or group; repeat as needed")
	pull.Flags().BoolVar(&listTypes, "list-types", false, "list accepted names and group members locally")
	pull.Flags().StringVar(&input.Kind, "kind", "", "starting item kind (required with --name)")
	pull.Flags().StringVar(&luid, "id", "", "authoritative REST LUID")
	pull.Flags().StringVar(&name, "name", "", "exact resource name")
	pull.Flags().StringVar(&projectPath, "project", "", "exact slash-delimited project path")
	pull.Flags().StringVar(&input.Direction, "direction", "both", "lineage direction: upstream, downstream, or both")
	pull.Flags().IntVar(&input.Depth, "depth", 1, "bounded lineage depth from 1 to 3")
	pull.Flags().BoolVar(&input.Fields, "fields", false, "include bounded field lineage for workbooks and datasources")
	pull.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace a dirty metadata-only lineage artifact")
	pull.Flags().BoolVar(&input.Preview, "preview", false, "resolve acquisition scope and local conflicts without writing artifacts")
	command.AddCommand(pull)
	return command
}
