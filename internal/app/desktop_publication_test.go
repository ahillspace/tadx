package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/managedpolicy"
	"github.com/ahillspace/tadx/internal/operationrun"
)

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
				path, err := filepath.Rel(workspace, result.ArtifactPath)
				if err != nil {
					t.Fatal(err)
				}
				args = append(args, "--artifact", filepath.ToSlash(path))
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
