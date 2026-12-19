package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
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

func readAllContentsEntries(t *testing.T, store *fileLifecycleStore) string {
	t.Helper()
	entries, err := os.ReadDir(store.contentsDir)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(store.contentsDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out.Write(data)
		out.WriteByte('\n')
	}
	return out.String()
}

func countContentsEntries(t *testing.T, store *fileLifecycleStore) int {
	t.Helper()
	entries, err := os.ReadDir(store.contentsDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			count++
		}
	}
	return count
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

func TestPersistentRetentionKeepsUnconfirmedTerminalNotification(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	if _, _, err := o.Submit(testJob(), "pending-notification-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete("job-1", token); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.jobs["job-1"].durabilityPending = true
	o.mu.Unlock()
	now = now.Add(2 * time.Hour)
	other := testJob()
	other.JobID = "job-2"
	if _, _, err := o.Submit(other, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Get("job-1"); !ok {
		t.Fatal("retention removed a terminal job before its outcome was confirmed")
	}
}

func TestUncertainCancellationReplayWaitsForDurabilityConfirmation(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, 0)
	job := testJob()
	if _, _, err := o.SubmitOwnedDeterministic(job, "cancel-open-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	authorizer, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "open-token", Principal: Principal{ID: "open-user", TenantID: openReviewTenant, Repository: job.Repository, Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	principal := Principal{ID: "open-user", TenantID: openReviewTenant, Repository: job.Repository, Role: RoleOwner}
	o.store.syncDirectory = func(string) error { return errors.New("directory sync uncertain") }
	if _, err := o.cancelOwned(job.JobID, openReviewTenant, principal, authorizer); err == nil {
		t.Fatal("uncertain cancellation unexpectedly succeeded")
	}
	if _, duplicate, err := o.SubmitOwnedDeterministic(job, "cancel-open-key", openReviewTenant); err == nil || duplicate {
		t.Fatalf("unconfirmed cancellation replay was acknowledged: duplicate=%v err=%v", duplicate, err)
	}
	o.store.syncDirectory = syncDirectory
	result, duplicate, err := o.SubmitOwnedDeterministic(job, "cancel-open-key", openReviewTenant)
	if err != nil || !duplicate || result.Status != StateCancelled {
		t.Fatalf("confirmed cancellation replay = %#v duplicate=%v err=%v", result, duplicate, err)
	}
}

func TestRetainedContentCapacityEvictsTerminalRecords(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	o.maxRetainedContentBytes = 256
	first := testJob()
	first.Contents = []ReviewContentItem{{Path: "first.go", Content: strings.Repeat("a", 180)}}
	if _, _, err := o.Submit(first, "content-first"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(first.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(first.JobID, token); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	second.Contents = []ReviewContentItem{{Path: "second.go", Content: strings.Repeat("b", 180)}}
	if _, _, err := o.Submit(second, "content-second"); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Get(first.JobID); ok {
		t.Fatal("terminal record was not evicted to satisfy retained content capacity")
	}
	if _, ok := o.Get(second.JobID); !ok {
		t.Fatal("new admission missing after terminal eviction")
	}
}

func TestPublicContentPressureEvictsPublicBeforeAuthenticatedResults(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	o.maxRetainedContentBytes = 400
	authenticated := testJob()
	authenticated.Contents = []ReviewContentItem{{Path: "auth.go", Content: strings.Repeat("a", 100)}}
	if _, _, err := o.Submit(authenticated, "auth-content"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(authenticated.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(authenticated.JobID, token); err != nil {
		t.Fatal(err)
	}
	public := testJob()
	public.JobID = "open-0123456789abcdef01234567"
	public.Contents = []ReviewContentItem{{Path: "public.go", Content: strings.Repeat("b", 100)}}
	if _, _, err := o.SubmitOwnedDeterministic(public, "public-content-first", openReviewTenant, openReviewJobMetadata{}); err != nil {
		t.Fatal(err)
	}
	_, token, err = o.ClaimOwned(public.JobID, openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.CompleteOwned(public.JobID, openReviewTenant, token); err != nil {
		t.Fatal(err)
	}
	replacement := public
	replacement.JobID = "open-123456789abcdef012345678"
	replacement.Contents = []ReviewContentItem{{Path: "next.go", Content: strings.Repeat("c", 100)}}
	if _, _, err := o.SubmitOwnedDeterministic(replacement, "public-content-second", openReviewTenant, openReviewJobMetadata{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Get(authenticated.JobID); !ok {
		t.Fatal("public byte pressure evicted the authenticated result")
	}
	if _, ok := o.job(scopedJobID(public.JobID, openReviewTenant)); ok {
		t.Fatal("public byte pressure did not evict the older public result")
	}
}

func TestPublicContentCapacityReservesAuthenticatedHeadroom(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	o.maxRetainedContentBytes = 500
	public := testJob()
	public.JobID = "open-0123456789abcdef01234567"
	public.Contents = []ReviewContentItem{{Path: "public.go", Content: strings.Repeat("a", 360)}}
	if _, _, err := o.SubmitOwnedDeterministic(public, "public-reserve-first", openReviewTenant, openReviewJobMetadata{}); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "open-123456789abcdef012345678"
	second.Contents = []ReviewContentItem{{Path: "second.go", Content: strings.Repeat("b", 10)}}
	if _, _, err := o.SubmitOwnedDeterministic(second, "public-reserve-second", openReviewTenant, openReviewJobMetadata{}); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("second public admission error = %v", err)
	}
	authenticated := testJob()
	authenticated.Contents = []ReviewContentItem{{Path: "auth.go", Content: strings.Repeat("c", 10)}}
	if _, _, err := o.Submit(authenticated, "auth-reserve"); err != nil {
		t.Fatalf("authenticated admission did not use reserved headroom: %v", err)
	}
}

func TestRetainedContentCapacityRejectsWhenNoTerminalRecordCanBeEvicted(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	o.maxRetainedContentBytes = 170
	first := testJob()
	first.Contents = []ReviewContentItem{{Path: "first.go", Content: strings.Repeat("a", 100)}}
	if _, _, err := o.Submit(first, "content-first"); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	second.Contents = []ReviewContentItem{{Path: "second.go", Content: strings.Repeat("b", 100)}}
	if _, _, err := o.Submit(second, "content-second"); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("over-capacity queued admission error = %v", err)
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
	// The legacy orphan sidecar was removed by the schema-4 migration.
	if _, err := os.Stat(contentsPathFor(noContentsPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan legacy sidecar was not cleaned up on load: %v", err)
	}
}

func TestPersistentMigratesSchemaTwoContentsToIndependentEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	fingerprint := jobFingerprint(mustJobWithContents())
	snapshot := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + fingerprint + `","generation":1,"updated_at":"2026-12-09T00:00:00Z","has_contents":true}},"idempotency":{"k":"job-1"},"next_generation":2}`
	if err := os.WriteFile(path, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := `{"contents":{"job-1":[{"path":"main.go","content":"package main"}]}}`
	if err := os.WriteFile(contentsPathFor(path), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := NewPersistentOrchestrator(RetryPolicy{}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("schema-2 migration failed: %v", err)
	}
	stored, ok := o.job("job-1")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("schema-2 contents lost on migration: %#v ok=%v", stored.Contents, ok)
	}
	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(migrated), `"schema_version": 4`) {
		t.Fatalf("snapshot not migrated to schema 4: %s", migrated)
	}
	o.mu.RLock()
	admissionID := o.jobs["job-1"].admissionID
	o.mu.RUnlock()
	if data, err := os.ReadFile(o.store.contentsEntryPath("job-1", admissionID)); err != nil || !strings.Contains(string(data), "package main") {
		t.Fatalf("migrated independent entry missing excerpts: %v %s", err, data)
	}
	if _, err := os.Stat(contentsPathFor(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy monolithic sidecar survived migration: %v", err)
	}
}

func TestPersistentContentsDirectorySyncFailureRollsBackBeforeSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	contentsDir := contentsDirFor(path)
	contentsSyncFailed := false
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	o.store.syncDirectory = func(dir string) error {
		if dir == contentsDir && !contentsSyncFailed {
			contentsSyncFailed = true
			return errors.New("contents directory sync failed")
		}
		return syncDirectory(dir)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "replay-key"); err == nil {
		t.Fatal("submit unexpectedly succeeded when the contents directory sync failed")
	}
	if _, ok := o.Get(job.JobID); ok {
		t.Fatal("admission was retained after a pre-snapshot contents sync failure")
	}
	if _, duplicate, err := o.Submit(job, "replay-key"); err != nil || duplicate {
		t.Fatalf("retry after contents directory sync failure = duplicate %v err %v", duplicate, err)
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
	data := readAllContentsEntries(t, o.store)
	if !strings.Contains(data, "package corrected") || strings.Contains(data, "package main\"") {
		t.Fatalf("contents entries hold the wrong excerpts after retry: %s", data)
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
	data := readAllContentsEntries(t, o.store)
	if strings.Contains(data, "package main") {
		t.Fatalf("expired excerpts remained in the contents entries after the prune persist: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: 0, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := recovered.Get(job.JobID); ok {
		t.Fatal("expired job reappeared after restart")
	}
	data = readAllContentsEntries(t, recovered.store)
	if strings.Contains(data, "package main") {
		t.Fatalf("expired excerpts reappeared in the contents entries after restart: %s", data)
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
	if data := readAllContentsEntries(t, o.store); !strings.Contains(data, "package main") {
		t.Fatalf("pruned excerpts were removed before the snapshot removal was durable: %s", data)
	}
	o.store.syncDirectory = syncDirectory
	if _, duplicate, err := o.Submit(jobB, "b-key"); err != nil || !duplicate {
		t.Fatalf("replay of job B after the sync failure = duplicate %v err %v", duplicate, err)
	}
	if _, ok := o.Get(jobA.JobID); ok {
		t.Fatal("expired job A was retained after the successful persist")
	}
	if data := readAllContentsEntries(t, o.store); strings.Contains(data, "package main") {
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

func TestPersistentAdmissionWritesOnlyItsOwnContentsEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	jobA := mustJobWithContents()
	if _, _, err := o.Submit(jobA, "a-key"); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	admissionA := o.jobs[jobA.JobID].admissionID
	o.mu.RUnlock()
	entryA := o.store.contentsEntryPath(jobA.JobID, admissionA)
	beforeInfo, err := os.Stat(entryA)
	if err != nil {
		t.Fatal(err)
	}
	beforeData, err := os.ReadFile(entryA)
	if err != nil {
		t.Fatal(err)
	}

	jobB := mustJobWithContents()
	jobB.JobID = "job-b"
	jobB.Contents = []ReviewContentItem{{Path: "b.go", Content: "package b"}}
	if _, _, err := o.Submit(jobB, "b-key"); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(entryA)
	if err != nil {
		t.Fatal(err)
	}
	afterData, err := os.ReadFile(entryA)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) || string(beforeData) != string(afterData) {
		t.Fatal("admitting another job rewrote an existing excerpt entry")
	}
	if got := countContentsEntries(t, o.store); got != 2 {
		t.Fatalf("contents entry count after two admissions = %d, want 2", got)
	}

	if _, _, err := o.Claim(jobA.JobID); err != nil {
		t.Fatal(err)
	}
	claimInfo, err := os.Stat(entryA)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, claimInfo) {
		t.Fatal("a lifecycle-only claim rewrote an excerpt entry")
	}
	if _, err := os.Stat(o.store.contentsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy monolithic contents sidecar exists: %v", err)
	}
}

func TestPersistentCrashAfterContentsEntryBeforeSnapshotKeepsCommittedState(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	committed := testJob()
	committed.JobID = "committed-job"
	if _, _, err := o.Submit(committed, "committed-key"); err != nil {
		t.Fatal(err)
	}

	staged := mustJobWithContents()
	staged.JobID = "staged-job"
	staged.Contents = []ReviewContentItem{{Path: "staged.go", Content: "package staged"}}
	interrupted := false
	o.store.syncDirectory = func(dir string) error {
		if dir == o.store.contentsDir && !interrupted {
			interrupted = true
			return errors.New("crash after contents entry rename")
		}
		return syncDirectory(dir)
	}
	if _, _, err := o.Submit(staged, "staged-key"); err == nil {
		t.Fatal("staged submit unexpectedly succeeded when the contents directory sync failed")
	}
	if !interrupted {
		t.Fatal("contents directory sync hook never fired")
	}

	// Discard the orchestrator here: the snapshot on disk still names only
	// the committed job. The staged entry is an orphan and must not make
	// the unacknowledged submission visible after recovery.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected state after contents-entry crash: %v", err)
	}
	if _, ok := recovered.Get(committed.JobID); !ok {
		t.Fatal("committed job missing after restart")
	}
	if _, ok := recovered.Get(staged.JobID); ok {
		t.Fatal("unacknowledged staged job was present after restart")
	}
	if data := readAllContentsEntries(t, recovered.store); strings.Contains(data, "package staged") {
		t.Fatalf("orphaned staged excerpts were retained after restart: %s", data)
	}

	if _, _, err := recovered.Submit(staged, "staged-key"); err != nil {
		t.Fatalf("resubmit after crash recovery failed: %v", err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := restarted.job(staged.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package staged" {
		t.Fatalf("resubmitted excerpts missing after restart: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentReusedJobIDAfterExpiryGetsIndependentEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	original := mustJobWithContents()
	if _, _, err := o.Submit(original, "original-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(original.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(original.JobID, token); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	originalAdmission := o.jobs[original.JobID].admissionID
	o.mu.RUnlock()

	now = now.Add(2 * time.Hour)
	replacement := mustJobWithContents()
	replacement.Contents = []ReviewContentItem{{Path: "other.go", Content: "package other"}}
	if _, _, err := o.Submit(replacement, "replacement-key"); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	replacementAdmission := o.jobs[replacement.JobID].admissionID
	o.mu.RUnlock()
	if replacementAdmission == originalAdmission {
		t.Fatal("replacement reused the original admission ID")
	}
	if data := readAllContentsEntries(t, o.store); !strings.Contains(data, "package other") || strings.Contains(data, "package main\"") {
		t.Fatalf("contents entries after reuse = %s", data)
	}
	if len(o.store.contentsWritten) != 1 {
		t.Fatalf("unreferenced excerpt entries remained cached: %d", len(o.store.contentsWritten))
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := recovered.job(replacement.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Path != "other.go" || stored.Contents[0].Content != "package other" {
		t.Fatalf("recovered replacement excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentPlainReplacementAfterExpiryDropsOldExcerpts(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Retention: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	original := mustJobWithContents()
	if _, _, err := o.Submit(original, "original-key"); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.Claim(original.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(original.JobID, token); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2 * time.Hour)
	plain := testJob()
	if _, _, err := o.Submit(plain, "plain-key"); err != nil {
		t.Fatal(err)
	}
	if data := readAllContentsEntries(t, o.store); strings.Contains(data, "package main") {
		t.Fatalf("old excerpts survived a durable plain replacement: %s", data)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := recovered.job(plain.JobID)
	if !ok || len(stored.Contents) != 0 {
		t.Fatalf("plain replacement gained old excerpts after restart: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentSchema3RejectsMissingOrMismatchedContentsEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	newStoreWithContents := func(t *testing.T) (string, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		o, err := NewPersistentOrchestrator(RetryPolicy{}, path, options)
		if err != nil {
			t.Fatal(err)
		}
		job := mustJobWithContents()
		if _, _, err := o.Submit(job, "key"); err != nil {
			t.Fatal(err)
		}
		o.mu.RLock()
		admissionID := o.jobs[job.JobID].admissionID
		o.mu.RUnlock()
		return path, o.store.contentsEntryPath(job.JobID, admissionID)
	}

	missingPath, missingEntry := newStoreWithContents(t)
	if err := os.Remove(missingEntry); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, missingPath, options); err == nil {
		t.Fatal("recovery accepted a schema-4 record with a missing contents entry")
	}

	mismatchPath, mismatchEntry := newStoreWithContents(t)
	mismatched := `{"storage_id":"job-1","admission_id":1,"contents":[{"path":"main.go","content":"package other"}]}`
	if err := os.WriteFile(mismatchEntry, []byte(mismatched), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{}, mismatchPath, options); err == nil {
		t.Fatal("recovery accepted schema-4 excerpts that do not match the stored fingerprint")
	}
}

// --- Round-12 regression tests against the schema-4 entry design ---
//
// A concurrent commit landed an independent per-admission entry design
// (schema 4) while this round was being prepared. The tests below
// verify the remaining CodeRabbit scenarios against that design:
// cross-snapshot isolation, bounded entry names for oversized job
// IDs, recovery of .lifecycle- prefixed job IDs, and legacy-aggregate
// removal once every referenced entry is durable.

// Two stores with distinct snapshot paths in the same directory must
// not share an excerpt namespace: an empty second store's cleanup
// must not delete the first store's entries.
func TestPersistentDistinctSnapshotsDoNotDeleteEachOthersExcerpts(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	pathA := filepath.Join(dir, "state")
	job := mustJobWithContents()
	job.Contents = []ReviewContentItem{{Path: "a.go", Content: "package alphaunique"}}
	a, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, pathA, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Submit(job, "a-key"); err != nil {
		t.Fatal(err)
	}
	if a.store.contentsDir != contentsDirFor(pathA) {
		t.Fatalf("store A contentsDir = %q, want %q", a.store.contentsDir, contentsDirFor(pathA))
	}
	pathB := filepath.Join(dir, "state.json")
	b, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, pathB, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if a.store.contentsDir == b.store.contentsDir {
		t.Fatal("distinct snapshots share an excerpt directory")
	}
	other := testJob()
	other.JobID = "job-b"
	other.Contents = []ReviewContentItem{{Path: "b.go", Content: "package betaunique"}}
	if _, _, err := b.Submit(other, "b-key"); err != nil {
		t.Fatal(err)
	}
	if data := readAllContentsEntries(t, a.store); !strings.Contains(data, "package alphaunique") {
		t.Fatalf("store B deleted store A excerpts: %s", data)
	}
	recoveredA, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, pathA, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart of store A failed after store B persisted: %v", err)
	}
	stored, ok := recoveredA.job(job.JobID)
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package alphaunique" {
		t.Fatalf("recovered A excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

// An oversized job ID (whose escaped form would exceed the 255-byte
// component limit) must admit, persist, and recover without blocking
// later persists, and entry filenames must stay bounded.
func TestPersistentOversizedJobIDDoesNotBlockPersistence(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 100, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	longID := ".lifecycle-" + strings.Repeat("a", 260)
	job := mustJobWithContents()
	job.JobID = longID
	if _, _, err := o.Submit(job, "long-key"); err != nil {
		t.Fatalf("oversized job ID was rejected at admission: %v", err)
	}
	normal := mustJobWithContents()
	normal.JobID = "normal-job"
	normal.Contents = []ReviewContentItem{{Path: "n.go", Content: "package normalexcerpt"}}
	if _, _, err := o.Submit(normal, "normal-key"); err != nil {
		t.Fatalf("ordinary submit after oversized-ID job failed: %v", err)
	}
	scoped := mustJobWithContents()
	scoped.JobID = strings.Repeat("b", 250)
	scoped.Contents = []ReviewContentItem{{Path: "s.go", Content: "package scopedexcerpt"}}
	if _, _, err := o.SubmitOwned(scoped, "scoped-key", "tenant-a"); err != nil {
		t.Fatalf("tenant-scoped oversized job was rejected: %v", err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 100, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart after oversized-ID admissions failed: %v", err)
	}
	if stored, ok := recovered.job(longID); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("recovered long-ID excerpts = %#v, ok=%v", stored.Contents, ok)
	}
	if stored, ok := recovered.job("normal-job"); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package normalexcerpt" {
		t.Fatalf("recovered normal excerpts = %#v, ok=%v", stored.Contents, ok)
	}
	if stored, ok := recovered.job(scopedJobID(scoped.JobID, "tenant-a")); !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package scopedexcerpt" {
		t.Fatalf("recovered scoped excerpts = %#v, ok=%v", stored.Contents, ok)
	}
	entries, err := os.ReadDir(o.store.contentsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if len(e.Name()) > 255 {
			t.Fatalf("entry filename exceeds 255 bytes: %q (%d bytes)", e.Name(), len(e.Name()))
		}
	}
}

// A job ID beginning with ".lifecycle-" must survive a restart.
func TestPersistentLifecyclePrefixedJobIDRecovers(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job := mustJobWithContents()
	job.JobID = ".lifecycle-review"
	job.Contents = []ReviewContentItem{{Path: "r.go", Content: "package reviewexcerpt"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("restart rejected .lifecycle- job state: %v", err)
	}
	stored, ok := recovered.job(".lifecycle-review")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package reviewexcerpt" {
		t.Fatalf("recovered .lifecycle- job excerpts = %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentStartupCleanupWaitsForSnapshotDirectorySync(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, options)
	if err != nil {
		t.Fatal(err)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "sync-key"); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(o.store.contentsDir, "orphan.json")
	if err := os.WriteFile(orphan, []byte(`{"orphan":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store := &fileLifecycleStore{
		path:         path,
		contentsPath: contentsPathFor(path),
		contentsDir:  contentsDirFor(path),
		options:      options,
		syncDirectory: func(dir string) error {
			if dir == filepath.Dir(path) {
				return errors.New("snapshot directory sync failed")
			}
			return syncDirectory(dir)
		},
	}
	restarted := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	restarted.store = store
	if err := store.load(restarted); err != nil {
		t.Fatalf("startup failed when orphan cleanup was skipped: %v", err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("orphan was removed before the snapshot directory sync: %v", err)
	}
	if stored, ok := restarted.job(job.JobID); !ok || len(stored.Contents) != 1 {
		t.Fatalf("referenced job did not recover: %#v, ok=%v", stored.Contents, ok)
	}
}

// runUnprivilegedWhenRoot reports whether the caller may run a test body that
// relies on file permissions denying write access. The kernel ignores those
// bits for root, so when the suite runs as uid 0 the test is re-executed once
// in a child process that switches to an unprivileged id at exec time; the
// parent only relays the child's result and returns false.
func runUnprivilegedWhenRoot(t *testing.T) bool {
	t.Helper()
	if os.Geteuid() != 0 {
		return true
	}
	if os.Getenv("VERIFORGE_TEST_UNPRIVILEGED_CHILD") == "1" {
		t.Fatalf("re-executed child for %s still runs as uid 0", t.Name())
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the test binary: %v", err)
	}
	dir, err := os.MkdirTemp("", "veriforge-unprivileged-")
	if err != nil {
		t.Fatalf("stage the unprivileged rerun: %v", err)
	}
	defer os.RemoveAll(dir)
	// The child only has to traverse dir to reach the binary, so it stays
	// root-owned and writable by root alone; another local user must not be
	// able to plant an entry where the parent writes test.bin below.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("stage the unprivileged rerun: %v", err)
	}
	// go test keeps the binary in a root-owned 0700 directory, so the child
	// gets its own copy that it is allowed to execute.
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read the test binary: %v", err)
	}
	child := filepath.Join(dir, "test.bin")
	if err := os.WriteFile(child, binary, 0o755); err != nil {
		t.Fatalf("stage the unprivileged rerun: %v", err)
	}
	// The child's working directory and TMPDIR, which carries its t.TempDir(),
	// belong to it and sit outside the directory the root parent writes into.
	tmpDir := filepath.Join(dir, "tmp")
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		t.Fatalf("stage the unprivileged rerun: %v", err)
	}
	if err := os.Chown(tmpDir, 65534, 65534); err != nil {
		t.Fatalf("stage the unprivileged rerun: %v", err)
	}

	cmd := exec.Command(child, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1")
	cmd.Dir = tmpDir
	cmd.Env = append(os.Environ(), "VERIFORGE_TEST_UNPRIVILEGED_CHILD=1", "TMPDIR="+tmpDir)
	// 65534 is the "nobody" account, present on every Linux distribution.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 65534, Gid: 65534},
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("unprivileged rerun of %s failed: %v\n%s", t.Name(), err, output)
	}
	t.Logf("passed as uid 65534 in a re-executed child process")
	return false
}

func TestPersistentStartupIgnoresUnremovableOrphan(t *testing.T) {
	if !runUnprivilegedWhenRoot(t) {
		return
	}
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, options)
	if err != nil {
		t.Fatal(err)
	}
	job := mustJobWithContents()
	if _, _, err := o.Submit(job, "orphan-key"); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(o.store.contentsDir, "orphan.json")
	if err := os.WriteFile(orphan, []byte(`{"orphan":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store := &fileLifecycleStore{path: filepath.Clean(path), contentsPath: contentsPathFor(path), contentsDir: contentsDirFor(path), options: options}
	refused := false
	store.removeFile = func(name string) error {
		if name == orphan {
			refused = true
			return errors.New("injected unremovable unreferenced entry")
		}
		return os.Remove(name)
	}
	restarted := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	restarted.store = store
	if err := store.load(restarted); err != nil {
		t.Fatalf("startup failed on an unremovable unreferenced entry: %v", err)
	}
	if !refused {
		t.Fatal("test did not inject the unreferenced entry removal failure")
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("unremovable orphan disappeared unexpectedly: %v", err)
	}
	if stored, ok := restarted.job(job.JobID); !ok || len(stored.Contents) != 1 {
		t.Fatalf("referenced job did not recover: %#v, ok=%v", stored.Contents, ok)
	}
}

func TestPersistentCleanupDoesNotRemoveSnapshotNamedLikeLegacySidecar(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "queue.json")
	otherPath := contentsPathFor(firstPath)
	other, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, otherPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	otherJob := testJob()
	otherJob.JobID = "other-store-job"
	if _, _, err := other.Submit(otherJob, "other-key"); err != nil {
		t.Fatal(err)
	}

	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, firstPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	firstJob := testJob()
	firstJob.JobID = "first-store-job"
	if _, _, err := first.Submit(firstJob, "first-key"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("cleanup removed another store snapshot: %v", err)
	}
	recoveredOther, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, otherPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("other store snapshot did not load: %v", err)
	}
	if result, ok := recoveredOther.Get(otherJob.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("other store job missing after cleanup: %#v, ok=%v", result, ok)
	}
}

func TestPersistentEmptyStoreDoesNotRemoveOtherSchemaTwoSidecar(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	emptyPath := filepath.Join(dir, "state")
	schemaTwoPath := filepath.Join(dir, "state.json")
	sidecarPath := contentsPathFor(emptyPath)
	if sidecarPath != contentsPathFor(schemaTwoPath) {
		t.Fatal("test paths do not share the legacy sidecar name")
	}
	job := mustJobWithContents()
	snapshot := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + jobFingerprint(job) + `","generation":1,"updated_at":"2026-12-09T00:00:00Z","has_contents":true}},"idempotency":{"k":"job-1"},"next_generation":2}`
	if err := os.WriteFile(schemaTwoPath, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := `{"contents":{"job-1":[{"path":"main.go","content":"package main"}]}}`
	if err := os.WriteFile(sidecarPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, emptyPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sidecarPath); err != nil {
		t.Fatalf("empty store removed another store schema-2 sidecar: %v", err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, schemaTwoPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("schema-2 store did not load after empty store cleanup: %v", err)
	}
	stored, ok := recovered.job("job-1")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("schema-2 excerpts missing after empty store cleanup: %#v ok=%v", stored.Contents, ok)
	}
}

func TestPersistentCleanupDoesNotRemoveLegacySidecarReplacedAfterFailure(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "queue.json")
	otherPath := contentsPathFor(firstPath)
	firstJob := testJob()
	firstSnapshot := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + jobFingerprint(firstJob) + `","generation":1,"updated_at":"2026-12-09T00:00:00Z"}},"idempotency":{"first-key":"job-1"},"next_generation":2}`
	if err := os.WriteFile(firstPath, []byte(firstSnapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte(`{"contents":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	store := &fileLifecycleStore{path: filepath.Clean(firstPath), contentsPath: contentsPathFor(firstPath), contentsDir: contentsDirFor(firstPath), options: options}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	o.store = store
	removeFailed := false
	store.removeFile = func(path string) error {
		if path == otherPath && !removeFailed {
			removeFailed = true
			return errors.New("injected legacy sidecar removal failure")
		}
		return os.Remove(path)
	}
	if err := store.load(o); err != nil {
		t.Fatalf("schema-2 migration failed: %v", err)
	}
	if !removeFailed {
		t.Fatal("test did not inject the legacy sidecar removal failure")
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("legacy sidecar should survive the injected cleanup failure: %v", err)
	}

	sourcePath := filepath.Join(t.TempDir(), "replacement.json")
	other, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, sourcePath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	otherJob := testJob()
	otherJob.JobID = "other-store-job"
	if _, _, err := other.Submit(otherJob, "other-key"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(sourcePath, otherPath); err != nil {
		t.Fatalf("replace legacy sidecar with another store snapshot: %v", err)
	}

	firstStoreJob := testJob()
	firstStoreJob.JobID = "first-store-job"
	if _, _, err := o.Submit(firstStoreJob, "first-store-key"); err != nil {
		t.Fatalf("cleanup retry submission failed: %v", err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("cleanup retry removed the replacement snapshot: %v", err)
	}
	recoveredOther, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, otherPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("replacement snapshot did not load after cleanup retry: %v", err)
	}
	if result, ok := recoveredOther.Get(otherJob.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("replacement snapshot job missing after cleanup retry: %#v, ok=%v", result, ok)
	}
}

func TestPersistentSchemaTwoMigrationDoesNotRemoveSnapshotNamedLikeLegacySidecar(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "queue.json")
	otherPath := contentsPathFor(firstPath)
	other, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, otherPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	otherJob := testJob()
	otherJob.JobID = "other-store-job"
	if _, _, err := other.Submit(otherJob, "other-key"); err != nil {
		t.Fatal(err)
	}

	firstJob := testJob()
	firstSnapshot := `{"schema_version":2,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"queued","attempts":0,"fingerprint":"` + jobFingerprint(firstJob) + `","generation":1,"updated_at":"2026-12-09T00:00:00Z"}},"idempotency":{"first-key":"job-1"},"next_generation":2}`
	if err := os.WriteFile(firstPath, []byte(firstSnapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, firstPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}); err != nil {
		t.Fatalf("schema-2 migration failed beside another store snapshot: %v", err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("schema-2 migration removed another store snapshot: %v", err)
	}
	recoveredOther, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, otherPath, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("other store snapshot did not load after schema-2 migration: %v", err)
	}
	if result, ok := recoveredOther.Get(otherJob.JobID); !ok || result.Status != StateQueued {
		t.Fatalf("other store job missing after schema-2 migration: %#v, ok=%v", result, ok)
	}
}

func TestRetainedContentCapacityIncludesOpenWarnings(t *testing.T) {
	job := testJob()
	metadata := &openReviewJobMetadata{Warnings: []string{strings.Repeat("w", 128)}}
	base := reviewJobRetainedBytes(job, nil)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	o.maxRetainedContentBytes = base + 127
	if err := o.admissionCapacityLocked("tenant", job, metadata); err == nil {
		t.Fatal("warning-heavy admission was not counted against retained content capacity")
	}
	o.maxRetainedContentBytes = base + 128
	if err := o.admissionCapacityLocked("tenant", job, metadata); err != nil {
		t.Fatalf("warning-sized admission was rejected within capacity: %v", err)
	}
}

// --- Finding: the lifecycle snapshot keeps the unmappable-line markers ---

func TestLifecycleSnapshotKeepsUnmappableFindingIndexesAcrossRestart(t *testing.T) {
	// A completed job's findings carry in-memory unmappable-line markers
	// the chunk remapper set (ReviewFinding.lineUnmappable). The flag is
	// unexported and never serialized with the finding, so a restart
	// between the completion persistence and the terminal archive write
	// would drop every marker: the recording's comparison re-applies none
	// of them and the archive copy loses them. The snapshot carries the
	// affected indexes instead, and load restores the flags, keeping the
	// markers through recovery.
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	record := &reviewRecord{job: job, findings: []ReviewFinding{{Severity: "low", File: "tool/main.go", Line: 0, Title: "phantom tail", lineUnmappable: true}}, state: StateCompleted, createdAt: now, updatedAt: now, fingerprint: jobFingerprint(job), admissionID: 1}
	o.jobs[job.JobID] = record
	o.owners[job.JobID] = openReviewTenant
	if err := o.store.writeSnapshotLocked(o); err != nil {
		t.Fatal(err)
	}

	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	snapshots := recovered.terminalSnapshotsForTenant(openReviewTenant)
	if len(snapshots) != 1 {
		t.Fatalf("terminal snapshots = %d; want 1", len(snapshots))
	}
	findings := snapshots[0].result.Findings
	if len(findings) != 1 || !findings[0].lineUnmappable {
		t.Fatalf("restored findings = %#v; want the unmappable line kept through recovery", findings)
	}
}

func writeTestLifecycleSnapshot(t *testing.T, path string, snapshot persistedLifecycle) {
	t.Helper()
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatalf("marshal lifecycle snapshot: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write lifecycle snapshot: %v", err)
	}
}

func TestLifecycleSnapshotSanitizesUnknownBugBankEntries(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	baseFinding := ReviewFinding{
		Severity: "high",
		File:     "handler.go",
		Line:     42,
		Title:    "unchecked error return",
		Evidence: "_, _ = store.Save(ctx, item)",
	}
	goEntry := BugBankInjectedEntry{
		ID:         "pb-go-unchecked-err",
		Class:      "unchecked-error",
		Language:   "Go",
		Similarity: 0.72,
	}
	mdEntry := BugBankInjectedEntry{
		ID:         "pb-md-webhook-tenant-identity",
		Class:      "docs-missing-webhook-tenant-identity",
		Language:   "Markdown",
		Similarity: 0.68,
	}
	cssEntry := BugBankInjectedEntry{
		ID:         "pb-css-focus-outline-suppressed",
		Class:      "css-focus-outline-removed-without-fallback",
		Language:   "CSS",
		Similarity: 0.61,
	}
	unknownEntry := BugBankInjectedEntry{
		ID:         "pb-cobol-future-entry",
		Class:      "cobol-fixed-width-overflow",
		Language:   "Cobol",
		Similarity: 0.81,
	}

	t.Run("drops unknown language and keeps supported Go entry", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		job := testJob()
		writeTestLifecycleSnapshot(t, path, persistedLifecycle{
			SchemaVersion: lifecycleSchemaVersion,
			Jobs: map[string]*reviewRecordDTO{
				job.JobID: {
					Job: job,
					OpenInput: &openReviewJobMetadata{
						Warnings:          []string{"preserved warning"},
						CitationsRun:      true,
						CitationsVerified: 1,
						CitationsDropped:  0,
						BugBank: &BugBankMetadata{
							Assisted: true,
							Entries:  []BugBankInjectedEntry{unknownEntry, goEntry},
						},
					},
					Findings:    []ReviewFinding{baseFinding},
					State:       StateCompleted,
					Fingerprint: jobFingerprint(job),
					Generation:  1,
					AdmissionID: 1,
					CreatedAt:   now,
					UpdatedAt:   now,
				},
			},
			Idempotency:    map[string]string{},
			NextGeneration: 2,
			NextAdmission:  2,
		})

		recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("load snapshot with unknown+Go bug_bank entries failed: %v", err)
		}
		res, ok := recovered.Get(job.JobID)
		if !ok || res.Status != StateCompleted {
			t.Fatalf("recovered result = %#v, ok=%v; want completed", res, ok)
		}
		if len(res.Findings) != 1 || res.Findings[0] != baseFinding {
			t.Fatalf("recovered findings = %#v, want [%#v]", res.Findings, baseFinding)
		}
		if res.BugBank == nil || !res.BugBank.Assisted || len(res.BugBank.Entries) != 1 || res.BugBank.Entries[0] != goEntry {
			t.Fatalf("recovered bug_bank = %#v, want Assisted=true with only [%#v]", res.BugBank, goEntry)
		}
		meta, ok := recovered.openInputMetadata(job.JobID)
		if !ok || len(meta.Warnings) != 1 || meta.Warnings[0] != "preserved warning" || !meta.CitationsRun || meta.CitationsVerified != 1 {
			t.Fatalf("recovered openInput metadata = %#v, ok=%v; want warnings and citations intact", meta, ok)
		}
	})

	t.Run("keeps supported Markdown, CSS, and Go entries intact", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		job := testJob()
		writeTestLifecycleSnapshot(t, path, persistedLifecycle{
			SchemaVersion: lifecycleSchemaVersion,
			Jobs: map[string]*reviewRecordDTO{
				job.JobID: {
					Job: job,
					OpenInput: &openReviewJobMetadata{
						BugBank: &BugBankMetadata{
							Assisted: true,
							Entries:  []BugBankInjectedEntry{mdEntry, cssEntry, goEntry},
						},
					},
					Findings:    []ReviewFinding{baseFinding},
					State:       StateCompleted,
					Fingerprint: jobFingerprint(job),
					Generation:  1,
					AdmissionID: 1,
					CreatedAt:   now,
					UpdatedAt:   now,
				},
			},
			Idempotency:    map[string]string{},
			NextGeneration: 2,
			NextAdmission:  2,
		})

		recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("load snapshot with Markdown+CSS+Go bug_bank entries failed: %v", err)
		}
		res, ok := recovered.Get(job.JobID)
		if !ok || res.BugBank == nil || !res.BugBank.Assisted || len(res.BugBank.Entries) != 3 {
			t.Fatalf("recovered bug_bank = %#v, ok=%v; want Markdown, CSS, and Go kept", res.BugBank, ok)
		}
		if res.BugBank.Entries[0] != mdEntry || res.BugBank.Entries[1] != cssEntry || res.BugBank.Entries[2] != goEntry {
			t.Fatalf("recovered bug_bank entries = %#v, want [%#v %#v %#v]", res.BugBank.Entries, mdEntry, cssEntry, goEntry)
		}
	})

	t.Run("clears bug_bank when only unknown-language or invalid entries remain", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		job := testJob()
		verified := 1
		dropped := 0
		coverage := &openReviewCoverage{
			ChunksTotal:       2,
			ChunksReviewed:    2,
			FilesTotal:        1,
			FilesReviewed:     1,
			Complete:          true,
			CitationsVerified: &verified,
			CitationsDropped:  &dropped,
		}
		badSimEntry := BugBankInjectedEntry{
			ID:         "pb-go-bad-sim",
			Class:      "bad-sim",
			Language:   "Go",
			Similarity: 1.5,
		}
		writeTestLifecycleSnapshot(t, path, persistedLifecycle{
			SchemaVersion: lifecycleSchemaVersion,
			Jobs: map[string]*reviewRecordDTO{
				job.JobID: {
					Job: job,
					OpenInput: &openReviewJobMetadata{
						Truncated:         true,
						Warnings:          []string{"keep this warning"},
						Coverage:          coverage,
						CitationsRun:      true,
						CitationsVerified: 1,
						CitationsDropped:  0,
						BugBank: &BugBankMetadata{
							Assisted: true,
							Entries:  []BugBankInjectedEntry{unknownEntry, badSimEntry},
						},
					},
					Findings:    []ReviewFinding{baseFinding},
					State:       StateCompleted,
					Fingerprint: jobFingerprint(job),
					Generation:  1,
					AdmissionID: 1,
					CreatedAt:   now,
					UpdatedAt:   now,
				},
			},
			Idempotency:    map[string]string{},
			NextGeneration: 2,
			NextAdmission:  2,
		})

		recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("load snapshot with only unknown-language bug_bank entries failed: %v", err)
		}
		res, ok := recovered.Get(job.JobID)
		if !ok || res.Status != StateCompleted {
			t.Fatalf("recovered result = %#v, ok=%v; want completed", res, ok)
		}
		if len(res.Findings) != 1 || res.Findings[0] != baseFinding {
			t.Fatalf("recovered findings = %#v, want [%#v]", res.Findings, baseFinding)
		}
		if res.BugBank != nil {
			t.Fatalf("recovered result bug_bank = %#v, want nil", res.BugBank)
		}
		meta, ok := recovered.openInputMetadata(job.JobID)
		if !ok {
			t.Fatal("recovered openInput metadata missing")
		}
		if meta.BugBank != nil {
			t.Fatalf("recovered openInput bug_bank = %#v, want nil", meta.BugBank)
		}
		if !meta.Truncated || len(meta.Warnings) != 1 || meta.Warnings[0] != "keep this warning" || meta.Coverage == nil || meta.Coverage.ChunksTotal != 2 || !meta.CitationsRun || meta.CitationsVerified != 1 {
			t.Fatalf("recovered openInput non-bug_bank metadata damaged: %#v", meta)
		}
	})

	t.Run("caps excess valid entries on load while keeping validateBugBankMetadata strict", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lifecycle.json")
		job := testJob()
		many := make([]BugBankInjectedEntry, bugbank.MaxInjectedEntries+2)
		for i := range many {
			many[i] = BugBankInjectedEntry{
				ID:         fmt.Sprintf("pb-go-entry-%d", i),
				Class:      fmt.Sprintf("class-%d", i),
				Language:   "Go",
				Similarity: 0.9 - float64(i)*0.05,
			}
		}
		// validateBugBankMetadata itself must remain strict for freshly produced metadata.
		if err := validateBugBankMetadata(&BugBankMetadata{Assisted: true, Entries: many}); err == nil {
			t.Fatal("validateBugBankMetadata accepted entries exceeding MaxInjectedEntries")
		}
		if err := validateBugBankMetadata(&BugBankMetadata{Assisted: true, Entries: []BugBankInjectedEntry{unknownEntry}}); err == nil {
			t.Fatal("validateBugBankMetadata accepted unknown language Cobol")
		}

		writeTestLifecycleSnapshot(t, path, persistedLifecycle{
			SchemaVersion: lifecycleSchemaVersion,
			Jobs: map[string]*reviewRecordDTO{
				job.JobID: {
					Job: job,
					OpenInput: &openReviewJobMetadata{
						BugBank: &BugBankMetadata{
							Assisted: true,
							Entries:  many,
						},
					},
					State:       StateCompleted,
					Fingerprint: jobFingerprint(job),
					Generation:  1,
					AdmissionID: 1,
					CreatedAt:   now,
					UpdatedAt:   now,
				},
			},
			Idempotency:    map[string]string{},
			NextGeneration: 2,
			NextAdmission:  2,
		})

		recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("load snapshot with excess valid bug_bank entries failed: %v", err)
		}
		res, ok := recovered.Get(job.JobID)
		if !ok || res.BugBank == nil || !res.BugBank.Assisted || len(res.BugBank.Entries) != bugbank.MaxInjectedEntries {
			t.Fatalf("recovered bug_bank = %#v, ok=%v; want Assisted with %d entries", res.BugBank, ok, bugbank.MaxInjectedEntries)
		}
	})

	t.Run("keeps strict validation for non-bug_bank metadata", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			openInput *openReviewJobMetadata
		}{
			{
				name: "negative citations",
				openInput: &openReviewJobMetadata{
					CitationsDropped: -1,
					BugBank:          &BugBankMetadata{Assisted: true, Entries: []BugBankInjectedEntry{unknownEntry}},
				},
			},
			{
				name: "invalid coverage",
				openInput: &openReviewJobMetadata{
					Coverage: &openReviewCoverage{ChunksTotal: 1, ChunksReviewed: 2},
					BugBank:  &BugBankMetadata{Assisted: true, Entries: []BugBankInjectedEntry{unknownEntry}},
				},
			},
			{
				name: "too many warnings",
				openInput: &openReviewJobMetadata{
					Warnings: make([]string, maxOpenInputWarnings+1),
					BugBank:  &BugBankMetadata{Assisted: true, Entries: []BugBankInjectedEntry{unknownEntry}},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "lifecycle.json")
				job := testJob()
				writeTestLifecycleSnapshot(t, path, persistedLifecycle{
					SchemaVersion: lifecycleSchemaVersion,
					Jobs: map[string]*reviewRecordDTO{
						job.JobID: {
							Job:         job,
							OpenInput:   tc.openInput,
							State:       StateCompleted,
							Fingerprint: jobFingerprint(job),
							Generation:  1,
							AdmissionID: 1,
							CreatedAt:   now,
							UpdatedAt:   now,
						},
					},
					Idempotency:    map[string]string{},
					NextGeneration: 2,
					NextAdmission:  2,
				})
				if _, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 2}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}); err == nil {
					t.Fatalf("expected snapshot load to fail for %s", tc.name)
				}
			})
		}
	})
}

// Regression: staging/production compose mounts the eval dataset directory
// but never set VERIFORGE_PLATFORM_STATE_PATH, so the platform silently ran
// the in-memory orchestrator. Every container recreate (wave deploys) wiped
// submitted jobs and poll returned 404 job_not_found for IDs submit had
// just returned. With the dataset dir set, the lifecycle must default to a
// durable state file inside it and survive a restart.
func TestOrchestratorFromEnvDefaultsToDurableStateInDatasetDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VERIFORGE_PLATFORM_STATE_PATH", "")
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", dir)
	t.Setenv("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES", "")
	t.Setenv("VERIFORGE_PLATFORM_MAX_JOBS", "")
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "")

	first, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if first.store == nil {
		t.Fatal("orchestrator is in-memory despite dataset dir; submitted jobs would 404 after recreate")
	}
	if _, _, err := first.Submit(testJob(), "request-restart"); err != nil {
		t.Fatal(err)
	}

	restarted, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	result, ok := restarted.Get("job-1")
	if !ok {
		t.Fatal("submitted job not found after restart")
	}
	if result.Status != StateQueued {
		t.Fatalf("recovered status = %s, want queued", result.Status)
	}
}

// Regression (2026-12-19 production outage): open diff reviews carry a
// DiffContext (and GitHub jobs carry ContextFiles), both covered by the
// job fingerprint but stripped from the snapshot job. Persisting only
// Contents made every such record fail fingerprint validation on the
// next restart, downing the platform. The content entry must round-trip
// all three excerpt fields, and a terminal record that still mismatches
// (written before the fix) must be dropped instead of failing load.
func TestPersistentRecoveryRestoresDiffContextAndContextFiles(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	options := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	o, err := NewPersistentOrchestrator(RetryPolicy{}, path, options)
	if err != nil {
		t.Fatal(err)
	}
	job := mustJobWithContents()
	job.ContextFiles = ReviewContents{{Path: "ctx.go", Content: "package ctx"}}
	job.DiffContext = "diff --git a/main.go b/main.go\n@@ -1 +1 @@\n-old\n+new\n"
	if _, _, err := o.Submit(job, "diff-context-key"); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewPersistentOrchestrator(RetryPolicy{}, path, options)
	if err != nil {
		t.Fatalf("restart with DiffContext/ContextFiles job failed: %v", err)
	}
	stored, ok := restarted.job(job.JobID)
	if !ok {
		t.Fatal("job lost on restart")
	}
	if stored.DiffContext != job.DiffContext {
		t.Fatalf("DiffContext lost on restart: %q", stored.DiffContext)
	}
	if len(stored.ContextFiles) != 1 || stored.ContextFiles[0].Path != "ctx.go" {
		t.Fatalf("ContextFiles lost on restart: %#v", stored.ContextFiles)
	}
	if _, duplicate, err := restarted.Submit(job, "diff-context-key"); err != nil || !duplicate {
		t.Fatalf("idempotent replay after restart: duplicate=%v err=%v", duplicate, err)
	}
}

func TestPersistentRecoveryDropsTerminalFingerprintMismatch(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	// Completed record whose stored excerpts cannot reproduce the
	// fingerprint (pre-fix DiffContext strip). Load must drop only this
	// record, not fail.
	snapshot := `{"schema_version":4,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},"state":"completed","attempts":1,"fingerprint":"` + jobFingerprint(mustJobWithContents()) + `","generation":1,"admission_id":7,"updated_at":"2026-12-19T00:00:00Z","has_contents":true}},"idempotency":{"k":"job-1"},"next_generation":2,"next_admission":8}`
	if err := os.WriteFile(path, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &fileLifecycleStore{path: path, contentsPath: contentsPathFor(path), contentsDir: contentsDirFor(path)}
	if err := os.MkdirAll(store.contentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := `{"storage_id":"job-1","admission_id":7,"contents":[{"path":"main.go","content":"package other"}]}`
	if err := os.WriteFile(store.contentsEntryPath("job-1", 7), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("terminal fingerprint mismatch failed load: %v", err)
	}
	if _, ok := recovered.job("job-1"); ok {
		t.Fatal("terminal fingerprint-mismatched record was restored")
	}
}
