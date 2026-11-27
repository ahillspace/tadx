package datasource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type TDSReader interface {
	ReadTDSElements(ctx context.Context, targetKind, id, elementType, name string) (value.TDSRead, error)
}
type TDSEditor interface {
	TDSReader
	EditTDSElement(ctx context.Context, copyID, verb string, e value.TDSElement) (value.TDSReceipt, error)
}

type EditItem struct {
	Eligibility        value.TDSEligibility `json:"eligibility,omitzero"`
	Failure            *value.TDSStatus     `json:"failure,omitempty"`
	Index              int                  `json:"index"`
	Op                 string               `json:"op"`
	Target             EditSelector         `json:"target"`
	Before             EditState            `json:"before"`
	Intended           EditState            `json:"intended"`
	Observed           *EditState           `json:"observed,omitempty"`
	PreviouslyVerified *EditState           `json:"previously_verified,omitempty"`
	Action             string               `json:"action,omitempty"`
	Status             string               `json:"status"`
	Submission         string               `json:"submission,omitempty"`
	TableauRequestID   string               `json:"tableau_request_id,omitempty"`
}
type EditOutput struct {
	Mode        string `json:"mode"`
	Environment string `json:"environment"`
	EditTarget
	PreviewToken string     `json:"preview_token,omitempty"`
	Items        []EditItem `json:"items"`
	Help         []string   `json:"help,omitempty"`
}

type editObservations struct {
	reader      TDSReader
	kind, id    string
	collections map[string]editCollection
}

type editCollection struct {
	eligibility value.TDSEligibility
	elements    map[string]value.TDSElement
}

// A collection can prove positive observations for several exact names. Omission,
// partial responses and unknown properties still require an authoritative named read.
// The provider bounds response bytes. Index only the bounded list of selected names,
// and never carry this phase's observations across a write.
func (r editObservations) forPlan(ctx context.Context, selectors []EditSelector) editObservations {
	r.collections = make(map[string]editCollection)
	for _, typ := range []string{"Column", "FieldDescription", "TableDescription"} {
		names := map[string]bool{}
		for _, s := range selectors {
			if s.ElementType == typ || (typ == "Column" && s.ElementType == "FieldDescription") {
				names[s.Name] = true
			}
		}
		if ctx.Err() != nil {
			break
		}
		if len(names) < 3 {
			continue
		}
		read, err := r.reader.ReadTDSElements(ctx, r.kind, r.id, typ, "")
		if err != nil || read.Absent {
			continue
		}
		index := map[string]value.TDSElement{}
		for _, e := range read.Elements {
			if _, duplicate := index[e.Name]; duplicate || e.Error != nil || e.Name == "" || (e.ElementType != "" && e.ElementType != typ) {
				index = nil
				break
			}
			if names[e.Name] {
				index[e.Name] = e
			}
		}
		r.collections[typ] = editCollection{eligibility: read.Eligibility, elements: index}
	}
	return r
}

func (r editObservations) property(ctx context.Context, s EditSelector) (EditState, value.TDSEligibility, error) {
	unknown := EditState{Presence: "unknown"}
	if err := ctx.Err(); err != nil {
		return unknown, value.TDSEligibility{}, err
	}
	collection := r.collections[s.ElementType]
	if cached, ok := collection.elements[s.Name]; ok {
		if state, err := tdsProperty(cached, s); err == nil {
			return state, collection.eligibility, nil
		}
	}
	read, err := r.reader.ReadTDSElements(ctx, r.kind, r.id, s.ElementType, s.Name)
	switch {
	case err != nil:
		return unknown, read.Eligibility, err
	case read.Absent:
		return EditState{Presence: "absent"}, read.Eligibility, nil
	case len(read.Elements) != 1 || read.Elements[0].Name != s.Name || read.Elements[0].Error != nil:
		return unknown, read.Eligibility, errors.New("exact TDS observation is incomplete or ambiguous")
	}
	state, err := tdsProperty(read.Elements[0], s)
	return state, read.Eligibility, err
}

