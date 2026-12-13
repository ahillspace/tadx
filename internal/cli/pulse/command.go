// Package pulse contains thin Cobra plumbing for Tableau Pulse lifecycle commands.
package pulse

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/actions/batchinput"
	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	pulsemetric "github.com/ahillspace/tadx/actions/pulse/metric"
	subscriptionlist "github.com/ahillspace/tadx/actions/pulse/subscription/list"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Renderer writes one structured result.
type Renderer interface{ Render(any) error }

// DefinitionLister lists Pulse definitions.
type DefinitionLister interface {
	ListPulseDefinitions(context.Context, pulsedefinition.ListInput) (pulsedefinition.ListOutput, error)
}

// DefinitionInspector inspects one Pulse definition.
type DefinitionInspector interface {
	InspectPulseDefinition(context.Context, pulsedefinition.InspectInput) (pulsedefinition.InspectOutput, error)
}

// DefinitionPuller pulls one Pulse definition artifact.
type DefinitionPuller interface {
	PullPulseDefinition(context.Context, pulsedefinition.PullInput) (pulsedefinition.PullOutput, error)
}

type definitionPullBatchPreparer interface {
	PreparePulseDefinitionPull(context.Context, pulsedefinition.PullInput) (pulsedefinition.PullInput, batchinput.Target, error)
}

type DefinitionPublisher interface {
	PreparePulseDefinitionPublish(context.Context, *pulsedefinition.PublishInput) (pulsedefinition.PublishPlan, error)
	PublishPulseDefinition(context.Context, pulsedefinition.PublishInput, pulsedefinition.PublishPlan) (pulsedefinition.PublishOutput, error)
}

// DefinitionCreator creates one Pulse definition or returns a preview.
type DefinitionCreator interface {
	CreatePulseDefinition(context.Context, pulsedefinition.CreateInput, bool) (pulsedefinition.CreateOutput, error)
}

// DefinitionUpdater changes selected fields on an existing Pulse definition.
type DefinitionUpdater interface {
	UpdatePulseDefinition(context.Context, pulsedefinition.UpdateInput) (pulsedefinition.UpdateOutput, error)
}

// DefinitionDeleter deletes one Pulse definition or returns a preview.
type DefinitionDeleter interface {
	DeletePulseDefinition(context.Context, pulsedefinition.DeleteInput) (pulsedefinition.DeleteOutput, error)
}

// MetricLister lists the metrics for one definition.
type MetricLister interface {
	ListPulseMetrics(context.Context, pulsemetric.ListInput) (pulsemetric.ListOutput, error)
}

// MetricInspector inspects one Pulse metric.
type MetricInspector interface {
	InspectPulseMetric(context.Context, pulsemetric.InspectInput) (pulsemetric.InspectOutput, error)
}

// MetricForker creates one Pulse metric variant or returns a preview.
type MetricForker interface {
	ForkPulseMetric(context.Context, pulsemetric.ForkInput, bool) (pulsemetric.ForkOutput, error)
}

// MetricDeleter deletes one Pulse metric or returns a preview.
type MetricDeleter interface {
	DeletePulseMetric(context.Context, pulsemetric.DeleteInput) (pulsemetric.DeleteOutput, error)
}

// MetricFollowers lists one metric's subscriptions.
type MetricFollowers interface {
	ListPulseMetricFollowers(context.Context, pulsemetric.FollowersInput) (pulsemetric.FollowersOutput, error)
}

// MetricFollower creates one Pulse subscription or returns a preview.
type MetricFollower interface {
	FollowPulseMetric(context.Context, pulsemetric.FollowInput, bool) (pulsemetric.FollowOutput, error)
}

// MetricUnfollower removes one Pulse subscription or returns a preview.
type MetricUnfollower interface {
	UnfollowPulseMetric(context.Context, pulsemetric.UnfollowInput, bool) (pulsemetric.UnfollowOutput, error)
}

