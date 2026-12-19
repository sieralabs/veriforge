package main

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func testJob() ReviewJob {
	return ReviewJob{JobID: "job-1", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
}

func TestLifecycleTransitions(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	for _, state := range []JobState{StateRunning, StateFailed, StateQueued, StateRunning, StateCompleted} {
		if err := o.Transition("job-1", state); err != nil {
			t.Fatalf("transition to %s: %v", state, err)
		}
	}
	if got, _ := o.Get("job-1"); got.Status != StateCompleted {
		t.Fatalf("status = %s", got.Status)
	}
	if err := o.Transition("job-1", StateRunning); err == nil {
		t.Fatal("completed job should not transition")
	}
}

func TestIdempotencyReturnsOriginalAndRejectsConflictingPayload(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{})
	first, duplicate, err := o.Submit(testJob(), "key-1")
	if err != nil || duplicate || first.Status != StateQueued {
		t.Fatalf("first submit: %#v %v %v", first, duplicate, err)
	}
	second, duplicate, err := o.Submit(testJob(), "key-1")
	if err != nil || !duplicate || second.JobID != first.JobID || second.Status != first.Status || len(second.Findings) != len(first.Findings) {
		t.Fatalf("duplicate submit: %#v %v %v", second, duplicate, err)
	}
	other := testJob()
	other.Mode = "qa"
	if _, _, err := o.Submit(other, "key-1"); err == nil {
		t.Fatal("expected idempotency conflict")
	}
}

func TestRetryPolicyIsBounded(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateFailed); err != nil {
		t.Fatal(err)
	}
	if err := o.Retry("job-1"); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateFailed); err != nil {
		t.Fatal(err)
	}
	if err := o.Retry("job-1"); err == nil {
		t.Fatal("retry exceeded max attempts")
	}
	if err := o.Transition("job-1", StateQueued); err == nil {
		t.Fatal("transition retry exceeded max attempts")
	}
}

func TestCancellation(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Cancel("job-1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.Get("job-1"); got.Status != StateCancelled {
		t.Fatalf("status = %s", got.Status)
	}
	if err := o.Cancel("job-1"); err == nil {
		t.Fatal("cancel should be terminal")
	}
}

func TestConcurrentIdempotentSubmitIsSafe(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{})
	var wg sync.WaitGroup
	type outcome struct {
		result    ReviewResult
		duplicate bool
		err       error
	}
	outcomes := make(chan outcome, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, duplicate, err := o.Submit(testJob(), "same-key")
			outcomes <- outcome{result: result, duplicate: duplicate, err: err}
		}()
	}
	wg.Wait()
	close(outcomes)
	originals, duplicates := 0, 0
	for got := range outcomes {
		if got.err != nil {
			t.Fatalf("concurrent submit failed: %v", got.err)
		}
		if got.duplicate {
			duplicates++
		} else {
			originals++
		}
		if got.result.JobID != "job-1" || got.result.Status != StateQueued || len(got.result.Findings) != 0 {
			t.Fatalf("unexpected concurrent result: %#v", got.result)
		}
		if got.result.Truncation == nil || got.result.Truncation.Partial {
			t.Fatalf("concurrent result must carry complete truncation metadata: %#v", got.result.Truncation)
		}
	}
	if originals != 1 || duplicates != 31 {
		t.Fatalf("outcomes = %d original, %d duplicates; want 1 original and 31 duplicates", originals, duplicates)
	}
	if got, ok := o.Get("job-1"); !ok || got.Status != StateQueued {
		t.Fatalf("missing canonical job: %#v %v", got, ok)
	}
}

func TestMemoryLifecycleExpiryRemovesOwnershipAndIdempotency(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	o := NewBoundedOrchestrator(RetryPolicy{}, 4, time.Minute)
	o.clock = func() time.Time { return now }
	job := testJob()
	if _, _, err := o.SubmitOwned(job, "tenant-key", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	// Drive the job to a terminal (completed) state: age-based retention
	// expiry applies to terminal records only, so queued/running work is
	// retained instead of vanishing before it can run.
	_, token, err := o.ClaimOwned(job.JobID, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.CompleteOwned(job.JobID, "tenant-a", token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, ok := o.Get(scopedJobID(job.JobID, "tenant-a")); ok {
		t.Fatal("expired memory lifecycle record remained readable")
	}
	o.mu.RLock()
	_, ownerExists := o.owners[scopedJobID(job.JobID, "tenant-a")]
	_, keyExists := o.idempotency[scopedIdempotencyKey("tenant-key", "tenant-a")]
	o.mu.RUnlock()
	if ownerExists || keyExists {
		t.Fatalf("expiry retained owner=%v or idempotency=%v", ownerExists, keyExists)
	}
	replacement := testJob()
	replacement.Mode = "qa"
	if _, duplicate, err := o.SubmitOwned(replacement, "tenant-key", "tenant-a"); err != nil || duplicate {
		t.Fatalf("expired idempotency key was not reusable: duplicate=%v err=%v", duplicate, err)
	}
}

func TestMemoryLifecycleCapacityEvictsOnlyTerminalRecords(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	o := NewBoundedOrchestrator(RetryPolicy{}, 2, 0)
	o.clock = func() time.Time { return now }
	first := testJob()
	if _, _, err := o.Submit(first, ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(first.JobID, StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(first.JobID, StateCompleted); err != nil {
		t.Fatal(err)
	}
	active := testJob()
	active.JobID = "job-active"
	now = now.Add(time.Minute)
	if _, _, err := o.Submit(active, ""); err != nil {
		t.Fatal(err)
	}
	replacement := testJob()
	replacement.JobID = "job-replacement"
	if _, _, err := o.Submit(replacement, ""); err != nil {
		t.Fatalf("terminal record was not evicted for admission: %v", err)
	}
	if _, ok := o.Get(first.JobID); ok {
		t.Fatal("oldest terminal record remained after capacity eviction")
	}
	if _, ok := o.Get(active.JobID); !ok {
		t.Fatal("capacity eviction removed an active record")
	}
}

func TestMemoryLifecycleCapacityProtectsRetryableFailure(t *testing.T) {
	o := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 2}, 1, 0)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition("job-1", StateFailed); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	if _, _, err := o.Submit(second, ""); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("retryable failure was evicted or admission misreported capacity: %v", err)
	}
	if err := o.Retry("job-1"); err != nil {
		t.Fatalf("retryable failure was not retained: %v", err)
	}
}

func TestMemoryLifecycleCapacityRejectsWhenOnlyActiveRecordsRemain(t *testing.T) {
	o := NewBoundedOrchestrator(RetryPolicy{}, 1, 0)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	if _, _, err := o.Submit(second, ""); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("capacity error = %v", err)
	}
}
