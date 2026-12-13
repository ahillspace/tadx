package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/operationrun"
)

func TestPublicationWorkerDefaultWaitsForPublishedWorkbook(t *testing.T) {
	var writes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
			_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
			writes.Add(1)
			if r.URL.Query().Has("asJob") {
				t.Errorf("publish query = %s, want no Tableau job", r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><workbook id="workbook-default" name="Default"><project id="project-1" name="Analytics"/></workbook></tsResponse>`)
		default:
			t.Errorf("unexpected Tableau request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	runtime, _ := datasourceLifecycleRuntime(t, server)
	file := filepath.Join(t.TempDir(), "Default.twb")
	if err := os.WriteFile(file, []byte("<workbook/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := publicationWorkerTestOptions(runtime.configPath, server, t)
	done := make(chan int, 1)
	options.WorkerLauncher = func(ctx context.Context, directory, id string) error {
		return launchInProcessPublicationWorkerTest(ctx, directory, id, options, done)
	}

	var output strings.Builder
	if exit := Run(t.Context(), []string{"content", "workbook", "publish", "--file", file, "--environment", "production", "--project-id", "project-1", "--json"}, &output, options); exit != 0 {
		t.Fatalf("default wait exit=%d output=%s", exit, output.String())
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(output.String()), &result); err != nil {
		t.Fatalf("default wait output is not JSON: %v\n%s", err, output.String())
	}
	operationID, _ := result["operation_id"].(string)
	if operationID == "" || result["status"] != "succeeded" {
		t.Fatalf("default wait result = %#v", result)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("default wait worker exit=%d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("default wait worker did not finish")
	}
	if writes.Load() != 1 {
		t.Fatalf("writes=%d, want one publish", writes.Load())
	}
	record, err := (operationrun.Store{Directory: options.OperationDirectory}).Read(operationID)
	if err != nil || record.Phase != operationrun.PhaseCompleted || record.ExitCode == nil || *record.ExitCode != 0 || !strings.Contains(string(record.FullResult), "workbook-default") {
		t.Fatalf("default wait record=%+v err=%v", record, err)
	}
}

func TestPublicationWorkerRepeatedIDBatchPersistsMixedOutcomesUnderOneOperation(t *testing.T) {
	var writes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
			_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
			writes.Add(1)
			body, _ := io.ReadAll(r.Body)
			// Items run in parallel, so the rejected item is chosen by name.
			if strings.Contains(string(body), `name="First"`) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `<tsResponse><error code="400000"><summary>forced batch failure</summary><detail>first item rejected</detail></error></tsResponse>`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><workbook id="workbook-second" name="Second"><project id="project-1" name="Analytics"/></workbook></tsResponse>`)
		default:
			t.Errorf("unexpected Tableau request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	runtime, workspace := datasourceLifecycleRuntime(t, server)
	manager := artifact.NewWorkbookManager(nil)
	for _, item := range []struct{ id, name string }{{"source-a", "First"}, {"source-b", "Second"}} {
		if _, err := manager.Pull(t.Context(), artifact.WorkbookPull{
			Workspace:   workspace,
			Filename:    item.name + ".twb",
			PayloadPath: PayloadFile(t, []byte("<workbook/>")),
			Metadata: artifact.WorkbookMetadata{
				Kind: "workbook", Name: item.name, TableauID: item.id,
				SourceServerOrigin: server.URL, SourceSiteLUID: "site-1",
				SourceEnvironment: "production", SourceSite: "team-site",
				SourceProjectID: "project-1", SourceProjectName: "Analytics",
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	options := publicationWorkerTestOptions(runtime.configPath, server, t)
	done := make(chan int, 1)
	options.WorkerLauncher = func(ctx context.Context, directory, id string) error {
		return launchInProcessPublicationWorkerTest(ctx, directory, id, options, done)
	}

	args := []string{"content", "workbook", "publish", "--workspace", "analytics", "--environment", "production", "--project-id", "project-1", "--id", "source-a", "--id", "source-b", "--overwrite", "--no-wait", "--json"}
	var output strings.Builder
	if exit := Run(t.Context(), args, &output, options); exit != 0 {
		t.Fatalf("batch no-wait exit=%d output=%s", exit, output.String())
	}
	var receipt struct {
		ID string `json:"operation_id"`
	}
	if err := json.Unmarshal([]byte(output.String()), &receipt); err != nil || receipt.ID == "" {
		t.Fatalf("batch receipt=%s err=%v", output.String(), err)
	}
	select {
	case code := <-done:
		if code == 0 {
			t.Fatal("mixed failure batch unexpectedly succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mixed failure batch worker did not finish")
	}
	if writes.Load() != 2 {
		t.Fatalf("writes=%d, want two submissions", writes.Load())
	}
	record, err := (operationrun.Store{Directory: options.OperationDirectory}).Read(receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Phase != operationrun.PhaseFailed || record.ExitCode == nil || *record.ExitCode == 0 {
		t.Fatalf("mixed batch record=%+v", record)
	}
	if len(record.LiveResults) != 0 {
		t.Error("final batch retained superseded progress")
	}
	var aggregate map[string]any
	if err := json.Unmarshal(record.FullResult, &aggregate); err != nil {
		t.Fatalf("full result is not JSON: %v\n%s", err, record.FullResult)
	}
	if aggregate["status"] != "partial_failure" || aggregate["failed"] != float64(1) || aggregate["succeeded"] != float64(1) {
		t.Fatalf("aggregate=%#v, want one mixed operation", aggregate)
	}
	if strings.Contains(string(record.FullResult), "operation_id") {
		t.Fatalf("per-item aggregate invented another operation identity: %s", record.FullResult)
	}
	if len(operationJSONFiles(t, options.OperationDirectory)) != 1 {
		t.Fatalf("operation files = %v, want one operation record", operationJSONFiles(t, options.OperationDirectory))
	}
}

func TestPublicationWorkerCutoffStopsForegroundWaitWithoutCancellingHeldSubmission(t *testing.T) {
	submissionStarted := make(chan struct{})
	releaseSubmission := make(chan struct{})
	var writes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
			_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
			writes.Add(1)
			close(submissionStarted)
			<-releaseSubmission
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><workbook id="workbook-cutoff" name="Cutoff"><project id="project-1" name="Analytics"/></workbook></tsResponse>`)
		default:
			t.Errorf("unexpected Tableau request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	runtime, _ := datasourceLifecycleRuntime(t, server)
	file := filepath.Join(t.TempDir(), "Cutoff.twb")
	if err := os.WriteFile(file, []byte("<workbook/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := publicationWorkerTestOptions(runtime.configPath, server, t)
	done := make(chan int, 1)
	options.WorkerLauncher = func(ctx context.Context, directory, id string) error {
		store := operationrun.Store{Directory: directory}
		if _, err := store.Update(id, func(record *operationrun.Record) error {
			record.RequestedAt = time.Now().UTC().Add(-publicationWaitLimit - time.Second)
			return nil
		}); err != nil {
			return err
		}
		return launchInProcessPublicationWorkerTest(ctx, directory, id, options, done)
	}

	type runResult struct {
		code   int
		output string
	}
	results := make(chan runResult, 1)
	go func() {
		var output strings.Builder
		results <- runResult{code: Run(t.Context(), []string{"content", "workbook", "publish", "--file", file, "--environment", "production", "--project-id", "project-1", "--json"}, &output, options), output: output.String()}
	}()
	select {
	case <-submissionStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not reach the held submission")
	}
	var result runResult
	select {
	case result = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("foreground wait did not stop at the shared cutoff")
	}
	if result.code != 0 {
		t.Fatalf("cutoff exit=%d output=%s", result.code, result.output)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(result.output), &receipt); err != nil {
		t.Fatalf("cutoff output is not JSON: %v\n%s", err, result.output)
	}
	operationID, _ := receipt["operation_id"].(string)
	if operationID == "" || receipt["waiting_stopped"] != true || !strings.Contains(fmt.Sprint(receipt["check_status"]), "job inspect --operation-id "+operationID) {
		t.Fatalf("cutoff receipt=%#v", receipt)
	}
	close(releaseSubmission)
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("cutoff worker exit=%d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cutoff worker did not finish after submission release")
	}
	if writes.Load() != 1 {
		t.Fatalf("writes=%d, want one held submission", writes.Load())
	}
	record, err := (operationrun.Store{Directory: options.OperationDirectory}).Read(operationID)
	if err != nil || record.Phase != operationrun.PhaseCompleted || record.FinishedAt.IsZero() || !strings.Contains(string(record.FullResult), "workbook-cutoff") {
		t.Fatalf("cutoff record=%+v err=%v", record, err)
	}
}

func publicationWorkerTestOptions(configPath string, server *httptest.Server, t *testing.T) Options {
	t.Helper()
	return withSiteMutationConsent(t, Options{
		ConfigPath: configPath,
		HTTPClient: server.Client(),

		PublicationWorkers: true,
		OperationDirectory: t.TempDir(),
		JobDirectory:       t.TempDir(),
		Stderr:             io.Discard,
	}, true)
}

func operationJSONFiles(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".json" && strings.Contains(entry.Name(), "-") && !strings.HasSuffix(entry.Name(), ".control.json") {
			files = append(files, fmt.Sprintf("%s/%s", directory, entry.Name()))
		}
	}
	return files
}

func TestPublicationWorkerKeepsBatchSourceWhenFileChangesDuringPreparation(t *testing.T) {
	dir := t.TempDir()
	original, replacement := filepath.Join(dir, "Original.twb"), filepath.Join(dir, "Replacement.twb")
	for path, data := range map[string]string{original: "<workbook><!--original--></workbook>", replacement: "<workbook><!--replacement--></workbook>"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "batch.json")
	writeBatch := func(source string) error {
		data, err := json.Marshal(map[string]any{"items": []map[string]string{{"file": source, "name": "Destination"}}})
		if err != nil {
			return err
		}
		return os.WriteFile(path, data, 0600)
	}
	if err := writeBatch(original); err != nil {
		t.Fatal(err)
	}
	var edited atomic.Bool
	var writes atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(w, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			if edited.CompareAndSwap(false, true) {
				if err := writeBatch(replacement); err != nil {
					t.Error(err)
				}
			}
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
			_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
			writes.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), "<!--original-->") || !strings.Contains(string(body), `name="Destination"`) {
				t.Errorf("expected original workbook at prepared destination, got %s (error %v)", body, err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><workbook id="created" name="Destination"><project id="project-1" name="Finance"/></workbook></tsResponse>`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	runtime, _ := datasourceLifecycleRuntime(t, server)
	options := publicationWorkerTestOptions(runtime.configPath, server, t)
	done := make(chan int, 1)
	options.WorkerLauncher = func(ctx context.Context, directory, id string) error {
		return launchInProcessPublicationWorkerTest(ctx, directory, id, options, done)
	}
	var output strings.Builder
	args := []string{"content", "workbook", "publish", "--environment", "production", "--project-id", "project-1", "--batch-file", path, "--json"}
	if exit := Run(t.Context(), args, &output, options); exit != 0 || !edited.Load() || writes.Load() != 1 {
		t.Fatalf("exit=%d edited=%v writes=%d output=%s", exit, edited.Load(), writes.Load(), output.String())
	}
}
