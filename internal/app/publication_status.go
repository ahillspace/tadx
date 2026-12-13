package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	jobactions "github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/jobmonitor"
	"github.com/ahillspace/tadx/internal/operationrun"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	resourceworkbook "github.com/ahillspace/tadx/internal/resources/workbook"
	"github.com/ahillspace/tadx/internal/tableau/job"
)

const maxOperationReceiptChecks = 100

// inspectPublicationOperation reads one exact local operation record. A live
// worker is never authenticated or disturbed. A finished remote-pending run
// may perform one bounded exact read per unfinished saved receipt.
func (r *runtimeDependencies) inspectPublicationOperation(ctx context.Context, input jobactions.InspectInput) (jobactions.InspectResult, error) {
	store, err := publicationOperationStore(r.operationDirectory)
	if err != nil {
		return jobactions.InspectResult{}, err
	}
	record, err := store.Read(input.OperationID)
	if err != nil {
		return jobactions.InspectResult{}, err
	}
	if !nativeLongOperation(record.Operation) {
		return jobactions.InspectResult{}, fmt.Errorf("operation %q is not a supported native publish or download operation", record.ID)
	}
	return r.inspectPublicationRecord(ctx, input, store, record)
}

func (r *runtimeDependencies) inspectPublicationRecord(ctx context.Context, input jobactions.InspectInput, store operationrun.Store, record operationrun.Record) (jobactions.InspectResult, error) {
	alive, err := store.Alive(record.ID)
	if err != nil {
		return jobactions.InspectResult{}, err
	}
	// The worker may have saved its final result and released the lease
	// since the first read. Confirm interruption before checking receipts.
	if !alive && record.Phase == operationrun.PhaseRunning {
		record, err = store.ReadContext(ctx, record.ID)
		if err != nil {
			return jobactions.InspectResult{}, err
		}
	}
	view := operationView(record, alive)
	if view.Environment == "" || view.Site == "" {
		environment, site := r.savedPublicationTarget(record)
		if view.Environment == "" {
			view.Environment = environment
		}
		if view.Site == "" {
			view.Site = site
		}
	}
	if input.Environment != "" && view.Environment != "" && input.Environment != view.Environment {
		return jobactions.InspectResult{}, fmt.Errorf("operation %q belongs to environment %q, not %q", record.ID, view.Environment, input.Environment)
	}
	if input.Site != "" && view.Environment != "" && input.Site != view.Site {
		return jobactions.InspectResult{}, fmt.Errorf("operation %q belongs to site %q, not %q", record.ID, view.Site, input.Site)
	}
	result := jobactions.InspectResult{Environment: view.Environment, Site: view.Site, Operation: view}
	finished := record.Phase == operationrun.PhaseCompleted || record.Phase == operationrun.PhaseFailed
	if finished || ((record.Phase == operationrun.PhaseRemotePending || record.Phase == operationrun.PhaseRunning) && !alive) {
		warnings, items, environment, site := r.inspectPublicationReceipts(ctx, record, finished)
		if view.Environment == "" {
			view.Environment = environment
			result.Environment = environment
		}
		if view.Site == "" {
			view.Site = site
			result.Site = site
		}
		if input.Environment != "" && environment != "" && input.Environment != environment {
			return jobactions.InspectResult{}, fmt.Errorf("operation %q belongs to environment %q, not %q", record.ID, environment, input.Environment)
		}
		if input.Site != "" && site != "" && input.Site != site {
			return jobactions.InspectResult{}, fmt.Errorf("operation %q belongs to site %q, not %q", record.ID, site, input.Site)
		}
		if finished || record.Phase == operationrun.PhaseRemotePending {
			updated, updateWarnings := r.reconcilePublicationReceipts(ctx, record, items)
			warnings = append(warnings, updateWarnings...)
			if updated != nil {
				record = *updated
				view = operationView(record, alive)
				view.Environment, view.Site = result.Environment, result.Site
				result.Operation = view
			}
		}
		view.Items = items
		if record.Phase == operationrun.PhaseRemotePending && len(record.FullResult) == 0 && len(items) > 0 {
			// Compact rendering strips receipt paths. Match against the retained
			// progress before that step, never by parallel completion order.
			snapshot, _ := view.FullSnapshot.(map[string]any)
			if rows, ok := snapshot["items"].([]any); ok {
				matched := make(map[string]bool)
				publicationValueContains(rows, func(object map[string]any) bool {
					if item, ok := matchingPublicationItem(object, items); ok {
						matched[item.ReceiptPath] = true
					}
					return len(matched) == len(items)
				})
				for _, item := range items {
					if !matched[item.ReceiptPath] {
						view.Unmatched = append(view.Unmatched, item)
					}
				}
			}
		}
		result.Warnings = append(result.Warnings, warnings...)
	}
	control, controlErr := store.ReadCancel(record.ID)
	if controlErr != nil && !errors.Is(controlErr, operationrun.ErrCancelUnsupported) {
		result.Warnings = append(result.Warnings, controlFailureMessage("read", controlErr))
	} else if controlErr == nil && !control.RequestedAt.IsZero() {
		result.Operation.Cancellation = "cancellation_requested"
		if !control.AcknowledgedAt.IsZero() {
			result.Operation.Cancellation = "cancellation_acknowledged"
		}
	}
	if strings.HasPrefix(record.Activity, controlFailurePrefix) {
		result.Warnings = append(result.Warnings, record.Activity)
	}
	return result, nil
}

