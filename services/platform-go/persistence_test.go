package main

import (
	"os"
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

func TestPersistentRetentionRemovesOwner(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	if _, _, err := o.SubmitOwned(testJob(), "owned-key", "tenant-a"); err != nil {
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
	if _, ok := o.owner("job-1"); ok {
		t.Fatal("expired job owner was retained")
	}
}

func TestPrunedJobIDReuseCannotAcceptStaleCompletionToken(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	_, oldToken, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete("job-1", oldToken); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	_, newToken, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete("job-1", oldToken); err == nil {
		t.Fatal("stale token from pruned job was accepted")
	}
	if err := o.Complete("job-1", newToken); err != nil {
		t.Fatal(err)
	}
}

func TestClaimPersistenceFailureRestoresQueuedLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	path := filepath.Join(stateDir, "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 2, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateDir, []byte("blocking file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Claim("job-1"); err == nil {
		t.Fatal("claim unexpectedly persisted through a broken state path")
	}
	result, ok := o.Get("job-1")
	if !ok || result.Status != StateQueued {
		t.Fatalf("failed claim left state %#v, ok=%v", result, ok)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 0 {
		t.Fatalf("failed claim left attempts = %d", attempts)
	}
	if err := os.Remove(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Claim("job-1"); err != nil {
		t.Fatalf("restored queued job could not be claimed: %v", err)
	}
}

func TestFinishAndRetryPersistenceFailuresRestoreLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	path := filepath.Join(stateDir, "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 2, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	breakStore := func() {
		t.Helper()
		if err := os.RemoveAll(stateDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stateDir, []byte("blocking file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restoreStore := func() {
		t.Helper()
		if err := os.Remove(stateDir); err != nil {
			t.Fatal(err)
		}
	}

	breakStore()
	if err := o.Complete("job-1", token); err == nil {
		t.Fatal("completion unexpectedly persisted through a broken state path")
	}
	if result, _ := o.Get("job-1"); result.Status != StateRunning {
		t.Fatalf("failed completion left state = %s", result.Status)
	}
	restoreStore()
	if err := o.Fail("job-1", token); err != nil {
		t.Fatal(err)
	}

	breakStore()
	if err := o.Retry("job-1"); err == nil {
		t.Fatal("retry unexpectedly persisted through a broken state path")
	}
	if result, _ := o.Get("job-1"); result.Status != StateFailed {
		t.Fatalf("failed retry left state = %s", result.Status)
	}
	restoreStore()
	if err := o.Retry("job-1"); err != nil {
		t.Fatalf("restored failed job could not retry: %v", err)
	}
}

func TestLoweredQueueLimitStillAllowsWorkersToDrain(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 2, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	if _, _, err := o.Submit(second, ""); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 1, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recovered.Claim("job-1"); err != nil {
		t.Fatalf("existing backlog could not drain under lowered limit: %v", err)
	}
}

func TestReservedSubmissionPrunesBeforeAdmission(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 1, time.Hour)
	if _, _, err := o.SubmitOwned(testJob(), "old-key", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if err := o.Cancel("job-1"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	replacement := testJob()
	replacement.JobID = "job-2"
	if _, _, err := o.SubmitOwnedWithReservation(replacement, "new-key", "tenant-a", func() bool { return true }, nil); err != nil {
		t.Fatalf("reserved submission did not prune before admission: %v", err)
	}
}

func TestPersistenceFailureReleasesReservation(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.WriteFile(stateDir, []byte("blocking file"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := NewOrchestrator(RetryPolicy{})
	o.store = &fileLifecycleStore{path: filepath.Join(stateDir, "lifecycle.json"), options: PersistenceOptions{MaxJobs: 2}}
	reservations, releases := 0, 0
	_, _, err := o.SubmitOwnedWithReservation(testJob(), "reserved-key", "tenant-a", func() bool {
		reservations++
		return true
	}, func() { releases++ })
	if err == nil {
		t.Fatal("submission unexpectedly persisted through a broken state path")
	}
	if reservations != 1 || releases != 1 {
		t.Fatalf("reservations/releases = %d/%d, want 1/1", reservations, releases)
	}
	if _, ok := o.Get("job-1"); ok {
		t.Fatal("failed submission left a job behind")
	}
}
