package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ahillspace/tadx/actions/contentlabel"
	"github.com/ahillspace/tadx/internal/capability"
	contentcli "github.com/ahillspace/tadx/internal/cli/content"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/value"
	"github.com/spf13/cobra"
)

type batchLabelProvider struct {
	mu                               sync.Mutex
	labels                           map[string]value.ContentLabel
	writes                           int
	attachmentReads, definitionReads int
}

func (p *batchLabelProvider) GetLabel(_ context.Context, id string) (value.ContentLabel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attachmentReads++
	return p.labels[id], nil
}
func (p *batchLabelProvider) GetLabels(_ context.Context, target value.LabelTarget, _ []string) ([]value.ContentLabel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attachmentReads++
	var labels []value.ContentLabel
	for _, label := range p.labels {
		if label.Type == target.Type && label.TargetLUID == target.LUID {
			labels = append(labels, label)
		}
	}
	return labels, nil
}
func (p *batchLabelProvider) GetLabelValue(_ context.Context, name string) (value.LabelValue, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.definitionReads++
	return value.LabelValue{Name: name, Category: "quality"}, nil
}
func (p *batchLabelProvider) UpdateLabel(_ context.Context, id string, change value.LabelUpdate) (value.ContentLabel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	label := p.labels[id]
	label.Value, label.Message, label.Active, label.Elevated = change.Value, change.Message, change.Active, change.Elevated
	p.labels[id] = label
	p.writes++
	return label, nil
}
func (p *batchLabelProvider) SetLabel(_ context.Context, target value.LabelTarget, change value.LabelUpdate) (value.ContentLabel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writes++
	label := value.ContentLabel{LUID: fmt.Sprintf("new-%d", p.writes), TargetLUID: target.LUID, Type: target.Type, Value: change.Value, Message: change.Message, Active: change.Active, Elevated: change.Elevated}
	p.labels[label.LUID] = label
	return label, nil
}
func (p *batchLabelProvider) Execute(ctx context.Context, in contentlabel.UpdateInput, preview bool) (contentlabel.UpdateOutput, error) {
	in.Site = "site"
	return contentlabel.Update(ctx, p, p, in, preview)
}
func (*batchLabelProvider) ResolveBatchResource(context.Context, string, string, identity.Selector) (identity.LUID, error) {
	return "", fmt.Errorf("unexpected resource resolution")
}
func (*batchLabelProvider) AuthorizeBatchPreparation(context.Context, string) error { return nil }

func labelBatchRoot(t *testing.T, provider *batchLabelProvider, body string, flags ...string) (*cobra.Command, *batchCollector) {
	t.Helper()
	factory := func(renderer Renderer) *cobra.Command {
		root := &cobra.Command{Use: "tadx", SilenceErrors: true, SilenceUsage: true}
		catalog := &cobra.Command{Use: "catalog"}
		catalog.AddCommand(contentcli.NewLabels(contentcli.LabelDependencies{Updater: provider, Renderer: renderer, BatchTargets: provider}))
		root.AddCommand(catalog)
		return root
	}
	renderer := &batchCollector{}
	root := factory(renderer)
	command, _, err := root.Find([]string{"catalog", "label", "update"})
	if err != nil {
		t.Fatal(err)
	}
	attachBatchWithOptions(root, command, capability.BatchOptions()["content.label.update"], renderer, factory)
	root.SetArgs(append([]string{"catalog", "label", "update", "--environment", "test", "--batch-file", batchFile(t, body)}, flags...))
	return root, renderer
}

func TestBatchLabelPreviewUsesPreparedPlan(t *testing.T) {
	provider := &batchLabelProvider{labels: map[string]value.ContentLabel{"l1": {LUID: "l1", Type: "datasource", TargetLUID: "d1", Value: "Certified", Active: true}}}
	root, renderer := labelBatchRoot(t, provider, `{"items":[{"id":"l1","message":"A"}]}`, "--preview")
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if provider.attachmentReads != 1 || provider.definitionReads != 1 || provider.writes != 0 {
		t.Fatalf("attachment reads=%d definition reads=%d writes=%d", provider.attachmentReads, provider.definitionReads, provider.writes)
	}
	batch := renderer.value.(contentbatch.Output)
	if batch.Succeeded != 1 || len(batch.Items) != 1 {
		t.Fatalf("batch=%+v", batch)
	}
	out := batch.Items[0].Result.(contentlabel.UpdateOutput)
	plan := out.Plan
	if plan == nil || plan.Mode != "preview" || plan.Before == nil || plan.Before.LUID != "l1" || plan.Desired.Message != "A" || !plan.Desired.Active || out.Result != nil {
		t.Fatalf("preview=%+v result=%+v", plan, out.Result)
	}
}