func (r *runtimeDependencies) savedPublicationTarget(record operationrun.Record) (string, string) {
	receiptStore, err := r.publicationReceiptStore()
	if err != nil {
		return "", ""
	}
	for index, rawPath := range record.ReceiptPaths {
		if index >= maxOperationReceiptChecks {
			break
		}
		path := rawPath
		if !filepath.IsAbs(path) {
			path = filepath.Join(receiptStore.Directory, path)
		}
		receipt, readErr := receiptStore.ReadPath(path)
		if readErr == nil && (receipt.Environment != "" || receipt.Site != "") {
			return receipt.Environment, receipt.Site
		}
	}
	return "", ""
}

func operationView(record operationrun.Record, alive bool) *jobactions.OperationView {
	status := operationStatus(record.Phase, alive)
	if record.Phase == operationrun.PhaseFailed && publicationSnapshotStatus(record) == "partial_failure" {
		status = "partial_failure"
	}
	stopped := record.Detached || (record.Phase == operationrun.PhaseRunning && !alive)
	view := &jobactions.OperationView{
		ID:           record.ID,
		Operation:    record.Operation,
		Status:       status,
		Phase:        string(record.Phase),
		Alive:        alive,
		Activity:     record.Activity,
		RequestedAt:  record.RequestedAt,
		StartedAt:    record.StartedAt,
		FinishedAt:   record.FinishedAt,
		ExitCode:     record.ExitCode,
		Snapshot:     publicationSnapshot(record, false, stopped),
		FullSnapshot: publicationSnapshot(record, true, stopped),
	}
	view.Environment, view.Site = publicationTarget(record)
	if record.Phase != operationrun.PhaseCompleted || publicationDestinationUnresolved(record) {
		view.CheckStatus = publicationCheckCommand(record)
	}
	return view
}

func operationStatus(phase operationrun.Phase, alive bool) string {
	switch phase {
	case operationrun.PhaseRequested:
		return "starting"
	case operationrun.PhaseRunning:
		if !alive {
			return "interrupted"
		}
		return "running"
	case operationrun.PhaseRemotePending:
		return "pending"
	case operationrun.PhaseCompleted:
		return "succeeded"
	case operationrun.PhaseFailed:
		return "failed"
	default:
		return string(phase)
	}
}

