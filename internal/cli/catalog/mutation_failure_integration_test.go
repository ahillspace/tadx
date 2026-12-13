package catalog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	catalogupdate "github.com/ahillspace/tadx/actions/catalog/update"
	"github.com/ahillspace/tadx/internal/errs"
	catalogresource "github.com/ahillspace/tadx/internal/resources/catalog"
	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/tableau/metadataassets"
)

func TestCLIUpdateMutationFailure(t *testing.T) {
	for _, tc := range []struct {
		kind, step string
		status     int
		outcome    errs.Outcome
	}{
		{"column", "read", 503, errs.OutcomeNotAttempted},
		{"column", "properties", 503, errs.OutcomeUnknown},
		{"table", "properties", 403, errs.OutcomeNotApplied},
		{"database", "add_tags", 403, errs.OutcomeConfirmed},
		{"database", "add_tags", 503, errs.OutcomeUnknown},
	} {
		t.Run(fmt.Sprintf("%s/%s/%d", tc.kind, tc.step, tc.status), func(t *testing.T) {
			reads, writes := 0, 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					reads++
					if tc.step != "read" {
						fmt.Fprintf(w, `<tsResponse><%s id="item" name="Original" parentTableId="parent" description="Before"/></tsResponse>`, tc.kind)
						return
					}
				case http.MethodPut:
					writes++
					if tc.step == "add_tags" && !strings.HasSuffix(r.URL.Path, "/tags") {
						fmt.Fprint(w, `<tsResponse><database id="item" name="Original" description="After"/></tsResponse>`)
						return
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				w.Header().Set("X-Tableau-Request-Id", "failed-request")
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `<tsResponse><error code="%d000"><summary>Failure</summary><detail>Fixture</detail></error></tsResponse>`, tc.status)
			}))
			defer server.Close()
			adapter := catalogresource.New(metadataassets.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL))
			command := New(Dependencies{
				DatabaseUpdater: &updateService{action: catalogupdate.NewDatabase(adapter, adapter)},
				TableUpdater:    receiptTableService{catalogupdate.NewTable(adapter, adapter)},
				ColumnUpdater:   &columnDescriptionService{action: catalogupdate.NewColumn(adapter, adapter)},
				Renderer:        &recorder{},
			})
			args := []string{tc.kind, "update", "--id", "item", "--description", "After", "--add-tag", "later"}
			if tc.kind == "column" {
				args = append(args, "--table-id", "parent")
			}
			command.SetArgs(args)
			err := command.ExecuteContext(t.Context())
			failure := errs.Structure(err).Error
			if failure.Failed != tc.step || failure.Outcome != tc.outcome || failure.TableauRequestID != "failed-request" || failure.UpstreamStatus != tc.status || failure.UpstreamCode != fmt.Sprintf("%d000", tc.status) {
				t.Fatalf("lost failure evidence: %+v", failure)
			}
			if tc.step == "read" {
				if reads != 1 || writes != 0 || failure.Phase != errs.PhaseValidation || failure.Retryable == nil || !*failure.Retryable {
					t.Fatalf("read failure=%+v reads=%d writes=%d", failure, reads, writes)
				}
				return
			}
			var completed []string
			if tc.step == "add_tags" {
				completed = []string{"description"}
			}
			if reads != 2 || writes != 1+len(completed) || !slices.Equal(failure.Completed, completed) || failure.Phase != errs.PhaseSubmission || failure.Retryable == nil || *failure.Retryable {
				t.Fatalf("write failure=%+v reads=%d writes=%d", failure, reads, writes)
			}
			advice := failure.CorrectiveAction
			if !strings.Contains(advice, "catalog "+tc.kind+" inspect") || !strings.Contains(advice, "--id item --environment fixture") || (tc.kind == "column" && !strings.Contains(advice, "--table-id parent")) {
				t.Fatalf("missing contextual inspection: %s", advice)
			}
		})
	}
}
