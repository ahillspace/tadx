package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	ds "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/operationrun"
	"github.com/ahillspace/tadx/internal/value"
)

func TestTDSColumnVerbsGuardAndVerifyTheExactEdit(t *testing.T) {
	workflow := newTDSWorkflowCLI(t)
	workflow.options = withSiteMutationConsent(t, workflow.options, true)
	workflow.ds(true, "checkout", "--id", fixtureTDSOriginal)
	for _, tc := range []struct{ property, value string }{
		{"caption", "Revenue revised"}, {"role", "MEASURE"}, {"type", "CONTINUOUS"},
	} {
		op := "set-column-" + tc.property
		t.Run(op, func(t *testing.T) {
			h := *workflow
			h.t = t
			args := []string{op, "--work-copy", fixtureTDSCopy, "--field", "Sales", "--" + tc.property, tc.value}
			before := h.fixture.writeCount()
			policy := h.options.managedPolicy.(fixtureManagedPolicy)
			delete(policy.allowed, "datasource."+op)
			requireTDSJSON(t, h.ds(false, append(args, "--preview")...), "policy.denied")
			policy.allowed["datasource."+op] = true
			h.options = withSiteMutationConsent(t, h.options, false)
			requireTDSJSON(t, h.ds(false, args...), "mutation.disabled")
			var preview ds.EditOutput
			data := h.ds(true, append(args, "--preview")...)
			if err := json.Unmarshal([]byte(data), &preview); err != nil || preview.PreviewToken == "" || len(preview.Items) != 1 || preview.Items[0].Op != op || preview.Items[0].Intended.Value != tc.value {
				t.Fatalf("unexpected direct preview: %s", data)
			}
			h.options = withSiteMutationConsent(t, h.options, true)
			h.ds(false, append(args, "--expect-preview", "wrong")...)
			if h.fixture.writeCount() != before {
				t.Fatal("policy refusal, preview or mismatched token submitted the edit")
			}
			out := h.ds(true, append(args, "--expect-preview", preview.PreviewToken)...)
			requireTDSJSON(t, out, `"status":"verified"`, `"work_copy_luid":"`+fixtureTDSCopy+`"`, tc.value)
			if h.fixture.writeCount() != before+1 {
				t.Fatal("direct verb did not submit exactly one edit")
			}
		})
	}
}

