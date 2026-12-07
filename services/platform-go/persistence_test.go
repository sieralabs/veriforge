package main

import (
	"path/filepath"
	"testing"
	"time"
)

func newTestPersistent(t *testing.T, now *time.Time, maxJobs int, retention time.Duration) *Orchestrator {
	t.Helper()
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, filepath.Join(t.TempDir(), "state", "lifecycle.json"), PersistenceOptions{
		MaxJobs: maxJobs, Retention: retention, Now: func() time.Time { return *now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestPersistentLifecycleRecoversRunningAsQueuedAndPreservesIdempotency(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), "request-1"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if token == 0 {
		t.Fatal("claim token was not generated")
	}

	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := recovered.Submit(testJob(), "request-1")
	if err != nil || !duplicate || result.Status != StateQueued {
		t.Fatalf("replay = %#v duplicate=%v err=%v", result, duplicate, err)
	}
	if result, ok := recovered.Get("job-1"); !ok || result.Status != StateQueued {
		t.Fatalf("recovered result = %#v, ok=%v", result, ok)
	}
	if err := recovered.Complete("job-1", token); err == nil {
		t.Fatal("stale pre-restart token was accepted")
	}
	_, newToken, err := recovered.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if newToken == token {
		t.Fatal("recovery did not advance generation")
	}
	if err := recovered.Complete("job-1", newToken); err != nil {
		t.Fatal(err)
	}
}

func TestPersistentQueueBoundAndRetryGeneration(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 1, 0)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	if _, _, err := o.Submit(second, ""); err == nil {
		t.Fatal("expected bounded queue rejection")
	}
	_, token, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Fail("job-1", token); err != nil {
		t.Fatal(err)
	}
	if err := o.Retry("job-1"); err != nil {
		t.Fatal(err)
	}
	_, retryToken, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if retryToken == token {
		t.Fatal("retry reused generation token")
	}
	if err := o.Complete("job-1", token); err == nil {
		t.Fatal("old token completed retried job")
	}
}

func TestPersistentRetentionIsDeterministicAndRemovesIdempotency(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	if _, _, err := o.Submit(testJob(), "retained-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete("job-1", token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	other := testJob()
	other.JobID = "job-2"
	if _, _, err := o.Submit(other, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Get("job-1"); ok {
		t.Fatal("expired terminal job was retained")
	}
	if _, duplicate, err := o.Submit(testJob(), "retained-key"); err != nil || duplicate {
		t.Fatalf("expired idempotency key was retained: duplicate=%v err=%v", duplicate, err)
	}
}
