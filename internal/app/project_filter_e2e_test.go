package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/output"
)

// TestProjectIDWorkbookListThroughCLI reproduces the publication follow-up
// lookup that used to send Tableau's unsupported projectId REST filter.
func TestProjectIDWorkbookListThroughCLI(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	var mu sync.Mutex
	var filters []string
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(writer, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(request.URL.Path, "/projects"):
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="project-1" name="Publish Project"/><project id="project-other" name="Other Project"/></projects></tsResponse>`)
		case strings.HasSuffix(request.URL.Path, "/workbooks"):
			filter := request.URL.Query().Get("filter")
			mu.Lock()
			filters = append(filters, filter)
			mu.Unlock()
			if strings.Contains(filter, "projectId") {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(writer, `<tsResponse><error code="400065"><summary>Bad Request</summary><detail>Unknown filter key "projectId" in query</detail></error></tsResponse>`)
				return
			}
			workbooks := []string{
				`<workbook id="wb-draft" name="Draft"><location type="PersonalSpace" id="space-1"/></workbook>`,
				`<workbook id="wb-other-1" name="A Unrelated Copy"><project id="project-other" name="Other Project"/><owner id="user-1"/></workbook>`,
				`<workbook id=" wb-1 " name="Published Copy"><project id=" project-1 " name="Publish Project"/><owner id="user-1"/></workbook>`,
				`<workbook id="wb-other-2" name="Z Unrelated Copy"><project id="project-other" name="Other Project"/><owner id="user-1"/></workbook>`,
			}
			pageNumber, _ := strconv.Atoi(request.URL.Query().Get("pageNumber"))
			pageSize, _ := strconv.Atoi(request.URL.Query().Get("pageSize"))
			start := (pageNumber - 1) * pageSize
			end := min(start+pageSize, len(workbooks))
			if start < 0 || start >= len(workbooks) {
				start, end = len(workbooks), len(workbooks)
			}
			_, _ = fmt.Fprintf(writer, `<tsResponse><pagination pageNumber="%d" pageSize="%d" totalAvailable="%d"/><workbooks>%s</workbooks></tsResponse>`, pageNumber, pageSize, len(workbooks), strings.Join(workbooks[start:end], ""))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	var output strings.Builder
	exit := app.Run(t.Context(), []string{
		"content", "workbook", "list", "--environment", "production", "--limit", "4",
	}, &output, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
	if exit != 0 || !strings.Contains(output.String(), "wb-draft") || !strings.Contains(output.String(), "wb-1") || strings.Contains(output.String(), "space-1") {
		t.Errorf("mixed workbook page: exit=%d output=%s", exit, output.String())
	}
	output.Reset()
	exit = app.Run(t.Context(), []string{
		"content", "workbook", "list", "--environment", "production", "--project-id", "project-1", "--limit", "1",
	}, &output, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
	if exit != 0 {
		t.Fatalf("exit=%d output=%s", exit, output.String())
	}
	if !strings.Contains(output.String(), "wb-1,Published Copy,project-1,") || strings.Contains(output.String(), "Unknown filter key") || !strings.Contains(output.String(), "project-1") || strings.Contains(output.String(), "project-other") || strings.Contains(output.String(), "wb-draft") {
		t.Fatalf("project ID lookup was not exact: output=%s", output.String())
	}
	output.Reset()
	exit = app.Run(t.Context(), []string{
		"content", "workbook", "list", "--environment", "production", "--project-id", "project-1", "--all",
	}, &output, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
	if exit != 0 || !strings.Contains(output.String(), "project-1") || strings.Contains(output.String(), "project-other") || strings.Contains(output.String(), "wb-draft") {
		t.Fatalf("--all project ID lookup was not exact: exit=%d output=%s", exit, output.String())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, filter := range filters {
		if strings.Contains(filter, "projectId") {
			t.Fatalf("unsupported projectId filter sent: %q", filter)
		}
	}
}

func TestWorkbookListRejectsBlankIdentities(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	for _, tc := range []struct {
		name, row, want string
	}{
		{"draft", `<workbook id="  " name="Draft"><location type="PersonalSpace"/></workbook>`, "authoritative LUID"},
		{"shared", `<workbook id="wb-1" name="Shared"><project id="  "/></workbook>`, "authoritative project LUID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/signin"):
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case strings.HasSuffix(r.URL.Path, "/workbooks"):
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><workbooks>%s</workbooks></tsResponse>`, r.URL.Query().Get("pageSize"), tc.row)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			for _, filter := range [][]string{nil, {"--project-id", "project-1"}} {
				var out strings.Builder
				args := append([]string{"content", "workbook", "list", "--environment", "production", "--limit", "1"}, filter...)
				exit := app.Run(t.Context(), args, &out, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
				if exit == 0 || !strings.Contains(out.String(), tc.want) {
					t.Errorf("filter=%v exit=%d output=%s", filter, exit, out.String())
				}
			}
		})
	}
}

