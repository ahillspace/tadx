package app

import (
	"encoding/json"
	"strings"
	"testing"

	jobactions "github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/operationrun"
)

func TestPublicationPartialSnapshotsPreserveSelectedConfig(t *testing.T) {
	const configPath = "selected config/tadx.yaml"
	cause := &config.InvalidEnvironmentError{Alias: "-broken alias"}
	failure := clierr.WithOutput(workbook.PublishOutput{Result: &workbook.PublishResult{
		WorkbookLUID: "accepted", TableauRequestID: "request-1",
	}}, &errs.Error{Kind: errs.KindOperation, Summary: "Verification failed.", Cause: cause})
	compact, full, err := publicationSnapshots(failure, configPath)
	if err != nil {
		t.Fatal(err)
	}
	wantRecovery := commandhint.Recovery(cause.CorrectiveCommands(), cause.CorrectiveExplanation(), configPath)
	for _, snapshot := range []struct {
		name      string
		data      json.RawMessage
		requestID string
	}{{"compact", compact, ""}, {"full", full, "request-1"}} {
		var saved struct {
			Output struct {
				Result workbook.PublishResult `json:"result"`
			} `json:"output"`
			Error errs.Payload `json:"error"`
		}
		if err := json.Unmarshal(snapshot.data, &saved); err != nil {
			t.Fatal(err)
		}
		if got := saved.Error.CorrectiveAction; got != wantRecovery {
			t.Errorf("%s corrective action = %q, want %q", snapshot.name, got, wantRecovery)
		}
		if result := saved.Output.Result; result.WorkbookLUID != "accepted" || result.TableauRequestID != snapshot.requestID {
			t.Errorf("%s partial result = %#v", snapshot.name, result)
		}
	}
}

func TestFullPublicationBatchReconciliationCrossesResultWrappers(t *testing.T) {
	data := []byte(`{"status":"running","operation":"workbook.publish","items":[{"status":"pending","result":{"plan":{"operation":"workbook.publish"},"result":{"status":"pending","receipt_path":"jobs/a.json","tableau_job_id":"a"}}}]}`)
	items := []jobactions.OperationItem{{Status: "succeeded", ResourceID: "published-a", ReceiptPath: "jobs/a.json", JobID: "a"}}
	merged := mergePublicationResult(data, items, "succeeded", "workbook.publish")
	if publicationHasPending(merged) || !strings.Contains(string(merged), `"succeeded":1`) {
		t.Fatalf("terminal receipt left pending wrappers: %s", merged)
	}
}

func TestPublicationBatchSnapshotKeepsUsefulDetailsWithoutRepeatedEnvelopes(t *testing.T) {
	record := operationrun.Record{ID: "run-test", Operation: "workbook.publish", Phase: operationrun.PhaseCompleted,
		CompactResult: json.RawMessage(`{"status":"succeeded","total":2,"items":[{"selector":"id=a","status":"succeeded","result":{"environment":"dev","site":"team","workspace":"work","project_path":"Reports","artifact_path":"artifacts/workbook/a","help":[],"details":"--full","result":{"status":"succeeded","workbook_luid":"a-new","receipt_path":"jobs/a.json"}}},{"selector":"id=b","status":"succeeded","result":{"environment":"dev","site":"team","workspace":"work","project_path":"Reports","artifact_path":"artifacts/workbook/b","help":[],"details":"--full","result":{"status":"succeeded","workbook_luid":"b-new","receipt_path":"jobs/b.json"}}}]}`)}
	data, err := json.Marshal(publicationSnapshot(record, false, false))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, `"environment"`) != 1 || strings.Contains(text, `"receipt_path"`) || strings.Contains(text, `"help":[]`) || strings.Contains(text, `"result":{"result"`) {
		t.Fatalf("redundant compact output: %s", text)
	}
	for _, want := range []string{"a-new", "b-new", "artifacts/workbook/a", "artifacts/workbook/b", "run-test", "Reports"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
}

