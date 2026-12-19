package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Safe storage defaults: durable retention is ON (24h) unless the operator
// explicitly disables it, and the job/content caps parse with their
// documented defaults.
func TestOrchestratorFromEnvStorageDefaults(t *testing.T) {
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", "")
	t.Setenv("VERIFORGE_PLATFORM_STATE_PATH", filepath.Join(t.TempDir(), "lifecycle.json"))
	t.Setenv("VERIFORGE_PLATFORM_MAX_JOBS", "")
	t.Setenv("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES", "")
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "")

	o, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if o.store == nil {
		t.Fatal("expected durable orchestrator")
	}
	if o.store.options.Retention != defaultDurableRetention {
		t.Fatalf("default retention = %s, want %s", o.store.options.Retention, defaultDurableRetention)
	}
	if o.store.options.MaxJobs != defaultDurableMaxJobs {
		t.Fatalf("default max jobs = %d, want %d", o.store.options.MaxJobs, defaultDurableMaxJobs)
	}
	if o.maxRetainedContentBytes != defaultMaxRetainedContentBytes {
		t.Fatalf("default max content bytes = %d, want %d", o.maxRetainedContentBytes, defaultMaxRetainedContentBytes)
	}
	status := o.storageStatus()
	if !status.Durable || status.Retention != "24h0m0s" || status.MaxJobs != defaultDurableMaxJobs || status.MaxContentBytes != defaultMaxRetainedContentBytes {
		t.Fatalf("unexpected storage status: %+v", status)
	}

	// Explicit 0 is the documented opt-out that disables cleanup.
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "0")
	disabled, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if disabled.store.options.Retention != 0 {
		t.Fatalf("explicit 0 retention = %s, want disabled", disabled.store.options.Retention)
	}

	// Explicit overrides win over the defaults.
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "168h")
	t.Setenv("VERIFORGE_PLATFORM_MAX_JOBS", "42")
	t.Setenv("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES", "1048576")
	custom, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if custom.store.options.Retention != 168*time.Hour || custom.store.options.MaxJobs != 42 || custom.maxRetainedContentBytes != 1048576 {
		t.Fatalf("overrides not applied: retention=%s maxJobs=%d maxBytes=%d", custom.store.options.Retention, custom.store.options.MaxJobs, custom.maxRetainedContentBytes)
	}

	// Invalid values still fail closed at startup.
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "-1h")
	if _, err := orchestratorFromEnv(); err == nil {
		t.Fatal("negative retention accepted")
	}
	t.Setenv("VERIFORGE_PLATFORM_RETENTION", "24h")
	t.Setenv("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES", "0")
	if _, err := orchestratorFromEnv(); err == nil {
		t.Fatal("zero max content bytes accepted")
	}
}

func completeJob(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	_, token, err := o.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Complete(id, token); err != nil {
		t.Fatal(err)
	}
}

// Retention prunes expired terminal records but never queued/running work,
// however old it is.
func TestDurableRetentionPrunesTerminalPreservesActive(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 10, defaultDurableRetention)

	done := testJob()
	if _, _, err := o.Submit(done, "done-key"); err != nil {
		t.Fatal(err)
	}
	completeJob(t, o, done.JobID)

	running := testJob()
	running.JobID = "job-running"
	if _, _, err := o.Submit(running, "running-key"); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(running.JobID, StateRunning); err != nil {
		t.Fatal(err)
	}

	queued := testJob()
	queued.JobID = "job-queued"
	if _, _, err := o.Submit(queued, "queued-key"); err != nil {
		t.Fatal(err)
	}

	now = now.Add(defaultDurableRetention + time.Hour)
	if _, ok := o.Get(done.JobID); ok {
		t.Fatal("expired terminal record was not pruned")
	}
	if _, ok := o.Get(running.JobID); !ok {
		t.Fatal("retention pruned a running job")
	}
	if _, ok := o.Get(queued.JobID); !ok {
		t.Fatal("retention pruned a queued job")
	}
}

