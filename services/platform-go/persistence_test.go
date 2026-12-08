package main

import (
	"errors"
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

func TestPersistentRetryReplayRequiresDirectoryDurabilityConfirmation(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 2, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	if _, _, err := o.Submit(job, "retry-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(job.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Fail(job.JobID, token); err != nil {
		t.Fatal(err)
	}
	o.store.syncDirectory = func(string) error { return errors.New("directory sync uncertain") }
	if err := o.Retry(job.JobID); err == nil {
		t.Fatal("uncertain retry unexpectedly succeeded")
	}
	if result, duplicate, err := o.Submit(job, "retry-key"); err == nil || duplicate || result.JobID != "" {
		t.Fatalf("uncertain retry replay was acknowledged: result=%#v duplicate=%v err=%v", result, duplicate, err)
	}
	o.store.syncDirectory = syncDirectory
	if result, duplicate, err := o.Submit(job, "retry-key"); err != nil || !duplicate || result.Status != StateQueued {
		t.Fatalf("confirmed retry replay = %#v duplicate=%v err=%v", result, duplicate, err)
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

func TestPersistentMutationRollsBackWhenSnapshotPersistenceFails(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, 0)
	if _, _, err := o.Submit(testJob(), "rollback-key"); err != nil {
		t.Fatal(err)
	}
	// A directory cannot be atomically replaced as the snapshot file.
	o.store.path = t.TempDir()
	if err := o.Cancel("job-1"); err == nil {
		t.Fatal("expected persistence failure")
	}
	if result, ok := o.Get("job-1"); !ok || result.Status != StateQueued {
		t.Fatalf("mutation was not rolled back: %#v ok=%v", result, ok)
	}
	if _, duplicate, err := o.Submit(testJob(), "rollback-key"); err != nil || !duplicate {
		t.Fatalf("idempotency state changed after rollback: duplicate=%v err=%v", duplicate, err)
	}
}

func TestPersistentSubmitPreservesAdmissionAfterUncertainSnapshotReplacement(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, 0)
	if _, _, err := o.Submit(testJob(), "initial-key"); err != nil {
		t.Fatal(err)
	}
	o.store.syncDirectory = func(string) error { return errors.New("directory sync uncertain") }

	job := testJob()
	job.JobID = "uncertain-job"
	result, duplicate, err := o.Submit(job, "uncertain-key")
	if err == nil || duplicate || result.JobID != "" {
		t.Fatalf("uncertain submit = %#v duplicate=%v err=%v", result, duplicate, err)
	}
	if result, ok := o.Get("uncertain-job"); !ok || result.Status != StateQueued {
		t.Fatalf("admission was rolled back after uncertain replacement: %#v ok=%v", result, ok)
	}
	if _, duplicate, err := o.Submit(job, "uncertain-key"); err == nil || duplicate {
		t.Fatalf("uncertain replay was reported definitive: duplicate=%v err=%v", duplicate, err)
	}
	o.store.syncDirectory = syncDirectory
	if _, duplicate, err := o.Submit(job, "uncertain-key"); err != nil || !duplicate {
		t.Fatalf("confirmed admission replay = duplicate %v err %v", duplicate, err)
	}

	recovered, err := NewPersistentOrchestrator(RetryPolicy{}, o.store.path, PersistenceOptions{MaxJobs: 2, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := recovered.Get("uncertain-job"); !ok || result.Status != StateQueued {
		t.Fatalf("durable uncertain admission missing after restart: %#v ok=%v", result, ok)
	}
}

func TestPersistentSubmitRollsBackOnPreReplacementDirectorySyncFailure(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 1, 0)
	o.store.syncDirectory = func(string) error { return errors.New("parent directory sync failed") }
	if _, duplicate, err := o.Submit(testJob(), "pre-replacement-key"); err == nil || duplicate {
		t.Fatalf("pre-replacement failure = duplicate %v err %v", duplicate, err)
	}
	if _, ok := o.Get("job-1"); ok {
		t.Fatal("pre-replacement failure retained in-memory admission")
	}
}

func TestPersistentClaimRecoversAfterUncertainSnapshotReplacement(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 1, 0)
	if _, _, err := o.Submit(testJob(), "claim-key"); err != nil {
		t.Fatal(err)
	}
	o.store.syncDirectory = func(string) error { return errors.New("directory sync uncertain") }
	if _, _, err := o.Claim("job-1"); err == nil {
		t.Fatal("uncertain claim unexpectedly succeeded")
	}
	if result, ok := o.Get("job-1"); !ok || result.Status != StateRunning {
		t.Fatalf("uncertain claim was rolled back: %#v ok=%v", result, ok)
	}

	recovered, err := NewPersistentOrchestrator(RetryPolicy{}, o.store.path, PersistenceOptions{MaxJobs: 1, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := recovered.Get("job-1"); !ok || result.Status != StateQueued {
		t.Fatalf("recovered claim was not requeued: %#v ok=%v", result, ok)
	}
	if _, token, err := recovered.Claim("job-1"); err != nil || token == 0 {
		t.Fatalf("recovered claim failed: token=%d err=%v", token, err)
	}
}

func TestPersistentRecoveryClaimIgnoresAdmissionLimit(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{}, path, PersistenceOptions{MaxJobs: 1, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Claim("job-1"); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{}, path, PersistenceOptions{MaxJobs: 1, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recovered.Claim("job-1"); err != nil {
		t.Fatalf("recovered queued job was unclaimable: %v", err)
	}
}

func TestPersistentGenerationFloorSurvivesPruneAndRecreate(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	if _, _, err := o.Submit(testJob(), ""); err != nil {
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
	replacement := testJob()
	if _, _, err := o.Submit(replacement, ""); err != nil {
		t.Fatal(err)
	}
	_, replacementToken, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if replacementToken <= token {
		t.Fatalf("generation regressed across prune/recreate: old=%d new=%d", token, replacementToken)
	}
	if err := o.Complete("job-1", token); err == nil {
		t.Fatal("stale token completed recreated job")
	}
}

func TestPersistentRetentionRemovesTerminalOwner(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	job := testJob()
	if _, _, err := o.SubmitOwned(job, "", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.ClaimOwned(job.JobID, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.CompleteOwned(job.JobID, "tenant-a", token); err != nil {
		t.Fatal(err)
	}
	storageID := scopedJobID(job.JobID, "tenant-a")
	if _, ok := o.owners[storageID]; !ok {
		t.Fatal("owner was not recorded before retention")
	}
	now = now.Add(2 * time.Hour)
	replacement := testJob()
	replacement.JobID = "job-replacement"
	if _, _, err := o.Submit(replacement, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.owners[storageID]; ok {
		t.Fatal("retention removed the terminal job but retained its owner")
	}
}

func TestPersistentReplayPersistsRetentionCleanup(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 3, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	expired := testJob()
	expired.JobID = "expired-job"
	if _, _, err := o.Submit(expired, "expired-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(expired.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(expired.JobID, token); err != nil {
		t.Fatal(err)
	}
	live := testJob()
	live.JobID = "live-job"
	if _, _, err := o.Submit(live, "live-key"); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2 * time.Hour)
	if result, duplicate, err := o.Submit(live, "live-key"); err != nil || !duplicate || result.Status != StateQueued {
		t.Fatalf("live replay = %#v duplicate=%v err=%v", result, duplicate, err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 3, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := recovered.Get(expired.JobID); ok {
		t.Fatal("replay cleanup was not persisted before acknowledgement")
	}
	if _, duplicate, err := recovered.Submit(live, "live-key"); err != nil || !duplicate {
		t.Fatalf("live idempotency was not retained: duplicate=%v err=%v", duplicate, err)
	}
}

func TestPersistentLoadPersistsRetentionCleanup(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 3, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	expired := testJob()
	expired.JobID = "expired-at-load"
	if _, _, err := o.Submit(expired, "expired-load-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(expired.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(expired.JobID, token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 3, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.Get(expired.JobID); ok {
		t.Fatal("expired job remained after restart pruning")
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 3, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := recovered.Get(expired.JobID); ok {
		t.Fatal("load-time cleanup was not persisted")
	}
	if _, duplicate, err := recovered.Submit(expired, "expired-load-key"); err != nil || duplicate {
		t.Fatalf("expired idempotency mapping was restored: duplicate=%v err=%v", duplicate, err)
	}
}
