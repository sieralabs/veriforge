package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testRecordingInput() (openReviewInput, ReviewJob, ReviewResult) {
	input := openReviewInput{repository: "octo/repo", pullRequestURL: "https://github.com/octo/repo/pull/7", commitSHA: "0123456789abcdef0123456789abcdef01234567", mode: "review", contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}, warnings: []string{"diff input was truncated to the review content limits"}, truncated: true}
	pr := 7
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: input.repository, PullRequest: &pr, CommitSHA: input.commitSHA, Mode: input.mode, Contents: input.contents}
	result := ReviewResult{JobID: job.JobID, Status: StateQueued, Findings: []ReviewFinding{}}
	return input, job, result
}

func readTestRecording(t *testing.T, dir, jobID string) openReviewRecording {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, jobID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record openReviewRecording
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestOpenReviewRecorderStoresSubmissionAndTerminalOutcome(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, dir, job.JobID)
	if record.Status != StateQueued || record.Repository != input.repository || record.PullRequestURL != input.pullRequestURL || !record.Truncated || len(record.Warnings) != 1 {
		t.Fatalf("unexpected submission recording: %#v", record)
	}
	job.PullRequest = nil
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "defect", Evidence: "evidence"}}}
	recorder.recordTerminal(job, completed)
	record = readTestRecording(t, dir, job.JobID)
	if record.Status != StateCompleted || record.ModelStatus != "reviewed" || len(record.Findings) != 1 || record.CompletedAt == nil {
		t.Fatalf("terminal outcome missing: %#v", record)
	}
	if record.PullRequestURL != input.pullRequestURL || !record.Truncated || len(record.Warnings) != 1 {
		t.Fatalf("submission metadata was not preserved: %#v", record)
	}
	if record.ComparatorFetch.Status != comparatorFetchNotApplicable {
		t.Fatalf("unexpected comparator status: %#v", record.ComparatorFetch)
	}
}

