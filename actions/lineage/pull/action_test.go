package pull_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	lineagepull "github.com/ahillspace/tadx/actions/lineage/pull"
	"github.com/ahillspace/tadx/internal/identity"
	render "github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/value"
)

type resolver struct{ resource lineagepull.Resource }

func (r resolver) ResolveLineageResource(context.Context, string, identity.Selector) (lineagepull.Resource, error) {
	return r.resource, nil
}

func TestOutputGolden(t *testing.T) {
	output := lineagepull.Output{
		Status:    "pulled",
		Resource:  lineagepull.Resource{Kind: "flow", LUID: "flow-1", MetadataID: "metadata-flow-1", Name: "Daily", ProjectPath: "Ops"},
		Artifact:  lineagepull.ArtifactResult{Path: "artifacts/lineage/flow/Daily", LineagePath: "artifacts/lineage/flow/Daily/lineage.json", Fingerprint: "sha256:abc"},
		Direction: "both", Depth: 1, Complete: true, CountsKnown: true,
		Nodes:    []lineagepull.Node{{MetadataID: "metadata-flow-1", Kind: "flow", RESTLUID: "flow-1", Name: "Daily"}, {MetadataID: "metadata-datasource-1", Kind: "published_datasource", RESTLUID: "datasource-1", Name: "Sales"}},
		Edges:    []lineagepull.Edge{{FromMetadataID: "metadata-flow-1", ToMetadataID: "metadata-datasource-1", Relationship: "uses"}},
		Warnings: []string{"One bounded warning."}, Provenance: lineagepull.Provenance{Environment: "dev", Site: "sandbox", ServerOrigin: "https://tableau.example.com", SiteLUID: "site-1"}, RequestIDs: []string{"request-1"},
		Help: []string{"tadx catalog lineage pull --kind flow --id flow-1 --direction both"},
	}
	assertGolden(t, "compact.toon", output, false)
	assertGolden(t, "full.toon", output, true)
}

func TestOutputReportsUnknownCountsAndBoundOmissions(t *testing.T) {
	warnings := make([]string, 21)
	requests := make([]string, 21)
	for index := range warnings {
		warnings[index] = fmt.Sprintf("warning-%02d", index)
		requests[index] = fmt.Sprintf("request-%02d", index)
	}
	input, err := lineagepull.NormalizeInput(lineagepull.Input{Workspace: "workspace", Kind: "flow", Selector: identity.Selector{LUID: "flow-1"}})
	if err != nil {
		t.Fatal(err)
	}
	w := &writer{warnings: []string{"retained backup"}}
	output, err := lineagepull.Execute(t.Context(), resolver{resource: lineagepull.Resource{Kind: "flow", LUID: "flow-1", Name: "Daily"}}, reader{graph: lineagepull.Graph{Complete: true, Warnings: warnings, RequestIDs: requests}}, w, input)
	if err != nil {
		t.Fatal(err)
	}
	full := output.FullOutput().(lineagepull.FullResult)
	if len(full.Warnings) != 20 || len(full.RequestIDs) != 20 || full.WarningsOmitted != 2 || full.Warnings[0] != "retained backup" || full.RequestIDsOmitted != 1 {
		t.Fatalf("full = %#v", full)
	}
	if len(w.input.Warnings) != 20 || w.input.WarningsOmitted != 1 || w.input.Warnings[0] != "warning-00" {
		t.Fatalf("capture warnings = %#v", w.input)
	}
	unknown := (lineagepull.Output{CountsKnown: false}).CompactOutput().(lineagepull.CompactResult)
	if unknown.Artifact.NodeCount != nil || unknown.Artifact.EdgeCount != nil {
		t.Fatalf("compact = %#v", unknown)
	}
}

func assertGolden(t *testing.T, name string, value any, full bool) {
	t.Helper()
	var buffer bytes.Buffer
	if err := render.RenderWithOptions(&buffer, value, render.Options{Full: full}); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(buffer.Bytes()), bytes.TrimSpace(want)) {
		t.Fatalf("%s mismatch\nwant:\n%s\ngot:\n%s", name, want, buffer.Bytes())
	}
}