// SubscriptionLister lists the authenticated user's Pulse subscriptions.
type SubscriptionLister interface {
	ListPulseSubscriptions(context.Context, subscriptionlist.Input) (subscriptionlist.Output, error)
}

// Dependencies contains Pulse command wiring.
type Dependencies struct {
	BatchTargets        batchinput.Resolver
	DefinitionLister    DefinitionLister
	DefinitionInspector DefinitionInspector
	DefinitionPuller    DefinitionPuller
	DefinitionPublisher DefinitionPublisher
	DefinitionCreator   DefinitionCreator
	DefinitionUpdater   DefinitionUpdater
	DefinitionDeleter   DefinitionDeleter
	MetricLister        MetricLister
	MetricInspector     MetricInspector
	MetricForker        MetricForker
	MetricDeleter       MetricDeleter
	MetricFollowers     MetricFollowers
	MetricFollower      MetricFollower
	MetricUnfollower    MetricUnfollower
	SubscriptionLister  SubscriptionLister
	Renderer            Renderer
}

// New creates the Pulse command tree.
func New(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	command := &cobra.Command{
		Use:   "pulse",
		Short: "Manage Tableau Pulse definitions and metrics",
		Long: "Manage Tableau Pulse definitions, metric variants, and followers.\n\n" +
			"Discover source fields with tadx content datasource schema --id <datasource-luid> --query <term> before creating a definition.\n\n" +
			"TADX reads and changes saved Pulse configuration; it does not retrieve current metric values or generated insights.",
	}
	definition := &cobra.Command{Use: "definition", Short: "Manage Pulse metric definitions"}
	selection.Add(definition, "pulse.definition.list", func() *cobra.Command { return newDefinitionList(deps) })
	selection.Add(definition, "pulse.definition.inspect", func() *cobra.Command { return newDefinitionInspect(deps) })
	selection.Add(definition, "pulse.definition.pull", func() *cobra.Command { return newDefinitionPull(deps) })
	selection.Add(definition, "pulse.definition.publish", func() *cobra.Command { return newDefinitionPublish(deps) })
	selection.Add(definition, "pulse.definition.create", func() *cobra.Command { return newDefinitionCreate(deps) })
	selection.Add(definition, "pulse.definition.update", func() *cobra.Command { return newDefinitionUpdate(deps) })
	selection.Add(definition, "pulse.definition.delete", func() *cobra.Command { return newDefinitionDelete(deps) })
	metric := &cobra.Command{Use: "metric", Short: "Manage Pulse metric variants and followers"}
	selection.Add(metric, "pulse.metric.list", func() *cobra.Command { return newMetricList(deps) })
	selection.Add(metric, "pulse.metric.inspect", func() *cobra.Command { return newMetricInspect(deps) })
	selection.Add(metric, "pulse.metric.fork", func() *cobra.Command { return newMetricFork(deps) })
	selection.Add(metric, "pulse.metric.delete", func() *cobra.Command { return newMetricDelete(deps) })
	selection.Add(metric, "pulse.metric.followers", func() *cobra.Command { return newMetricFollowers(deps) })
	selection.Add(metric, "pulse.metric.follow", func() *cobra.Command { return newMetricFollow(deps) })
	selection.Add(metric, "pulse.metric.unfollow", func() *cobra.Command { return newMetricUnfollow(deps) })
	subscription := &cobra.Command{Use: "subscription", Short: "Inspect your Pulse subscriptions"}
	selection.Add(subscription, "pulse.subscription.list", func() *cobra.Command { return newSubscriptionList(deps) })
	command.AddCommand(definition, metric, subscription)
	return command
}