func TestOpenReviewRecorderFetchesOnlyCodeRabbitComments(t *testing.T) {
	dir := t.TempDir()
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "api.github.com" || !strings.Contains(req.URL.Path, "/pulls/7/comments") {
			t.Fatalf("unexpected comparator request %s", req.URL)
		}
		body := `[{"id":1,"body":"coderabbit finding","path":"main.go","line":9,"diff_hunk":"@@ -1 +1 @@","html_url":"https://github.com/octo/repo/pull/7#discussion_r1","commit_id":"abc","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}},{"id":2,"body":"other","path":"main.go","line":10,"created_at":"2026-01-01T00:00:00Z","user":{"login":"other[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	recorder.recordSubmission(input, job, queued)
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	recorder.recordTerminal(job, result)
	record := readTestRecording(t, dir, job.JobID)
	if record.ComparatorFetch.Status != comparatorFetchSuccess || record.ComparatorFetch.FetchedAt == nil {
		t.Fatalf("comparator fetch not recorded: %#v", record.ComparatorFetch)
	}
	if len(record.ComparatorComments) != 1 || record.ComparatorComments[0].Author != codeRabbitAuthor || record.ComparatorComments[0].Line != 9 {
		t.Fatalf("unexpected comparator comments: %#v", record.ComparatorComments)
	}
}

func TestOpenReviewRecorderRetriesEmptyComparatorFetchOnce(t *testing.T) {
	dir := t.TempDir()
	github := newGitHubOpenClient()
	requests := 0
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		body := `[]`
		if requests > 1 {
			body = `[{"id":21,"body":"late coderabbit finding","path":"main.go","line":9,"commit_id":"0123456789abcdef0123456789abcdef01234567","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.comparatorRetryDelay = time.Millisecond
	input, job, queued := testRecordingInput()
	recorder.recordSubmission(input, job, queued)
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	recorder.recordTerminal(job, result)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		record := readTestRecording(t, dir, job.JobID)
		if len(record.ComparatorComments) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	record := readTestRecording(t, dir, job.JobID)
	t.Fatalf("late comparator comment was not recorded: %#v", record)
}

func TestClampRecordingTextBoundsEncodedBytes(t *testing.T) {
	clamped, truncated := clampRecordingText(strings.Repeat("€", 2000), maxComparatorCommentChars)
	if !truncated || len(clamped) > maxComparatorCommentChars || !utf8.ValidString(clamped) {
		t.Fatalf("clamped length=%d truncated=%v valid=%v", len(clamped), truncated, utf8.ValidString(clamped))
	}
}

func TestOpenReviewComparatorRetrySlotsAreAdmissionScoped(t *testing.T) {
	_, job, _ := testRecordingInput()
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	job.admissionID = 1
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted}
	recorder.scheduleComparatorRetry(job, result, time.Hour)
	replacement := cloneReviewJob(job)
	replacement.admissionID = 2
	recorder.scheduleComparatorRetry(replacement, result, time.Hour)
	recorder.comparatorRetryMu.Lock()
	defer recorder.comparatorRetryMu.Unlock()
	if len(recorder.comparatorRetries) != 2 {
		t.Fatalf("comparator retry slots = %#v, want one per admission", recorder.comparatorRetries)
	}
}

func TestOpenReviewRecorderRecoveryWaitsForComparatorRetryDeadline(t *testing.T) {
	input, job, queued := testRecordingInput()
	var requests atomic.Int32
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		body := `[]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	dir := t.TempDir()
	firstRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	firstRecorder.comparatorRetryDelay = time.Hour
	firstRecorder.recordSubmission(input, job, queued)
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	firstRecorder.recordTerminal(job, completed)
	if got := requests.Load(); got != 1 {
		t.Fatalf("test setup comparator requests = %d, want 1", got)
	}

	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "premature-comparator-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	secondRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	secondRecorder.comparatorRetryDelay = time.Hour
	secondRecorder.orchestrator = second
	secondRecorder.recoverTerminalRecordings(second)
	time.Sleep(30 * time.Millisecond)
	if got := requests.Load(); got != 1 {
		t.Fatalf("premature recovery comparator requests = %d, want 1", got)
	}
	record := readTestRecording(t, dir, job.JobID)
	if !record.ComparatorFetch.RetryPending {
		t.Fatalf("premature recovery cleared the pending comparator retry: %#v", record.ComparatorFetch)
	}
}

func TestAdmissionIDsResumeAfterPersistedRecordingsWithoutLifecycleState(t *testing.T) {
	dir := t.TempDir()
	input, job, _ := testRecordingInput()
	record := newOpenReviewRecording(job.JobID, 500, time.Now().UTC())
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.reserveRecordedAdmissions(orchestrator)
	job.Contents = input.contents
	if _, _, err := orchestrator.SubmitOwnedDeterministic(cloneReviewJob(job), "post-restart-admission", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	admissionID := orchestrator.jobs[scopedJobID(job.JobID, openReviewTenant)].admissionID
	if admissionID <= 500 {
		t.Fatalf("post-restart admission reused a persisted recording identifier: %d", admissionID)
	}
}

func TestAdmissionIDsIgnoreDerivedLegacyRecordingIDs(t *testing.T) {
	dir := t.TempDir()
	input, job, _ := testRecordingInput()
	derivedID := derivedAdmissionID("legacy-fingerprint", 1)
	record := newOpenReviewRecording(job.JobID, derivedID, time.Now().UTC())
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.reserveRecordedAdmissions(orchestrator)
	job.Contents = input.contents
	if _, _, err := orchestrator.SubmitOwnedDeterministic(cloneReviewJob(job), "post-legacy-derived-admission", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	admissionID := orchestrator.jobs[scopedJobID(job.JobID, openReviewTenant)].admissionID
	if admissionID != 1 {
		t.Fatalf("derived legacy recording advanced the sequential admission counter: %d", admissionID)
	}
}

func TestAdmissionIDsResumeAfterEvictionMarkersWithoutLifecycleState(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := testRecordingInput()
	if err := os.MkdirAll(recorder.evictionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recorder.evictionsDir(), job.JobID), []byte("500\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.reserveRecordedAdmissions(orchestrator)
	if _, _, err := orchestrator.SubmitOwnedDeterministic(cloneReviewJob(job), "post-restart-eviction-admission", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	admissionID := orchestrator.jobs[scopedJobID(job.JobID, openReviewTenant)].admissionID
	if admissionID <= 500 {
		t.Fatalf("post-restart admission reused an eviction marker identifier: %d", admissionID)
	}
}

func TestOpenReviewRecorderRecoveryRetriesPendingComparatorWithoutLifecycle(t *testing.T) {
	input, job, queued := testRecordingInput()
	var requests atomic.Int32
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		count := requests.Add(1)
		body := `[]`
		if count > 1 {
			body = `[{"id":23,"body":"recovered coderabbit finding","path":"main.go","line":1,"commit_id":"0123456789abcdef0123456789abcdef01234567","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	dir := t.TempDir()
	firstRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	firstRecorder.clock = func() time.Time { return time.Now().Add(-2 * time.Hour).UTC() }
	firstRecorder.recordSubmission(input, job, queued)
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	firstRecorder.recordTerminal(job, completed)
	if !readTestRecording(t, dir, job.JobID).ComparatorFetch.RetryPending {
		t.Fatal("test setup did not leave a pending comparator retry")
	}

	secondRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	secondRecorder.recoverComparatorRetries(nil)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		record := readTestRecording(t, dir, job.JobID)
		if record.ComparatorFetch.Status == comparatorFetchSuccess && len(record.ComparatorComments) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("pending comparator retry was not recovered without lifecycle state; requests=%d", requests.Load())
}

func TestOpenReviewRecorderRecoverySkipsPendingComparatorWithLifecycle(t *testing.T) {
	input, job, queued := testRecordingInput()
	var requests atomic.Int32
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`)), Header: make(http.Header)}, nil
	})
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.clock = func() time.Time { return time.Now().Add(-2 * time.Hour).UTC() }
	recorder.recordSubmission(input, job, queued)
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && requests.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if requests.Load() == 0 || !readTestRecording(t, dir, job.JobID).ComparatorFetch.RetryPending {
		t.Fatal("test setup did not leave a pending comparator retry")
	}
	requests.Store(0)

	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := orchestrator.SubmitOwnedDeterministic(cloneReviewJob(job), "idem-lifecycle", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	recorder.recoverComparatorRetries(orchestrator)
	time.Sleep(20 * time.Millisecond)
	if requests.Load() != 0 {
		t.Fatalf("lifecycle-backed retry was preempted by recording-only recovery: %d requests", requests.Load())
	}
}

func TestOpenReviewRecorderRecoveryRetriesInterruptedEmptyComparatorFetch(t *testing.T) {
	input, job, queued := testRecordingInput()
	requests := 0
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		body := `[]`
		if requests > 1 {
			body = `[{"id":22,"body":"late coderabbit finding","path":"main.go","line":9,"commit_id":"0123456789abcdef0123456789abcdef01234567","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	dir := t.TempDir()
	firstRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	firstRecorder.comparatorRetryDelay = time.Hour
	firstRecorder.clock = func() time.Time { return time.Now().Add(-2 * time.Hour).UTC() }
	firstRecorder.recordSubmission(input, job, queued)
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	firstRecorder.recordTerminal(job, completed)
	firstRecord := readTestRecording(t, dir, job.JobID)
	if !firstRecord.ComparatorFetch.RetryPending {
		t.Fatalf("empty comparator fetch did not mark retry pending: %#v", firstRecord.ComparatorFetch)
	}

	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "interrupted-comparator-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	secondRecorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	secondRecorder.orchestrator = second
	secondRecorder.recoverTerminalRecordings(second)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		record := readTestRecording(t, dir, job.JobID)
		if len(record.ComparatorComments) == 1 && !record.ComparatorFetch.RetryPending {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	record := readTestRecording(t, dir, job.JobID)
	t.Fatalf("interrupted empty comparator retry was not recovered: %#v", record.ComparatorFetch)
}

func TestOpenReviewRecordingDoesNotDowngradeTerminalState(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "low", Title: "done"}}}
	recorder.recordTerminal(job, completed)
	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, dir, job.JobID)
	if record.Status != StateCompleted || len(record.Findings) != 1 {
		t.Fatalf("queued submission downgraded terminal record: %#v", record)
	}
	if record.SubmittedAt.After(time.Now().UTC()) {
		t.Fatalf("invalid submission timestamp: %s", record.SubmittedAt)
	}
}

func TestOrchestratorFinishListenerObservesTerminalOutcome(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	events := make(chan ReviewResult, 1)
	o.addFinishListener(func(_ ReviewJob, result ReviewResult, _, _ time.Time) { events <- result })
	job := ReviewJob{JobID: "open-listener-test", Repository: "octo/repo", CommitSHA: "0123456789abcdef0123456789abcdef01234567", Mode: "review"}
	if _, _, err := o.Submit(job, "listener-key"); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, []ReviewFinding{{Severity: "low", Title: "finding", Validated: true}}, "reviewed", "muse-ember-1.1"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-events:
		if result.Status != StateCompleted || result.ModelStatus != "reviewed" || result.Model != "muse-ember-1.1" || len(result.Findings) != 1 {
			t.Fatalf("unexpected listener result: %#v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("finish listener was not invoked")
	}
}

func TestOrchestratorFinishListenerObservesCancellation(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	events := make(chan ReviewResult, 1)
	o.addFinishListener(func(_ ReviewJob, result ReviewResult, _, _ time.Time) { events <- result })
	job := ReviewJob{JobID: "open-listener-cancel", Repository: "octo/repo", CommitSHA: "0123456789abcdef0123456789abcdef01234567", Mode: "review"}
	if _, _, err := o.Submit(job, "listener-cancel-key"); err != nil {
		t.Fatal(err)
	}
	if err := o.Cancel(job.JobID); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-events:
		if result.Status != StateCancelled {
			t.Fatalf("unexpected cancellation result: %#v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("finish listener was not invoked for cancellation")
	}
}

func TestFinishListenerObservesRecoveredDirectoryConfirmation(t *testing.T) {
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, filepath.Join(t.TempDir(), "lifecycle.json"), PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan ReviewResult, 1)
	o.addFinishListener(func(_ ReviewJob, result ReviewResult, _, _ time.Time) { events <- result })
	job := ReviewJob{JobID: "open-listener-recovery", Repository: "octo/repo", CommitSHA: "0123456789abcdef0123456789abcdef01234567", Mode: "review"}
	if _, _, err := o.Submit(job, "listener-recovery-key"); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	o.store.syncDirectory = func(string) error { return errors.New("directory sync uncertain") }
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "muse-ember-1.1"); err == nil {
		t.Fatal("uncertain directory sync unexpectedly succeeded")
	}
	select {
	case result := <-events:
		t.Fatalf("listener fired before durability confirmation: %#v", result)
	default:
	}
	o.store.syncDirectory = syncDirectory
	if !o.retryPendingDirectorySyncs() {
		t.Fatal("directory confirmation was not retried")
	}
	select {
	case result := <-events:
		if result.Status != StateCompleted || result.Model != "muse-ember-1.1" {
			t.Fatalf("unexpected recovered listener result: %#v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("finish listener was not invoked after directory confirmation")
	}
}

func TestOpenReviewRecorderDoesNotAutoEnterBugBank(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	recordingDir := t.TempDir()
	input, job, _ := testRecordingInput()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "recording-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "muse-ember-1.1"); err != nil {
		t.Fatal(err)
	}

	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[
			{"id":11,"body":"current head finding","path":"main.go","line":3,"side":"RIGHT","diff_hunk":"@@ -1,3 +1,3 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}},
			{"id":12,"body":"old head finding","path":"main.go","line":3,"side":"RIGHT","diff_hunk":"@@ -1,3 +1,3 @@","commit_id":"9999999999999999999999999999999999999999","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}
		]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(recordingDir, github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "muse-ember-1.1", Findings: []ReviewFinding{}})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none before confirmed export; invalid=%d errors=%v", len(listed.Entries), listed.InvalidFiles, listed.Errors)
	}
	comparison := missedComparisonForRecorder(t, recorder, job.JobID)
	if comparison.Counts.CodeRabbitOnly != 2 || comparison.Counts.Matched != 0 {
		t.Fatalf("missed comparison = %#v, want both recorded comments as candidates", comparison.Counts)
	}
}

func TestOpenReviewRecorderRefreshUpdatesMissedComparison(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	input, job, _ := testRecordingInput()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "refresh-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	var fetches atomic.Int32
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		fetches.Add(1)
		body := `[{"id":61,"body":"unchecked error ignored here","path":"main.go","line":3,"side":"RIGHT","diff_hunk":"@@ -1,3 +1,3 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	admittedJob := reviewJobForRecord(o.jobs[scopedJobID(job.JobID, openReviewTenant)])
	o.mu.RUnlock()
	recorder.recordSubmission(input, admittedJob, ReviewResult{JobID: admittedJob.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(admittedJob, ReviewResult{JobID: admittedJob.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none before confirmed export", len(listed.Entries))
	}
	comparison := missedComparisonForRecorder(t, recorder, admittedJob.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 || comparison.Counts.Matched != 0 {
		t.Fatalf("initial comparison = %#v, want one missed candidate", comparison.Counts)
	}
	recorder.recordTerminal(admittedJob, ReviewResult{JobID: admittedJob.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}}})
	comparison = missedComparisonForRecorder(t, recorder, admittedJob.JobID)
	if comparison.Counts.Matched != 1 || comparison.Counts.CodeRabbitOnly != 0 {
		t.Fatalf("refreshed comparison = %#v, want the covering finding matched without a refetch", comparison.Counts)
	}
	if fetches.Load() != 1 {
		t.Fatalf("comparator fetches = %d, want 1 without a refetch on refresh", fetches.Load())
	}
}
func TestOpenReviewLiveEvictionAcknowledgesTerminalArchiveSkip(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 11
	recorder.recordSubmission(input, job, queued)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if !recorder.archiveAckedFor(job.JobID, job.admissionID) {
		t.Fatal("intentionally evicted terminal archive was not acknowledged")
	}
}

func TestOpenReviewArchiveAcknowledgementDoesNotRegress(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	jobID := "open-0123456789abcdef01234567"
	recorder.markArchiveAcked(jobID, 2)
	recorder.markArchiveAcked(jobID, 1)
	if !recorder.archiveAckedFor(jobID, 2) {
		t.Fatal("older archive acknowledgement overwrote the successor")
	}
	if recorder.archiveAckedFor(jobID, 1) {
		t.Fatal("older archive acknowledgement became current")
	}
	recorder.markArchiveAcked(jobID, 3)
	if !recorder.archiveAckedFor(jobID, 3) {
		t.Fatal("newer archive acknowledgement was not retained")
	}
}

func TestOpenReviewEvictionMarkerAppliesOnlyToEvictedAdmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 11
	recorder.recordSubmission(input, job, queued)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("evicted admission terminal recording was recreated: %v", err)
	}

	replacement := job
	replacement.admissionID = 12
	recorder.recordTerminalAttempt(replacement, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != 12 || record.Status != StateCompleted {
		t.Fatalf("replacement admission did not write its own recording: %#v", record)
	}
}

func TestOpenReviewLegacyEvictionDoesNotBlockReplacementAdmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := testRecordingInput()
	job.PullRequest = nil
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	recorder.recordTerminalAttempt(job, completed, 0)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(recorder.evictionsDir(), job.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "0" {
		t.Fatalf("legacy eviction marker = %q", strings.TrimSpace(string(marker)))
	}

	recorder.recordTerminalAttempt(job, completed, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("legacy admission replay recreated an evicted recording: %v", err)
	}
	replacement := job
	replacement.admissionID = 61
	recorder.recordTerminalAttempt(replacement, completed, 0)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != replacement.admissionID || record.Status != StateCompleted {
		t.Fatalf("legacy eviction blocked a replacement admission: %#v", record)
	}

	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	marker, err = os.ReadFile(filepath.Join(recorder.evictionsDir(), job.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "61" {
		t.Fatalf("replacement eviction marker = %q", strings.TrimSpace(string(marker)))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(replacement, completed, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("evicted replacement admission was recreated: %v", err)
	}
}

func TestOpenReviewDerivedEvictionMarkerUpgradesToReplacementAdmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.admissionID = 61
	recorder.recordSubmission(input, job, queued)
	if err := os.MkdirAll(recorder.evictionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	derivedID := derivedAdmissionID("legacy-fingerprint", 1)
	markerPath := filepath.Join(recorder.evictionsDir(), job.JobID)
	if err := os.WriteFile(markerPath, []byte(fmt.Sprintf("%d\n", derivedID)), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "61" {
		t.Fatalf("derived eviction marker did not upgrade to replacement admission: %q", strings.TrimSpace(string(marker)))
	}
}

func TestOpenReviewStaleAdmissionDoesNotClearReplacementEvictionMarker(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 11
	replacement := job
	replacement.admissionID = 12
	recorder.recordTerminalAttempt(replacement, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale admission recreated a replacement-evicted recording: %v", err)
	}
	marker, err := os.ReadFile(filepath.Join(recorder.evictionsDir(), job.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "12" {
		t.Fatalf("replacement eviction marker = %q", strings.TrimSpace(string(marker)))
	}
}

func TestOpenReviewEvictionReplacesMarkerFromOlderAdmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 11
	older := job
	replacement := job
	replacement.admissionID = 12
	if err := os.MkdirAll(recorder.evictionsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeOpenEvictionMarkerAtomic(filepath.Join(recorder.evictionsDir(), job.JobID), older.admissionID); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(replacement, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(recorder.evictionsDir(), job.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "12" {
		t.Fatalf("older eviction marker was not replaced: %q", strings.TrimSpace(string(marker)))
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(replacement, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("newer admission terminal recording was recreated after eviction: %v", err)
	}
}

func TestOpenReviewReplayDoesNotRecreateRecordingEvictedForSameAdmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.admissionID = 21
	recorder.recordSubmission(input, job, queued)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, queued)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("same-admission replay recreated an evicted recording: %v", err)
	}

	replacement := job
	replacement.admissionID = 22
	recorder.recordSubmission(input, replacement, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != 22 {
		t.Fatalf("new admission could not write after an older eviction: %#v", record)
	}
}

func TestOpenReviewReportRequiresExactAdmission(t *testing.T) {
	input, job, _ := testRecordingInput()
	job.Contents = input.contents
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "admission-report-first", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("first admission not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	first := reviewJobForRecord(o.jobs[scopedJobID(job.JobID, openReviewTenant)])
	o.mu.RUnlock()
	o.mu.Lock()
	delete(o.jobs, scopedJobID(job.JobID, openReviewTenant))
	delete(o.idempotency, "admission-report-first")
	o.mu.Unlock()
	if _, _, err := o.SubmitOwnedDeterministic(job, "admission-report-second", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok = o.claimNextQueued()
	if !ok {
		t.Fatal("replacement admission not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.reportForJob(openReviewTenant, first); ok {
		t.Fatal("replacement admission report was used for the earlier admission")
	}
	o.mu.RLock()
	second := reviewJobForRecord(o.jobs[scopedJobID(job.JobID, openReviewTenant)])
	o.mu.RUnlock()
	if _, ok := o.reportForJob(openReviewTenant, second); !ok {
		t.Fatal("exact admission report was not found")
	}
}

func TestOpenReviewReportLookupRejectsReplacementAdmission(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	_, job, _ := testRecordingInput()
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "admission-report-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	first, ok := o.job(scopedJobID(job.JobID, openReviewTenant))
	if !ok || first.admissionID == 0 {
		t.Fatalf("first admission missing: %#v", first)
	}
	o.mu.Lock()
	delete(o.jobs, scopedJobID(job.JobID, openReviewTenant))
	delete(o.idempotency, scopedIdempotencyKey("admission-report-key", openReviewTenant))
	o.mu.Unlock()
	if _, _, err := o.SubmitOwnedDeterministic(job, "admission-report-key-2", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok = o.claimNextQueued()
	if !ok {
		t.Fatal("replacement job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.reportForJob(openReviewTenant, first); ok {
		t.Fatal("replacement admission report matched the evicted admission")
	}
}

func TestOpenReviewRecorderComparesExactReviewNotNewestSharedHead(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	input, exactJob, _ := testRecordingInput()
	exactJob.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}}
	otherJob := cloneReviewJob(exactJob)
	otherJob.JobID = "open-" + strings.Repeat("2", 24)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(exactJob, "exact-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("exact job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.SubmitOwnedDeterministic(otherJob, "other-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok = o.claimNextQueued()
	if !ok {
		t.Fatal("other job not claimed")
	}
	covering := []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "missed current head finding", Validated: true}}
	if err := o.completeClaimedWithModel(claimed, covering, "reviewed", "other-model"); err != nil {
		t.Fatal(err)
	}
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[{"id":31,"body":"missed current head finding","path":"main.go","line":3,"side":"RIGHT","diff_hunk":"@@ -1,3 +1,3 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, exactJob, ReviewResult{JobID: exactJob.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(exactJob, ReviewResult{JobID: exactJob.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})
	// Record the newer same-head review with its covering finding too, so
	// the assertions below can distinguish the requested review from the
	// newest review on the head: a lookup that returned the newest
	// review would flip both outcomes.
	recorder.recordSubmission(input, otherJob, ReviewResult{JobID: otherJob.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(otherJob, ReviewResult{JobID: otherJob.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "other-model", Findings: covering})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none before confirmed export", len(listed.Entries))
	}
	comparison := missedComparisonForRecorder(t, recorder, exactJob.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 {
		t.Fatalf("comparison did not use the exact review report: %#v", comparison.Counts)
	}
	otherComparison := missedComparisonForRecorder(t, recorder, otherJob.JobID)
	if otherComparison.Counts.Matched != 1 || otherComparison.Counts.CodeRabbitOnly != 0 {
		t.Fatalf("comparison for the covering review did not classify the comment as matched: %#v", otherComparison.Counts)
	}
}

func TestOpenReviewRecorderSurfacesOmittedFileCommentAsMissedCandidate(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	input, job, _ := testRecordingInput()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "omitted-file-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[{"id":41,"body":"finding outside the reviewed excerpt","path":"omitted.go","line":2,"side":"RIGHT","diff_hunk":"@@ -1,2 +1,2 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none before confirmed export", len(listed.Entries))
	}
	comparison := missedComparisonForRecorder(t, recorder, job.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 {
		t.Fatalf("comment on an omitted file did not surface as a missed candidate: %#v", comparison.Counts)
	}
}

func TestOpenReviewReplayPreservesAdmittedMetadataInRecording(t *testing.T) {
	sha := strings.Repeat("4", 40)
	rawFails := true
	github := newGitHubOpenClient()
	github.client.Transport = openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse(openTestDiff), nil
		case request.URL.Host == "raw.githubusercontent.com":
			if rawFails {
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
			return openTestResponse("package main\n"), nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := &openReviewService{orchestrator: orchestrator, github: github, limiter: newIPRateLimiter(10, time.Hour), allowlist: parseIPAllowlist(""), waitTimeout: time.Second, recorder: recorder, preparationSlots: make(chan struct{}, 1)}
	handler := service.submitHandler()
	body := `{"pull_request_url":"https://github.com/o/r/pull/7","wait":false}`
	post := func() openReviewResponse {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.20:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("open submission status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var response openReviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	first := post()
	if len(first.Warnings) == 0 {
		t.Fatalf("first submission did not use fallback excerpts: %#v", first)
	}
	rawFails = false
	second := post()
	if second.JobID != first.JobID {
		t.Fatalf("replay did not resolve to the admitted job: %#v vs %#v", first, second)
	}
	record := readTestRecording(t, recorder.dir, first.JobID)
	if len(record.Warnings) != len(first.Warnings) || record.Warnings[0] != first.Warnings[0] || record.Truncated != first.Truncated {
		t.Fatalf("replay overwrote admitted metadata: first=%#v second=%#v record=%#v", first.Warnings, second.Warnings, record)
	}
}

func TestOpenReviewRecorderEvictsOldestRecordingsAtQuota(t *testing.T) {
	writeQueued := func(t *testing.T, recorder *openReviewRecorder, jobID string) int64 {
		t.Helper()
		input, job, result := testRecordingInput()
		job.JobID = jobID
		result.JobID = jobID
		recorder.recordSubmission(input, job, result)
		info, err := os.Stat(filepath.Join(recorder.dir, jobID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	ids := []string{"open-00000000000000000000000a", "open-00000000000000000000000b", "open-00000000000000000000000c"}

	t.Run("bytes", func(t *testing.T) {
		recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
		if err != nil {
			t.Fatal(err)
		}
		recorder.clock = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
		size := writeQueued(t, recorder, ids[0])
		recorder.maxTotalBytes = size*2 + 1
		writeQueued(t, recorder, ids[1])
		writeQueued(t, recorder, ids[2])
		if _, err := os.Stat(filepath.Join(recorder.dir, ids[0]+".json")); !os.IsNotExist(err) {
			t.Fatalf("oldest recording was not evicted: %v", err)
		}
		for _, id := range ids[1:] {
			if _, err := os.Stat(filepath.Join(recorder.dir, id+".json")); err != nil {
				t.Fatalf("newer recording missing: %v", err)
			}
		}
	})

	t.Run("files", func(t *testing.T) {
		recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
		if err != nil {
			t.Fatal(err)
		}
		recorder.maxFiles = 2
		for _, id := range ids {
			writeQueued(t, recorder, id)
		}
		if _, err := os.Stat(filepath.Join(recorder.dir, ids[0]+".json")); !os.IsNotExist(err) {
			t.Fatalf("oldest recording was not evicted at the file cap: %v", err)
		}
	})
}

func TestOpenReviewRecorderRecoveryRecreatesMissingNonEvictedRecording(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, queued)
	path := filepath.Join(dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "missing-recovery-key", openReviewTenant, openReviewJobMetadata{Truncated: input.truncated, Warnings: input.warnings}); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	snapshots := second.terminalSnapshotsForTenant(openReviewTenant)
	if len(snapshots) != 1 || snapshots[0].result.Status != StateCompleted || snapshots[0].job.JobID != job.JobID {
		t.Fatalf("terminal snapshots = %#v", snapshots)
	}
	if _, err := os.Stat(filepath.Join(dir, ".evicted", job.JobID)); !os.IsNotExist(err) {
		t.Fatalf("unexpected eviction marker before recovery: %v", err)
	}
	recorder.orchestrator = second
	recorder.recoverTerminalRecordings(second)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		body, err := os.ReadFile(path)
		if err == nil {
			var record openReviewRecording
			if err := json.Unmarshal(body, &record); err != nil {
				t.Fatal(err)
			}
			if record.Status == StateCompleted && record.Model == "exact-model" && record.Truncated {
				if !record.SubmittedAt.Equal(snapshots[0].createdAt) {
					t.Fatalf("recovered submitted_at = %s, want %s", record.SubmittedAt, snapshots[0].createdAt)
				}
				if record.CompletedAt == nil || !record.CompletedAt.Equal(snapshots[0].updatedAt) {
					t.Fatalf("recovered completed_at = %v, want %s", record.CompletedAt, snapshots[0].updatedAt)
				}
				return
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("missing non-evicted terminal recording was not recovered")
}

func TestOpenReviewRecorderRecoveryReplacesCompleteRecordingFromReusedAdmission(t *testing.T) {
	input, job, _ := testRecordingInput()
	job.PullRequest = nil
	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "reused-admission-key", openReviewTenant, openReviewJobMetadata{Truncated: input.truncated, Warnings: input.warnings}); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	snapshots := second.terminalSnapshotsForTenant(openReviewTenant)
	if len(snapshots) != 1 {
		t.Fatalf("terminal snapshots = %#v", snapshots)
	}

	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	staleJob := cloneReviewJob(job)
	staleJob.admissionID = snapshots[0].job.admissionID + 100
	staleResult := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "stale-model"}
	recorder.recordTerminal(staleJob, staleResult)
	path := filepath.Join(dir, job.JobID+".json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var before openReviewRecording
	if err := json.Unmarshal(body, &before); err != nil {
		t.Fatal(err)
	}
	if before.AdmissionID != staleJob.admissionID || !comparatorCollectionFinished(before.ComparatorFetch) {
		t.Fatalf("stale recording setup = %#v", before)
	}

	recorder.orchestrator = second
	recorder.recoverTerminalRecordings(second)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		body, err := os.ReadFile(path)
		if err == nil {
			var record openReviewRecording
			if err := json.Unmarshal(body, &record); err != nil {
				t.Fatal(err)
			}
			if record.AdmissionID == snapshots[0].job.admissionID && record.Model == "exact-model" && record.Truncated && comparatorCollectionFinished(record.ComparatorFetch) {
				return
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("complete recording from a reused admission was not replaced")
}

func TestOpenReviewRecorderPrunesEvictionMarkersForExpiredJobs(t *testing.T) {
	_, job, _ := testRecordingInput()
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.orchestrator = orchestrator
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "eviction-prune-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	orchestrator.mu.Lock()
	delete(orchestrator.jobs, scopedJobID(job.JobID, openReviewTenant))
	orchestrator.mu.Unlock()
	expired := time.Now().Add(-openEvictionMarkerMinRetention - time.Minute)
	if err := os.Chtimes(filepath.Join(dir, ".evicted", job.JobID), expired, expired); err != nil {
		t.Fatal(err)
	}
	otherJobID := "open-ffffffffffffffffffffffff"
	if err := recorder.markEvictedLocked([]string{otherJobID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".evicted", job.JobID)); !os.IsNotExist(err) {
		t.Fatalf("expired eviction marker was not pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".evicted", otherJobID)); err != nil {
		t.Fatalf("current eviction marker missing: %v", err)
	}
}

func TestOpenReviewFreshEvictionMarkerSurvivesLifecycleExpiry(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 31
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.orchestrator = orchestrator
	_, admittedJob, _, _, err := orchestrator.SubmitOwnedDeterministicSnapshot(job, "fresh-eviction-key", openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	job = admittedJob
	recorder.recordSubmission(input, job, queued)
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	orchestrator.mu.Lock()
	delete(orchestrator.jobs, scopedJobID(job.JobID, openReviewTenant))
	orchestrator.mu.Unlock()
	if err := recorder.markEvictedLocked([]string{"open-eeeeeeeeeeeeeeeeeeeeeeee"}); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("freshly evicted terminal recording was resurrected after lifecycle expiry: %v", err)
	}
}

func TestOpenReviewRecorderDoesNotRecreateEvictedRecording(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	recorder.recordSubmission(input, job, queued)
	path := filepath.Join(recorder.dir, job.JobID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 1)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("comparator retry resurrected an evicted recording: %v", err)
	}
}

func TestOpenReviewRecorderMergesTerminalOutcomeIntoLateSubmission(t *testing.T) {
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{{Severity: "low", Title: "finding", Validated: true}}}
	recorder.recordTerminal(job, completed)
	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.Status != StateCompleted || len(record.Findings) != 1 || !record.Truncated || len(record.Warnings) != 1 {
		t.Fatalf("late submission did not merge metadata with terminal outcome: %#v", record)
	}
}

func TestReviewedLineCoveredRejectsOmittedPlaceholderLines(t *testing.T) {
	content := "\n\nprintln(\"covered\")\n"
	if reviewedLineCovered(content, 1) || reviewedLineCovered(content, 2) {
		t.Fatal("placeholder or blank lines were treated as reviewer-visible")
	}
	if !reviewedLineCovered(content, 3) {
		t.Fatal("nonblank reviewed line was not covered")
	}
	if reviewedLineCovered(content, 4) {
		t.Fatal("line beyond reviewed content was covered")
	}
}

func TestOpenReviewRecorderSurfacesLineBeyondExcerptAsMissedCandidate(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	input, job, _ := testRecordingInput()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "beyond-excerpt-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[{"id":42,"body":"finding beyond the reviewed excerpt","path":"main.go","line":2,"side":"RIGHT","diff_hunk":"@@ -1,2 +1,2 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none before confirmed export", len(listed.Entries))
	}
	comparison := missedComparisonForRecorder(t, recorder, job.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 {
		t.Fatalf("comment beyond the reviewed excerpt did not surface as a missed candidate: %#v", comparison.Counts)
	}
}

func TestOpenReviewTerminalRecreationRestoresAdmittedMetadata(t *testing.T) {
	input, job, _ := testRecordingInput()
	metadata := openReviewJobMetadata{Truncated: input.truncated, Warnings: append([]string(nil), input.warnings...)}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "metadata-recreation-key", openReviewTenant, metadata); err != nil {
		t.Fatal(err)
	}
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.orchestrator = o
	job.PullRequest = nil
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})
	record := readTestRecording(t, recorder.dir, job.JobID)
	if !record.Truncated || len(record.Warnings) != 1 || record.Warnings[0] != input.warnings[0] {
		t.Fatalf("admitted input metadata was not restored: %#v", record)
	}
}

func TestOpenReviewTerminalReplayDoesNotDuplicateComparatorFetch(t *testing.T) {
	input, job, queued := testRecordingInput()
	requests := 0
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		body := `[{"id":51,"body":"coderabbit finding","path":"main.go","line":1,"commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}}
	recorder.recordSubmission(input, job, queued)
	recorder.recordTerminal(job, completed)
	recorder.recordTerminal(job, completed)
	if requests != 1 {
		t.Fatalf("comparator fetch count = %d, want 1", requests)
	}
}

func TestOpenReviewRecorderRetriesTerminalWriteFailure(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.terminalRetryDelay = time.Millisecond
	recorder.recordSubmission(input, job, queued)
	var failWrite atomic.Bool
	failWrite.Store(true)
	recorder.writeRecording = func(path string, record openReviewRecording) error {
		if failWrite.Load() {
			return errors.New("injected recording write failure")
		}
		return writeOpenRecordingAtomic(path, record)
	}
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}})
	if record := readTestRecording(t, dir, job.JobID); record.Status != StateQueued {
		t.Fatalf("first write did not leave the recording queued: %#v", record)
	}
	failWrite.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		record := readTestRecording(t, dir, job.JobID)
		if record.Status == StateCompleted {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	record := readTestRecording(t, dir, job.JobID)
	t.Fatalf("terminal write was not retried: %#v", record)
}

func TestOrchestratorFinishListenerObservesOwnedCancellation(t *testing.T) {
	_, job, _ := testRecordingInput()
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{Token: "owner-token", Principal: Principal{ID: "owner", TenantID: openReviewTenant, Repository: job.Repository, Role: RoleOwner}}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "owned-cancel-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	finished := make(chan ReviewResult, 1)
	orchestrator.addFinishListener(func(_ ReviewJob, result ReviewResult, _, _ time.Time) { finished <- result })
	if _, err := orchestrator.cancelOwned(job.JobID, openReviewTenant, authorizer.principals[0].Principal, authorizer); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-finished:
		if result.Status != StateCancelled || result.JobID != job.JobID {
			t.Fatalf("finish result = %#v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owned cancellation did not notify finish listeners")
	}
}

func TestOpenReviewRecorderRecoversPartialTerminalRecording(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "recovery-key", openReviewTenant, openReviewJobMetadata{Truncated: input.truncated, Warnings: input.warnings}); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	recordingDir := t.TempDir()
	recorder, err := newOpenReviewRecorder(recordingDir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, queued)
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	recorder.recoverTerminalRecordings(second)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		record := readTestRecording(t, recordingDir, job.JobID)
		if record.Status == StateCompleted && record.Model == "exact-model" && record.Truncated {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	record := readTestRecording(t, recordingDir, job.JobID)
	t.Fatalf("partial terminal recording was not recovered: %#v", record)
}

func TestOpenReviewRecorderRecoveryRespectsQuotaEviction(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 1
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.maxFiles = 1
	recorder.recordSubmission(input, job, queued)
	otherInput, otherJob, otherQueued := testRecordingInput()
	otherJob.JobID = "open-ffffffffffffffffffffffff"
	otherQueued.JobID = otherJob.JobID
	recorder.recordSubmission(otherInput, otherJob, otherQueued)
	path := filepath.Join(dir, job.JobID+".json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("test setup did not evict the first recording: %v", err)
	}

	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	first, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SubmitOwnedDeterministic(job, "evicted-recovery-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := first.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := first.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	recorder.recoverTerminalRecordings(second)
	time.Sleep(25 * time.Millisecond)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("recovery resurrected an intentionally evicted recording: %v", err)
	}
}

func TestOpenReviewDerivedLifecycleRecoveryRespectsLegacyEvictionMarker(t *testing.T) {
	input, job, _ := testRecordingInput()
	job.PullRequest = nil
	recordingDir := t.TempDir()
	recorder, err := newOpenReviewRecorder(recordingDir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(recorder.evictionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recorder.evictionsDir(), job.JobID), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	scopedID := scopedJobID(job.JobID, openReviewTenant)
	updatedAt := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	snapshot := persistedLifecycle{
		SchemaVersion: lifecycleSchemaVersion,
		Jobs: map[string]*reviewRecordDTO{
			scopedID: {
				Job:         ReviewJob{JobID: job.JobID, Repository: input.repository, CommitSHA: input.commitSHA, Mode: input.mode},
				State:       StateCompleted,
				Fingerprint: "legacy-fingerprint",
				Generation:  1,
				CreatedAt:   updatedAt.Add(-time.Minute),
				UpdatedAt:   updatedAt,
				ModelStatus: "reviewed",
				Model:       "legacy-model",
			},
		},
		Idempotency: map[string]string{},
		Owners:      map[string]string{scopedID: openReviewTenant},
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	lifecyclePath := filepath.Join(t.TempDir(), "lifecycle.json")
	if err := os.WriteFile(lifecyclePath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	orchestrator, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	loaded := orchestrator.jobs[scopedID]
	if loaded == nil || !admissionIDInDerivedRange(loaded.admissionID) {
		t.Fatalf("legacy lifecycle admission was not derived: %#v", loaded)
	}
	if orchestrator.nextAdmission != 1 {
		t.Fatalf("derived legacy admission advanced the sequential admission counter: %d", orchestrator.nextAdmission)
	}
	if !evictionAppliesToAdmission(0, loaded.admissionID) {
		t.Fatalf("legacy eviction marker does not apply to derived admission %d", loaded.admissionID)
	}

	recorder.recoverTerminalRecordings(orchestrator)
	time.Sleep(30 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(recordingDir, job.JobID+".json")); !os.IsNotExist(err) {
		t.Fatalf("derived legacy recovery resurrected an intentionally evicted recording: %v", err)
	}
}

func TestOpenReviewTerminalReplayRetriesFailedComparatorFetch(t *testing.T) {
	input, job, queued := testRecordingInput()
	requests := 0
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`{"message":"rate limited"}`)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{}}
	recorder.recordSubmission(input, job, queued)
	recorder.recordTerminal(job, completed)
	recorder.recordTerminal(job, completed)
	if requests != 2 {
		t.Fatalf("failed comparator fetch count = %d, want 2", requests)
	}
}

func TestOpenReviewTerminalResubmissionStartsNewAdmissionAndRefreshesRecording(t *testing.T) {
	input, job, queued := testRecordingInput()
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	_, firstJob, _, _, err := o.SubmitOwnedDeterministicSnapshot(job, "rerun-key", openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("first admission not claimed")
	}
	firstFindings := []ReviewFinding{{Severity: "low", Title: "first", Validated: true}}
	if err := o.completeClaimedWithModel(claimed, firstFindings, "reviewed", "first-model"); err != nil {
		t.Fatal(err)
	}

	github := newGitHubOpenClient()
	comparatorRequests := 0
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		comparatorRequests++
		body := `[{"id":1,"body":"coderabbit finding","path":"main.go","line":9,"diff_hunk":"@@ -1 +1 @@","html_url":"https://github.com/octo/repo/pull/7#discussion_r1","commit_id":"0123456789abcdef0123456789abcdef01234567","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	firstResult := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "first-model", Findings: firstFindings}
	recorder.recordSubmission(input, firstJob, queued)
	recorder.recordTerminal(firstJob, firstResult)

	secondSubmission, secondJob, _, duplicate, err := o.SubmitOwnedDeterministicSnapshot(job, "rerun-key", openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate || secondSubmission.Status != StateQueued {
		t.Fatalf("terminal resubmission did not start a new run: duplicate=%v result=%#v", duplicate, secondSubmission)
	}
	if secondJob.admissionID <= firstJob.admissionID {
		t.Fatalf("terminal resubmission reused admission %d after %d", secondJob.admissionID, firstJob.admissionID)
	}
	recorder.recordSubmission(input, secondJob, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != firstJob.admissionID || record.Status != StateCompleted || record.CompletedAt == nil || len(record.Findings) != 1 || record.Model != "first-model" {
		t.Fatalf("queued replacement destroyed the prior terminal recording: %#v", record)
	}

	secondFindings := []ReviewFinding{{Severity: "high", Title: "one", Validated: true}, {Severity: "medium", Title: "two", Validated: true}, {Severity: "low", Title: "three", Validated: true}}
	secondResult := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "second-model", Findings: secondFindings}
	recorder.recordTerminal(secondJob, secondResult)
	record = readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != secondJob.admissionID || record.Status != StateCompleted || record.Model != "second-model" || len(record.Findings) != 3 || record.CompletedAt == nil {
		t.Fatalf("second admission did not refresh the recording: %#v", record)
	}
	if record.ComparatorFetch.Status != comparatorFetchSuccess || len(record.ComparatorComments) != 1 {
		t.Fatalf("second admission did not refresh comparator comments: %#v", record.ComparatorFetch)
	}
	if comparatorRequests != 2 {
		t.Fatalf("comparator fetches = %d, want one per admission", comparatorRequests)
	}
}

func TestOpenReviewLegacyRecordingDoesNotAdoptReplacementRun(t *testing.T) {
	dir := t.TempDir()
	input, job, queued := testRecordingInput()
	job.admissionID = 41
	oldCompletedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	legacy := openReviewRecording{
		Version:         openRecordingVersion,
		JobID:           job.JobID,
		Status:          StateCompleted,
		Repository:      input.repository,
		PullRequest:     job.PullRequest,
		PullRequestURL:  input.pullRequestURL,
		CommitSHA:       input.commitSHA,
		Mode:            input.mode,
		ModelStatus:     "reviewed",
		Model:           "legacy-model",
		Findings:        []ReviewFinding{{Severity: "low", Title: "legacy", Validated: true}},
		CompletedAt:     &oldCompletedAt,
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		ComparatorComments: []openComparatorComment{{
			ID:        1,
			Author:    "coderabbitai[bot]",
			Body:      "legacy comparator",
			CreatedAt: oldCompletedAt,
		}},
		SubmittedAt: oldCompletedAt.Add(-time.Minute),
	}
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	github := newGitHubOpenClient()
	comparatorRequests := 0
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		comparatorRequests++
		body := `[{"id":2,"body":"fresh comparator","path":"main.go","line":9,"diff_hunk":"@@ -1 +1 @@","html_url":"https://github.com/octo/repo/pull/7#discussion_r2","commit_id":"0123456789abcdef0123456789abcdef01234567","created_at":"2026-01-01T01:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}

	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != 0 || record.Status != StateCompleted || record.CompletedAt == nil || *record.CompletedAt != oldCompletedAt || len(record.ComparatorComments) != 1 || record.ComparatorComments[0].Body != "legacy comparator" {
		t.Fatalf("queued replacement destroyed the legacy terminal recording: %#v", record)
	}

	newCompletedAt := oldCompletedAt.Add(time.Hour)
	job.submittedAt = newCompletedAt.Add(-time.Minute)
	job.completedAt = newCompletedAt
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "fresh-model", Findings: []ReviewFinding{{Severity: "medium", Title: "fresh", Validated: true}}})
	record = readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != job.admissionID || record.Model != "fresh-model" || len(record.Findings) != 1 || record.Findings[0].Title != "fresh" || record.CompletedAt == nil || *record.CompletedAt != newCompletedAt {
		t.Fatalf("legacy terminal data survived the replacement admission: %#v", record)
	}
	if comparatorRequests != 1 || len(record.ComparatorComments) != 1 || record.ComparatorComments[0].Body != "fresh comparator" {
		t.Fatalf("replacement admission reused the legacy comparator result: requests=%d comments=%#v", comparatorRequests, record.ComparatorComments)
	}
}

func TestOpenReviewSubmissionResetPreservesComparatorRetryBackoff(t *testing.T) {
	dir := t.TempDir()
	input, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 42
	fetchedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	legacy := openReviewRecording{
		Version:         openRecordingVersion,
		JobID:           job.JobID,
		Status:          StateCompleted,
		Repository:      input.repository,
		PullRequestURL:  input.pullRequestURL,
		CommitSHA:       input.commitSHA,
		Mode:            input.mode,
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchRateLimited, FetchedAt: &fetchedAt, RetryPending: true},
		SubmittedAt:     fetchedAt.Add(-time.Minute),
	}
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	recorder.writeRecording = func(path string, record openReviewRecording) error {
		err := writeOpenRecordingAtomic(path, record)
		writes.Add(1)
		return err
	}

	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && writes.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	if writes.Load() < 3 {
		t.Fatalf("terminal follow-up writes = %d, want 3", writes.Load())
	}

	record := readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != job.admissionID || !record.ComparatorFetch.RetryPending || record.ComparatorFetch.FetchedAt == nil || !record.ComparatorFetch.FetchedAt.Equal(fetchedAt) {
		t.Fatalf("submission reset did not preserve comparator retry backoff: %#v", record.ComparatorFetch)
	}
}

func TestOpenReviewRecordingPreservesTerminalRecordDuringReplacement(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "rerun-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	scopedID := scopedJobID(job.JobID, openReviewTenant)
	firstJob, ok := o.job(scopedID)
	if !ok {
		t.Fatal("first admitted job missing")
	}
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "first-model", Findings: []ReviewFinding{{Severity: "low", Title: "first", Validated: true}}}
	recorder.recordSubmission(input, firstJob, queued)
	recorder.recordTerminal(firstJob, completed)
	firstRecord := readTestRecording(t, recorder.dir, job.JobID)
	if firstRecord.AdmissionID != firstJob.admissionID || firstRecord.CompletedAt == nil {
		t.Fatalf("first admission was not recorded: %#v", firstRecord)
	}

	o.mu.Lock()
	delete(o.jobs, scopedID)
	delete(o.idempotency, scopedIdempotencyKey("rerun-key", openReviewTenant))
	delete(o.owners, scopedID)
	o.mu.Unlock()
	if _, _, err := o.SubmitOwnedDeterministic(job, "rerun-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	secondJob, ok := o.job(scopedID)
	if !ok || secondJob.admissionID == firstJob.admissionID {
		t.Fatalf("second admission missing or reused: %#v", secondJob.admissionID)
	}
	recorder.recordSubmission(input, secondJob, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != firstJob.admissionID || record.Status != StateCompleted || record.CompletedAt == nil || len(record.Findings) != 1 || record.Model != "first-model" {
		t.Fatalf("queued replacement destroyed the prior terminal recording: %#v", record)
	}
	secondCompleted := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "second-model", Findings: []ReviewFinding{{Severity: "medium", Title: "second", Validated: true}}}
	recorder.recordTerminal(secondJob, secondCompleted)
	record = readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != secondJob.admissionID || record.Status != StateCompleted || record.Model != "second-model" {
		t.Fatalf("second terminal outcome did not replace the prior recording: %#v", record)
	}
	recorder.recordTerminal(firstJob, completed)
	record = readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != secondJob.admissionID || record.Status != StateCompleted || record.Model != "second-model" {
		t.Fatalf("stale terminal outcome overwrote the new admission: %#v", record)
	}
}

func TestOpenReviewSubmissionDoesNotReplaceNewerAdmission(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	newerJob := cloneReviewJob(job)
	newerJob.admissionID = 2
	recorder.recordSubmission(input, newerJob, queued)
	olderJob := cloneReviewJob(job)
	olderJob.admissionID = 1
	recorder.recordSubmission(input, olderJob, queued)
	record := readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != 2 {
		t.Fatalf("older submission replaced newer admission: %#v", record)
	}
}

func TestOpenReviewQuotaFailureRemovesUnpublishedNewRecording(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	victimID := "open-000000000000000000000001"
	if err := os.WriteFile(filepath.Join(dir, victimID+".json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".evicted"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder.maxTotalBytes = 1
	input, job, queued := testRecordingInput()
	recorder.recordSubmission(input, job, queued)
	if _, err := os.Stat(filepath.Join(dir, job.JobID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new recording was retained after quota failure: %v", err)
	}
}

func TestOpenReviewStartupRecoveryAppliesConfiguredQuota(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	for _, jobID := range []string{"open-000000000000000000000001", "open-000000000000000000000002"} {
		if err := os.WriteFile(filepath.Join(dir, jobID+".json"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recorder.maxTotalBytes = 1
	recorder.recoverTerminalRecordings(NewOrchestrator(RetryPolicy{MaxAttempts: 1}))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	remaining := 0
	for _, entry := range entries {
		if openRecordingFilePattern.MatchString(entry.Name()) {
			remaining++
		}
	}
	if remaining != 1 {
		t.Fatalf("startup quota left %d recordings, want 1", remaining)
	}
}

func TestOpenReviewStartupRecoveryResumesInitialComparatorFetch(t *testing.T) {
	input, job, _ := testRecordingInput()
	dir := t.TempDir()
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[{"id":42,"body":"missed defect","path":"main.go","line":1,"side":"RIGHT","diff_hunk":"@@ -1 +1 @@","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording(job.JobID, 1, now)
	record.Status = StateCompleted
	record.Repository = job.Repository
	record.PullRequest = job.PullRequest
	record.CommitSHA = job.CommitSHA
	record.Mode = job.Mode
	record.Findings = []ReviewFinding{}
	record.CompletedAt = &now
	if err := writeOpenRecordingAtomic(filepath.Join(dir, job.JobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	recorder.recoverComparatorRetries(NewOrchestrator(RetryPolicy{MaxAttempts: 1}))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		updated := readTestRecording(t, dir, job.JobID)
		if updated.ComparatorFetch.Status == comparatorFetchSuccess && len(updated.ComparatorComments) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	updated := readTestRecording(t, dir, job.JobID)
	t.Fatalf("initial comparator fetch was not resumed: %#v", updated.ComparatorFetch)
}

func TestOpenInputMetadataRequiresMatchingAdmission(t *testing.T) {
	_, job, _ := testRecordingInput()
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "metadata-key", openReviewTenant, openReviewJobMetadata{Truncated: true}); err != nil {
		t.Fatal(err)
	}
	scoped := scopedJobID(job.JobID, openReviewTenant)
	orchestrator.mu.RLock()
	originalAdmission := orchestrator.jobs[scoped].admissionID
	orchestrator.mu.RUnlock()
	if _, ok := orchestrator.openInputMetadataForAdmission(scoped, originalAdmission); !ok {
		t.Fatal("matching admission metadata missing")
	}
	if _, ok := orchestrator.openInputMetadataForAdmission(scoped, originalAdmission+1); ok {
		t.Fatal("metadata returned for a different admission")
	}
}

func TestOpenReviewTerminalRecordingFitsEscapedEvidence(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.recordSubmission(input, job, queued)
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "defect", Evidence: strings.Repeat("<", 700000)}}})
	record := readTestRecording(t, dir, job.JobID)
	if record.Status != StateCompleted {
		t.Fatalf("terminal recording missing after escaped evidence fitting: %#v", record)
	}
	if len(record.Findings) == 0 || utf8.RuneCountInString(record.Findings[0].Evidence) >= 700000 {
		t.Fatalf("oversized evidence was not shortened: %#v", record.Findings)
	}
	if !record.Truncated || len(record.Warnings) == 0 {
		t.Fatalf("omission was not explicit: truncated=%v warnings=%#v", record.Truncated, record.Warnings)
	}
	body, err := os.ReadFile(filepath.Join(dir, job.JobID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxOpenRecordingBytes {
		t.Fatalf("recording remains too large: %d", len(body))
	}
}

func TestFitOpenReviewRecordDropsComparatorCommentsWithinEncodedBudget(t *testing.T) {
	input, job, _ := testRecordingInput()
	record := newOpenReviewRecording(job.JobID, 1, time.Now().UTC())
	record.Status = StateCompleted
	record.Repository = job.Repository
	record.CommitSHA = input.commitSHA
	record.Mode = input.mode
	record.ComparatorFetch.Status = comparatorFetchSuccess
	for i := 0; i < 200; i++ {
		record.ComparatorComments = append(record.ComparatorComments, openComparatorComment{ID: int64(i + 1), Author: codeRabbitAuthor, Path: "main.go", Line: 1, Body: strings.Repeat("<", 5000), CreatedAt: time.Now().UTC()})
	}
	fitOpenReviewRecord(&record)
	if !openReviewRecordFits(record) {
		t.Fatal("comparator comments do not fit the encoded recording budget")
	}
	shortened := len(record.ComparatorComments) > 0 && utf8.RuneCountInString(record.ComparatorComments[0].Body) < 5000
	if (len(record.ComparatorComments) == 200 && !shortened) || !record.ComparatorFetch.Truncated {
		t.Fatalf("comment content was not bounded and marked: count=%d shortened=%v fetch=%#v", len(record.ComparatorComments), shortened, record.ComparatorFetch)
	}
}

func TestOpenReviewRecoverySurfacesStoredComparatorCommentsWithoutRefetch(t *testing.T) {
	input, job, _ := testRecordingInput()
	dir := t.TempDir()
	var requests atomic.Int32
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, fmt.Errorf("unexpected GitHub request during recovery: %s", req.URL)
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording(job.JobID, 1, now)
	record.Status = StateCompleted
	record.Repository = job.Repository
	record.PullRequest = job.PullRequest
	record.CommitSHA = job.CommitSHA
	record.Mode = job.Mode
	record.ModelStatus = "reviewed"
	record.Findings = []ReviewFinding{}
	record.Contents = cloneContentsValue(job.Contents)
	record.FilesReviewed = len(job.Contents)
	record.ComparatorFetch = openComparatorFetch{Status: comparatorFetchSuccess, FetchedAt: &now}
	record.ComparatorComments = []openComparatorComment{{ID: 43, Author: codeRabbitAuthor, Path: "main.go", Line: 1, Side: "RIGHT", Body: "missed defect", CommitSHA: input.commitSHA, CreatedAt: now}}
	record.CompletedAt = &now
	if err := writeOpenRecordingAtomic(filepath.Join(dir, job.JobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	recorder.recoverComparatorRetries(orchestrator)
	comparison := missedComparisonForRecorder(t, recorder, job.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 {
		t.Fatalf("stored comparator comment did not surface as a missed candidate: %#v", comparison.Counts)
	}
	// Recovery work can run in a goroutine, so give any wrongly scheduled
	// fetch a bounded window to start before asserting that none did.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if requests.Load() != 0 {
			t.Fatalf("recovery refetched comparator comments from GitHub: %d requests", requests.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if requests.Load() != 0 {
		t.Fatalf("recovery refetched comparator comments from GitHub: %d requests", requests.Load())
	}
	comparison = missedComparisonForRecorder(t, recorder, job.JobID)
	if comparison.Counts.CodeRabbitOnly != 1 {
		t.Fatalf("stored comparator comment did not survive recovery: %#v", comparison.Counts)
	}
}
func TestOpenReviewTerminalUpdatesExistingRecordingAfterLifecycleEviction(t *testing.T) {
	input, job, _ := testRecordingInput()
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	job.admissionID = 7
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateQueued})
	job.PullRequest = nil
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	recorder.orchestrator = orchestrator
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}
	recorder.recordTerminalAttemptWithCreateAndTiming(job, result, 0, true, nil)
	record, exists, err := recorder.snapshot(job.JobID)
	if err != nil || !exists {
		t.Fatalf("recording missing after terminal update: exists=%v err=%v", exists, err)
	}
	if record.Status != StateCompleted {
		t.Fatalf("existing recording was not completed after lifecycle eviction: %#v", record.Status)
	}
}

func TestFitOpenReviewRecordDropsComparatorCommentsBeforeFindings(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording("fit-order", 1, now)
	record.Status = StateCompleted
	record.Repository = "o/r"
	record.CommitSHA = strings.Repeat("a", 40)
	record.Findings = []ReviewFinding{{Severity: "high", Title: strings.Repeat("t", 20000), Evidence: strings.Repeat("e", 20000), File: "main.go", Line: 1}}
	for i := 0; i < 4500; i++ {
		record.ComparatorComments = append(record.ComparatorComments, openComparatorComment{ID: int64(i + 1), Author: codeRabbitAuthor, Path: "main.go", Line: 1, Body: strings.Repeat("c", 1000), CommitSHA: record.CommitSHA, CreatedAt: now})
	}
	if openReviewRecordFits(record) {
		t.Fatal("oversized recording fixture unexpectedly fit")
	}
	originalEvidence := record.Findings[0].Evidence
	originalTitle := record.Findings[0].Title
	fitOpenReviewRecord(&record)
	if !openReviewRecordFits(record) {
		t.Fatal("recording still exceeds its encoded budget")
	}
	if record.Findings[0].Evidence != originalEvidence || record.Findings[0].Title != originalTitle {
		t.Fatal("findings were shortened even though dropping comparator comments was sufficient")
	}
	for _, warning := range record.Warnings {
		if warning == openRecordingFindingsTruncatedWarning {
			t.Fatalf("findings-truncated warning present although findings were intact: %#v", record.Warnings)
		}
	}
	foundIntactWarning := false
	for _, warning := range record.Warnings {
		if warning == openRecordingFindingsIntactWarning {
			foundIntactWarning = true
		}
	}
	if !foundIntactWarning {
		t.Fatalf("findings-intact warning missing although only comments were trimmed: %#v", record.Warnings)
	}
	if !openReviewRecordFits(record) {
		t.Fatal("recording with markers exceeds its encoded budget")
	}
	if len(record.ComparatorComments) == 4500 || !record.ComparatorFetch.Truncated {
		t.Fatalf("comparator comments were not shortened first: count=%d truncated=%v", len(record.ComparatorComments), record.ComparatorFetch.Truncated)
	}
}

func TestFitOpenReviewRecordIncludesBudgetWarningWithinLimit(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording("fit-warning", 1, now)
	record.Status = StateCompleted
	record.Repository = "o/r"
	record.CommitSHA = strings.Repeat("a", 40)
	record.Findings = []ReviewFinding{{Severity: "high", Title: strings.Repeat("t", maxOpenRecordingBytes), Evidence: strings.Repeat("e", maxOpenRecordingBytes), File: "main.go", Line: 1}}
	fitOpenReviewRecord(&record)
	if !openReviewRecordFits(record) {
		t.Fatalf("recording with warning exceeds budget: %d bytes", len(mustMarshalOpenRecording(t, record)))
	}
	if !record.Truncated || !strings.Contains(strings.Join(record.Warnings, "\n"), "recording size limit") {
		t.Fatalf("budget warning missing: truncated=%v warnings=%#v", record.Truncated, record.Warnings)
	}
	foundFindingsWarning := false
	for _, warning := range record.Warnings {
		if warning == openRecordingFindingsTruncatedWarning {
			foundFindingsWarning = true
		}
	}
	if !foundFindingsWarning {
		t.Fatalf("findings-truncated warning missing after finding text was clamped: %#v", record.Warnings)
	}
}

func TestFitOpenReviewRecordKeepsTrimMarkersAtWarningCap(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording("fit-cap", 1, now)
	record.Status = StateCompleted
	record.Repository = "o/r"
	record.CommitSHA = strings.Repeat("a", 40)
	record.Findings = []ReviewFinding{{Severity: "high", Title: strings.Repeat("t", maxOpenRecordingBytes), Evidence: strings.Repeat("e", maxOpenRecordingBytes), File: "main.go", Line: 1}}
	for i := 0; i < maxOpenInputWarnings; i++ {
		record.Warnings = append(record.Warnings, fmt.Sprintf("input warning %d", i))
	}
	fitOpenReviewRecord(&record)
	hasBudget, hasFindings := false, false
	for _, warning := range record.Warnings {
		if warning == openRecordingBudgetWarning {
			hasBudget = true
		}
		if warning == openRecordingFindingsTruncatedWarning {
			hasFindings = true
		}
	}
	if !hasBudget || !hasFindings {
		t.Fatalf("trim markers lost at the warning cap: budget=%v findings=%v warnings=%#v", hasBudget, hasFindings, record.Warnings)
	}
	if !openReviewRecordFits(record) {
		t.Fatalf("recording with markers at the cap exceeds budget: %d bytes", len(mustMarshalOpenRecording(t, record)))
	}
}

func mustMarshalOpenRecording(t *testing.T, record openReviewRecording) []byte {
	t.Helper()
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestOpenReviewComparatorWriteRetriesAreBounded(t *testing.T) {
	input, job, queued := testRecordingInput()
	var fetches atomic.Int32
	client := &githubOpenClient{client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		fetches.Add(1)
		body := `[{"id":43,"body":"missed defect","path":"main.go","line":1,"side":"RIGHT","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return openTestResponse(body), nil
	})}}
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, client)
	if err != nil {
		t.Fatal(err)
	}
	recorder.terminalRetryDelay = time.Millisecond
	baseWrite := recorder.writeRecording
	recorder.writeRecording = func(path string, record openReviewRecording) error {
		if record.ComparatorFetch.Status == comparatorFetchSuccess {
			return errors.New("injected comparator write failure")
		}
		return baseWrite(path, record)
	}
	recorder.recordSubmission(input, job, queued)
	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"})
	time.Sleep(100 * time.Millisecond)
	if got := fetches.Load(); got > maxOpenTerminalWriteRetries+1 {
		t.Fatalf("comparator write retries were not bounded: %d fetches", got)
	}
}

func TestOpenReviewComparatorFetchDoesNotBlockUnrelatedStripeWrites(t *testing.T) {
	input, template, queued := testRecordingInput()
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce atomic.Int32
	client := &githubOpenClient{client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if enteredOnce.CompareAndSwap(0, 1) {
			close(entered)
		}
		<-release
		return openTestResponse(`[]`), nil
	})}}
	recorder, err := newOpenReviewRecorder(dir, client)
	if err != nil {
		t.Fatal(err)
	}
	var first, second ReviewJob
	for i := 0; i < 2000 && (first.JobID == "" || second.JobID == ""); i++ {
		candidate := template
		id := fmt.Sprintf("open-%024x", i)
		candidate.JobID = id
		if first.JobID == "" {
			first = candidate
			continue
		}
		if recorder.terminalLock(first.JobID) == recorder.terminalLock(id) {
			second = candidate
		}
	}
	if first.JobID == "" || second.JobID == "" {
		t.Fatal("could not find two job IDs sharing a recorder stripe")
	}
	first.admissionID = 1
	second.admissionID = 2
	recorder.recordSubmission(input, first, queued)
	recorder.recordSubmission(input, second, queued)
	firstDone := make(chan struct{})
	go func() {
		recorder.recordTerminal(first, ReviewResult{JobID: first.JobID, Status: StateCompleted, ModelStatus: "reviewed"})
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("comparator fetch did not start")
	}
	second.PullRequest = nil
	secondDone := make(chan struct{})
	go func() {
		recorder.recordTerminal(second, ReviewResult{JobID: second.JobID, Status: StateCompleted, ModelStatus: "reviewed"})
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("unrelated terminal write stayed blocked behind comparator network fetch")
	}
	close(release)
	<-firstDone
}

func TestOpenReviewDuplicateTerminalDoesNotStartSecondComparatorFetch(t *testing.T) {
	input, job, queued := testRecordingInput()
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var fetches atomic.Int32
	client := &githubOpenClient{client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if fetches.Add(1) == 1 {
			close(entered)
			<-release
		}
		return openTestResponse(`[]`), nil
	})}}
	recorder, err := newOpenReviewRecorder(dir, client)
	if err != nil {
		t.Fatal(err)
	}
	job.admissionID = 1
	recorder.recordSubmission(input, job, queued)
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}
	firstDone := make(chan struct{})
	go func() {
		recorder.recordTerminal(job, result)
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first comparator fetch did not start")
	}
	secondDone := make(chan struct{})
	go func() {
		recorder.recordTerminal(job, result)
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("duplicate terminal callback did not return while the first fetch was in flight")
	}
	close(release)
	<-firstDone
	if got := fetches.Load(); got != 1 {
		t.Fatalf("duplicate terminal callback started another comparator fetch: %d fetches", got)
	}
}

func TestOpenReviewLegacyTerminalRecoveryPreservesInputMetadataWithoutAdmissionMetadata(t *testing.T) {
	dir := t.TempDir()
	input, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 43
	completedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	legacy := openReviewRecording{
		Version:         openRecordingVersion,
		JobID:           job.JobID,
		Status:          StateCompleted,
		Repository:      input.repository,
		CommitSHA:       input.commitSHA,
		Mode:            input.mode,
		Truncated:       true,
		Warnings:        []string{"legacy truncation warning"},
		SubmittedAt:     completedAt.Add(-time.Minute),
		CompletedAt:     &completedAt,
		ModelStatus:     "reviewed",
		Model:           "legacy-model",
		Findings:        []ReviewFinding{},
		FilesReviewed:   1,
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchNotApplicable},
	}
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, job.JobID+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}

	recorder.recordTerminal(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "recovered-model"})

	record := readTestRecording(t, dir, job.JobID)
	if !record.Truncated || len(record.Warnings) != 1 || record.Warnings[0] != "legacy truncation warning" {
		t.Fatalf("legacy input metadata was lost without admitted metadata: %#v", record)
	}
}

func TestOpenReviewTerminalCreatesRecordingAfterLifecycleEviction(t *testing.T) {
	input, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 31
	job.openInput = &openReviewJobMetadata{Truncated: true, Warnings: []string{"carried warning"}}
	submittedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	completedAt := submittedAt.Add(30 * time.Second)
	job.submittedAt = submittedAt
	job.completedAt = completedAt
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	recorder.orchestrator = NewOrchestrator(RetryPolicy{MaxAttempts: 1})

	recorder.recordTerminalAttemptWithCreateAndTiming(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}, 0, true, nil)

	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.Status != StateCompleted || record.AdmissionID != 31 || !record.Truncated || len(record.Warnings) != 1 || record.Warnings[0] != "carried warning" {
		t.Fatalf("terminal admission metadata was not carried after lifecycle eviction: %#v", record)
	}
	if record.SubmittedAt != submittedAt || record.CompletedAt == nil || *record.CompletedAt != completedAt {
		t.Fatalf("terminal lifecycle timestamps were not preserved: submitted=%s completed=%v", record.SubmittedAt, record.CompletedAt)
	}
	if len(record.Contents) != len(input.contents) {
		t.Fatalf("terminal contents were not preserved: %#v", record.Contents)
	}
}

func TestOpenReviewTerminalReplayUsesLifecycleCompletionTime(t *testing.T) {
	_, job, _ := testRecordingInput()
	job.PullRequest = nil
	job.admissionID = 32
	completedAt := time.Date(2026, 1, 1, 0, 2, 0, 0, time.UTC)
	job.submittedAt = completedAt.Add(-time.Minute)
	job.completedAt = completedAt
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}

	recorder.recordTerminalAttemptWithCreateAndTiming(job, result, 0, true, nil)

	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.CompletedAt == nil || *record.CompletedAt != completedAt {
		t.Fatalf("terminal replay used recorder time instead of lifecycle completion: %#v", record.CompletedAt)
	}
}

func TestOpenReviewQuotaFailureRestoresExistingRecording(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	recorder.recordSubmission(input, job, queued)
	path := filepath.Join(dir, job.JobID+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	victimID := "open-000000000000000000000001"
	if err := os.WriteFile(filepath.Join(dir, victimID+".json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".evicted"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder.maxTotalBytes = int64(len(before)) + 1

	recorder.recordTerminalAttemptWithCreateAndTiming(job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "defect", Evidence: strings.Repeat("evidence", 32)}}}, 0, true, nil)

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("existing recording was not restored after quota failure: before=%d after=%d", len(before), len(after))
	}
}

func TestOpenReviewTerminalRetriesHaveOneOwnerPerAdmission(t *testing.T) {
	input, job, queued := testRecordingInput()
	var fetches atomic.Int32
	client := &githubOpenClient{client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		fetches.Add(1)
		body := `[{"id":43,"body":"missed defect","path":"main.go","line":1,"side":"RIGHT","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return openTestResponse(body), nil
	})}}
	recorder, err := newOpenReviewRecorder(t.TempDir(), client)
	if err != nil {
		t.Fatal(err)
	}
	recorder.terminalRetryDelay = 20 * time.Millisecond
	baseWrite := recorder.writeRecording
	recorder.writeRecording = func(path string, record openReviewRecording) error {
		if record.ComparatorFetch.Status == comparatorFetchSuccess {
			return errors.New("injected comparator write failure")
		}
		return baseWrite(path, record)
	}
	job.admissionID = 41
	recorder.recordSubmission(input, job, queued)
	result := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed"}
	recorder.recordTerminal(job, result)
	recorder.recordTerminal(job, result)
	key := terminalRetryOwnerKey(job)
	deadline := time.Now().Add(2 * time.Second)
	exhausted := false
	for time.Now().Before(deadline) {
		recorder.terminalRetryMu.Lock()
		state := recorder.terminalRetries[key]
		exhausted = state != nil && state.exhausted
		recorder.terminalRetryMu.Unlock()
		if exhausted {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !exhausted {
		recorder.terminalRetryMu.Lock()
		state := recorder.terminalRetries[key]
		recorder.terminalRetryMu.Unlock()
		t.Fatalf("exhausted retry owner was not retained for the admission: %#v", state)
	}
	if got, wantAtMost := fetches.Load(), int32(maxOpenTerminalWriteRetries+2); got > wantAtMost {
		t.Fatalf("concurrent terminal callbacks restarted the retry budget: fetches=%d want_at_most=%d", got, wantAtMost)
	}
}

func TestPythonNumberedLineToGitLine(t *testing.T) {
	content := "// A\u2028B\nstatement()\n"
	if got, ok := pythonNumberedLineToGitLine(content, 3); !ok || got != 2 {
		t.Fatalf("python line 3 mapped to git line %d (ok=%v), want 2", got, ok)
	}
	for _, input := range []string{"first\nsecond\n", "first\r\nsecond\r\n"} {
		if got, ok := pythonNumberedLineToGitLine(input, 2); !ok || got != 2 {
			t.Fatalf("LF/CRLF line 2 mapped to %d (ok=%v) for %q", got, ok, input)
		}
	}
	if got, ok := pythonNumberedLineToGitLine(content, 300); ok {
		t.Fatalf("out-of-range line 300 mapped to git line %d, want unmappable", got)
	}
	// The empty logical line after a trailing LF has no Git line, while
	// a real third line maps normally.
	if got, ok := pythonNumberedLineToGitLine("alpha\nbeta\n", 3); ok {
		t.Fatalf("trailing-LF empty line 3 mapped to git line %d, want unmappable", got)
	}
	if got, ok := pythonNumberedLineToGitLine("alpha\nbeta\ngamma\n", 3); !ok || got != 3 {
		t.Fatalf("real line 3 mapped to %d (ok=%v), want 3", got, ok)
	}
	if got, ok := pythonNumberedLineToGitLine("", 1); ok {
		t.Fatalf("line 1 of an empty excerpt mapped to git line %d, want unmappable", got)
	}
	if got, ok := pythonNumberedLineToGitLine("alpha\n", 1); !ok || got != 1 {
		t.Fatalf("line 1 of a nonempty excerpt mapped to %d (ok=%v), want 1", got, ok)
	}
	// An unmappable finding reports an unknown line instead of being
	// moved to the excerpt's last Git line or keeping a model number
	// that matchers would compare against Git lines.
	findings := gitNumberedFindings(
		[]ReviewFinding{{Severity: "high", File: "pkg/main.py", Line: 300, Title: "defect"}},
		[]ReviewContentItem{{Path: "pkg/main.py", Content: "one\ntwo\nthree\n"}},
	)
	if len(findings) != 1 || findings[0].Line != 0 {
		t.Fatalf("out-of-range finding line was not reported unknown: %#v", findings)
	}
}

func TestGitNumberedFindingsNormalizesPathSpellings(t *testing.T) {
	contents := []ReviewContentItem{{Path: "pkg/main.py", Content: "first\u2028second\nthird\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "./pkg/main.py", Line: 3, Title: "defect"}}
	got := gitNumberedFindings(findings, contents)
	if len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("normalized excerpt lookup mapped line = %#v, want git line 2", got)
	}
}

func TestFitDoesNotMarkLegacyBudgetRecordingIntact(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := newOpenReviewRecording("fit-legacy", 1, now)
	record.Status = StateCompleted
	record.Repository = "o/r"
	record.CommitSHA = strings.Repeat("a", 40)
	record.Findings = []ReviewFinding{{Severity: "high", Title: "defect", Evidence: "evidence", File: "main.go", Line: 1}}
	record.Warnings = []string{openRecordingBudgetWarning}
	for i := 0; i < 4500; i++ {
		record.ComparatorComments = append(record.ComparatorComments, openComparatorComment{ID: int64(i + 1), Author: codeRabbitAuthor, Path: "main.go", Line: 1, Body: strings.Repeat("c", 1000), CommitSHA: record.CommitSHA, CreatedAt: now})
	}
	fitOpenReviewRecord(&record)
	for _, warning := range record.Warnings {
		if warning == openRecordingFindingsIntactWarning {
			t.Fatalf("legacy budget-trimmed recording marked intact on rewrite: %#v", record.Warnings)
		}
	}
}

func TestGitNumberedFindingsAmbiguousSuffixStaysUnconverted(t *testing.T) {
	contents := []ReviewContentItem{
		{Path: "src\\main.go", Content: "first\u2028second\nthird\n"},
		{Path: "src/main.go", Content: "x\ny\nz\n"},
		{Path: "vendor/main.go", Content: "first\u2028second\nthird\n"},
	}
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "defect"}}
	got := gitNumberedFindings(findings, contents)
	if len(got) != 1 || got[0].Line != 3 {
		t.Fatalf("ambiguous suffix resolution borrowed another file's line mapping: %#v", got)
	}
}

func TestGitNumberedFindingsExactRawPathBeatsAliasAmbiguity(t *testing.T) {
	contents := []ReviewContentItem{
		{Path: "src\\main.go", Content: "x\ny\nz\n"},
		{Path: "src/main.go", Content: "first\u2028second\nthird\n"},
	}
	findings := []ReviewFinding{{Severity: "high", File: "src/main.go", Line: 3, Title: "defect"}}
	got := gitNumberedFindings(findings, contents)
	if len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("exact raw path did not win over alias ambiguity: %#v", got)
	}
}

func TestGitNumberedFindingsBareNameResolvesRecordedPath(t *testing.T) {
	contents := []ReviewContentItem{{Path: "pkg/main.py", Content: "first\u2028second\nthird\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "main.py", Line: 3, Title: "defect"}}
	got := gitNumberedFindings(findings, contents)
	if len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("bare finding name did not resolve to the recorded path for line conversion: %#v", got)
	}
}

func TestGitNumberedFindingsAliasedPathsStayUnconverted(t *testing.T) {
	contents := []ReviewContentItem{
		{Path: "src\\main.go", Content: "first\u2028second\nthird\n"},
		{Path: "src/main.go", Content: "x\ny\nz\n"},
	}
	findings := []ReviewFinding{{Severity: "high", File: "src/main.go", Line: 3, Title: "defect"}}
	got := gitNumberedFindings(findings, contents)
	if len(got) != 1 || got[0].Line != 3 {
		t.Fatalf("aliased paths borrowed another file's line mapping: %#v", got)
	}
}

func TestOpenReviewComparatorComparisonUsesGitLineNumbers(t *testing.T) {
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	input, job, _ := testRecordingInput()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main // A\u2028B\nfunc main() {}\n"}}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.SubmitOwnedDeterministic(job, "git-line-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimedWithModel(claimed, []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "covered defect", Validated: true}}, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	github := newGitHubOpenClient()
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `[{"id":71,"body":"covered defect at this statement","path":"main.go","line":2,"side":"RIGHT","commit_id":"` + input.commitSHA + `","created_at":"2026-01-01T00:00:00Z","user":{"login":"coderabbitai[bot]"}}]`
		return openTestResponse(body), nil
	})
	recorder, err := newOpenReviewRecorder(t.TempDir(), github)
	if err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	admittedJob := reviewJobForRecord(o.jobs[scopedJobID(job.JobID, openReviewTenant)])
	o.mu.RUnlock()
	recorder.recordSubmission(input, admittedJob, ReviewResult{JobID: admittedJob.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	recorder.recordTerminal(admittedJob, ReviewResult{JobID: admittedJob.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "exact-model", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "covered defect", Validated: true}}})

	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 0 {
		t.Fatalf("bug bank entries = %d, want none for a matched comment", len(listed.Entries))
	}
	comparison := missedComparisonForRecorder(t, recorder, admittedJob.JobID)
	if comparison.Counts.Matched != 1 || comparison.Counts.CodeRabbitOnly != 0 {
		t.Fatalf("comment covered by the git-numbered model finding was not matched: %#v", comparison.Counts)
	}
	matchedLine := 0
	for _, item := range comparison.Items {
		if item.Classification == missedMatched && item.VeriforgeFinding != nil {
			matchedLine = item.VeriforgeFinding.Line
		}
	}
	if matchedLine != 2 {
		t.Fatalf("matched finding line = %d, want the git-numbered line 2", matchedLine)
	}
}

func TestOpenReviewIncompleteEvictionMarkerIsRepairedBeforeDeletion(t *testing.T) {
	input, job, queued := testRecordingInput()
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	job.admissionID = 51
	recorder.recordSubmission(input, job, queued)
	if err := os.MkdirAll(recorder.evictionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(recorder.evictionsDir(), job.JobID)
	if err := os.WriteFile(markerPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recorder.markEvictedLocked([]string{job.JobID}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	admissionID, valid := parseOpenEvictionMarker(body)
	if !valid || admissionID != job.admissionID {
		t.Fatalf("incomplete eviction marker was not repaired: body=%q admission=%d valid=%v", string(body), admissionID, valid)
	}
}

func TestOpenReviewSubmissionUsesAdmissionTimestamp(t *testing.T) {
	input, job, queued := testRecordingInput()
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	admittedAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	job.admissionID = 52
	job.submittedAt = admittedAt
	recorder.clock = func() time.Time { return admittedAt.Add(time.Hour) }
	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if !record.SubmittedAt.Equal(admittedAt) {
		t.Fatalf("submission timestamp = %s, want admission timestamp %s", record.SubmittedAt, admittedAt)
	}
	recorder.clock = func() time.Time { return admittedAt.Add(2 * time.Hour) }
	recorder.recordSubmission(input, job, queued)
	record = readTestRecording(t, recorder.dir, job.JobID)
	if !record.SubmittedAt.Equal(admittedAt) {
		t.Fatalf("replayed submission timestamp = %s, want admission timestamp %s", record.SubmittedAt, admittedAt)
	}
}

func TestOpenReviewTerminalAcceptsNewerAdmissionAfterLifecycleExpiry(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	job.admissionID = 61
	recorder.recordSubmission(input, job, queued)
	replacement := job
	replacement.admissionID = 62
	recorder.recordTerminalAttempt(replacement, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if record.AdmissionID != 62 || record.Status != StateCompleted {
		t.Fatalf("newer terminal admission was not accepted after lifecycle expiry: %#v", record)
	}
}

func TestOpenReviewFitIncludesUpdatedAtSize(t *testing.T) {
	_, job, _ := testRecordingInput()
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.UTC)
	recorder.clock = func() time.Time { return clock }
	build := func(evidenceChars int) openReviewRecording {
		record := newOpenReviewRecording(job.JobID, 71, clock.Add(-time.Second))
		record.Status = StateCompleted
		record.Repository = job.Repository
		record.CommitSHA = job.CommitSHA
		record.Mode = job.Mode
		record.ModelStatus = "reviewed"
		record.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "defect", Evidence: strings.Repeat("x", evidenceChars), Validated: true}}
		return record
	}
	low, high, best := 0, maxOpenRecordingBytes, -1
	for low <= high {
		middle := (low + high) / 2
		if openReviewRecordFits(build(middle)) {
			best = middle
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	if best < 0 {
		t.Fatal("no boundary payload fit the recording limit")
	}
	boundary := build(best)
	if !openReviewRecordFits(boundary) {
		t.Fatal("boundary payload did not fit before updated_at assignment")
	}
	withUpdatedAt := boundary
	withUpdatedAt.UpdatedAt = clock
	if openReviewRecordFits(withUpdatedAt) {
		t.Fatal("test payload does not cross the recording limit after updated_at assignment")
	}
	if _, err := recorder.updateWithCreate(job.JobID, true, true, 71, func(record *openReviewRecording) error {
		*record = boundary
		return nil
	}); err != nil {
		t.Fatalf("boundary recording was rejected after fitting: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(recorder.dir, job.JobID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxOpenRecordingBytes {
		t.Fatalf("fitted recording exceeds limit: %d", len(body))
	}
}

func TestOpenReviewLateSubmissionPreservesRecordingBudgetTruncation(t *testing.T) {
	input, job, queued := testRecordingInput()
	input.truncated = false
	input.warnings = nil
	job.PullRequest = nil
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("<", 700000)
	completed := ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 1, Title: "defect", Evidence: oversized, Validated: true}}}
	recorder.recordTerminal(job, completed)
	recorder.recordSubmission(input, job, queued)
	record := readTestRecording(t, recorder.dir, job.JobID)
	if !record.Truncated {
		t.Fatalf("late queued submission cleared recording-budget truncation: %#v", record)
	}
	found := false
	for _, warning := range record.Warnings {
		if warning == openRecordingBudgetWarning {
			found = true
		}
	}
	if !found {
		t.Fatalf("late queued submission dropped recording-budget warning: %#v", record.Warnings)
	}
	if len(record.Findings) != 1 || len(record.Findings[0].Evidence) >= len(oversized) {
		t.Fatalf("terminal-first fitted findings were not preserved: %#v", record.Findings)
	}
}

func TestAdmissionNewerThanComparesOriginBeforeValue(t *testing.T) {
	derived := derivedAdmissionID("legacy-fingerprint", 1)
	otherDerived := derivedAdmissionID("other-fingerprint", 1)
	cases := []struct {
		a, b uint64
		want bool
	}{
		{1, derived, true},
		{derived, 1, false},
		{derived, 0, true},
		{0, derived, false},
		{1, 0, true},
		{2, 1, true},
		{1, 2, false},
		{derived, otherDerived, false},
		{otherDerived, derived, false},
		{derived, derived, false},
	}
	for _, tc := range cases {
		if got := admissionNewerThan(tc.a, tc.b); got != tc.want {
			t.Fatalf("admissionNewerThan(%d, %d) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestOpenReviewDerivedTerminalDoesNotOverwriteSequentialSuccessor(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	successor := cloneReviewJob(job)
	successor.admissionID = 1
	recorder.recordSubmission(input, successor, queued)
	recorder.recordTerminalAttempt(successor, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "major", File: "main.go", Line: 1, Title: "successor"}}}, 0)
	predecessor := cloneReviewJob(job)
	predecessor.admissionID = derivedAdmissionID("legacy-fingerprint", 1)
	recorder.recordTerminalAttempt(predecessor, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{{Severity: "major", File: "main.go", Line: 1, Title: "predecessor"}}}, 0)
	record := readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != 1 || len(record.Findings) != 1 || record.Findings[0].Title != "successor" {
		t.Fatalf("derived predecessor overwrote sequential successor: %#v", record)
	}
}

func TestOpenReviewSequentialTerminalReplacesDerivedPredecessorPreservingRetry(t *testing.T) {
	input, job, queued := testRecordingInput()
	job.PullRequest = nil
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	predecessor := cloneReviewJob(job)
	predecessor.admissionID = derivedAdmissionID("legacy-fingerprint", 1)
	recorder.recordSubmission(input, predecessor, queued)
	fetchedAt := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if _, err := recorder.updateExisting(job.JobID, func(record *openReviewRecording) error {
		record.ComparatorFetch = openComparatorFetch{Status: comparatorFetchFailed, FetchedAt: &fetchedAt, RetryPending: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	successor := cloneReviewJob(job)
	successor.admissionID = 1
	recorder.recordTerminalAttempt(successor, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}, 0)
	record := readTestRecording(t, dir, job.JobID)
	if record.AdmissionID != 1 {
		t.Fatalf("sequential successor did not replace derived predecessor: %#v", record)
	}
	if !record.ComparatorFetch.RetryPending || record.ComparatorFetch.FetchedAt == nil || !record.ComparatorFetch.FetchedAt.Equal(fetchedAt) {
		t.Fatalf("pending comparator retry backoff was not preserved: %#v", record.ComparatorFetch)
	}
}

func TestPersistedHighBitAdmissionCounterDoesNotAllocateDerivedIDs(t *testing.T) {
	dir := t.TempDir()
	lifecyclePath := filepath.Join(dir, "lifecycle.json")
	snapshot := persistedLifecycle{
		SchemaVersion:  lifecycleSchemaVersion,
		Jobs:           map[string]*reviewRecordDTO{},
		Idempotency:    map[string]string{},
		NextGeneration: 1,
		NextAdmission:  derivedAdmissionID("legacy-fingerprint", 1),
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lifecyclePath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	orchestrator, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, lifecyclePath, PersistenceOptions{MaxJobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := testRecordingInput()
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "high-bit-counter-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	record, ok := orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	if !ok {
		t.Fatal("submitted job missing from lifecycle")
	}
	if record.admissionID == 0 || admissionIDInDerivedRange(record.admissionID) {
		t.Fatalf("fresh submission allocated a derived-range admission ID: %d", record.admissionID)
	}
}

func TestOpenReviewReadmissionWaitsForArchiveAcknowledgement(t *testing.T) {
	_, job, _ := testRecordingInput()
	job.PullRequest = nil
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	acked := false
	orchestrator.openArchiveAcked = func(jobID string, admissionID uint64) bool { return acked }
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "archive-gate-key", openReviewTenant); err != nil {
		t.Fatal(err)
	}
	claimed, ok := orchestrator.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := orchestrator.completeClaimedWithModel(claimed, nil, "reviewed", "exact-model"); err != nil {
		t.Fatal(err)
	}
	first, ok := orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	if !ok {
		t.Fatal("completed job missing")
	}
	// Archive write not yet acknowledged: resubmission replays the
	// completed admission instead of erasing it from lifecycle state.
	result, _, err := orchestrator.SubmitOwnedDeterministic(job, "archive-gate-key", openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StateCompleted {
		t.Fatalf("unacknowledged completion was readmitted: %#v", result)
	}
	still, _ := orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	if still.admissionID != first.admissionID {
		t.Fatalf("admission changed before archive acknowledgement: %d != %d", still.admissionID, first.admissionID)
	}
	acked = true
	result, _, err = orchestrator.SubmitOwnedDeterministic(job, "archive-gate-key", openReviewTenant)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StateQueued {
		t.Fatalf("acknowledged completion was not readmitted: %#v", result)
	}
	restarted, _ := orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	if restarted.admissionID == first.admissionID {
		t.Fatal("readmission did not allocate a new admission")
	}
}

func TestMergeRecordingJobPreservesTruncationForArchivedFindings(t *testing.T) {
	job := ReviewJob{JobID: "open-0123456789abcdef01234567", Repository: "org/repo", CommitSHA: strings.Repeat("a", 40)}
	saved := []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "trimmed finding", Evidence: "ev", Validated: true}}
	hasWarning := func(record openReviewRecording, warning string) bool {
		for _, candidate := range record.Warnings {
			if candidate == warning {
				return true
			}
		}
		return false
	}
	// A comparator retry recovering from the archive supplies a copy of
	// the saved (already truncated) findings: markers stay as saved.
	record := openReviewRecording{
		Warnings: []string{openRecordingBudgetWarning, openRecordingFindingsTruncatedWarning},
		Findings: cloneFindings(saved),
	}
	mergeRecordingJob(&record, job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: cloneFindings(saved)}, time.Now().UTC())
	if !hasWarning(record, openRecordingFindingsTruncatedWarning) {
		t.Fatalf("archived retry lost the truncation marker: %v", record.Warnings)
	}
	if hasWarning(record, openRecordingFindingsIntactWarning) {
		t.Fatalf("archived retry relabeled truncated findings as intact: %v", record.Warnings)
	}
	// Fresh findings recompute the marker: the truncated marker drops
	// and the budget warning gains its intact counterpart.
	record = openReviewRecording{
		Warnings: []string{openRecordingBudgetWarning, openRecordingFindingsTruncatedWarning},
		Findings: cloneFindings(saved),
	}
	fresh := []ReviewFinding{{Severity: "low", File: "other.go", Line: 1, Title: "fresh finding", Evidence: "ev", Validated: true}}
	mergeRecordingJob(&record, job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Findings: fresh}, time.Now().UTC())
	if hasWarning(record, openRecordingFindingsTruncatedWarning) {
		t.Fatalf("fresh findings kept the stale truncation marker: %v", record.Warnings)
	}
	if !hasWarning(record, openRecordingFindingsIntactWarning) {
		t.Fatalf("fresh findings missing intact marker: %v", record.Warnings)
	}
}

func TestOpenReviewRecorderSubmissionMarksReplacementFindingsIntact(t *testing.T) {
	dir := t.TempDir()
	github := newGitHubOpenClient()
	input, job, _ := testRecordingInput()
	commentBody := fmt.Sprintf(`[{"id":31,"user":{"login":%q},"path":"main.go","line":3,"body":"unchecked error return value ignored","commit_id":%q,"original_commit_id":%q,"side":"RIGHT"}]`, codeRabbitAuthor, input.commitSHA, input.commitSHA)
	github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(commentBody)), Header: make(http.Header)}, nil
	})
	recorder, err := newOpenReviewRecorder(dir, github)
	if err != nil {
		t.Fatal(err)
	}
	// The submission's terminal attempt runs in a goroutine: wait for
	// comparator collection to finish during cleanup too, so a timeout
	// failure cannot leave a write racing t.TempDir() cleanup.
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			record, exists, err := recorder.snapshot(job.JobID)
			if err == nil && exists && comparatorCollectionFinished(record.ComparatorFetch) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	saved := openReviewRecording{
		Version: openRecordingVersion, JobID: job.JobID, Status: StateCompleted, Repository: input.repository,
		PullRequest: job.PullRequest, CommitSHA: input.commitSHA, Mode: input.mode, ModelStatus: "reviewed",
		Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "trimmed finding", Evidence: "ev", Validated: true}},
		Warnings: []string{openRecordingBudgetWarning, openRecordingFindingsTruncatedWarning},
	}
	if err := writeOpenRecordingAtomic(filepath.Join(dir, job.JobID+".json"), saved); err != nil {
		t.Fatal(err)
	}
	fresh := []ReviewFinding{{Severity: "low", File: "other.go", Line: 1, Title: "fresh fitting finding", Evidence: "ev", Validated: true}}
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateCompleted, ModelStatus: "reviewed", Model: "m", Findings: fresh})
	deadline := time.Now().Add(5 * time.Second)
	for {
		record, exists, err := recorder.snapshot(job.JobID)
		if err == nil && exists && comparatorCollectionFinished(record.ComparatorFetch) {
			if len(record.Findings) != len(fresh) || (len(fresh) > 0 && record.Findings[0] != fresh[0]) {
				t.Fatalf("submission did not store the replacement findings: %#v", record.Findings)
			}
			has := func(warning string) bool {
				for _, candidate := range record.Warnings {
					if candidate == warning {
						return true
					}
				}
				return false
			}
			if !has(openRecordingBudgetWarning) || !has(openRecordingFindingsIntactWarning) || has(openRecordingFindingsTruncatedWarning) {
				t.Fatalf("replacement findings markers wrong: %v", record.Warnings)
			}
			if !missedFindingsIntact(record) {
				t.Fatalf("replacement findings not intact: %v", record.Warnings)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement findings not marked intact: exists=%v err=%v warnings=%v fetch=%+v", exists, err, record.Warnings, record.ComparatorFetch)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProbeScopeDecodesFieldsIndependently(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	jobID := "open-0123456789abcdef01234567"
	body := `{"repository":"org/repo","pull_request":"not-a-number","findings":"broken"}`
	if err := os.WriteFile(filepath.Join(dir, jobID+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	repository, pullRequest, err := recorder.probeScope(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if repository != "org/repo" {
		t.Fatalf("probeScope repository = %q, want org/repo", repository)
	}
	if pullRequest != nil {
		t.Fatalf("probeScope pull_request = %v, want nil for malformed field", *pullRequest)
	}
}

// --- Regression: chunked recordings satisfy the published schema ---

func TestOpenReviewRecordingCoverageMatchesPublishedSchema(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "contracts", "open-review-recording.schema.json")
	schemaBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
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
	coverageSchema, declared := schema.Properties["coverage"]
	if !declared {
		t.Fatal("recording schema does not declare an optional coverage object")
	}
	for _, field := range []string{"chunks_total", "chunks_reviewed", "chunks_failed", "files_total", "files_reviewed", "complete", "failed_chunks"} {
		if _, ok := coverageSchema.Properties[field]; !ok {
			t.Fatalf("recording coverage schema does not declare %q", field)
		}
	}
	var failedChunks struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(coverageSchema.Properties["failed_chunks"], &failedChunks); err != nil || failedChunks.Type != "array" {
		t.Fatalf("failed_chunks must be typed as an array: type=%q err=%v", failedChunks.Type, err)
	}
	if coverageSchema.AdditionalProperties == nil || *coverageSchema.AdditionalProperties {
		t.Fatal("coverage object must set additionalProperties to false")
	}

	// A recording with complete chunk coverage serializes only declared
	// keys, and failed_chunks serializes as [] — a clone or a nil list must
	// never turn it into null, which validating clients reject.
	recording := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
		Repository: "org/repo", CommitSHA: "0123456789abcdef0123456789abcdef01234567", Mode: "review",
		Findings: []ReviewFinding{}, FilesReviewed: 1, Truncated: false,
		Coverage:        &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 3, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
	}
	body, err := json.Marshal(recording)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for key := range wire {
		if _, declared := schema.Properties[key]; !declared {
			t.Fatalf("serialized recording emitted key %q that the published schema does not declare; validating clients reject the whole recording", key)
		}
	}
	if !strings.Contains(string(body), `"failed_chunks":[]`) {
		t.Fatalf("failed_chunks did not serialize as []: %s", body)
	}

	// The clone preserves an empty non-nil list instead of collapsing it to
	// a nil that marshals as null.
	cloned := cloneOpenReviewCoverage(recording.Coverage)
	if cloned.FailedChunks == nil {
		t.Fatal("clone turned an empty failed_chunks into nil")
	}
	clonedBody, err := json.Marshal(cloned)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(clonedBody), `"failed_chunks":[]`) {
		t.Fatalf("cloned coverage serialized failed_chunks as null: %s", clonedBody)
	}
}

// --- Regression: archive trimming is not admission truncation ---

func TestArchiveTrimmingDoesNotFlipCoverageComplete(t *testing.T) {
	// A fully reviewed chunked job whose recording JSON exceeds the archive
	// size limit: the fit pass drops the excerpts and sets the recording's
	// Truncated flag. That archive trimming says nothing about how much of
	// the input was admitted, so the coverage fallback must keep the stored
	// complete verdict; only admission truncation may flip it.
	recordings := t.TempDir()
	recorder, err := newOpenReviewRecorder(recordings, nil)
	if err != nil {
		t.Fatal(err)
	}
	coverage := &openReviewCoverage{ChunksTotal: 4, ChunksReviewed: 4, FilesTotal: 2, FilesReviewed: 2, Complete: true, FailedChunks: []int{}}
	jobID := "open-0123456789abcdef01234570"
	job := ReviewJob{
		JobID: jobID, Repository: "external/diff", CommitSHA: "diff-0001", Mode: "review", admissionID: 5,
		Contents: []ReviewContentItem{
			{Path: "a.txt", Content: strings.Repeat("x", 2100000)},
			{Path: "b.txt", Content: strings.Repeat("y", 2100000)},
		},
		openInput: &openReviewJobMetadata{Truncated: false, Coverage: cloneOpenReviewCoverage(coverage), Oversized: true},
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: jobID, Status: StateCompleted, Findings: []ReviewFinding{}}, 0)
	saved, exists, err := recorder.snapshot(jobID)
	if err != nil || !exists {
		t.Fatalf("recording snapshot missing: exists=%v err=%v", exists, err)
	}
	// The archive was trimmed (the excerpts were dropped to fit), but the
	// admission was not.
	if !saved.Truncated {
		t.Fatal("archive trim did not set the recording truncated flag; fixture premise broken")
	}
	if saved.AdmissionTruncated == nil || *saved.AdmissionTruncated {
		t.Fatalf("admission truncation not recorded separately: %+v", saved.AdmissionTruncated)
	}
	input := openInputFromRecording(saved)
	if input.truncated {
		t.Fatal("archive trimming leaked into the input truncation")
	}
	response := openResponseFor(input, openResultFromRecording(saved), openRateStatus{})
	if response.Coverage == nil || !response.Coverage.Complete {
		t.Fatalf("archive-trimmed but fully reviewed coverage = %#v; want complete", response.Coverage)
	}

	// An admission-truncated input keeps flipping the coverage to
	// incomplete: the flag separation must not weaken that.
	admissionTruncated := *job.openInput
	admissionTruncated.Truncated = true
	job2 := job
	job2.JobID = "open-0123456789abcdef01234571"
	job2.openInput = &admissionTruncated
	recorder.recordTerminalAttempt(job2, ReviewResult{JobID: job2.JobID, Status: StateCompleted, Findings: []ReviewFinding{}}, 0)
	saved2, exists, err := recorder.snapshot(job2.JobID)
	if err != nil || !exists {
		t.Fatalf("second recording snapshot missing: exists=%v err=%v", exists, err)
	}
	input2 := openInputFromRecording(saved2)
	if !input2.truncated {
		t.Fatal("admission truncation was lost")
	}
	response2 := openResponseFor(input2, openResultFromRecording(saved2), openRateStatus{})
	if response2.Coverage == nil || response2.Coverage.Complete {
		t.Fatalf("admission-truncated coverage = %#v; want incomplete", response2.Coverage)
	}
}

// --- Regression: no coverage evidence, no complete claim ---

func TestOversizedInputWithoutCoverageNeverReportsComplete(t *testing.T) {
	// An oversized (chunked-scale) admitted input with no stored coverage —
	// the state after a rollback dropped the coverage-bearing state — must
	// not report complete coverage from the completed status alone.
	contents := []ReviewContentItem{{Path: "big.txt", Content: strings.Repeat(strings.Repeat("x", 9993)+"\n", 169)}}
	if isSinglePassContents(contents) {
		t.Fatal("fixture must be chunked-scale")
	}
	input := openReviewInput{repository: "external/diff", commitSHA: "diff-0001", mode: "review", contents: contents}
	completed := ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted}
	coverage := openCoverageFor(input, completed)
	if coverage == nil || coverage.Complete {
		t.Fatalf("oversized input without coverage reported complete: %#v", coverage)
	}
	if coverage.ChunksReviewed != 0 || coverage.FilesReviewed != 0 {
		t.Fatalf("coverage without evidence claims reviewed work: %#v", coverage)
	}

	// Surviving coverage still wins over the fallback.
	withCoverage := input
	withCoverage.coverage = &openReviewCoverage{ChunksTotal: 21, ChunksReviewed: 21, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}}
	if coverage := openCoverageFor(withCoverage, completed); !coverage.Complete {
		t.Fatalf("surviving coverage lost: %#v", coverage)
	}

	// The recording fallback carries the same rule: a chunked-scale
	// recording without coverage never reports complete, and its surviving
	// coverage is preferred over a lifecycle fallback that lost it.
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
		Repository: "external/diff", CommitSHA: "diff-0001", Mode: "review",
		FilesReviewed: 2, Chunked: true,
	}
	recInput := openInputFromRecording(record)
	if !recInput.oversized {
		t.Fatal("chunked recording did not mark the input oversized")
	}
	if coverage := openCoverageFor(recInput, openResultFromRecording(record)); coverage == nil || coverage.Complete {
		t.Fatalf("chunked-scale recording without coverage reported complete: %#v", coverage)
	}
	lost := openReviewInput{repository: "external/diff", contents: []ReviewContentItem{}}
	applyRecordingCoverageFallback(&lost, openReviewRecording{Coverage: cloneOpenReviewCoverage(withCoverage.coverage)})
	if lost.coverage == nil || !lost.coverage.Complete {
		t.Fatalf("recording coverage not preferred over the lifecycle fallback: %#v", lost.coverage)
	}
	// An existing coverage is never replaced.
	kept := openReviewInput{coverage: cloneOpenReviewCoverage(withCoverage.coverage)}
	applyRecordingCoverageFallback(&kept, openReviewRecording{})
	if kept.coverage == nil {
		t.Fatal("existing coverage was replaced by the fallback")
	}
}

