package content

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	datasourceops "github.com/ahillspace/tadx/actions/datasource"
	flowops "github.com/ahillspace/tadx/actions/flow"
	"io"
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	workbookops "github.com/ahillspace/tadx/actions/workbook"

	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/spf13/cobra"
)

type batchCalls struct {
	mu               sync.Mutex
	selectors        []string
	envs, workspaces []string
	previews         []bool
	failSelector     string
}

var errBatchItem = errors.New("item failed")

func (b *batchCalls) call(selector, env, workspace string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.selectors = append(b.selectors, selector)
	b.envs = append(b.envs, env)
	b.workspaces = append(b.workspaces, workspace)
	if selector == b.failSelector {
		return errBatchItem
	}
	return nil
}

func (b *batchCalls) preview(preview bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.previews = append(b.previews, preview)
}
func (b *batchCalls) Execute(_ context.Context, in workbookops.PullInput) (workbookops.PullOutput, error) {
	return workbookops.PullOutput{}, b.call(in.LUID, in.Environment, in.Workspace)
}

type batchWorkbookPublisher struct{ b *batchCalls }

func (p batchWorkbookPublisher) Execute(_ context.Context, in workbookops.PublishInput, preview bool) (workbookops.PublishOutput, error) {
	if preview {
		return workbookops.PublishOutput{Plan: workbookops.PublishPlan{Operation: "workbook.publish", ArtifactPath: in.ArtifactPath, WorkbookName: path.Base(in.ArtifactPath), Target: workbookops.PublishTarget{Environment: publicationFixtureEnvironment(in.Environment), Site: "site", ProjectLUID: "project-1"}}}, nil
	}
	p.b.preview(preview)
	return workbookops.PublishOutput{Plan: workbookops.PublishPlan{Operation: "workbook.publish", ArtifactPath: in.ArtifactPath}}, p.b.call(in.ArtifactPath, in.Environment, in.Workspace)
}
func (b *batchCalls) PullDatasource(_ context.Context, in datasourceops.PullInput) (datasourceops.PullOutput, error) {
	return datasourceops.PullOutput{}, b.call(string(in.Selector.LUID), in.Environment, in.Workspace)
}
func (b *batchCalls) PublishDatasource(_ context.Context, in datasourceops.PublishInput, preview bool) (datasourceops.PublishOutput, error) {
	if preview {
		return datasourceops.PublishOutput{Plan: datasourceops.PublishPlan{Operation: "datasource.publish", ArtifactPath: in.ArtifactPath, DatasourceName: path.Base(in.ArtifactPath), Target: datasourceops.PublishTarget{Environment: publicationFixtureEnvironment(in.Environment), Site: "site", ProjectLUID: "project-1"}}}, nil
	}
	b.preview(preview)
	return datasourceops.PublishOutput{Plan: datasourceops.PublishPlan{Operation: "datasource.publish", ArtifactPath: in.ArtifactPath}}, b.call(in.ArtifactPath, in.Environment, in.Workspace)
}
func (b *batchCalls) PullFlow(_ context.Context, in flowops.PullInput) (flowops.PullOutput, error) {
	return flowops.PullOutput{}, b.call(string(in.Selector.LUID), in.Environment, in.Workspace)
}
func (b *batchCalls) PublishFlow(_ context.Context, in flowops.PublishInput, preview bool) (flowops.PublishOutput, error) {
	if preview {
		return flowops.PublishOutput{Plan: flowops.PublishPlan{Operation: "flow.publish", ArtifactPath: in.ArtifactPath, FlowName: path.Base(in.ArtifactPath), Target: flowops.PublishTarget{Environment: publicationFixtureEnvironment(in.Environment), Site: "site", ProjectLUID: "project-1"}}}, nil
	}
	b.preview(preview)
	return flowops.PublishOutput{Plan: flowops.PublishPlan{Operation: "flow.publish", ArtifactPath: in.ArtifactPath}}, b.call(in.ArtifactPath, in.Environment, in.Workspace)
}

func publicationFixtureEnvironment(environment string) string {
	if environment == "" {
		return "dev"
	}
	return environment
}

func (*batchCalls) AuthorizeBatchPreparation(context.Context, string) error { return nil }

func (*batchCalls) ResolveBatchResource(context.Context, string, string, identity.Selector) (identity.LUID, error) {
	return "project-1", nil
}

type batchRenderer struct{ values []any }

func (r *batchRenderer) Render(v any) error { r.values = append(r.values, v); return nil }

func batchCommand(kind, verb string, b *batchCalls, r Renderer) *cobra.Command {
	deps := Dependencies{Puller: b, Publisher: batchWorkbookPublisher{b}, FlowPuller: b, FlowPublisher: b, Renderer: r, BatchTargets: b}
	var command *cobra.Command
	switch kind + "." + verb {
	case "workbook.pull":
		command = newPull(deps)
	case "workbook.publish":
		command = newPublish(deps)
	case "datasource.pull":
		command = newDatasourcePull(datasourceLifecycleDependencies{puller: b, renderer: r})
	case "datasource.publish":
		command = newDatasourcePublish(datasourceLifecycleDependencies{publisher: b, renderer: r, batchTargets: b})
	case "flow.pull":
		command = newFlowPull(deps)
	default:
		command = newFlowPublish(deps)
	}
	command.SilenceErrors = true
	command.SilenceUsage = true
	return command
}

