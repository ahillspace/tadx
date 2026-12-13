package app_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestPulseCreateRejectionDiagnosticsThroughCLI(t *testing.T) {
	for _, tt := range []struct {
		name, detail, want string
		status             int
	}{
		{name: "bad request", status: 400, detail: "Bad Request", want: "--preview --full"},
		{name: "validation detail", status: 400, detail: "Unsupported configuration diagnostic-session", want: "--preview --full"},
		{name: "not found after field discovery", status: 404, detail: "Not Found", want: "select the exact published datasource for a new metric definition in Tableau Pulse"},
		{name: "unspecified conflict", status: 409, detail: "Conflict", want: "equivalent definition"},
		{name: "reported duplicate", status: 409, detail: "Metric specification already exists", want: "equivalent definition"},
		{name: "uncertain response", status: 503, detail: "Service unavailable", want: "Reconcile"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			creates := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch r.URL.Path {
				case "/api/3.29/sites/site-1/datasources/ds-1":
					_, _ = io.WriteString(w, `<tsResponse><datasource id="ds-1" name="Orders"><project id="project-1" name="Test"/></datasource></tsResponse>`)
				case "/api/v1/vizql-data-service/read-metadata":
					_, _ = io.WriteString(w, `{"data":[{"fieldName":"Revenue","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Order Date","dataType":"DATE","fieldRole":"DIMENSION"},{"fieldName":"Region","dataType":"STRING","fieldRole":"DIMENSION"}]}`)
				case "/api/-/pulse/definitions":
					if r.Method == http.MethodGet {
						_, _ = io.WriteString(w, `{"definitions":[]}`)
						return
					}
					creates++
					w.Header().Set("X-Tableau-Request-Id", "rejected-create")
					w.WriteHeader(tt.status)
					if tt.status == http.StatusNotFound {
						_, _ = io.WriteString(w, `{"httpErrorCode":404,"message":"Not Found"}`)
						return
					}
					_, _ = fmt.Fprintf(w, `{"error":{"code":"%d","summary":"Request rejected","detail":%q}}`, tt.status, tt.detail)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			args := []string{"pulse", "definition", "create", "--environment", "test", "--name", "Revenue", "--datasource-id", "ds-1", "--measure-field", "Revenue", "--aggregation", "SUM", "--date-field", "Order Date", "--dimension", "Region", "--full"}
			var out bytes.Buffer
			options := diagnosticOptions(t, server)
			code := app.Run(context.Background(), args, &out, options)
			failure := decodeDiagnosticFailure(t, out.String())
			wantOutcome := errs.OutcomeNotApplied
			if tt.status == 503 {
				wantOutcome = errs.OutcomeUnknown
			}
			if failure.Phase != errs.PhaseSubmission || failure.Outcome != wantOutcome {
				t.Errorf("phase=%s outcome=%s, want submission/%s", failure.Phase, failure.Outcome, wantOutcome)
			}
			wantRecovery := commandhint.Command("--config", options.ConfigPath, "pulse", "definition", "list", "--datasource-id", "ds-1", "--full", "--environment", "test")
			if !strings.Contains(failure.CorrectiveAction, wantRecovery) {
				t.Errorf("mistargeted recovery: %s; want %s", failure.CorrectiveAction, wantRecovery)
			}
			for _, want := range []string{tt.want, "retryable: false", "rejected-create", strings.ReplaceAll(tt.detail, "diagnostic-session", "[REDACTED]")} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q: %s", want, out.String())
				}
			}
			if code == 0 || creates != 1 || strings.Contains(out.String(), "diagnostic-session") {
				t.Errorf("code=%d creates=%d output=%s", code, creates, out.String())
			}
		})
	}
}

