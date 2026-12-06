package main

import (
	"sync"
	"testing"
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
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _, _ = o.Submit(testJob(), "same-key") }()
	}
	wg.Wait()
	if got, ok := o.Get("job-1"); !ok || got.Status != StateQueued {
		t.Fatalf("missing canonical job: %#v %v", got, ok)
	}
}
