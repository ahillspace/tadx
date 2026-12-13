package jobmonitor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/value"
)

func receipt(id string, now time.Time) Receipt {
	return Receipt{Version: 1, Operation: "workbook.publish", Environment: "dev", Server: "https://example.test", SiteID: "site", CoordinationKey: "opaque-key", AcceptedAt: now, Observation: value.JobStatus{ID: id, Type: "PublishWorkbook", Status: "pending"}}
}

func TestPoolChecksActualRegisteredJobsTogether(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	store := Store{Directory: t.TempDir()}
	first, second := receipt("job-a", now), receipt("job-b", now)
	for _, r := range []Receipt{first, second} {
		path, err := store.Register(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal("acceptance not durable before monitoring", err)
		}
	}
	requests, rounds := 0, 0
	monitor := Monitor{Store: store, Now: func() time.Time { return now }, Observe: func(_ context.Context, jobs []Receipt) []CheckResult {
		rounds++
		result := make([]CheckResult, len(jobs))
		for i, job := range jobs {
			requests++
			result[i].Status = value.JobStatus{ID: job.Observation.ID, Type: "PublishWorkbook", Status: "succeeded", CheckedAt: now}
		}
		return result
	}}
	for _, job := range []Receipt{first, second} {
		got, err := monitor.Wait(t.Context(), job)
		if err != nil || got.Observation.Status != "succeeded" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
	if rounds != 1 || requests != 2 {
		t.Fatalf("rounds=%d requests=%d", rounds, requests)
	}
}

func TestWaitSkipsOnlyMissingPeersAndRegistrationPrunesThem(t *testing.T) {
	now := time.Now().UTC()
	store := Store{Directory: t.TempDir()}
	target, peer := receipt("target", now), receipt("peer", now)
	for _, job := range []Receipt{target, peer} {
		if _, err := store.Register(t.Context(), job); err != nil {
			t.Fatal(err)
		}
	}
	monitor := Monitor{Store: store, Observe: func(context.Context, []Receipt) []CheckResult {
		t.Fatal("observed jobs despite invalid or missing required receipt")
		return nil
	}}
	if err := os.WriteFile(store.Path(peer), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.Wait(t.Context(), target); err == nil {
		t.Fatal("accepted malformed peer")
	}
	if err := os.Remove(store.Path(peer)); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.Wait(t.Context(), peer); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing target error = %v", err)
	}
	monitor.Observe = func(_ context.Context, jobs []Receipt) []CheckResult {
		if len(jobs) != 1 || jobs[0].Observation.ID != target.Observation.ID {
			t.Fatalf("unexpected jobs: %+v", jobs)
		}
		return []CheckResult{{Status: value.JobStatus{ID: target.Observation.ID, Status: "succeeded"}}}
	}
	if got, err := monitor.Wait(t.Context(), target); err != nil || got.Observation.Status != "succeeded" {
		t.Errorf("wait with missing peer: got=%+v err=%v", got, err)
	}
	path, err := store.Register(t.Context(), receipt("new", now))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := readIndex(store.indexPath(target.CoordinationKey))
	if err != nil || len(paths) != 1 || paths[0] != filepath.Base(path) {
		t.Fatalf("active jobs=%v err=%v", paths, err)
	}
}

func TestWaitPoolsRegisteredJobsAndContinuesBeyondTenMinutes(t *testing.T) {
	start := time.Unix(1_800_000_000, 0).UTC()
	now := start
	store := Store{Directory: t.TempDir()}
	single, other := receipt("single", start), receipt("other", start)
	for _, r := range []Receipt{single, other} {
		if _, err := store.Register(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	rounds := 0
	monitor := Monitor{Store: store, Now: func() time.Time { return now }, Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }, Observe: func(_ context.Context, jobs []Receipt) []CheckResult {
		rounds++
		if len(jobs) != 2 {
			t.Fatalf("round %d observed %d jobs, want both registered jobs pooled", rounds, len(jobs))
		}
		out := make([]CheckResult, len(jobs))
		for i, job := range jobs {
			status := "running"
			if now.Sub(start) >= 11*time.Minute {
				status = "succeeded"
			}
			out[i].Status = value.JobStatus{ID: job.Observation.ID, Type: "PublishWorkbook", Status: status, CheckedAt: now}
		}
		return out
	}}
	got, err := monitor.Wait(t.Context(), single)
	if err != nil || got.Observation.Status != "succeeded" || rounds == 0 || now.Sub(start) < 11*time.Minute {
		t.Fatalf("rounds=%d duration=%s got=%+v err=%v", rounds, now.Sub(start), got, err)
	}
}

func TestReadFailuresAndInterruptionNeverChangeRemoteJobToFailed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	store := Store{Directory: t.TempDir()}
	r := receipt("pending", now)
	if _, err := store.Register(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	monitor := Monitor{Store: store, Now: func() time.Time { return now }, Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }, Observe: func(_ context.Context, jobs []Receipt) []CheckResult {
		return []CheckResult{{Err: errors.New("status unavailable")}}
	}}
	got, err := monitor.Wait(t.Context(), r)
	if err == nil || got.ReadFailures != 3 || got.Observation.Status != "pending" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = monitor.Wait(ctx, r)
	if err == nil || got.Observation.Status != "pending" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestObservationSurvivesSaveFailureAtDeadline(t *testing.T) {
	for _, blocked := range []string{"target", "peer"} {
		t.Run(blocked, func(t *testing.T) {
			store := Store{Directory: t.TempDir()}
			now := time.Now().UTC()
			target, peer := receipt("target", now), receipt("peer", now)
			for _, job := range []Receipt{target, peer} {
				if _, err := store.Register(t.Context(), job); err != nil {
					t.Fatal(err)
				}
			}
			reads := 0
			monitor := Monitor{Store: store, Now: func() time.Time { return now }, Deadline: now.Add(time.Minute), Observe: func(_ context.Context, jobs []Receipt) []CheckResult {
				reads++
				now = now.Add(time.Minute)
				results := make([]CheckResult, len(jobs))
				for i, job := range jobs {
					if job.Observation.ID == blocked {
						path := store.Path(job) + ".lock"
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					}
					results[i].Status = value.JobStatus{ID: job.Observation.ID, Status: "succeeded", RequestID: "req-" + job.Observation.ID}
				}
				return results
			}}
			got, err := monitor.Wait(t.Context(), target)
			if err == nil || errors.Is(err, ErrWaitLimit) || reads != 1 || got.Observation.Status != "succeeded" || got.Observation.RequestID != "req-target" {
				t.Fatalf("reads=%d got=%+v err=%v", reads, got, err)
			}
			saved, err := store.Read(target)
			if err != nil || saved.Observation.Terminal() != (blocked == "peer") {
				t.Fatalf("saved=%+v err=%v", saved, err)
			}
		})
	}
}

func TestFreshObservationSurvivesIndexFailureAndWaitsUntilDue(t *testing.T) {
	store := Store{Directory: t.TempDir()}
	now := time.Now().UTC()
	target := receipt("fresh", now)
	target.AcceptedAt = time.Time{}
	target.TrackingStartedAt = now
	target.Observation.CheckedAt = now
	target.Observation.Status = "running"
	target.ScheduleNext(now)
	index := store.indexPath(target.CoordinationKey)
	if err := os.Mkdir(index, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := store.Register(t.Context(), target)
	if err == nil || path == "" {
		t.Fatalf("registration path=%q err=%v", path, err)
	}
	saved, err := store.ReadPath(path)
	if err != nil || saved.Observation != target.Observation || saved.NextCheck.Sub(now) != 2*time.Second {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Register(t.Context(), saved); err != nil {
		t.Fatal(err)
	}
	monitor := Monitor{Store: store, Now: func() time.Time { return now }, Sleep: func(_ context.Context, delay time.Duration) error {
		now = now.Add(delay)
		return nil
	}, Observe: func(_ context.Context, jobs []Receipt) []CheckResult {
		if !now.Equal(saved.NextCheck) {
			t.Fatalf("read at %v, due %v", now, saved.NextCheck)
		}
		return []CheckResult{{Status: value.JobStatus{ID: "fresh", Status: "succeeded"}}}
	}}
	got, err := monitor.Wait(t.Context(), saved)
	if err != nil || got.Observation.Status != "succeeded" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestConflictingTerminalObservationDoesNotReplaceSavedOutcome(t *testing.T) {
	store := Store{Directory: t.TempDir()}
	target := receipt("conflict", time.Now().UTC())
	if _, err := store.Register(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	monitor := Monitor{Store: store, Observe: func(_ context.Context, _ []Receipt) []CheckResult {
		other := target
		other.Observation.Status = "failed"
		if _, err := store.Save(t.Context(), other); err != nil {
			t.Fatal(err)
		}
		return []CheckResult{{Status: value.JobStatus{ID: "conflict", Status: "succeeded"}}}
	}}
	got, err := monitor.Wait(t.Context(), target)
	if !errors.Is(err, ErrTerminalConflict) || got.Observation.Status != "succeeded" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	saved, err := store.Read(target)
	if err != nil || saved.Observation.Status != "failed" {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
}
