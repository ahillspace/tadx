package definition

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

const updateOperation = "pulse.definition.update"

type UpdateInput struct {
	Environment, Site, LUID         string
	Name, Description, MeasureField *string
	Preview                         bool
}

type UpdateChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type UpdateOutput struct {
	Status         string         `json:"status"`
	Environment    string         `json:"environment"`
	Site           string         `json:"site"`
	DefinitionID   string         `json:"definition_luid"`
	DefinitionName string         `json:"definition_name"`
	DatasourceID   string         `json:"datasource_luid"`
	AppliesTo      string         `json:"applies_to,omitempty"`
	Changes        []UpdateChange `json:"changes"`
	Help           []string       `json:"help,omitempty"`
	RequestID      string         `json:"tableau_request_id,omitempty"`
}

func (o UpdateOutput) CompactOutput() any {
	o.RequestID = ""
	return o
}
func (o UpdateOutput) FullOutput() any { return o }

type UpdateWriter interface {
	PatchDefinition(context.Context, value.PulseDefinitionPatch) (string, error)
}

func UpdateValidateInput(input UpdateInput) error {
	hasChange := input.Name != nil || input.Description != nil || input.MeasureField != nil
	emptyName := input.Name != nil && strings.TrimSpace(*input.Name) == ""
	emptyMeasure := input.MeasureField != nil && strings.TrimSpace(*input.MeasureField) == ""
	if strings.TrimSpace(input.LUID) == "" || !hasChange || emptyName || emptyMeasure {
		return &errs.Error{
			ID: updateOperation + ".usage", Kind: errs.KindUsage, Operation: updateOperation, Resource: input.LUID,
			Summary: "An exact definition ID and at least one change are required. Name and measure must be nonempty.",
			Phase:   errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false),
			CorrectiveAction: "Supply --id with --name, --description or --measure-field.",
		}
	}
	return nil
}