// TestPulseCreateNamesEquivalentDefinitionBeforeSubmission covers Tableau's
// equivalence rule: a definition on the same datasource with the same measure,
// aggregation, time dimension, running total, temporality, and filters is
// rejected with a bare HTTP 409 whatever its name or dimensions.
func TestPulseCreateNamesEquivalentDefinitionBeforeSubmission(t *testing.T) {
	const equivalent = `"basic_specification":{"measure":{"field":"Revenue","aggregation":"AGGREGATION_SUM"},"time_dimension":{"field":"Order Date"},"filters":[]},"is_running_total":false,"temporality":"TEMPORALITY_OVER_TIME"`
	fixed := strings.Replace(equivalent, `"filters":[]`, `"filters":[{"field":"Region","operator":"OPERATOR_EQUAL","categorical_values":[{"string_value":"West"},{"string_value":"East"}]}]`, 1)
	for _, tt := range []struct {
		name, specification string
		rejected            bool
		filters             bool
	}{
		{name: "equivalent", specification: equivalent, rejected: true},
		{name: "aggregation", specification: strings.Replace(equivalent, "AGGREGATION_SUM", "AGGREGATION_MAX", 1)},
		{name: "time dimension", specification: strings.Replace(equivalent, `"field":"Order Date"`, `"field":"Ship Date"`, 1)},
		{name: "running total", specification: strings.Replace(equivalent, `"is_running_total":false`, `"is_running_total":true`, 1)},
		{name: "temporality", specification: strings.Replace(equivalent, "TEMPORALITY_OVER_TIME", "TEMPORALITY_LATEST_POINT_IN_TIME", 1)},
		{name: "filters unknown", specification: strings.Replace(equivalent, `,"filters":[]`, "", 1)},
		{name: "new filters", specification: equivalent, filters: true},
		{name: "existing filters", specification: fixed},
		{name: "equivalent filters", specification: fixed, filters: true, rejected: true},
		{name: "different filters", specification: strings.Replace(fixed, "West", "South", 1), filters: true},
		{name: "matching text mirror", specification: strings.Replace(fixed, `"operator":"OPERATOR_EQUAL",`, `"operator":"OPERATOR_EQUAL","values":["East","West"],`, 1), filters: true, rejected: true},
		{name: "legacy text values", specification: strings.Replace(fixed, `"categorical_values":[{"string_value":"West"},{"string_value":"East"}]`, `"values":["West","East"]`, 1), filters: true, rejected: true},
		{name: "conflicting text mirror", specification: strings.Replace(fixed, `"operator":"OPERATOR_EQUAL",`, `"operator":"OPERATOR_EQUAL","values":["East","South"],`, 1), filters: true},
		{name: "omitted default temporality", specification: strings.Replace(fixed, `,"temporality":"TEMPORALITY_OVER_TIME"`, "", 1), filters: true, rejected: true},
		{name: "unspecified default temporality", specification: strings.Replace(fixed, "TEMPORALITY_OVER_TIME", "TEMPORALITY_UNSPECIFIED", 1), filters: true, rejected: true},
		{name: "unknown filter setting", specification: strings.Replace(fixed, `"field":"Region"`, `"field":"Region","extension":{"value":9007199254740993}`, 1), filters: true},
		{name: "different null handling", specification: strings.Replace(fixed, `"field":"Region"`, `"field":"Region","include_null":true`, 1), filters: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			creates := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				switch r.URL.Path {
				case "/api/3.29/sites/site-1/datasources/ds-1":
					_, _ = io.WriteString(w, `<tsResponse><datasource id="ds-1" name="Orders"><project id="project-1" name="Test"/></datasource></tsResponse>`)
				case "/api/v1/vizql-data-service/read-metadata":
					_, _ = io.WriteString(w, `{"data":[{"fieldName":"Revenue","dataType":"REAL","fieldRole":"MEASURE"},{"fieldName":"Order Date","dataType":"DATE","fieldRole":"DIMENSION"},{"fieldName":"Region","dataType":"STRING","fieldRole":"DIMENSION"}]}`)
				case "/api/-/pulse/definitions":
					if r.Method == http.MethodGet {
						_, _ = io.WriteString(w, `{"definitions":[{"metadata":{"id":"definition-other-datasource","name":"Total Revenue"},"specification":{"datasource":{"id":"ds-2"},`+equivalent+`}},{"metadata":{"id":"definition-existing","name":"Total Revenue"},"specification":{"datasource":{"id":"ds-1"},`+tt.specification+`}}]}`)
						return
					}
					creates++
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, `{"httpErrorCode":409,"message":"Conflict"}`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			args := []string{"pulse", "definition", "create", "--environment", "test", "--name", "Revenue", "--datasource-id", "ds-1", "--measure-field", "Revenue", "--aggregation", "SUM", "--date-field", "Order Date", "--dimension", "Region"}
			if tt.filters {
				args = append(args, "--filter", "Region=East", "--filter", "Region=West")
			}
			var out bytes.Buffer
			options := diagnosticOptions(t, server)
			code := app.Run(t.Context(), args, &out, options)
			failure := decodeDiagnosticFailure(t, out.String())
			if !tt.rejected {
				if creates != 1 || failure.ID != "pulse.definition.create.failed" {
					t.Fatalf("code=%d creates=%d output=%s", code, creates, out.String())
				}
				return
			}
			inspect := commandhint.Command("--config", options.ConfigPath, "pulse", "definition", "inspect", "--id", "definition-existing", "--environment", "test")
			if code == 0 || creates != 0 || failure.ID != "pulse.definition.create.equivalent" || !strings.Contains(failure.CorrectiveAction, inspect) || strings.Contains(out.String(), "definition-other-datasource") {
				t.Fatalf("code=%d creates=%d output=%s", code, creates, out.String())
			}
		})
	}
}