type reader struct {
	graph lineagepull.Graph
	err   error
}

func (r reader) CaptureLineage(context.Context, lineagepull.CaptureRequest) (lineagepull.Graph, error) {
	return r.graph, r.err
}

type recordingReader struct{ input lineagepull.CaptureRequest }

func (r *recordingReader) CaptureLineage(_ context.Context, input lineagepull.CaptureRequest) (lineagepull.Graph, error) {
	r.input = input
	return lineagepull.Graph{Complete: true}, nil
}

func TestFieldsScopeValidationAndOutput(t *testing.T) {
	if _, err := lineagepull.NormalizeInput(lineagepull.Input{Kind: "flow", Selector: identity.Selector{LUID: "flow-1"}, Fields: true}); err == nil {
		t.Fatal("flow field scope must fail before remote setup")
	}
	input, err := lineagepull.NormalizeInput(lineagepull.Input{Workspace: "workspace", Kind: "workbook", Selector: identity.Selector{LUID: "wb-1"}, Fields: true})
	if err != nil {
		t.Fatal(err)
	}
	w := &writer{}
	r := &recordingReader{}
	output, err := lineagepull.Execute(t.Context(), resolver{resource: lineagepull.Resource{Kind: "workbook", LUID: "wb-1", Name: "Book"}}, r, w, input)
	if err != nil {
		t.Fatal(err)
	}
	if !r.input.Fields || !w.input.Fields || !output.FullOutput().(lineagepull.FullResult).Artifact.Fields {
		t.Fatalf("field scope was lost: artifact=%#v output=%#v", w.input, output)
	}
}

type writer struct {
	input    lineagepull.Artifact
	warnings []string
}

func (w *writer) WriteLineage(_ context.Context, input lineagepull.Artifact) (lineagepull.ArtifactResult, error) {
	w.input = input
	return lineagepull.ArtifactResult{Path: "artifacts/lineage/flow/Daily", LineagePath: "artifacts/lineage/flow/Daily/lineage.json", Fingerprint: "sha256:abc", Warnings: w.warnings}, nil
}

