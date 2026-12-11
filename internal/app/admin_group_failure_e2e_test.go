package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/admin/group"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestGroupCreateCollisionThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		reads int32
		want  []string
	}{
		{"preview", []string{"--preview"}, 1, []string{"phase: validation", "outcome: not_attempted", "resource: Authors"}},
		{"revalidation", []string{"--json"}, 2, []string{`"phase":"validation"`, `"outcome":"not_attempted"`, `"resource":"Authors"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/groups") {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
					return
				}
				if reads.Add(1) < tc.reads {
					fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><groups/></tsResponse>`)
					return
				}
				fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><groups><group id="g" name="Authors"/></groups></tsResponse>`)
			}))
			defer server.Close()
			var out bytes.Buffer
			args := append([]string{"admin", "group", "create", "--environment", "test", "--name", "Authors"}, tc.args...)
			code := app.Run(t.Context(), args, &out, diagnosticOptions(t, server))
			if code != 1 || reads.Load() != tc.reads || !strings.Contains(out.String(), "group inspect --name Authors") {
				t.Fatalf("code=%d reads=%d %s", code, reads.Load(), out.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
		})
	}
}

func TestGroupWriteFailuresThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name, command, method string
		status                int
		body, failed, result  string
	}{
		{"create rejected", "create --name Authors", "POST", 403, "", "", ""},
		{"create unavailable", "create --name Authors", "POST", 503, "", "", ""},
		{"delete rejected", "delete --id g", "DELETE", 403, "", "", ""},
		{"delete unavailable", "delete --id g", "DELETE", 503, "", "", ""},
		{"delete lost", "delete --id g", "DELETE", 0, "", "", ""},
		{"delete wrong status", "delete --id g", "DELETE", 200, "", "", ""},
		{"missing identity", "update --id g --new-name After --set-members --member-id new", "PUT", 200, `<tsResponse><group name="After"/></tsResponse>`, "", "unknown"},
		{"wrong identity", "update --id g --new-name After --set-members --member-id new", "PUT", 200, `<tsResponse><group id="other" name="After"/></tsResponse>`, "", "unknown"},
		{"add rejected", "update --id g --set-members --member-id new", "POST", 403, "", "member.add:new", "failed"},
		{"add unavailable", "update --id g --set-members --member-id new", "POST", 503, "", "member.add:new", "unknown"},
		{"remove rejected", "update --id g --set-members", "DELETE", 403, "", "member.remove:old", "failed"},
		{"remove unavailable", "update --id g --set-members", "DELETE", 503, "", "member.remove:old", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			create := strings.HasPrefix(tc.command, "create")
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				if r.Method == http.MethodGet {
					switch {
					case strings.HasSuffix(r.URL.Path, "/users"):
						fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><users><user id="old" name="Old"/></users></tsResponse>`)
					case create:
						fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><groups/></tsResponse>`)
					default:
						fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="1"/><groups><group id="g" name="Before"/></groups></tsResponse>`)
					}
					return
				}
				writes.Add(1)
				if r.Method != tc.method {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("X-Tableau-Request-Id", "write-id")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			var out bytes.Buffer
			args := append([]string{"admin", "group"}, strings.Fields(tc.command)...)
			code := app.Run(t.Context(), append(args, "--environment", "test", "--json"), &out, diagnosticOptions(t, server))
			var doc struct {
				Error  errs.Payload
				Output group.UpdateOutput
			}
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatalf("%v %s", err, out.String())
			}
			target, hint := "g", "--id g"
			if create {
				target, hint = "Authors", "--name Authors"
			}
			outcome := errs.OutcomeUnknown
			if tc.status == 403 {
				outcome = errs.OutcomeNotApplied
			}
			e := doc.Error
			if code != 1 || writes.Load() != 1 || e.Phase != errs.PhaseSubmission || e.Outcome != outcome || e.Resource != target || e.Retryable == nil || *e.Retryable || !strings.Contains(e.CorrectiveAction, "group inspect "+hint) || (tc.status != 0 && e.TableauRequestID != "write-id") || e.Failed != tc.failed || len(e.Completed) != 0 {
				t.Fatalf("code=%d writes=%d %s", code, writes.Load(), out.String())
			}
			if res := doc.Output.Result; tc.result != "" && (res == nil || res.Status != tc.result || res.GroupLUID != "g" || res.Group != nil || res.Added != 0 || res.Removed != 0) {
				t.Fatalf("unexpected receipt %s", out.String())
			}
		})
	}
}

func TestGroupUpdateRejectsBlankDesiredMemberBeforeConnection(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
		w.WriteHeader(500)
	}))
	defer server.Close()
	args := []string{"admin", "group", "update", "--id", "g", "--environment", "test", "--new-name", "After", "--set-members", "--member-id", "   "}
	for _, opts := range [][]string{nil, {"--preview"}} {
		var out bytes.Buffer
		if code := app.Run(t.Context(), append(args, opts...), &out, diagnosticOptions(t, server)); code != 2 || !strings.Contains(out.String(), "admin.group.update.usage") {
			t.Errorf("code=%d %s", code, out.String())
		}
	}
}
