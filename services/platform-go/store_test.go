package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestDurableStoreRecoversQueueAndIdempotency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "jobs.json")
	o, err := NewDurableOrchestrator(RetryPolicy{MaxAttempts: 3}, path)
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	if _, duplicate, err := o.Submit(job, "idem-1"); err != nil || duplicate {
		t.Fatalf("submit: %v %v", err, duplicate)
	}
	if _, ok, err := o.ClaimNext(); err != nil || !ok {
		t.Fatalf("claim: %v %v", err, ok)
	}

	restarted, err := NewDurableOrchestrator(RetryPolicy{MaxAttempts: 3}, path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := restarted.Get(job.JobID)
	if !ok || got.Status != StateQueued {
		t.Fatalf("recovered status = %#v, %v; want queued", got, ok)
	}
	if _, duplicate, err := restarted.Submit(job, "idem-1"); err != nil || !duplicate {
		t.Fatalf("idempotent replay: %v %v", err, duplicate)
	}
	other := job
	other.Mode = "qa"
	if _, _, err := restarted.Submit(other, "idem-1"); err == nil {
		t.Fatal("expected idempotency conflict after restart")
	}
}

func TestDurableStoreCancellationRetentionAndBackupRestore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")
	o, err := NewDurableOrchestrator(RetryPolicy{}, path)
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Cancel(job.JobID); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.json")
	store, _ := newJobStore(path)
	if err := store.backup(backup); err != nil {
		t.Fatal(err)
	}
	restoredPath := filepath.Join(dir, "restored.json")
	restored, _ := newJobStore(restoredPath)
	if err := restored.restore(backup); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewDurableOrchestrator(RetryPolicy{}, restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Get(job.JobID); !ok || got.Status != StateCancelled {
		t.Fatalf("restored = %#v, %v", got, ok)
	}
	removed, err := reopened.Retain(time.Now().UTC().Add(time.Hour), time.Minute)
	if err != nil || removed != 1 {
		t.Fatalf("retention = %d, %v; want 1", removed, err)
	}
	if _, ok := reopened.Get(job.JobID); ok {
		t.Fatal("expired terminal job was retained")
	}
}

func TestClaimAdvancesGenerationOnEveryAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	o, err := NewDurableOrchestrator(RetryPolicy{MaxAttempts: 2}, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := o.ClaimNext(); err != nil || !ok {
		t.Fatalf("claim: %v %v", err, ok)
	}
	if got, _ := o.Attempts("job-1"); got != 1 {
		t.Fatalf("attempts = %d", got)
	}
	if err := o.Transition("job-1", StateFailed); err != nil {
		t.Fatal(err)
	}
	if err := o.Retry("job-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := o.ClaimNext(); err != nil || !ok {
		t.Fatalf("second claim: %v %v", err, ok)
	}
	if got, _ := o.Attempts("job-1"); got != 2 {
		t.Fatalf("attempts = %d; want 2", got)
	}
}