func TestContentBatchProcessesEverySelectorAndPreservesSharedFlags(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		for _, verb := range []string{"pull", "publish"} {
			t.Run(kind+"."+verb, func(t *testing.T) {
				b, r := &batchCalls{}, &batchRenderer{}
				cmd := batchCommand(kind, verb, b, r)
				var stderr bytes.Buffer
				cmd.SetErr(&stderr)
				args := []string{"--environment", "dev", "--workspace", "analytics"}
				selectors := []string{"first", "second", "third"}
				flag := "--id"
				if verb == "publish" {
					flag = "--artifact"
					for i := range selectors {
						selectors[i] = "artifacts/" + kind + "/" + selectors[i]
					}
					args = append(args, "--project-id", "project-1")
					if kind == "datasource" {
						args = append(args, "--create", "--project-id", "project-1")
					}
				}
				for _, selector := range selectors {
					args = append(args, flag, selector)
				}
				b.failSelector = selectors[1]
				cmd.SetArgs(args)
				err := cmd.ExecuteContext(context.Background())
				// Items run in parallel, so calls are sorted for stable assertions.
				sort.Strings(b.selectors)
				if err == nil || !clierr.IsRendered(err) {
					t.Errorf("expected rendered batch failure, got %v", err)
				}
				if stderr.Len() != 0 {
					t.Errorf("redirected stderr = %q, want empty", stderr.String())
				}
				if !reflect.DeepEqual(b.selectors, selectors) {
					t.Errorf("selectors = %v; want %v", b.selectors, selectors)
				}
				if !reflect.DeepEqual(b.envs, []string{"dev", "dev", "dev"}) || !reflect.DeepEqual(b.workspaces, []string{"analytics", "analytics", "analytics"}) {
					t.Errorf("shared flags changed: %#v", b)
				}
				if len(r.values) != 1 {
					t.Fatalf("render calls = %d", len(r.values))
				}
				out, ok := r.values[0].(contentbatch.Output)
				if !ok || out.Total != 3 || out.Succeeded != 2 || out.Failed != 1 || out.Items[1].Status != "failed" {
					t.Fatalf("aggregate = %#v", r.values[0])
				}
				if verb == "publish" && !reflect.DeepEqual(b.previews, []bool{false, false, false}) {
					t.Errorf("preview flags = %v", b.previews)
				}
			})
		}
	}
}

func TestContentSelectionPreservesSingleOutputAndSuccessfulBatch(t *testing.T) {
	for operation, want := range map[string]any{
		"workbook.pull": workbookops.PullOutput{}, "workbook.publish": workbookops.PublishOutput{Plan: workbookops.PublishPlan{Operation: "workbook.publish", ArtifactPath: "artifacts/workbook/0"}},
		"datasource.pull": datasourceops.PullOutput{}, "datasource.publish": datasourceops.PublishOutput{Plan: datasourceops.PublishPlan{Operation: "datasource.publish", ArtifactPath: "artifacts/datasource/0"}},
		"flow.pull": flowops.PullOutput{}, "flow.publish": flowops.PublishOutput{Plan: flowops.PublishPlan{Operation: "flow.publish", ArtifactPath: "artifacts/flow/0"}},
	} {
		for _, count := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d", operation, count), func(t *testing.T) {
				parts := strings.Split(operation, ".")
				b, r := &batchCalls{}, &batchRenderer{}
				cmd := batchCommand(parts[0], parts[1], b, r)
				var stderr bytes.Buffer
				cmd.SetErr(&stderr)
				args := []string{}
				for i := 0; i < count; i++ {
					selector := fmt.Sprint(i)
					if parts[1] == "pull" {
						args = append(args, "--id", selector)
					} else {
						args = append(args, "--artifact", "artifacts/"+parts[0]+"/"+selector)
					}
				}
				if operation == "flow.publish" {
					args = append(args, "--project", "Ops")
				}
				if operation == "datasource.publish" {
					args = append(args, "--create", "--project-id", "project-1")
				}
				cmd.SetArgs(args)
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				if stderr.Len() != 0 {
					t.Fatalf("redirected stderr = %q, want empty", stderr.String())
				}
				if len(b.selectors) != count || len(r.values) != 1 {
					t.Fatalf("calls=%v renders=%v", b.selectors, r.values)
				}
				if count == 1 {
					if !reflect.DeepEqual(r.values[0], want) {
						t.Fatalf("single result = %#v, want %#v", r.values[0], want)
					}
				} else {
					out, ok := r.values[0].(contentbatch.Output)
					if !ok || out.Status != "succeeded" || out.Succeeded != count {
						t.Fatalf("aggregate=%#v", r.values[0])
					}
				}
			})
		}
	}
}