// Prune-before-reject in durable mode: at the job cap, admission evicts
// the oldest terminal record first, preserves active work, and the
// eviction survives a restart.
func TestDurableCapacityEvictsOldestTerminalFirst(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	options := PersistenceOptions{MaxJobs: 3, Retention: 0, Now: func() time.Time { return now }}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, options)
	if err != nil {
		t.Fatal(err)
	}

	oldest := testJob()
	if _, _, err := o.Submit(oldest, "oldest-key"); err != nil {
		t.Fatal(err)
	}
	completeJob(t, o, oldest.JobID)

	now = now.Add(time.Minute)
	newer := testJob()
	newer.JobID = "job-newer"
	if _, _, err := o.Submit(newer, "newer-key"); err != nil {
		t.Fatal(err)
	}
	completeJob(t, o, newer.JobID)

	now = now.Add(time.Minute)
	active := testJob()
	active.JobID = "job-active"
	if _, _, err := o.Submit(active, "active-key"); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(active.JobID, StateRunning); err != nil {
		t.Fatal(err)
	}

	// Store is at the 3-job cap; the next admission must evict only the
	// oldest terminal record instead of being rejected.
	now = now.Add(time.Minute)
	replacement := testJob()
	replacement.JobID = "job-replacement"
	if _, _, err := o.Submit(replacement, "replacement-key"); err != nil {
		t.Fatalf("durable admission at cap was rejected instead of evicting: %v", err)
	}
	if _, ok := o.Get(oldest.JobID); ok {
		t.Fatal("oldest terminal record was not evicted first")
	}
	if _, ok := o.Get(newer.JobID); !ok {
		t.Fatal("newer terminal record was evicted before the oldest")
	}
	if _, ok := o.Get(active.JobID); !ok {
		t.Fatal("capacity eviction removed a running job")
	}
	if _, ok := o.Get(replacement.JobID); !ok {
		t.Fatal("replacement admission missing after eviction")
	}

	restarted, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.Get(oldest.JobID); ok {
		t.Fatal("evicted record reappeared after restart")
	}
	if _, ok := restarted.Get(replacement.JobID); !ok {
		t.Fatal("replacement record lost after restart")
	}
}

// Content-byte pressure in durable mode also evicts terminal records
// before rejecting (the ~8 MiB job filling the 128 MiB budget case).
func TestDurableContentCapacityEvictsTerminalBeforeReject(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 100, 0)
	o.maxRetainedContentBytes = 256

	first := testJob()
	first.Contents = []ReviewContentItem{{Path: "first.go", Content: strings.Repeat("a", 180)}}
	if _, _, err := o.Submit(first, "content-first"); err != nil {
		t.Fatal(err)
	}
	completeJob(t, o, first.JobID)

	second := testJob()
	second.JobID = "job-2"
	second.Contents = []ReviewContentItem{{Path: "second.go", Content: strings.Repeat("b", 180)}}
	if _, _, err := o.Submit(second, "content-second"); err != nil {
		t.Fatalf("durable content-cap admission rejected instead of evicting: %v", err)
	}
	if _, ok := o.Get(first.JobID); ok {
		t.Fatal("terminal record was not evicted to satisfy durable content capacity")
	}
	if _, ok := o.Get(second.JobID); !ok {
		t.Fatal("new admission missing after durable terminal eviction")
	}
}

// When only active work remains, admission is refused with an honest
// capacity error that tells the operator what to do.
func TestDurableCapacityRejectsOnlyActiveWithGuidance(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 1, 0)
	if _, _, err := o.Submit(testJob(), "only-key"); err != nil {
		t.Fatal(err)
	}
	second := testJob()
	second.JobID = "job-2"
	_, _, err := o.Submit(second, "second-key")
	if !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("capacity error = %v", err)
	}
	for _, want := range []string{"no terminal jobs available to evict", "VERIFORGE_PLATFORM_MAX_CONTENT_BYTES", "VERIFORGE_PLATFORM_MAX_JOBS"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("capacity error %q missing guidance %q", err.Error(), want)
		}
	}
	if _, ok := o.Get("job-1"); !ok {
		t.Fatal("queued job was evicted under capacity pressure")
	}
}