func TestActionCreatesCompactAndBoundedFullProjections(t *testing.T) {
	nodes := make([]lineagepull.Node, lineagepull.FullNodeLimit+1)
	for index := range nodes {
		nodes[index] = lineagepull.Node{MetadataID: "node-" + indexText(index), Kind: "flow"}
	}
	nodes[0].RESTLUID = "flow-1"
	graph := lineagepull.Graph{RootMetadataID: nodes[0].MetadataID, Complete: true, Nodes: nodes, RequestIDs: []string{"request-1"}}
	w := &writer{}
	input, err := lineagepull.NormalizeInput(lineagepull.Input{
		Environment: "dev", Site: "sandbox", ServerOrigin: "https://tableau.example.com", SiteLUID: "site-1", Workspace: "workspace", Kind: "flow", Selector: identity.Selector{LUID: "flow-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	output, err := lineagepull.Execute(t.Context(), resolver{resource: lineagepull.Resource{Kind: "flow", LUID: "flow-1", Name: "Daily", ProjectPath: "Department/Ops"}}, reader{graph: graph}, w, input)
	if err != nil {
		t.Fatal(err)
	}
	compact := output.CompactOutput().(lineagepull.CompactResult)
	if compact.Resource.LUID != "flow-1" || compact.Artifact.Direction != "both" || compact.Artifact.Depth != 1 || compact.Artifact.NodeCount == nil || *compact.Artifact.NodeCount != len(nodes) || compact.Details != "--full" {
		t.Fatalf("compact = %#v", compact)
	}
	full := output.FullOutput().(lineagepull.FullResult)
	if len(full.Nodes) != lineagepull.FullNodeLimit || full.OmittedNodeCount != 1 || full.Nodes[0].MetadataID == full.Nodes[0].RESTLUID || len(full.RequestIDs) != 1 || full.Artifact.Direction != "both" || full.Artifact.LineagePath == "" {
		t.Fatalf("full = %#v", full)
	}
	if w.input.Resource.MetadataID != nodes[0].MetadataID || w.input.Direction != "both" || w.input.Depth != 1 {
		t.Fatalf("artifact input = %#v", w.input)
	}
}

func TestActionPersistsExplicitIncompleteCapture(t *testing.T) {
	w := &writer{}
	input, err := lineagepull.NormalizeInput(lineagepull.Input{Workspace: "workspace", Kind: "workbook", Selector: identity.Selector{LUID: "wb-1"}, Direction: "upstream", Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	output, err := lineagepull.Execute(t.Context(), resolver{resource: lineagepull.Resource{Kind: "workbook", LUID: "wb-1", Name: "Book"}}, reader{err: errors.New("permission limited")}, w, input)
	if err != nil {
		t.Fatal(err)
	}
	if w.input.Complete || len(output.Warnings) == 0 || output.CompactOutput().(lineagepull.CompactResult).Artifact.Complete {
		t.Fatalf("output = %#v, artifact = %#v", output, w.input)
	}
}

func TestActionPersistsPartialCaptureAfterProviderFailure(t *testing.T) {
	w := &writer{}
	partial := lineagepull.Graph{
		RootMetadataID: "metadata-wb-1", Complete: false, Failure: &value.LineageFailure{Provider: "tableau-metadata", Relation: "upstreamDatabasesConnection", RootKind: "workbook", RootRESTLUID: "wb-1", RequestID: "request-3"}, Nodes: []lineagepull.Node{
			{MetadataID: "metadata-wb-1", Kind: "workbook", RESTLUID: "wb-1", Name: "Book"},
			{MetadataID: "metadata-ds-1", Kind: "published_datasource", RESTLUID: "ds-1", Name: "Sales"},
		}, Edges: []lineagepull.Edge{{FromMetadataID: "metadata-ds-1", ToMetadataID: "metadata-wb-1", Relationship: "upstream"}},
		Warnings: []string{"Lineage relationship upstreamDatabasesConnection could not be captured; the graph is incomplete."},
	}
	input, err := lineagepull.NormalizeInput(lineagepull.Input{Workspace: "workspace", Kind: "workbook", Selector: identity.Selector{LUID: "wb-1"}, Direction: "upstream"})
	if err != nil {
		t.Fatal(err)
	}
	output, err := lineagepull.Execute(t.Context(), resolver{resource: lineagepull.Resource{Kind: "workbook", LUID: "wb-1", Name: "Book"}}, reader{graph: partial, err: errors.New("provider relation failure")}, w, input)
	if err != nil {
		t.Fatal(err)
	}
	if w.input.Complete || len(w.input.Nodes) != 2 || len(w.input.Edges) != 1 || w.input.CountsKnown || w.input.Failure == nil || w.input.Failure.RequestID != "request-3" {
		t.Fatalf("written partial artifact = %#v", w.input)
	}
	full := output.FullOutput().(lineagepull.FullResult)
	if len(output.Nodes) != 2 || len(output.Edges) != 1 || output.Complete || len(output.Warnings) == 0 || full.Artifact.Failure == nil || full.Artifact.Failure.Relation != "upstreamDatabasesConnection" {
		t.Fatalf("output = %#v", output)
	}
}

func TestPreflightValidatesRootDirectionAndDepthBeforeDependencies(t *testing.T) {
	for _, input := range []lineagepull.Input{
		{Workspace: "workspace", Kind: "sheet", Selector: identity.Selector{LUID: "x"}},
		{Workspace: "workspace", Kind: "flow"},
		{Workspace: "workspace", Kind: "flow", Selector: identity.Selector{LUID: "x"}, Direction: "sideways"},
		{Workspace: "workspace", Kind: "flow", Selector: identity.Selector{LUID: "x"}, Depth: 4},
	} {
		if _, err := lineagepull.NormalizeInput(input); err == nil {
			t.Fatalf("expected validation error for %#v", input)
		}
	}
}

func indexText(index int) string {
	const digits = "0123456789"
	return string([]byte{digits[(index/100)%10], digits[(index/10)%10], digits[index%10]})
}
