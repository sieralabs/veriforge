package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// readAllContentsForTest concatenates the legacy aggregate sidecar
// (when present) and every per-entry contents file next to it, so
// assertions written against the aggregate sidecar keep observing the
// same excerpts after per-entry storage.
func readAllContentsForTest(t *testing.T, contentsPath string) string {
	t.Helper()
	var out strings.Builder
	if data, err := os.ReadFile(contentsPath); err == nil {
		out.Write(data)
	}
	dir := filepath.Dir(contentsPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read contents dir in test helper: %v", err)
	}
	aggregate := filepath.Base(contentsPath)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == aggregate || !strings.HasSuffix(name, ".contents.json") || strings.HasPrefix(name, ".lifecycle-") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read contents entry in test helper: %v", err)
		}
		out.Write(data)
	}
	return out.String()
}

// contentsIncludeForSyncHook reports whether any excerpt entry on disk
// (aggregate or per-entry) contains needle. Used inside syncDirectory
// hooks, where failing the test directly would hide the crash point.
func contentsIncludeForSyncHook(contentsPath, needle string) bool {
	if data, err := os.ReadFile(contentsPath); err == nil && strings.Contains(string(data), needle) {
		return true
	}
	dir := filepath.Dir(contentsPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	aggregate := filepath.Base(contentsPath)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == aggregate || !strings.HasSuffix(name, ".contents.json") || strings.HasPrefix(name, ".lifecycle-") {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(dir, name)); err == nil && strings.Contains(string(data), needle) {
			return true
		}
	}
	return false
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

func TestPersistentRecoveryRejectsHasContentsWithoutSidecar(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	makeSnapshot := func(t *testing.T, fingerprint string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		snapshot := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + fingerprint + `","generation":1,"updated_at":"2026-12-09T00:00:00Z","has_contents":true}},"idempotency":{"k":"job-1"},"next_generation":2}`
		if err := os.WriteFile(path, []byte(snapshot), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Missing sidecar.
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, makeSnapshot(t, jobFingerprint(mustJobWithContents())), options); err == nil {
		t.Fatal("recovery accepted a has_contents record with a missing sidecar")
	}
	// Empty sidecar file.
	emptyPath := filepath.Join(t.TempDir(), "lifecycle.json")
	emptySidecarPath := makeSnapshot(t, jobFingerprint(mustJobWithContents()))
	_ = emptyPath
	if err := os.WriteFile(contentsPathFor(emptySidecarPath), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, emptySidecarPath, options); err == nil {
		t.Fatal("recovery accepted a has_contents record with an empty sidecar")
	}
	// Sidecar present but missing the job's entry.
	incompletePath := makeSnapshot(t, jobFingerprint(mustJobWithContents()))
	if err := os.WriteFile(contentsPathFor(incompletePath), []byte(`{"contents":{"other-job":[{"path":"x.go","content":"package x"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, incompletePath, options); err == nil {
		t.Fatal("recovery accepted a has_contents record with an incomplete sidecar")
	}
	// Sidecar excerpts that do not match the stored fingerprint.
	mismatchPath := makeSnapshot(t, jobFingerprint(mustJobWithContents()))
	if err := os.WriteFile(contentsPathFor(mismatchPath), []byte(`{"contents":{"job-1":[{"path":"main.go","content":"package other"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, mismatchPath, options); err == nil {
		t.Fatal("recovery accepted excerpts that do not match the stored fingerprint")
	}
	// Records without has_contents stay valid, even with an orphan sidecar.
	noContentsPath := filepath.Join(t.TempDir(), "lifecycle.json")
	noContents := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + jobFingerprint(testJob()) + `","generation":1,"updated_at":"2026-12-09T00:00:00Z"}},"idempotency":{"k":"job-1"},"next_generation":2}`
	if err := os.WriteFile(noContentsPath, []byte(noContents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contentsPathFor(noContentsPath), []byte(`{"contents":{"orphan":[{"path":"x.go","content":"package x"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{}, noContentsPath, options)
	if err != nil {
		t.Fatalf("recovery rejected a record without has_contents: %v", err)
	}
	if stored, ok := recovered.job("job-1"); !ok || len(stored.Contents) != 0 {
		t.Fatalf("record without has_contents gained contents: %#v ok=%v", stored.Contents, ok)
	}
	// The orphan sidecar entry was queued for cleanup and removed.
	data, err := os.ReadFile(contentsPathFor(noContentsPath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "package x") {
		t.Fatalf("orphan sidecar entry was not cleaned up on load: %s", data)
	}
}

func TestPersistentReplayAfterSidecarDirectorySyncFailurePersistsSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	contentsDir := filepath.Dir(contentsPath)
	sidecarSyncFailed := false
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	o.store.syncDirectory = func(dir string) error {
		if dir == contentsDir && !sidecarSyncFailed {
			sidecarSyncFailed = true
			return errors.New("sidecar directory sync failed")
		}
		return syncDirectory(dir)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "replay-key"); err == nil {
		t.Fatal("submit unexpectedly succeeded when the sidecar directory sync failed")
	}
	if result, ok := o.Get(job.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("admission was rolled back after a non-snapshot directory sync failure: %#v ok=%v", result, ok)
	}
	if _, duplicate, err := o.Submit(job, "replay-key"); err != nil || !duplicate {
		t.Fatalf("replay after sidecar directory sync failure = duplicate %v err %v", duplicate, err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := recovered.job(job.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("snapshot missing or wrong after replay: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentFailedAdmissionSidecarNotInheritedByRetry(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	originalPath := o.store.path
	// Stage the sidecar write successfully, then make the snapshot
	// replacement fail definitively by replacing the snapshot path
	// with a directory (rename onto a directory fails).
	original := mustJobWithContents()
	o.store.path = t.TempDir()
	if _, _, err := o.Submit(original, "first-key"); err == nil {
		t.Fatal("first submit unexpectedly succeeded")
	}
	o.store.path = originalPath
	if _, ok := o.Get(original.JobID); ok {
		t.Fatal("failed admission was retained")
	}
	// A retry with the same job ID but corrected excerpts must write
	// its own sidecar, not inherit the staged excerpts.
	corrected := mustJobWithContents()
	corrected.Contents = []ReviewContentItem{{Path: "main.go", Content: "package corrected"}}
	if _, _, err := o.Submit(corrected, "second-key"); err != nil {
		t.Fatalf("retry submit failed: %v", err)
	}
	data := readAllContentsForTest(t, o.store.contentsPath)
	if !strings.Contains(data, "package corrected") || strings.Contains(data, "package main\"") {
		t.Fatalf("sidecar holds the wrong excerpts after retry: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := recovered.job(corrected.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package corrected" {
		t.Fatalf("restart paired the retry metadata with the previous excerpts: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentPruneRemovesExcerptsFromSidecar(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "prune-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(job.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(job.JobID, token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	other := testJob()
	other.JobID = "job-2"
	if _, _, err := o.Submit(other, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Get(job.JobID); ok {
		t.Fatal("expired job was retained")
	}
	data := readAllContentsForTest(t, o.store.contentsPath)
	if strings.Contains(data, "package main") {
		t.Fatalf("expired excerpts remained in the sidecar after the prune persist: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := recovered.Get(job.JobID); ok {
		t.Fatal("expired job reappeared after restart")
	}
	data = readAllContentsForTest(t, recovered.store.contentsPath)
	if strings.Contains(data, "package main") {
		t.Fatalf("expired excerpts reappeared in the sidecar after restart: %s", data)
	}
}

func TestPersistentFirstJobWithContentsSyncsNewDirectoryParent(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	base := t.TempDir()
	path := filepath.Join(base, "state", "lifecycle.json")
	parentDir := filepath.Dir(filepath.Dir(path))
	var synced []string
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		synced = append(synced, dir)
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed")
		}
		return syncDirectory(dir)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "first-key"); err == nil {
		t.Fatal("first submit unexpectedly succeeded when the new directory parent sync failed")
	}
	if _, ok := o.Get(job.JobID); ok {
		t.Fatal("admission was retained after the parent sync failure")
	}
	foundParent := false
	for _, dir := range synced {
		if dir == parentDir {
			foundParent = true
		}
	}
	if !foundParent {
		t.Fatalf("submit never synced the parent of the newly created state directory: %v", synced)
	}
	if _, _, err := o.Submit(job, "first-key"); err != nil {
		t.Fatalf("retry after parent sync failure failed: %v", err)
	}
	parentSyncs := 0
	for _, dir := range synced {
		if dir == parentDir {
			parentSyncs++
		}
	}
	if parentSyncs < 2 {
		t.Fatalf("failed parent sync was not retried before the retry write: %v", synced)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if stored, ok := recovered.job(job.JobID); !ok || len(stored.Contents) != 1 {
		t.Fatalf("restart missing the first job after retry: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentPruneCrashKeepsCommittedSnapshotExcerpts(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(jobA.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(jobA.JobID, token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	jobB := testJob()
	jobB.JobID = "job-b"
	postSnapshotSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !postSnapshotSyncFailed {
			postSnapshotSyncFailed = true
			return errors.New("post-snapshot directory sync failed")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(jobB, "b-key"); err == nil {
		t.Fatal("submit unexpectedly succeeded when the snapshot directory sync failed")
	}
	// Crash interpretation: the snapshot replacement is on disk but its
	// directory sync failed, so the durable snapshot on disk is whatever
	// the last fully synced rename left. Nothing may have removed job A
	// from the sidecar before a snapshot without A is durable.
	if data := readAllContentsForTest(t, o.store.contentsPath); !strings.Contains(data, "package main") {
		t.Fatalf("pruned excerpts were removed before the snapshot removal was durable: %s", data)
	}
	o.store.syncDirectory = syncDirectory
	if _, duplicate, err := o.Submit(jobB, "b-key"); err != nil || !duplicate {
		t.Fatalf("replay of job B after the sync failure = duplicate %v err %v", duplicate, err)
	}
	if _, ok := o.Get(jobA.JobID); ok {
		t.Fatal("expired job A was retained after the successful persist")
	}
	if data := readAllContentsForTest(t, o.store.contentsPath); strings.Contains(data, "package main") {
		t.Fatalf("pruned excerpts remained after the snapshot removal became durable: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected the lifecycle state: %v", err)
	}
	if _, ok := recovered.Get(jobA.JobID); ok {
		t.Fatal("expired job A reappeared after restart")
	}
	if result, ok := recovered.Get(jobB.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("live job B missing after restart: %#v ok=%v", result, ok)
	}
}

func TestPersistentReusedJobIDAfterExpiryStagesNewExcerpts(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	// Job A completes and expires; its excerpts stay in the sidecar until
	// the next persist rewrites the sidecar without them.
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(jobA.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(jobA.JobID, token); err != nil {
		t.Fatal(err)
	}
	// Expire A, then fail the first directory sync after the snapshot
	// replacement of the reuse submit. The submit must report failure and
	// the process "crashes" here: no later rewrite runs. The files as
	// they stand must still load, pairing the committed snapshot with
	// excerpts matching its fingerprint. Staging the replacement
	// excerpts before the snapshot (instead of only in the post-snapshot
	// cleanup rewrite) is what keeps this window safe.
	replacement := mustJobWithContents()
	replacement.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}
	now = now.Add(2 * time.Hour)
	// Fail the directory sync that follows the snapshot replacement:
	// once the snapshot file on disk already carries the replacement
	// fingerprint, its renaming directory sync fails, simulating a stop
	// between the snapshot sync and any later sidecar cleanup rewrite.
	// (Before the fix this left the old excerpts paired with the new
	// fingerprint; the recovery below then rejects the mismatch.)
	syncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !syncFailed {
			if data, derr := os.ReadFile(path); derr == nil && strings.Contains(string(data), jobFingerprint(replacement)) {
				syncFailed = true
				return errors.New("post-snapshot directory sync failed")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacement, "replacement-key"); err == nil {
		t.Fatal("reuse submit unexpectedly succeeded when the post-snapshot sync failed")
	}
	if !syncFailed {
		t.Fatal("post-snapshot sync hook never fired")
	}
	o.store.syncDirectory = syncDirectory
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected the reused job ID: %v", err)
	}
	stored, ok := recovered.job(replacement.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Path != "other.go" || stored.Contents[0].Content != "package other" {
		t.Fatalf("recovered replacement excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentReusedJobIDCrashAfterSidecarBeforeSnapshotRecovers(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(jobA.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(jobA.JobID, token); err != nil {
		t.Fatal(err)
	}
	replacement := mustJobWithContents()
	replacement.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}
	now = now.Add(2 * time.Hour)
	// Interrupt the reuse submit after the replacement excerpts have
	// been staged in the sidecar but before a snapshot naming the
	// replacement fingerprint replaces the durable snapshot. The
	// staging directory sync is the first sync at which the sidecar
	// on disk holds the replacement excerpts while the snapshot on
	// disk does not yet hold the replacement fingerprint. Failing it
	// makes the submit report an uncertain error; discarding this
	// orchestrator then stands in for the process stopping there.
	interrupted := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !interrupted {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacement)) && contentsIncludeForSyncHook(o.store.contentsPath, "package other") {
				interrupted = true
				return errors.New("crash after sidecar staging before snapshot replacement")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacement, "replacement-key"); err == nil {
		t.Fatal("reuse submit unexpectedly succeeded when the staging sync failed")
	}
	if !interrupted {
		t.Fatal("staging sync hook never fired")
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state after crash between sidecar staging and snapshot replacement: %v", err)
	}
	// The replacement submit was never acknowledged, so recovery must
	// not present it as a live job paired with either excerpt set.
	if _, ok := recovered.Get(replacement.JobID); ok {
		t.Fatal("unacknowledged replacement job was present after restart")
	}
	if data := readAllContentsForTest(t, recovered.store.contentsPath); strings.Contains(data, "package other") {
		t.Fatalf("unacknowledged replacement excerpts were retained as a live sidecar entry after restart: %s", data)
	}
	// The recovered store accepts the replacement as a fresh submit.
	if _, _, err := recovered.Submit(replacement, "replacement-key"); err != nil {
		t.Fatalf("resubmit after crash recovery failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := restarted.job(replacement.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Path != "other.go" || stored.Contents[0].Content != "package other" {
		t.Fatalf("recovered replacement excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentReusedJobIDFailedAttemptRetryCrashBeforeSnapshotRecovers(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(jobA.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(jobA.JobID, token); err != nil {
		t.Fatal(err)
	}
	replacement := mustJobWithContents()
	replacement.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}
	now = now.Add(2 * time.Hour)

	// First reuse attempt: fail before the interim snapshot rename.
	// persistLocked begins by ensuring the state directory; when this
	// process created that directory and its parent entry has not been
	// synced yet, a parent sync failure aborts the persist before any
	// snapshot or sidecar write, as a plain (non-uncertain) error. The
	// admission therefore rolls back: the expired job is restored and
	// contentsWritten for the reused ID is cleared, while the pending
	// cleanup marker and the durable snapshot (still naming the old
	// fingerprint over the old excerpts) remain.
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before interim snapshot")
		}
		return syncDirectory(dir)
	}
	_, _, err = o.Submit(replacement, "replacement-key")
	if err == nil {
		t.Fatal("first reuse submit unexpectedly succeeded when the pre-snapshot sync failed")
	}
	if isUncertainPersistence(err) {
		t.Fatalf("first reuse failure was uncertain (%v); the rollback path was not exercised", err)
	}
	if !parentSyncFailed {
		t.Fatal("first reuse attempt never reached the pre-interim sync")
	}
	if o.store.contentsWritten[jobA.JobID] {
		t.Fatal("failed admission did not clear contentsWritten for the reused ID")
	}
	if !o.store.contentsPendingCleanup[jobA.JobID] {
		t.Fatal("pending cleanup marker for the reused ID was lost after the failed admission")
	}
	if stored, ok := o.job(jobA.JobID); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("expired job was not restored after the failed admission: %#v ok=%v", stored.Contents, ok)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), jobFingerprint(jobA)) {
		t.Fatalf("durable snapshot no longer names the old fingerprint after the failed admission: %v %s", err, data)
	}
	if data := readAllContentsForTest(t, contentsPath); !strings.Contains(data, "package main") {
		t.Fatalf("durable sidecar no longer holds the old excerpts after the failed admission: %s", data)
	}

	// Retry the reuse submit, but stop after the replacement excerpts
	// have been staged in the sidecar and before the final snapshot
	// naming the replacement fingerprint is durable: the staging
	// directory sync is the first sync at which the sidecar holds the
	// replacement excerpts while the snapshot does not yet hold the
	// replacement fingerprint. Failing it makes the submit report an
	// uncertain error; discarding this orchestrator then stands in
	// for the process stopping there. On the retry the interim
	// snapshot must be written even though contentsWritten was
	// cleared by the failed first attempt, so the durable snapshot no
	// longer references the old excerpts being overwritten.
	interrupted := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !interrupted {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacement)) && contentsIncludeForSyncHook(contentsPath, "package other") {
				interrupted = true
				return errors.New("crash after sidecar staging before final snapshot on retry")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacement, "replacement-key"); err == nil {
		t.Fatal("retry submit unexpectedly succeeded when the staging sync failed")
	}
	if !interrupted {
		t.Fatal("staging sync hook never fired on retry")
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state after failed reuse attempt and retry crash before final snapshot: %v", err)
	}
	// The retry submit was never acknowledged, so recovery must not
	// present it as a live job paired with either excerpt set.
	if _, ok := recovered.Get(replacement.JobID); ok {
		t.Fatal("unacknowledged replacement job was present after restart")
	}
	if data, err := os.ReadFile(recovered.store.contentsPath); err == nil && strings.Contains(string(data), "package other") {
		t.Fatalf("unacknowledged replacement excerpts were retained as a live sidecar entry after restart: %s", data)
	}
	// The recovered store accepts the replacement as a fresh submit.
	if _, _, err := recovered.Submit(replacement, "replacement-key"); err != nil {
		t.Fatalf("resubmit after crash recovery failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := restarted.job(replacement.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Path != "other.go" || stored.Contents[0].Content != "package other" {
		t.Fatalf("recovered replacement excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentInterimSnapshotDoesNotAdmitRejectedNoContentsJob(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(jobA.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(jobA.JobID, token); err != nil {
		t.Fatal(err)
	}

	replacement := mustJobWithContents()
	replacement.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}
	plain := testJob()
	plain.JobID = "plain-job"
	now = now.Add(2 * time.Hour)

	// Prime the reuse barrier with a first admission that fails before
	// the interim snapshot (parent directory sync): a plain error, so
	// the expired job is restored in memory, contentsWritten is
	// cleared for the reused ID, and the pending-cleanup marker plus
	// the durable snapshot naming the old fingerprint remain.
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before interim snapshot")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacement, "replacement-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("priming submit err=%v parentSyncFailed=%v; want plain pre-snapshot failure", err, parentSyncFailed)
	}
	if o.store.contentsWritten[jobA.JobID] || !o.store.contentsPendingCleanup[jobA.JobID] {
		t.Fatal("priming failure did not leave the reused-ID barrier state")
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), jobFingerprint(jobA)) {
		t.Fatalf("priming changed the durable snapshot: %v %s", err, data)
	}

	// Second attempt: staging the replacement excerpts succeeds on
	// disk but its directory sync fails, so the admission is uncertain
	// (kept in memory, never acknowledged) and still needs staging on
	// the next persist.
	stagingSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stagingSyncFailed {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacement)) && contentsIncludeForSyncHook(contentsPath, "package other") {
				stagingSyncFailed = true
				return errors.New("sidecar directory sync failed after staging")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacement, "replacement-key"); err == nil || !isUncertainPersistence(err) || !stagingSyncFailed {
		t.Fatalf("uncertain reuse submit err=%v stagingSyncFailed=%v; want uncertain staging failure", err, stagingSyncFailed)
	}
	if result, ok := o.Get(replacement.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("uncertain reuse admission was not preserved in memory: %#v ok=%v", result, ok)
	}

	// Submit a new no-contents job while the uncertain reuse still
	// needs staging. Its persist writes the interim snapshot first
	// (excluding jobs whose excerpts are staged), then staging fails
	// definitively because the sidecar path now names a directory.
	// The definitive error rolls the new admission back in memory (and
	// the HTTP handler releases its quota reservation for plain,
	// non-uncertain errors); the interim snapshot must not retain it.
	o.store.syncDirectory = syncDirectory
	o.store.contentsPath = t.TempDir()
	reserved := false
	if _, _, err := o.SubmitOwnedWithReservation(plain, "plain-key", "", func() bool {
		reserved = true
		return true
	}); err == nil || isUncertainPersistence(err) {
		t.Fatalf("plain submit err=%v; want definitive staging failure", err)
	}
	if !reserved {
		t.Fatal("plain submit did not reserve quota before persistence")
	}
	if _, ok := o.Get(plain.JobID); ok {
		t.Fatal("rejected plain job remained in memory after rollback")
	}
	if result, ok := o.Get(replacement.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("uncertain reuse admission changed by the rejected submit: %#v ok=%v", result, ok)
	}
	o.store.contentsPath = contentsPath
	if data, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(data), "plain-job") {
		t.Fatalf("interim snapshot durably admitted the rejected plain job: %s", data)
	}

	// Restart before any repair persist: neither the rejected plain
	// job nor the never-committed replacement may be recovered.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if _, ok := recovered.Get(plain.JobID); ok {
		t.Fatal("rejected plain job was recovered and would be dispatched to AI Python")
	}
	if _, ok := recovered.Get(replacement.JobID); ok {
		t.Fatal("never-committed replacement job was recovered")
	}
	if _, _, err := recovered.Submit(plain, "plain-key"); err != nil {
		t.Fatalf("resubmit of plain job after restart failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := restarted.Get(plain.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("committed plain job missing after restart: %#v ok=%v", result, ok)
	}
}

func TestPersistentRetriedPlainReuseKeepsCommittedExcerptsDuringOtherStaging(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobB := mustJobWithContents()
	jobB.JobID = "job-b"
	jobB.Contents = []ReviewContentItem{{Path: "b.go", Content: "package bold"}}
	if _, _, err := o.Submit(jobB, "b-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobB.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobB.JobID, token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)

	plainB := testJob()
	plainB.JobID = "job-b"
	plainB.CommitSHA = "abcdef9"

	// First plain replacement attempt fails before any snapshot or
	// sidecar write (parent directory sync): a plain error, so the
	// admission rolls back, contentsWritten for the reused ID is
	// cleared, and the pending-cleanup marker plus the durable
	// snapshot still naming the old excerpts remain.
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before plain replacement")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(plainB, "b-new-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("first plain replacement err=%v parentSyncFailed=%v; want plain pre-write failure", err, parentSyncFailed)
	}
	if o.store.contentsWritten[jobB.JobID] || !o.store.contentsPendingCleanup[jobB.JobID] {
		t.Fatal("failed plain replacement did not leave the cleared-written plus cleanup-marker state")
	}
	if stored, ok := o.job(jobB.JobID); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package bold" {
		t.Fatalf("expired job was not restored after failed plain replacement: %#v ok=%v", stored.Contents, ok)
	}

	// A separate new job with excerpts is admitted, but its staging
	// sidecar sync fails uncertainly, so it stays in memory still
	// needing staging on the next persist.
	jobA := testJob()
	jobA.JobID = "job-a"
	jobA.Contents = []ReviewContentItem{{Path: "a.go", Content: "package anew"}}
	stagingSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stagingSyncFailed {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(jobA)) && contentsIncludeForSyncHook(contentsPath, "package anew") {
				stagingSyncFailed = true
				return errors.New("sidecar directory sync failed after staging")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(jobA, "a-key"); err == nil || !isUncertainPersistence(err) || !stagingSyncFailed {
		t.Fatalf("job A staging submit err=%v stagingSyncFailed=%v; want uncertain staging failure", err, stagingSyncFailed)
	}

	// Retry the plain replacement for B while A still needs staging,
	// and stop once the interim snapshot is durable but before the
	// final snapshot replacement. B's old excerpts may only be
	// dropped once a durable snapshot no longer references them:
	// either the staging write preserves them while the committed
	// snapshot still names the old B record, or the interim snapshot
	// drops that record first and the replacement stays uncommitted.
	// Dropping them while the snapshot on disk still references the
	// old record leaves recovery rejecting the store outright.
	stopped := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stopped {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(plainB)) && contentsIncludeForSyncHook(contentsPath, "package anew") {
				stopped = true
				return errors.New("stop after interim snapshot before final snapshot")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(plainB, "b-new-key"); err == nil || !stopped {
		t.Fatalf("plain retry err=%v stopped=%v; want failure after interim snapshot", err, stopped)
	}

	// Restart from the files as they stand: recovery must load. The
	// never-committed A and the never-finalized plain replacement
	// must not be present as queued jobs.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state after staging omitted committed excerpts: %v", err)
	}
	if _, ok := recovered.Get(jobA.JobID); ok {
		t.Fatal("never-committed job A was recovered")
	}
	if result, ok := recovered.Get(jobB.JobID); ok && result.Status == StateQueued {
		t.Fatalf("never-committed plain replacement was recovered as queued: %#v", result)
	}
	if stored, ok := recovered.job(jobB.JobID); ok && len(stored.Contents) == 0 && stored.CommitSHA == plainB.CommitSHA {
		t.Fatalf("never-committed plain replacement was recovered: %#v", stored)
	}
	// The recovered store accepts the plain replacement as fresh.
	if _, _, err := recovered.Submit(plainB, "b-new-key"); err != nil {
		t.Fatalf("resubmit of plain replacement after recovery failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := restarted.Get(jobB.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("committed plain replacement missing after restart: %#v ok=%v", result, ok)
	}
	if stored, ok := restarted.job(jobB.JobID); !ok || len(stored.Contents) != 0 {
		t.Fatalf("plain replacement gained contents after restart: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentInterimSnapshotDoesNotAdmitReusedCommittedIDPlainReplacement(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobAOld := testJob()
	jobAOld.JobID = "job-a"
	jobAOld.Contents = []ReviewContentItem{{Path: "a.go", Content: "package aold"}}
	if _, _, err := o.Submit(jobAOld, "a-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobAOld.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobAOld.JobID, token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	jobBOld := testJob()
	jobBOld.JobID = "job-b"
	jobBOld.Contents = []ReviewContentItem{{Path: "b.go", Content: "package bold"}}
	if _, _, err := o.Submit(jobBOld, "b-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobBOld.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobBOld.JobID, token); err != nil {
		t.Fatal(err)
	}

	replacementA := testJob()
	replacementA.JobID = "job-a"
	replacementA.Contents = []ReviewContentItem{{Path: "a.go", Content: "package anew"}}
	plainB := testJob()
	plainB.JobID = "job-b"
	plainB.CommitSHA = "abcdef9"

	// At +1h15m only A-old has expired (retention one hour); B-old is
	// still live and durable. Prime the reuse barrier for A with a
	// plain pre-snapshot failure, then leave A needing staging via
	// an uncertain sidecar sync failure. The interim snapshot written
	// by that attempt still contains the completed B-old record.
	now = now.Add(45 * time.Minute)
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before interim snapshot")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("priming submit err=%v parentSyncFailed=%v; want plain pre-snapshot failure", err, parentSyncFailed)
	}
	stagingSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stagingSyncFailed {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacementA)) && contentsIncludeForSyncHook(contentsPath, "package anew") {
				stagingSyncFailed = true
				return errors.New("sidecar directory sync failed after staging")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || !isUncertainPersistence(err) || !stagingSyncFailed {
		t.Fatalf("uncertain reuse submit err=%v stagingSyncFailed=%v; want uncertain staging failure", err, stagingSyncFailed)
	}
	if result, ok := o.Get(jobBOld.JobID); !ok || result.Status != StateCompleted {
		t.Fatalf("B-old changed during A staging setup: %#v ok=%v", result, ok)
	}

	// B-old expires. A plain submission reuses B's committed storage
	// ID without excerpts while A's excerpts still await staging, so
	// this persist writes an interim snapshot before staging. The
	// reused ID must not pass any durable check keyed on the old B:
	// the interim snapshot must not admit the replacement. Staging A
	// then fails definitively (sidecar path names a directory), so
	// the handler would release the reservation and roll B back.
	now = now.Add(105 * time.Minute)
	o.store.syncDirectory = syncDirectory
	o.store.contentsPath = t.TempDir()
	reserved := false
	if _, _, err := o.SubmitOwnedWithReservation(plainB, "b-new-key", "", func() bool {
		reserved = true
		return true
	}); err == nil || isUncertainPersistence(err) {
		t.Fatalf("plain reuse submit err=%v; want definitive staging failure", err)
	}
	if !reserved {
		t.Fatal("plain reuse submit did not reserve quota before persistence")
	}
	// Get would prune the restored (expired) old B, so inspect the
	// underlying record directly: the rollback must restore the old
	// admission with its excerpts, not the rejected replacement.
	if stored, ok := o.job(jobBOld.JobID); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package bold" {
		t.Fatalf("rejected plain replacement was not rolled back to old B: stored=%#v ok=%v", stored, ok)
	}
	o.store.contentsPath = contentsPath
	if data, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(data), jobFingerprint(plainB)) {
		t.Fatalf("interim snapshot durably admitted the rejected plain replacement reusing a committed ID: %s", data)
	}

	// Restart before any repair persist: the rejected replacement
	// must not be recovered as queued, and the never-committed
	// replacement A must not be recovered either.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if result, ok := recovered.Get(jobBOld.JobID); ok && result.Status == StateQueued {
		t.Fatalf("rejected plain replacement reusing a committed ID was recovered as queued: %#v", result)
	}
	if stored, ok := recovered.job(jobBOld.JobID); ok && len(stored.Contents) == 0 && stored.CommitSHA == plainB.CommitSHA {
		t.Fatalf("rejected plain replacement reusing a committed ID was recovered: %#v", stored)
	}
	if _, ok := recovered.Get(replacementA.JobID); ok {
		t.Fatal("never-committed replacement A was recovered")
	}
}

func TestPersistentInterimSnapshotDoesNotCommitPendingCancellation(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobAOld := mustJobWithContents()
	jobAOld.JobID = "job-a"
	if _, _, err := o.Submit(jobAOld, "a-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobAOld.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobAOld.JobID, token); err != nil {
		t.Fatal(err)
	}
	jobC := testJob()
	jobC.JobID = "job-c"
	if _, _, err := o.Submit(jobC, "c-key"); err != nil {
		t.Fatal(err)
	}

	replacementA := mustJobWithContents()
	replacementA.JobID = "job-a"
	replacementA.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}

	// Expire A-old. Prime the reuse barrier with a plain
	// pre-snapshot failure, then leave A's replacement excerpts
	// awaiting staging via an uncertain sidecar sync failure.
	now = now.Add(2 * time.Hour)
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before interim snapshot")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("priming submit err=%v parentSyncFailed=%v; want plain pre-snapshot failure", err, parentSyncFailed)
	}
	stagingSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stagingSyncFailed {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacementA)) && contentsIncludeForSyncHook(contentsPath, "package other") {
				stagingSyncFailed = true
				return errors.New("sidecar directory sync failed after staging")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || !isUncertainPersistence(err) || !stagingSyncFailed {
		t.Fatalf("uncertain reuse submit err=%v stagingSyncFailed=%v; want uncertain staging failure", err, stagingSyncFailed)
	}

	// Cancel the durable queued job C while A's excerpts still await
	// staging, so this persist writes an interim snapshot first.
	// Staging then fails definitively (sidecar path names a
	// directory), so the cancellation rolls back in memory and the
	// handler reports a conflict. The interim snapshot must carry
	// C's committed queued value, not the pending cancellation.
	o.store.syncDirectory = syncDirectory
	o.store.contentsPath = t.TempDir()
	if err := o.Cancel(jobC.JobID); err == nil || isUncertainPersistence(err) {
		t.Fatalf("cancel err=%v; want definitive staging failure", err)
	}
	if result, ok := o.Get(jobC.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("cancelled job was not restored to queued in memory: %#v ok=%v", result, ok)
	}
	o.store.contentsPath = contentsPath

	// Restart before any other save: C must still be queued (and
	// therefore claimable), not cancelled by the interim snapshot.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if result, ok := recovered.Get(jobC.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("restart loaded pending cancellation from interim snapshot: %#v ok=%v; want queued", result, ok)
	}
	if _, _, err := recovered.Claim(jobC.JobID); err != nil {
		t.Fatalf("recovered job C was not claimable after restart: %v", err)
	}

	// With staging repaired, the cancellation commits in the final
	// snapshot of a later persist on the original orchestrator.
	if err := o.Cancel(jobC.JobID); err != nil {
		t.Fatalf("cancel after staging repair failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := restarted.Get(jobC.JobID); !ok || result.Status != StateCancelled {
		t.Fatalf("committed cancellation missing after restart: %#v ok=%v", result, ok)
	}
	if result, ok := restarted.Get(replacementA.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("staged replacement A missing after restart: %#v ok=%v", result, ok)
	}
}

func TestPersistentStartupRemovesStaleExcerptsUnderReusedPlainID(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobB := mustJobWithContents()
	jobB.JobID = "job-b"
	jobB.Contents = []ReviewContentItem{{Path: "b.go", Content: "package bold"}}
	if _, _, err := o.Submit(jobB, "b-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobB.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobB.JobID, token); err != nil {
		t.Fatal(err)
	}
	plainB := testJob()
	plainB.JobID = "job-b"
	plainB.CommitSHA = "abcdef9"
	now = now.Add(2 * time.Hour)

	// Stop after the plain replacement snapshot rename, before the
	// sidecar cleanup rewrite: fail the directory sync at which the
	// snapshot already names the plain replacement fingerprint while
	// the sidecar still holds the old excerpts under the reused ID.
	interrupted := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !interrupted {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && strings.Contains(string(snapshotData), jobFingerprint(plainB)) && contentsIncludeForSyncHook(contentsPath, "package bold") {
				interrupted = true
				return errors.New("crash after plain replacement snapshot before sidecar cleanup")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(plainB, "b-new-key"); err == nil || !interrupted {
		t.Fatalf("plain replacement err=%v interrupted=%v; want failure after snapshot rename", err, interrupted)
	}
	if data := readAllContentsForTest(t, contentsPath); !strings.Contains(data, "package bold") {
		t.Fatalf("precondition: stale excerpts missing from sidecar before restart: %s", data)
	}

	// Restart from the files as they stand. The plain replacement
	// carries no excerpts, so load must not attach the stale entry;
	// startup must also persist so the rewrite removes it instead of
	// retaining expired excerpts under the reused ID.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if stored, ok := recovered.job(jobB.JobID); !ok || len(stored.Contents) != 0 {
		t.Fatalf("plain replacement gained the stale excerpts at load: %#v ok=%v", stored.Contents, ok)
	}
	if data := readAllContentsForTest(t, contentsPath); strings.Contains(data, "package bold") {
		t.Fatalf("stale excerpts under reused ID retained after startup: %s", data)
	}
}

func TestPersistentPlainReplacementCleanupRetriedAfterCleanupFailure(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobB := mustJobWithContents()
	jobB.JobID = "job-b"
	jobB.Contents = []ReviewContentItem{{Path: "b.go", Content: "package bold"}}
	if _, _, err := o.Submit(jobB, "b-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobB.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobB.JobID, token); err != nil {
		t.Fatal(err)
	}
	plainB := testJob()
	plainB.JobID = "job-b"
	plainB.CommitSHA = "abcdef9"
	now = now.Add(2 * time.Hour)

	// First plain replacement attempt fails before any snapshot or
	// sidecar write (parent directory sync): a plain error, so the
	// admission rolls back, contentsWritten for the reused ID is
	// cleared, and the pending-cleanup marker remains.
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before plain replacement")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(plainB, "b-new-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("first plain replacement err=%v parentSyncFailed=%v; want plain pre-write failure", err, parentSyncFailed)
	}
	if o.store.contentsWritten[jobB.JobID] || !o.store.contentsPendingCleanup[jobB.JobID] {
		t.Fatal("failed plain replacement did not leave the cleared-written plus cleanup-marker state")
	}

	// Second plain replacement commits its snapshot, but the cleanup
	// rewrite fails before the rename (the sidecar path names a
	// directory). The cleanup marker must survive so the removal
	// stays eligible on the next persist.
	o.store.syncDirectory = syncDirectory
	o.store.contentsPath = t.TempDir()
	if _, _, err := o.Submit(plainB, "b-new-key"); err == nil {
		t.Fatal("plain replacement unexpectedly succeeded when the cleanup rename failed")
	}
	if !o.store.contentsPendingCleanup[jobB.JobID] {
		t.Fatal("cleanup marker was cleared before the sidecar rewrite succeeded")
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), jobFingerprint(plainB)) {
		t.Fatalf("plain replacement snapshot did not commit before cleanup failure: %v %s", err, data)
	}
	o.store.contentsPath = contentsPath

	// Replay the plain replacement: the repair persist must still
	// select the reused ID for cleanup (marker set, live job has no
	// excerpts) even though contentsWritten was cleared earlier, and
	// the rewrite must drop the expired excerpts.
	if result, duplicate, err := o.Submit(plainB, "b-new-key"); err != nil || !duplicate || result.Status != StateQueued {
		t.Fatalf("replay after cleanup failure = %#v duplicate=%v err=%v", result, duplicate, err)
	}
	if data := readAllContentsForTest(t, contentsPath); strings.Contains(data, "package bold") {
		t.Fatalf("expired excerpts remained on disk after the cleanup retry: %s", data)
	}
	if o.store.contentsPendingCleanup[jobB.JobID] {
		t.Fatal("cleanup marker still set after the successful cleanup rewrite")
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if stored, ok := recovered.job(jobB.JobID); !ok || len(stored.Contents) != 0 {
		t.Fatalf("plain replacement after restart = %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentClaimKeepsCommittedJobWhenStagingAnotherReplacementFails(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsPath := contentsPathFor(path)
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobAOld := mustJobWithContents()
	jobAOld.JobID = "job-a"
	if _, _, err := o.Submit(jobAOld, "a-old-key"); err != nil {
		t.Fatal(err)
	}
	if _, token, err := o.Claim(jobAOld.JobID); err != nil {
		t.Fatal(err)
	} else if err := o.Complete(jobAOld.JobID, token); err != nil {
		t.Fatal(err)
	}
	jobC := testJob()
	jobC.JobID = "job-c"
	if _, _, err := o.Submit(jobC, "c-key"); err != nil {
		t.Fatal(err)
	}
	replacementA := mustJobWithContents()
	replacementA.JobID = "job-a"
	replacementA.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}

	// Expire A-old. Prime the reuse barrier with a plain
	// pre-snapshot failure, then leave A's replacement excerpts
	// awaiting staging via an uncertain sidecar sync failure.
	now = now.Add(2 * time.Hour)
	o.store.stateDirCreated = true
	o.store.stateDirParentSynced = false
	parentDir := filepath.Dir(filepath.Dir(path))
	parentSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == parentDir && !parentSyncFailed {
			parentSyncFailed = true
			return errors.New("parent directory sync failed before interim snapshot")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || isUncertainPersistence(err) || !parentSyncFailed {
		t.Fatalf("priming submit err=%v parentSyncFailed=%v; want plain pre-snapshot failure", err, parentSyncFailed)
	}
	stagingSyncFailed := false
	o.store.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) && !stagingSyncFailed {
			snapshotData, serr := os.ReadFile(path)
			if serr == nil && !strings.Contains(string(snapshotData), jobFingerprint(replacementA)) && contentsIncludeForSyncHook(contentsPath, "package other") {
				stagingSyncFailed = true
				return errors.New("sidecar directory sync failed after staging")
			}
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(replacementA, "a-new-key"); err == nil || !isUncertainPersistence(err) || !stagingSyncFailed {
		t.Fatalf("uncertain reuse submit err=%v stagingSyncFailed=%v; want uncertain staging failure", err, stagingSyncFailed)
	}

	// Claim the already-committed queued job C while A's excerpts
	// still await staging, so this persist writes an interim snapshot
	// first. Staging then fails definitively (sidecar path names a
	// directory), so the claim rolls back in memory. The claim bumps
	// C's generation only; the interim snapshot must still carry C's
	// committed queued record and idempotency key.
	o.store.syncDirectory = syncDirectory
	o.store.contentsPath = t.TempDir()
	if _, _, err := o.Claim(jobC.JobID); err == nil || isUncertainPersistence(err) {
		t.Fatalf("claim err=%v; want definitive staging failure", err)
	}
	if result, ok := o.Get(jobC.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("claimed job was not restored to queued in memory: %#v ok=%v", result, ok)
	}
	o.store.contentsPath = contentsPath

	// Restart before any other save: C must still be queued and its
	// idempotency key intact. The never-committed replacement A must
	// not be recovered.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state: %v", err)
	}
	if result, ok := recovered.Get(jobC.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("restart lost the committed queued job after a claimed-job interim snapshot: %#v ok=%v", result, ok)
	}
	if _, ok := recovered.Get(replacementA.JobID); ok {
		t.Fatal("never-committed replacement A was recovered")
	}
	if result, duplicate, err := recovered.Submit(jobC, "c-key"); err != nil || !duplicate || result.Status != StateQueued {
		t.Fatalf("idempotent replay of committed job after restart = %#v duplicate=%v err=%v", result, duplicate, err)
	}
	if _, _, err := recovered.Claim(jobC.JobID); err != nil {
		t.Fatalf("recovered job C was not claimable after restart: %v", err)
	}
}

func TestPersistentAdmissionDoesNotRewriteRetainedExcerpts(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 100, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	first := testJob()
	first.JobID = "job-first"
	first.Contents = []ReviewContentItem{{Path: "first.go", Content: "package firstexcerpt"}}
	if _, _, err := o.Submit(first, ""); err != nil {
		t.Fatal(err)
	}
	entriesDir := filepath.Dir(path)
	firstEntry := filepath.Join(entriesDir, "job-first.contents.json")
	// The per-entry file for the first job must exist and be stable.
	infoBefore, err := os.Stat(firstEntry)
	if err != nil {
		t.Fatalf("first job per-entry file missing: %v", err)
	}
	second := testJob()
	second.JobID = "job-second"
	second.Contents = []ReviewContentItem{{Path: "second.go", Content: "package secondexcerpt"}}
	if _, _, err := o.Submit(second, ""); err != nil {
		t.Fatal(err)
	}
	infoAfter, err := os.Stat(firstEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(infoBefore, infoAfter) {
		t.Fatal("admitting the second job replaced the first job's excerpt file")
	}
	data, err := os.ReadFile(firstEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "package firstexcerpt") {
		t.Fatalf("first job excerpts missing from its entry: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 100, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, content string }{{"job-first", "package firstexcerpt"}, {"job-second", "package secondexcerpt"}} {
		stored, ok := recovered.job(want.id)
		if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != want.content {
			t.Fatalf("recovered %s contents = %#v, ok=%v", want.id, stored.Contents, ok)
		}
	}
}
