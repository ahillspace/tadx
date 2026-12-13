package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/ahillspace/tadx/internal/value"
)

type receiptTableService struct{ action *catalogupdate.TableAction }

func (s receiptTableService) UpdateCatalogTable(ctx context.Context, in catalogupdate.TableInput, preview bool) (catalogupdate.TableOutput, error) {
	in.Environment, in.Site, in.TargetResolved = "fixture", "site", true
	return s.action.Execute(ctx, in, preview)
}

func TestCLIPropertyReceipt(t *testing.T) {
	for _, tc := range []struct {
		kind, name, response string
		completed            []string
	}{
		{"database", "missing", `<tsResponse/>`, nil},
		{"column", "malformed", `<tsResponse>`, nil},
		{"database", "wrong ID", `<tsResponse><database id="other" name="Other" description="After"/></tsResponse>`, nil},
		{"table", "wrong site", `<tsResponse><table id="item" name="Other" description="After"><site id="elsewhere"/><contact id="user"/></table></tsResponse>`, nil},
		{"column", "wrong parent", `<tsResponse><column id="item" name="Other" parentTableId="different" description="After"/></tsResponse>`, nil},
		{"column", "wrong parent and description", `<tsResponse><column id="item" name="Other" parentTableId="different" description="Wrong"/></tsResponse>`, nil},
		{"table", "missing contact", `<tsResponse><table id="item" name="Observed" description="After"/></tsResponse>`, []string{"description"}},
		{"database", "missing contact", `<tsResponse><database id="item" name="Observed" description="After"/></tsResponse>`, []string{"description"}},
		{"database", "matching contact first", `<tsResponse><database id="item" name="Observed" description="After"><contact id="user"/><contact id="other"/></database></tsResponse>`, []string{"description"}},
		{"database", "matching contact last", `<tsResponse><database id="item" name="Observed" description="After"><contact id="other"/><contact id="user"/></database></tsResponse>`, []string{"description"}},
		{"table", "matching contact first", `<tsResponse><table id="item" name="Observed" description="After"><contact id="user"/><contact id="other"/></table></tsResponse>`, []string{"description"}},
		{"table", "matching contact last", `<tsResponse><table id="item" name="Observed" description="After"><contact id="other"/><contact id="user"/></table></tsResponse>`, []string{"description"}},
		{"table", "consistent contacts", `<tsResponse><table id="item" name="Observed" description="Wrong"><contact id="user"/><contact id="user"/></table></tsResponse>`, []string{"contact"}},
		{"table", "different description", `<tsResponse><table id="item" name="Observed" description="Wrong"><contact id="user"/></table></tsResponse>`, []string{"contact"}},
		{"database", "different description", `<tsResponse><database id="item" name="Observed" description="Wrong"><contact id="user"/></database></tsResponse>`, []string{"contact"}},
		{"database", "empty tag", `<tsResponse><database id="item" name="Observed" description="After"><contact id="user"/><tags><tag label=""/></tags></database></tsResponse>`, []string{"description", "contact"}},
		{"table", "duplicate tags", `<tsResponse><table id="item" name="Observed" description="After"><contact id="user"/><tags/><tags/></table></tsResponse>`, []string{"description", "contact"}},
		{"column", "missing tag label", `<tsResponse><column id="item" name="Observed" parentTableId="parent" description="After"><tags><tag/></tags></column></tsResponse>`, []string{"description"}},
	} {
		t.Run(tc.kind+"/"+tc.name, func(t *testing.T) {
			reads, writes := 0, 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					reads++
					fmt.Fprintf(w, `<tsResponse><%s id="item" name="Original" parentTableId="parent" description="Before"/></tsResponse>`, tc.kind)
				case http.MethodPut:
					writes++
					w.Header().Set("X-Tableau-Request-Id", "receipt-request")
					io.WriteString(w, tc.response)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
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
			} else {
				args = append(args, "--contact-id", "user")
			}
			command.SetArgs(args)
			err := command.ExecuteContext(t.Context())
			failure, ok := errors.AsType[*errs.Error](err)
			if !ok || failure.Phase != errs.PhaseVerification || failure.TableauRequestID != "receipt-request" || failure.Retryable == nil || *failure.Retryable || reads != 2 || writes != 1 {
				t.Fatalf("failure=%#v err=%v reads=%d writes=%d", failure, err, reads, writes)
			}
			carrier, ok := errors.AsType[interface {
				error
				OperationOutput() any
			}](err)
			if !ok {
				t.Fatal("missing partial output")
			}
			data, e := json.Marshal(carrier.OperationOutput())
			if e != nil {
				t.Fatal(e)
			}
			var output struct {
				Result struct {
					Identity                    value.MetadataIdentity
					Status, Failed, Description string
					ContactLUID                 string `json:"contact_luid"`
					Completed                   []string
				}
			}
			if e = json.Unmarshal(data, &output); e != nil {
				t.Fatal(e)
			}
			result := output.Result
			if result.Status != "partial" || result.Failed != "properties" || result.Identity.LUID != "item" || !slices.Equal(result.Completed, tc.completed) || !slices.Equal(failure.Completed, tc.completed) {
				t.Fatalf("result=%s error completed=%v", data, failure.Completed)
			}
			if !slices.Contains(tc.completed, "contact") && result.ContactLUID != "" {
				t.Fatalf("unexpected contact: %s", data)
			}
			if tc.completed == nil {
				if failure.Outcome != errs.OutcomeUnknown || !strings.Contains(failure.CorrectiveAction, "Inspect") || result.Identity.Name != "Original" || result.Description != "Before" {
					t.Fatalf("invalid receipt replaced known target: %+v %s", failure, data)
				}
			} else if failure.Outcome != errs.OutcomeConfirmed || result.Identity.Name != "Observed" || !strings.Contains(tc.response, `description="`+result.Description+`"`) {
				t.Fatalf("lost observed fields: %+v %s", failure, data)
			}
		})
	}
}
