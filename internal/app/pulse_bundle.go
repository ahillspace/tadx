package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/ahillspace/tadx/actions/batchinput"
	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/tableau/fieldcatalog"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
)

func (c *pulseCommands) PreparePulseDefinitionPublish(ctx context.Context, input *pulsedefinition.PublishInput) (pulsedefinition.PublishPlan, error) {
	if err := batchinput.Authorize(ctx, batchTargetResolver{runtime: c.runtime}, input.Environment); err != nil {
		return pulsedefinition.PublishPlan{}, err
	}
	workspace, err := (&workspaceRuntime{runtime: c.runtime}).resolveForEnvironment(ctx, input.Workspace, input.Environment)
	if err != nil {
		return pulsedefinition.PublishPlan{}, capabilitySetupError("pulse.definition.publish.workspace", "pulse.definition.publish", input.Environment, "", "Pulse bundle workspace resolution failed.", "Select an exact logical workspace.", err)
	}
	managed, err := artifact.Resolve(ctx, workspace.Root, artifact.Selector{Kind: "pulse-definition", Path: input.Artifact, LUID: input.ArtifactID, Name: input.ArtifactName})
	if err != nil {
		if _, ambiguous := errors.AsType[*artifact.AmbiguousSelectorError](err); ambiguous {
			return pulsedefinition.PublishPlan{}, mapArtifactResolutionError("pulse.definition.publish", workspace.Name, input.ArtifactID, err)
		}
		return pulsedefinition.PublishPlan{}, capabilitySetupError("pulse.definition.publish.artifact", "pulse.definition.publish", input.Environment, "", "Pulse bundle artifact resolution failed.", "Select an exact workspace-relative Pulse artifact.", err)
	}
	bundle, err := artifact.ReadPulseBundle(ctx, filepath.Join(workspace.Root, filepath.FromSlash(managed.Path)))
	if err != nil {
		return pulsedefinition.PublishPlan{}, capabilitySetupError("pulse.definition.publish.bundle", "pulse.definition.publish", input.Environment, "", "Portable Pulse bundle validation failed.", "Pull a complete Pulse bundle before publishing.", err)
	}
	input.Artifact = managed.Path
	input.ArtifactID, input.ArtifactName = "", ""
	input.WorkspaceName = workspace.Name
	loaded := pulsedefinition.PublishBundle{DefinitionLUID: bundle.DefinitionLUID, DatasourceLUID: bundle.DatasourceReferences[0], Configuration: bundle.Definition, Metrics: make([]pulsedefinition.PublishMetric, len(bundle.Metrics))}
	for i, metric := range bundle.Metrics {
		loaded.Metrics[i] = pulsedefinition.PublishMetric{LUID: metric.LUID, IsDefault: metric.IsDefault, Specification: metric.Specification}
	}
	return pulsedefinition.PublishPrepareBundle(*input, loaded)
}

func (c *pulseCommands) PublishPulseDefinition(ctx context.Context, input pulsedefinition.PublishInput, plan pulsedefinition.PublishPlan) (pulsedefinition.PublishOutput, error) {
	connection, err := c.connect(ctx, input.Environment, true)
	if err != nil {
		return pulsedefinition.PublishOutput{}, remoteSetupError("pulse.definition.publish", input.Environment, input.Site, connection.environment, err)
	}
	input.Environment, input.Site, input.SiteLUID = connection.environment.Alias, connection.environment.SiteContentURL, connection.siteLUID
	adapter := pulseBundleAdapter{connection: connection}
	return pulsedefinition.Publish(ctx, adapter, adapter, input, plan)
}

type pulseBundleAdapter struct{ connection pulseConnection }

// Decode only known destination field references. The raw contract has already
// checked required fields and saved shapes, including partially inherited goals.
type pulseBundleFilter struct {
	Field string `json:"field"`
}

type pulseBundleBasic struct {
	Measure       tableaupulse.Measure       `json:"measure"`
	TimeDimension tableaupulse.TimeDimension `json:"time_dimension"`
	Filters       []pulseBundleFilter        `json:"filters"`
}

type pulseBundleCompareConfig struct {
	Overrides []struct {
		ComparisonTime tableaupulse.TimeDimension `json:"comparison_time"`
		ReferenceTime  tableaupulse.TimeDimension `json:"reference_time"`
	} `json:"comparison_period_override"`
}

type pulseBundleComparison struct {
	Config pulseBundleCompareConfig `json:"compare_config"`
	Nested *pulseBundleComparison   `json:"nestedComparison"`
}