func newSubscriptionList(deps Dependencies) *cobra.Command {
	var input subscriptionlist.Input
	command := actionCommand("list", "List your Pulse subscriptions and saved metric configurations.", "pulse.subscription.list", func(command *cobra.Command) error {
		if command.Flags().Changed("limit") && (input.Limit < 1 || input.Limit > 10000) {
			return usage("pulse.subscription.list", "--limit must be between 1 and 10000")
		}
		result, err := deps.SubscriptionLister.ListPulseSubscriptions(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	command.Flags().StringVar(&input.Environment, "environment", "", "exact Tableau environment alias; defaults to the configured read environment")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum subscriptions to return from 1 through 10000; defaults to 25")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	_ = command.Flags().MarkHidden("cursor")
	command.Flags().BoolVar(&input.All, "all", false, "return all subscriptions within 100 pages and 10000 records; cannot combine with --limit")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	return command
}

func newDefinitionUpdate(deps Dependencies) *cobra.Command {
	var input pulsedefinition.UpdateInput
	var name, description, measure string
	command := exactIDCommand("update", "Update the name, description, or measure of one existing Pulse definition.", "pulse.definition.update", &input.LUID, func(cmd *cobra.Command) error {
		if input.Environment == "" {
			return usage("pulse.definition.update", "--environment is required")
		}
		if cmd.Flags().Changed("name") {
			input.Name = &name
		}
		if cmd.Flags().Changed("description") {
			input.Description = &description
		}
		if cmd.Flags().Changed("measure-field") {
			input.MeasureField = &measure
		}
		result, err := deps.DefinitionUpdater.UpdatePulseDefinition(cmd.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&name, "name", "", "new nonempty definition name")
	command.Flags().StringVar(&description, "description", "", "new description; an explicitly empty value clears it")
	command.Flags().StringVar(&measure, "measure-field", "", "new measure field ID or unique display name on the saved datasource; retains the aggregation")
	command.Flags().BoolVar(&input.Preview, "preview", false, "read the existing definition and show intended edits")
	command.MarkFlagsOneRequired("name", "description", "measure-field")
	return command
}

func newDefinitionDelete(deps Dependencies) *cobra.Command {
	var input pulsedefinition.DeleteInput
	command := exactIDCommand("delete", "Delete one exact Pulse definition.", "pulse.definition.delete", &input.LUID, func(command *cobra.Command) error {
		if input.Environment == "" {
			return usage("pulse.definition.delete", "--environment is required")
		}
		result, err := deps.DefinitionDeleter.DeletePulseDefinition(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newMetricDelete(deps Dependencies) *cobra.Command {
	var input pulsemetric.DeleteInput
	command := exactIDCommand("delete", "Delete one exact Pulse metric.", "pulse.metric.delete", &input.LUID, func(command *cobra.Command) error {
		result, err := deps.MetricDeleter.DeletePulseMetric(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	command.Args = cobra.MatchAll(command.Args, func(*cobra.Command, []string) error {
		if input.Environment == "" {
			return usage("pulse.metric.delete", "--environment is required")
		}
		return pulsemetric.DeleteValidateInput(input)
	})
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().BoolVar(&input.Preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newDefinitionList(deps Dependencies) *cobra.Command {
	var input pulsedefinition.ListInput
	command := actionCommand("list", "List Pulse definitions.", "pulse.definition.list", func(command *cobra.Command) error {
		result, err := deps.DefinitionLister.ListPulseDefinitions(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	readFlags(command, &input.Environment, &input.Cache)
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum definitions to return from 1 through 10000; defaults to 25")
	command.Flags().StringVar(&input.Name, "name", "", "find exact definition names across provider pages")
	command.Flags().StringVar(&input.DatasourceLUID, "datasource-id", "", "filter exact datasource LUID before the returned limit; scans up to 100 pages")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	_ = command.Flags().MarkHidden("cursor")
	command.Flags().BoolVar(&input.All, "all", false, "return all matching definitions within 100 pages and 10,000 records; cannot combine with --limit")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	return command
}

func newDefinitionInspect(deps Dependencies) *cobra.Command {
	var input pulsedefinition.InspectInput
	command := exactIDCommand("inspect", "Inspect one exact Pulse definition.", "pulse.definition.inspect", &input.LUID, func(command *cobra.Command) error {
		result, err := deps.DefinitionInspector.InspectPulseDefinition(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	readFlags(command, &input.Environment, &input.Cache)
	return command
}

func newDefinitionPull(deps Dependencies) *cobra.Command {
	var input pulsedefinition.PullInput
	command := exactIDCommand("pull", "Pull a portable definition bundle with every saved metric variant.", "pulse.definition.pull", &input.LUID, func(command *cobra.Command) error {
		result, err := deps.DefinitionPuller.PullPulseDefinition(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	validate := command.Args
	command.Args = func(command *cobra.Command, args []string) error {
		if err := validate(command, args); err != nil {
			return err
		}
		if batchinput.Active(command.Context()) {
			preparer, ok := deps.DefinitionPuller.(definitionPullBatchPreparer)
			if !ok {
				return errors.New("authoritative Pulse definition pull batch preparation is not configured")
			}
			prepared, target, err := preparer.PreparePulseDefinitionPull(command.Context(), input)
			if err != nil {
				return err
			}
			input = prepared
			batchinput.Record(command.Context(), target)
		}
		return nil
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace name; uses deterministic defaults when omitted")
	command.Flags().BoolVar(&input.Overwrite, "overwrite", false, "replace a dirty local artifact")
	command.Flags().BoolVar(&input.Preview, "preview", false, "resolve acquisition scope and local conflicts without writing artifacts")
	return command
}

func newDefinitionPublish(deps Dependencies) *cobra.Command {
	var input pulsedefinition.PublishInput
	var plan *pulsedefinition.PublishPlan
	prepare := func(ctx context.Context) error {
		if deps.DefinitionPublisher == nil {
			return errors.New("Pulse bundle publisher is not configured")
		}
		prepared, err := deps.DefinitionPublisher.PreparePulseDefinitionPublish(ctx, &input)
		plan = &prepared
		return err
	}
	command := actionCommand("publish", "Recreate a portable Pulse bundle as new definitions and metrics.", "pulse.definition.publish", func(command *cobra.Command) error {
		if plan == nil {
			if err := prepare(command.Context()); err != nil {
				return err
			}
		}
		result, err := deps.DefinitionPublisher.PublishPulseDefinition(command.Context(), input, *plan)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	command.Args = cobra.MatchAll(command.Args, func(command *cobra.Command, _ []string) error {
		ctx := command.Context()
		if err := pulsedefinition.PublishValidateInput(&input); err != nil || !batchinput.Active(ctx) {
			return err
		}
		batchinput.AfterValidation(ctx, func() error {
			if err := prepare(ctx); err != nil {
				return err
			}
			key, err := plan.SpecificationKey()
			if err != nil {
				return fmt.Errorf("compare mapped Pulse definition specifications: %w", err)
			}
			batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-definition-specification", ResourceID: key})
			batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-definition", Collection: plan.DestinationDatasourceLUID, ResourceID: plan.SourceDefinitionLUID})
			batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-definition", Collection: plan.DestinationDatasourceLUID, Name: plan.Name})
			return nil
		})
		return nil
	})
	command.Flags().StringVar(&input.Environment, "environment", "", "destination environment alias")
	command.Flags().StringVar(&input.Workspace, "workspace", "", "logical workspace containing the bundle")
	command.Flags().StringVar(&input.Artifact, "artifact", "", "workspace-relative managed Pulse bundle directory")
	command.Flags().StringVar(&input.ArtifactID, "id", "", "exact source definition LUID of the managed bundle; exclusive with --artifact-name and --artifact")
	command.Flags().StringVar(&input.ArtifactName, "artifact-name", "", "exact managed Pulse bundle name; ambiguity fails; exclusive with --id and --artifact")
	command.Flags().StringArrayVar(&input.DatasourceMap, "datasource-map", nil, "explicit source=destination datasource LUID mapping; repeat for each source, including same-site publishing")
	command.Flags().BoolVar(&input.Preview, "preview", false, "validate and preview every recreated object without remote writes")
	return command
}

// A different name alone cannot distinguish Pulse specifications. Reject
// repetition while parsing, before a batch file can override the flag.
type definitionNameFlag struct {
	pflag.Value
	seen bool
}

func (f *definitionNameFlag) Set(value string) error {
	if f.seen {
		return errors.New("specify --name once or use --batch-file with distinct definition specifications")
	}
	f.seen = true
	return f.Value.Set(value)
}

func newDefinitionCreate(deps Dependencies) *cobra.Command {
	var input pulsedefinition.CreateInput
	var includeFilters, excludeFilters []string
	var preview bool
	command := &cobra.Command{
		Use:         "create",
		Short:       "Create one Pulse definition.",
		Annotations: capability("pulse.definition.create"),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("pulse.definition.create", command, args); err != nil {
				return err
			}
			if input.Environment == "" || input.Intent.Name == "" || input.Intent.DatasourceLUID == "" || input.Intent.MeasureField == "" || input.Intent.TimeDimension == "" {
				return usage("pulse.definition.create", "--environment, --name, --datasource-id, --measure-field, and --date-field are required")
			}
			filters, err := parseFilters(includeFilters, excludeFilters)
			if err != nil {
				return clierr.Usage("pulse.definition.create", err)
			}
			input.Intent.FixedFilters = filters
			if err := pulsedefinition.CreateValidateInput(&input); err != nil {
				return err
			}
			if batchinput.Active(command.Context()) {
				name, spec := input.CollisionIdentity()
				encoded, err := json.Marshal(spec)
				if err != nil {
					return fmt.Errorf("encode Pulse definition specification: %w", err)
				}
				batchinput.Record(command.Context(), batchinput.Target{ResourceKind: "pulse-definition", Collection: spec.Datasource.ID, Name: name})
				batchinput.Record(command.Context(), batchinput.Target{ResourceKind: "pulse-definition", ResourceID: string(encoded)})
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.DefinitionCreator.CreatePulseDefinition(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.Intent.Name, "name", "", "definition name")
	name := command.Flags().Lookup("name")
	name.Value = &definitionNameFlag{Value: name.Value}
	command.Flags().StringVar(&input.Intent.Description, "description", "", "definition description")
	command.Flags().StringVar(&input.Intent.DatasourceLUID, "datasource-id", "", "authoritative published datasource LUID")
	command.Flags().StringVar(&input.Intent.MeasureField, "measure-field", "", "exact Tableau measure field ID or unique display name; resolved to the raw ID")
	command.Flags().StringVar(&input.Intent.Aggregation, "aggregation", "", "aggregation: SUM, AVERAGE, MIN, MAX, COUNT, COUNT_DISTINCT, or USER; defaults to SUM")
	command.Flags().StringVar(&input.Intent.TimeDimension, "date-field", "", "exact Tableau date field ID or unique display name; resolved to the raw ID")
	command.Flags().StringArrayVar(&input.Intent.AllowedDimensions, "dimension", nil, "exact Tableau dimension field ID or unique display name; repeat for each allowed dimension")
	command.Flags().StringArrayVar(&includeFilters, "filter", nil, "fixed included value as <dimension field ID or unique display name>=<value> (repeatable)")
	command.Flags().StringArrayVar(&excludeFilters, "exclude-filter", nil, "fixed excluded value as <dimension field ID or unique display name>=<value> (repeatable)")
	command.Flags().StringVar(&input.Intent.MinimumGranularity, "minimum-granularity", "", "minimum date granularity: DAY, WEEK, MONTH, QUARTER, or YEAR; defaults to DAY")
	command.Flags().StringVar(&input.Intent.NumberFormat, "number-format", "", "number format: NUMBER, CURRENCY, or PERCENT; defaults to NUMBER")
	command.Flags().StringVar(&input.Intent.CurrencyCode, "currency", "", "three-letter currency code when --number-format is CURRENCY; defaults to USD")
	command.Flags().StringVar(&input.Intent.Sentiment, "sentiment", "", "sentiment: UP, DOWN, or NONE; defaults to NONE")
	command.Flags().StringVar(&input.Intent.Temporality, "temporality", "", "temporality: OVER_TIME or LATEST; defaults to OVER_TIME")
	command.Flags().BoolVar(&input.Intent.RunningTotal, "running-total", false, "create a running total; requires SUM and OVER_TIME")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newMetricList(deps Dependencies) *cobra.Command {
	var input pulsemetric.ListInput
	command := &cobra.Command{
		Use:         "list",
		Short:       "List one definition's Pulse metrics.",
		Annotations: capability("pulse.metric.list"),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("pulse.metric.list", command, args); err != nil {
				return err
			}
			if input.DefinitionLUID == "" {
				return usage("pulse.metric.list", "--definition-id is required")
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.MetricLister.ListPulseMetrics(command.Context(), input)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	readFlags(command, &input.Environment, &input.Cache)
	command.Flags().StringVar(&input.DefinitionLUID, "definition-id", "", "authoritative Pulse definition LUID")
	command.Flags().IntVar(&input.Limit, "limit", 0, "maximum metrics to return from 1 through 10000; defaults to 25")
	command.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	_ = command.Flags().MarkHidden("cursor")
	command.Flags().BoolVar(&input.All, "all", false, "return all metrics within 100 pages and 10,000 records; cannot combine with --limit")
	command.MarkFlagsMutuallyExclusive("all", "limit")
	command.MarkFlagsMutuallyExclusive("all", "cursor")
	return command
}

func newMetricInspect(deps Dependencies) *cobra.Command {
	var input pulsemetric.InspectInput
	command := exactIDCommand("inspect", "Inspect one exact Pulse metric.", "pulse.metric.inspect", &input.LUID, func(command *cobra.Command) error {
		result, err := deps.MetricInspector.InspectPulseMetric(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	readFlags(command, &input.Environment, &input.Cache)
	return command
}

func newMetricFork(deps Dependencies) *cobra.Command {
	var input pulsemetric.ForkInput
	var includeFilters, excludeFilters []string
	var preview bool
	command := &cobra.Command{
		Use:   "fork",
		Short: "Create one Pulse metric variant.",
		Long: "Create one Pulse metric variant from an existing metric.\n\n" +
			"Repeat --filter '<field>=<value>' to add values or fields. Use --exclude-filter for excluded values.",
		Annotations: capability("pulse.metric.fork"),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("pulse.metric.fork", command, args); err != nil {
				return err
			}
			if input.Environment == "" || input.MetricLUID == "" {
				return usage("pulse.metric.fork", "--environment and --id are required")
			}
			filters, err := parseFilters(includeFilters, excludeFilters)
			if err != nil {
				return clierr.Usage("pulse.metric.fork", err)
			}
			input.Filters = filters
			input.CustomDaysSet = command.Flags().Changed("days")
			if input.Timeframe == "" && len(input.Filters) == 0 {
				return usage("pulse.metric.fork", "at least one of --period, --filter, or --exclude-filter is required")
			}
			return pulsemetric.ForkValidateInput(&input)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.MetricForker.ForkPulseMetric(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.MetricLUID, "id", "", "authoritative source metric LUID")
	command.Flags().StringVar(&input.Timeframe, "period", "", "timeframe such as LAST_30_DAYS, MONTH_TO_DATE, or CUSTOM_N_DAYS")
	command.Flags().IntVar(&input.CustomDays, "days", 0, "custom trailing day count: 7, 14, 30, 60, or 90")
	command.Flags().StringArrayVar(&includeFilters, "filter", nil, "included dimensional value as <field ID or unique display name>=<value>; repeat for more values or fields")
	command.Flags().StringArrayVar(&excludeFilters, "exclude-filter", nil, "excluded dimensional value as <field ID or unique display name>=<value>; repeat for more values or fields")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newMetricFollowers(deps Dependencies) *cobra.Command {
	var input pulsemetric.FollowersInput
	command := exactIDCommand("followers", "List one Pulse metric's followers.", "pulse.metric.followers", &input.MetricLUID, func(command *cobra.Command) error {
		result, err := deps.MetricFollowers.ListPulseMetricFollowers(command.Context(), input)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return deps.Renderer.Render(result)
	})
	readFlags(command, &input.Environment, &input.Cache)
	return command
}

func newMetricFollow(deps Dependencies) *cobra.Command {
	var input pulsemetric.FollowInput
	var preview bool
	command := &cobra.Command{
		Use:         "follow",
		Short:       "Add one Pulse metric follower.",
		Annotations: capability("pulse.metric.follow"),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("pulse.metric.follow", command, args); err != nil {
				return err
			}
			if input.Environment == "" || input.MetricLUID == "" || (input.UserLUID == "") == (input.GroupLUID == "") {
				return usage("pulse.metric.follow", "--environment, --id, and exactly one of --user-id or --group-id are required")
			}
			return pulsemetric.FollowValidateInput(input)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.MetricFollower.FollowPulseMetric(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.MetricLUID, "id", "", "authoritative metric LUID")
	command.Flags().StringVar(&input.UserLUID, "user-id", "", "authoritative follower user LUID")
	command.Flags().StringVar(&input.GroupLUID, "group-id", "", "authoritative follower group LUID")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func newMetricUnfollow(deps Dependencies) *cobra.Command {
	var input pulsemetric.UnfollowInput
	var prepared *pulsemetric.UnfollowOutput
	var preview bool
	command := &cobra.Command{
		Use:   "unfollow",
		Short: "Remove one Pulse metric follower.",
		Long: "Remove one Pulse metric follower.\n\n" +
			"Use --subscription-id to remove one known subscription.\n" +
			"Otherwise, use --id with exactly one of --user-id or --group-id to resolve one subscription.",
		Annotations: capability("pulse.metric.unfollow"),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs("pulse.metric.unfollow", command, args); err != nil {
				return err
			}
			if input.Environment == "" {
				return usage("pulse.metric.unfollow", "--environment is required")
			}
			direct := input.SubscriptionLUID != "" && input.MetricLUID == "" && input.UserLUID == "" && input.GroupLUID == ""
			relation := input.SubscriptionLUID == "" && input.MetricLUID != "" && (input.UserLUID != "") != (input.GroupLUID != "")
			if !direct && !relation {
				return usage("pulse.metric.unfollow", "use either --subscription-id or --id with exactly one of --user-id or --group-id")
			}
			if err := pulsemetric.UnfollowValidateInput(input); err != nil {
				return err
			}
			ctx := command.Context()
			batchinput.AfterValidation(ctx, func() error {
				if direct {
					batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-subscription", ResourceID: strings.TrimSpace(input.SubscriptionLUID)})
					return nil
				}
				if err := batchinput.Authorize(ctx, deps.BatchTargets, input.Environment); err != nil {
					return err
				}
				out, err := deps.MetricUnfollower.UnfollowPulseMetric(ctx, input, true)
				if err != nil {
					return err
				}
				if preview {
					prepared = &out
				} else {
					input.ExpectedSubscriptionLUID = out.Plan.SubscriptionLUID
				}
				batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-subscription", ResourceID: out.Plan.SubscriptionLUID})
				batchinput.Record(ctx, batchinput.Target{ResourceKind: "pulse-metric", ResourceID: out.Plan.MetricLUID, PrincipalType: out.Plan.FollowerType, PrincipalID: out.Plan.FollowerLUID})
				return nil
			})
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			if prepared != nil {
				return deps.Renderer.Render(*prepared)
			}
			result, err := deps.MetricUnfollower.UnfollowPulseMetric(command.Context(), input, preview)
			if err != nil {
				return clierr.WithOutput(result, err)
			}
			return deps.Renderer.Render(result)
		},
	}
	command.Flags().StringVar(&input.Environment, "environment", "", "explicit write environment alias")
	command.Flags().StringVar(&input.SubscriptionLUID, "subscription-id", "", "authoritative subscription LUID; cannot be combined with other selectors")
	command.Flags().StringVar(&input.MetricLUID, "id", "", "authoritative metric LUID; requires exactly one follower selector")
	command.Flags().StringVar(&input.UserLUID, "user-id", "", "authoritative user follower LUID; requires --id")
	command.Flags().StringVar(&input.GroupLUID, "group-id", "", "authoritative group follower LUID; requires --id")
	command.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return command
}

func actionCommand(use, short, operation string, run func(*cobra.Command) error) *cobra.Command {
	return &cobra.Command{
		Use:         use,
		Short:       short,
		Annotations: capability(operation),
		Args: func(command *cobra.Command, args []string) error {
			return noArgs(operation, command, args)
		},
		RunE: func(command *cobra.Command, _ []string) error { return run(command) },
	}
}

func exactIDCommand(use, short, operation string, target *string, run func(*cobra.Command) error) *cobra.Command {
	command := &cobra.Command{
		Use:         use,
		Short:       short,
		Annotations: capability(operation),
		Args: func(command *cobra.Command, args []string) error {
			if err := noArgs(operation, command, args); err != nil {
				return err
			}
			if strings.TrimSpace(*target) == "" {
				return usage(operation, "--id is required")
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error { return run(command) },
	}
	command.Flags().StringVar(target, "id", "", "authoritative Pulse resource LUID")
	return command
}

func readFlags(command *cobra.Command, environment *string, cache *bool) {
	command.Flags().StringVar(environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	command.Flags().BoolVar(cache, "cache", false, "read indexed local cache data without contacting Tableau")
}

func capability(operation string) map[string]string {
	return map[string]string{"tadx.capability": operation}
}

func noArgs(operation string, command *cobra.Command, args []string) error {
	if err := cobra.NoArgs(command, args); err != nil {
		return clierr.Usage(operation, err)
	}
	return nil
}

func usage(operation, message string) error {
	return clierr.Usage(operation, errors.New(message))
}

type filterKey struct {
	field   string
	exclude bool
}

func parseFilters(included, excluded []string) ([]pulsedefinition.CreateFilterSelection, error) {
	grouped := make(map[filterKey][]string, len(included)+len(excluded))
	modes := make(map[string]bool, len(included)+len(excluded))
	for _, group := range []struct {
		values  []string
		exclude bool
	}{{included, false}, {excluded, true}} {
		for _, raw := range group.values {
			field, value, ok := strings.Cut(raw, "=")
			field = strings.TrimSpace(field)
			if !ok || field == "" || value == "" {
				return nil, fmt.Errorf("filter %q must use <field>=<value>", raw)
			}
			if mode, exists := modes[field]; exists && mode != group.exclude {
				return nil, fmt.Errorf("field %q cannot have both included and excluded values", field)
			}
			modes[field] = group.exclude
			key := filterKey{field: field, exclude: group.exclude}
			grouped[key] = append(grouped[key], value)
		}
	}
	filters := make([]pulsedefinition.CreateFilterSelection, 0, len(grouped))
	for key, values := range grouped {
		slices.Sort(values)
		filters = append(filters, pulsedefinition.CreateFilterSelection{Field: key.field, Values: values, Exclude: key.exclude})
	}
	slices.SortFunc(filters, func(left, right pulsedefinition.CreateFilterSelection) int {
		return cmp.Compare(left.Field, right.Field)
	})
	return filters, nil
}