func TestSinglePublishFailurePreservesErrorAndKeepsRedirectedStderrSilent(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		t.Run(kind, func(t *testing.T) {
			calls, renderer := &batchCalls{failSelector: "artifacts/" + kind + "/Finance--identity"}, &batchRenderer{}
			command := batchCommand(kind, "publish", calls, renderer)
			var stderr bytes.Buffer
			command.SetErr(&stderr)
			args := []string{"--artifact", "artifacts/" + kind + "/Finance--identity"}
			if kind == "flow" {
				args = append(args, "--project", "Ops")
			}
			if kind == "datasource" {
				args = append(args, "--create", "--project-id", "project-1")
			}
			command.SetArgs(args)

			err := command.ExecuteContext(context.Background())

			if !errors.Is(err, errBatchItem) {
				t.Fatalf("error = %v, want original item failure", err)
			}
			if len(renderer.values) != 0 {
				t.Fatalf("rendered values = %#v, want none", renderer.values)
			}
			if stderr.Len() != 0 {
				t.Fatalf("redirected stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestPublishProgressUsesContentTypeAndArtifactBasename(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		for _, preview := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/preview=%t", kind, preview), func(t *testing.T) {
				var stderr bytes.Buffer
				reporter := progress.New(&stderr,
					progress.WithTerminalDetector(func(io.Writer) bool { return true }),
					progress.WithInterval(time.Hour),
				)
				artifact := "artifacts/" + kind + "/Finance--identity"
				var published []string

				err := runPublishSelection(context.Background(), kind+".publish", kind, []string{artifact}, preview, &batchRenderer{}, reporter, func(_ context.Context, artifact string) (string, error) {
					published = append(published, artifact)
					return artifact, nil
				})

				if err != nil {
					t.Fatal(err)
				}
				got := stderr.String()
				want := "Publishing " + kind + " Finance--identity... elapsed 0s"
				if preview {
					want = "Previewing " + kind + " publication Finance--identity... elapsed 0s"
				}
				if !strings.Contains(got, want) {
					t.Fatalf("stderr = %q, want label %q", got, want)
				}
				if strings.Contains(got, "artifacts/") {
					t.Fatalf("stderr = %q, want workspace-relative basename only", got)
				}
				if !reflect.DeepEqual(published, []string{artifact}) {
					t.Fatalf("published artifacts = %v, want %v", published, artifact)
				}
			})
		}
	}
}

func TestPublishActivityLabelDoesNotInventAnEmptyArtifactName(t *testing.T) {
	for _, preview := range []bool{false, true} {
		label := publishActivityLabel("workbook", "", preview)
		if strings.Contains(label, ".") {
			t.Fatalf("preview=%t label = %q, want no fabricated artifact name", preview, label)
		}
		want := "Publishing workbook"
		if preview {
			want = "Previewing workbook publication"
		}
		if label != want {
			t.Fatalf("preview=%t label = %q, want %q", preview, label, want)
		}
	}
}

func TestContentBatchRejectsDuplicateAndInvalidSelectorsBeforeAnyAction(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		for _, tc := range []struct {
			verb string
			args []string
		}{
			{"pull", []string{"--id", "same", "--id", "same"}},
			{"pull", []string{"--id", "first", "--name", "Name"}},
			{"pull", []string{"--id", "first", "--project", "Ops"}},
			{"pull", []string{"--id", "first", "--id", ""}},
			{"pull", []string{"--id", "first", "--id", "second", "--name", "Name"}},
			{"publish", []string{"--artifact", "artifacts/" + kind + "/valid", "--artifact", "../invalid", "--overwrite", "--project-id", "project-1"}},
			{"publish", []string{"--artifact", "artifacts/" + kind + "/first", "--artifact", "artifacts/" + kind + "/second", "--name", "Shared", "--overwrite", "--project-id", "project-1"}},
		} {
			b := &batchCalls{}
			cmd := batchCommand(kind, tc.verb, b, &batchRenderer{})
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err == nil {
				t.Errorf("%s %s accepted %v", kind, tc.verb, tc.args)
			}
			if len(b.selectors) != 0 {
				t.Errorf("actions ran before validation: %v", b.selectors)
			}
		}
	}
}

func TestFlowPublishRequiresProjectBeforeDispatch(t *testing.T) {
	for _, flags := range [][]string{nil, {"--preview"}, {"--project", " "}, {"--project-id", " "}, {"--project-id", "project-1", "--project", "Ops"}} {
		calls := &batchCalls{}
		command := batchCommand("flow", "publish", calls, &batchRenderer{})
		command.SetArgs(append([]string{"--file", "Daily.tfl"}, flags...))
		if err := command.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "project") || len(calls.previews) != 0 {
			t.Errorf("flags=%v calls=%v error=%v", flags, calls.previews, err)
		}
	}
}
