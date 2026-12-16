package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	testRecordersMu    sync.Mutex
	testRecordersByDir = make(map[string][]*openReviewRecorder)
)

func trackTestRecorder(r *openReviewRecorder) {
	if r == nil {
		return
	}
	dir := filepath.Clean(r.dir)
	testRecordersMu.Lock()
	testRecordersByDir[dir] = append(testRecordersByDir[dir], r)
	testRecordersMu.Unlock()
}

func closeTestRecordersUnder(dir string) {
	clean := filepath.Clean(dir)
	prefix := clean + string(os.PathSeparator)
	testRecordersMu.Lock()
	var toClose []*openReviewRecorder
	for trackedDir, recorders := range testRecordersByDir {
		if trackedDir == clean || strings.HasPrefix(trackedDir, prefix) {
			toClose = append(toClose, recorders...)
			delete(testRecordersByDir, trackedDir)
		}
	}
	testRecordersMu.Unlock()
	for _, r := range toClose {
		r.close()
	}
}

func closeAllTestRecorders() {
	testRecordersMu.Lock()
	var toClose []*openReviewRecorder
	for trackedDir, recorders := range testRecordersByDir {
		toClose = append(toClose, recorders...)
		delete(testRecordersByDir, trackedDir)
	}
	testRecordersMu.Unlock()
	for _, r := range toClose {
		r.close()
	}
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "veriforge-open-review-test-recordings-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", dir); err != nil {
		panic(err)
	}
	setOpenReviewRecorderCreatedHook(trackTestRecorder)
	code := m.Run()
	closeAllTestRecorders()
	setOpenReviewRecorderCreatedHook(nil)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// recordingsTempDir returns a t.TempDir for open-review recordings and drains
// any openReviewRecorder targeting it before t.TempDir removes the directory.
// Because t.Cleanup runs LIFO, closing recorders before removal prevents
// in-flight finish-listener, recovery, and retry goroutines from writing into
// the directory mid-RemoveAll or leaking retry timers across tests.
func recordingsTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		closeTestRecordersUnder(dir)
	})
	return dir
}

func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsTempDir(t))
	return newHandler()
}

func newTestHandlerWithOrchestrator(t *testing.T, orchestrator *Orchestrator, authorizer *Authorizer) http.Handler {
	t.Helper()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsTempDir(t))
	return newHandlerWithOrchestrator(orchestrator, authorizer)
}

func newIsolatedOpenReviewService(t *testing.T, orchestrator *Orchestrator) *openReviewService {
	t.Helper()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsTempDir(t))
	return newOpenReviewService(orchestrator)
}

const openTestDiff = `diff --git a/foo bar.go b/foo bar.go
index 1111111..2222222 100644
--- a/foo bar.go
+++ b/foo bar.go
@@ -4,3 +4,4 @@ package main
 context()
+println("added")
 more()
`

func TestAuthenticatedReviewCannotUseOpenJobPrefix(t *testing.T) {
	body := `{"job_id":"open-0123456789abcdef01234567","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newTestHandler(t).ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "reserved") {
		t.Fatalf("missing reserved-prefix error: %s", rec.Body.String())
	}
}

func TestOpenReviewDiffRequiresNoCredentials(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "10")
	authorizer, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandlerWithOrchestrator(t, NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(response.JobID, "open-") || response.Status != StateQueued || response.Repository != "external/diff" || !strings.HasPrefix(response.CommitSHA, "diff-") {
		t.Fatalf("unexpected response: %#v", response)
	}
	if response.FilesReviewed != 1 || response.PullRequest != nil || response.RateLimit.Limit != 10 {
		t.Fatalf("unexpected open metadata: %#v", response)
	}
}

func TestOpenReviewStatusFallsBackToRecordingAfterLifecycleEviction(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	service := newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{}))
	service.recorder = recorder
	if service.recorder == nil {
		t.Fatal("recorder assignment failed")
	}
	input, job, _ := testRecordingInput()
	completedAt := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	record := openReviewRecording{Version: openRecordingVersion, JobID: job.JobID, Status: StateCompleted, Repository: input.repository, PullRequest: job.PullRequest, PullRequestURL: input.pullRequestURL, CommitSHA: input.commitSHA, Mode: input.mode, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "stored finding", Validated: true}}, FilesReviewed: len(input.contents), Truncated: input.truncated, Warnings: input.warnings, ComparatorFetch: openComparatorFetch{Status: comparatorFetchNotApplicable}, SubmittedAt: completedAt.Add(-time.Minute), UpdatedAt: completedAt, CompletedAt: &completedAt}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, exists, err := recorder.snapshot(job.JobID); err != nil || !exists {
		t.Fatalf("test recording was not readable: exists=%v err=%v", exists, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+job.JobID, nil)
	req.SetPathValue("job_id", job.JobID)
	rec := httptest.NewRecorder()
	service.statusHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != StateCompleted || response.FilesReviewed != len(input.contents) || len(response.Findings) != 1 || !response.Truncated || len(response.Warnings) != 1 {
		t.Fatalf("recorded status was not returned: %#v", response)
	}
}

func TestOpenReviewStatusDoesNotResurrectUnfinishedRecording(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	service := newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{}))
	service.recorder = recorder
	input, job, _ := testRecordingInput()
	record := openReviewRecording{Version: openRecordingVersion, JobID: job.JobID, Status: StateRunning, Repository: input.repository, PullRequestURL: input.pullRequestURL, CommitSHA: input.commitSHA, Mode: input.mode, Findings: []ReviewFinding{}, FilesReviewed: len(input.contents), ComparatorFetch: openComparatorFetch{Status: comparatorFetchPending}, SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+job.JobID, nil)
	req.SetPathValue("job_id", job.JobID)
	rec := httptest.NewRecorder()
	service.statusHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusNotFound)
}

func TestOpenReviewPreparationSlotsApplyBackpressure(t *testing.T) {
	service := newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{}))
	service.preparationSlots = make(chan struct{}, 1)
	service.preparationSlots <- struct{}{}
	service.limiter = newIPRateLimiter(1, time.Hour)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	service.submitHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "preparation_busy") {
		t.Fatalf("missing preparation backpressure error: %s", rec.Body.String())
	}
	if rec.Header().Get("RateLimit-Remaining") != "1" {
		t.Fatalf("busy response did not report the refunded budget: remaining=%q", rec.Header().Get("RateLimit-Remaining"))
	}
	<-service.preparationSlots
	rec = httptest.NewRecorder()
	service.submitHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("busy rejection consumed the rate budget: status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestOpenReviewWaitRequestedPublicIngress(t *testing.T) {
	trueValue := true
	falseValue := false
	if !openReviewWaitRequested(nil, false) || !openReviewWaitRequested(&trueValue, false) {
		t.Fatal("operator ingress did not preserve the default or explicit wait")
	}
	if openReviewWaitRequested(&falseValue, false) {
		t.Fatal("operator ingress ignored an explicit non-waiting request")
	}
	if openReviewWaitRequested(nil, true) || openReviewWaitRequested(&trueValue, true) {
		t.Fatal("public ingress did not force a pollable non-waiting submission")
	}
}

func TestOpenReviewWaiterCapSkipsAdditionalSynchronousWaiters(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newOpenReviewService(orchestrator)
	service.waitTimeout = 30 * time.Millisecond
	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	job, key := openJobFor(input)
	for i := 0; i < maxOpenReviewWaitersPerJob; i++ {
		if _, _, err := orchestrator.SubmitOwnedDeterministicWithWaitPin(job, key, openReviewTenant, openReviewJobMetadata{}); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`{"diff":%q,"wait":true,"wait_seconds":1}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	service.submitHandler()(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := orchestrator.waitPinCount(scopedJobID(job.JobID, openReviewTenant)); got != maxOpenReviewWaitersPerJob {
		t.Fatalf("waiter cap retained %d pins, want %d", got, maxOpenReviewWaitersPerJob)
	}
}

func TestOpenReviewRejectsEmptyPullURLAlongsideDiff(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newOpenReviewService(orchestrator)
	body := fmt.Sprintf(`{"diff":%q,"pull_request_url":"","wait":false}`, openTestDiff)
	rec := httptest.NewRecorder()
	service.submitHandler()(rec, httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body)))
	assertErrorResponse(t, rec, http.StatusBadRequest)
	orchestrator.mu.RLock()
	queued := len(orchestrator.jobs)
	orchestrator.mu.RUnlock()
	if queued != 0 {
		t.Fatalf("empty pull_request_url with diff queued %d reviews", queued)
	}
}

