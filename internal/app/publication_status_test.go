package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	jobactions "github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/internal/jobmonitor"
	"github.com/ahillspace/tadx/internal/operationrun"
	"github.com/ahillspace/tadx/internal/value"
)

func TestInspectPublicationOperationUsesLocalStateForLiveWorker(t *testing.T) {
	operationDirectory := t.TempDir()
	store := operationrun.Store{Directory: operationDirectory}
	record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	lease, _, err := store.Lease(record.ID, 789)
	if err != nil {
		t.Fatalf("Lease() error = %v", err)
	}
	defer lease.Release()
	if _, err := lease.Update(func(record *operationrun.Record) error {
		record.Activity = "uploading workbook"
		record.LiveResults = json.RawMessage(`{"status":"running","completed":0}`)
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	runtime := &runtimeDependencies{operationDirectory: operationDirectory, configPath: filepath.Join(operationDirectory, "config.yml")}
	result, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil {
		t.Fatalf("inspectPublicationOperation() error = %v", err)
	}
	if result.Operation == nil || !result.Operation.Alive || result.Operation.Status != "running" || result.Operation.Activity != "uploading workbook" {
		t.Fatalf("local operation view = %#v", result.Operation)
	}
}

func TestInspectPublicationOperationChecksFinishedReceiptOnceWithoutPoolRegistration(t *testing.T) {
	operationDirectory, receiptDirectory := t.TempDir(), t.TempDir()
	operationStore := operationrun.Store{Directory: operationDirectory}
	record, err := operationStore.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	now := time.Now().UTC()
	receiptStore := jobmonitor.Store{Directory: receiptDirectory}
	receipt := jobmonitor.Receipt{
		Version:         1,
		Operation:       "workbook.publish",
		Environment:     "dev",
		Server:          "https://tableau.example",
		Site:            "site",
		SiteID:          "site-id",
		CoordinationKey: "opaque-key",
		AcceptedAt:      now,
		Observation:     value.JobStatus{ID: "job-1", Type: "PublishWorkbook", Status: "succeeded", ResourceID: "wb-1", CheckedAt: now},
	}
	receiptPath, err := receiptStore.Save(context.Background(), receipt)
	if err != nil {
		t.Fatalf("Save() receipt error = %v", err)
	}
	if _, err := operationStore.Update(record.ID, func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseRemotePending
		record.ReceiptPaths = []string{receiptPath}
		record.FullResult = json.RawMessage(`{"status":"pending"}`)
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	runtime := &runtimeDependencies{operationDirectory: operationDirectory, jobDirectory: receiptDirectory}
	result, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil {
		t.Fatalf("inspectPublicationOperation() error = %v", err)
	}
	if result.Operation == nil || result.Operation.Status != "succeeded" || len(result.Operation.Items) != 1 {
		t.Fatalf("remote-pending view = %#v", result.Operation)
	}
	item := result.Operation.Items[0]
	if item.Status != "succeeded" || item.ResourceID != "wb-1" {
		t.Fatalf("receipt item = %#v", item)
	}
}

func TestInspectPublicationOperationRejectsExplicitTargetMismatch(t *testing.T) {
	operationDirectory := t.TempDir()
	store := operationrun.Store{Directory: operationDirectory}
	record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := store.Update(record.ID, func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseCompleted
		record.CompactResult = json.RawMessage(`{"environment":"prod","site":"main","status":"succeeded"}`)
		record.FullResult = record.CompactResult
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	runtime := &runtimeDependencies{operationDirectory: operationDirectory}
	if _, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID, Environment: "dev"}); err == nil {
		t.Fatal("inspectPublicationOperation() error = nil, want environment mismatch")
	}
	if _, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID, Site: "other"}); err == nil {
		t.Fatal("inspectPublicationOperation() error = nil, want site mismatch")
	}
}

