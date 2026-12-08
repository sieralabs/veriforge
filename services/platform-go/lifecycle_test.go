package main

import (
	"reflect"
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

func TestBoundedInMemoryQueuePrunesTerminalRecordsAndReplaysBeforeAdmission(t *testing.T) {
	o := NewBoundedOrchestrator(RetryPolicy{}, 1, time.Hour)
	if _, _, err := o.SubmitOwned(testJob(), "bounded-key", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if result, duplicate, err := o.SubmitOwned(testJob(), "bounded-key", "tenant-a"); err != nil || !duplicate || result.JobID != "job-1" {
		t.Fatalf("duplicate at capacity = %#v, %v, %v", result, duplicate, err)
	}
	second := testJob()
	second.JobID = "job-2"
	if _, _, err := o.SubmitOwned(second, "second-key", "tenant-a"); err == nil {
		t.Fatal("bounded in-memory queue accepted over capacity")
	}
	if err := o.Cancel("job-1"); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.jobs["job-1"].updatedAt = time.Now().Add(-2 * time.Hour).UTC()
	o.mu.Unlock()
	if _, _, err := o.SubmitOwned(second, "second-key", "tenant-a"); err != nil {
		t.Fatalf("expired terminal record was not pruned before admission: %v", err)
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
		if !reflect.DeepEqual(got.result, ReviewResult{JobID: "job-1", Status: StateQueued, Findings: []ReviewFinding{}}) {
			t.Fatalf("unexpected concurrent result: %#v", got.result)
		}
	}
	if originals != 1 || duplicates != 31 {
		t.Fatalf("outcomes = %d original, %d duplicates; want 1 original and 31 duplicates", originals, duplicates)
	}
	if got, ok := o.Get("job-1"); !ok || got.Status != StateQueued {
		t.Fatalf("missing canonical job: %#v %v", got, ok)
	}
}