func TestMergeRecordingJobComparatorRetryKeepsSavedUnmappableMarkers(t *testing.T) {
	// A comparator retry recovers the findings from the archive: identical
	// values, but the JSON round trip lost the unexported lineUnmappable
	// flags. Re-storing them must not clear the recording's saved
	// unmappable-line indexes with an empty recomputation.
	findings := []ReviewFinding{
		{Severity: "high", File: "main.go", Line: 3, Title: "checked", Validated: true},
		{Severity: "low", File: "main.go", Line: 0, Title: "unchecked error ignored", Validated: true, lineUnmappable: true},
		{Severity: "low", File: "other.go", Line: 2, Title: "kept", Validated: true},
	}
	var record openReviewRecording
	record.Chunked = true
	setRecordingFindings(&record, findings)
	if len(record.UnmappableFindings) != 1 || record.UnmappableFindings[0] != 1 {
		t.Fatalf("unmappable indexes = %v; want [1]", record.UnmappableFindings)
	}
	encoded, err := json.Marshal(findings)
	if err != nil {
		t.Fatal(err)
	}
	var archived []ReviewFinding
	if err := json.Unmarshal(encoded, &archived); err != nil {
		t.Fatal(err)
	}
	job := ReviewJob{JobID: "retry-job"}
	completedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mergeRecordingJob(&record, job, ReviewResult{JobID: "retry-job", Status: StateCompleted, ModelStatus: "reviewed", Findings: archived}, completedAt)
	if len(record.UnmappableFindings) != 1 || record.UnmappableFindings[0] != 1 {
		t.Fatalf("comparator retry cleared the saved unmappable indexes: %v; want [1]", record.UnmappableFindings)
	}
	restored := recordedFindingsForComparison(record)
	if !restored[1].lineUnmappable {
		t.Fatal("restored index no longer flags the unmappable finding")
	}
	// Fresh findings (different values) still get their markers recomputed
	// from the in-memory flags instead of inheriting the saved indexes.
	fresh := append([]ReviewFinding(nil), archived...)
	fresh = append(fresh, ReviewFinding{Severity: "low", File: "new.go", Line: 0, Title: "new", Validated: true, lineUnmappable: true})
	mergeRecordingJob(&record, job, ReviewResult{JobID: "retry-job", Status: StateCompleted, ModelStatus: "reviewed", Findings: fresh}, completedAt)
	if len(record.UnmappableFindings) != 1 || record.UnmappableFindings[0] != 3 {
		t.Fatalf("fresh findings recomputed unmappable indexes = %v; want [3]", record.UnmappableFindings)
	}
}