func (r *runtimeDependencies) inspectPublicationReceipts(ctx context.Context, record operationrun.Record, finished bool) ([]string, []jobactions.OperationItem, string, string) {
	receiptStore, err := r.publicationReceiptStore()
	if err != nil {
		return []string{err.Error()}, nil, "", ""
	}
	warnings := make([]string, 0)
	items := make([]jobactions.OperationItem, 0, min(len(record.ReceiptPaths), maxOperationReceiptChecks))
	environment, site := "", ""
	if len(record.ReceiptPaths) > maxOperationReceiptChecks {
		warnings = append(warnings, fmt.Sprintf("receipt checks limited to %d of %d saved paths", maxOperationReceiptChecks, len(record.ReceiptPaths)))
	}
	connections := make(map[string]authenticatedTableau)
	var retained map[string]map[string]any
	savedResult := func(path string) map[string]any {
		if retained == nil {
			retained = savedPublicationResults(record)
		}
		return retained[path]
	}
	for index, rawPath := range record.ReceiptPaths {
		if index >= maxOperationReceiptChecks {
			break
		}
		path := rawPath
		if !filepath.IsAbs(path) {
			path = filepath.Join(receiptStore.Directory, path)
		}
		receipt, readErr := receiptStore.ReadPath(path)
		item := jobactions.OperationItem{Key: receiptKey(index, path), ReceiptPath: filepath.ToSlash(path)}
		if readErr != nil {
			item.Status = "unknown"
			if saved := savedResult(item.ReceiptPath); saved != nil {
				item.Status = saved["status"].(string)
			}
			item.Error = readErr.Error()
			warnings = append(warnings, fmt.Sprintf("receipt %q could not be read: %v", filepath.ToSlash(path), readErr))
			items = append(items, item)
			continue
		}
		fromOperation := false
		if receipt.Observation.ID != "" && receipt.Verification != "confirmed" {
			fromOperation = restorePublicationJob(&receipt, savedResult(item.ReceiptPath))
		}
		// An unknown synchronous response may have returned a different
		// destination or none at all. Preserve the result's own evidence.
		if receipt.Observation.ID != "" || receipt.Observation.Status != "unknown" {
			item.Name, item.Project = receipt.Name, receipt.ProjectID
		}
		item.JobID = receipt.Observation.ID
		if !finished && environment == "" {
			environment, site = receipt.Environment, receipt.Site
		}
		item.Status, item.ResourceID = receipt.Observation.Status, receipt.Observation.ResourceID
		item.Verification = receipt.Verification
		workbook := receipt.Operation == "workbook.publish" && (item.Verification == "destination_mismatch" || item.Verification == "destination_unavailable")
		datasource := receipt.Operation == "datasource.publish" && item.Verification == "destination_mismatch"
		synchronous := item.JobID == "" && item.Status == "succeeded" && item.ResourceID != ""
		if (workbook || datasource) && synchronous {
			var saved map[string]any
			if receipt.Returned == nil {
				saved = savedResult(item.ReceiptPath)
			}
			actual, settled := synchronousDestination(receipt, saved)
			// Leave omitted fields empty until an exact lookup confirms them.
			item.Name, item.Project = actual.Name, actual.ProjectID
			if settled {
				items = append(items, item)
				continue
			}
		}
		if (finished || fromOperation) && (item.Status != "succeeded" || item.Verification == "confirmed") {
			items = append(items, item)
			continue
		}
		if !receipt.Observation.Terminal() {
			latest, checkErr := r.inspectReceiptOnce(ctx, receipt, connections)
			if checkErr != nil {
				item.Status = "unknown"
				item.Error = checkErr.Error()
				warnings = append(warnings, fmt.Sprintf("receipt %q was not rechecked: %v", filepath.ToSlash(path), checkErr))
				items = append(items, item)
				continue
			}
			receipt = latest
			item.Status, item.ResourceID = receipt.Observation.Status, receipt.Observation.ResourceID
		}
		recheckMismatch := item.JobID != "" && item.ResourceID != "" && item.Verification == "destination_mismatch"
		item, receipt, warnings = r.resolveReceiptItem(ctx, item, receipt, connections, warnings)
		// A synchronous receipt has no job ID. An unavailable lookup cannot
		// disprove an earlier confirmation of this exact workbook and target.
		if workbook && synchronous && item.Verification == "destination_unavailable" {
			saved := savedResult(item.ReceiptPath)
			if saved["status"] == "succeeded" && saved["verification"] == "confirmed" && saved["tableau_job_id"] == nil &&
				saved["workbook_luid"] == item.ResourceID && saved["workbook_name"] == receipt.Name && saved["project_luid"] == receipt.ProjectID {
				fromOperation = true
				item.Verification, item.Name, item.Project = "confirmed", receipt.Name, receipt.ProjectID
			}
		}
		// A failed recheck cannot settle conflicting evidence. Keep the operation's
		// confirmation and leave the mismatch on disk for the next inspection.
		if recheckMismatch && item.Verification == "destination_unavailable" && restorePublicationJob(&receipt, savedResult(item.ReceiptPath)) {
			fromOperation = true
			item.Verification = receipt.Verification
			warnings = append(warnings, fmt.Sprintf("destination mismatch for receipt %q could not be rechecked. Keeping the earlier operation confirmation.", item.ReceiptPath))
		}
		// A saved result can support destination checks, but cannot rebuild
		// the job's complete observation for the separate receipt store.
		if !fromOperation {
			if _, saveErr := receiptStore.Save(ctx, receipt); saveErr != nil {
				warnings = append(warnings, fmt.Sprintf("receipt %q was checked but its state could not be saved: %v", filepath.ToSlash(path), saveErr))
			}
		}
		items = append(items, item)
	}
	return warnings, items, environment, site
}