func tdsProperty(e value.TDSElement, s EditSelector) (EditState, error) {
	var setting *string
	if s.ElementType == "Column" && e.Column != nil {
		switch s.Property {
		case "exists":
			return EditState{Presence: "present"}, nil
		case "caption":
			setting = e.Column.Caption
		case "role":
			setting = e.Column.Role
		case "type":
			setting = e.Column.Type
		case "element":
			data, err := json.Marshal(e.Column)
			if err != nil {
				return EditState{Presence: "unknown"}, err
			}
			return EditState{"present", string(data)}, nil
		}
	} else if s.Property == "description" {
		setting = e.Description
	}
	if setting == nil {
		return EditState{Presence: "unknown"}, errors.New("TDS omitted the required property from the exact observation")
	}
	return EditState{"present", *setting}, nil
}

func (r editObservations) observe(ctx context.Context, s EditSelector) (EditState, value.TDSEligibility, error) {
	if s.ElementType == "FieldDescription" {
		col, eligibility, err := r.property(ctx, EditSelector{"Column", s.Name, "exists"})
		if err != nil {
			return EditState{Presence: "unknown"}, eligibility, err
		}
		if col.Presence != "present" {
			return EditState{Presence: "unknown"}, eligibility, errors.New("field has no exact observable TDS column")
		}
	}
	return r.property(ctx, s)
}

func editSelectors(rows []EditItem) []EditSelector {
	selectors := make([]EditSelector, len(rows))
	for i, row := range rows {
		selectors[i] = row.Target
	}
	return selectors
}

func editItem(c EditChange, i int) EditItem {
	return EditItem{Index: i + 1, Op: c.Op, Target: c.Selector(), Intended: c.Intended(), Before: EditState{Presence: "unknown"}, Status: "unattempted"}
}

func itemAction(row EditItem) string {
	switch {
	case matchesEdit(row.Op, row.Intended, row.Before):
		return "unchanged"
	case row.Intended.Presence == "absent":
		return "delete"
	case row.Before.Presence == "absent":
		return "add"
	default:
		return "update"
	}
}

func elementForEdit(i EditItem) value.TDSElement {
	e := value.TDSElement{ElementType: i.Target.ElementType, Name: i.Target.Name}
	if i.Action == "delete" {
		return e
	}
	switch i.Target.Property {
	case "caption":
		e.Column = &value.TDSColumn{Caption: &i.Intended.Value}
	case "type":
		e.Column = &value.TDSColumn{Type: &i.Intended.Value}
	case "role":
		e.Column = &value.TDSColumn{Role: &i.Intended.Value}
	case "description":
		e.Description = &i.Intended.Value
	}
	return e
}

func (o EditOutput) inspectCommand(item EditItem) string {
	selector := "--field"
	if item.Target.ElementType == "TableDescription" {
		selector = "--table"
	}
	return commandhint.Environment(o.Environment, "content", "datasource", "work-copy", "--work-copy", o.WorkCopyLUID, selector, item.Target.Name)
}

func (o EditOutput) failure(item EditItem, summary string, cause error, phase errs.Phase, outcome errs.Outcome) *errs.Error {
	failure := &errs.Error{
		ID: "datasource.tds." + item.Status, Kind: errs.KindOperation,
		Operation: "datasource." + item.Op, Selector: item.Target.Name,
		Environment: o.Environment, Site: o.SiteLUID, Resource: o.WorkCopyLUID,
		Summary: summary, Cause: cause, Phase: phase, Outcome: outcome,
		Retryable: new(false), TableauRequestID: item.TableauRequestID,
		CorrectiveAction: o.inspectCommand(item),
	}
	if advice, ok := errors.AsType[interface {
		error
		TDSRefusalAdvice() string
	}](cause); ok {
		failure.CorrectiveAction = advice.TDSRefusalAdvice()
	}
	if o.Mode == "execute" && len(o.Items) > 1 {
		failure.Failed = fmt.Sprintf("%d: %s", item.Index, item.Op)
	}
	return failure
}

