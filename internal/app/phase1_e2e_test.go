package app_test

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

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
	corecache "github.com/ahillspace/tadx/internal/cache"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

// tableauFixtureServer supplies the documented discovery response before business requests.
func tableauFixtureServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/2.4/serverinfo" {
			if r.Header.Get("Accept") != "application/xml" || r.Header.Get("X-Tableau-Auth") != "" || r.Header.Get("Authorization") != "" || r.ContentLength != 0 {
				t.Error("Server Info discovery must request XML without authorization or a body")
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<tsResponse xmlns="http://tableau.com/api"><serverInfo><productVersion build="example-build">2026.2</productVersion><restApiVersion>3.29</restApiVersion></serverInfo></tsResponse>`)
			return
		}
		handler.ServeHTTP(w, r)
	}))
}

func TestPhaseOneWorkbookPullAndPublishThroughCLIDefaultSite(t *testing.T) {
	var truncated atomic.Bool
	var publishCalls atomic.Int32
	var validationCalls atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/api/3.29/auth/signin":
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks":
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><workbooks><workbook id="wb-1" name="Finance"><project id="project-1" name="Ops"/><owner id="user-1"/></workbook></workbooks></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks/wb-1":
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><workbook id="wb-1" name="Finance"><project id="project-1" name="Ops"/><owner id="user-1"/></workbook></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks/wb-1/content":
			writer.Header().Set("Content-Disposition", `name="tableau_workbook"; filename="Finance.twb"`)
			writer.Header().Set("Content-Type", "application/xml")
			if truncated.Load() {
				_, _ = io.WriteString(writer, `<workbook>`)
				return
			}
			_, _ = io.WriteString(writer, `<workbook/>`)
		case request.Method == http.MethodPost && request.URL.Path == "/api/metadata/graphql":
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"data":{"workbooksConnection":{"totalCount":1,"nodes":[{"luid":"wb-1","embeddedDatasourcesConnection":{"totalCount":0,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}]}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/projects":
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="department" name="Department"/><project id="project-1" name="Ops" parentProjectId="department"/></projects></tsResponse>`)
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/sites/site-1/workbooks/validateWorkbook":
			validationCalls.Add(1)
			writer.Header().Set("Content-Type", "application/json")
			writer.Header().Set("X-Tableau-Request-Id", "validation-request")
			_, _ = io.WriteString(writer, `{"warnings":[{"severity":"WARNING","message":"Unknown map source is used","line":245,"column":18,"elementName":"map"}]}`)
		case request.Method == http.MethodPost && request.URL.Path == "/api/3.29/sites/site-1/workbooks":
			publishCalls.Add(1)
			writer.Header().Set("Content-Type", "application/xml")
			writer.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(writer, `<tsResponse><workbook id="wb-2" name="Finance"><project id="project-1"/></workbook></tsResponse>`)
		default:
			http.Error(writer, "unexpected request", http.StatusNotFound)
		}
	}))
	defer server.Close()

	configPath := writePhaseOneConfig(t, server.URL)
	workspace := createNamedWorkspace(t, configPath, "development")
	t.Setenv("PROD_PAT_NAME", "pat-name")
	t.Setenv("PROD_PAT_SECRET", "pat-secret")
	options := withSiteMutationConsent(t, app.Options{ConfigPath: configPath, HTTPClient: server.Client(), JobDirectory: t.TempDir(), Now: func() time.Time { return time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC) }, CorrelationID: func() string { return "e2e-correlation" }}, true)

	var pullOutput strings.Builder
	pullArgs := []string{"content", "workbook", "pull", "--environment", "production", "--workspace", "development", "--id", "wb-1"}
	if exit := app.Run(context.Background(), pullArgs, &pullOutput, options); exit != 0 {
		t.Fatalf("pull exit = %d, output = %s", exit, pullOutput.String())
	}
	artifactEntries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "workbook"))
	if err != nil || len(artifactEntries) != 1 {
		t.Fatalf("workbook artifact entries = %#v, error = %v", artifactEntries, err)
	}
	artifactPath := filepath.Join(workspace, "artifacts", "workbook", artifactEntries[0].Name())
	artifactSelector := filepath.ToSlash(filepath.Join("artifacts", "workbook", artifactEntries[0].Name()))
	if _, err := os.Stat(filepath.Join(artifactPath, "Finance.twb")); err != nil {
		t.Fatalf("pull did not create canonical artifact: %v", err)
	}
	metadataData, err := os.ReadFile(filepath.Join(artifactPath, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata artifact.WorkbookMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.SourceServerOrigin != server.URL || metadata.SourceSiteLUID != "site-1" || metadata.SourceProjectName != "Department/Ops" || metadata.SourceProjectID != "project-1" || metadata.Portability != artifact.PortabilityPortable {
		t.Fatalf("artifact source provenance = %#v", metadata)
	}

	truncated.Store(true)
	var refreshOutput strings.Builder
	if exit := app.Run(context.Background(), pullArgs, &refreshOutput, options); exit == 0 || !strings.Contains(refreshOutput.String(), "workbook.pull.download") {
		t.Errorf("truncated refresh exit = %d, output = %s", exit, refreshOutput.String())
	}
	if payload, err := os.ReadFile(filepath.Join(artifactPath, "Finance.twb")); err != nil || string(payload) != `<workbook/>` {
		t.Fatalf("refresh changed canonical workbook: payload = %q, error = %v", payload, err)
	}

	var previewOutput strings.Builder
	previewArgs := []string{"content", "workbook", "publish", "--workspace", "development", "--artifact", artifactSelector, "--environment", "production", "--project-id", "project-1", "--overwrite", "--preview"}
	previewOptions := options
	previewOptions = withSiteMutationConsent(t, previewOptions, false)
	if exit := app.Run(context.Background(), previewArgs, &previewOutput, previewOptions); exit != 0 {
		t.Fatalf("preview exit = %d, output = %s", exit, previewOutput.String())
	}
	if publishCalls.Load() != 0 || !strings.Contains(previewOutput.String(), "mode: preview") {
		t.Fatalf("preview mutated Tableau or omitted preview state: calls=%d output=%s", publishCalls.Load(), previewOutput.String())
	}
	if strings.Contains(previewOutput.String(), workspace) || !strings.Contains(previewOutput.String(), "source_luid: wb-1") || !strings.Contains(previewOutput.String(), "artifact_path: artifacts/workbook/") {
		t.Fatalf("preview did not preserve source identity and workspace-relative artifact path: %s", previewOutput.String())
	}

	var applyOutput strings.Builder
	applyArgs := append([]string(nil), previewArgs[:len(previewArgs)-1]...)
	if exit := app.Run(context.Background(), applyArgs, &applyOutput, options); exit != 0 {
		t.Fatalf("apply exit = %d, output = %s", exit, applyOutput.String())
	}
	if validationCalls.Load() != 1 || publishCalls.Load() != 1 || !strings.Contains(applyOutput.String(), "workbook_luid: wb-2") || !strings.Contains(applyOutput.String(), "validation_warnings_omitted: 1") || !strings.Contains(applyOutput.String(), "last --full") || strings.Contains(applyOutput.String(), "Unknown map source is used") {
		t.Fatalf("apply result: validation_calls=%d publish_calls=%d output=%s", validationCalls.Load(), publishCalls.Load(), applyOutput.String())
	}
}

func TestPhaseOneAuthCheckHappyPathThroughCLI(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost && request.URL.Path == "/api/3.29/auth/signin" {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
			return
		}
		http.Error(writer, "unexpected request", http.StatusNotFound)
	}))
	defer server.Close()

	configPath := writePhaseOneConfig(t, server.URL)
	t.Setenv("PROD_PAT_NAME", "pat-name")
	t.Setenv("PROD_PAT_SECRET", "pat-secret")
	options := app.Options{ConfigPath: configPath, HTTPClient: server.Client(), CorrelationID: func() string { return "auth-e2e" }}

	var stdout strings.Builder
	if exit := app.Run(context.Background(), []string{"auth", "check", "--environment", "production"}, &stdout, options); exit != 0 {
		t.Fatalf("auth check exit = %d, output = %s", exit, stdout.String())
	}
	output := stdout.String()
	for _, want := range []string{"status: authenticated", "environment: production", "site_luid: site-1", "user_luid: user-1", "help[1]:"} {
		if !strings.Contains(output, want) {
			t.Fatalf("auth check output missing %q: %s", want, output)
		}
	}
}