func TestPublicationBatchReconciliationClassifiesAllFailuresAndMixedOutcomes(t *testing.T) {
	for _, test := range []struct {
		name         string
		itemStatuses []string
		wantStatus   string
	}{
		{name: "all failed", itemStatuses: []string{"failed", "failed"}, wantStatus: "failed"},
		{name: "mixed failure and success", itemStatuses: []string{"failed", "succeeded"}, wantStatus: "partial_failure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			operationDirectory := t.TempDir()
			store := operationrun.Store{Directory: operationDirectory}
			record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			receiptPaths := []string{"receipt-a.json", "receipt-b.json"}
			snapshot := json.RawMessage(`{"status":"partial_failure","items":[{"status":"pending","receipt_path":"receipt-a.json"},{"status":"pending","receipt_path":"receipt-b.json"}]}`)
			record, err = store.Update(record.ID, func(current *operationrun.Record) error {
				current.Phase = operationrun.PhaseRemotePending
				current.ReceiptPaths = receiptPaths
				current.CompactResult, current.FullResult = snapshot, snapshot
				return nil
			})
			if err != nil {
				t.Fatalf("Update() error = %v", err)
			}

			items := []jobactions.OperationItem{
				{Status: test.itemStatuses[0], ReceiptPath: receiptPaths[0], JobID: "job-a"},
				{Status: test.itemStatuses[1], ReceiptPath: receiptPaths[1], JobID: "job-b"},
			}
			runtime := &runtimeDependencies{operationDirectory: operationDirectory}
			updated, warnings := runtime.reconcilePublicationReceipts(t.Context(), record, items)
			if len(warnings) != 0 {
				t.Fatalf("reconcile warnings = %v", warnings)
			}
			if updated == nil {
				t.Fatal("reconcile returned no updated record")
			}
			if updated.Phase != operationrun.PhaseFailed {
				t.Fatalf("reconciled phase = %q, want failed", updated.Phase)
			}
			var result map[string]any
			if err := json.Unmarshal(updated.FullResult, &result); err != nil {
				t.Fatalf("decode reconciled result: %v", err)
			}
			if result["status"] != test.wantStatus {
				t.Fatalf("reconciled status = %#v, want %q", result["status"], test.wantStatus)
			}
		})
	}
}

func TestOversizedPublicationKeepsCompletedBatch(t *testing.T) {
	out := contentbatch.Output{Operation: "workbook.publish", Status: "succeeded", Total: 1, Succeeded: 1,
		Items: []contentbatch.Item{{Selector: "selected", Status: "succeeded", Result: workbook.PublishOutput{Result: &workbook.PublishResult{
			Status: "succeeded", WorkbookLUID: "published", TableauRequestID: strings.Repeat("x", int(operationrun.MaxRecordBytes)/3),
		}}}}}
	compact, full, err := publicationSnapshots(out, "")
	if err == nil || len(full) != 0 {
		t.Fatal("expected expanded snapshot to exceed the storage limit")
	}
	record := operationrun.Record{Operation: out.Operation, Phase: operationrun.PhaseRemotePending, CompactResult: compact,
		LiveResults: json.RawMessage(`{"status":"running","pending":1,"items":[{"status":"running"}]}`)}
	foreground := publicationRunOutput{record: record}
	view := operationView(record, false)
	for _, result := range []any{foreground.CompactOutput(), foreground.FullOutput(), view.Snapshot, view.FullSnapshot} {
		snapshot := result.(map[string]any)
		data, err := json.Marshal(snapshot)
		if err != nil || snapshot["status"] != "succeeded" || snapshot["succeeded"] != float64(1) || snapshot["pending"] != nil || !strings.Contains(string(data), "published") {
			t.Fatalf("lost completed batch: %s (%v)", data, err)
		}
	}
}

func TestCompactOnlyPublicationDestinationRecovery(t *testing.T) {
	record := operationrun.Record{ID: "run-test", Operation: "workbook.publish", Phase: operationrun.PhaseCompleted,
		CompactResult: json.RawMessage(`{"status":"succeeded","result":{"verification":"destination_pending"}}`)}
	for _, want := range []string{"tadx job inspect --operation-id run-test", ""} {
		view := operationView(record, false)
		if view.CheckStatus != want {
			t.Errorf("operation check_status = %q, want %q", view.CheckStatus, want)
		}
		for _, result := range []any{view.Snapshot, view.FullSnapshot} {
			snapshot := result.(map[string]any)
			if got, _ := snapshot["check_status"].(string); got != want {
				t.Errorf("snapshot check_status = %q, want %q", got, want)
			}
		}
		record.CompactResult = json.RawMessage(`{"status":"succeeded","result":{"verification":"confirmed"}}`)
	}
}
