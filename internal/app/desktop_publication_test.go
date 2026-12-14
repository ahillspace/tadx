package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/desktopdirectory"
	"github.com/ahillspace/tadx/internal/managedpolicy"
	"github.com/ahillspace/tadx/internal/operationrun"
)

func TestDesktopPublicationRenamesAndMapsAWorkbook(t *testing.T) {
	var launches int
	var changeOnLaunch bool
	var writes atomic.Int32
	var changed atomic.Bool
	var changeDuringUploadPreparation atomic.Bool
	var implicitAvailable atomic.Bool
	var uploaded atomic.Value
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/signin"):
			io.WriteString(w, `{"credentials":{"token":"fixture","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(r.URL.Path, "/projects"):
			io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
		case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
			if changeDuringUploadPreparation.Load() {
				changed.Store(true)
			}
			io.WriteString(w, `{"errors":[],"warnings":[]}`)
		case strings.HasSuffix(r.URL.Path, "/datasources/target-ds"):
			contentURL := "SalesTarget"
			if changed.Load() {
				contentURL = "SalesChanged"
			}
			fmt.Fprintf(w, `<tsResponse><datasource id="target-ds" name="Sales" contentUrl="%s"><project id="project-1" name="Analytics"/></datasource></tsResponse>`, contentURL)
		case strings.HasSuffix(r.URL.Path, "/datasources"):
			if strings.Contains(r.URL.Query().Get("filter"), "contentUrl") {
				if implicitAvailable.Load() {
					io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><datasources><datasource id="same-url" name="Sales" contentUrl="SalesOrigin"><project id="project-1" name="Analytics"/></datasource></datasources></tsResponse>`)
				} else {
					io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><datasources/></tsResponse>`)
				}
			} else if strings.Contains(r.URL.Query().Get("filter"), "name:eq:Sales") {
				io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><datasources><datasource id="target-ds" name="Sales" contentUrl="SalesTarget"><project id="project-1" name="Analytics"/></datasource></datasources></tsResponse>`)
			} else {
				io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><datasources/></tsResponse>`)
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
			if strings.Contains(r.URL.Query().Get("filter"), "Weekly copy") || strings.Contains(r.URL.Query().Get("filter"), "Weekly remapped") {
				io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
			} else {
				io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><workbooks><workbook id="existing" name="Weekly"><project id="project-1"/></workbook></workbooks></tsResponse>`)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
			writes.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			uploaded.Store(string(body))
			name := "Weekly copy"
			if strings.Contains(string(body), `name="Weekly remapped"`) {
				name = "Weekly remapped"
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `<tsResponse><workbook id="renamed" name="%s"><project id="project-1" name="Analytics"/></workbook></tsResponse>`, name)
		default:
			t.Errorf("unexpected fixture request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	runtime, workspace := datasourceLifecycleRuntime(t, server)
	opts := publicationWorkerTestOptions(runtime.configPath, server, t)
	done := make(chan int, 1)
	opts.WorkerLauncher = func(ctx context.Context, dir, id string) error {
		launches++
		if changeOnLaunch {
			changed.Store(true)
		}
		return launchInProcessPublicationWorkerTest(ctx, dir, id, opts, done)
	}
	const payload = `<workbook><datasources><datasource caption="sales (regional_table)" name="sqlproxy.1"><repository-location derived-from="https://example.test/t/source/datasources/SalesOrigin?rev=1.0" id="SalesOrigin" path="/t/source/datasources" revision="1.0" site="source"/><connection channel="https" class="sqlproxy" dbname="SalesOrigin" directory="dataserver" port="443" server="example.test"/></datasource></datasources></workbook>`
	_, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
		Workspace: workspace, Filename: "Weekly.twb", PayloadPath: PayloadFile(t, []byte(payload)),
		Metadata: artifact.WorkbookMetadata{
			Name: "Weekly", TableauID: "source-wb", SourceServerOrigin: server.URL, SourceSiteLUID: "site-source", SourceSite: "source",
			SourceEnvironment: "source", SourceProjectName: "Source", SourceProjectID: "source-project",
			Portability: artifact.PortabilitySourceSiteBound,
			PublishedDatasources: []artifact.PublishedDatasourceRef{
				{LUID: "source-ds", Name: "Sales", ContentURL: "SalesOrigin", SourceSite: "source"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := desktopdirectory.NewDirectory(func(ctx context.Context, args []string) (map[string]any, error) {
		if len(args) > 2 && args[0] == "content" && args[1] == "project" && args[2] == "list" && slices.Contains(args, "--cache") {
			return map[string]any{
				"projects": []any{map[string]any{"name": "Analytics", "luid": "project-1"}},
				"page":     map[string]any{"more_available": false},
			}, nil
		}
		return runDesktopCommand(ctx, args, opts)
	})
	view, err := dir.Inventory(t.Context(), "workspace", "analytics")
	if err != nil {
		t.Fatal(err)
	}
	items := view.(desktopdirectory.InventoryView).Items
	if len(items) != 1 {
		t.Fatalf("local inventory: %#v", view)
	}
	ops := desktopdirectory.NewOperations(dir, previewDesktopCommand)
	preview := func(options string) map[string]any {
		t.Helper()
		var selection desktopdirectory.Selection
		body := fmt.Sprintf(`{"action":"upload","source":"workspace","id":"analytics","keys":[%q],"environment":"production","project":"project-1"%s}`, items[0].Key, options)
		if err := json.Unmarshal([]byte(body), &selection); err != nil {
			t.Fatal(err)
		}
		raw, err := ops.Preview(t.Context(), selection)
		if err != nil {
			t.Fatal(err)
		}
		result, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(result, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	if doc := preview(""); doc["ticket"] != nil || !strings.Contains(fmt.Sprint(doc), "already exists") {
		t.Fatalf("original name should conflict: %v", doc)
	}
	previewName := `,"publishName":"Weekly copy"`
	renamed := preview(previewName)
	if renamed["ticket"] == nil {
		t.Fatalf("renaming in the pane should resolve the collision: %v", renamed)
	}
	group := renamed["groups"].([]any)[0].(map[string]any)
	dependency := group["dependencies"].([]any)[0].(map[string]any)
	if dependency["source"] != "SalesOrigin" || dependency["name"] != "Sales" || dependency["status"] != "missing" {
		t.Fatalf("publish dependency should show the published datasource name and retain its content URL as the binding key: %v", dependency)
	}
	candidates, _ := dependency["candidates"].([]any)
	if len(candidates) != 1 || candidates[0].(map[string]any)["luid"] != "target-ds" {
		t.Fatalf("publish dependency should find the published datasource by exact name: %v", dependency)
	}
	implicitAvailable.Store(true)
	implicit := preview(previewName)
	implicitGroup := implicit["groups"].([]any)[0].(map[string]any)
	implicitDependency := implicitGroup["dependencies"].([]any)[0].(map[string]any)
	implicitTarget := implicitDependency["target"].(map[string]any)
	if implicit["ticket"] == nil || implicitDependency["status"] != "available" || implicitTarget["luid"] != "same-url" {
		t.Fatalf("the destination already contains the workbook's exact content URL: %v", implicit)
	}
	implicitTicket := implicit["ticket"].(string)
	if _, err := ops.Confirm(t.Context(), implicitTicket); err != nil || launches != 1 {
		t.Fatalf("confirm implicit same-URL binding: %v, launches %d", err, launches)
	}
	if code := waitDownloadWorker(t, done); code != 0 {
		t.Fatalf("implicit worker exit %d", code)
	}
	implicitBody, _ := uploaded.Load().(string)
	if writes.Load() != 1 || !strings.Contains(implicitBody, `name="Weekly copy"`) || !strings.Contains(implicitBody, `dbname="SalesOrigin"`) {
		t.Fatal("worker did not submit the renamed workbook with its implicit binding")
	}
	implicitAvailable.Store(false)
	mapped := `,"publishName":"Weekly remapped","datasourceBindings":[{"source":"SalesOrigin","targetLuid":"target-ds"}]`
	confirmed := preview(mapped)
	ticket, _ := confirmed["ticket"].(string)
	if ticket == "" || !strings.Contains(fmt.Sprint(confirmed), "mapped") {
		t.Fatalf("explicit binding preview: %v", confirmed)
	}
	changed.Store(true)
	if doc, err := ops.Confirm(t.Context(), ticket); err != nil || !strings.Contains(fmt.Sprint(doc), "data source bindings changed") || launches != 1 || writes.Load() != 1 {
		t.Fatalf("stale binding must stop before submission: %v %v, launches %d, writes %d", doc, err, launches, writes.Load())
	}
	changed.Store(false)
	changeOnLaunch = true
	ticket, _ = preview(mapped)["ticket"].(string)
	if _, err := ops.Confirm(t.Context(), ticket); err != nil || launches != 2 {
		t.Fatalf("worker must revalidate the reviewed binding: %v, launches %d", err, launches)
	}
	if code := waitDownloadWorker(t, done); code == 0 || writes.Load() != 1 {
		t.Fatalf("stale worker binding committed: exit=%d writes=%d", code, writes.Load())
	}
	changeOnLaunch = false
	changed.Store(false)
	changeDuringUploadPreparation.Store(true)
	ticket, _ = preview(mapped)["ticket"].(string)
	if _, err := ops.Confirm(t.Context(), ticket); err != nil || launches != 3 {
		t.Fatalf("worker must retain the reviewed binding through upload preparation: %v, launches %d", err, launches)
	}
	if code := waitDownloadWorker(t, done); code == 0 || writes.Load() != 1 {
		t.Fatalf("binding changed during upload preparation: exit=%d writes=%d", code, writes.Load())
	}
	changeDuringUploadPreparation.Store(false)
	changed.Store(false)
	ticket, _ = preview(mapped)["ticket"].(string)
	if _, err := ops.Confirm(t.Context(), ticket); err != nil || launches != 4 {
		t.Fatalf("confirm renamed workbook: %v, launches %d", err, launches)
	}
	if code := waitDownloadWorker(t, done); code != 0 {
		t.Fatalf("worker exit %d", code)
	}
	body, _ := uploaded.Load().(string)
	if writes.Load() != 2 || !strings.Contains(body, `name="Weekly remapped"`) || !strings.Contains(body, `dbname="SalesTarget"`) {
		t.Fatal("worker did not submit the renamed and rebound workbook")
	}
}

func TestDesktopPublicationBindsReviewedDestination(t *testing.T) {
	for _, tc := range []struct {
		name, original, current                       string
		bulk, replaceInWorker, previewOnly, priorSite bool
		wantWrites                                    int
	}{
		{name: "replacement before confirmation", original: "reviewed", current: "replacement"},
		{name: "expected absence changed", current: "new-workbook", bulk: true},
		{name: "replacement inside worker", original: "reviewed", current: "replacement", replaceInWorker: true},
		{name: "batch after a preview on another site", bulk: true, priorSite: true, wantWrites: 2},
		{name: "read-only preview", previewOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var changed atomic.Bool
			var writes atomic.Int32
			var sourceSignIns atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					site := "site-1"
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					if strings.Contains(string(body), "training") {
						site = "site-training"
						sourceSignIns.Add(1)
					}
					fmt.Fprintf(w, `{"credentials":{"token":"fixture","site":{"id":%q},"user":{"id":"user-1"}}}`, site)
				case strings.HasSuffix(r.URL.Path, "/projects"):
					io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><projects><project id="project-1" name="Analytics" topLevelProject="true"/></projects></tsResponse>`)
				case strings.HasSuffix(r.URL.Path, "/validateWorkbook"):
					io.WriteString(w, `{"errors":[],"warnings":[]}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workbooks"):
					id := tc.original
					if changed.Load() {
						id = tc.current
					}
					if id == "" {
						io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="0"/><workbooks/></tsResponse>`)
					} else {
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="100" totalAvailable="1"/><workbooks><workbook id="%s" name="Weekly"><project id="project-1"/></workbook></workbooks></tsResponse>`, id)
					}
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/workbooks"):
					writes.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					name := "Weekly"
					if strings.Contains(string(body), `name="Monthly"`) {
						name = "Monthly"
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `<tsResponse><workbook id="created-%s" name="%s"><project id="project-1" name="Analytics"/></workbook></tsResponse>`, name, name)
				default:
					t.Errorf("unexpected fixture request %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			runtime, workspace := datasourceLifecycleRuntime(t, server)
			opts := publicationWorkerTestOptions(runtime.configPath, server, t)
			if tc.previewOnly {
				opts = withSiteMutationConsent(t, opts, false)
				opts.managedPolicy = fixtureManagedPolicy{state: managedpolicy.StateActive, allowed: map[string]bool{"workbook.publish": true}, remote: false}
			}
			args := []string{"content", "workbook", "publish", "--workspace", "analytics", "--environment", "production", "--project-id", "project-1", "--overwrite"}
			names := []string{"Weekly"}
			if tc.bulk {
				names = append(names, "Monthly")
			}
			for _, name := range names {
				result, err := artifact.NewWorkbookManager(nil).Pull(t.Context(), artifact.WorkbookPull{
					Workspace: workspace, Filename: name + ".twb", PayloadPath: PayloadFile(t, []byte("<workbook/>")),
					Metadata: artifact.WorkbookMetadata{Name: name, TableauID: "source-" + name, SourceServerOrigin: server.URL, SourceSiteLUID: "site-1", SourceSite: "team-site", SourceEnvironment: "production", SourceProjectID: "project-1", SourceProjectName: "Analytics"},
				})
				if err != nil {
					t.Fatal(err)
				}
				path, err := artifactWorkspaceRelativePath(workspace, result.ArtifactPath, "workbook", "path")
				if err != nil {
					t.Fatal(err)
				}
				args = append(args, "--artifact", path)
			}
			var launches int
			done := make(chan int, 1)
			opts.WorkerLauncher = func(ctx context.Context, dir, id string) error {
				launches++
				if tc.replaceInWorker {
					changed.Store(true)
				}
				return launchInProcessPublicationWorkerTest(ctx, dir, id, opts, done)
			}
			service := ensurePublicationScopes(t.Context())
			if tc.priorSite {
				_, err := config.Update(opts.ConfigPath, false, func(cfg config.Config) (config.Config, error) {
					other := cfg.Environments["production"]
					other.SiteContentURL = "training"
					cfg.Environments["training"] = other
					return cfg, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				other := slices.Clone(args[:len(args)-2]) // preview one workbook on the training site
				other[slices.Index(other, "--environment")+1] = "training"
				firstRequest, cancel := context.WithCancel(service)
				_, _, err = previewDesktopCommand(firstRequest, "upload", "workbook", 1, func(ctx context.Context) (map[string]any, error) {
					return runDesktopCommand(ctx, append(other, "--preview"), opts)
				})
				cancel()
				if err != nil || sourceSignIns.Load() == 0 {
					t.Fatalf("first site preview: sign-ins=%d error=%v", sourceSignIns.Load(), err)
				}
			}
			run := func(ctx context.Context, flag string) (map[string]any, error) {
				return runDesktopCommand(ctx, append(args, flag), opts)
			}
			previewRequest, cancelPreview := context.WithCancel(service)
			_, confirm, err := previewDesktopCommand(previewRequest, "upload", "workbook", len(names), func(ctx context.Context) (map[string]any, error) {
				return run(ctx, "--preview")
			})
			cancelPreview()
			if err != nil || confirm == nil {
				t.Fatalf("preview: %v", err)
			}
			if tc.previewOnly {
				if launches != 0 || writes.Load() != 0 {
					t.Fatal("preview submitted work")
				}
				return
			}
			if !tc.replaceInWorker {
				changed.Store(true)
			}
			doc, err := run(confirm(service), "--no-wait")
			if tc.wantWrites == 0 && !tc.replaceInWorker {
				if err == nil || !strings.Contains(fmt.Sprint(doc["error"]), "destination changed") || launches != 0 || writes.Load() != 0 {
					t.Fatalf("confirmation should reject changed destination before launch: error=%v launches=%d writes=%d", err, launches, writes.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case code := <-done:
				if (code == 0) != (tc.wantWrites > 0) {
					t.Fatalf("worker exit %d", code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("worker did not finish")
			}
			if writes.Load() != int32(tc.wantWrites) {
				t.Fatalf("got %d writes, want %d", writes.Load(), tc.wantWrites)
			}
			id, _ := doc["operation_id"].(string)
			record, err := (operationrun.Store{Directory: opts.OperationDirectory}).Read(id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.priorSite {
				prepared, err := decodePublicationPreparation(record.Request.PreparationData, record.Operation)
				if err != nil || len(prepared.Destinations) != 2 || len(prepared.Scopes) != 1 || prepared.Scopes[0].Environment != "production" || prepared.Scopes[0].SiteLUID != "site-1" {
					t.Fatalf("wrong worker destinations or site: %+v, %v", prepared, err)
				}
			}
			if tc.replaceInWorker && !strings.Contains(string(record.FullResult), "destination changed") {
				t.Fatalf("worker result %s", record.FullResult)
			}
		})
	}
}