const boundWorkbook = `<?xml version='1.0' encoding='utf-8' ?>
<workbook version='18.1'>
  <datasources>
    <datasource caption='Sales' inline='true' name='sqlproxy.0abc' version='18.1'>
      <connection channel='https' class='sqlproxy' dbname='Sales' directory='dataserver' port='443' server='tableau.example.com' />
    </datasource>
    <datasource caption='Sales duplicate' inline='true' name='sqlproxy.1def' version='18.1'>
      <connection channel='https' class='sqlproxy' dbname='Sales' directory='dataserver' port='443' server='tableau.example.com' />
    </datasource>
  </datasources>
</workbook>
`

func TestWorkbookPullAcquiresDirectPublishedDatasourceArtifactsThroughCLI(t *testing.T) {
	var datasourceLookups atomic.Int32
	var datasourceGets atomic.Int32
	var datasourceDownloads atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/api/3.29/auth/signin":
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"credentials":{"token":"session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks/wb-bound":
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><workbook id="wb-bound" name="Bound Book"><project id="workbook-project" name="Ops"/><owner id="user-1"/></workbook></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/projects":
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="3"/><projects><project id="department" name="Department"/><project id="workbook-project" name="Ops" parentProjectId="department"/><project id="datasource-project" name="Shared" parentProjectId="department"/></projects></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/workbooks/wb-bound/content":
			writer.Header().Set("Content-Disposition", `name="tableau_workbook"; filename="Bound Book.twb"`)
			writer.Header().Set("X-Tableau-Request-Id", "workbook-download")
			_, _ = io.WriteString(writer, boundWorkbook)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/datasources":
			datasourceLookups.Add(1)
			if filter := request.URL.Query().Get("filter"); filter != "contentUrl:eq:Sales" {
				http.Error(writer, "unexpected filter "+filter, http.StatusBadRequest)
				return
			}
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1" totalAvailable="1"/><datasources><datasource id="ds-1" name="Sales" contentUrl="Sales"><project id="datasource-project" name="Shared"/></datasource></datasources></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/datasources/ds-1":
			datasourceGets.Add(1)
			writer.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(writer, `<tsResponse><datasource id="ds-1" name="Sales"><project id="datasource-project" name="Shared"/></datasource></tsResponse>`)
		case request.Method == http.MethodGet && request.URL.Path == "/api/3.29/sites/site-1/datasources/ds-1/content":
			datasourceDownloads.Add(1)
			writer.Header().Set("Content-Disposition", `name="tableau_datasource"; filename="Sales.tdsx"`)
			writer.Header().Set("X-Tableau-Request-Id", "datasource-download")
			_, _ = writer.Write([]byte("native-datasource"))
		default:
			http.Error(writer, "unexpected request", http.StatusNotFound)
		}
	}))
	defer server.Close()

	configPath := writePhaseOneConfigWithSite(t, server.URL, "test-site")
	workspace := createNamedWorkspace(t, configPath, "development")
	t.Setenv("PROD_PAT_NAME", "pat-name")
	t.Setenv("PROD_PAT_SECRET", "pat-secret")
	options := app.Options{ConfigPath: configPath, HTTPClient: server.Client(), Now: func() time.Time { return time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC) }}

	var stdout strings.Builder
	args := []string{"content", "workbook", "pull", "--environment", "production", "--workspace", "development", "--id", "wb-bound", "--include-pds"}
	if exit := app.Run(context.Background(), args, &stdout, options); exit != 0 {
		t.Fatalf("pull exit = %d, output = %s", exit, stdout.String())
	}
	if datasourceLookups.Load() != 1 || datasourceGets.Load() != 1 || datasourceDownloads.Load() != 1 {
		t.Fatalf("datasource calls: lookup=%d get=%d download=%d", datasourceLookups.Load(), datasourceGets.Load(), datasourceDownloads.Load())
	}
	datasourceEntries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "datasource"))
	if err != nil || len(datasourceEntries) != 1 {
		t.Fatalf("datasource entries = %#v, error = %v", datasourceEntries, err)
	}
	datasourcePath := filepath.Join(workspace, "artifacts", "datasource", datasourceEntries[0].Name())
	payload, err := os.ReadFile(filepath.Join(datasourcePath, "Sales.tdsx"))
	if err != nil || string(payload) != "native-datasource" {
		t.Fatalf("datasource payload = %q, error = %v", payload, err)
	}
	datasourceMetadataData, err := os.ReadFile(filepath.Join(datasourcePath, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var datasourceMetadata artifact.DatasourceMetadata
	if err := json.Unmarshal(datasourceMetadataData, &datasourceMetadata); err != nil {
		t.Fatal(err)
	}
	if datasourceMetadata.SourceProjectName != "Department/Shared" || datasourceMetadata.SourceProjectID != "datasource-project" {
		t.Fatalf("datasource project provenance = %#v", datasourceMetadata)
	}
	workbookEntries, err := os.ReadDir(filepath.Join(workspace, "artifacts", "workbook"))
	if err != nil || len(workbookEntries) != 1 {
		t.Fatalf("workbook entries = %#v, error = %v", workbookEntries, err)
	}
	metadataData, err := os.ReadFile(filepath.Join(workspace, "artifacts", "workbook", workbookEntries[0].Name(), "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata artifact.WorkbookMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Portability != artifact.PortabilitySourceSiteBound || !metadata.DependenciesAcquired || len(metadata.PublishedDatasources) != 1 || metadata.PublishedDatasources[0].LUID != "ds-1" || metadata.PublishedDatasources[0].ContentURL != "Sales" || metadata.PublishedDatasources[0].LocalArtifactPath == "" || filepath.IsAbs(metadata.PublishedDatasources[0].LocalArtifactPath) {
		t.Fatalf("workbook dependency provenance = %#v", metadata)
	}
	view, err := os.ReadFile(filepath.Join(workspace, "artifacts", "workbook", workbookEntries[0].Name(), "view.md"))
	if err != nil || !strings.Contains(string(view), "- `ds-1` Sales, content URL `Sales` (source site `test-site`) -> `artifacts/datasource/") {
		t.Fatalf("view.md published datasource references = %s, error = %v", view, err)
	}
	for _, want := range []string{"portability: source-site-bound", "published_datasource_count: 1", "dependencies_acquired: true", "last --full"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("output missing %q: %s", want, stdout.String())
		}
	}
	for _, hidden := range []string{"ds-1,Sales", "baseline_fingerprint", "tableau_request_id"} {
		if strings.Contains(stdout.String(), hidden) {
			t.Fatalf("compact output exposed %q: %s", hidden, stdout.String())
		}
	}

	fullWorkspace := createNamedWorkspace(t, configPath, "full-output")
	var fullOutput strings.Builder
	fullArgs := []string{"content", "workbook", "pull", "--environment", "production", "--workspace", "full-output", "--id", "wb-bound", "--include-pds", "--full"}
	if exit := app.Run(context.Background(), fullArgs, &fullOutput, options); exit != 0 {
		t.Fatalf("full pull exit = %d, output = %s", exit, fullOutput.String())
	}
	if datasourceGets.Load() != 2 || datasourceDownloads.Load() != 2 {
		t.Fatalf("full datasource calls: get=%d download=%d", datasourceGets.Load(), datasourceDownloads.Load())
	}
	for _, want := range []string{"ds-1,Sales,Sales,test-site", "baseline_fingerprint", "tableau_request_id: workbook-download", "artifacts/datasource/"} {
		if !strings.Contains(fullOutput.String(), want) {
			t.Fatalf("full output missing %q: %s", want, fullOutput.String())
		}
	}
	if strings.Contains(fullOutput.String(), "last --full") || strings.Contains(fullOutput.String(), "dependencies[") {
		t.Fatalf("full output retained compact hint or duplicate dependency list: %s", fullOutput.String())
	}
	if strings.Contains(fullOutput.String(), filepath.ToSlash(fullWorkspace)) || strings.Contains(fullOutput.String(), fullWorkspace) {
		t.Fatalf("full output exposed the runtime workspace root: %s", fullOutput.String())
	}
}

func TestPhaseOneCacheSearchHappyPathThroughCLI(t *testing.T) {
	configPath := writePhaseOneConfigWithSite(t, "https://tableau.example.com", "marketing")
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	store := targetCacheFixture(t, configPath, func() time.Time { return now })
	if _, err := store.Replace(context.Background(), corecache.Generation{
		ID: "generation-1", Environment: "production", Site: "marketing", GeneratedAt: now, Complete: true, Source: "test-fixture", Scopes: []string{"workbooks"},
		Records: []corecache.Record{{LUID: "wb-1", Kind: "workbook", Name: "Finance", ProjectPath: "Ops", Owner: "user-1"}},
	}); err != nil {
		t.Fatal(err)
	}
	options := app.Options{ConfigPath: configPath, Now: func() time.Time { return now }}

	var stdout strings.Builder
	if exit := app.Run(context.Background(), []string{"search", "--cache", "--type", "workbook", "--environment", "production"}, &stdout, options); exit != 0 {
		t.Fatalf("cache search exit = %d, output = %s", exit, stdout.String())
	}
	output := stdout.String()
	for _, want := range []string{"source: cache", "returned: 1", "id: generation-1", "wb-1", "help[1]:"} {
		if !strings.Contains(output, want) {
			t.Fatalf("cache search output missing %q: %s", want, output)
		}
	}
}

func TestWorkbookArtifactCreatedByE2EIsReadable(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "tadx.yaml"), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := artifact.NewWorkbookManager(time.Now)
	result, err := manager.Pull(context.Background(), artifact.WorkbookPull{Workspace: workspace, Filename: "Book.twb", PayloadPath: app.PayloadFile(t, []byte("book")), Metadata: artifact.WorkbookMetadata{Name: "Book", TableauID: "wb", SourceServerOrigin: "https://tableau.example.com", SourceSiteLUID: "site-1", SourceEnvironment: "production", SourceSite: "", SourceProjectName: "Ops", SourceProjectID: "project-1"}})
	if err != nil || result.ArtifactPath == "" {
		t.Fatalf("artifact result = %#v, error = %v", result, err)
	}
}

func writePhaseOneConfig(t *testing.T, serverURL string) string {
	t.Helper()
	return writePhaseOneConfigWithSite(t, serverURL, "")
}

func writePhaseOneConfigWithSite(t *testing.T, serverURL, site string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := fmt.Sprintf("version: 1\ndefault_environment: production\nenvironments:\n  production:\n    url: %s\n    site_content_url: %q\n    auth:\n      type: pat\n      pat_name_env: PROD_PAT_NAME\n      pat_secret_env: PROD_PAT_SECRET\n", serverURL, site)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func createNamedWorkspace(t *testing.T, configPath, name string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if _, err := workspacecore.NewManager(configPath, nil).Create(context.Background(), name, root); err != nil {
		t.Fatal(err)
	}
	return root
}
