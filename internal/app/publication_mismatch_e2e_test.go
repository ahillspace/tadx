package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jobactions "github.com/ahillspace/tadx/actions/job"
	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/jobmonitor"
	"github.com/ahillspace/tadx/internal/operationrun"
)

func TestPublicationWorkerMismatchSurvivesInspection(t *testing.T) {
	for _, tc := range []struct{ kind, extension, mode, name, project string }{
		{"datasource", "tds", "create", "Other", "project-1"},
		{"datasource", "tds", "create", "Sales", "project-2"},
		{"datasource", "hyper", "replace", "Sales", "project-1"},
		{"workbook", "twb", "create", "Other", "project-2"},
		{"workbook", "twb", "create", "Other", ""},
		{"workbook", "twb", "create", "", "project-2"},
	} {
		t.Run(tc.kind+"-"+tc.mode+"-"+tc.name+"-"+tc.project, func(t *testing.T) {
			var posts, requests atomic.Int32
			endpoint := "/" + tc.kind + "s"
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case strings.HasSuffix(r.URL.Path, "/projects"):
					_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/><project id="project-2" name="Other" topLevelProject="true"/></projects></tsResponse>`)
				case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
					_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, endpoint):
					if tc.mode == "replace" {
						_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><datasources><datasource id="original" name="Sales"><project id="project-1" name="Analytics"/><owner id="owner"/></datasource></datasources></tsResponse>`)
						return
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><%s/></tsResponse>`, tc.kind+"s")
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, endpoint):
					posts.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "publish-request")
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `<tsResponse><%s id="created" name="%s"><project id="%s"/></%s></tsResponse>`, tc.kind, tc.name, tc.project, tc.kind)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, endpoint+"/created"):
					if tc.mode == "replace" {
						_, _ = io.WriteString(w, `<tsResponse><datasource id="created" name="Sales"><project id="project-1" name="Analytics"/><owner id="owner"/></datasource></tsResponse>`)
						return
					}
					http.Error(w, "unavailable", http.StatusForbidden)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runtime, _ := datasourceLifecycleRuntime(t, server)
			opts := publicationWorkerTestOptions(runtime.configPath, server, t)
			done := make(chan int, 1)
			opts.WorkerLauncher = func(ctx context.Context, dir, id string) error {
				return launchInProcessPublicationWorkerTest(ctx, dir, id, opts, done)
			}
			file := filepath.Join(t.TempDir(), "Sales."+tc.extension)
			if err := os.WriteFile(file, []byte("<"+tc.kind+"/>"), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"content", tc.kind, "publish", "--file", file, "--environment", "production", "--project-id", "project-1", "--no-wait", "--json"}
			if tc.kind == "datasource" {
				args = append(args, "--"+tc.mode)
			}
			var out strings.Builder
			if exit := Run(t.Context(), args, &out, opts); exit != 0 {
				t.Fatalf("exit=%d %s", exit, out.String())
			}
			id := operationIDFromOutput(t, out.String())
			select {
			case code := <-done:
				if code != 1 {
					t.Fatalf("worker exit=%d", code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("worker timed out")
			}
			before := requests.Load()
			check := func(item map[string]any) {
				t.Helper()
				name, hasName := item[tc.kind+"_name"]
				project, hasProject := item["project_luid"]
				if item["status"] != "succeeded" || item["verification"] != "destination_mismatch" || item[tc.kind+"_luid"] != "created" ||
					hasName != (tc.name != "") || (hasName && name != tc.name) ||
					hasProject != (tc.project != "") || (hasProject && project != tc.project) {
					t.Errorf("lost returned identity: %v", item)
				}
			}
			store := jobmonitor.Store{Directory: opts.JobDirectory}
			inspect := func(flags ...string) jobmonitor.Receipt {
				t.Helper()
				inspected := inspectPublicationOperationThroughCLI(t, id, opts, flags...)
				if inspected["status"] != "failed" {
					t.Fatalf("inspection=%v", inspected)
				}
				check(publicationStatusItems(t, inspected)[0])
				output := inspected["output"].(map[string]any)
				check(output["result"].(map[string]any))
				if len(flags) > 0 {
					plan := output["plan"].(map[string]any)
					target := plan["target"].(map[string]any)
					if plan[tc.kind+"_name"] != "Sales" || target["project_luid"] != "project-1" || (tc.mode == "replace" && target["existing_datasource_luid"] != "original") {
						t.Fatalf("lost planned target: %v", plan)
					}
				}
				record, err := (operationrun.Store{Directory: opts.OperationDirectory}).Read(id)
				if err != nil || record.Phase != operationrun.PhaseFailed || len(record.ReceiptPaths) != 1 {
					t.Fatalf("record=%+v err=%v", record, err)
				}
				for _, data := range []json.RawMessage{record.FullResult, record.CompactResult} {
					var captured struct {
						Output struct{ Result map[string]any }
					}
					if err := json.Unmarshal(data, &captured); err != nil {
						t.Fatal(err)
					}
					check(captured.Output.Result)
				}
				receipt, err := store.ReadPath(record.ReceiptPaths[0])
				if err != nil || receipt.Name != "Sales" || receipt.ProjectID != "project-1" ||
					receipt.Verification != "destination_mismatch" || receipt.Observation.RequestID != "publish-request" || receipt.Observation.ResourceID != "created" {
					t.Fatalf("receipt=%+v err=%v", receipt, err)
				}
				return receipt
			}
			checkReceipt := func(receipt jobmonitor.Receipt) {
				t.Helper()
				if receipt.Returned == nil || receipt.Returned.Name != tc.name || receipt.Returned.ProjectID != tc.project {
					t.Fatalf("returned destination=%+v", receipt.Returned)
				}
			}
			checkReceipt(inspect("--full"))
			receipt := inspect()
			checkReceipt(receipt)
			// Legacy receipts rely on the retained worker result for returned fields.
			receipt.Returned = nil
			if _, err := store.Save(t.Context(), receipt); err != nil {
				t.Fatal(err)
			}
			inspect("--full")
			inspect()
			if posts.Load() != 1 || requests.Load() != before {
				t.Errorf("posts=%d additional requests=%d", posts.Load(), requests.Load()-before)
			}
		})
	}
}

func TestPublicationInspectionRecoversOnlyIncompleteWorkbookInMixedBatch(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { checkMixedWorkbookRecovery(t, nil) })
	t.Run("current", func(t *testing.T) { checkMixedWorkbookRecovery(t, &jobmonitor.ReturnedDestination{}) })
	t.Run("matching name", func(t *testing.T) { checkMixedWorkbookRecovery(t, &jobmonitor.ReturnedDestination{Name: "Sales"}) })
	t.Run("matching project", func(t *testing.T) {
		checkMixedWorkbookRecovery(t, &jobmonitor.ReturnedDestination{ProjectID: "project-1"})
	})
}

func checkMixedWorkbookRecovery(t *testing.T, returned *jobmonitor.ReturnedDestination) {
	t.Helper()
	fixture := newPublicationStatusFixture(t, publicationStatusFixtureOptions{})
	runtime, _ := datasourceLifecycleRuntime(t, fixture.server)
	runtime.operationDirectory = t.TempDir()
	store := operationrun.Store{Directory: runtime.operationDirectory}
	record, err := store.Create(operationrun.Request{Operation: "workbook.publish"})
	if err != nil {
		t.Fatal(err)
	}
	receipts := jobmonitor.Store{Directory: runtime.jobDirectory}
	save := func(id, verification string, returned *jobmonitor.ReturnedDestination) string {
		t.Helper()
		receipt := jobmonitor.Receipt{Version: 1, ReceiptID: id, Operation: record.Operation, AcceptedAt: time.Now().UTC(),
			Environment: "production", Site: "team-site", SiteID: "site-1", Server: fixture.server.URL, Name: "Sales", ProjectID: "project-1",
			Verification: verification, Returned: returned}
		receipt.Observation.Status, receipt.Observation.ResourceID = "succeeded", id
		path, err := receipts.Save(t.Context(), receipt)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(path)
	}
	// The older receipt has no returned fields. Its matching snapshot still
	// has them. The other workbook lacks a complete identity and needs a fresh read.
	conflict := save("wb-other", "destination_mismatch", nil)
	incomplete := save("wb-new", "destination_mismatch", returned)
	snapshot := json.RawMessage(fmt.Sprintf(`{"status":"partial_failure","items":[
 {"status":"failed","result":{"status":"succeeded","workbook_luid":"wb-other","workbook_name":"Other","project_luid":"project-other","verification":"destination_mismatch","receipt_path":%q}},
 {"status":"pending","result":{"status":"succeeded","workbook_luid":"wb-new","verification":"destination_mismatch","receipt_path":%q}}]}`, conflict, incomplete))
	_, err = store.Update(record.ID, func(current *operationrun.Record) error {
		current.Phase = operationrun.PhaseRemotePending
		current.ReceiptPaths = []string{incomplete, conflict}
		current.FullResult, current.CompactResult = snapshot, snapshot
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"destination_mismatch", "destination_unavailable", "confirmed", "confirmed"} {
		fixture.destinationUnavailable.Store(i == 1)
		fixture.mismatchedDestination.Store(i == 0)
		result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
		items := result.Operation.Items
		expected := jobmonitor.ReturnedDestination{Name: "Sales", ProjectID: "project-1"}
		if want != "confirmed" {
			expected = jobmonitor.ReturnedDestination{}
			if returned != nil {
				expected = *returned
			}
		}
		if result.Operation.Status != "partial_failure" || len(items) != 2 ||
			items[0].Verification != want || items[0].Name != expected.Name || items[0].Project != expected.ProjectID ||
			items[1].Verification != "destination_mismatch" || items[1].Name != "Other" || items[1].Project != "project-other" {
			t.Fatalf("inspection %d, want %s for incomplete response, got %+v", i, want, items)
		}
	}
	if fixture.destinationGets.Load() != 3 || fixture.publishes.Load() != 0 || fixture.jobGets.Load() != 0 {
		t.Fatalf("destination reads=%d publishes=%d job reads=%d", fixture.destinationGets.Load(), fixture.publishes.Load(), fixture.jobGets.Load())
	}
	// The operation update survived confirmation, but the receipt write failed.
	confirmed, err := store.Read(record.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.destinationUnavailable.Store(true)
	for _, stale := range []string{"destination_mismatch", "destination_unavailable"} {
		save("wb-new", stale, returned)
		result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
		item := result.Operation.Items[0]
		if item.Verification != "confirmed" || item.ResourceID != "wb-new" || item.Name != "Sales" || item.Project != "project-1" {
			t.Fatalf("stale %s receipt lost confirmed workbook: %+v", stale, item)
		}
		if current, err := store.Read(record.ID); err != nil || current.Version != confirmed.Version {
			t.Fatalf("revision=%d, want %d, err=%v", current.Version, confirmed.Version, err)
		}
	}
	fixture.destinationUnavailable.Store(false)
	fixture.mismatchedDestination.Store(true)
	result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil {
		t.Fatal(err)
	}
	if item := result.Operation.Items[0]; item.Verification != "destination_mismatch" {
		t.Fatalf("fresh conflict did not supersede earlier confirmation: %+v", item)
	}

	fixture.mismatchedDestination.Store(false)
	result, err = runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
	if err != nil || result.Operation.Items[0].Verification != "confirmed" {
		t.Fatalf("could not reconfirm workbook: %+v, err=%v", result, err)
	}
	for _, tc := range []struct{ response, want string }{
		{`<workbook id="wb-new"><project id="project-1"/></workbook>`, "confirmed"},
		{`<workbook id="wb-new" name="Other"><project id="unlisted"/></workbook>`, "destination_mismatch"},
		{`<workbook id="wb-new" name="Sales"><project id="project-1"/></workbook>`, "confirmed"},
		{`<workbook id="wb-new" name="Other"/>`, "destination_mismatch"},
	} {
		save("wb-new", "destination_unavailable", returned)
		fixture.destinationXML.Store("<tsResponse>" + tc.response + "</tsResponse>")
		result, err := runtime.inspectPublicationOperation(t.Context(), jobactions.InspectInput{OperationID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
		if item := result.Operation.Items[0]; item.Verification != tc.want {
			t.Fatalf("recheck %s, want %s, got %+v", tc.response, tc.want, item)
		}
	}
}

func TestWorkbookPublishIncompleteDestination(t *testing.T) {
	file := filepath.Join(t.TempDir(), "Sales.twb")
	if err := os.WriteFile(file, []byte("<workbook/>"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ label, response, name, project string }{
		{"missing project", `<workbook id="created" name="Sales"/>`, "Sales", ""},
		{"missing name", `<workbook id="created"><project id="project-1"/></workbook>`, "", "project-1"},
		{"missing both", `<workbook id="created"/>`, "", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var fixture publicationStatusFixture
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
					_, _ = io.WriteString(w, `{"errors":[],"warnings":[]}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
					fixture.publishes.Add(1)
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, "<tsResponse>%s</tsResponse>", tc.response)
				default:
					fixture.handle(w, r)
				}
			}))
			defer server.Close()
			runtime, _ := datasourceLifecycleRuntime(t, server)
			opts := withSiteMutationConsent(t, Options{ConfigPath: runtime.configPath, HTTPClient: server.Client(), JobDirectory: runtime.jobDirectory}, true)
			args := []string{"content", "workbook", "publish", "--file", file, "--environment", "production", "--project-id", "project-1", "--json", "--full"}
			var out strings.Builder
			if exit := Run(t.Context(), args, &out, opts); exit != 1 || fixture.publishes.Load() != 1 {
				t.Fatalf("exit=%d posts=%d output=%s", exit, fixture.publishes.Load(), out.String())
			}
			var got struct {
				Error struct {
					ID, Phase, Outcome string
					Retryable          *bool
				}
				Output workbookops.PublishOutput
			}
			if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
				t.Fatal(err)
			}
			result := got.Output.Result
			if got.Error.ID != "workbook.publish.destination_unavailable" || got.Error.Phase != "verification" || got.Error.Outcome != "confirmed" || got.Error.Retryable == nil || *got.Error.Retryable {
				t.Errorf("unexpected publish response: %s", out.String())
			}
			if result == nil || result.Status != "succeeded" || result.Verification != "destination_unavailable" || result.WorkbookLUID != "created" || result.WorkbookName != tc.name || result.ProjectLUID != tc.project {
				t.Fatalf("result = %+v", result)
			}
			receipt, err := (jobmonitor.Store{Directory: runtime.jobDirectory}).ReadPath(result.ReceiptPath)
			if err != nil || receipt.Verification != "destination_unavailable" || receipt.Observation.ResourceID != "created" || receipt.Returned == nil || receipt.Returned.Name != tc.name || receipt.Returned.ProjectID != tc.project {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
		})
	}
}
