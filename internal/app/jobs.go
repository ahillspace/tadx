package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	jobactions "github.com/ahillspace/tadx/actions/job"
	jobcli "github.com/ahillspace/tadx/internal/cli/job"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/jobmonitor"
	"github.com/ahillspace/tadx/internal/operationrun"
	tableauauth "github.com/ahillspace/tadx/internal/tableau/auth"
	tableaujob "github.com/ahillspace/tadx/internal/tableau/job"
)

type jobCommands struct {
	runtime *runtimeDependencies
}

func (c *jobCommands) dependencies() *jobcli.Dependencies {
	return &jobcli.Dependencies{
		Inspect: func(ctx context.Context, input jobactions.InspectInput) (jobactions.InspectOutput, error) {
			return jobactions.Inspect(ctx, c.Inspect, input)
		},
		Wait: func(ctx context.Context, input jobactions.WaitInput) (jobactions.WaitOutput, error) {
			return jobactions.Wait(ctx, c.Wait, input)
		},
		Cancel: func(ctx context.Context, input jobactions.CancelInput) (jobactions.CancelOutput, error) {
			return jobactions.Cancel(ctx, c.Cancel, input)
		},
		InspectUse: registryLeafUse("job.inspect"), InspectShort: registryShort("job.inspect"),
		WaitUse: registryLeafUse("job.wait"), WaitShort: registryShort("job.wait"),
		CancelUse: registryLeafUse("job.cancel"), CancelShort: registryShort("job.cancel"),
	}
}

func (c *jobCommands) Inspect(ctx context.Context, input jobactions.InspectInput) (jobactions.InspectResult, error) {
	if input.OperationID != "" {
		return c.runtime.inspectPublicationOperation(ctx, input)
	}
	connection, err := c.connection(ctx, input.Environment, input.Site, "job.inspect", input.ID)
	if err != nil {
		return jobactions.InspectResult{}, err
	}
	client := tableaujob.NewClient(connection.transport, connection.session, connection.environment.URL)
	status, err := client.Inspect(ctx, input.ID)
	if err != nil {
		return jobactions.InspectResult{Status: status, Environment: connection.environment.Alias, Site: connection.environment.SiteContentURL, Attempts: 1}, c.observationError("job.inspect", connection.environment.Alias, connection.environment.SiteContentURL, input.ID, "Job status could not be read.", err)
	}
	return jobactions.InspectResult{Status: status, Environment: connection.environment.Alias, Site: connection.environment.SiteContentURL, Attempts: 1}, nil
}