// Update edits business settings on an existing identity. Server support for
// conditional PATCH is undocumented, so recheck immediately before submission
// and report any discrepancy in the subsequent independent read.
func Update(ctx context.Context, reader InspectReader, fields CreateFieldValidator, writer UpdateWriter, input UpdateInput) (UpdateOutput, error) {
	if err := UpdateValidateInput(input); err != nil {
		return UpdateOutput{}, err
	}
	inspect := commandhint.Environment(input.Environment, "pulse", "definition", "inspect", "--id", input.LUID, "--full")
	fail := func(suffix, summary string, cause error) *errs.Error {
		return &errs.Error{
			ID: updateOperation + "." + suffix, Kind: errs.KindOperation, Operation: updateOperation, Resource: input.LUID,
			Environment: input.Environment, Site: input.Site, Summary: summary, Cause: cause,
			Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, Retryable: errs.Bool(false),
			CorrectiveAction: "Inspect the saved definition with " + inspect + " before deciding on another update.",
			TableauRequestID: errs.TableauRequestID(cause),
		}
	}
	initial, err := reader.GetDefinition(ctx, input.LUID)
	if err != nil {
		return UpdateOutput{}, fail("read", "Unable to read the requested definition.", err)
	}
	if initial.LUID != input.LUID || initial.Name == "" || initial.DatasourceLUID == "" || initial.Configuration == nil {
		return UpdateOutput{}, fail("identity", "Tableau returned an incomplete or different definition.", nil)
	}
	out := UpdateOutput{
		Status: "preview", Environment: input.Environment, Site: input.Site,
		DefinitionID: initial.LUID, DefinitionName: initial.Name, DatasourceID: initial.DatasourceLUID,
		Changes: []UpdateChange{}, Help: []string{inspect}, RequestID: initial.RequestID,
	}
	patch := value.PulseDefinitionPatch{DefinitionID: initial.LUID}
	before := updateConfiguration(initial)
	want := maps.Clone(before)
	if input.Name != nil && *input.Name != initial.Name {
		patch.Name = input.Name
		want["name"] = *input.Name
		out.Changes = append(out.Changes, UpdateChange{"name", initial.Name, *input.Name})
	}
	if input.Description != nil && *input.Description != initial.Description {
		patch.Description = input.Description
		want["description"] = *input.Description
		out.Changes = append(out.Changes, UpdateChange{"description", initial.Description, *input.Description})
	}
	if input.MeasureField != nil && *input.MeasureField != initial.MeasureField {
		if initial.MeasureField == "" || initial.TimeDimension == "" || initial.Aggregation == "" {
			return UpdateOutput{}, fail("measure", "The saved definition has no editable basic measure, date, or aggregation.", nil)
		}
		resolved, err := fields.ResolveDefinitionFields(ctx, CreateFieldReferences{DatasourceLUID: initial.DatasourceLUID, MeasureField: *input.MeasureField, TimeDimension: initial.TimeDimension, Aggregation: initial.Aggregation})
		if err != nil {
			return UpdateOutput{}, fail("field", "The requested field cannot be used with the saved aggregation.", err)
		}
		if resolved.MeasureField != initial.MeasureField {
			spec, err := withMeasure(initial.Configuration, resolved.MeasureField)
			if err != nil {
				return UpdateOutput{}, fail("specification", "Cannot preserve the existing measure specification.", err)
			}
			patch.Specification = spec
			want["specification"] = spec
			out.Changes = append(out.Changes, UpdateChange{"measure_field", initial.MeasureField, resolved.MeasureField})
			out.AppliesTo = "Metrics based on this definition"
		}
	}
	if input.Preview {
		return out, nil
	}
	if len(out.Changes) == 0 {
		out.Status = "unchanged"
		return out, nil
	}
	fresh, err := reader.GetDefinition(ctx, input.LUID)
	if err != nil {
		return UpdateOutput{}, fail("revalidate", "Could not re-read the update target.", err)
	}
	if fresh.LUID != initial.LUID || !reflect.DeepEqual(before, updateConfiguration(fresh)) {
		return UpdateOutput{}, fail("changed", "The saved definition changed during preparation.", nil)
	}
	out.RequestID, err = writer.PatchDefinition(ctx, patch)
	if err != nil {
		out.Status = "submission_failed"
		return out, errs.MutationFailure(*fail("submit", "The Pulse update did not return a valid acknowledgement.", err), "")
	}
	out.Status = "acknowledged"
	saved, err := reader.GetDefinition(ctx, input.LUID)
	if err == nil {
		if saved.LUID != initial.LUID {
			err = errors.New("saved definition ID differs from the requested ID")
		} else if actual := updateConfiguration(saved); !reflect.DeepEqual(want, actual) {
			err = fmt.Errorf("saved configuration differs from the requested configuration in %s", changedSection(want, actual))
		}
	}
	if err != nil {
		return out, errs.MutationFailure(*fail("verify", "Tableau acknowledged the update, but the saved configuration could not be verified.", err), "succeeded")
	}
	out.Status = "updated"
	out.DefinitionName = saved.Name
	return out, nil
}

// Preserve the complete nested specification. Reconstructing it from the
// projected measure and date would drop fixed filters and newer server fields.
func withMeasure(config map[string]any, field string) (map[string]any, error) {
	spec, ok := config["specification"].(map[string]any)
	if !ok || spec["abstract_query_specification"] != nil || spec["viz_state_specification"] != nil {
		return nil, errors.New("an unambiguous basic specification is required")
	}
	basic, ok := spec["basic_specification"].(map[string]any)
	if !ok {
		return nil, errors.New("missing basic specification")
	}
	measure, ok := basic["measure"].(map[string]any)
	if !ok {
		return nil, errors.New("missing basic measure")
	}
	spec, basic, measure = maps.Clone(spec), maps.Clone(basic), maps.Clone(measure)
	measure["field"] = field
	basic["measure"] = measure
	spec["basic_specification"] = basic
	return spec, nil
}

// Provider version and last-editor observations can change on a successful
// edit. Preserve business metadata, including related links and future keys.
func updateConfiguration(d Definition) map[string]any {
	config := maps.Clone(d.Configuration)
	if config == nil {
		return nil
	}
	meta, _ := config["metadata"].(map[string]any)
	meta = maps.Clone(meta)
	for _, key := range []string{"name", "description", "definition_version", "metric_version", "last_updated_user", "nestedUser"} {
		delete(meta, key)
	}
	config["metadata"] = meta
	config["name"] = d.Name
	config["description"] = d.Description
	delete(config, "metrics")
	delete(config, "total_metrics")
	return config
}

func changedSection(want, actual map[string]any) string {
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if observed, ok := actual[key]; !ok || !reflect.DeepEqual(want[key], observed) {
			return key
		}
	}
	for _, key := range slices.Sorted(maps.Keys(actual)) {
		if _, ok := want[key]; !ok {
			return key
		}
	}
	return "definition"
}
