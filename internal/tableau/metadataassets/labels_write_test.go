package metadataassets

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/admin/labelcategory"
	"github.com/ahillspace/tadx/actions/admin/labelvalue"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestLabelDefinitionWriteReceipts(t *testing.T) {
	for _, op := range []string{"admin.label.category.create", "admin.label.category.update", "admin.label.value.update"} {
		for _, tc := range []struct {
			name      string
			code      int
			truncated bool
			outcome   errs.Outcome
		}{
			{"conflict", 409, false, errs.OutcomeNotApplied},
			{"incomplete conflict", 409, true, errs.OutcomeUnknown},
			{"unavailable", 503, false, errs.OutcomeUnknown},
			{"invalid acknowledgement", 200, false, errs.OutcomeConfirmed},
		} {
			t.Run(op+"/"+tc.name, func(t *testing.T) {
				var writes atomic.Int32
				c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						switch op {
						case "admin.label.category.create":
							fmt.Fprint(w, `<tsResponse><labelCategoryList/></tsResponse>`)
						case "admin.label.category.update":
							fmt.Fprint(w, `<tsResponse><labelCategoryList><labelCategory name="Custom" description="Previous"/></labelCategoryList></tsResponse>`)
						case "admin.label.value.update":
							fmt.Fprint(w, `<tsResponse><labelValueList/></tsResponse>`)
						}
						return
					}
					writes.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "write-request")
					if tc.truncated {
						w.Header().Set("Content-Length", "500")
					}
					w.WriteHeader(tc.code)
					if tc.code == 200 {
						fmt.Fprint(w, `<tsResponse/>`)
					} else if !tc.truncated {
						fmt.Fprintf(w, `<tsResponse><error code="%d004"><summary>Request failed</summary></error></tsResponse>`, tc.code)
					}
				})
				var status string
				var completed []string
				var err error
				switch op {
				case "admin.label.category.create":
					out, e := labelcategory.Create(t.Context(), c, c, labelcategory.CreateInput{Name: "Custom", Description: "Updated"}, false)
					if out.Result == nil {
						t.Fatal(e)
					}
					status, completed, err = out.Result.Status, out.Result.Completed, e
				case "admin.label.category.update":
					out, e := labelcategory.Update(t.Context(), c, c, labelcategory.UpdateInput{Name: "Custom", Description: new("Updated")}, false)
					if out.Result == nil {
						t.Fatal(e)
					}
					status, completed, err = out.Result.Status, out.Result.Completed, e
				case "admin.label.value.update":
					out, e := labelvalue.Update(t.Context(), c, c, labelvalue.UpdateInput{Name: "Review", Category: new("Custom"), Description: new("Updated")}, false)
					if out.Result == nil {
						t.Fatal(e)
					}
					status, completed, err = out.Result.Status, out.Result.Completed, e
				}
				failure := errs.Structure(err).Error
				if writes.Load() != 1 || failure.Retryable == nil || *failure.Retryable || failure.TableauRequestID != "write-request" || failure.Outcome != tc.outcome {
					t.Fatalf("writes=%d status=%s failure=%+v", writes.Load(), status, failure)
				}
				if tc.outcome == errs.OutcomeConfirmed {
					if failure.Phase != errs.PhaseVerification || status != "verification_pending" || len(completed) != 1 || completed[0] != "definition_write" {
						t.Fatalf("status=%s completed=%v failure=%+v", status, completed, failure)
					}
					return
				}
				if status != string(tc.outcome) || len(completed) != 0 || failure.ID != op+".submission" || failure.Phase != errs.PhaseSubmission || failure.UpstreamStatus != tc.code || strings.Contains(failure.Recovery, "rejected") != (tc.outcome == errs.OutcomeNotApplied) {
					t.Fatalf("status=%s completed=%v failure=%+v", status, completed, failure)
				}
			})
		}
	}
}
