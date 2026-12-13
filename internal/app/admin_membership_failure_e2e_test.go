package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/admin/group/member"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestMembershipRevalidationAndFailuresThroughCLI(t *testing.T) {
	for _, operation := range []string{"add", "remove"} {
		for _, scenario := range []string{"missing group", "incomplete", "unchanged", "rejected", "unavailable", "malformed", "lost"} {
			t.Run(operation+"/"+scenario, func(t *testing.T) {
				var groups, members, writes atomic.Int32
				server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if diagnosticSignIn(w, r) {
						return
					}
					switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/3.29/sites/site-1/") {
					case "GET users":
						fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><users><user id="u" name="alice"/></users></tsResponse>`)
					case "GET groups":
						groups.Add(1)
						fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><groups><group id="g" name="Authors"/></groups></tsResponse>`)
					case "GET groups/g/users":
						read := members.Add(1)
						if read == 2 && scenario == "missing group" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						total, users := 0, ""
						if (operation == "remove") != (scenario == "unchanged") {
							total, users = 1, `<user id="u" name="alice"/>`
						}
						if read == 2 && scenario == "incomplete" {
							total++
						}
						fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="%d"/><users>%s</users></tsResponse>`, total, users)
					case "POST groups/g/users", "DELETE groups/g/users/u":
						writes.Add(1)
						if (operation == "add") != (r.Method == http.MethodPost) {
							t.Errorf("unexpected %s for %s", r.Method, operation)
						}
						w.Header().Set("X-Tableau-Request-Id", "write-id")
						switch scenario {
						case "lost":
							panic(http.ErrAbortHandler)
						case "rejected":
							w.WriteHeader(http.StatusForbidden)
						case "unavailable":
							w.WriteHeader(http.StatusServiceUnavailable)
						case "malformed":
							w.WriteHeader(http.StatusOK)
						default:
							t.Errorf("unexpected write for %s", scenario)
						}
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				args := []string{"admin", "group-member", operation, "--environment", "test", "--group-id", "g"}
				if scenario == "unavailable" {
					args = append(args, "--user-id", "u")
				} else {
					args = append(args, "--username", "alice", "--json")
				}
				var out strings.Builder
				code := app.Run(t.Context(), args, &out, diagnosticOptions(t, server))
				raw := out.String()
				if groups.Load() != 1 || members.Load() != 2 {
					t.Errorf("groups=%d members=%d %s", groups.Load(), members.Load(), raw)
				}
				switch scenario {
				case "missing group", "incomplete":
					if code != 1 || writes.Load() != 0 || !strings.Contains(raw, operation+".revalidate") {
						t.Fatalf("code=%d writes=%d %s", code, writes.Load(), raw)
					}
					return
				case "unchanged":
					if code != 0 || writes.Load() != 0 || !strings.Contains(raw, `"evidence":"prewrite_read"`) {
						t.Fatalf("code=%d writes=%d %s", code, writes.Load(), raw)
					}
					return
				}
				if code != 1 || writes.Load() != 1 || strings.Contains(raw, "--preview") || strings.Contains(raw, "membership:") || strings.Contains(raw, "evidence:") || strings.Contains(raw, `"membership"`) || strings.Contains(raw, `"evidence"`) {
					t.Fatalf("code=%d writes=%d %s", code, writes.Load(), raw)
				}
				if scenario == "unavailable" {
					for _, want := range []string{"phase: submission", "outcome: unknown", "retryable: false", "status: unknown", "group_luid: g", "user_luid: u", "tableau_request_id: write-id", "group inspect --id g --members"} {
						if !strings.Contains(raw, want) {
							t.Errorf("missing %q in %s", want, raw)
						}
					}
					return
				}
				var doc struct {
					Error  errs.Payload
					Output member.Output
				}
				if err := json.Unmarshal([]byte(raw), &doc); err != nil {
					t.Fatalf("%v %s", err, raw)
				}
				outcome, requestID := errs.OutcomeUnknown, "write-id"
				if scenario == "rejected" {
					outcome = errs.OutcomeNotApplied
				}
				if scenario == "lost" {
					requestID = ""
				}
				e, plan, result := doc.Error, doc.Output.Plan, doc.Output.Result
				if e.Phase != errs.PhaseSubmission || e.Outcome != outcome || e.Retryable == nil || *e.Retryable || e.TableauRequestID != requestID || !strings.Contains(e.CorrectiveAction, "group inspect --id g --members") {
					t.Fatalf("wrong recovery %s", raw)
				}
				if plan.Mode != "execute" || plan.GroupLUID != "g" || plan.UserLUID != "u" || plan.Username != "alice" || result == nil || result.Status != string(outcome) || result.GroupLUID != "g" || result.UserLUID != "u" || result.TableauRequestID != requestID {
					t.Fatalf("wrong receipt %s", raw)
				}
			})
		}
	}
}