func TestOpenReviewRejectsWaitSecondsAboveSchemaLimit(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	body := fmt.Sprintf(`{"diff":%q,"wait":false,"wait_seconds":901}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	service.submitHandler()(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	orchestrator.mu.RLock()
	queued := len(orchestrator.jobs)
	orchestrator.mu.RUnlock()
	if queued != 0 {
		t.Fatalf("rejected wait_seconds queued %d reviews", queued)
	}
}

func TestOpenReviewRejectsExplicitZeroWaitSecondsWithoutQueueing(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	body := fmt.Sprintf(`{"diff":%q,"wait":false,"wait_seconds":0}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	service.submitHandler()(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	orchestrator.mu.RLock()
	queued := len(orchestrator.jobs)
	orchestrator.mu.RUnlock()
	if queued != 0 {
		t.Fatalf("explicit zero wait_seconds queued %d reviews", queued)
	}
}

func completeLifecycleTestJob(t *testing.T, orchestrator *Orchestrator, jobID, tenant string) {
	t.Helper()
	_, generation, err := orchestrator.ClaimOwned(jobID, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := orchestrator.CompleteOwned(jobID, tenant, generation); err != nil {
		t.Fatal(err)
	}
}

func submitLifecycleTestJob(t *testing.T, orchestrator *Orchestrator, jobID, key, tenant string, public bool) {
	t.Helper()
	job := ReviewJob{JobID: jobID, Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	var err error
	if public {
		_, _, err = orchestrator.SubmitOwnedDeterministic(job, key, tenant, openReviewJobMetadata{})
	} else {
		_, _, err = orchestrator.SubmitOwnedDeterministic(job, key, tenant)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenReviewEvictionPreservesAuthenticatedResults(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_AUTH_RESERVED_JOBS", "1")
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 4, time.Hour)
	submitLifecycleTestJob(t, orchestrator, "authenticated-oldest", "auth-oldest", "tenant", false)
	completeLifecycleTestJob(t, orchestrator, "authenticated-oldest", "tenant")
	submitLifecycleTestJob(t, orchestrator, "open-000000000000000000000011", "open-11", openReviewTenant, true)
	completeLifecycleTestJob(t, orchestrator, "open-000000000000000000000011", openReviewTenant)
	submitLifecycleTestJob(t, orchestrator, "open-000000000000000000000012", "open-12", openReviewTenant, true)
	completeLifecycleTestJob(t, orchestrator, "open-000000000000000000000012", openReviewTenant)
	submitLifecycleTestJob(t, orchestrator, "open-000000000000000000000013", "open-13", openReviewTenant, true)
	if _, _, _, ok := orchestrator.openSnapshotOwned("authenticated-oldest", "tenant"); ok {
		t.Fatal("authenticated job unexpectedly used public provenance")
	}
	if _, ok := orchestrator.job(scopedJobID("authenticated-oldest", "tenant")); !ok {
		t.Fatal("public admission evicted the authenticated result")
	}
}

func TestOpenReviewEvictionMakesEnoughRoomForReducedLimit(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_AUTH_RESERVED_JOBS", "1")
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 5, time.Hour)
	for i := 1; i <= 4; i++ {
		jobID := fmt.Sprintf("open-%024d", i)
		submitLifecycleTestJob(t, orchestrator, jobID, fmt.Sprintf("open-%d", i), openReviewTenant, true)
		completeLifecycleTestJob(t, orchestrator, jobID, openReviewTenant)
	}
	submitLifecycleTestJob(t, orchestrator, "authenticated-retained", "auth-retained", "tenant", false)
	completeLifecycleTestJob(t, orchestrator, "authenticated-retained", "tenant")
	submitLifecycleTestJob(t, orchestrator, "open-000000000000000000000099", "open-new", openReviewTenant, true)
	if _, ok := orchestrator.job(scopedJobID("authenticated-retained", "tenant")); !ok {
		t.Fatal("reduced-limit eviction removed the authenticated result")
	}
}

func TestOpenReviewStatusRequiresPublicProvenance(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "legacy-auth", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	service := newIsolatedOpenReviewService(t, orchestrator)
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+job.JobID, nil)
	req.SetPathValue("job_id", job.JobID)
	rec := httptest.NewRecorder()
	service.statusHandler()(rec, req)
	assertErrorResponse(t, rec, http.StatusNotFound)
}

func TestOpenReviewWorkerAlternatesPublicAndAuthenticatedQueuedWork(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	submitLifecycleTestJob(t, orchestrator, "open-000000000000000000000021", "open-work", openReviewTenant, true)
	submitLifecycleTestJob(t, orchestrator, "authenticated-first", "auth-first", "tenant", false)
	submitLifecycleTestJob(t, orchestrator, "authenticated-second", "auth-second", "tenant", false)
	first, ok := orchestrator.claimNextQueued()
	if !ok || first.job.JobID != "authenticated-first" {
		t.Fatalf("first claim = %#v, %v", first.job, ok)
	}
	second, ok := orchestrator.claimNextQueued()
	if !ok || second.job.JobID != "open-000000000000000000000021" {
		t.Fatalf("second claim = %#v, %v", second.job, ok)
	}
	third, ok := orchestrator.claimNextQueued()
	if !ok || third.job.JobID != "authenticated-second" {
		t.Fatalf("third claim = %#v, %v", third.job, ok)
	}
}

func TestOpenReviewCapacityRejectionRemainsMeteredAfterPreparation(t *testing.T) {
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 1, time.Hour)
	service := newIsolatedOpenReviewService(t, orchestrator)
	service.limiter = newIPRateLimiter(2, time.Hour)
	first := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(first))
	rec := httptest.NewRecorder()
	service.submitHandler()(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, body = %s", rec.Code, rec.Body.String())
	}
	otherDiff := strings.Replace(openTestDiff, "println(\"added\")", "println(\"other\")", 1)
	second := fmt.Sprintf(`{"diff":%q,"wait":false}`, otherDiff)
	req = httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(second))
	rec = httptest.NewRecorder()
	service.submitHandler()(rec, req)
	assertErrorResponse(t, rec, http.StatusServiceUnavailable)
	if rec.Header().Get("RateLimit-Remaining") != "0" {
		t.Fatalf("post-preparation capacity rejection was not metered: remaining=%q", rec.Header().Get("RateLimit-Remaining"))
	}
}