func TestBatchLabelTargetsRespectAttachmentAndValueIdentity(t *testing.T) {
	for _, test := range []struct {
		name, body string
		writes     int
	}{
		{"attachment ID and target/value aliases", `{"items":[{"id":"l1","message":"A"},{"type":"datasource","target-id":"d1","value":"Certified","message":"B"}]}`, 0},
		{"renamed value and concurrent creation", `{"items":[{"id":"l1","value":"Reviewed"},{"type":"datasource","target-id":"d1","value":"Reviewed","message":"B"}]}`, 0},
		{"same attachment selected by its old value", `{"items":[{"id":"l1","value":"Reviewed"},{"type":"datasource","target-id":"d1","value":"Certified","message":"B"}]}`, 0},
		{"different values on one asset", `{"items":[{"id":"l1","message":"A"},{"type":"datasource","target-id":"d1","value":"Reviewed","message":"B"}]}`, 2},
		{"same value on different assets", `{"items":[{"id":"l1","message":"A"},{"type":"datasource","target-id":"d2","value":"Certified","message":"B"}]}`, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &batchLabelProvider{labels: map[string]value.ContentLabel{"l1": {LUID: "l1", Type: "datasource", TargetLUID: "d1", Value: "Certified", Active: true}}}
			root, _ := labelBatchRoot(t, provider, test.body)
			err := root.ExecuteContext(t.Context())
			if test.writes == 0 {
				if err == nil || !strings.Contains(err.Error(), "batch item 2 duplicates batch item 1") {
					t.Fatalf("err=%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if provider.writes != test.writes {
				t.Fatalf("writes=%d, want %d", provider.writes, test.writes)
			}
		})
	}
}

func TestBatchPreparedLabelAbsenceCannotRetargetNewAttachment(t *testing.T) {
	provider := &batchLabelProvider{labels: map[string]value.ContentLabel{}}
	in := contentlabel.UpdateInput{Environment: "test", Type: "datasource", TargetID: "d1", Value: new("Reviewed"), Message: new("requested")}
	out, err := provider.Execute(t.Context(), in, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.PinTarget(out.Plan); err != nil {
		t.Fatal(err)
	}
	provider.labels["new-generation"] = value.ContentLabel{LUID: "new-generation", Type: "datasource", TargetLUID: "d1", Value: "Reviewed", Active: true, Message: "independent change"}
	_, err = provider.Execute(t.Context(), in, false)
	if err == nil || provider.writes != 0 || provider.labels["new-generation"].Message != "independent change" {
		t.Fatalf("writes=%d err=%v", provider.writes, err)
	}
}

func TestBatchPreparedLabelSelection(t *testing.T) {
	for _, test := range []struct {
		name, id, currentID, currentValue string
		conflict                          bool
	}{
		{"disappeared", "", "", "", true},
		{"replaced", "", "l2", "Reviewed", true},
		{"renamed", "", "l1", "Other", true},
		{"same selection with fresh settings", "", "l1", "Reviewed", false},
		{"explicit ID permits rename", "l1", "l1", "Other", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			label := value.ContentLabel{LUID: "l1", Type: "datasource", TargetLUID: "d1", Value: "Reviewed", Active: true}
			provider := &batchLabelProvider{labels: map[string]value.ContentLabel{"l1": label}}
			in := contentlabel.UpdateInput{Environment: "test", ID: test.id, Type: "datasource", TargetID: "d1", Value: new("Reviewed"), Message: new("requested")}
			out, err := provider.Execute(t.Context(), in, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := in.PinTarget(out.Plan); err != nil {
				t.Fatal(err)
			}
			delete(provider.labels, "l1")
			if test.currentID != "" {
				label.LUID, label.Value, label.Active = test.currentID, test.currentValue, false
				provider.labels[label.LUID] = label
			}
			_, err = provider.Execute(t.Context(), in, false)
			if test.conflict {
				failure, ok := errors.AsType[*errs.Error](err)
				if !ok || failure.ID != "content.label.update.conflict" || failure.Resource != "l1" || failure.Outcome != errs.OutcomeNotAttempted || provider.writes != 0 {
					t.Fatalf("writes=%d error=%v", provider.writes, err)
				}
				return
			}
			saved := provider.labels["l1"]
			if err != nil || provider.writes != 1 || saved.Value != "Reviewed" || saved.Message != "requested" || saved.Active {
				t.Fatalf("saved=%+v writes=%d error=%v", saved, provider.writes, err)
			}
		})
	}
}
