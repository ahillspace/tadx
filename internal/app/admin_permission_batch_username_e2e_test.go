package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/admin/permission"
	"github.com/ahillspace/tadx/internal/app"
)

func TestPermissionCreateBatchFileResolvesUsernamesBeforeWrites(t *testing.T) {
	for _, preview := range []bool{true, false} {
		t.Run(fmt.Sprintf("preview=%t", preview), func(t *testing.T) {
			var mu sync.Mutex
			var signins, writes int
			var bodies []string
			savedRules := make(map[string]struct{ capability, mode string })
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodPost && r.URL.Path == "/api/3.29/auth/signin" {
					signins++
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"credentials":{"token":"token","site":{"id":"site-1"},"user":{"id":"admin"}}}`)
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/3.29/sites/site-1/users":
					_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="2"/><users><user id="u-a" name="alice"/><user id="u-b" name="bob"/></users></tsResponse>`, r.URL.Query().Get("pageSize"))
				case r.Method == http.MethodGet && r.URL.Path == "/api/3.29/sites/site-1/users/u-a":
					_, _ = io.WriteString(w, `<tsResponse><user id="u-a" name="alice"/></tsResponse>`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/3.29/sites/site-1/users/u-b":
					_, _ = io.WriteString(w, `<tsResponse><user id="u-b" name="bob"/></tsResponse>`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/3.29/sites/site-1/workbooks/w1/permissions":
					var rules strings.Builder
					for _, user := range []struct {
						id string
					}{
						{id: "u-a"},
						{id: "u-b"},
					} {
						rule, ok := savedRules[user.id]
						if !ok {
							continue
						}
						fmt.Fprintf(&rules, `<granteeCapabilities><user id="%s"/><capabilities><capability name="%s" mode="%s"/></capabilities></granteeCapabilities>`, user.id, rule.capability, rule.mode)
					}
					fmt.Fprintf(w, `<tsResponse><permissions><workbook id="w1"/>%s</permissions></tsResponse>`, rules.String())
				case r.Method == http.MethodPut && r.URL.Path == "/api/3.29/sites/site-1/workbooks/w1/permissions":
					body, _ := io.ReadAll(r.Body)
					bodies = append(bodies, string(body))
					writes++
					if strings.Contains(string(body), `id="u-a"`) {
						savedRules["u-a"] = struct{ capability, mode string }{capability: "Read", mode: "Allow"}
						_, _ = io.WriteString(w, `<tsResponse><permissions><granteeCapabilities><user id="u-a"/><capabilities><capability name="Read" mode="Allow"/></capabilities></granteeCapabilities></permissions></tsResponse>`)
						return
					}
					savedRules["u-b"] = struct{ capability, mode string }{capability: "Write", mode: "Deny"}
					_, _ = io.WriteString(w, `<tsResponse><permissions><granteeCapabilities><user id="u-b"/><capabilities><capability name="Write" mode="Deny"/></capabilities></granteeCapabilities></permissions></tsResponse>`)
				default:
					t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()
			config := filepath.Join(t.TempDir(), "tadx.yaml")
			if err := os.WriteFile(config, []byte(fmt.Sprintf("version: 1\nenvironments:\n  test:\n    url: %s\n    site_content_url: marketing\n    auth:\n      type: pat\n      pat_name_env: BATCH_PAT_NAME\n      pat_secret_env: BATCH_PAT_SECRET\n", server.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			batch := filepath.Join(t.TempDir(), "rules.json")
			if err := os.WriteFile(batch, []byte(`{"items":[{"kind":"workbook","id":"w1","principal-type":"user","principal-username":"alice","capability":"Read","mode":"Allow"},{"kind":"workbook","id":"w1","principal-type":"user","principal-username":"bob","capability":"Write","mode":"Deny"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BATCH_PAT_NAME", "name")
			t.Setenv("BATCH_PAT_SECRET", "secret")
			args := []string{"admin", "permission", "create", "--batch-file", batch, "--environment", "test"}
			if preview {
				args = append(args, "--preview")
			}
			var output bytes.Buffer
			opts := withSiteMutationConsent(t, app.Options{ConfigPath: config, HTTPClient: server.Client()}, true)
			code := app.Run(context.Background(), args, &output, opts)
			// Items run in parallel, so write bodies are ordered by grantee.
			sort.SliceStable(bodies, func(i, j int) bool {
				return strings.Contains(bodies[i], `id="u-a"`) && !strings.Contains(bodies[j], `id="u-a"`)
			})
			if code != 0 || signins != 1 || (preview && (writes != 0 || len(savedRules) != 0)) || (!preview && (writes != 2 || len(savedRules) != 2 || !strings.Contains(bodies[0], `id="u-a"`) || !strings.Contains(bodies[1], `id="u-b"`))) {
				t.Fatalf("code=%d signins=%d writes=%d bodies=%v output=%s", code, signins, writes, bodies, output.String())
			}
		})
	}
}

func TestPermissionCapabilitiesSharePrincipal(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "name")
	t.Setenv("PROD_PAT_SECRET", "secret")
	for _, verb := range []string{"create", "delete"} {
		for _, tt := range []struct {
			name                       string
			preview, missing, conflict bool
			wantCode                   int
			wantReads                  int32
		}{
			{name: "preview", preview: true, wantReads: 1},
			{name: "mixed modes", preview: true, conflict: true, wantCode: 1, wantReads: 1},
			{name: "unchanged execution", wantReads: 4},
			{name: "missing username", missing: true, wantCode: 1},
		} {
			t.Run(verb+"/"+tt.name, func(t *testing.T) {
				var lookups, checks, reads atomic.Int32
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "POST /api/3.29/auth/signin":
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, `{"credentials":{"token":"token","site":{"id":"site-1"},"user":{"id":"admin"}}}`)
					case "GET /api/3.29/sites/site-1/users":
						// A second lookup would bind the same name to a different user.
						id := lookups.Add(1)
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="%s" totalAvailable="1"/><users><user id="u%d" name="alice"/></users></tsResponse>`, r.URL.Query().Get("pageSize"), id)
					case "GET /api/3.29/sites/site-1/users/u1", "GET /api/3.29/sites/site-1/users/u2":
						checks.Add(1)
						fmt.Fprintf(w, `<tsResponse><user id="%s" name="alice"/></tsResponse>`, filepath.Base(r.URL.Path))
					case "GET /api/3.29/sites/site-1/workbooks/w1/permissions":
						reads.Add(1)
						rules := `<capability name="Read" mode="Allow"/>`
						if tt.conflict {
							rules += `<capability name="Write" mode="Deny"/>`
						} else if !tt.preview {
							if verb == "create" {
								rules += `<capability name="Write" mode="Allow"/>`
							} else {
								rules = ""
							}
						}
						fmt.Fprintf(w, `<tsResponse><permissions><workbook id="w1"/><granteeCapabilities><user id="u1"/><capabilities>%s</capabilities></granteeCapabilities></permissions></tsResponse>`, rules)
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer server.Close()
				username := "alice"
				if tt.missing {
					username = "missing"
				}
				args := []string{"admin", "permission", verb, "--environment", "production", "--kind", "workbook", "--id", "w1", "--principal-type", "user", "--principal-username", username, "--capability", "Read", "--capability", "Write", "--mode", "Allow", "--json"}
				if tt.preview {
					args = append(args, "--preview")
				}
				var stdout bytes.Buffer
				opts := withSiteMutationConsent(t, app.Options{ConfigPath: writePhaseOneConfig(t, server.URL), HTTPClient: server.Client()}, !tt.preview)
				code := app.Run(context.Background(), args, &stdout, opts)
				var batch struct {
					Items []struct {
						Selector, Status string
						Result           permission.FullResult
						Error            struct{ ID string }
					}
				}
				if err := json.Unmarshal(stdout.Bytes(), &batch); err != nil || code != tt.wantCode || len(batch.Items) != 2 || lookups.Load() != 1 || checks.Load() != tt.wantReads || reads.Load() != tt.wantReads {
					t.Fatalf("code=%d lookups=%d checks=%d reads=%d output=%s", code, lookups.Load(), checks.Load(), reads.Load(), stdout.String())
				}
				for i, capability := range []string{"Read", "Write"} {
					item := batch.Items[i]
					if item.Selector != capability {
						t.Fatalf("wrong order: %s", stdout.String())
					}
					if tt.missing || (tt.conflict && i == 1) {
						reason := "failed"
						if tt.conflict {
							reason = map[string]string{"create": "rule_conflict", "delete": "mode_mismatch"}[verb]
						}
						if item.Status != "failed" || item.Error.ID != "admin.permission."+verb+"."+reason {
							t.Fatalf("missing item error: %s", stdout.String())
						}
						continue
					}
					plan := item.Result.Plan
					wantChange := "none"
					if tt.preview && (verb == "create" && i == 1 || verb == "delete" && i == 0) {
						wantChange = verb
					}
					if item.Status != "succeeded" || plan.Target.PrincipalLUID != "u1" || plan.Target.Capability != capability || plan.Change != wantChange {
						t.Fatalf("unexpected plan: %s", stdout.String())
					}
				}
			})
		}
	}
}
