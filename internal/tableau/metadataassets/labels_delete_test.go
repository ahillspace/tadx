package metadataassets

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/admin/labelcategory"
	"github.com/ahillspace/tadx/actions/admin/labelvalue"
	"github.com/ahillspace/tadx/actions/contentlabel"
	"github.com/ahillspace/tadx/internal/errs"
)

const deleteValueResponse = `<tsResponse><labelValue name="Review" category="custom" description="Reviewed" internal="false" elevatedDefault="false" builtIn="false"/></tsResponse>`

func TestLabelDeleteSubmissionReceipts(t *testing.T) {
	for _, operation := range []string{"admin.label.value.delete", "admin.label.category.delete", "content.label.delete"} {
		for _, tc := range []struct {
			name      string
			code      int
			truncated bool
			outcome   errs.Outcome
		}{
			{"forbidden", 403, false, errs.OutcomeNotApplied},
			{"conflict", 409, false, errs.OutcomeNotApplied},
			{"unavailable", 503, false, errs.OutcomeUnknown},
			{"incomplete rejection", 403, true, errs.OutcomeUnknown},
		} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				var deletes atomic.Int32
				c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						deletes.Add(1)
						w.Header().Set("X-Tableau-Request-Id", "delete-request")
						if tc.truncated {
							w.Header().Set("Content-Length", "500")
						}
						w.WriteHeader(tc.code)
						if !tc.truncated {
							fmt.Fprintf(w, `<tsResponse><error code="%d004"><summary>Request failed</summary></error></tsResponse>`, tc.code)
						}
						return
					}
					switch {
					case strings.HasSuffix(r.URL.Path, "/labels/label-1"):
						fmt.Fprint(w, `<tsResponse><label id="label-1" contentId="table-1" contentType="table" value="Review" category="custom" active="true" elevated="false"/></tsResponse>`)
					case strings.HasSuffix(r.URL.Path, "/labelCategories"):
						fmt.Fprint(w, `<tsResponse><labelCategoryList><labelCategory name="Custom" description="Reviewed"/></labelCategoryList></tsResponse>`)
					case strings.HasSuffix(r.URL.Path, "/labelValues"):
						fmt.Fprint(w, `<tsResponse><labelValueList/></tsResponse>`)
					case strings.HasSuffix(r.URL.Path, "/labelValues/Review"):
						fmt.Fprint(w, deleteValueResponse)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL)
					}
				})
				var status string
				var err error
				switch operation {
				case "admin.label.value.delete":
					out, e := labelvalue.Delete(t.Context(), c, c, labelvalue.DeleteInput{Name: "Review"}, false)
					if out.Item == nil || out.Item.Name != "Review" {
						t.Fatalf("baseline lost: %+v %v", out, e)
					}
					status, err = out.Status, e
				case "admin.label.category.delete":
					out, e := labelcategory.Delete(t.Context(), c, c, labelcategory.DeleteInput{Name: "Custom"}, false)
					if out.Item == nil || out.Item.Name != "Custom" {
						t.Fatalf("baseline lost: %+v %v", out, e)
					}
					status, err = out.Status, e
				case "content.label.delete":
					out, e := contentlabel.Delete(t.Context(), c, c, contentlabel.DeleteInput{ID: "label-1"}, false)
					if out.Item == nil || out.Item.LUID != "label-1" {
						t.Fatalf("baseline lost: %+v %v", out, e)
					}
					status, err = out.Status, e
				}
				failure := errs.Structure(err).Error
				if deletes.Load() != 1 || status != string(tc.outcome) || failure.ID != operation+".submission" || failure.Phase != errs.PhaseSubmission || failure.Outcome != tc.outcome {
					t.Fatalf("deletes=%d status=%s failure=%+v", deletes.Load(), status, failure)
				}
				if failure.Retryable == nil || *failure.Retryable || failure.TableauRequestID != "delete-request" || failure.UpstreamStatus != tc.code || (!tc.truncated && failure.UpstreamCode != fmt.Sprintf("%d004", tc.code)) {
					t.Fatalf("missing rejection evidence: %+v", failure)
				}
				if strings.Contains(failure.Recovery, "rejected") != (tc.outcome == errs.OutcomeNotApplied) {
					t.Fatalf("wrong recovery: %s", failure.Recovery)
				}
			})
		}
	}
}

func TestLabelValueDeleteDeniedBeforeSubmission(t *testing.T) {
	var reads atomic.Int32
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s", r.Method)
		}
		reads.Add(1)
		fmt.Fprint(w, deleteValueResponse)
	})
	denied := errors.New("policy denied deletion")
	c.checkCapability = func(op string) error {
		if op == "admin.label.value.delete" {
			return denied
		}
		return nil
	}
	out, err := labelvalue.Delete(t.Context(), c, c, labelvalue.DeleteInput{Name: "Review"}, false)
	failure := errs.Structure(err).Error
	if !errors.Is(err, denied) || reads.Load() != 2 || out.Status != "not_attempted" || failure.Phase != errs.PhaseSetup || failure.Outcome != errs.OutcomeNotAttempted {
		t.Fatalf("out=%+v reads=%d failure=%+v", out, reads.Load(), failure)
	}
}
