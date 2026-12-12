package jobmonitor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ahillspace/tadx/internal/lock"
	"github.com/ahillspace/tadx/internal/value"
)

const (
	foregroundLimit = 20 * time.Minute
	maxReadFailures = 3
)

// ErrWaitLimit stops observation without cancelling or failing accepted work.
var ErrWaitLimit = errors.New("foreground waiting ended after twenty minutes; check the saved job status")

// PersistenceError distinguishes local write failures from unavailable observations.
type PersistenceError struct {
	Peer bool
	Err  error
}

func (e *PersistenceError) Error() string {
	if e.Peer {
		return "save shared job state: " + e.Err.Error()
	}
	return "save observed job state: " + e.Err.Error()
}

func (e *PersistenceError) Unwrap() error { return e.Err }

type CheckResult struct {
	Status value.JobStatus
	Err    error
}

// Monitor serializes observation rounds across processes sharing one credential
// and site. Observe must use exact job identities and must never submit writes.
type Monitor struct {
	Store   Store
	Observe func(context.Context, []Receipt) []CheckResult
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
	// Deadline is shared by every item in one foreground invocation.
	Deadline      time.Time
	StopRequested func() bool
}

func (m Monitor) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now().UTC()
}
func (m Monitor) sleep(ctx context.Context, d time.Duration) error {
	if m.Sleep != nil {
		return m.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Wait bounds observation, not remote work. A limit or unavailable observation
// preserves the accepted identity and does not cancel or resubmit anything.
func (m Monitor) Wait(ctx context.Context, accepted Receipt) (Receipt, error) {
	latest := accepted
	deadline := m.Deadline
	if deadline.IsZero() {
		deadline = m.now().Add(foregroundLimit)
	}
	for {
		stored, err := m.Store.Read(accepted)
		if err != nil {
			return latest, fmt.Errorf("read accepted job receipt: %w", err)
		}
		latest = stored
		if latest.Observation.Terminal() {
			return latest, nil
		}
		if !m.now().Before(deadline) || (m.StopRequested != nil && m.StopRequested()) {
			latest.ManualOnly = true
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, saveErr := m.Store.save(saveCtx, &latest)
			cancel()
			if saveErr != nil {
				return latest, &PersistenceError{Err: saveErr}
			}
			return latest, ErrWaitLimit
		}
		if err := ctx.Err(); err != nil {
			return latest, err
		}
		if latest.ReadFailures >= maxReadFailures {
			return latest, errors.New("job status remains unavailable; remote outcome is unknown")
		}
		if delay := min(latest.NextCheck.Sub(m.now()), deadline.Sub(m.now())); delay > 0 {
			if err := m.sleep(ctx, delay); err != nil {
				return latest, err
			}
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, deadline.Sub(m.now()))
		err = m.round(readCtx, &latest)
		cancel()
		if err != nil {
			if _, persisting := errors.AsType[*PersistenceError](err); !persisting && !m.now().Before(deadline) {
				continue
			}
			return latest, err
		}
	}
}

func (m Monitor) round(ctx context.Context, target *Receipt) error {
	if m.Observe == nil {
		return errors.New("job observer is unavailable")
	}
	guard, err := lock.AcquireContext(ctx, m.Store.indexPath(target.CoordinationKey)+".round.lock")
	if err != nil {
		return err
	}
	defer guard.Release()
	now := m.now()
	current, err := m.Store.Read(*target)
	if err != nil {
		return err
	}
	*target = current
	if current.Observation.Terminal() || current.NextCheck.After(now) {
		return nil
	}
	jobs := []Receipt{current}
	paths, err := readIndex(m.Store.indexPath(current.CoordinationKey))
	if err != nil {
		return err
	}
	currentName := filepath.Base(m.Store.Path(current))
	for _, p := range paths {
		if p == currentName {
			continue
		}
		other, err := readReceipt(filepath.Join(m.Store.Directory, p))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read shared job receipt: %w", err)
		}
		if other.CoordinationKey != current.CoordinationKey {
			return errors.New("shared job receipt has mismatched coordination identity")
		}
		if !other.ManualOnly && (other.WaitUntil.IsZero() || other.WaitUntil.After(now)) && !other.Observation.Terminal() && other.ReadFailures < maxReadFailures && !other.NextCheck.After(now) {
			jobs = append(jobs, other)
		}
	}
	results := m.Observe(ctx, jobs)
	if len(results) != len(jobs) {
		return errors.New("job observer returned incomplete results; remote outcomes are unchanged")
	}
	// Preserve observations already returned even when cancellation arrives at
	// the response boundary. This deadline covers local persistence only.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for i, job := range jobs {
		result := results[i]
		if result.Err == nil && (result.Status.ID != job.Observation.ID || !validStatus(result.Status.Status)) {
			result.Err = errors.New("job observation is missing its exact identity or state")
		}
		if result.Err != nil {
			// A canceled observation spends none of the job's read budget.
			if errors.Is(result.Err, ctx.Err()) {
				continue
			}
			job.ReadFailures++
			job.LastReadError = "job status could not be read"
		} else {
			if result.Status.CheckedAt.IsZero() {
				result.Status.CheckedAt = now
			}
			job.Observation = result.Status
			job.ReadFailures = 0
			job.LastReadError = ""
		}
		job.ScheduleNext(m.now())
		_, err := m.Store.save(saveCtx, &job)
		if i == 0 {
			*target = job
		}
		if err != nil {
			return &PersistenceError{Peer: i != 0, Err: err}
		}
	}
	return nil
}

// ScheduleNext applies the same cadence after the first and later observations.
func (r *Receipt) ScheduleNext(now time.Time) {
	started := r.AcceptedAt
	if started.IsZero() {
		started = r.TrackingStartedAt
	}
	r.NextCheck = now.Add(pollInterval(now.Sub(started)))
}

func pollInterval(age time.Duration) time.Duration {
	if age < 30*time.Second {
		return 2 * time.Second
	}
	if age < 10*time.Minute {
		return 5 * time.Second
	}
	return 15 * time.Second
}

func validStatus(status string) bool {
	switch status {
	case "pending", "running", "succeeded", "failed", "cancelled":
		return true
	default:
		return false
	}
}