// The operation update can succeed even when writing the receipt fails.
// Recover only stronger evidence for the same receipt path and job.
func restorePublicationJob(receipt *jobmonitor.Receipt, saved map[string]any) bool {
	if saved["tableau_job_id"] != receipt.Observation.ID {
		return false
	}
	status := saved["status"].(string)
	verification, _ := saved["verification"].(string)
	if receipt.Observation.Terminal() {
		if receipt.Observation.Status != "succeeded" || status != "succeeded" || verification != "confirmed" || receipt.Verification == "destination_mismatch" {
			return false
		}
	}
	kind := strings.TrimSuffix(receipt.Operation, ".publish")
	id, _ := saved[kind+"_luid"].(string)
	if receipt.Observation.ResourceID != "" && receipt.Observation.ResourceID != id {
		return false
	}
	receipt.Observation.Status, receipt.Observation.ResourceID = status, id
	receipt.Verification = verification
	return true
}

// A later read cannot verify the original synchronous response. In particular,
// looking up its returned LUID cannot prove it matched the planned replacement.
func synchronousDestination(receipt jobmonitor.Receipt, saved map[string]any) (jobmonitor.ReturnedDestination, bool) {
	var actual jobmonitor.ReturnedDestination
	if receipt.Returned != nil {
		actual = *receipt.Returned
	} else {
		// Older receipts only stored the requested name and project. Only use
		// the retained result for this exact receipt and resource.
		kind := strings.TrimSuffix(receipt.Operation, ".publish")
		if saved[kind+"_luid"] == receipt.Observation.ResourceID && saved["verification"] == receipt.Verification {
			actual.Name, _ = saved[kind+"_name"].(string)
			actual.ProjectID, _ = saved["project_luid"].(string)
		}
	}
	if receipt.Verification != "destination_mismatch" {
		return actual, false
	}
	// A workbook response may omit either field. A supplied conflict settles
	// verification, but matching fields may just reflect an earlier inspection.
	if receipt.Operation == "workbook.publish" {
		return actual, workbookDestinationConflicts(receipt, actual.Name, actual.ProjectID)
	}
	// Datasource mismatches can also reflect the planned append or replace LUID.
	return actual, receipt.Operation == "datasource.publish"
}

func workbookDestinationConflicts(receipt jobmonitor.Receipt, name, project string) bool {
	return (name != "" && name != receipt.Name) || (project != "" && project != receipt.ProjectID)
}

func (r *runtimeDependencies) resolveReceiptItem(ctx context.Context, item jobactions.OperationItem, receipt jobmonitor.Receipt, connections map[string]authenticatedTableau, warnings []string) (jobactions.OperationItem, jobmonitor.Receipt, []string) {
	if receipt.Observation.Status != "succeeded" {
		return item, receipt, warnings
	}
	confirmSynchronousFlow(&receipt)
	item.Verification = receipt.Verification
	if receipt.Verification == "confirmed" || (item.ResourceID != "" && (receipt.Name == "" || receipt.ProjectID == "")) {
		return item, receipt, warnings
	}
	if receipt.Operation == "flow.publish" {
		if receipt.Verification == "" {
			item.Verification, receipt.Verification = "destination_unavailable", "destination_unavailable"
		}
		warnings = append(warnings, fmt.Sprintf("destination for receipt %q could not be confirmed from the saved flow publication", item.ReceiptPath))
		return item, receipt, warnings
	}
	connection, err := r.receiptConnection(ctx, receipt, connections)
	if err != nil {
		item.Verification, receipt.Verification = "destination_unavailable", "destination_unavailable"
		warnings = append(warnings, fmt.Sprintf("destination for receipt %q could not be confirmed: %v", item.ReceiptPath, err))
		return item, receipt, warnings
	}
	resourceID, name, project, err := r.resolveReceiptDestination(ctx, receipt, connection)
	if err != nil {
		item.Verification, receipt.Verification = "destination_unavailable", "destination_unavailable"
		warnings = append(warnings, fmt.Sprintf("destination for receipt %q could not be confirmed: %v", item.ReceiptPath, err))
		return item, receipt, warnings
	}
	if resourceID != "" {
		if name != receipt.Name || project != receipt.ProjectID || (receipt.Observation.ResourceID != "" && resourceID != receipt.Observation.ResourceID) {
			item.Verification, receipt.Verification = "destination_mismatch", "destination_mismatch"
			warnings = append(warnings, "Published destination does not match the saved exact name and project; do not republish to repair confirmation.")
			return item, receipt, warnings
		}
		item.ResourceID = resourceID
		receipt.Observation.ResourceID = resourceID
	}
	if name != "" {
		item.Name = name
		receipt.Name = name
	}
	if project != "" {
		item.Project = project
		receipt.ProjectID = project
	}
	if item.ResourceID == "" {
		item.Verification, receipt.Verification = "destination_pending", "destination_pending"
	} else {
		item.Verification, receipt.Verification = "confirmed", "confirmed"
	}
	return item, receipt, warnings
}