func TestFitOpenReviewRecordDropsNegativeUnmappableIndexes(t *testing.T) {
	// A corrupt or hand-written recording can carry a negative unmappable
	// index; the budget trim drops it together with the out-of-range ones
	// instead of keeping it as a valid index into Findings.
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	big := newOpenReviewRecording("fit-negative-unmappable", 1, now)
	big.Status = StateCompleted
	big.Repository = "o/r"
	big.CommitSHA = strings.Repeat("a", 40)
	bigFindings := make([]ReviewFinding, 0, 40000)
	for i := 0; i < 40000; i++ {
		bigFindings = append(bigFindings, ReviewFinding{Severity: "high", File: fmt.Sprintf("file-%06d.go", i), Line: i + 1, Title: "t", Evidence: strings.Repeat("e", 40)})
	}
	setRecordingFindings(&big, bigFindings)
	big.UnmappableFindings = append(big.UnmappableFindings, -1, len(bigFindings))
	if openReviewRecordFits(big) {
		t.Fatal("fixture premise broken: the oversized recording fits its budget")
	}
	fitOpenReviewRecord(&big)
	if len(big.Findings) == len(bigFindings) {
		t.Fatal("fixture premise broken: no finding was dropped")
	}
	for _, index := range big.UnmappableFindings {
		if index < 0 || index >= len(big.Findings) {
			t.Fatalf("surviving unmappable index %d is outside the %d kept findings", index, len(big.Findings))
		}
	}
}

