package get_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	capabilityget "github.com/ahillspace/tadx/actions/capability/get"
	"github.com/ahillspace/tadx/internal/output"
)

type source struct {
	item    capabilityget.Capability
	ok      bool
	enabled bool
}

func (s source) Get(context.Context, string) (capabilityget.Capability, bool) {
	return s.item, s.ok
}

func (s source) ValidateSelection(string) error { return errors.New("unexpected selection validation") }

func (s source) MutationsEnabled(string) (bool, error) {
	if !s.item.RemoteMutation {
		return false, errors.New("unexpected consent lookup")
	}
	return s.enabled, nil
}

func TestExecuteReturnsExactCapability(t *testing.T) {
	want := capabilityget.Capability{ID: "capability.get", Command: "capability get", Owner: "cli", ImplementationState: "implemented"}
	got, err := capabilityget.New(source{item: want, ok: true}).Execute(context.Background(), capabilityget.Input{ID: want.ID})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got.Capability.ID != want.ID || got.Capability.Command != want.Command || !got.Capability.ExecutionEnabled {
		t.Fatalf("Capability = %#v, want %#v", got.Capability, want)
	}
}

func TestExecuteReportsMutationExecutionState(t *testing.T) {
	item := capabilityget.Capability{ID: "workbook.publish", RemoteMutation: true, ImplementationState: "implemented"}
	for _, test := range []struct {
		enabled bool
		want    bool
	}{{false, false}, {true, true}} {
		action := capabilityget.New(source{item: item, ok: true, enabled: test.enabled})
		got, err := action.Execute(context.Background(), capabilityget.Input{ID: item.ID})
		if err != nil {
			t.Fatal(err)
		}
		if got.Capability.ExecutionEnabled != test.want {
			t.Fatalf("enabled = %t, execution_enabled = %t", test.enabled, got.Capability.ExecutionEnabled)
		}
	}
}

func TestExecuteRejectsMissingID(t *testing.T) {
	_, err := capabilityget.New(source{}).Execute(context.Background(), capabilityget.Input{})
	if !errors.Is(err, capabilityget.ErrIDRequired) {
		t.Fatalf("error = %v, want ErrIDRequired", err)
	}
}

func TestExecuteRejectsUnknownID(t *testing.T) {
	_, err := capabilityget.New(source{}).Execute(context.Background(), capabilityget.Input{ID: "missing"})
	if !errors.Is(err, capabilityget.ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestOutputGoldenIncludesExecutionGuidance(t *testing.T) {
	item := capabilityget.Capability{
		ID: "workbook.publish", Domain: "workbook", Verb: "publish", Surface: "tadx content workbook publish",
		Outcome: "Publish one workbook, or preview the operation.", OperationType: "deliver", Owner: "cli", Disposition: "ship",
		EvidenceLevel: "docs-only", VerificationReadiness: "ready", ImplementationState: "planned",
		Selectors: []string{"Workbook LUID; explicit target"}, Availability: "Cloud / Server",
		SafetyGuard: "Exact target; optional --preview", ArtifactEffect: "Read / publish",
		UpstreamOperation: "POST /api/{version}/sites/{site-id}/workbooks", Evidence: "Official REST documentation",
		Validation: "Captured contract test required", RemoteMutation: true, SupportsPreview: true,
	}
	result, err := capabilityget.New(source{item: item, ok: true}).Execute(context.Background(), capabilityget.Input{ID: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := output.Render(&rendered, result); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/output.toon")
	if err != nil {
		t.Fatal(err)
	}
	wantText := string(want)
	if rendered.String() != wantText {
		t.Fatalf("golden mismatch\nwant:\n%s\ngot:\n%s", want, rendered.String())
	}
}

func TestFullOutputRetainsDelegatedContract(t *testing.T) {
	item := capabilityget.Capability{
		ID: "pulse.metric.values", Domain: "pulse", Resource: "metric", Verb: "values",
		Surface: "Tableau MCP", Outcome: "Read metric values.", OperationType: "inspect", Owner: "tableau-mcp",
		Disposition: "delegated", ImplementationState: "external/delegated", Command: "",
		Selectors: []string{"Metric LUID"}, Availability: "Tableau Cloud", SafetyGuard: "Use MCP", Evidence: "contract",
	}
	result, err := capabilityget.New(source{item: item, ok: true}).Execute(context.Background(), capabilityget.Input{ID: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	full, err := json.Marshal(result.FullOutput())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(full, []byte(`"disposition":"delegated"`)) || !bytes.Contains(full, []byte(`"selectors":["Metric LUID"]`)) {
		t.Fatalf("full delegated output = %s", full)
	}
	compact, err := json.Marshal(result.CompactOutput())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(compact, []byte(`"disposition":"delegated"`)) || !bytes.Contains(compact, []byte(`"disposition":"Out of scope"`)) {
		t.Fatalf("compact delegated output = %s", compact)
	}
	if result.Capability.Disposition != "delegated" {
		t.Fatal("compact projection changed the full result")
	}
	direct, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(full, direct) {
		t.Fatalf("full projection changed field order or values: %s != %s", full, direct)
	}
}