func (r *runtimeDependencies) resolveReceiptDestination(ctx context.Context, receipt jobmonitor.Receipt, connection authenticatedTableau) (string, string, string, error) {
	clients := r.clients(connection)
	paths := clients.projectDiscovery
	switch receipt.Operation {
	case "workbook.publish":
		adapter := resourceworkbook.NewAdapterWithProjectResolver(clients.workbooks, paths)
		if receipt.Observation.ResourceID != "" {
			if receipt.Observation.ID == "" {
				item, err := adapter.ReadWorkbookDestination(ctx, receipt.Observation.ResourceID)
				if err == nil && (item.Name == "" || item.ProjectLUID == "") && !workbookDestinationConflicts(receipt, item.Name, item.ProjectLUID) {
					err = errors.New("workbook response omitted the exact name or project")
				}
				return item.LUID, item.Name, item.ProjectLUID, err
			}
			item, err := adapter.ResolveWorkbook(ctx, identity.Selector{LUID: identity.LUID(receipt.Observation.ResourceID)})
			if err != nil {
				return receipt.Observation.ResourceID, receipt.Name, receipt.ProjectID, err
			}
			return item.LUID, item.Name, item.ProjectLUID, nil
		}
		if receipt.Name == "" || receipt.ProjectID == "" {
			return "", receipt.Name, receipt.ProjectID, errors.New("receipt has no exact workbook name and project")
		}
		matches, err := adapter.FindWorkbooks(ctx, receipt.Name, receipt.ProjectID)
		if err != nil {
			return "", receipt.Name, receipt.ProjectID, err
		}
		if len(matches) == 0 {
			return "", receipt.Name, receipt.ProjectID, nil
		}
		if len(matches) != 1 || matches[0].Name != receipt.Name || matches[0].ProjectLUID != receipt.ProjectID {
			return "", receipt.Name, receipt.ProjectID, fmt.Errorf("exact workbook destination is ambiguous or unavailable")
		}
		return matches[0].LUID, matches[0].Name, matches[0].ProjectLUID, nil
	case "datasource.publish":
		adapter := resourcedatasource.NewAdapterWithProjectResolver(clients.datasources, paths)
		if receipt.Observation.ResourceID != "" {
			item, err := adapter.ResolveDatasource(ctx, identity.Selector{LUID: identity.LUID(receipt.Observation.ResourceID)})
			if err != nil {
				return receipt.Observation.ResourceID, receipt.Name, receipt.ProjectID, err
			}
			return item.LUID, item.Name, item.ProjectLUID, nil
		}
		if receipt.Name == "" || receipt.ProjectID == "" {
			return "", receipt.Name, receipt.ProjectID, errors.New("receipt has no exact datasource name and project")
		}
		matches, err := adapter.FindDatasources(ctx, receipt.Name, receipt.ProjectID)
		if err != nil {
			return "", receipt.Name, receipt.ProjectID, err
		}
		if len(matches) == 0 {
			return "", receipt.Name, receipt.ProjectID, nil
		}
		if len(matches) != 1 || matches[0].Name != receipt.Name || matches[0].ProjectLUID != receipt.ProjectID {
			return "", receipt.Name, receipt.ProjectID, fmt.Errorf("exact datasource destination is ambiguous or unavailable")
		}
		return matches[0].LUID, matches[0].Name, matches[0].ProjectLUID, nil
	default:
		return "", receipt.Name, receipt.ProjectID, fmt.Errorf("destination resolution is unsupported for operation %q", receipt.Operation)
	}
}

func (r *runtimeDependencies) inspectReceiptOnce(ctx context.Context, receipt jobmonitor.Receipt, connections map[string]authenticatedTableau) (jobmonitor.Receipt, error) {
	if receipt.Environment == "" || receipt.Observation.ID == "" {
		return receipt, errors.New("saved receipt has incomplete exact target or job identity")
	}
	if receipt.ConfigPath != "" && r.configPath != "" {
		expected, expectedErr := filepath.Abs(receipt.ConfigPath)
		actual, actualErr := filepath.Abs(r.configPath)
		if expectedErr == nil && actualErr == nil && expected != actual {
			return receipt, errors.New("saved receipt config path does not match the selected status configuration")
		}
	}
	connection, err := r.receiptConnection(ctx, receipt, connections)
	if err != nil {
		return receipt, err
	}
	status, err := job.NewClient(connection.transport, connection.session, connection.environment.URL).Inspect(ctx, receipt.Observation.ID)
	if err != nil {
		return receipt, err
	}
	if receipt.Observation.Type != "" && receipt.Observation.Type != status.Type {
		return receipt, errors.New("saved receipt job type changed during exact inspection")
	}
	receipt.Observation = status
	return receipt, nil
}