// --- Regression: unmappable-line markers survive the recording round trip ---

func TestRecordingFindingsRoundTripKeepsUnmappableMarkers(t *testing.T) {
	// ReviewFinding.lineUnmappable is unexported and never serialized with
	// the finding, so the recording stores the affected indexes:
	// setRecordingFindings derives them from the in-memory flags, and the
	// missed-findings comparison re-applies them from the indexes.
	findings := []ReviewFinding{
		{Severity: "high", File: "main.go", Line: 3, Title: "checked", Validated: true},
		{Severity: "low", File: "main.go", Line: 0, Title: "unchecked error ignored", Validated: true, lineUnmappable: true},
		{Severity: "low", File: "other.go", Line: 2, Title: "kept", Validated: true},
	}
	var record openReviewRecording
	record.Chunked = true
	setRecordingFindings(&record, findings)
	if len(record.UnmappableFindings) != 1 || record.UnmappableFindings[0] != 1 {
		t.Fatalf("unmappable indexes = %v; want [1]", record.UnmappableFindings)
	}
	// The JSON round trip loses the unexported flag; reading the recording
	// back must re-apply it from the stored indexes alone.
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded openReviewRecording
	if err := json.Unmarshal(encoded, &reloaded); err != nil {
		t.Fatal(err)
	}
	restored := recordedFindingsForComparison(reloaded)
	if !restored[1].lineUnmappable {
		t.Fatal("unmappable marker was not restored from the recording indexes")
	}
	if restored[0].lineUnmappable || restored[2].lineUnmappable {
		t.Fatal("mappable findings must not be marked unmappable")
	}

	// A budget trim keeps a prefix of the findings, so the surviving
	// indexes stay valid and the ones past the new end are dropped.
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	big := newOpenReviewRecording("fit-unmappable", 1, now)
	big.Status = StateCompleted
	big.Repository = "o/r"
	big.CommitSHA = strings.Repeat("a", 40)
	bigFindings := make([]ReviewFinding, 0, 40000)
	for i := 0; i < 40000; i++ {
		bigFindings = append(bigFindings, ReviewFinding{Severity: "high", File: fmt.Sprintf("file-%06d.go", i), Line: i + 1, Title: "t", Evidence: strings.Repeat("e", 40)})
	}
	bigFindings[0].lineUnmappable = true
	bigFindings[100].lineUnmappable = true
	bigFindings[39999].lineUnmappable = true
	setRecordingFindings(&big, bigFindings)
	if openReviewRecordFits(big) {
		t.Fatal("fixture premise broken: the oversized recording fits its budget")
	}
	fitOpenReviewRecord(&big)
	if len(big.Findings) == len(bigFindings) {
		t.Fatal("fixture premise broken: no finding was dropped")
	}
	seen := map[int]bool{}
	for _, index := range big.UnmappableFindings {
		if index < 0 || index >= len(big.Findings) {
			t.Fatalf("surviving unmappable index %d points past the %d kept findings", index, len(big.Findings))
		}
		seen[index] = true
	}
	if len(big.Findings) > 100 {
		if !seen[0] || !seen[100] {
			t.Fatalf("surviving unmappable indexes = %v; want 0 and 100 kept", big.UnmappableFindings)
		}
	}
	for _, index := range []int{0, 100, 39999} {
		if index < len(big.Findings) && !big.Findings[index].lineUnmappable {
			t.Fatalf("kept finding %d lost its in-memory unmappable flag", index)
		}
	}
}

