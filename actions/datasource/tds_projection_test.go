package datasource

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/toon"
	"github.com/ahillspace/tadx/internal/value"
)

func TestTDSEditOutputKeepsExceptionsAndGroupsSharedEvidence(t *testing.T) {
	accepted := value.TDSEligibility{Operation: "datasource.tds.update", Status: "supported", Reason: "operation_confirmed"}
	denied := value.TDSEligibility{Operation: accepted.Operation, Status: "unsupported", Reason: "element_permission_denied"}
	result := EditOutput{Mode: "execute", EditTarget: editTarget}
	for i, name := range []string{"First", "Second", "Third"} {
		row := editItem(EditChange{Op: "set-column-caption", Field: name, Caption: "New caption"}, i)
		row.Eligibility = accepted
		row.Status = "verified"
		row.TableauRequestID = "request-" + name
		result.Items = append(result.Items, row)
	}
	result.Items[2].Eligibility = denied
	result.Items[2].Status = "rejected"
	result.Items[2].Failure = &value.TDSStatus{Code: 403, Message: "Denied"}
	for _, full := range []bool{false, true} {
		for _, formatJSON := range []bool{false, true} {
			var rendered bytes.Buffer
			if err := output.RenderWithOptions(&rendered, result, output.Options{Full: full, JSON: formatJSON}); err != nil {
				t.Fatal(err)
			}
			body := rendered.Bytes()
			if !formatJSON {
				decoded, err := toon.Decode(body)
				if err != nil {
					t.Fatal(err)
				}
				body, err = json.Marshal(decoded)
				if err != nil {
					t.Fatal(err)
				}
			}
			var got struct {
				EditOutput
				Shared []struct {
					Items       []int                `json:"items"`
					Eligibility value.TDSEligibility `json:"eligibility"`
				} `json:"shared_eligibility"`
			}
			if err := json.Unmarshal(body, &got); err != nil || len(got.Items) != 3 {
				t.Fatalf("decode full=%t json=%t: %s (%v)", full, formatJSON, body, err)
			}
			if full {
				if len(got.Shared) != 0 || got.Items[0].Eligibility != accepted || got.Items[1].Eligibility != accepted {
					t.Fatal("lost full eligibility")
				}
			} else if len(got.Shared) != 1 || !slices.Equal(got.Shared[0].Items, []int{1, 2}) || got.Shared[0].Eligibility != accepted || got.Items[0].Eligibility.Operation != "" || got.Items[1].Eligibility.Operation != "" {
				t.Fatalf("invalid shared eligibility %s", body)
			}
			for i, row := range got.Items {
				if row.Target != result.Items[i].Target || row.Status != result.Items[i].Status || row.Intended != result.Items[i].Intended || (row.TableauRequestID != "") != full {
					t.Fatalf("lost row evidence %+v", row)
				}
			}
			if got.Items[2].Eligibility != denied || got.Items[2].Failure == nil || *got.Items[2].Failure != *result.Items[2].Failure {
				t.Fatal("lost exception", got.Items[2])
			}
		}
	}
}

func TestTDSCompactCheckoutRetainsIdentityAndOutcome(t *testing.T) {
	result := LifecycleOutput{Operation: "datasource.checkout", SourceLUID: "source", WorkCopyLUID: "copy", AttemptID: "attempt", Status: "acknowledged", Name: "Sales", ProjectLUID: "project", Eligibility: value.TDSEligibility{Operation: "datasource.checkout", Status: "supported"}, Checkout: &value.TDSCheckoutContext{SourceName: "Sales"}}
	result.Checkout.Eligibility = result.Eligibility
	compact := result.CompactOutput().(LifecycleOutput)
	if compact.Checkout != nil || compact.Eligibility != result.Eligibility || compact.SourceLUID != result.SourceLUID || compact.WorkCopyLUID != result.WorkCopyLUID || compact.AttemptID != result.AttemptID || compact.Status != result.Status || compact.Name != result.Name || compact.ProjectLUID != result.ProjectLUID || compact.Details != "--full" {
		t.Fatalf("lost checkout evidence %+v", compact)
	}
	if full := result.FullOutput().(LifecycleOutput); full.Checkout == nil || full.Checkout.Eligibility != result.Eligibility {
		t.Fatal("historical receipt unavailable")
	}
}