// Edit uses one prepared set of changes for both direct and file entry points.
// The caller holds the per-copy lock throughout execution. Tableau provides no
// compare-and-swap for element edits, so independent clients can still race.
func Edit(ctx context.Context, client TDSEditor, target EditTarget, env string, changes []EditChange, preview bool, expectToken string) (EditOutput, error) {
	out := EditOutput{Mode: "execute", Environment: env, EditTarget: target}
	if preview {
		out.Mode = "preview"
	}
	if err := ValidateEditChanges(changes); err != nil {
		return out, err
	}
	if !value.ValidTDSLUID(target.WorkCopyLUID) {
		return out, editUsage("Editing requires the exact work-copy LUID.")
	}
	for i, c := range changes {
		out.Items = append(out.Items, editItem(c, i))
	}
	named := editObservations{reader: client, kind: "workcopy", id: target.WorkCopyLUID}
	preflight := named.forPlan(ctx, editSelectors(out.Items))
	for i := range out.Items {
		row := &out.Items[i]
		before, _, err := preflight.observe(ctx, row.Target)
		row.Before = before
		var summary string
		switch {
		case err != nil:
			summary = "Edit preflight failed before submission."
		case row.Target.ElementType == "Column" && row.Intended.Presence == "present" && before.Presence == "absent":
			summary = "Edit preflight found no column with the requested exact name."
		default:
			row.Action = itemAction(*row)
		}
		if summary != "" {
			row.Status = "unreadable"
			out.Help = []string{out.inspectCommand(*row)}
			return out, out.failure(*row, summary, err, errs.PhaseValidation, errs.OutcomeNotAttempted)
		}
	}
	digestInput := struct {
		Target EditTarget
		Items  []EditItem
	}{target, out.Items}
	data, err := json.Marshal(digestInput)
	if err != nil {
		return out, err
	}
	digest := sha256.Sum256(data)
	token := "sha256:" + hex.EncodeToString(digest[:])
	if expectToken != "" && expectToken != token {
		return out, &errs.Error{ID: "datasource.tds.stale_preview", Kind: errs.KindOperation, Summary: "The selected copy, request or observed values changed since preview.", Resource: target.WorkCopyLUID, Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted, Retryable: new(false)}
	}
	if preview {
		out.PreviewToken = token
		for i := range out.Items {
			out.Items[i].Status = "projected"
		}
		return out, nil
	}
	var primary *errs.Error
	recheckPrefix := 0
	for i := range out.Items {
		row := &out.Items[i]
		primary = out.applyEdit(ctx, client, named, row)
		if primary != nil {
			out.Help = []string{out.inspectCommand(*row)}
			recheckPrefix = i
			break
		}
		if row.Status == "verified" {
			recheckPrefix = i
		}
	}
	// The last dispatch has its own named readback. Subsequent unchanged rows
	// also have fresh observations. Reconcile the prefix even after interruption.
	if recheckPrefix > 0 {
		final := named.forPlan(ctx, editSelectors(out.Items[:recheckPrefix]))
		for i := range out.Items[:recheckPrefix] {
			row := &out.Items[i]
			observed, _, err := final.observe(ctx, row.Target)
			if err != nil {
				row.PreviouslyVerified = row.Observed
			}
			row.Observed = &observed
			if err != nil || !matchesEdit(row.Op, row.Intended, observed) {
				row.Status = "unverified"
				if primary == nil {
					outcome := errs.OutcomeConfirmed
					if row.Submission == "" {
						outcome = errs.OutcomeNotAttempted
					}
					out.Help = []string{out.inspectCommand(*row)}
					primary = out.failure(*row, "Final observation could not verify the requested value after subsequent edits.", err, errs.PhaseVerification, outcome)
				}
			}
		}
	}
	if primary != nil {
		for _, row := range out.Items {
			if row.Status == "verified" || row.Status == "unchanged" {
				primary.Completed = append(primary.Completed, fmt.Sprintf("%d: %s", row.Index, row.Op))
			}
		}
		return out, primary
	}
	return out, nil
}

