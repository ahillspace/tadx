package app

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/artifact"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/twbschema"
)

func (structureService) ValidateWorkbook(ctx context.Context, file, original string) (workbook.ValidationReport, error) {
	const op = "workbook.validate"
	failure := func(field string, err error) error {
		return &errs.Error{ID: op + "." + field, Operation: op, Kind: errs.KindOperation, Summary: "Could not check the " + field + " workbook.", Cause: err, Retryable: errs.Bool(false), CorrectiveAction: "Check the selected .twb and retry."}
	}
	doc, err := artifact.ReadWorkbookXML(ctx, file, twbschema.DocumentLimit)
	if err != nil {
		return workbook.ValidationReport{}, failure("edited", err)
	}
	report := workbook.ValidationReport{File: filepath.Base(file), Status: "xml_checked"}
	if original == "" {
		report.Notes = []string{"XML and workbook root checked. Supply --original to compare schema warnings."}
		return report, nil
	}
	baseline, err := artifact.ReadWorkbookXML(ctx, original, twbschema.DocumentLimit)
	if err != nil {
		return workbook.ValidationReport{}, failure("original", err)
	}
	report.Original = filepath.Base(original)
	schema, note, err := twbschema.Select(doc)
	if err != nil {
		return workbook.ValidationReport{}, failure("schema", err)
	}
	report.Schema = schema.Version()
	if note != "" {
		report.Notes = append(report.Notes, note)
	}
	// Use one rule set for both files so a schema-version difference alone
	// cannot create a warning in the comparison.
	current, err := schema.Validate(ctx, doc)
	if err != nil {
		return workbook.ValidationReport{}, failure("edited", err)
	}
	before, err := schema.Validate(ctx, baseline)
	if err != nil {
		return workbook.ValidationReport{}, failure("original", err)
	}
	report.Status = "no_new_issues"
	var added, uncertain int
	for _, finding := range twbschema.CompareIssues(current, before) {
		attribution := "new"
		if finding.Uncertain {
			attribution = "uncertain"
			uncertain++
		} else {
			added++
		}
		report.Issues = append(report.Issues, workbook.ValidationIssue{Line: finding.Line, Path: finding.Path, Message: finding.Message, Attribution: attribution})
	}
	report.NewCount, report.UncertainCount = &added, &uncertain
	if added > 0 || uncertain > 0 {
		report.Status = "review"
	}
	if before.Omitted > 0 || current.Omitted > 0 {
		report.Status = "incomplete"
		report.Notes = append(report.Notes, fmt.Sprintf("Schema warning limit reached. Edited warnings omitted: %d. Original warnings omitted: %d.", current.Omitted, before.Omitted))
		return report, &errs.Error{ID: op + ".incomplete", Operation: op, Kind: errs.KindOperation, Summary: "The comparison reached its workbook warning limit.", Retryable: errs.Bool(false), CorrectiveAction: "Inspect the retained warnings before relying on this comparison."}
	}
	return report, nil
}
