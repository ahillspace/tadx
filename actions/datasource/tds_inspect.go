package datasource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

const defaultTDSDisplayLimit = 10

// Display counts cover only the records received in this observation.
// Complete independently reports whether the provider read succeeded.
type TDSDisplayCoverage struct {
	Total         int  `json:"total"`
	Shown         int  `json:"shown"`
	Omitted       int  `json:"omitted"`
	MoreAvailable bool `json:"more_available"`
}

type EditObservation struct {
	*TDSDisplayCoverage
	Eligibility       value.TDSEligibility `json:"eligibility,omitzero"`
	ElementType       string               `json:"element_type"`
	Name              string               `json:"name,omitempty"`
	Absent            bool                 `json:"absent,omitempty"`
	Elements          []value.TDSElement   `json:"elements"`
	NonEditableFields []string             `json:"non_editable_fields,omitempty"`
	Complete          bool                 `json:"complete"`
	Problem           string               `json:"problem,omitempty"`
	TableauRequestID  string               `json:"tableau_request_id,omitempty"`
}

// Mark only columns in the current projection so hidden names respect the display limit.
func (obs *EditObservation) markNonEditableFields() {
	obs.NonEditableFields = nil
	if obs.ElementType != "Column" {
		return
	}
	if obs.Name != "" {
		if TDSGeneratedField(obs.Name) {
			obs.NonEditableFields = []string{obs.Name}
		}
		return
	}
	for _, element := range obs.Elements {
		if TDSGeneratedField(element.Name) {
			obs.NonEditableFields = append(obs.NonEditableFields, element.Name)
		}
	}
}

type CopyInspection struct {
	SharedProblem string                    `json:"shared_problem,omitempty"`
	Checkout      *value.TDSCheckoutContext `json:"checkout_receipt,omitempty"`
	Files         *EditExports              `json:"files,omitempty"`
	Limit         int                       `json:"-"`
	All           bool                      `json:"-"`
	EditTarget
	Environment     string                         `json:"environment"`
	TargetKind      string                         `json:"target_kind"`
	ObservedAt      string                         `json:"observed_at"`
	Complete        bool                           `json:"complete"`
	Observations    []EditObservation              `json:"observations"`
	SourceMetadata  *value.MetadataDatasourceAudit `json:"-"`
	MetadataWarning string                         `json:"metadata_warning,omitempty"`
	Details         string                         `json:"details,omitempty"`
	Help            []string                       `json:"help,omitempty"`
}

func InspectTDSElements(ctx context.Context, reader TDSReader, kind string, target EditTarget, env string, fields, tables []string) (CopyInspection, error) {
	out := CopyInspection{EditTarget: target, Environment: env, TargetKind: kind, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Complete: true}
	id := target.WorkCopyLUID
	switch kind {
	case "datasource":
		id = target.DatasourceLUID
	case "workcopy":
	default:
		return out, editUsage("Specify a datasource or work copy.")
	}
	if !value.ValidTDSLUID(id) {
		return out, editUsage("Inspecting TDS elements requires an exact LUID.")
	}
	if len(fields)+len(tables) > maxEditCount {
		return out, editUsage("Inspect up to 50 exact fields and tables in one request.")
	}
	type query struct{ typ, name string }
	var queries []query
	if len(fields)+len(tables) == 0 {
		queries = []query{{"Column", ""}, {"FieldDescription", ""}, {"TableDescription", ""}}
	} else {
		for _, name := range fields {
			q := query{"Column", name}
			if strings.TrimSpace(name) == "" || slices.Contains(queries, q) {
				return out, editUsage("Each field must have a distinct exact name.")
			}
			queries = append(queries, q, query{"FieldDescription", name})
		}
		for _, name := range tables {
			q := query{"TableDescription", name}
			if strings.TrimSpace(name) == "" || slices.Contains(queries, q) {
				return out, editUsage("Each table must have a distinct exact name.")
			}
			queries = append(queries, q)
		}
	}
	var problems []error
	seenProblems := map[string]bool{}
	for i, q := range queries {
		response, err := reader.ReadTDSElements(ctx, kind, id, q.typ, q.name)
		obs := EditObservation{Eligibility: response.Eligibility, ElementType: q.typ, Name: q.name, Absent: response.Absent, Complete: err == nil, TableauRequestID: response.TableauRequestID}
		for _, e := range response.Elements {
			if e.Error != nil {
				obs.Complete = false
			}
		}
		obs.Elements = response.Elements
		if obs.Elements == nil {
			obs.Elements = []value.TDSElement{}
		}
		obs.markNonEditableFields()
		if err == nil && !obs.Complete {
			err = errors.New("Tableau returned an incomplete read record")
		}
		if err != nil {
			obs.Problem = err.Error()
			if !seenProblems[obs.Problem] {
				seenProblems[obs.Problem] = true
				problems = append(problems, fmt.Errorf("read %s: %w", q.typ, err))
			}
		}
		out.Complete = out.Complete && obs.Complete
		out.Observations = append(out.Observations, obs)
		if ctx.Err() != nil && i+1 < len(queries) {
			if !seenProblems[ctx.Err().Error()] {
				problems = append(problems, ctx.Err())
			}
			out.Complete = false
			break
		}
	}
	if kind == "workcopy" {
		out.Help = []string{commandhint.Environment(env, "content", "datasource", "work-copy", "--work-copy", id)}
	}
	if err := errors.Join(problems...); err != nil {
		return out, &errs.Error{ID: "datasource.tds.read_incomplete", Kind: errs.KindOperation, Summary: "Some TDS observations could not be read.", Resource: id, Environment: env, Site: target.SiteLUID, Cause: err, TableauRequestID: errs.TableauRequestID(err), Phase: errs.PhaseVerification, Outcome: errs.OutcomeNotAttempted}
	}
	return out, nil
}