func TestProjectIDDatasourceListThroughCLI(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	var mu sync.Mutex
	var filters []string
	server := tableauFixtureServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/auth/signin"):
			_, _ = io.WriteString(writer, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case strings.HasSuffix(request.URL.Path, "/projects"):
			_, _ = io.WriteString(writer, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="2"/><projects><project id="project-1" name="Publish Project"/><project id="project-other" name="Other Project"/></projects></tsResponse>`)
		case strings.HasSuffix(request.URL.Path, "/datasources"):
			filter := request.URL.Query().Get("filter")
			mu.Lock()
			filters = append(filters, filter)
			mu.Unlock()
			if strings.Contains(filter, "projectId") {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(writer, `<tsResponse><error code="400065"><summary>Bad Request</summary><detail>Unknown filter key "projectId" in query</detail></error></tsResponse>`)
				return
			}
			datasources := []string{
				`<datasource id="ds-other-1" name="A Unrelated Source" contentUrl="other-1" type="hyper"><project id="project-other" name="Other Project"/><owner id="user-1"/></datasource>`,
				`<datasource id="ds-1" name="Published Source" contentUrl="published" type="hyper"><project id="project-1" name="Publish Project"/><owner id="user-1"/></datasource>`,
				`<datasource id="ds-other-2" name="Z Unrelated Source" contentUrl="other-2" type="hyper"><project id="project-other" name="Other Project"/><owner id="user-1"/></datasource>`,
			}
			pageNumber, _ := strconv.Atoi(request.URL.Query().Get("pageNumber"))
			pageSize, _ := strconv.Atoi(request.URL.Query().Get("pageSize"))
			start := (pageNumber - 1) * pageSize
			end := min(start+pageSize, len(datasources))
			if start < 0 || start >= len(datasources) {
				start, end = len(datasources), len(datasources)
			}
			_, _ = fmt.Fprintf(writer, `<tsResponse><pagination pageNumber="%d" pageSize="%d" totalAvailable="%d"/><datasources>%s</datasources></tsResponse>`, pageNumber, pageSize, len(datasources), strings.Join(datasources[start:end], ""))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	var output strings.Builder
	exit := app.Run(t.Context(), []string{
		"content", "datasource", "list", "--environment", "production", "--project-id", "project-1", "--limit", "1",
	}, &output, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
	if exit != 0 {
		t.Fatalf("exit=%d output=%s", exit, output.String())
	}
	if strings.Contains(output.String(), "Unknown filter key") || !strings.Contains(output.String(), "project-1") || strings.Contains(output.String(), "project-other") {
		t.Fatalf("project ID lookup was not exact: output=%s", output.String())
	}
	output.Reset()
	exit = app.Run(t.Context(), []string{
		"content", "datasource", "list", "--environment", "production", "--project-id", "project-1", "--all",
	}, &output, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
	if exit != 0 || !strings.Contains(output.String(), "project-1") || strings.Contains(output.String(), "project-other") {
		t.Fatalf("--all project ID lookup was not exact: exit=%d output=%s", exit, output.String())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, filter := range filters {
		if strings.Contains(filter, "projectId") {
			t.Fatalf("unsupported projectId filter sent: %q", filter)
		}
	}
}

func TestProjectIDListScansOnceAndRejectsRepeatedIdentities(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "test-pat-name")
	t.Setenv("PROD_PAT_SECRET", "test-pat-secret")
	for _, kind := range []string{"workbook", "datasource"} {
		for _, tc := range []struct {
			name            string
			total, limit    int
			repeatedProject string
		}{
			{"all", 201, 0, ""},
			{"bounded", 2001, 1001, ""},
			{"above all bound", 10001, 1, ""},
			{"all overflow", 10001, 0, ""},
			{"same page duplicate", 2, 0, "project-1"},
			{"off-project duplicate across pages", 1001, 0, "project-other"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				var reads atomic.Int32
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case strings.HasSuffix(r.URL.Path, "/auth/signin"):
						_, _ = io.WriteString(w, `{"credentials":{"token":"test-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
					case strings.HasSuffix(r.URL.Path, "/projects"):
						_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><projects><project id="project-1" name="Ops"/></projects></tsResponse>`)
					case strings.HasSuffix(r.URL.Path, "/"+kind+"s"):
						reads.Add(1)
						page, _ := strconv.Atoi(r.URL.Query().Get("pageNumber"))
						size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
						_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%d" pageSize="%d" totalAvailable="%d"/><%ss>`, page, size, tc.total, kind)
						for i := (page - 1) * size; i < min(page*size, tc.total); i++ {
							id, project := i, "project-1"
							if tc.repeatedProject != "" && (i == 0 || i == tc.total-1) {
								id, project = 0, tc.repeatedProject
							}
							_, _ = fmt.Fprintf(w, `<%s id="item-%d" name="Item" contentUrl="item" type="hyper"><project id="%s" name="Ops"/><owner id="user-1"/></%s>`, kind, id, project, kind)
						}
						_, _ = fmt.Fprintf(w, `</%ss></tsResponse>`, kind)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				args := []string{"content", kind, "list", "--environment", "production", "--project-id", "project-1", "--json", "--full"}
				want := tc.limit
				if tc.limit == 0 {
					args = append(args, "--all")
					want = tc.total
				} else {
					args = append(args, "--limit", strconv.Itoa(tc.limit))
				}
				var out strings.Builder
				exit := app.Run(t.Context(), args, &out, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()})
				wantError := ""
				if tc.repeatedProject != "" {
					wantError = "repeated"
				} else if tc.limit == 0 && tc.total > 10000 {
					wantError = "10000-record bound"
				}
				if wantError != "" {
					if exit == 0 || !strings.Contains(out.String(), wantError) {
						t.Fatalf("expected %q error, exit=%d %.800s", wantError, exit, out.String())
					}
					return
				}
				type record struct{ LUID string }
				var result struct {
					Page                   output.Page
					Workbooks, Datasources []record
				}
				if err := json.Unmarshal([]byte(out.String()), &result); err != nil || exit != 0 {
					t.Fatalf("exit=%d err=%v %.400s", exit, err, out.String())
				}
				rows := append(result.Workbooks, result.Datasources...)
				if len(rows) != want || result.Page.Total != tc.total || result.Page.MoreAvailable != (want < tc.total) {
					t.Fatalf("rows=%d page=%+v", len(rows), result.Page)
				}
				for i, row := range rows {
					if row.LUID != fmt.Sprintf("item-%d", i) {
						t.Fatalf("row %d = %q", i, row.LUID)
					}
				}
				if got := int(reads.Load()); got != (tc.total+999)/1000 {
					t.Fatalf("got %d reads for %d upstream rows", got, tc.total)
				}
			})
		}
	}
}