func TestTDSColumnPreflightDistinguishesNamedAbsenceAndAmbiguousRefusal(t *testing.T) {
	h := newTDSWorkflowCLI(t)
	h.options = withSiteMutationConsent(t, h.options, true)
	h.ds(true, "checkout", "--id", fixtureTDSOriginal)
	args := []string{"set-column-caption", "--work-copy", fixtureTDSCopy, "--field", "Missing", "--caption", "New", "--preview"}
	out := h.ds(false, args...)
	requireTDSJSON(t, out, "no column with the requested exact name", `"outcome":"not_attempted"`)
	if strings.Contains(out, "upstream_cause") {
		t.Fatal("a local edit validation failure was reported as an upstream error")
	}
	h.fixture.mu.Lock()
	h.fixture.auditProbe = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/workcopy/"+fixtureTDSCopy) {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":"403004","summary":"Forbidden"}}`)
		return true
	}
	h.fixture.mu.Unlock()
	out = h.ds(false, args...)
	requireTDSJSON(t, out, `"upstream_code":"403004"`, "missing or invisible target", "--field Missing", `"presence":"unknown"`)
	if h.fixture.writeCount() != 1 {
		t.Fatal("preflight submitted an edit")
	}
}

func TestTDSInspectionRejectsConflictingDisplayFlagsOffline(t *testing.T) {
	h := newTDSWorkflowCLI(t)
	h.fixture.auditProbe = func(_ http.ResponseWriter, r *http.Request) bool {
		t.Errorf("invalid display selection reached Tableau: %s", r.URL.Path)
		return false
	}
	for _, args := range [][]string{
		{"elements", "--id", fixtureTDSOriginal, "--limit", "0"},
		{"elements", "--id", fixtureTDSOriginal, "--limit", "-1"},
		{"elements", "--id", fixtureTDSOriginal, "--limit", "3", "--all"},
		{"elements", "--id", fixtureTDSOriginal, "--all", "--field", "Sales"},
		{"work-copy", "--work-copy", fixtureTDSCopy, "--limit", "1", "--table", "Orders"},
		{"work-copy", "--attempts", "--all"},
		{"work-copy", "--attempt", "earlier", "--verify", "--limit", "1"},
		{"work-copy", "--from-changes", "intent.yaml", "--limit", "1"},
	} {
		out := h.ds(false, args...)
		if !strings.Contains(out, "limit") && !strings.Contains(out, "all") {
			t.Errorf("unexpected display selection failure for %v: %s", args, out)
		}
	}
}

func TestTDSCheckoutAttemptShowsHistoryAndChecksCurrentReachability(t *testing.T) {
	h := newTDSWorkflowCLI(t)
	h.options = withSiteMutationConsent(t, h.options, true)
	var created ds.LifecycleOutput
	if err := json.Unmarshal([]byte(h.ds(true, "checkout", "--id", fixtureTDSOriginal)), &created); err != nil || created.Checkout == nil || created.AttemptID == "" {
		t.Fatalf("missing checkout receipt: %+v (%v)", created, err)
	}
	data, err := h.process("content", "datasource", "work-copy", "--attempts", "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	requireTDSJSON(t, string(data), `"source_name":"Source"`, `"acknowledged_at":"`+created.Checkout.AcknowledgedAt+`"`, `"updated_at":"`, created.AttemptID)

	h.options = withSiteMutationConsent(t, h.options, false)
	verify := []string{"work-copy", "--attempt", created.AttemptID, "--verify"}
	reads := 0
	setResponse := func(status int, code, summary string) {
		h.fixture.mu.Lock()
		defer h.fixture.mu.Unlock()
		h.fixture.auditProbe = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.Contains(r.URL.Path, "/tds/") {
				return false
			}
			reads++
			if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/workcopy/"+fixtureTDSCopy) || r.URL.RawQuery != "elementType=Column" {
				t.Errorf("unexpected reachability probe %s %s", r.Method, r.URL)
			}
			if status == 200 {
				return false
			}
			w.Header().Set("X-Request-Id", "current-read")
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"code":%q,"summary":%q}}`, code, summary)
			return true
		}
	}
	setResponse(200, "", "")
	out := h.ds(true, verify...)
	requireTDSJSON(t, out, `"verification":"reachable"`, fixtureTDSCopy, `"reason":"read_confirmed"`)
	for _, summary := range []string{"Forbidden", "Permission denied"} {
		setResponse(403, "403004", summary)
		out = h.ds(false, verify...)
		requireTDSJSON(t, out, `"verification":"unknown"`, `"outcome":"confirmed"`, `"upstream_code":"403004"`, `"permission":"unknown"`, "missing or invisible target", "current-read")
	}
	setResponse(405, "405001", "Method not allowed")
	out = h.ds(false, verify...)
	requireTDSJSON(t, out, `"verification":"unknown"`, `"reason":"provider_refusal_unclassified"`, "scope of the restriction unknown")
	setResponse(405, "405001", "This method is not supported on this site.")
	out = h.ds(false, verify...)
	requireTDSJSON(t, out, `"verification":"unknown"`, `"reason":"method_unsupported_on_site"`, `"permission":"unknown"`)

	j, err := operationrun.DefaultTDSJournal()
	if err != nil {
		t.Fatal(err)
	}
	unresolved, err := j.Begin(t.Context(), value.TDSAttempt{
		Operation: "datasource.checkout", SourceLUID: fixtureTDSOriginal,
		Scope: value.TDSScope{Server: h.server.URL, SiteLUID: fixtureTDSSite, CallerLUID: "user-luid"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	unresolved.Status, unresolved.ReportedLUID = "unknown", fixtureTDSPublished
	if err := j.Record(t.Context(), unresolved); err != nil {
		t.Fatal(err)
	}
	out = h.ds(false, "work-copy", "--attempt", unresolved.ID, "--verify")
	requireTDSJSON(t, out, `"verification":"unknown"`, `"outcome":"unknown"`, "no acknowledged work-copy identity", fixtureTDSPublished)
	h.fixture.mu.Lock()
	defer h.fixture.mu.Unlock()
	if reads != 5 || len(h.fixture.writes) != 1 {
		t.Errorf("recovery made %d reads, writes %v", reads, h.fixture.writes)
	}
}