func (a pulseBundleAdapter) ValidateDefinition(ctx context.Context, data json.RawMessage, metrics []pulsedefinition.PublishMetric) error {
	type rowID struct {
		Column string `json:"identifier_col"`
	}
	type rowName struct {
		Column string `json:"name_col"`
	}
	var request struct {
		Specification struct {
			Datasource tableaupulse.Datasource `json:"datasource"`
			Basic      pulseBundleBasic        `json:"basic_specification"`
		} `json:"specification"`
		ExtensionOptions struct {
			AllowedDimensions    []string `json:"allowed_dimensions"`
			AllowedGranularities []string `json:"allowed_granularities"`
			Calendar             struct {
				Day           string `json:"day_of_year_field"`
				MonthName     string `json:"month_name_field"`
				Month         string `json:"month_of_year_field"`
				Quarter       string `json:"quarter_field"`
				ReferenceDate string `json:"reference_date_field"`
				Week          string `json:"week_of_year_field"`
				Year          string `json:"year_field"`
			} `json:"custom_calendar"`
		} `json:"extension_options"`
		Representation struct {
			ID         rowID   `json:"row_level_id_field"`
			NestedID   rowID   `json:"nestedRowLevelIDField"`
			Name       rowName `json:"row_level_name_field"`
			NestedName rowName `json:"nestedRowLevelNameField"`
		} `json:"representation_options"`
		Goals []struct {
			Basic     pulseBundleBasic `json:"basic_specification"`
			Threshold pulseBundleBasic `json:"threshold_basic_specification"`
		} `json:"datasource_goals"`
		Comparisons struct {
			Items  []pulseBundleComparison `json:"comparisons"`
			Nested *pulseBundleComparison  `json:"nestedComparison"`
		} `json:"comparisons"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return err
	}
	schema, err := a.connection.schema.ReadDatasourceSchema(ctx, request.Specification.Datasource.ID)
	if err != nil {
		return err
	}
	fields := indexPulseBundleFields(schema.Fields)
	if err := fields.basic(request.Specification.Basic); err != nil {
		return err
	}
	options := request.ExtensionOptions
	for _, id := range options.AllowedDimensions {
		if err := fields.check(id, "dimension"); err != nil {
			return fmt.Errorf("allowed dimension %q: %w", id, err)
		}
	}
	c := options.Calendar
	for _, id := range []string{c.Day, c.MonthName, c.Month, c.Quarter, c.ReferenceDate, c.Week, c.Year} {
		if id != "" {
			if err := fields.check(id, "dimension", "measure", "date"); err != nil {
				return fmt.Errorf("custom calendar: %w", err)
			}
		}
	}
	row := request.Representation
	for _, id := range []string{row.ID.Column, row.NestedID.Column, row.Name.Column, row.NestedName.Column} {
		if id != "" {
			if err := fields.check(id, "dimension", "measure", "date"); err != nil {
				return fmt.Errorf("row-level representation: %w", err)
			}
		}
	}
	for i, goal := range request.Goals {
		if err := fields.basic(goal.Basic); err != nil {
			return fmt.Errorf("datasource goal %d: %w", i, err)
		}
		if err := fields.basic(goal.Threshold); err != nil {
			return fmt.Errorf("datasource goal %d threshold: %w", i, err)
		}
	}
	for i := range request.Comparisons.Items {
		if err := fields.comparison(&request.Comparisons.Items[i]); err != nil {
			return fmt.Errorf("comparison %d: %w", i, err)
		}
	}
	if err := fields.comparison(request.Comparisons.Nested); err != nil {
		return fmt.Errorf("nested comparison: %w", err)
	}
	for _, metric := range metrics {
		var specification struct {
			Period struct {
				Granularity string `json:"granularity"`
			} `json:"measurement_period"`
			Filters    []pulseBundleFilter      `json:"filters"`
			Comparison pulseBundleCompareConfig `json:"comparison"`
		}
		if err := json.Unmarshal(metric.Specification, &specification); err != nil {
			return fmt.Errorf("metric %q: %w", metric.LUID, err)
		}
		if err := fields.overrides(specification.Comparison); err != nil {
			return fmt.Errorf("metric %q comparison: %w", metric.LUID, err)
		}
		if !slices.Contains(options.AllowedGranularities, specification.Period.Granularity) {
			return fmt.Errorf("metric %q granularity %q is not allowed by its saved definition", metric.LUID, specification.Period.Granularity)
		}
		for _, filter := range specification.Filters {
			// Every allowed dimension was checked against the destination above.
			if !slices.Contains(options.AllowedDimensions, filter.Field) {
				return fmt.Errorf("metric %q filter %q is not an adjustable dimension", metric.LUID, filter.Field)
			}
		}
	}
	return nil
}

type pulseBundleFields map[string]struct {
	field *fieldcatalog.Field
	count int
}

func indexPulseBundleFields(schema []fieldcatalog.Field) pulseBundleFields {
	fields := make(pulseBundleFields, len(schema))
	for i := range schema {
		id := schema[i].ID
		match := fields[id]
		match.field = &schema[i]
		match.count++
		fields[id] = match
	}
	return fields
}

func (fields pulseBundleFields) exact(id string) (fieldcatalog.Field, error) {
	match := fields[id]
	if match.count != 1 {
		return fieldcatalog.Field{}, fmt.Errorf("exact field ID %q matched %d fields", id, match.count)
	}
	return *match.field, nil
}

func (fields pulseBundleFields) check(id string, roles ...string) error {
	field, err := fields.exact(id)
	if err != nil {
		return err
	}
	return validatePulseField(field, roles...)
}

func (fields pulseBundleFields) basic(spec pulseBundleBasic) error {
	if id := spec.Measure.Field; id != "" {
		measure, err := fields.exact(id)
		if err != nil {
			return fmt.Errorf("measure field: %w", err)
		}
		if spec.Measure.Aggregation == "" {
			// A goal can inherit its aggregation.
			err = validatePulseField(measure, "measure", "dimension")
		} else {
			err = validatePulseMeasure(measure, spec.Measure.Aggregation)
		}
		if err != nil {
			return fmt.Errorf("measure field: %w", err)
		}
	}
	if id := spec.TimeDimension.Field; id != "" {
		if err := fields.check(id, "date"); err != nil {
			return fmt.Errorf("time dimension: %w", err)
		}
	}
	for _, filter := range spec.Filters {
		if err := fields.check(filter.Field, "dimension", "date"); err != nil {
			return fmt.Errorf("fixed filters: %w", err)
		}
	}
	return nil
}

func (fields pulseBundleFields) comparison(item *pulseBundleComparison) error {
	for ; item != nil; item = item.Nested {
		if err := fields.overrides(item.Config); err != nil {
			return err
		}
	}
	return nil
}

func (fields pulseBundleFields) overrides(config pulseBundleCompareConfig) error {
	for _, override := range config.Overrides {
		for _, id := range []string{override.ComparisonTime.Field, override.ReferenceTime.Field} {
			if id != "" {
				if err := fields.check(id, "date"); err != nil {
					return fmt.Errorf("comparison period override: %w", err)
				}
			}
		}
	}
	return nil
}

func (a pulseBundleAdapter) CreateDefinition(ctx context.Context, data json.RawMessage) (pulsedefinition.PublishDefinitionResult, error) {
	result, err := a.connection.client.CreateDefinitionDocument(ctx, data)
	requestID := result.TableauRequestID
	if err != nil && result.PollRequestID != "" {
		requestID = result.PollRequestID
	}
	return pulsedefinition.PublishDefinitionResult{LUID: result.DefinitionLUID, DefaultMetricLUID: result.DefaultMetricLUID, RequestID: requestID}, err
}

func pulseBundleSpecification(data json.RawMessage) (map[string]any, error) {
	var result map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	err := decoder.Decode(&result)
	return result, err
}

func (a pulseBundleAdapter) CreateMetric(ctx context.Context, definition string, data json.RawMessage) (pulsedefinition.PublishMetricResult, error) {
	specification, err := pulseBundleSpecification(data)
	if err != nil {
		return pulsedefinition.PublishMetricResult{}, err
	}
	result, err := a.connection.client.GetOrCreateMetric(ctx, tableaupulse.GetOrCreateRequest{DefinitionLUID: definition, Specification: specification})
	return pulsedefinition.PublishMetricResult{LUID: result.MetricLUID, RequestID: result.TableauRequestID}, err
}

func (a pulseBundleAdapter) VerifyMetric(ctx context.Context, metric, definition, datasource, site string, data json.RawMessage) error {
	specification, err := pulseBundleSpecification(data)
	if err != nil {
		return err
	}
	result, err := a.connection.client.ReconcileBundleMetric(ctx, tableaupulse.ExpectedMetric{MetricLUID: metric, DefinitionLUID: definition, DatasourceLUID: datasource, SiteLUID: site, Specification: specification})
	if err != nil {
		return err
	}
	if !result.SpecificationVerified || !result.OwnershipVerified {
		return fmt.Errorf("metric readback is not verified: %s", result.Status)
	}
	return nil
}

func (a pulseBundleAdapter) VerifyDefinition(ctx context.Context, definition, datasource, site string, data json.RawMessage) error {
	return a.connection.client.VerifyBundleDefinition(ctx, definition, datasource, site, data)
}
