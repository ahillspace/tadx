package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/artifact"
)

func TestLineageBatchResolvesNamedSourcesAndKindAliases(t *testing.T) {
	for _, tc := range []struct {
		name, items string
		count       int
	}{
		{"different names in one project", `[{"kind":"flow","name":"Daily Prep","project":"Department/Operations"},{"kind":"flow","name":"Daily Copy","project":"Department/Operations"}]`, 2},
		{"same name in different projects", `[{"kind":"flow","name":"Shared","project":"Department/Operations"},{"kind":"flow","name":"Shared","project":"Department/Destination"}]`, 2},
		{"distinct kinds sharing a textual ID", `[{"kind":"flow","id":"shared-1"},{"kind":"datasource","id":"shared-1"}]`, 2},
		{"normalized datasource kinds", `[{"kind":"datasource","id":"shared-1"},{"kind":"published_datasource","id":"shared-1"}]`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, mutations := newGroupOneTableauServer(t)
			defer base.Close()
			type source struct{ id, name, project string }
			sources := []source{{"flow-1", "Daily Prep", "project-ops"}, {"flow-2", "Daily Copy", "project-ops"}, {"flow-3", "Shared", "project-ops"}, {"flow-4", "Shared", "project-destination"}, {"shared-1", "Shared Identity", "project-ops"}}
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				prefix := "/api/3.29/sites/site-1/"
				if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, prefix+"flows") || strings.HasPrefix(r.URL.Path, prefix+"datasources")) {
					parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
					kind := strings.TrimSuffix(parts[0], "s")
					w.Header().Set("Content-Type", "application/xml")
					if len(parts) == 1 {
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="%d"/><%s>`, r.URL.Query().Get("pageSize"), len(sources), parts[0])
					} else {
						fmt.Fprint(w, `<tsResponse>`)
					}
					for _, item := range sources {
						if len(parts) > 1 && parts[1] != item.id {
							continue
						}
						fmt.Fprintf(w, `<%s id="%s" name="%s" fileType="tfl"><project id="%s" name="Project"/></%s>`, kind, item.id, item.name, item.project, kind)
					}
					if len(parts) == 1 {
						fmt.Fprintf(w, `</%s>`, parts[0])
					}
					fmt.Fprint(w, `</tsResponse>`)
					return
				}
				if r.URL.Path == "/api/metadata/graphql" {
					var request struct {
						Query     string
						Variables map[string]any
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					id, _ := request.Variables["rootLuid"].(string)
					connection := "flowsConnection"
					if strings.Contains(request.Query, "publishedDatasourcesConnection(") {
						connection = "publishedDatasourcesConnection"
					}
					if meta, ok := request.Variables["id"].(string); ok {
						typ := "Flow"
						if connection == "publishedDatasourcesConnection" {
							typ = "PublishedDatasource"
						}
						if writeTypedNeighbors(t, w, request.Query, map[string]any{"__typename": typ, "id": meta, "luid": strings.TrimPrefix(meta, connection+"-"), "name": "Root"}, nil) {
							return
						}
					}
					node := map[string]any{"id": connection + "-" + id, "luid": id, "name": "Root"}
					for _, relation := range []string{"upstreamDatabasesConnection", "upstreamTablesConnection", "downstreamDatabasesConnection", "downstreamTablesConnection", "upstreamDatasourcesConnection", "upstreamFlowsConnection", "upstreamLinkedFlowsConnection", "downstreamDatasourcesConnection", "downstreamLinkedFlowsConnection", "downstreamWorkbooksConnection"} {
						node[relation] = map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{connection: map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{node}}}}); err != nil {
						t.Error(err)
					}
					return
				}
				base.Config.Handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			root := createNamedWorkspace(t, options.ConfigPath, "work")
			var out bytes.Buffer
			code := app.Run(t.Context(), []string{"catalog", "lineage", "pull", "--environment", "test", "--workspace", "work", "--batch-file", writePullIdentityBatch(t, tc.items), "--json"}, &out, options)
			if tc.count == 0 {
				if code == 0 || !strings.Contains(out.String(), "duplicates") {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
			} else if code != 0 {
				t.Fatalf("code=%d output=%s", code, out.String())
			}
			paths := requirePullIdentityArtifacts(t, root, "lineage/*", tc.count)
			for _, path := range paths {
				data, err := os.ReadFile(filepath.Join(path, "metadata.json"))
				var metadata artifact.LineageMetadata
				if err != nil || json.Unmarshal(data, &metadata) != nil || metadata.TableauID == "" || metadata.ResourceKind == "" {
					t.Fatalf("metadata=%s err=%v", data, err)
				}
				graph, err := os.ReadFile(filepath.Join(path, "lineage.json"))
				if err != nil || !bytes.Contains(graph, []byte(`"rest_luid": "`+metadata.TableauID+`"`)) {
					t.Fatalf("graph=%s err=%v", graph, err)
				}
			}
			if mutations.Load() != 0 {
				t.Fatalf("remote mutations=%d", mutations.Load())
			}
		})
	}
}

func TestLineageBatchUsesResolvedLocalDestinations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		items     string
		duplicate bool
	}{
		{"independent workspaces", `[{"id":"flow-1","workspace":"first"},{"id":"flow-1","workspace":"second"}]`, false},
		{"id and name aliases", `[{"id":"flow-1","workspace":"first"},{"name":"Daily Prep","project":"Department/Operations","workspace":"first"}]`, true},
		{"default workspace alias", `[{"id":"flow-1","workspace":"first"},{"id":"flow-1"}]`, true},
		{"different projections still own one output", `[{"id":"flow-1","workspace":"first","direction":"upstream"},{"id":"flow-1","workspace":"first","direction":"downstream"}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, mutations := newGroupOneTableauServer(t)
			defer server.Close()
			options := diagnosticOptions(t, server)
			first := createNamedWorkspace(t, options.ConfigPath, "first")
			second := createNamedWorkspace(t, options.ConfigPath, "second")
			runGroupOneCLI(t, options, "workspace", "set-default", "first")
			batch := writePullIdentityBatch(t, tc.items)
			var out bytes.Buffer
			code := app.Run(t.Context(), []string{"catalog", "lineage", "pull", "--kind", "flow", "--environment", "test", "--batch-file", batch, "--json"}, &out, options)
			if tc.duplicate {
				if code == 0 || !strings.Contains(out.String(), "duplicates") {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
				requirePullIdentityArtifacts(t, first, "lineage/flow", 0)
				requirePullIdentityArtifacts(t, second, "lineage/flow", 0)
			} else {
				if code != 0 {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
				for _, root := range []string{first, second} {
					paths := requirePullIdentityArtifacts(t, root, "lineage/flow", 1)
					data, err := os.ReadFile(filepath.Join(paths[0], "lineage.json"))
					if err != nil || !bytes.Contains(data, []byte(`"rest_luid": "flow-1"`)) {
						t.Fatalf("lineage=%s err=%v", data, err)
					}
				}
			}
			if mutations.Load() != 0 {
				t.Fatalf("remote mutations=%d", mutations.Load())
			}
		})
	}
}

func TestPulsePullBatchUsesResolvedLocalDestinations(t *testing.T) {
	for _, tc := range []struct {
		name, items string
		duplicate   bool
	}{
		{"independent workspaces", `[{"workspace":"portable"},{"workspace":"second"}]`, false},
		{"default workspace alias", `[{"workspace":"portable"},{}]`, true},
		{"different overwrite settings still own one output", `[{"workspace":"portable","overwrite":false},{"workspace":"portable","overwrite":true}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPulsePreflightFixture(t)
			second := createNamedWorkspace(t, fixture.options.ConfigPath, "second")
			runGroupOneCLI(t, fixture.options, "workspace", "set-default", "portable")
			before, err := os.ReadFile(filepath.Join(fixture.directory, "bundle.json"))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			code := app.Run(t.Context(), []string{"pulse", "definition", "pull", "--id", "source-definition", "--batch-file", writePullIdentityBatch(t, tc.items), "--json"}, &out, fixture.options)
			if tc.duplicate {
				if code == 0 || !strings.Contains(out.String(), "duplicates") {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
				requirePullIdentityArtifacts(t, second, "pulse-definition", 0)
				after, err := os.ReadFile(filepath.Join(fixture.directory, "bundle.json"))
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("existing bundle changed: err=%v", err)
				}
			} else {
				if code != 0 {
					t.Fatalf("code=%d output=%s", code, out.String())
				}
				paths := requirePullIdentityArtifacts(t, second, "pulse-definition", 1)
				after, err := os.ReadFile(filepath.Join(paths[0], "bundle.json"))
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("independent bundle differs: err=%v", err)
				}
			}
		})
	}
}

func writePullIdentityBatch(t *testing.T, items string) string {
	t.Helper()
	if !json.Valid([]byte(items)) {
		t.Fatal("invalid batch fixture")
	}
	path := filepath.Join(t.TempDir(), "batch.json")
	if err := os.WriteFile(path, []byte(`{"items":`+items+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func requirePullIdentityArtifacts(t *testing.T, root, kind string, count int) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, "artifacts", filepath.FromSlash(kind), "*"))
	if err != nil || len(paths) != count {
		t.Fatalf("artifacts=%v want=%d err=%v", paths, count, err)
	}
	return paths
}

func TestContentPullBatchRejectsAliasedDestinations(t *testing.T) {
	for _, tc := range []struct{ kind, items string }{
		{"workbook", `[{"id":"wb-1","include-extract":true},{"name":"Shared Workbook","project":"Operations","include-extract":false}]`},
		{"flow", `[{"name":"Shared Flow","project":"Operations"},{"id":"flow-1"}]`},
		{"flow", `[{"id":["other","flow-1"],"workspace":"work"},{"name":"Shared Flow","project":"Operations","workspace":"WORK"}]`},
		{"datasource", `[{"id":"ds-1"},{"name":"Shared Datasource","project":"Operations"}]`},
		{"workbook", `[{"id":"wb-1","workspace":"work"},{"id":"wb-1","workspace":"WORK"}]`},
		{"workbook", `[{"id":"wb-1","workspace":"work"},{"id":"wb-1"}]`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			fixture := projectSelectorFixture(t)
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/3.29/sites/site-1/workbooks/wb-1":
					fmt.Fprint(w, `<tsResponse><workbook id="wb-1" name="Shared Workbook"><project id="project-1" name="Operations"/></workbook></tsResponse>`)
				case "/api/3.29/sites/site-1/workbooks/wb-1/content":
					w.Header().Set("Content-Disposition", `attachment; filename="Shared.twb"`)
					fmt.Fprintf(w, `<workbook extract="%s"/>`, r.URL.Query().Get("includeExtract"))
				default:
					fixture(w, r)
				}
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			root := createNamedWorkspace(t, options.ConfigPath, "work")
			runGroupOneCLI(t, options, "workspace", "set-default", "work")
			var out bytes.Buffer
			code := app.Run(t.Context(), []string{"content", tc.kind, "pull", "--environment", "test", "--batch-file", writePullIdentityBatch(t, tc.items), "--json"}, &out, options)
			if code == 0 || !strings.Contains(out.String(), "batch item 2 duplicates batch item 1") {
				t.Fatalf("code=%d output=%s", code, out.String())
			}
			requirePullIdentityArtifacts(t, root, tc.kind, 0)
		})
	}
}

func TestContentPullBatchKeepsIndependentRows(t *testing.T) {
	server, _ := newGroupOneTableauServer(t)
	defer server.Close()
	options := diagnosticOptions(t, server)
	first := createNamedWorkspace(t, options.ConfigPath, "first")
	second := createNamedWorkspace(t, options.ConfigPath, "second")
	items := `[{"name":"Daily Copy","project":"Department/Operations","workspace":"first"},{"id":"flow-1","workspace":"first"},{"name":"Daily Prep","project":"Department/Operations","workspace":"second"},{"id":"flow-1","workspace":"missing"}]`
	code, doc := resultContractJSON(t, []string{"content", "flow", "pull", "--batch-file", writePullIdentityBatch(t, items)}, options)
	rows, _ := doc["items"].([]any)
	if code != 1 || len(rows) != 4 {
		t.Fatalf("code=%d doc=%v", code, doc)
	}
	for i, want := range []string{"failed", "succeeded", "succeeded", "failed"} {
		if contractObject(t, rows[i])["status"] != want {
			t.Fatalf("row %d doc=%v", i+1, doc)
		}
	}
	for _, root := range []string{first, second} {
		requirePullIdentityArtifacts(t, root, "flow", 1)
	}
}

func TestContentPullBatchKeepsNestedIDs(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		t.Run(kind, func(t *testing.T) {
			fixture := projectSelectorFixture(t)
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/3.29/sites/site-1/"+kind+"s/found" {
					fmt.Fprintf(w, `<tsResponse><%[1]s id="found" name="Found"><project id="project-1" name="Operations"/></%[1]s></tsResponse>`, kind)
					return
				}
				fixture(w, r)
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			root := createNamedWorkspace(t, options.ConfigPath, "work")
			args := []string{"content", kind, "pull", "--workspace", "work", "--preview"}
			items := `[{"id":["missing","found","invalid "]}]`
			if kind == "flow" {
				args = append(args, "--id", "missing", "--id", "found", "--id", "invalid ")
				items = `[{}]`
			}
			code, doc := resultContractJSON(t, append(args, "--batch-file", writePullIdentityBatch(t, items)), options)
			rows, _ := doc["items"].([]any)
			if code != 1 || len(rows) != 1 || contractObject(t, rows[0])["status"] != "failed" {
				t.Fatalf("code=%d doc=%v", code, doc)
			}
			row := contractObject(t, rows[0])
			results, _ := contractObject(t, row["result"])["items"].([]any)
			want := []struct{ selector, status string }{
				{"missing", "failed"},
				{"found", "succeeded"},
				{"invalid ", "failed"}, // An inexact LUID fails during preparation.
			}
			if len(results) != len(want) {
				t.Fatalf("doc=%v", doc)
			}
			for i, expected := range want {
				item := contractObject(t, results[i])
				if item["selector"] != expected.selector || item["status"] != expected.status {
					t.Fatalf("item %d=%v", i+1, item)
				}
			}
			requirePullIdentityArtifacts(t, root, kind, 0)
		})
	}
}

func TestContentPullRejectsReplacedWorkspace(t *testing.T) {
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		for _, phase := range []string{"lookup", "download"} {
			t.Run(kind+"/"+phase, func(t *testing.T) {
				var root, replacement string
				fixture := projectSelectorFixture(t)
				detail := "/api/3.29/sites/site-1/" + kind + "s/found"
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case detail:
						if phase == "lookup" {
							if err := os.Rename(root, root+".old"); err != nil {
								t.Error(err)
							}
							if err := os.Rename(replacement, root); err != nil {
								t.Error(err)
							}
						}
						fmt.Fprintf(w, `<tsResponse><%[1]s id="found" name="Found"><project id="project-1" name="Operations"/></%[1]s></tsResponse>`, kind)
					case detail + "/content":
						if phase == "download" {
							// Leave the staged payload available, but change its workspace identity.
							manifest, err := os.ReadFile(filepath.Join(replacement, "tadx.yaml"))
							if err != nil {
								t.Error(err)
							}
							if err := os.WriteFile(filepath.Join(root, "tadx.yaml"), manifest, 0o600); err != nil {
								t.Error(err)
							}
						}
						ext := map[string]string{"workbook": "twb", "datasource": "tds", "flow": "tfl"}[kind]
						w.Header().Set("Content-Disposition", `attachment; filename="Found.`+ext+`"`)
						if kind == "flow" {
							fmt.Fprint(w, `{"nodes":{}}`)
						} else {
							fmt.Fprintf(w, "<%s/>", kind)
						}
					default:
						fixture(w, r)
					}
				}))
				defer server.Close()
				options := diagnosticOptions(t, server)
				root = createNamedWorkspace(t, options.ConfigPath, "work")
				replacement = createNamedWorkspace(t, options.ConfigPath, "replacement")
				args := []string{"content", kind, "pull", "--workspace", "work", "--batch-file", writePullIdentityBatch(t, `[{"id":"found"}]`)}
				code, doc := resultContractJSON(t, args, options)
				if code != 1 || !strings.Contains(fmt.Sprint(doc), "workspace identity changed") {
					t.Errorf("code=%d doc=%v", code, doc)
				}
				requirePullIdentityArtifacts(t, root, kind, 0)
				if phase == "lookup" {
					if _, err := os.Stat(filepath.Join(root, ".tadx", "tmp")); !os.IsNotExist(err) {
						t.Errorf("staging created in replacement workspace: %v", err)
					}
				}
			})
		}
	}
}

type replaceWorkspaceTransport struct {
	http.RoundTripper
	path, root, replacement string
}

func (tr replaceWorkspaceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == tr.path {
		if err := os.Rename(tr.root, tr.root+".old"); err != nil {
			return nil, err
		}
		if err := os.Rename(tr.replacement, tr.root); err != nil {
			return nil, err
		}
	}
	return tr.RoundTripper.RoundTrip(req)
}

func TestSinglePullRejectsReplacedWorkspace(t *testing.T) {
	for _, kind := range []string{"lineage/flow", "pulse-definition"} {
		t.Run(kind, func(t *testing.T) {
			var options app.Options
			var path string
			var args []string
			if kind == "lineage/flow" {
				server, _ := newGroupOneTableauServer(t)
				defer server.Close()
				options = diagnosticOptions(t, server)
				path = "/api/3.29/sites/site-1/flows/flow-1"
				args = []string{"catalog", "lineage", "pull", "--kind", "flow", "--id", "flow-1", "--environment", "test"}
			} else {
				options = newPulsePreflightFixture(t).options
				path = "/api/-/pulse/definitions/source-definition"
				args = []string{"pulse", "definition", "pull", "--id", "source-definition"}
			}
			root := createNamedWorkspace(t, options.ConfigPath, "work")
			replacement := createNamedWorkspace(t, options.ConfigPath, "replacement")
			options.HTTPClient.Transport = replaceWorkspaceTransport{options.HTTPClient.Transport, path, root, replacement}
			code, doc := resultContractJSON(t, append(args, "--workspace", "work"), options)
			if code != 1 || !strings.Contains(fmt.Sprint(doc), "workspace identity changed") {
				t.Errorf("code=%d doc=%v", code, doc)
			}
			requirePullIdentityArtifacts(t, root, kind, 0)
		})
	}
}