func (out EditOutput) applyEdit(ctx context.Context, client TDSEditor, named editObservations, row *EditItem) *errs.Error {
	before, _, err := named.observe(ctx, row.Target)
	if err != nil || before != row.Before {
		row.Observed = &before
		row.Status = "stale"
		return out.failure(*row, "Fresh pre-write observation differs or is unavailable.", err, errs.PhaseValidation, errs.OutcomeNotAttempted)
	}
	if row.Action == "unchanged" {
		row.Observed = &before
		row.Status = "unchanged"
		return nil
	}
	receipt, submitErr := client.EditTDSElement(ctx, out.WorkCopyLUID, row.Action, elementForEdit(*row))
	row.Eligibility = receipt.Eligibility
	row.Failure = receipt.Failure
	row.Submission = receipt.Status
	row.TableauRequestID = receipt.TableauRequestID
	if receipt.Status == "rejected" || receipt.Status == "not_attempted" || (receipt.Status == "" && submitErr != nil) {
		row.Status = "rejected"
		outcome := errs.OutcomeNotApplied
		phase := errs.PhaseSubmission
		if receipt.Status == "" || receipt.Status == "not_attempted" {
			row.Status = "unattempted"
			outcome = errs.OutcomeNotAttempted
			phase = errs.PhaseSetup
		}
		return out.failure(*row, "Tableau edit did not complete.", submitErr, phase, outcome)
	}
	observed, _, readErr := named.observe(ctx, row.Target)
	row.Observed = &observed
	if submitErr != nil || receipt.Status != "acknowledged" {
		row.Status = "unknown"
		return out.failure(*row, "The effect of this submission is uncertain. Review the current value.", errors.Join(submitErr, readErr), errs.PhaseSubmission, errs.OutcomeUnknown)
	}
	if readErr != nil || !matchesEdit(row.Op, row.Intended, observed) {
		row.Status = "unverified"
		return out.failure(*row, "Tableau acknowledged the edit. Its intended value could not be verified.", readErr, errs.PhaseVerification, errs.OutcomeConfirmed)
	}
	row.Status = "verified"
	return nil
}

// ReviewEdits checks all requested properties even if an earlier one differs.
func ReviewEdits(ctx context.Context, reader TDSReader, target EditTarget, env string, changes []EditChange) (EditOutput, error) {
	out := EditOutput{Mode: "review", Environment: env, EditTarget: target}
	if err := ValidateEditChanges(changes); err != nil {
		return out, err
	}
	for i, c := range changes {
		out.Items = append(out.Items, editItem(c, i))
	}
	scope := (editObservations{reader: reader, kind: "workcopy", id: target.WorkCopyLUID}).forPlan(ctx, editSelectors(out.Items))
	var first error
	for i := range out.Items {
		item := &out.Items[i]
		current, eligibility, err := scope.observe(ctx, item.Target)
		item.Eligibility = eligibility
		item.Before = current
		item.Observed = &current
		switch {
		case err != nil:
			item.Status = "unknown"
		case !matchesEdit(item.Op, item.Intended, current):
			item.Status = "different"
		default:
			item.Status = "matched"
		}
		if item.Status != "matched" && first == nil {
			first = out.failure(*item, fmt.Sprintf("Review entry %d is %s.", item.Index, item.Status), err, errs.PhaseVerification, errs.OutcomeNotAttempted)
			out.Help = []string{out.inspectCommand(*item)}
		}
	}
	return out, first
}