func TestRecordTerminalPersistsCitationCounts(t *testing.T) {
	// The terminal recording persists the deterministic citation counts
	// from the admitted job metadata as their own fields, so a
	// recording-backed status keeps reporting a dropped citation after
	// lifecycle eviction. Single-pass stored coverage stays nil: the counts
	// never ride in the coverage object.
	recorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	jobID := "open-0123456789abcdef01234574"
	job := ReviewJob{
		JobID: jobID, Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", admissionID: 4,
		openInput: &openReviewJobMetadata{CitationsRun: true, CitationsVerified: 2, CitationsDropped: 1},
	}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: jobID, Status: StateCompleted, Findings: []ReviewFinding{}}, 0)
	saved, exists, err := recorder.snapshot(jobID)
	if err != nil || !exists {
		t.Fatalf("recording missing: exists=%v err=%v", exists, err)
	}
	if !saved.CitationsRun || saved.CitationsVerified != 2 || saved.CitationsDropped != 1 {
		t.Fatalf("citation counts = run=%v verified=%d dropped=%d; want run/2/1", saved.CitationsRun, saved.CitationsVerified, saved.CitationsDropped)
	}
	if saved.Coverage != nil || saved.Chunked {
		t.Fatalf("single-pass recording grew chunk markers: coverage=%#v chunked=%v", saved.Coverage, saved.Chunked)
	}
}