func TestOpenReviewReplayIsNotBlockedByCapacity(t *testing.T) {
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 1, time.Hour)
	service := newIsolatedOpenReviewService(t, orchestrator)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		rec := httptest.NewRecorder()
		service.submitHandler()(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("replay %d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestOpenReviewCapacityReservesAuthenticatedLifecycleSlots(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_AUTH_RESERVED_JOBS", "1")
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 4, time.Hour)
	for i := 0; i < 3; i++ {
		job := ReviewJob{JobID: fmt.Sprintf("open-%024x", i+1), Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
		if _, _, err := orchestrator.SubmitOwnedDeterministic(job, fmt.Sprintf("open-key-%d", i), openReviewTenant, openReviewJobMetadata{}); err != nil {
			t.Fatalf("open admission %d failed: %v", i, err)
		}
	}
	job := ReviewJob{JobID: "open-000000000000000000000004", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "open-key-full", openReviewTenant, openReviewJobMetadata{}); !errors.Is(err, errLifecycleCapacity) {
		t.Fatalf("open admission beyond reserved capacity err=%v", err)
	}
	authenticated := ReviewJob{JobID: "authenticated-job", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(authenticated, "auth-key", openReviewTenant); err != nil {
		t.Fatalf("authenticated admission did not use the reserved slot: %v", err)
	}
}

func TestOpenReviewRejectsInvalidShapes(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "10")
	for name, body := range map[string]string{
		"missing source": `{}`,
		"both sources":   `{"pull_request_url":"https://github.com/o/r/pull/1","diff":"diff --git a/a b/a\n"}`,
		"unknown field":  `{"diff":"x","extra":true}`,
		"invalid mode":   `{"diff":"diff --git a/a b/a\n","mode":"deploy"}`,
		"bad url":        `{"pull_request_url":"https://evil.example/o/r/pull/1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
			rec := httptest.NewRecorder()
			newTestHandler(t).ServeHTTP(rec, req)
			assertErrorResponse(t, rec, http.StatusBadRequest)
		})
	}
}

func TestOpenClientIPResistsDirectSpoofingAndSupportsTrustedProxyCount(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_TRUSTED_PROXY_COUNT", "0")
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", nil)
	req.RemoteAddr = "198.51.100.10:4444"
	req.Header.Set("X-Forwarded-For", "192.0.2.1, 198.51.100.10")
	if got := clientIP(req, true); got != "198.51.100.10" {
		t.Fatalf("direct caller resolved to spoofed address %q", got)
	}

	t.Setenv("VERIFORGE_OPEN_TRUSTED_PROXY_COUNT", "1")
	req.Header.Set("X-Forwarded-For", "192.0.2.1, 203.0.113.20, 198.51.100.10")
	if got := clientIP(req, true); got != "203.0.113.20" {
		t.Fatalf("proxied caller resolved to %q", got)
	}

	req.Header.Set("X-Forwarded-For", "172.23.0.1")
	if got := clientIP(req, true); got != "172.23.0.1" {
		t.Fatalf("single Docker proxy hop resolved to %q", got)
	}
	if _, loopback := clientIPAndLoopbackProxy(req, true); loopback != "127.0.0.1" {
		t.Fatalf("single Docker proxy loopback classification = %q", loopback)
	}
	req.Header.Set("X-Forwarded-For", "10.0.0.8, 172.23.0.1")
	if got := clientIP(req, true); got != "10.0.0.8" {
		t.Fatalf("forwarded private client was collapsed incorrectly to %q", got)
	}
	if _, loopback := clientIPAndLoopbackProxy(req, true); loopback != "" {
		t.Fatalf("forwarded private client loopback classification = %q", loopback)
	}
}

func TestOpenReviewRateLimitIsPerIP(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "2")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "203.0.113.1")
	t.Setenv("VERIFORGE_OPEN_RATE_WINDOW", "1m")
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.10:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.10:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" || rec.Header().Get("RateLimit-Limit") != "2" {
		t.Fatalf("missing rate headers: %#v", rec.Header())
	}
	other := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	other.RemoteAddr = "192.0.2.11:1234"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, other)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("other IP status = %d", rec.Code)
	}
}

func TestParseGitHubPullURLCanonicalizesAndRejectsNonPublicShapes(t *testing.T) {
	pr, err := parseGitHubPullURL("https://github.com/sieralabs/veriforge/pull/58")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Full != "sieralabs/veriforge" || pr.Number != 58 || pr.URL != "https://github.com/sieralabs/veriforge/pull/58" {
		t.Fatalf("unexpected parsed pull request: %#v", pr)
	}
	for _, raw := range []string{
		"http://github.com/o/r/pull/1",
		"https://github.com/o/r/pull/1?tab=files",
		"https://github.com/o/r/pull/1/files",
		"https://user@github.com/o/r/pull/1",
		"https://github.com/o/r/pull/0",
		"https://api.github.com/repos/o/r/pulls/1",
	} {
		if _, err := parseGitHubPullURL(raw); err == nil {
			t.Fatalf("accepted invalid pull URL %q", raw)
		}
	}
}

func TestParsePullHeadSHAReadsUploadPackAdvertisement(t *testing.T) {
	sha := "5fc5722344e3d8c58014dacfcc9c71b9d1aef7ee"
	body := []byte("001e# service=git-upload-pack\n0000\n003f" + sha + " refs/pull/58/head\n003f" + strings.Repeat("0", 40) + " refs/pull/59/head\n")
	got, ok := parsePullHeadSHA(body, 58)
	if !ok || got != sha {
		t.Fatalf("sha = %q, %v", got, ok)
	}
	if _, ok := parsePullHeadSHA(body, 57); ok {
		t.Fatal("unrelated pull ref matched")
	}
}

func TestParseUnifiedDiffBuildsPostimageAtFileLines(t *testing.T) {
	files := parseUnifiedDiff(openTestDiff)
	if len(files) != 1 || files[0].newPath != "foo bar.go" || len(files[0].hunks) != 1 {
		t.Fatalf("unexpected parsed files: %#v", files)
	}
	content := postimageContent(files[0])
	lines := strings.Split(content, "\n")
	if len(lines) < 7 || lines[3] != "context()" || lines[4] != "println(\"added\")" || lines[5] != "more()" {
		t.Fatalf("unexpected postimage lines: %#v", lines)
	}
}

func TestDeterministicOpenSubmissionReplaysChangedFetchedContents(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant); err != nil || duplicate {
		t.Fatalf("first submit duplicate=%v err=%v", duplicate, err)
	}
	reFetched := job
	reFetched.Contents = ReviewContents{{Path: "a.go", Content: "fuller content"}}
	result, admittedJob, _, duplicate, err := orchestrator.SubmitOwnedDeterministicSnapshot(reFetched, "open:test", openReviewTenant)
	if err != nil || !duplicate || result.JobID != job.JobID {
		t.Fatalf("deterministic replay duplicate=%v result=%#v err=%v", duplicate, result, err)
	}
	if len(admittedJob.Contents) != 1 || admittedJob.Contents[0].Content != "one" || admittedJob.admissionID == 0 {
		t.Fatalf("snapshot did not retain the admitted job: %#v", admittedJob)
	}
}

func TestDeterministicOpenTerminalResubmissionUsesRefetchedContents(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant); err != nil || duplicate {
		t.Fatalf("first submit duplicate=%v err=%v", duplicate, err)
	}
	_, generation, err := orchestrator.ClaimOwned(job.JobID, openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := orchestrator.CompleteOwned(job.JobID, openReviewTenant, generation); err != nil {
		t.Fatal(err)
	}
	reFetched := job
	reFetched.Contents = ReviewContents{{Path: "a.go", Content: "fuller content"}}
	result, admittedJob, _, duplicate, err := orchestrator.SubmitOwnedDeterministicSnapshot(reFetched, "open:test", openReviewTenant)
	if err != nil || duplicate || result.Status != StateQueued {
		t.Fatalf("terminal resubmission duplicate=%v result=%#v err=%v", duplicate, result, err)
	}
	if len(admittedJob.Contents) != 1 || admittedJob.Contents[0].Content != "fuller content" {
		t.Fatalf("terminal resubmission did not use refetched contents: %#v", admittedJob)
	}
}

func TestDeterministicOpenTerminalResubmissionReclaimsTerminalCapacity(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	metadata := openReviewJobMetadata{}
	target := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: strings.Repeat("a", 500)}}}
	other := ReviewJob{JobID: "open-aaaaaaaaaaaaaaaaaaaaaaaa", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "b.go", Content: strings.Repeat("b", 500)}}}
	complete := func(job ReviewJob, key string) {
		t.Helper()
		if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, key, openReviewTenant, metadata); err != nil || duplicate {
			t.Fatalf("submit %s duplicate=%v err=%v", job.JobID, duplicate, err)
		}
		_, generation, err := orchestrator.ClaimOwned(job.JobID, openReviewTenant)
		if err != nil {
			t.Fatal(err)
		}
		if err := orchestrator.CompleteOwned(job.JobID, openReviewTenant, generation); err != nil {
			t.Fatal(err)
		}
	}
	complete(target, "open:target")
	complete(other, "open:other")

	targetBytes := reviewJobRetainedBytes(target, &metadata)
	otherBytes := reviewJobRetainedBytes(other, &metadata)
	desiredPublicLimit := targetBytes + otherBytes/2
	limit := int64(-1)
	for candidate := desiredPublicLimit; candidate < desiredPublicLimit+512; candidate++ {
		if candidate-openReservedAuthenticatedContentBytes(candidate) == desiredPublicLimit {
			limit = candidate
			break
		}
	}
	if limit < 0 {
		t.Fatal("could not derive a deterministic public content limit")
	}
	orchestrator.maxRetainedContentBytes = limit

	result, duplicate, err := orchestrator.SubmitOwnedDeterministic(target, "open:target", openReviewTenant, metadata)
	if err != nil || duplicate || result.Status != StateQueued {
		t.Fatalf("terminal resubmission duplicate=%v result=%#v err=%v", duplicate, result, err)
	}
	if _, _, _, ok := orchestrator.snapshotOwned(other.JobID, openReviewTenant); ok {
		t.Fatal("capacity replacement did not evict the other terminal public review")
	}
	if _, _, _, ok := orchestrator.snapshotOwned(target.JobID, openReviewTenant); !ok {
		t.Fatal("capacity replacement evicted the resubmitted review")
	}
}

func TestDeterministicOpenTerminalResubmissionWaitsForOutstandingWaiters(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	first, duplicate, err := orchestrator.SubmitOwnedDeterministicWithWaitPin(job, "open:test", openReviewTenant)
	if err != nil || duplicate {
		t.Fatalf("first submit duplicate=%v err=%v", duplicate, err)
	}
	_, generation, err := orchestrator.ClaimOwned(job.JobID, openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := orchestrator.CompleteOwned(job.JobID, openReviewTenant, generation); err != nil {
		t.Fatal(err)
	}
	replayed, duplicate, err := orchestrator.SubmitOwnedDeterministicWithWaitPin(job, "open:test", openReviewTenant)
	if err != nil || !duplicate {
		t.Fatalf("pinned terminal resubmission duplicate=%v err=%v", duplicate, err)
	}
	if replayed.Status != StateCompleted || replayed.JobID != first.JobID {
		t.Fatalf("pinned terminal replay = %#v", replayed)
	}
	scopedID := scopedJobID(job.JobID, openReviewTenant)
	if pins := orchestrator.waitPinCount(scopedID); pins != 2 {
		t.Fatalf("replayed wait pins = %d, want old and replay waiter pins", pins)
	}
	orchestrator.unpinJobForWait(scopedID)
	orchestrator.unpinJobForWait(scopedID)
	if pins := orchestrator.waitPinCount(scopedID); pins != 0 {
		t.Fatalf("wait pins after both unpins = %d", pins)
	}
	restarted, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant)
	if err != nil || duplicate {
		t.Fatalf("unpinned terminal resubmission duplicate=%v err=%v", duplicate, err)
	}
	if restarted.Status != StateQueued {
		t.Fatalf("unpinned terminal resubmission status = %s", restarted.Status)
	}
}

func TestDeterministicOpenSubmissionRetainsOriginalInputMetadata(t *testing.T) {
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	original := openReviewJobMetadata{Truncated: true, Warnings: []string{"original input was truncated"}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant, original); err != nil || duplicate {
		t.Fatalf("first submit duplicate=%v err=%v", duplicate, err)
	}
	reFetched := job
	reFetched.Contents = ReviewContents{{Path: "a.go", Content: "fuller content"}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(reFetched, "open:test", openReviewTenant, openReviewJobMetadata{}); err != nil || !duplicate {
		t.Fatalf("deterministic replay duplicate=%v err=%v", duplicate, err)
	}
	metadata, ok := orchestrator.openInputMetadata(scopedJobID(job.JobID, openReviewTenant))
	if !ok || !metadata.Truncated || len(metadata.Warnings) != 1 || metadata.Warnings[0] != original.Warnings[0] {
		t.Fatalf("original input metadata was not retained: %#v, %v", metadata, ok)
	}
}

func TestOpenInputMetadataSurvivesDurableRestore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	orchestrator, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	warnings := make([]string, 0, maxOpenInputWarnings)
	for i := 0; i < maxOpenInputWarnings; i++ {
		warnings = append(warnings, "used diff excerpts for "+strings.Repeat("a", maxReviewContentPathChars))
	}
	metadata := openReviewJobMetadata{Truncated: true, Warnings: warnings}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant, metadata); err != nil || duplicate {
		t.Fatalf("submit duplicate=%v err=%v", duplicate, err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	restored, ok := recovered.openInputMetadata(scopedJobID(job.JobID, openReviewTenant))
	if !ok || !restored.Truncated || len(restored.Warnings) != len(metadata.Warnings) || restored.Warnings[0] != metadata.Warnings[0] {
		t.Fatalf("restored metadata = %#v, %v", restored, ok)
	}
}

func TestWaitPinPreventsCapacityEviction(t *testing.T) {
	orchestrator := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 1}, 1, time.Hour)
	first := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministicWithWaitPin(first, "open:first", openReviewTenant, openReviewJobMetadata{}); err != nil || duplicate {
		t.Fatalf("first submit duplicate=%v err=%v", duplicate, err)
	}
	scopedID := scopedJobID(first.JobID, openReviewTenant)
	orchestrator.mu.RLock()
	pins := orchestrator.jobs[scopedID].waitPins
	orchestrator.mu.RUnlock()
	if pins != 1 {
		t.Fatalf("first admission wait pins = %d", pins)
	}
	_, generation, err := orchestrator.ClaimOwned(first.JobID, openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := orchestrator.CompleteOwned(first.JobID, openReviewTenant, generation); err != nil {
		t.Fatal(err)
	}
	second := first
	second.JobID = "open-aaaaaaaaaaaaaaaaaaaaaaaa"
	second.Contents = ReviewContents{{Path: "b.go", Content: "two"}}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(second, "open:second", openReviewTenant, openReviewJobMetadata{}); err == nil {
		t.Fatal("capacity admission unexpectedly evicted the pinned result")
	}
	orchestrator.unpinJobForWait(scopedID)
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(second, "open:second", openReviewTenant, openReviewJobMetadata{}); err != nil || duplicate {
		t.Fatalf("second submit after unpin duplicate=%v err=%v", duplicate, err)
	}
	if _, _, _, ok := orchestrator.snapshotOwned(first.JobID, openReviewTenant); ok {
		t.Fatal("unpinned first result was not evicted at capacity")
	}
}

func TestOpenInputMetadataSurvivesSchema3Migration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	orchestrator, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	metadata := openReviewJobMetadata{Truncated: true, Warnings: []string{"used diff excerpts for a.go"}}
	if _, duplicate, err := orchestrator.SubmitOwnedDeterministic(job, "open:test", openReviewTenant, metadata); err != nil || duplicate {
		t.Fatalf("submit duplicate=%v err=%v", duplicate, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot["schema_version"] = float64(3)
	data, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, path, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	restored, ok := recovered.openInputMetadata(scopedJobID(job.JobID, openReviewTenant))
	if !ok || !restored.Truncated || len(restored.Warnings) != 1 || restored.Warnings[0] != metadata.Warnings[0] {
		t.Fatalf("migrated metadata = %#v, %v", restored, ok)
	}
	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(migrated), `"schema_version": 4`) {
		t.Fatalf("schema 3 snapshot was not migrated to schema 4: %s", migrated)
	}
}

func TestParseUnifiedDiffUsesTextHeadersForUnquotedGitPathsWithSpaces(t *testing.T) {
	diff := "diff --git a/src b/example.go b/src b/example.go\nindex 1111111..2222222 100644\n--- a/src b/example.go\n+++ b/src b/example.go\n@@ -1 +1 @@\n-old()\n+new()\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].newPath != "src b/example.go" {
		t.Fatalf("git text header path was not used: %#v", files)
	}
	if !strings.Contains(postimageContent(files[0]), "new()") {
		t.Fatalf("spaced git path content missing: %q", postimageContent(files[0]))
	}
}

func TestParseUnifiedDiffPreservesSpaceEndingGitPaths(t *testing.T) {
	diff := "diff --git a/foo  b/foo \nindex 1111111..2222222 100644\n--- a/foo \t\n+++ b/foo \t\n@@ -1 +1 @@\n-old\n+new\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].newPath != "foo " {
		t.Fatalf("space-ending git path was not preserved: %#v", files)
	}
}

func TestParseUnifiedDiffAcceptsQuotedGitPaths(t *testing.T) {
	diff := "diff --git \"a/foo bar.go\" \"b/foo bar.go\"\nindex 1111111..2222222 100644\n--- \"a/foo bar.go\"\n+++ \"b/foo bar.go\"\n@@ -1 +1 @@\n-println(\"old\")\n+println(\"new\")\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].newPath != "foo bar.go" {
		t.Fatalf("quoted path was not decoded: %#v", files)
	}
	if !strings.Contains(postimageContent(files[0]), "println(\"new\")") {
		t.Fatalf("quoted file content missing: %q", postimageContent(files[0]))
	}
}

func TestParseUnifiedDiffAcceptsPlainPatchHeaders(t *testing.T) {
	diff := "--- a/example.go\n+++ b/example.go\n@@ -1 +1 @@\n-old()\n+new()\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].oldPath != "example.go" || files[0].newPath != "example.go" {
		t.Fatalf("plain patch headers were not decoded: %#v", files)
	}
	input, err := inputFromDiff(diff, "review")
	if err != nil {
		t.Fatal(err)
	}
	if len(input.contents) != 1 || !strings.Contains(input.contents[0].Content, "new()") {
		t.Fatalf("plain patch input missing content: %#v", input.contents)
	}
}

func TestParseUnifiedDiffPreservesLiteralBDirectory(t *testing.T) {
	diff := "--- b/example.go\n+++ b/example.go\n@@ -1 +1 @@\n-old()\n+new()\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].oldPath != "b/example.go" || files[0].newPath != "b/example.go" {
		t.Fatalf("literal b/ directory was not preserved: %#v", files)
	}
}

func TestParseUnifiedDiffAcceptsMultiplePlainPatchFiles(t *testing.T) {
	diff := "--- a/first.go\n+++ b/first.go\n@@ -1 +1 @@\n-oldOne()\n+newOne()\n--- a/second.go\n+++ b/second.go\n@@ -1 +1 @@\n-oldTwo()\n+newTwo()\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 2 {
		t.Fatalf("plain patch file count = %d: %#v", len(files), files)
	}
	if files[0].newPath != "first.go" || files[1].newPath != "second.go" {
		t.Fatalf("plain patch files were not split: %#v", files)
	}
	if !strings.Contains(postimageContent(files[1]), "newTwo()") {
		t.Fatalf("second postimage missing content: %#v", files[1])
	}
}

func TestParseUnifiedDiffUnquotesRenameMetadata(t *testing.T) {
	diff := "diff --git a/old.go \"b/caf\\303\\251.go\"\nsimilarity index 90%\nrename from old.go\nrename to \"caf\\303\\251.go\"\n--- a/old.go\n+++ \"b/caf\\303\\251.go\"\n@@ -1 +1 @@\n-old()\n+new()\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 || files[0].newPath != "café.go" {
		t.Fatalf("quoted rename path was not decoded: %#v", files)
	}
}

func TestPostimageContentCapsSparseDiffReconstruction(t *testing.T) {
	diff := "--- a/late.go\n+++ b/late.go\n@@ -0,0 +999999999,1 @@\n+x\n"
	files := parseUnifiedDiff(diff)
	if len(files) != 1 {
		t.Fatalf("unexpected files: %#v", files)
	}
	content := postimageContent(files[0])
	if utf8.RuneCountInString(content) > maxReviewContentChars+2 {
		t.Fatalf("sparse reconstruction was not capped: %d characters", utf8.RuneCountInString(content))
	}
	contents, warnings, truncated := diffContents(files)
	if !truncated || len(contents) != 0 {
		t.Fatalf("padding-only sparse content was not omitted: %v %#v", truncated, contents)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, "\n"), "removed every source line") {
		t.Fatalf("padding-only omission warning missing: %#v", warnings)
	}
}

func TestDiffContentsTruncatesByCharactersNotBytes(t *testing.T) {
	// The first line is emoji-dense (4 bytes per rune); the second line
	// pushes the rune total over the chunked cap. Truncation must count
	// runes, not bytes, and must fall back to a whole-line boundary, so
	// the surviving content is exactly the first line as valid UTF-8.
	firstLine := strings.Repeat("😀", 750000)
	secondLine := strings.Repeat("x", 1400000)
	diff := "--- a/unicode.go\n+++ b/unicode.go\n@@ -0,0 +1,2 @@\n+" + firstLine + "\n+" + secondLine + "\n"
	contents, warnings, truncated := diffContents(parseUnifiedDiff(diff))
	if !truncated || len(warnings) == 0 {
		t.Fatalf("unicode input was not marked truncated: %v %#v", truncated, warnings)
	}
	if len(contents) != 1 || utf8.RuneCountInString(contents[0].Content) != 750001 || !utf8.ValidString(contents[0].Content) {
		t.Fatalf("unexpected unicode line-boundary truncation: %d runes, %#v", utf8.RuneCountInString(contents[0].Content), contents)
	}
	if !strings.HasSuffix(contents[0].Content, "\n") || !strings.HasPrefix(contents[0].Content, "😀") {
		t.Fatal("unicode truncation did not keep whole lines of the first line")
	}
}

type openRoundTripFunc func(*http.Request) (*http.Response, error)

func (f openRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func openTestResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func openTestRefs(sha string, number int) string {
	return "001e# service=git-upload-pack\n0000\n003f" + sha + fmt.Sprintf(" refs/pull/%d/head\n", number)
}

func TestPullInputPreservesGitHubRateLimitError(t *testing.T) {
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader("rate limited")), Header: make(http.Header)}, nil
	})}}
	_, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	var openErr *openAPIError
	if !errors.As(err, &openErr) || openErr.status != http.StatusTooManyRequests || openErr.code != "github_rate_limited" {
		t.Fatalf("rate limit was not preserved: %#v", err)
	}
}

func TestPullInputReportsUnretrievedTextFile(t *testing.T) {
	sha := strings.Repeat("4", 40)
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("diff --git a/old.go b/new.go\nsimilarity index 100%\nrename from old.go\nrename to new.go\n"), nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
	})}}
	input, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	if !input.truncated || len(input.warnings) == 0 || !strings.Contains(strings.Join(input.warnings, "\n"), "omitted new.go") {
		t.Fatalf("omission was not reported: truncated=%v warnings=%#v", input.truncated, input.warnings)
	}
}

func TestPullInputStopsWhenPreparationContextExpires(t *testing.T) {
	sha := strings.Repeat("5", 40)
	ctx, cancel := context.WithCancel(t.Context())
	headCalls := 0
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			headCalls++
			if headCalls == 2 {
				cancel()
			}
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("--- a/a.go\n+++ b/a.go\n@@ -0,0 +1 @@\n+new()\n"), nil
		default:
			return openTestResponse("new()\n"), nil
		}
	})}}
	_, err := client.inputFromPullRequest(ctx, openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	var openErr *openAPIError
	if !errors.As(err, &openErr) || openErr.code != "preparation_timeout" {
		t.Fatalf("context expiry was not propagated: %#v", err)
	}
}

func TestPullInputRetriesWhenHeadMovesDuringPreparation(t *testing.T) {
	firstSHA := strings.Repeat("1", 40)
	secondSHA := strings.Repeat("2", 40)
	headCalls := 0
	rawSHAs := []string{}
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			headCalls++
			sha := firstSHA
			if headCalls > 1 {
				sha = secondSHA
			}
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("--- a/a.go\n+++ b/a.go\n@@ -0,0 +1 @@\n+new()\n"), nil
		case request.URL.Host == "raw.githubusercontent.com":
			rawSHAs = append(rawSHAs, strings.Split(request.URL.Path, "/")[3])
			return openTestResponse("new()\n"), nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
	})}}
	input, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	if input.commitSHA != secondSHA || len(rawSHAs) != 1 || rawSHAs[0] != secondSHA {
		t.Fatalf("input was not prepared at one stable head: sha=%q raw=%#v", input.commitSHA, rawSHAs)
	}
}

func TestPullInputPreservesFallbackTruncationMetadata(t *testing.T) {
	sha := strings.Repeat("3", 40)
	// The raw file fetch fails (404), so the diff excerpt fallback is
	// used. The fallback postimage exceeds the chunked total cap, and the
	// last line does not fit the remaining budget, so the excerpt is
	// truncated at a line boundary in runes exactly as before.
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("--- a/big.go\n+++ b/big.go\n@@ -0,0 +1,3 @@\n+" + strings.Repeat("x", 32) + "\n+" + strings.Repeat("x", maxChunkedReviewTotalContentChars) + "\n+" + strings.Repeat("x", 100) + "\n"), nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
	})}}
	input, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	if !input.truncated || len(input.contents) != 1 || utf8.RuneCountInString(input.contents[0].Content) != 33 {
		t.Fatalf("fallback line-boundary truncation was not preserved: truncated=%v contents=%#v", input.truncated, input.contents)
	}
	if len(input.warnings) == 0 {
		t.Fatal("fallback truncation warning missing")
	}
}

func TestOpenReviewStatusPreservesAdmittedInputMetadata(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "10")
	large := strings.Repeat("x", maxChunkedReviewTotalContentChars+1)
	diff := "--- a/large.go\n+++ b/large.go\n@@ -0,0 +1 @@\n+" + large + "\n"
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, diff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var submitted openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	if !submitted.Truncated || len(submitted.Warnings) == 0 {
		t.Fatalf("submission did not expose truncation metadata: %#v", submitted)
	}
	get := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+submitted.JobID, nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, get)
	if rec.Code != http.StatusOK {
		t.Fatalf("poll status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var polled openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &polled); err != nil {
		t.Fatal(err)
	}
	if !polled.Truncated || len(polled.Warnings) != len(submitted.Warnings) || polled.Warnings[0] != submitted.Warnings[0] {
		t.Fatalf("polling did not preserve admitted metadata: submitted=%#v polled=%#v", submitted, polled)
	}
}

func TestCapOpenWarningsStaysWithinDurableSnapshotLimits(t *testing.T) {
	warnings := make([]string, 0, maxOpenInputWarnings+8)
	for i := 0; i < maxOpenInputWarnings+8; i++ {
		warnings = append(warnings, strings.Repeat("x", maxOpenInputWarningChars+8))
	}
	capped := capOpenWarnings(warnings)
	if len(capped) > maxOpenInputWarnings {
		t.Fatalf("warning count exceeds durable limit: %d", len(capped))
	}
	total := 0
	for _, warning := range capped {
		chars := utf8.RuneCountInString(warning)
		if chars > maxOpenInputWarningChars {
			t.Fatalf("warning length exceeds durable limit: %d", chars)
		}
		total += chars
	}
	if total > maxOpenInputWarningTotalChars {
		t.Fatalf("warning total exceeds durable limit: %d", total)
	}
}

func TestInputFromDiffDerivesStableIdentity(t *testing.T) {
	first, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	second, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	jobA, keyA := openJobFor(first)
	jobB, keyB := openJobFor(second)
	if jobA.JobID != jobB.JobID || keyA != keyB {
		t.Fatalf("same diff did not derive one admission identity: %q %q", jobA.JobID, jobB.JobID)
	}
	if err := validateReviewJob(jobA); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubOpenClientRejectsRedirectOutsideAllowedHosts(t *testing.T) {
	client := newGitHubOpenClient()
	req := httptest.NewRequest(http.MethodGet, "https://evil.example/payload", nil)
	if err := client.client.CheckRedirect(req, nil); err == nil {
		t.Fatal("redirect to an unallowed host was accepted")
	}
	allowed := httptest.NewRequest(http.MethodGet, "https://patch-diff.githubusercontent.com/raw/o/r/pull/1.diff", nil)
	if err := client.client.CheckRedirect(allowed, nil); err != nil {
		t.Fatalf("fixed GitHub diff redirect rejected: %v", err)
	}
}

func TestOpenRateLimiterStatusDoesNotNeedGlobalPrune(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newIPRateLimiter(1, time.Minute)
	limiter.now = func() time.Time { return now }
	limiter.requests["192.0.2.99"] = []ipRateEntry{{at: now.Add(-2 * time.Minute), seq: 1}}
	limiter.requests["192.0.2.1"] = []ipRateEntry{{at: now, seq: 2}}
	rate := limiter.status("192.0.2.1")
	if rate.Remaining != 0 {
		t.Fatalf("active caller rate = %#v", rate)
	}
	if _, ok := limiter.requests["192.0.2.99"]; !ok {
		t.Fatal("status pruned unrelated callers")
	}
	rate = limiter.status("192.0.2.99")
	if rate.Remaining != 1 {
		t.Fatalf("expired caller rate = %#v", rate)
	}
}

func TestOpenRateLimiterWindowExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newIPRateLimiter(1, time.Minute)
	limiter.now = func() time.Time { return now }
	allowed, _, _ := limiter.allow("192.0.2.1")
	if !allowed {
		t.Fatal("first request denied")
	}
	allowed, _, retry := limiter.allow("192.0.2.1")
	if allowed || retry <= 0 {
		t.Fatalf("second request allowed=%v retry=%s", allowed, retry)
	}
	now = now.Add(time.Minute + time.Second)
	allowed, rate, _ := limiter.allow("192.0.2.1")
	if !allowed || rate.Remaining != 0 {
		t.Fatalf("window did not expire: allowed=%v rate=%#v", allowed, rate)
	}
}

func TestOpenRateAllowlistParsesDefaultsAndCIDRs(t *testing.T) {
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "")
	defaults := openRateAllowlistFromEnv()
	for _, ip := range []string{"159.89.197.202", "127.0.0.1", "::1"} {
		if !defaults.contains(ip) {
			t.Fatalf("default allowlist does not contain %s", ip)
		}
	}
	if defaults.contains("192.0.2.10") {
		t.Fatal("default allowlist contains an unrelated address")
	}

	custom := parseIPAllowlist("192.0.2.0/24, ::ffff:198.51.100.0/120, 2001:db8::/32, localhost, invalid")
	for _, ip := range []string{"192.0.2.10", "198.51.100.10", "2001:db8::1", "127.0.0.1", "::1"} {
		if !custom.contains(ip) {
			t.Fatalf("custom allowlist does not contain %s", ip)
		}
	}
	if custom.contains("192.0.3.10") || custom.contains("198.51.101.10") || custom.contains("2001:db9::1") {
		t.Fatal("custom allowlist matches outside its CIDRs")
	}
}

func TestOpenReviewUntrustedForwardedHeaderDoesNotUseLoopbackAllowlist(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "1")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "")
	t.Setenv("VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR", "false")
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	newRequest := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		return req
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newRequest())
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first proxied request status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newRequest())
	assertErrorResponse(t, rec, http.StatusTooManyRequests)
}

func TestOpenReviewAllowlistedIPBypassesRateLimit(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "1")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "192.0.2.10")
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.10:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("allowlisted request %d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
		var response openReviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if !response.RateLimit.Unlimited || response.RateLimit.Remaining != 1 {
			t.Fatalf("unexpected allowlisted rate metadata: %#v", response.RateLimit)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.11:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first unlisted request status = %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.11:1234"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusTooManyRequests)
}

func TestOpenReviewDockerProxyLoopbackBypassesRateLimit(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "1")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "localhost")
	t.Setenv("VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR", "true")
	t.Setenv("VERIFORGE_OPEN_TRUSTED_PROXY_COUNT", "2")
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "172.25.0.3:1234"
		req.Header.Set("X-Forwarded-For", "172.23.0.1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("docker-proxy request %d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
		var response openReviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if !response.RateLimit.Unlimited || response.RateLimit.Remaining != 1 {
			t.Fatalf("docker-proxy request was not unlimited: %#v", response.RateLimit)
		}
	}

	newPublicRequest := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "172.25.0.3:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.10, 104.16.1.1, 172.23.0.1")
		return req
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newPublicRequest())
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first public request status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newPublicRequest())
	assertErrorResponse(t, rec, http.StatusTooManyRequests)
}

func TestOpenReviewExplicitDockerGatewayAllowlistStillBypassesRateLimit(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "1")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "172.23.0.1")
	t.Setenv("VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR", "true")
	t.Setenv("VERIFORGE_OPEN_TRUSTED_PROXY_COUNT", "2")
	handler := newTestHandler(t)
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "172.25.0.3:1234"
		req.Header.Set("X-Forwarded-For", "172.23.0.1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("explicitly allowlisted gateway request %d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestClipRunesAtLineBoundaryOmitsPartialLines(t *testing.T) {
	content := "complete\npartial-line-that-continues"
	clipped := clipRunesAtLineBoundary(content, len("complete\npartial"))
	if clipped != "complete\n" {
		t.Fatalf("partial line was retained: %q", clipped)
	}
	complete := "final line without newline"
	if got := clipRunesAtLineBoundary(complete, len(complete)); got != complete {
		t.Fatalf("complete final line was not preserved: %q", got)
	}
	newlineBounded := strings.Repeat("x", 20) + "\nnext"
	if got := clipRunesAtLineBoundary(newlineBounded, 20); got != strings.Repeat("x", 20) {
		t.Fatalf("complete line ending exactly at the budget was not preserved: %q", got)
	}
	crlfBounded := strings.Repeat("x", 20) + "\r\nnext"
	if got := clipRunesAtLineBoundary(crlfBounded, 20); got != strings.Repeat("x", 20) {
		t.Fatalf("complete CRLF line ending exactly at the budget was not preserved: %q", got)
	}
	crlfInsideBudget := strings.Repeat("x", 20) + "\r\nnext"
	if got := clipRunesAtLineBoundary(crlfInsideBudget, 21); got != strings.Repeat("x", 20) {
		t.Fatalf("complete CRLF line ending inside the budget was not preserved without its carriage return: %q", got)
	}
}

func TestPullInputPreservesWhitespaceOnlyRawFile(t *testing.T) {
	sha := strings.Repeat("4", 40)
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			return openTestResponse(openTestRefs(sha, 8)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("--- a/ws.txt\n+++ b/ws.txt\n@@ -1 +1 @@\n- \n+  \n"), nil
		case strings.Contains(request.URL.Host, "raw.githubusercontent.com"):
			return openTestResponse("  \n\t\n"), nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
	})}}
	input, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 8, URL: "https://github.com/o/r/pull/8"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	if len(input.contents) != 1 || input.contents[0].Content != "  \n\t\n" {
		t.Fatalf("whitespace-only raw file was not preserved: %#v", input.contents)
	}
}

func TestDiffContentsRejectsOutOfWindowSparsePatches(t *testing.T) {
	var builder strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&builder, "--- a/f%d.go\n+++ b/f%d.go\n@@ -0,0 +999999999,1 @@\n+x\n", i, i)
	}
	contents, warnings, truncated := diffContents(parseUnifiedDiff(builder.String()))
	if len(contents) != 0 || !truncated {
		t.Fatalf("out-of-window sparse patches were not omitted: contents=%d truncated=%v", len(contents), truncated)
	}
	if len(warnings) < 100 {
		t.Fatalf("out-of-window omission warnings missing: %#v", warnings)
	}
}

func TestDiffContentsBoundsAggregateReconstructionWork(t *testing.T) {
	// Each hunk sits at the edge of the chunked reconstruction window, so
	// one file consumes 1,999,999 reconstruction lines of blank padding.
	// Two files exhaust the aggregate 2,000,000-line reconstruction
	// budget; the third file is then omitted with the reconstruction
	// warning, proving the aggregate budget still bounds sparse-hunk
	// padding at the chunked scale.
	var builder strings.Builder
	for i := 0; i < 3; i++ {
		fmt.Fprintf(&builder, "--- a/f%d.go\n+++ b/f%d.go\n@@ -0,0 +2000000,1 @@\n+x\n", i, i)
	}
	_, warnings, truncated := diffContents(parseUnifiedDiff(builder.String()))
	if !truncated || !strings.Contains(strings.Join(warnings, "\n"), "reconstruction work exceeded") {
		t.Fatalf("aggregate reconstruction budget was not enforced: truncated=%v warnings=%#v", truncated, warnings)
	}
}

func TestDiffContentsMarksMixedOutOfWindowPatchTruncated(t *testing.T) {
	diff := "--- a/mixed.go\n+++ b/mixed.go\n@@ -0,0 +1 @@\n+early\n@@ -0,0 +999999999,1 @@\n+late\n"
	contents, warnings, truncated := diffContents(parseUnifiedDiff(diff))
	if len(contents) != 1 || !truncated {
		t.Fatalf("mixed out-of-window patch was not marked truncated: contents=%#v truncated=%v", contents, truncated)
	}
	if len(warnings) == 0 {
		t.Fatal("mixed out-of-window truncation warning missing")
	}
}

func TestOpenResponseForReportsSingleChunkCoverage(t *testing.T) {
	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	if input.truncated {
		t.Fatal("test diff unexpectedly truncated")
	}
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, Findings: []ReviewFinding{}}, openRateStatus{Limit: 10, Remaining: 9})
	if response.Coverage == nil {
		t.Fatal("coverage was missing from the response")
	}
	coverage := response.Coverage
	if coverage.ChunksTotal != 1 || coverage.ChunksReviewed != 1 || coverage.ChunksFailed != 0 {
		t.Fatalf("unexpected single-chunk coverage: %#v", coverage)
	}
	if coverage.FilesTotal != len(input.contents) || coverage.FilesReviewed != len(input.contents) {
		t.Fatalf("coverage file counts did not match input: coverage=%d/%d contents=%d", coverage.FilesTotal, coverage.FilesReviewed, len(input.contents))
	}
	if coverage.FilesReviewed != response.FilesReviewed {
		t.Fatalf("coverage files_reviewed=%d contradicted top-level files_reviewed=%d", coverage.FilesReviewed, response.FilesReviewed)
	}
	if !coverage.Complete {
		t.Fatal("non-truncated input was not reported complete")
	}
	if coverage.FailedChunks == nil || len(coverage.FailedChunks) != 0 {
		t.Fatalf("failed_chunks was not an empty non-nil slice: %#v", coverage.FailedChunks)
	}
}

func TestOpenResponseForCoverageMatchesRecordedInputWithoutFilePaths(t *testing.T) {
	input, _, result := testRecordingInput()
	record := openReviewRecording{Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted, Repository: input.repository, PullRequest: cloneOpenPullRequest(input.pullRequest), PullRequestURL: input.pullRequestURL, CommitSHA: input.commitSHA, Mode: input.mode, FilesReviewed: len(input.contents), Truncated: input.truncated, Warnings: input.warnings}
	recordedInput := openInputFromRecording(record)
	response := openResponseFor(recordedInput, result, openRateStatus{})
	if response.FilesReviewed != len(input.contents) {
		t.Fatalf("recorded files_reviewed=%d did not match input contents=%d", response.FilesReviewed, len(input.contents))
	}
	if response.Coverage == nil {
		t.Fatal("coverage was missing from the recorded response")
	}
	if response.Coverage.FilesTotal != response.FilesReviewed || response.Coverage.FilesReviewed != response.FilesReviewed {
		t.Fatalf("recorded coverage file counts=%d/%d contradicted files_reviewed=%d", response.Coverage.FilesTotal, response.Coverage.FilesReviewed, response.FilesReviewed)
	}
	if response.Coverage.Complete {
		t.Fatal("truncated recorded input was reported complete")
	}
}

func TestOpenResponseForMarksTruncatedInputIncomplete(t *testing.T) {
	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	input.truncated = true
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted}, openRateStatus{})
	if response.Coverage == nil || response.Coverage.Complete {
		t.Fatalf("truncated input was reported complete: coverage=%#v", response.Coverage)
	}
}

func TestOpenReviewResponseCoverageJSONShape(t *testing.T) {
	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted}, openRateStatus{})
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Coverage *struct {
			ChunksTotal    int    `json:"chunks_total"`
			ChunksReviewed int    `json:"chunks_reviewed"`
			ChunksFailed   int    `json:"chunks_failed"`
			FilesTotal     int    `json:"files_total"`
			FilesReviewed  int    `json:"files_reviewed"`
			Complete       bool   `json:"complete"`
			FailedChunks   *[]int `json:"failed_chunks"`
		} `json:"coverage"`
		FilesReviewed int `json:"files_reviewed"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Coverage == nil {
		t.Fatalf("coverage was missing from serialized response: %s", body)
	}
	if wire.Coverage.ChunksTotal != 1 || wire.Coverage.ChunksReviewed != 1 || wire.Coverage.ChunksFailed != 0 {
		t.Fatalf("unexpected serialized chunk coverage: %#v", wire.Coverage)
	}
	if wire.Coverage.FilesTotal != wire.FilesReviewed || wire.Coverage.FilesReviewed != wire.FilesReviewed {
		t.Fatalf("serialized coverage files=%d/%d contradicted files_reviewed=%d", wire.Coverage.FilesTotal, wire.Coverage.FilesReviewed, wire.FilesReviewed)
	}
	if wire.Coverage.FailedChunks == nil || len(*wire.Coverage.FailedChunks) != 0 {
		t.Fatal("failed_chunks did not serialize as []")
	}
	if !strings.Contains(string(body), `"failed_chunks":[]`) {
		t.Fatalf("failed_chunks did not serialize as []: %s", body)
	}
}

func TestOpenReviewResponseCoverageMatchesPublishedSchema(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "contracts", "open-review-result.schema.json")
	schemaBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Required             []string                   `json:"required"`
			Properties           map[string]json.RawMessage `json:"properties"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		} `json:"properties"`
		AdditionalProperties *bool `json:"additionalProperties"`
	}
	if err := json.Unmarshal(schemaBytes, &schema); err != nil {
		t.Fatal(err)
	}
	topProperties := schema.Properties
	if topProperties["coverage"].Properties == nil {
		t.Fatal("schema does not declare a coverage object under properties")
	}
	for _, field := range schema.Required {
		if field == "coverage" {
			t.Fatal("coverage must stay optional at the top level so older responses remain valid")
		}
	}
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("top-level additionalProperties must stay false")
	}
	coverageAdditional := topProperties["coverage"].AdditionalProperties
	if coverageAdditional == nil || *coverageAdditional {
		t.Fatal("coverage object must set additionalProperties to false")
	}
	coverageProperties := make(map[string]bool)
	for field := range topProperties["coverage"].Properties {
		coverageProperties[field] = true
	}

	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	// A completed run that ran citation verification reports its counts in
	// the coverage; the fixture sets them so the serialized coverage covers
	// every schema-declared property, including the optional citation
	// counts.
	input.citationsRun = true
	input.citationsVerified = 2
	input.citationsDropped = 1
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, Findings: []ReviewFinding{}}, openRateStatus{Limit: 10, Remaining: 9})
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for key := range wire {
		if _, declared := topProperties[key]; !declared {
			t.Fatalf("serialized response emitted top-level key %q that the published schema does not declare; validating clients reject the whole response", key)
		}
	}
	coverageBytes, ok := wire["coverage"]
	if !ok {
		t.Fatalf("coverage was missing from serialized response: %s", body)
	}
	var wireCoverage map[string]json.RawMessage
	if err := json.Unmarshal(coverageBytes, &wireCoverage); err != nil {
		t.Fatal(err)
	}
	serializedCoverage := make([]string, 0, len(wireCoverage))
	for key := range wireCoverage {
		serializedCoverage = append(serializedCoverage, key)
	}
	sort.Strings(serializedCoverage)
	declaredCoverage := make([]string, 0, len(coverageProperties))
	for field := range coverageProperties {
		declaredCoverage = append(declaredCoverage, field)
	}
	sort.Strings(declaredCoverage)
	if !reflect.DeepEqual(serializedCoverage, declaredCoverage) {
		t.Fatalf("serialized coverage keys %v do not match schema-declared coverage properties %v", serializedCoverage, declaredCoverage)
	}
}

// submitTerminalOpenJob admits a public open review job, runs it to
// completion without stored coverage, and returns the live admission ID.
func submitTerminalOpenJob(t *testing.T, orchestrator *Orchestrator, jobID, key string, metadata openReviewJobMetadata) uint64 {
	t.Helper()
	job := ReviewJob{JobID: jobID, Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, key, openReviewTenant, metadata); err != nil {
		t.Fatal(err)
	}
	completeLifecycleTestJob(t, orchestrator, jobID, openReviewTenant)
	_, live, _, ok := orchestrator.openSnapshotOwned(jobID, openReviewTenant)
	if !ok {
		t.Fatal("terminal job lost its live snapshot")
	}
	return live.admissionID
}

func writeTestRecording(t *testing.T, dir string, record openReviewRecording) {
	t.Helper()
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, record.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func statusOpenResponse(t *testing.T, service *openReviewService, jobID string) openReviewResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+jobID, nil)
	req.SetPathValue("job_id", jobID)
	rec := httptest.NewRecorder()
	service.statusHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestOpenReviewStatusSkipsArchiveFallbackForSinglePassLiveJob(t *testing.T) {
	// Single-pass jobs never store chunk coverage: their status polls must
	// not decode the whole recording under the recorder lock just to derive
	// the same one-chunk shape.
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	service.recorder = recorder
	jobID := "open-0123456789abcdef01234581"
	admissionID := submitTerminalOpenJob(t, orchestrator, jobID, "single-pass-skip", openReviewJobMetadata{})
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID,
		Coverage: &openReviewCoverage{ChunksTotal: 5, ChunksReviewed: 5, ChunksFailed: 0, FilesTotal: 3, FilesReviewed: 3, Complete: true, FailedChunks: []int{}},
	})
	response := statusOpenResponse(t, service, jobID)
	if response.Coverage == nil || response.Coverage.ChunksTotal != 1 || response.Coverage.ChunksReviewed != 1 {
		t.Fatalf("single-pass live job read archived coverage: %#v", response.Coverage)
	}
}

func TestOpenReviewStatusFallsBackToTerminalChunkedRecordingCoverage(t *testing.T) {
	// The guard must not over-restrict: a terminal chunked admission whose
	// lifecycle metadata lost its coverage still falls back to the matching
	// recording's coverage.
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	service.recorder = recorder
	jobID := "open-0123456789abcdef01234582"
	admissionID := submitTerminalOpenJob(t, orchestrator, jobID, "chunked-fallback", openReviewJobMetadata{Oversized: true})
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID,
		Coverage: &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 3, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
	})
	response := statusOpenResponse(t, service, jobID)
	if response.Coverage == nil || !response.Coverage.Complete || response.Coverage.ChunksReviewed != 3 {
		t.Fatalf("terminal chunked admission lost the recording fallback: %#v", response.Coverage)
	}
}

func TestOpenReviewStatusRejectsForeignAdmissionCoverage(t *testing.T) {
	// After a terminal run, a resubmitted input reuses the job ID under a
	// new admission ID. Until the rerun stores its own coverage, the
	// recording of the previous admission must not report complete.
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	service.recorder = recorder
	jobID := "open-0123456789abcdef01234583"
	admissionID := submitTerminalOpenJob(t, orchestrator, jobID, "stale-admission", openReviewJobMetadata{Oversized: true})
	coverage := &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 3, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}}
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID + 1,
		Coverage: coverage,
	})
	response := statusOpenResponse(t, service, jobID)
	if response.Coverage == nil || response.Coverage.Complete || response.Coverage.ChunksReviewed != 0 {
		t.Fatalf("rerun reported the previous admission's coverage: %#v", response.Coverage)
	}
	// The zero-ID wildcard keeps legacy recordings eligible.
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: 0,
		Coverage: coverage,
	})
	response = statusOpenResponse(t, service, jobID)
	if response.Coverage == nil || !response.Coverage.Complete {
		t.Fatalf("legacy recording lost the coverage fallback: %#v", response.Coverage)
	}
}

// --- Caps + fallback lane: the open response carries model provenance ---

func TestOpenResponseCarriesModelProvenance(t *testing.T) {
	input := openReviewInput{repository: "org/repo", commitSHA: "abcdef1", mode: "review", contents: []ReviewContentItem{{Path: "a.go", Content: "package main\n"}}}
	result := ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, ModelStatus: "reviewed", Model: "muse-ember-1.1+muse-spark-contributor"}
	response := openResponseFor(input, result, openRateStatus{})
	if response.Model != result.Model {
		t.Fatalf("open response model = %q; want %q", response.Model, result.Model)
	}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"model":"muse-ember-1.1+muse-spark-contributor"`) {
		t.Fatalf("open response JSON lacks the model field: %s", data)
	}
	// A result without model provenance omits the field entirely.
	empty := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateQueued, Findings: []ReviewFinding{}}, openRateStatus{})
	data, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"model"`) {
		t.Fatalf("empty model must be omitted from the open response: %s", data)
	}
}

func TestOpenReviewStatusRestoresCitationCountsFromMatchingRecording(t *testing.T) {
	// A terminal chunked admission whose lifecycle metadata lost both the
	// stored coverage and the citation counts: the matching recording
	// restores them, so a dropped citation is still reported, exactly once.
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orchestrator)
	service.recorder = recorder
	jobID := "open-0123456789abcdef01234584"
	admissionID := submitTerminalOpenJob(t, orchestrator, jobID, "citation-fallback", openReviewJobMetadata{Oversized: true})
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID,
		Coverage:          &openReviewCoverage{ChunksTotal: 2, ChunksReviewed: 2, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
		CitationsRun:      true,
		CitationsVerified: 1, CitationsDropped: 1,
	})
	response := statusOpenResponse(t, service, jobID)
	if response.Coverage == nil || response.Coverage.CitationsVerified == nil || *response.Coverage.CitationsVerified != 1 || response.Coverage.CitationsDropped == nil || *response.Coverage.CitationsDropped != 1 {
		t.Fatalf("matching recording lost the citation counts: %#v", response.Coverage)
	}
	warning := citationDropWarning(1)
	if count := warningCount(response.Warnings, warning); count != 1 {
		t.Fatalf("warnings = %#v; want the citation-drop warning exactly once, got %d", response.Warnings, count)
	}

	// A foreign admission's recording must not leak its counts (or its
	// drop warning) into this admission's response.
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID + 1,
		Coverage:          &openReviewCoverage{ChunksTotal: 2, ChunksReviewed: 2, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
		CitationsRun:      true,
		CitationsVerified: 3, CitationsDropped: 2,
	})
	foreign := statusOpenResponse(t, service, jobID)
	if foreign.Coverage == nil || foreign.Coverage.CitationsVerified != nil || foreign.Coverage.CitationsDropped != nil {
		t.Fatalf("foreign admission leaked citation counts: %#v", foreign.Coverage)
	}
	if containsWarning(foreign.Warnings, warning) {
		t.Fatalf("foreign admission leaked the citation-drop warning: %#v", foreign.Warnings)
	}

	// An old recording without the fields still loads and restores as
	// verification not run: no counts, no warning.
	writeTestRecording(t, dir, openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", ModelStatus: "reviewed",
		Chunked: true, AdmissionID: admissionID,
		Coverage: &openReviewCoverage{ChunksTotal: 2, ChunksReviewed: 2, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
	})
	legacy := statusOpenResponse(t, service, jobID)
	if legacy.Coverage == nil || legacy.Coverage.CitationsVerified != nil || legacy.Coverage.CitationsDropped != nil {
		t.Fatalf("recording without citation fields restored counts: %#v", legacy.Coverage)
	}
	if containsWarning(legacy.Warnings, warning) {
		t.Fatalf("recording without citation fields restored the drop warning: %#v", legacy.Warnings)
	}
}

func warningCount(warnings []string, warning string) int {
	count := 0
	for _, entry := range warnings {
		if entry == warning {
			count++
		}
	}
	return count
}

func TestOpenReviewRecorderCloseDrainsInFlightWritesAndCancelsRetries(t *testing.T) {
	dir := recordingsTempDir(t)
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.terminalRetryDelay = 10 * time.Second

	writeStarted := make(chan struct{})
	allowWrite := make(chan struct{})
	var writesMu sync.Mutex
	writes := 0
	recorder.writeRecording = func(path string, record openReviewRecording) error {
		writesMu.Lock()
		writes++
		call := writes
		writesMu.Unlock()
		if call == 1 {
			close(writeStarted)
			<-allowWrite
			// Trigger a long-lived retry timer to verify close() cancels it promptly.
			return errors.New("injected transient write failure")
		}
		return writeOpenRecordingAtomic(path, record)
	}

	job := ReviewJob{
		JobID:       "open-0123456789abcdef01234585",
		Repository:  "org/repo",
		CommitSHA:   "abcdef1",
		Mode:        "review",
		admissionID: 1,
	}
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}

	go recorder.recordTerminal(job, result)
	<-writeStarted

	closeDone := make(chan struct{})
	go func() {
		recorder.close()
		close(closeDone)
	}()

	select {
	case <-closeDone:
		t.Fatal("close() returned while an in-flight terminal write was still blocked")
	case <-time.After(30 * time.Millisecond):
	}

	close(allowWrite)

	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("close() did not return promptly after in-flight write finished and retry timer cancelled")
	}

	// Late post-close terminal writes must be ignored without touching disk.
	recorder.recordTerminal(job, result)
	writesMu.Lock()
	gotWrites := writes
	writesMu.Unlock()
	if gotWrites != 1 {
		t.Fatalf("writeRecording called %d times after close(); want 1", gotWrites)
	}
}