func (r *runtimeDependencies) receiptConnection(ctx context.Context, receipt jobmonitor.Receipt, connections map[string]authenticatedTableau) (authenticatedTableau, error) {
	server := receipt.Server
	if server != "" {
		var err error
		server, err = config.CanonicalMutationServer(server)
		if err != nil {
			return authenticatedTableau{}, fmt.Errorf("invalid saved receipt server: %w", err)
		}
	}
	key := receipt.Environment + "\x00" + receipt.Site + "\x00" + server
	connection, ok := connections[key]
	if !ok {
		var err error
		connection, err = r.tableauConnection(ctx, receipt.Environment, false)
		if err != nil {
			return connection, err
		}
	}
	selectedServer, serverErr := config.CanonicalMutationServer(connection.environment.URL)
	serverMismatch := server != "" && (serverErr != nil || selectedServer != server)
	// An empty content URL is the Tableau default site. It is a real target,
	// not a wildcard, so a receipt for that site must not be checked through a
	// named site. Legacy receipts may omit SiteID, but a present ID is exact.
	siteMismatch := connection.environment.SiteContentURL != receipt.Site
	siteIDMismatch := receipt.SiteID != "" && connection.session.SiteLUID() != receipt.SiteID
	if serverMismatch || siteMismatch || siteIDMismatch {
		return connection, errors.New("saved receipt target does not match the authenticated environment and site")
	}
	connections[key] = connection
	return connection, nil
}

func (r *runtimeDependencies) reconcilePublicationReceipts(ctx context.Context, record operationrun.Record, items []jobactions.OperationItem) (*operationrun.Record, []string) {
	if len(items) == 0 || len(items) != len(record.ReceiptPaths) {
		return nil, nil
	}
	// When neither final projection fit, the last progress update is the
	// only evidence of batch items without a receipt.
	compactSource := record.CompactResult
	if len(compactSource) == 0 && len(record.FullResult) == 0 {
		compactSource = record.LiveResults
	}
	failed := record.Phase == operationrun.PhaseFailed || publicationHasFailure(record.FullResult) || publicationHasFailure(compactSource)
	pending := false
	for _, item := range items {
		switch item.Status {
		case "failed", "cancelled":
			failed = true
		case "succeeded":
		default:
			pending = true
		}
	}
	phase, status := operationrun.PhaseCompleted, "succeeded"
	if failed {
		phase, status = operationrun.PhaseFailed, "failed"
	}
	var full, compact []byte
	if !pending {
		full = mergePublicationResult(record.FullResult, items, status, record.Operation)
		compact = mergePublicationResult(compactSource, items, status, record.Operation)
		pending = publicationHasPending(full) || publicationHasPending(compact)
	}
	if pending {
		phase, status = record.Phase, "pending"
		if failed {
			status = "partial_failure"
		}
		full = mergePublicationResult(record.FullResult, items, status, record.Operation)
		compact = mergePublicationResult(compactSource, items, status, record.Operation)
	}
	if phase == record.Phase && (pending || (!record.FinishedAt.IsZero() && record.ExitCode != nil)) &&
		bytes.Equal(compact, record.CompactResult) && bytes.Equal(full, record.FullResult) {
		return nil, nil
	}
	store, err := publicationOperationStore(r.operationDirectory)
	if err != nil {
		return nil, []string{fmt.Sprintf("operation state could not be reopened for reconciliation: %v", err)}
	}
	result, err := store.Update(record.ID, func(current *operationrun.Record) error {
		if current.Version != record.Version {
			return errors.New("operation changed during receipt inspection")
		}
		setPublicationResults(current, compact, full)
		if pending {
			return nil
		}
		current.Phase = phase
		if current.FinishedAt.IsZero() {
			current.FinishedAt = time.Now().UTC()
			if r.now != nil {
				current.FinishedAt = r.now().UTC()
			}
		}
		if current.ExitCode == nil {
			code := 0
			if failed {
				code = 1
			}
			current.ExitCode = &code
		}
		return nil
	})
	if err != nil {
		kind := "confirmed"
		if pending {
			kind = "partial"
		}
		return nil, []string{fmt.Sprintf("%s receipt states could not be saved to operation %q: %v", kind, record.ID, err)}
	}
	return &result, nil
}

