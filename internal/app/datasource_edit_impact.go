package app

import (
	"context"
	"errors"
	"time"

	ds "github.com/ahillspace/tadx/actions/datasource"
	"github.com/ahillspace/tadx/internal/errs"
	resourcelineage "github.com/ahillspace/tadx/internal/resources/lineage"
	"github.com/ahillspace/tadx/internal/value"
)

func (c *remoteContentCommands) DatasourceImpact(ctx context.Context, env, id string, limit int) (any, error) {
	const op = "datasource.impact"
	if limit < 1 || limit > ds.ImpactDisplayMax {
		return nil, errs.New(errs.KindUsage, "Choose an impact display limit between 1 and 100.")
	}
	if !value.ValidTDSLUID(id) {
		return nil, errs.New(errs.KindUsage, "Provide an exact work-copy UUID.")
	}
	for _, read := range []string{"datasource.work-copy", "datasource.elements"} {
		if err := c.runtime.checkManagedCapability(read); err != nil {
			return nil, err
		}
	}
	conn, err := c.tdsConnect(ctx, op, env, false)
	if err != nil {
		return nil, err
	}
	if err := checkTDSText(conn.tds.TDSRedactor(), env, id); err != nil {
		return nil, err
	}
	target, err := conn.editTarget(ctx, op, id, ds.EditTarget{})
	if err != nil {
		return nil, err
	}
	if !value.ValidTDSLUID(target.DatasourceLUID) {
		return nil, &errs.Error{ID: "datasource.impact.origin_unknown", Operation: op, Resource: id, Kind: errs.KindOperation,
			Summary: "A scoped checkout receipt identifying the original published datasource is required.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	out, comparisonErr := ds.CompareImpact(ctx, conn.tds, target, conn.environment.Alias)
	out.DisplayLimit = limit
	var catalogErr error
	if len(out.FieldUse) > 0 && ctx.Err() == nil {
		catalogErr = c.runtime.checkManagedCapability("lineage.pull")
		if catalogErr != nil {
			out.LineageStatus = "denied"
			out.Warnings = append(out.Warnings, "Managed policy denied lineage.pull. Changed field use is unknown.")
		} else {
			selection, err := value.SelectLineageTypes([]string{"fields", "views", "dashboards", "workbooks", "embedded-datasources", "published-datasources"}, nil, false)
			if err != nil {
				return out, err
			}
			out.LineageObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
			graph, captureErr := conn.lineage.CaptureLineage(ctx, resourcelineage.Request{Kind: "published_datasource", RESTLUID: target.DatasourceLUID, Direction: "downstream", Depth: 3, Selection: &selection})
			catalogErr = captureErr
			out.Warnings = append(out.Warnings, graph.Warnings...)
			out.RequestIDs = append(out.RequestIDs, graph.RequestIDs...)
			out.LineageCoverage, out.LineageFailure = graph.Coverage, graph.Failure
			out.LineageStatus = "observed"
			if graph.RootMetadataID == "" {
				out.LineageStatus = "unavailable"
			} else if !graph.Complete || captureErr != nil {
				out.LineageStatus = "partial"
			}
			out.TraceFieldUse(graph.RootMetadataID, graph.RootFieldsComplete, graph.Nodes, graph.Edges)
			if out.LineageStatus != "observed" {
				out.Complete = false
			}
		}
	}
	if err := errors.Join(comparisonErr, catalogErr, ctx.Err()); !out.Complete || err != nil {
		out.Complete = false
		return out, &errs.Error{ID: "datasource.impact.incomplete", Kind: errs.KindOperation, Operation: op, Resource: id, Summary: "Some source properties or field-use evidence could not be established.", Cause: err, Phase: errs.PhaseVerification, Outcome: errs.OutcomeNotAttempted, TableauRequestID: errs.TableauRequestID(err)}
	}
	return out, nil
}