// The warning flag flips at 80% of either cap and is visible on /healthz
// together with the effective retention.
func TestStorageWarningThresholdAndHealthField(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 5, defaultDurableRetention)
	o.maxRetainedContentBytes = 1000

	for i := 0; i < 3; i++ {
		job := testJob()
		job.JobID = string(rune('a'+i)) + "-job"
		if _, _, err := o.Submit(job, ""); err != nil {
			t.Fatal(err)
		}
	}
	if status := o.storageStatus(); status.Warning {
		t.Fatalf("warning below threshold: %+v", status)
	}

	job := testJob()
	job.JobID = "d-job"
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	status := o.storageStatus()
	if !status.Warning || status.UsedRatio < capacityWarningRatio {
		t.Fatalf("expected warning at 4/5 jobs: %+v", status)
	}
	if status.Jobs != 4 || status.MaxJobs != 5 || status.ActiveJobs != 4 || status.Retention != "24h0m0s" {
		t.Fatalf("unexpected storage status: %+v", status)
	}

	authorizer, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(o, authorizer)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d body=%s", rec.Code, rec.Body.String())
	}
	var health struct {
		Status  string        `json:"status"`
		Storage storageStatus `json:"storage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "ok" || !health.Storage.Warning || !health.Storage.Durable || health.Storage.Retention != "24h0m0s" {
		t.Fatalf("unexpected health payload: %+v", health)
	}
}

// A terminal public open-review result whose archive the recorder has not
// acknowledged is protected from both capacity eviction and retention
// pruning; once acknowledged it becomes evictable again.
func TestUnarchivedPublicResultProtectedFromEvictionAndRetention(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, defaultDurableRetention)
	acked := false
	o.openArchiveAcked = func(jobID string, admissionID uint64) bool { return acked }

	public := testJob()
	public.JobID = "open-0123456789abcdef01234567"
	if _, _, err := o.SubmitOwnedDeterministic(public, "public-key", openReviewTenant, openReviewJobMetadata{}); err != nil {
		t.Fatal(err)
	}
	_, token, err := o.ClaimOwned(public.JobID, openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.CompleteOwned(public.JobID, openReviewTenant, token); err != nil {
		t.Fatal(err)
	}

	active := testJob()
	active.JobID = "job-active"
	if _, _, err := o.Submit(active, "active-key"); err != nil {
		t.Fatal(err)
	}

	// At the 2-job cap with only an unarchived terminal record to evict,
	// admission must refuse rather than delete the unarchived result.
	replacement := testJob()
	replacement.JobID = "job-replacement"
	if _, _, err := o.Submit(replacement, "replacement-key"); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("admission over unarchived result error = %v", err)
	}
	if _, ok := o.job(scopedJobID(public.JobID, openReviewTenant)); !ok {
		t.Fatal("unarchived public result was evicted under capacity pressure")
	}

	// Retention past the cutoff must not prune it either: a fresh
	// admission attempt runs retention first and still cannot evict it.
	now = now.Add(defaultDurableRetention + time.Hour)
	if _, _, err := o.Submit(replacement, "replacement-key"); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("admission past retention cutoff over unarchived result error = %v", err)
	}
	if _, ok := o.job(scopedJobID(public.JobID, openReviewTenant)); !ok {
		t.Fatal("unarchived public result was pruned by retention")
	}

	// Once the recorder acknowledges the archive, eviction proceeds.
	acked = true
	if _, _, err := o.Submit(replacement, "replacement-key"); err != nil {
		t.Fatalf("admission after archive ack failed: %v", err)
	}
	if _, ok := o.job(scopedJobID(public.JobID, openReviewTenant)); ok {
		t.Fatal("acknowledged public result was not evicted under capacity pressure")
	}
}
