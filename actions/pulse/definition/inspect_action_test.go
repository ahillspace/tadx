package definition_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pulsedefinition "github.com/ahillspace/tadx/actions/pulse/definition"
	"github.com/ahillspace/tadx/internal/errs"
	render "github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/readsource"
)

func TestInspectOutputGolden(t *testing.T) {
	output := pulsedefinition.InspectOutput{
		Status: "found", Environment: "dev", Site: "sales",
		Definition: pulsedefinition.Definition{LUID: "definition-1", Name: "Revenue", Description: "Recognized revenue", DatasourceLUID: "datasource-1", MeasureField: "Sales", Aggregation: "AGGREGATION_SUM", TimeDimension: "Order Date", Temporality: "TEMPORALITY_OVER_TIME", AllowedDimensions: []string{"Region"}, AllowedGranularities: []string{"GRANULARITY_BY_MONTH"}, Configuration: map[string]any{"version": "1"}},
		RequestID:  "request-1", Help: []string{"tadx pulse definition pull --id definition-1"}, Source: &readsource.Metadata{Mode: readsource.Cache, ObservedAt: "2026-09-04T12:00:00Z", Coverage: readsource.CoverageComplete, GenerationID: "generation-1", GenerationCreated: "2026-09-04T11:00:00Z"},
	}
	inspectAssertGolden(t, "compact.toon", output, false)
	inspectAssertGolden(t, "full.toon", output, true)
}

func inspectAssertGolden(t *testing.T, name string, value any, full bool) {
	t.Helper()
	var buffer bytes.Buffer
	if err := render.RenderWithOptions(&buffer, value, render.Options{Full: full}); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "inspect", name))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(buffer.Bytes()), bytes.TrimSpace(want)) {
		t.Fatalf("%s mismatch\nwant:\n%s\ngot:\n%s", name, want, buffer.Bytes())
	}
}

type inspectReader struct {
	definition pulsedefinition.Definition
	luid       string
	calls      int
	err        error
}

func (r *inspectReader) GetDefinition(_ context.Context, luid string) (pulsedefinition.Definition, error) {
	r.calls++
	r.luid = luid
	return r.definition, r.err
}

func TestInspectRequiresAndVerifiesExactLUID(t *testing.T) {
	r := &inspectReader{definition: pulsedefinition.Definition{LUID: "definition-1", Name: "Revenue", DatasourceLUID: "datasource-1", MeasureField: "Sales"}}
	output, err := inspect(context.Background(), r, pulsedefinition.InspectInput{Environment: "dev", Site: "sales", LUID: " definition-1 "})
	if err != nil || r.luid != "definition-1" || output.Definition.LUID != "definition-1" {
		t.Fatalf("luid=%q output=%#v err=%v", r.luid, output, err)
	}
	full := output.FullOutput().(pulsedefinition.InspectFullResult)
	if full.Definition.MeasureField != "Sales" {
		t.Fatalf("full=%#v", full)
	}
}

func TestInspectCompactOutputIncludesBoundedSavedConfigurationSummary(t *testing.T) {
	dimensions := make([]string, 55)
	for index := range dimensions {
		dimensions[index] = "Dimension_" + string(rune('A'+index%26)) + string(rune('0'+index/26))
	}
	granularities := make([]string, 53)
	for index := range granularities {
		granularities[index] = "GRANULARITY_" + string(rune('A'+index%26)) + string(rune('0'+index/26))
	}
	output := pulsedefinition.InspectOutput{Definition: pulsedefinition.Definition{
		LUID: "definition-1", Name: "Revenue", DatasourceLUID: "datasource-1", MeasureField: "Sales", Aggregation: "AGGREGATION_SUM", TimeDimension: "Order Date", RunningTotal: true, Temporality: "TEMPORALITY_OVER_TIME", AllowedDimensions: dimensions, AllowedGranularities: granularities,
	}}
	compact := output.CompactOutput().(pulsedefinition.InspectCompactResult)
	if compact.Definition.MeasureField != "Sales" || compact.Definition.Aggregation != "AGGREGATION_SUM" || compact.Definition.TimeDimension != "Order Date" || !compact.Definition.RunningTotal || compact.Definition.Temporality != "TEMPORALITY_OVER_TIME" {
		t.Fatalf("configuration summary=%#v", compact.Definition)
	}
	if len(compact.Definition.AllowedDimensions) != 50 || compact.Definition.DimensionsOmitted != 5 || len(compact.Definition.AllowedGranularities) != 50 || compact.Definition.GranularitiesOmitted != 3 {
		t.Fatalf("bounded configuration summary=%#v", compact.Definition)
	}
}

func TestInspectRejectsMissingOrMismatchedLUID(t *testing.T) {
	for _, test := range []struct {
		name   string
		input  pulsedefinition.InspectInput
		result pulsedefinition.Definition
		kind   errs.Kind
	}{
		{name: "missing", input: pulsedefinition.InspectInput{}, kind: errs.KindUsage},
		{name: "mismatch", input: pulsedefinition.InspectInput{LUID: "definition-1"}, result: pulsedefinition.Definition{LUID: "definition-2"}, kind: errs.KindOperation},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := inspect(context.Background(), &inspectReader{definition: test.result}, test.input)
			var structured *errs.Error
			if !errors.As(err, &structured) || structured.Kind != test.kind {
				t.Fatalf("error=%#v", err)
			}
		})
	}
}

type inspectHTTPError int

func (e inspectHTTPError) HTTPStatus() int        { return int(e) }
func (inspectHTTPError) Error() string            { return "provider error" }
func (inspectHTTPError) RequestID() string        { return "request-1" }
func (inspectHTTPError) Retryable() bool          { return false }
func (inspectHTTPError) CorrectiveAction() string { return "Verify the REST API version." }

func TestInspectMissingDefinitionRecovery(t *testing.T) {
	input := pulsedefinition.InspectInput{Environment: "dev", Site: "sales", LUID: "definition-1"}
	cause := inspectHTTPError(404)
	_, err := inspect(t.Context(), &inspectReader{err: cause}, input)
	var failure *errs.Error
	if !errors.As(err, &failure) || failure.ID != "pulse.definition.inspect.not_found" || failure.Resource != input.LUID || failure.Phase != errs.PhaseVerification || failure.Outcome != errs.OutcomeNotAttempted || failure.Retryable == nil || *failure.Retryable || failure.TableauRequestID != "request-1" || !errors.Is(err, cause) {
		t.Fatalf("missing definition error = %#v", err)
	}
	for _, want := range []string{input.LUID, input.Environment, input.Site, "access"} {
		if !strings.Contains(failure.CorrectiveAction, want) || strings.Contains(failure.CorrectiveAction, "API version") {
			t.Fatalf("recovery = %q", failure.CorrectiveAction)
		}
	}
	_, err = inspect(t.Context(), &inspectReader{err: inspectHTTPError(403)}, input)
	if !errors.As(err, &failure) || failure.ID != "pulse.definition.inspect.failed" {
		t.Fatalf("forbidden = %#v", err)
	}
	input.Cache = true
	cached := &errs.Error{ID: "cache.missing", Cause: cause}
	if _, err := inspect(t.Context(), &inspectReader{err: cached}, input); err != cached {
		t.Fatalf("cache failure = %#v", err)
	}
}