func savedPublicationResults(record operationrun.Record) map[string]map[string]any {
	retained := make(map[string]map[string]any)
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			path, _ := v["receipt_path"].(string)
			path = filepath.ToSlash(path)
			status, _ := v["status"].(string)
			if path != "" && retained[path] == nil && (status == "succeeded" || status == "failed" || status == "cancelled") {
				retained[path] = v
			}
			visit(v["output"])
			visit(v["result"])
			visit(v["items"])
		case []any:
			for _, child := range v {
				visit(child)
			}
		}
	}
	for _, data := range []json.RawMessage{record.FullResult, record.CompactResult} {
		if len(retained) == len(record.ReceiptPaths) {
			break
		}
		var value any
		if json.Unmarshal(data, &value) == nil {
			visit(value)
		}
	}
	return retained
}

func mergePublicationResult(data []byte, items []jobactions.OperationItem, status, operation string) []byte {
	if len(data) == 0 {
		return data
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return data
	}
	object, _ := value.(map[string]any)
	_, explicit := object["status"]
	mergePublicationValue(value, items, operation)
	if object != nil {
		// Failed operations can wrap the same batch projection in an error envelope.
		batch := object
		if output, ok := object["output"].(map[string]any); ok {
			if _, ok := output["items"].([]any); ok {
				batch = output
			}
		}
		// A single failed submission can have an unknown outcome without
		// a pending job. Only a batch can have mixed outcomes.
		if _, isBatch := batch["items"].([]any); !isBatch && status == "partial_failure" {
			status = "failed"
		}
		batch["status"] = status
		countPublicationItems(batch)
		object["status"] = batch["status"]
		// Single full results can inherit success from the completed phase.
		if nested, ok := object["result"].(map[string]any); ok && !explicit && status == "succeeded" && nested["status"] == "succeeded" {
			delete(object, "status")
		}
	}
	merged, err := json.Marshal(value)
	if err != nil {
		return data
	}
	return merged
}

func mergePublicationValue(value any, items []jobactions.OperationItem, operation string) {
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range typed {
			mergePublicationValue(child, items, operation)
		}
		if item, ok := matchingPublicationItem(typed, items); ok {
			if item.Status != "unknown" && item.Status != "destination_pending" && item.Status != "" {
				typed["status"] = item.Status
			}
			setPublicationIdentity(typed, item, operation)
			if item.Verification != "" {
				typed["verification"] = item.Verification
			}
		}
		promotePublicationStatus(typed)
	case []any:
		for _, child := range typed {
			mergePublicationValue(child, items, operation)
		}
	}
}

func matchingPublicationItem(object map[string]any, items []jobactions.OperationItem) (jobactions.OperationItem, bool) {
	path, _ := object["receipt_path"].(string)
	jobID := ""
	for _, key := range []string{"tableau_job_id", "job_id"} {
		if value, ok := object[key].(string); ok {
			jobID = value
			break
		}
	}
	if path == "" && jobID == "" {
		return jobactions.OperationItem{}, false
	}
	for _, item := range items {
		if path != "" && filepath.ToSlash(path) == filepath.ToSlash(item.ReceiptPath) {
			return item, true
		}
		if jobID != "" && item.JobID != "" && jobID == item.JobID {
			return item, true
		}
	}
	return jobactions.OperationItem{}, false
}

func setPublicationIdentity(object map[string]any, item jobactions.OperationItem, operation string) {
	var luidKey, nameKey string
	switch operation {
	case "workbook.publish":
		luidKey, nameKey = "workbook_luid", "workbook_name"
	case "datasource.publish":
		luidKey, nameKey = "datasource_luid", "datasource_name"
	case "flow.publish":
		luidKey, nameKey = "flow_luid", "flow_name"
	}
	if item.ResourceID != "" {
		if luidKey != "" {
			object[luidKey] = item.ResourceID
			delete(object, "resource_id")
		} else if _, exists := object["resource_id"]; exists {
			object["resource_id"] = item.ResourceID
		}
	}
	if item.Name != "" {
		if nameKey != "" {
			object[nameKey] = item.Name
		} else if _, exists := object["name"]; exists {
			object["name"] = item.Name
		}
	}
	if item.Project != "" {
		if _, exists := object["project_luid"]; exists {
			object["project_luid"] = item.Project
		} else if _, exists := object["project_id"]; exists {
			object["project_id"] = item.Project
		} else if luidKey != "" {
			object["project_luid"] = item.Project
		}
	}
}