func TestInspectPublicationOperationPreservesSubmissionFailureWhenAcceptedItemSucceeds(t *testing.T) {
	operationDirectory, receiptDirectory := t.TempDir(), t.TempDir()
	operationStore := operationrun.Store{Directory: operationDirectory}
	record, err := operationStore.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	now := time.Now().UTC()
	receiptStore := jobmonitor.Store{Directory: receiptDirectory}
	receipt := jobmonitor.Receipt{
		Version:         1,
		Operation:       "workbook.publish",
		Environment:     "dev",
		Server:          "https://tableau.example",
		Site:            "site",
		SiteID:          "site-id",
		CoordinationKey: "opaque-key",
		AcceptedAt:      now,
		Observation:     value.JobStatus{ID: "job-1", Type: "PublishWorkbook", Status: "succeeded", ResourceID: "wb-1", CheckedAt: now},
	}
	receiptPath, err := receiptStore.Save(context.Background(), receipt)
	if err != nil {
		t.Fatalf("Save() receipt error = %v", err)
	}
	missing := filepath.Join(receiptDirectory, "lost.json")
	snapshot := json.RawMessage(`{"status":"partial_failure","items":[{"status":"failed","selector":"bad-item"},{"status":"succeeded","receipt_path":"` + filepath.ToSlash(missing) + `","workbook_luid":"wb-retained"},{"status":"pending","receipt_path":"` + filepath.ToSlash(receiptPath) + `"}]}`)
	if _, err := operationStore.Update(record.ID, func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseRemotePending
		record.ReceiptPaths = []string{receiptPath, missing}
		record.FullResult = json.RawMessage(`{"error":{"id":"publication.failed"},"output":` + string(snapshot) + `}`)
		record.CompactResult = record.FullResult
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	runtime := &runtimeDependencies{operationDirectory: operationDirectory, jobDirectory: receiptDirectory}
	result, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil {
		t.Fatalf("inspectPublicationOperation() error = %v", err)
	}
	if result.Operation == nil || result.Operation.Status != "partial_failure" {
		t.Fatalf("mixed operation view = %#v", result.Operation)
	}
	saved, err := operationStore.Read(record.ID)
	if err != nil {
		t.Fatalf("Read() reconciled record error = %v", err)
	}
	if saved.Phase != operationrun.PhaseFailed || !publicationHasFailure(saved.FullResult) {
		t.Fatalf("reconciled record = %#v", saved)
	}
	var decoded map[string]any
	if err := json.Unmarshal(saved.FullResult, &decoded); err != nil {
		t.Fatalf("decode reconciled result: %v", err)
	}
	output, ok := decoded["output"].(map[string]any)
	if !ok || output["status"] != "partial_failure" || output["succeeded"] != float64(2) || output["failed"] != float64(1) {
		t.Fatalf("mixed batch output = %#v", decoded)
	}
	items, ok := output["items"].([]any)
	if !ok || len(items) != 3 || items[0].(map[string]any)["status"] != "failed" || items[1].(map[string]any)["workbook_luid"] != "wb-retained" || items[1].(map[string]any)["status"] != "succeeded" || items[2].(map[string]any)["status"] != "succeeded" {
		t.Fatalf("reconciled item states = %#v", output["items"])
	}
}

func TestInspectPublicationOperationReconcilesNestedJobIdentity(t *testing.T) {
	operationDirectory, receiptDirectory := t.TempDir(), t.TempDir()
	operationStore := operationrun.Store{Directory: operationDirectory}
	record, err := operationStore.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	now := time.Now().UTC()
	receiptStore := jobmonitor.Store{Directory: receiptDirectory}
	receipt := jobmonitor.Receipt{
		Version: 1, Operation: "workbook.publish", Environment: "dev", Server: "https://tableau.example", Site: "site", SiteID: "site-id",
		CoordinationKey: "opaque-key", AcceptedAt: now,
		Observation: value.JobStatus{ID: "job-1", Type: "PublishWorkbook", Status: "succeeded", ResourceID: "wb-1", CheckedAt: now},
	}
	receiptPath, err := receiptStore.Save(context.Background(), receipt)
	if err != nil {
		t.Fatalf("Save() receipt error = %v", err)
	}
	snapshot := json.RawMessage(`{"operation":"workbook.publish","status":"pending","items":[{"status":"pending","result":{"status":"pending","result":{"status":"pending","tableau_job_id":"job-1"}}}]}`)
	if _, err := operationStore.Update(record.ID, func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseRemotePending
		record.ReceiptPaths = []string{receiptPath}
		record.CompactResult, record.FullResult = snapshot, snapshot
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	runtime := &runtimeDependencies{operationDirectory: operationDirectory, jobDirectory: receiptDirectory}
	result, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil {
		t.Fatalf("inspectPublicationOperation() error = %v", err)
	}
	if result.Operation == nil || result.Operation.Status != "succeeded" {
		t.Fatalf("nested operation view = %#v", result.Operation)
	}
	saved, err := operationStore.Read(record.ID)
	if err != nil {
		t.Fatalf("Read() reconciled record error = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(saved.FullResult, &decoded); err != nil {
		t.Fatalf("decode reconciled result: %v", err)
	}
	items := decoded["items"].([]any)
	outer := items[0].(map[string]any)
	inner := outer["result"].(map[string]any)
	terminal := inner["result"].(map[string]any)
	if outer["status"] != "succeeded" || inner["status"] != "succeeded" || terminal["status"] != "succeeded" || terminal["workbook_luid"] != "wb-1" {
		t.Fatalf("nested reconciled result = %#v", decoded)
	}
}

func TestInspectPublicationOperationPersistsPartialReceiptProgress(t *testing.T) {
	operationDirectory, receiptDirectory := t.TempDir(), t.TempDir()
	operationStore := operationrun.Store{Directory: operationDirectory}
	record, err := operationStore.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	now := time.Now().UTC()
	receiptStore := jobmonitor.Store{Directory: receiptDirectory}
	receipt := jobmonitor.Receipt{
		Version: 1, Operation: "workbook.publish", Environment: "dev", Server: "https://tableau.example", Site: "site", SiteID: "site-id",
		CoordinationKey: "opaque-key", AcceptedAt: now,
		Observation: value.JobStatus{ID: "job-1", Type: "PublishWorkbook", Status: "succeeded", ResourceID: "wb-1", CheckedAt: now},
	}
	receiptPath, err := receiptStore.Save(context.Background(), receipt)
	if err != nil {
		t.Fatalf("Save() receipt error = %v", err)
	}
	missingPath := filepath.Join(receiptDirectory, "not-yet-written.json")
	snapshot := json.RawMessage(`{"operation":"workbook.publish","status":"pending","items":[{"status":"pending","receipt_path":"` + filepath.ToSlash(receiptPath) + `"},{"status":"pending","receipt_path":"` + filepath.ToSlash(missingPath) + `"}]}`)
	if _, err := operationStore.Update(record.ID, func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseRemotePending
		record.ReceiptPaths = []string{receiptPath, missingPath}
		record.CompactResult, record.FullResult = snapshot, snapshot
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	runtime := &runtimeDependencies{operationDirectory: operationDirectory, jobDirectory: receiptDirectory}
	if _, err := runtime.inspectPublicationOperation(context.Background(), jobactions.InspectInput{OperationID: record.ID}); err != nil {
		t.Fatalf("inspectPublicationOperation() error = %v", err)
	}
	saved, err := operationStore.Read(record.ID)
	if err != nil {
		t.Fatalf("Read() reconciled record error = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(saved.FullResult, &decoded); err != nil {
		t.Fatalf("decode reconciled result: %v", err)
	}
	items := decoded["items"].([]any)
	if items[0].(map[string]any)["status"] != "succeeded" || decoded["status"] != "pending" {
		t.Fatalf("partial reconciled result = %#v", decoded)
	}
	if saved.Phase != operationrun.PhaseRemotePending || !saved.FinishedAt.IsZero() {
		t.Fatalf("partial reconciled record = %#v", saved)
	}

	if _, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID}); err != nil {
		t.Fatal(err)
	}
	if current, err := operationStore.Read(record.ID); err != nil || current.Version != saved.Version {
		t.Fatalf("unchanged partial progress revision = %d, want %d, err = %v", current.Version, saved.Version, err)
	}
}

func TestInspectPublicationOperationPreservesNewerRevision(t *testing.T) {
	store := operationrun.Store{Directory: t.TempDir()}
	initial, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := store.Update(initial.ID, func(current *operationrun.Record) error {
		current.Phase = operationrun.PhaseRemotePending
		current.ReceiptPaths = []string{"a.json"}
		current.FullResult = json.RawMessage(`{"status":"pending","result":{"receipt_path":"a.json","status":"pending"}}`)
		current.CompactResult = current.FullResult
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &runtimeDependencies{operationDirectory: store.Directory}
	confirmed, warnings := runtime.reconcilePublicationReceipts(t.Context(), pending, []jobactions.OperationItem{{ReceiptPath: "a.json", Status: "succeeded", ResourceID: "wb-new", Verification: "confirmed"}})
	if confirmed == nil || len(warnings) != 0 {
		t.Fatalf("confirmation = %#v, warnings = %v", confirmed, warnings)
	}
	_, warnings = runtime.reconcilePublicationReceipts(t.Context(), pending, []jobactions.OperationItem{{ReceiptPath: "a.json", Status: "running"}})
	saved, err := store.Read(initial.ID)
	if err != nil || len(warnings) == 0 || saved.Version != confirmed.Version || string(saved.FullResult) != string(confirmed.FullResult) {
		t.Fatalf("stale inspection changed the operation: %#v warnings=%v err=%v", saved, warnings, err)
	}
}

func TestResolveReceiptItemRequiresExactSynchronousFlowSuccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*jobmonitor.Receipt)
	}{
		{"missing ID", func(r *jobmonitor.Receipt) { r.Observation.ResourceID = "" }},
		{"missing project", func(r *jobmonitor.Receipt) { r.ProjectID = "" }},
		{"missing name", func(r *jobmonitor.Receipt) { r.Name = "" }},
		{"unknown outcome", func(r *jobmonitor.Receipt) { r.Observation.Status = "unknown" }},
		{"job", func(r *jobmonitor.Receipt) { r.Observation.ID = "job-1" }},
		{"mismatch", func(r *jobmonitor.Receipt) { r.Verification = "destination_mismatch" }},
		{"workbook", func(r *jobmonitor.Receipt) { r.Operation = "workbook.publish" }},
		{"datasource", func(r *jobmonitor.Receipt) { r.Operation = "datasource.publish" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := jobmonitor.Receipt{
				Operation: "flow.publish", Name: "Native", ProjectID: "project-1",
				Observation: value.JobStatus{Status: "succeeded", ResourceID: "created-1"},
			}
			tc.change(&receipt)
			runtime := &runtimeDependencies{configPath: filepath.Join(t.TempDir(), "missing.yml")}
			item := jobactions.OperationItem{ResourceID: receipt.Observation.ResourceID}
			for range 2 {
				item, receipt, _ = runtime.resolveReceiptItem(t.Context(), item, receipt, nil, nil)
				if item.Verification == "confirmed" || receipt.Verification == "confirmed" {
					t.Fatalf("unexpected local confirmation: %#v", item)
				}
			}
		})
	}
}

func TestInspectPublicationOperationKeepsUnresolvedBatchAfterSnapshotFailure(t *testing.T) {
	store := operationrun.Store{Directory: t.TempDir()}
	// The request fits alongside either bounded batch snapshot, but not both.
	record, err := store.Create(operationrun.Request{
		Operation: "workbook.publish",
		BatchData: json.RawMessage(`[{"file":"` + strings.Repeat("x", int(operationrun.MaxRecordBytes)/2) + `"}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	receipts := jobmonitor.Store{Directory: t.TempDir()}
	path, err := receipts.Save(t.Context(), jobmonitor.Receipt{
		Version: 1, ReceiptID: "accepted", Operation: record.Operation, Environment: "dev", AcceptedAt: time.Now().UTC(),
		Observation: value.JobStatus{Status: "succeeded", ResourceID: "published"}, Verification: "confirmed",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(record.ID, func(current *operationrun.Record) error {
		current.Phase = operationrun.PhaseRemotePending
		current.ExitCode = new(1)
		current.FinishedAt = time.Now().UTC()
		current.ReceiptPaths = []string{path}
		current.LiveResults = json.RawMessage(`{"status":"partial_failure","failed":1,"pending":2,"items":[{"status":"failed","error":"` + strings.Repeat("x", int(operationrun.MaxRecordBytes)/4) + `"},{"status":"running"},{"status":"pending","receipt_path":"` + filepath.ToSlash(path) + `"}]}`)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := runtimeDependencies{operationDirectory: store.Directory, jobDirectory: receipts.Directory}
	for range 2 {
		result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) > 0 {
			t.Fatalf("reconciliation warnings: %v", result.Warnings)
		}
		view := result.Operation
		if view.Phase != string(operationrun.PhaseRemotePending) || view.CheckStatus == "" || view.ExitCode == nil || *view.ExitCode != 1 {
			t.Fatalf("lost unresolved work: phase=%s check_status=%q exit=%v", view.Phase, view.CheckStatus, view.ExitCode)
		}
		for _, snapshot := range []any{view.Snapshot, view.FullSnapshot} {
			batch := snapshot.(map[string]any)
			if batch["status"] != "partial_failure" || batch["succeeded"] != float64(1) || batch["pending"] != float64(1) || batch["failed"] != float64(1) {
				t.Fatalf("incorrect reconciled batch: status=%v succeeded=%v pending=%v failed=%v", batch["status"], batch["succeeded"], batch["pending"], batch["failed"])
			}
		}
	}
}

func TestInspectUnknownSynchronousPublicationPreservesReturnedFields(t *testing.T) {
	for _, tc := range []struct{ id, fields string }{
		{"returned-id", `,"workbook_luid":"returned-id","workbook_name":"returned","project_luid":"actual"`},
		{"returned-id", `,"workbook_luid":"returned-id"`},
		{"", ""},
	} {
		store := operationrun.Store{Directory: t.TempDir()}
		record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
		if err != nil {
			t.Fatal(err)
		}
		receipts := jobmonitor.Store{Directory: t.TempDir()}
		path, err := receipts.Save(t.Context(), jobmonitor.Receipt{
			Version: 1, ReceiptID: "uncertain", Operation: record.Operation, Environment: "dev", AcceptedAt: time.Now().UTC(),
			Name: "requested", ProjectID: "target", Observation: value.JobStatus{Status: "unknown", ResourceID: tc.id},
		})
		if err != nil {
			t.Fatal(err)
		}
		data := json.RawMessage(`{"result":{"status":"unknown","receipt_path":"` + filepath.ToSlash(path) + `"` + tc.fields + `}}`)
		_, err = store.Update(record.ID, func(current *operationrun.Record) error {
			current.Phase = operationrun.PhaseFailed
			current.ExitCode = new(1)
			current.ReceiptPaths = []string{path}
			current.CompactResult, current.FullResult = data, data
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		runtime := runtimeDependencies{operationDirectory: store.Directory, jobDirectory: receipts.Directory}
		result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
		if result.Operation.Status != "failed" || len(result.Operation.Items) != 1 || result.Operation.Items[0].Status != "unknown" {
			t.Errorf("operation status = %s, items = %+v", result.Operation.Status, result.Operation.Items)
		}
		var original map[string]any
		if err := json.Unmarshal(data, &original); err != nil {
			t.Fatal(err)
		}
		got := result.Operation.FullSnapshot.(map[string]any)["result"]
		if !reflect.DeepEqual(got, original["result"]) {
			t.Errorf("inspected result = %v, want %v", got, original["result"])
		}
	}
}

func TestInspectPublicationOperationShowsReceiptsMissingFromProgress(t *testing.T) {
	store := operationrun.Store{Directory: t.TempDir()}
	record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatal(err)
	}
	receipts := jobmonitor.Store{Directory: t.TempDir()}
	for _, id := range []string{"later", "earlier"} {
		path, err := receipts.Save(t.Context(), jobmonitor.Receipt{
			Version: 1, ReceiptID: id, Operation: record.Operation, Environment: "dev", AcceptedAt: time.Now().UTC(),
			Observation: value.JobStatus{Status: "succeeded", ResourceID: id}, Verification: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		record.ReceiptPaths = append(record.ReceiptPaths, path)
	}
	// Neither final projection fit. The last progress update links only one receipt.
	_, err = store.Update(record.ID, func(current *operationrun.Record) error {
		current.Phase = operationrun.PhaseRemotePending
		current.ExitCode = new(1)
		current.FinishedAt = time.Now().UTC()
		current.ReceiptPaths = record.ReceiptPaths
		current.LiveResults = json.RawMessage(`{"status":"running","total":3,"pending":3,"items":[{"status":"pending","result":{"receipt_path":"` + filepath.ToSlash(record.ReceiptPaths[1]) + `"}},{"status":"running"},{"status":"running"}]}`)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	options := Options{OperationDirectory: store.Directory, JobDirectory: receipts.Directory, ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
	for _, flags := range [][]string{nil, {"--full"}} {
		result := inspectPublicationOperationThroughCLI(t, record.ID, options, flags...)
		jobs, _ := result["accepted_jobs"].([]any)
		if len(jobs) != 1 || result["status"] != "pending" || result["pending"] != float64(2) || result["succeeded"] != float64(1) {
			t.Fatalf("lost receipt or incorrectly assigned a batch row: %#v", result)
		}
		job := jobs[0].(map[string]any)
		if job["status"] != "succeeded" || job["workbook_luid"] != "later" || job["verification"] != "confirmed" || (job["receipt_path"] != nil) != (len(flags) > 0) {
			t.Fatalf("incorrect accepted job: %#v", job)
		}
	}
}

func TestInspectPublicationOperationFinishesBetweenReadAndLeaseCheck(t *testing.T) {
	store := operationrun.Store{Directory: t.TempDir()}
	record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatal(err)
	}
	lease, running, err := store.Lease(record.ID, 789)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lease.Update(func(record *operationrun.Record) error {
		record.Phase = operationrun.PhaseCompleted
		record.FinishedAt = time.Now().UTC()
		record.ExitCode = new(0)
		record.CompactResult = json.RawMessage(`{"workbook_luid":"wb-new"}`)
		return nil
	})
	if releaseErr := lease.Release(); releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatal(err)
	}

	runtime := &runtimeDependencies{operationDirectory: store.Directory, jobDirectory: t.TempDir()}
	input := jobactions.InspectInput{OperationID: record.ID}
	result, err := runtime.inspectPublicationRecord(t.Context(), input, store, running)
	if err != nil {
		t.Fatal(err)
	}
	view := result.Operation
	if view.Alive || view.Status != "succeeded" || view.Snapshot.(map[string]any)["workbook_luid"] != "wb-new" {
		t.Fatalf("completed operation = %#v", view)
	}
}