func (c *jobCommands) Wait(ctx context.Context, input jobactions.WaitInput) (jobactions.WaitResult, error) {
	store, err := c.store()
	if err != nil {
		return jobactions.WaitResult{}, err
	}
	receipt, path, err := c.resolveReceipt(ctx, store, input)
	if err != nil && input.Receipt == "" && errors.Is(err, os.ErrNotExist) {
		return c.startObservation(ctx, store, input)
	}
	if err != nil {
		return jobactions.WaitResult{}, &errs.Error{ID: "job.wait.receipt", Kind: errs.KindOperation, Operation: "job.wait", Resource: input.ID, Environment: input.Environment, Site: input.Site, Summary: "The accepted job receipt could not be recovered.", Cause: err, Retryable: errs.Bool(false), CorrectiveAction: "Provide the exact durable receipt path or job ID returned by the accepted operation.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	result := waitResult(receipt, path)
	if input.Environment != "" && input.Environment != receipt.Environment {
		return result, c.receiptTargetError(receipt, path, input.Environment, input.Site, "The requested environment does not match the durable job target.", nil)
	}
	if input.Site != "" && input.Site != receipt.Site {
		return result, c.receiptTargetError(receipt, path, receipt.Environment, input.Site, "The requested site does not match the durable job target.", nil)
	}
	if receipt.Observation.Terminal() {
		if input.ID != "" && input.Environment != "" {
			_, environment, err := c.runtime.environment(input.Environment, false)
			if err != nil {
				return jobactions.WaitResult{}, err
			}
			if err := verifyReceiptEnvironment(environment, receipt); err != nil {
				return jobactions.WaitResult{}, c.receiptTargetError(receipt, path, input.Environment, environment.SiteContentURL, "The saved job receipt does not match the selected environment and site.", err)
			}
		}
		return result, nil
	}
	connection, err := c.runtime.tableauConnection(ctx, receipt.Environment, false)
	if err != nil {
		return result, c.receiptRecoveryError(receipt, path, "The saved job target could not be authenticated for recovery.", err, errs.PhaseSetup, errs.OutcomeNotAttempted)
	}
	if err := verifyReceiptTarget(connection, receipt); err != nil {
		return result, c.receiptTargetError(receipt, path, receipt.Environment, receipt.Site, "The saved job receipt does not match the authenticated environment and site.", err)
	}
	// An explicit recovery request is a deliberate fresh-read authorization.
	// Clear only local backoff/error state; the accepted remote identity and
	// pending observation remain unchanged, and no request is resubmitted.
	receipt.ReadFailures = 0
	receipt.LastReadError = ""
	receipt.NextCheck = time.Time{}
	// Re-register every recovered active receipt. Acceptance may have been
	// durably saved even when the original active-index write failed.
	receipt.ManualOnly = false
	receipt.WaitUntil = time.Now().Add(publicationWaitLimit)
	if _, err := store.Register(ctx, receipt); err != nil {
		return result, &errs.Error{ID: "job.wait.register", Kind: errs.KindOperation, Operation: "job.wait", Resource: receipt.Observation.ID, Environment: receipt.Environment, Site: receipt.Site, TableauJobID: receipt.Observation.ID, Summary: "The accepted job could not be restored to the local monitoring pool.", Cause: err, Retryable: errs.Bool(false), CorrectiveAction: c.receiptRecoveryHint(receipt, path), Phase: errs.PhasePersistence, Outcome: errs.OutcomeUnknown}
	}
	return c.monitorJob(ctx, store, receipt, path, connection)
}

func waitResult(receipt jobmonitor.Receipt, path string) jobactions.WaitResult {
	return jobactions.WaitResult{Status: receipt.Observation, Environment: receipt.Environment, Site: receipt.Site, ReceiptPath: filepath.ToSlash(path)}
}

func (c *jobCommands) monitorJob(ctx context.Context, store jobmonitor.Store, receipt jobmonitor.Receipt, path string, connection authenticatedTableau) (jobactions.WaitResult, error) {
	if err := c.runtime.commandSessions().Suspend(ctx); err != nil {
		return waitResult(receipt, path), c.receiptRecoveryError(receipt, path, "Credential coordination could not be released before job monitoring.", err, errs.PhaseSetup, errs.OutcomeUnknown)
	}
	monitor := jobmonitor.Monitor{Store: store, Deadline: receipt.WaitUntil, Observe: c.observer(connection)}
	latest, err := monitor.Wait(ctx, receipt)
	result := waitResult(latest, path)
	if _, ok := errors.AsType[*jobmonitor.PersistenceError](err); ok {
		return result, c.persistenceError(latest, path, err)
	}
	if err != nil && !errors.Is(err, jobmonitor.ErrWaitLimit) {
		failure := c.receiptRecoveryError(latest, path, "Job monitoring stopped without establishing the remote terminal outcome.", err, errs.PhaseVerification, errs.OutcomeUnknown)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			failure.ID = "job.wait.cancelled"
		}
		return result, failure
	}
	return result, nil
}

func (c *jobCommands) Cancel(ctx context.Context, input jobactions.CancelInput) (jobactions.CancelResult, error) {
	if input.OperationID != "" {
		result := jobactions.CancelResult{OperationID: input.OperationID, ControlStatus: "cancellation_unconfirmed"}
		store, err := publicationOperationStore(c.runtime.operationDirectory)
		if err != nil {
			return result, err
		}
		control, err := store.RequestCancel(input.OperationID)
		if err != nil && !errors.Is(err, operationrun.ErrTerminal) {
			return result, err
		}
		record, readErr := store.Read(input.OperationID)
		if readErr != nil {
			return result, readErr
		}
		if !record.FinishedAt.IsZero() {
			result.ControlStatus = "already_finished"
			result.Outcome = publicationSnapshot(record, false, false)
			return result, nil
		}
		if err != nil {
			return result, err
		}
		result.ControlStatus = "cancellation_requested"
		if !control.AcknowledgedAt.IsZero() {
			result.ControlStatus = "cancellation_acknowledged"
		}
		return result, nil
	}
	connection, err := c.connection(ctx, input.Environment, input.Site, "job.cancel", input.ID)
	if err != nil {
		return jobactions.CancelResult{}, err
	}
	client := tableaujob.NewClient(connection.transport, connection.session, connection.environment.URL)
	status, err := client.Inspect(ctx, input.ID)
	if err != nil {
		return jobactions.CancelResult{}, &errs.Error{ID: "job.cancel.inspect", Kind: errs.KindOperation, Operation: "job.cancel", Resource: input.ID, Environment: connection.environment.Alias, Site: connection.environment.SiteContentURL, TableauJobID: input.ID, Summary: "The exact job could not be inspected before cancellation.", Cause: err, Retryable: errs.Bool(false), CorrectiveAction: "Inspect the exact job before attempting cancellation again.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	if !supportedCancellation(status.Type) {
		return jobactions.CancelResult{}, &errs.Error{ID: "job.cancel.unsupported", Kind: errs.KindOperation, Operation: "job.cancel", Resource: input.ID, Environment: connection.environment.Alias, Site: connection.environment.SiteContentURL, TableauJobID: input.ID, Summary: "Tableau does not document cancellation for this job type.", Retryable: errs.Bool(false), CorrectiveAction: "Use job inspect or job wait for this job; cancellation is limited to documented refresh and flow-run job types.", Phase: errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted}
	}
	result := jobactions.CancelResult{Status: status, Environment: connection.environment.Alias, Site: connection.environment.SiteContentURL}
	if status.Terminal() {
		return result, &errs.Error{
			ID: "job.cancel.terminal", Kind: errs.KindOperation, Operation: "job.cancel", Resource: input.ID,
			Environment: result.Environment, Site: result.Site, TableauJobID: input.ID,
			Summary: "The job had already finished. No cancellation was requested.", Retryable: errs.Bool(false),
			CorrectiveAction: "Use the reported job status. Do not repeat cancellation.",
			Phase:            errs.PhaseValidation, Outcome: errs.OutcomeNotAttempted,
		}
	}
	if input.Preview {
		result.Warnings = []string{"Preview only; Tableau was not asked to cancel the job."}
		return result, nil
	}
	result.RequestID, err = client.Cancel(ctx, input.ID)
	if err != nil {
		failure := errs.MutationFailure(errs.Error{
			ID: "job.cancel.request", Kind: errs.KindOperation, Operation: "job.cancel", Resource: input.ID,
			Environment: result.Environment, Site: result.Site, TableauJobID: input.ID, TableauRequestID: result.RequestID,
			Summary: "Tableau did not acknowledge the cancellation request.", Cause: err,
			CorrectiveAction: "Inspect the exact job before attempting cancellation again.",
		}, "")
		if failure.Outcome == errs.OutcomeNotApplied {
			failure.Summary = "Tableau rejected the cancellation request."
			failure.CorrectiveAction = "Correct the cause of the rejection before requesting cancellation again."
		}
		return result, failure
	}
	confirmCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	confirmed, err := client.Inspect(confirmCtx, input.ID)
	if err != nil {
		return result, &errs.Error{
			ID: "job.cancel.confirmation", Kind: errs.KindOperation, Operation: "job.cancel", Resource: input.ID,
			Environment: result.Environment, Site: result.Site, TableauJobID: input.ID, TableauRequestID: result.RequestID,
			Summary: "Tableau accepted cancellation, but bounded confirmation could not read the exact job state.", Cause: err, Retryable: errs.Bool(false),
			CorrectiveAction: "Retain the cancellation request ID and inspect the exact job; do not submit a replacement job.",
			Phase:            errs.PhaseVerification, Outcome: errs.OutcomeUnknown,
		}
	}
	result.Status = confirmed
	switch {
	case confirmed.Status == "cancelled":
		result.Confirmed = true
	case confirmed.Terminal():
		result.Warnings = []string{"Tableau acknowledged the cancellation request, but the job finished without cancellation."}
	default:
		result.Warnings = []string{"Cancellation was acknowledged, but the exact job is not yet cancelled; inspect the exact job again before taking further action."}
	}
	return result, nil
}

func (c *jobCommands) connection(ctx context.Context, environment, site, operation, id string) (authenticatedTableau, error) {
	connection, err := c.runtime.tableauConnection(ctx, environment, false)
	if err != nil {
		environment, resolvedSite := resolvedTarget(environment, site, connection.environment)
		retryable, advice := errs.CompleteRetryAdvice(err, "Review the environment, site, and PAT configuration.")
		return connection, &errs.Error{ID: operation + ".setup", Kind: errs.KindOperation, Operation: operation, Resource: id, Environment: environment, Site: resolvedSite, TableauJobID: id, Summary: "Job connection setup failed.", Cause: err, Retryable: retryable, CorrectiveAction: advice, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	if site != "" && site != connection.environment.SiteContentURL {
		return connection, &errs.Error{ID: operation + ".target", Kind: errs.KindUsage, Operation: operation, Resource: id, Environment: connection.environment.Alias, Site: site, TableauJobID: id, Summary: "The requested site does not match the selected environment.", Retryable: errs.Bool(false), CorrectiveAction: "Select the configured environment that owns the exact job site.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	return connection, nil
}

func (c *jobCommands) store() (jobmonitor.Store, error) {
	directory := c.runtime.jobDirectory
	if directory == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return jobmonitor.Store{}, errors.New("job recovery directory is unavailable")
		}
		directory = filepath.Join(cache, "tadx", "jobs")
	}
	return jobmonitor.Store{Directory: directory}, nil
}

func (c *jobCommands) resolveReceipt(ctx context.Context, store jobmonitor.Store, input jobactions.WaitInput) (jobmonitor.Receipt, string, error) {
	if input.Receipt != "" {
		receipt, err := store.ReadPath(input.Receipt)
		return receipt, filepath.Clean(input.Receipt), err
	}
	return store.FindByJobID(ctx, input.ID, input.Environment, input.Site)
}

func (c *jobCommands) startObservation(ctx context.Context, store jobmonitor.Store, input jobactions.WaitInput) (jobactions.WaitResult, error) {
	connection, err := c.connection(ctx, input.Environment, input.Site, "job.wait", input.ID)
	if err != nil {
		return jobactions.WaitResult{}, err
	}
	client := tableaujob.NewClient(connection.transport, connection.session, connection.environment.URL)
	status, err := client.Inspect(ctx, input.ID)
	if err != nil {
		return jobactions.WaitResult{}, c.observationError("job.wait", connection.environment.Alias, connection.environment.SiteContentURL, input.ID, "The exact job could not be established for monitoring.", err)
	}
	receipt := jobmonitor.Receipt{
		Version:           1,
		Operation:         "job.wait",
		Environment:       connection.environment.Alias,
		Server:            connection.environment.URL,
		Site:              connection.environment.SiteContentURL,
		SiteID:            connection.session.SiteLUID(),
		ConfigPath:        c.runtime.configPath,
		TrackingStartedAt: status.CheckedAt,
		Observation:       status,
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	receipt.CoordinationKey, err = c.runtime.commandSessions().CoordinationKey(saveCtx, authTarget(connection))
	if err != nil {
		failure := c.receiptRecoveryError(receipt, "", "Credential coordination failed after reading the exact job.", err, errs.PhaseSetup, observationOutcome(receipt))
		failure.TableauRequestID = status.RequestID
		return waitResult(receipt, ""), failure
	}
	if !status.Terminal() {
		receipt.WaitUntil = receipt.TrackingStartedAt.Add(publicationWaitLimit)
		receipt.ScheduleNext(receipt.TrackingStartedAt)
	}
	path, err := store.Register(saveCtx, receipt)
	if errors.Is(err, jobmonitor.ErrReceiptConflict) {
		path = store.Path(receipt)
	}
	if err != nil {
		return waitResult(receipt, path), c.persistenceError(receipt, path, err)
	}
	if status.Terminal() {
		return waitResult(receipt, path), nil
	}
	return c.monitorJob(ctx, store, receipt, path, connection)
}

func observationOutcome(receipt jobmonitor.Receipt) errs.Outcome {
	if receipt.Observation.Terminal() {
		return errs.OutcomeConfirmed
	}
	return errs.OutcomeUnknown
}

func (c *jobCommands) persistenceError(receipt jobmonitor.Receipt, path string, cause error) error {
	summary := "The job observation could not be saved."
	outcome := observationOutcome(receipt)
	advice := c.receiptRecoveryHint(receipt, path)
	if failure, ok := errors.AsType[*jobmonitor.PersistenceError](cause); ok && failure.Peer {
		summary = "The target job was saved, but a shared job observation could not be saved."
	} else if errors.Is(cause, jobmonitor.ErrTerminalConflict) {
		summary = "The observed terminal status conflicts with the saved terminal status."
		outcome = errs.OutcomeUnknown
		advice = "Inspect the exact job again with " + commandhint.Environment(receipt.Environment, "job", "inspect", "--id", receipt.Observation.ID)
	} else if owner, conflict := errors.AsType[*jobmonitor.ReceiptConflict](cause); conflict {
		summary = "The job already has a receipt under another environment or monitoring pool. Its saved target was preserved."
		receipt.ConfigPath = owner.ConfigPath
		advice = c.receiptRecoveryHint(receipt, path)
	} else if !ok && path != "" {
		summary = "The job receipt was saved, but the local monitoring pool could not be updated."
	}
	return &errs.Error{ID: "job.wait.persistence", Kind: errs.KindOperation, Operation: "job.wait", Resource: receipt.Observation.ID, Environment: receipt.Environment, Site: receipt.Site, TableauJobID: receipt.Observation.ID, TableauRequestID: receipt.Observation.RequestID, Summary: summary, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: advice, Phase: errs.PhasePersistence, Outcome: outcome}
}

func (c *jobCommands) observer(connection authenticatedTableau) func(context.Context, []jobmonitor.Receipt) []jobmonitor.CheckResult {
	return func(ctx context.Context, jobs []jobmonitor.Receipt) []jobmonitor.CheckResult {
		results := make([]jobmonitor.CheckResult, len(jobs))
		sessions := c.runtime.commandSessions()
		for i, receipt := range jobs {
			if err := ctx.Err(); err != nil {
				results[i].Err = err
				continue
			}
			session, err := sessions.Authenticate(ctx, authTarget(connection), tableauauth.NewClient(connection.transport))
			if err == nil {
				client := tableaujob.NewClient(connection.transport, session, connection.environment.URL)
				freshConnection := connection
				freshConnection.session = session
				if err = verifyReceiptTarget(freshConnection, receipt); err == nil {
					results[i].Status, err = client.Inspect(ctx, receipt.Observation.ID)
					if err == nil && receipt.Observation.Type != "" && results[i].Status.Type != receipt.Observation.Type {
						err = errors.New("job observation changed the accepted job type")
					}
				}
			}
			// Commands waiting for an unshared PAT may enter between observations.
			results[i].Err = errors.Join(err, sessions.Suspend(context.WithoutCancel(ctx)))
		}
		return results
	}
}

func (c *jobCommands) receiptTargetError(receipt jobmonitor.Receipt, path, environment, site, summary string, cause error) error {
	return &errs.Error{ID: "job.wait.target", Kind: errs.KindOperation, Operation: "job.wait", Resource: receipt.Observation.ID, Environment: environment, Site: site, TableauJobID: receipt.Observation.ID, Summary: summary, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: c.receiptRecoveryHint(receipt, path), Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
}

func (c *jobCommands) receiptRecoveryError(receipt jobmonitor.Receipt, path, summary string, cause error, phase errs.Phase, outcome errs.Outcome) *errs.Error {
	return &errs.Error{ID: "job.wait.recovery", Kind: errs.KindOperation, Operation: "job.wait", Resource: receipt.Observation.ID, Environment: receipt.Environment, Site: receipt.Site, TableauJobID: receipt.Observation.ID, Summary: summary, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: c.receiptRecoveryHint(receipt, path), Phase: phase, Outcome: outcome}
}

func (c *jobCommands) receiptRecoveryHint(receipt jobmonitor.Receipt, path string) string {
	args := make([]string, 0, 5)
	if receipt.ConfigPath != "" {
		args = append(args, "--config", receipt.ConfigPath)
	}
	if path == "" {
		args = append(args, "job", "wait", "--id", receipt.Observation.ID, "--environment", receipt.Environment)
		if receipt.Site != "" {
			args = append(args, "--site", receipt.Site)
		}
		return "Recover the exact job with " + commandhint.Command(args...)
	}
	args = append(args, "job", "wait", "--receipt", filepath.ToSlash(path))
	return "Recover the accepted job with its saved target: " + commandhint.Command(args...)
}

func verifyReceiptEnvironment(environment config.Environment, receipt jobmonitor.Receipt) error {
	server, serverErr := config.CanonicalMutationServer(environment.URL)
	saved, savedErr := config.CanonicalMutationServer(receipt.Server)
	if err := errors.Join(serverErr, savedErr); err != nil {
		return err
	}
	if server != saved || environment.SiteContentURL != receipt.Site {
		return errors.New("job receipt server or site differs from the configured target")
	}
	return nil
}

func verifyReceiptTarget(connection authenticatedTableau, receipt jobmonitor.Receipt) error {
	if err := verifyReceiptEnvironment(connection.environment, receipt); err != nil || connection.session.SiteLUID() != receipt.SiteID {
		return &errs.Error{ID: "job.wait.target", Kind: errs.KindOperation, Operation: "job.wait", Resource: receipt.Observation.ID, Environment: receipt.Environment, Site: receipt.Site, TableauJobID: receipt.Observation.ID, Summary: "The saved job receipt does not match the authenticated environment and site.", Cause: err, Retryable: errs.Bool(false), CorrectiveAction: "Use the original environment configuration and durable receipt; do not redirect recovery to another site.", Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
	}
	return nil
}

func (c *jobCommands) observationError(operation, environment, site, id, summary string, cause error) error {
	return &errs.Error{ID: operation + ".inspect", Kind: errs.KindOperation, Operation: operation, Resource: id, Environment: environment, Site: site, TableauJobID: id, TableauRequestID: errs.TableauRequestID(cause), Summary: summary, Cause: cause, Retryable: errs.Bool(false), CorrectiveAction: "Inspect or recover the exact job identity; do not infer success or failure from an unavailable observation.", Phase: errs.PhaseVerification, Outcome: errs.OutcomeUnknown}
}

func supportedCancellation(jobType string) bool {
	switch strings.ToLower(strings.TrimSpace(jobType)) {
	case "refreshextract", "refreshworkbook", "refreshflow", "runflow":
		return true
	default:
		return false
	}
}