func promotePublicationStatus(object map[string]any) {
	current, _ := object["status"].(string)
	if current != "" && current != "pending" && current != "running" && current != "queued" && current != "accepted" && current != "unknown" {
		return
	}
	nested, ok := object["result"].(map[string]any)
	if !ok {
		return
	}
	status, _ := nested["status"].(string)
	if status == "succeeded" || status == "failed" || status == "cancelled" || status == "skipped" || status == "destination_pending" {
		object["status"] = status
	}
}

func countPublicationItems(object map[string]any) {
	items, ok := object["items"].([]any)
	if !ok {
		return
	}
	previousStatus, _ := object["status"].(string)
	succeeded, failed, skipped, pending := 0, 0, 0, 0
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			pending++
			continue
		}
		switch entry["status"] {
		case "succeeded":
			succeeded++
		case "failed", "cancelled":
			failed++
		case "skipped":
			skipped++
		default:
			pending++
		}
	}
	object["succeeded"], object["failed"], object["skipped"] = succeeded, failed, skipped
	if pending > 0 {
		object["pending"] = pending
	} else {
		delete(object, "pending")
	}
	if failed+skipped > 0 {
		object["status"] = "partial_failure"
		if succeeded == 0 && pending == 0 {
			object["status"] = "failed"
		}
	} else if previousStatus == "partial_failure" || previousStatus == "failed" {
		object["status"] = previousStatus
	} else if pending > 0 {
		if previousStatus == "pending" {
			object["status"] = "pending"
		} else {
			object["status"] = "running"
		}
	} else {
		object["status"] = "succeeded"
	}
}

func publicationContains(data []byte, matches func(map[string]any) bool) bool {
	var value any
	if len(data) == 0 || json.Unmarshal(data, &value) != nil {
		return false
	}
	return publicationValueContains(value, matches)
}

func publicationValueContains(value any, matches func(map[string]any) bool) bool {
	var visit func(any) bool
	visit = func(value any) bool {
		switch v := value.(type) {
		case map[string]any:
			if matches(v) {
				return true
			}
			for _, child := range v {
				if visit(child) {
					return true
				}
			}
		case []any:
			for _, child := range v {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}

func publicationHasFailure(data []byte) bool {
	return publicationContains(data, func(object map[string]any) bool {
		status, _ := object["status"].(string)
		return status == "failed" || status == "cancelled" || status == "partial_failure" || status == "skipped"
	})
}

func publicationHasPending(data []byte) bool {
	return publicationContains(data, func(object map[string]any) bool {
		status, _ := object["status"].(string)
		return status == "pending" || status == "running" || status == "queued" || status == "unknown" || status == "destination_pending"
	})
}

func publicationSnapshotStatus(record operationrun.Record) string {
	for _, data := range [][]byte{record.FullResult, record.CompactResult, record.LiveResults} {
		if len(data) == 0 {
			continue
		}
		var value map[string]any
		if json.Unmarshal(data, &value) == nil {
			if status, ok := value["status"].(string); ok {
				return status
			}
		}
	}
	return ""
}

func publicationDestinationUnresolved(record operationrun.Record) bool {
	data := record.FullResult
	if len(data) == 0 {
		data = record.CompactResult
	}
	return publicationNeedsDestination(data)
}

func publicationNeedsDestination(data []byte) bool {
	return publicationContains(data, func(object map[string]any) bool {
		verification, _ := object["verification"].(string)
		return strings.HasPrefix(verification, "destination_")
	})
}

func publicationTarget(record operationrun.Record) (string, string) {
	for _, data := range [][]byte{record.FullResult, record.CompactResult, record.LiveResults} {
		var environment, site string
		if publicationContains(data, func(object map[string]any) bool {
			environment, _ = object["environment"].(string)
			site, _ = object["site"].(string)
			return environment != "" || site != ""
		}) {
			return environment, site
		}
	}
	return "", ""
}

func (r *runtimeDependencies) publicationReceiptStore() (jobmonitor.Store, error) {
	directory := r.jobDirectory
	if directory == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return jobmonitor.Store{}, err
		}
		directory = filepath.Join(cache, "tadx", "jobs")
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return jobmonitor.Store{}, err
	}
	return jobmonitor.Store{Directory: absolute}, nil
}

func receiptKey(index int, path string) string {
	if strings.TrimSpace(path) != "" {
		return filepath.ToSlash(path)
	}
	return fmt.Sprintf("receipt-%d", index+1)
}
