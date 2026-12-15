package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// workerFindingsFor returns the standard success fixture echoing the
// request job ID, as the real AI service does (server.py result_for
// returns the pipeline result carrying the submitted job_id).
func workerFindingsFor(jobID string) string {
	return strings.Replace(workerTestFindingsJSON, `"job_id":"job-1"`, `"job_id":`+strconv.Quote(jobID), 1)
}

// workerTestFindingsJSON is the standard success fixture echoing the request
// job ID, as the real AI service does (server.py result_for returns the
// pipeline result carrying the submitted job_id). Both findings cite
// "package main" at main.go line 1 so they pass deterministic citation
// verification against the "package main" contents the tests dispatch.
const workerTestFindingsJSON = `{"job_id":"job-1","status":"completed","model_status":"reviewed","findings":[` +
	`{"severity":"high","file":"main.go","line":1,"title":"SQL injection risk","evidence":"package main","validated":true},` +
	`{"severity":"medium","file":"main.go","line":1,"title":"Missing error check","evidence":"package main","validated":false}` +
	`]}`

func newWorkerTestWorker(o *Orchestrator, url string) *reviewWorker {
	return newReviewWorkerWithTimeout(o, url, time.Millisecond, 5*time.Second)
}

func waitForStatus(t *testing.T, o *Orchestrator, jobID string, want JobState) ReviewResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if result, ok := o.Get(jobID); ok && result.Status == want {
			return result
		}
		time.Sleep(5 * time.Millisecond)
	}
	result, _ := o.Get(jobID)
	t.Fatalf("job %s did not reach status %s; last result = %#v", jobID, want, result)
	return ReviewResult{}
}

// --- Contents validation ---

func TestValidateReviewJobContentsLimits(t *testing.T) {
	base := func() ReviewJob {
		return ReviewJob{JobID: "job-1", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	}
	tooMany := base()
	for i := 0; i < maxReviewContents+1; i++ {
		tooMany.Contents = append(tooMany.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: "x"})
	}
	if err := validateReviewJob(tooMany); err == nil {
		t.Fatal("one contents item over the cap must be rejected")
	}

	oversized := base()
	oversized.Contents = []ReviewContentItem{{Path: "main.go", Content: strings.Repeat("x", maxChunkedReviewTotalContentChars+1)}}
	if err := validateReviewJob(oversized); err == nil {
		t.Fatal("content over 2000000 chars must be rejected")
	}
	// A single file between the single-pass per-item cap and the chunked
	// per-item cap is now valid: the worker splits it into chunks.
	chunked := base()
	chunked.Contents = []ReviewContentItem{{Path: "main.go", Content: strings.Repeat("x", maxReviewContentChars+1)}}
	if err := validateReviewJob(chunked); err != nil {
		t.Fatalf("content over the per-item single-pass cap must stay valid under the chunked caps: %v", err)
	}

	longPath := base()
	longPath.Contents = []ReviewContentItem{{Path: strings.Repeat("a", maxReviewContentPathChars+1), Content: "x"}}
	if err := validateReviewJob(longPath); err == nil {
		t.Fatal("path over 512 chars must be rejected")
	}

	emptyPath := base()
	emptyPath.Contents = []ReviewContentItem{{Path: "", Content: "x"}}
	if err := validateReviewJob(emptyPath); err == nil {
		t.Fatal("empty path must be rejected")
	}

	duplicate := base()
	duplicate.Contents = []ReviewContentItem{
		{Path: "main.go", Content: "package main"},
		{Path: "main.go", Content: "package main // second"},
	}
	if err := validateReviewJob(duplicate); err == nil {
		t.Fatal("duplicate contents paths must be rejected at admission")
	}

	// An explicitly empty excerpt stays valid; only a missing content
	// field is rejected (covered by the route cases above).
	emptyContent := base()
	emptyContent.Contents = []ReviewContentItem{{Path: "empty.go", Content: ""}}
	if err := validateReviewJob(emptyContent); err != nil {
		t.Fatalf("explicitly empty content must stay valid: %v", err)
	}

	exact := base()
	for i := 0; i < maxReviewContents; i++ {
		exact.Contents = append(exact.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: "x"})
	}
	exact.Contents[0] = ReviewContentItem{Path: strings.Repeat("a", maxReviewContentPathChars), Content: strings.Repeat("y", maxReviewContentChars)}
	if err := validateReviewJob(exact); err != nil {
		t.Fatalf("boundary-valid contents rejected: %v", err)
	}

	if err := validateReviewJob(base()); err != nil {
		t.Fatalf("job without contents must stay valid: %v", err)
	}
}

func TestReviewRouteRejectsInvalidContents(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"too_many_items", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[` +
			strings.Repeat(`{"path":"a.go","content":"x"},`, maxReviewContents) + `{"path":"a.go","content":"x"}]}`},
		{"oversized_content", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go","content":"` + strings.Repeat("x", maxChunkedReviewTotalContentChars+1) + `"}]}`},
		{"empty_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"","content":"x"}]}`},
		{"long_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"` + strings.Repeat("a", maxReviewContentPathChars+1) + `","content":"x"}]}`},
		{"unknown_content_field", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go","content":"x","extra":1}]}`},
		{"missing_content", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go"}]}`},
		{"missing_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"content":"package a"}]}`},
		{"non_string_content", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go","content":7}]}`},
		{"duplicate_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"main.go","content":"package main"},{"path":"main.go","content":"package main // second"}]}`},
		{"null_contents", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			newHandler().ServeHTTP(rec, req)
			assertErrorResponse(t, rec, http.StatusBadRequest)
		})
	}
}

func TestReviewRouteAcceptsContents(t *testing.T) {
	body := `{"job_id":"job-contents","repository":"org/repo","commit_sha":"abcdef1","mode":"review","files":["main.go"],"contents":[{"path":"main.go","content":"package main"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result ReviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.JobID != "job-contents" || result.Status != StateQueued {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestDecodeReviewJobAcceptsOmittedAndEmptyContents(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"omitted", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`},
		{"empty_array", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			job, err := decodeReviewJob(rec, req)
			if err != nil {
				t.Fatalf("decodeReviewJob rejected %s contents: %v", tc.name, err)
			}
			if len(job.Contents) != 0 {
				t.Fatalf("contents = %#v", job.Contents)
			}
		})
	}
}

// --- Findings mapping ---

func TestMapAIFindingsDropsInvalidFindings(t *testing.T) {
	in := []aiFinding{
		{Severity: "high", File: "main.go", Line: 12, Title: "Real issue", Evidence: "bad query", Validated: true},
		{Severity: "bogus", File: "a.go", Line: 1, Title: "bad severity"},
		{Severity: "low", File: "", Line: 1, Title: "missing file"},
		{Severity: "low", File: "a.go", Line: 1, Title: ""},
		{Severity: "low", File: "a.go", Line: 0, Title: "zero line"},
		{Severity: "low", File: "a.go", Line: -3, Title: "negative line"},
		{Severity: " info ", File: "b.go", Line: 2, Title: "note", Evidence: "fyi"},
	}
	got := mapAIFindings(in)
	if len(got) != 2 {
		t.Fatalf("mapped = %#v; want 2 valid findings", got)
	}
	if got[0] != (ReviewFinding{Severity: "high", File: "main.go", Line: 12, Title: "Real issue", Evidence: "bad query", Validated: false}) {
		t.Fatalf("first mapped finding = %#v", got[0])
	}
	if got[1].Severity != "info" || got[1].Validated {
		t.Fatalf("second mapped finding = %#v", got[1])
	}
	if empty := mapAIFindings(nil); len(empty) != 0 {
		t.Fatalf("nil input mapped to %#v", empty)
	}
}

// --- Worker happy path ---

func TestReviewWorkerHappyPathCompletesWithFindings(t *testing.T) {
	var sawJob ReviewJob
	var mu sync.Mutex
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/analyze" {
			t.Errorf("ai path = %s", r.URL.Path)
		}
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		mu.Lock()
		sawJob = job
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	job := testJob()
	job.Files = []string{"main.go"}
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main\nfunc main() {}"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if result.ModelStatus != "reviewed" {
		t.Fatalf("model_status = %q; want reviewed (propagated from the AI response)", result.ModelStatus)
	}
	if len(result.Findings) != 2 {
		t.Fatalf("findings = %#v; want 2", result.Findings)
	}
	want0 := ReviewFinding{Severity: "high", File: "main.go", Line: 1, Title: "SQL injection risk", Evidence: "package main", Validated: true, CitationVerified: true}
	if result.Findings[0] != want0 {
		t.Fatalf("finding[0] = %#v; want %#v", result.Findings[0], want0)
	}
	if !result.Findings[1].Validated || !result.Findings[1].CitationVerified {
		t.Fatalf("finding[1] = %#v; want citation-verified", result.Findings[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sawJob.Contents) != 1 || sawJob.Contents[0].Path != "main.go" || sawJob.Contents[0].Content != "package main\nfunc main() {}" {
		t.Fatalf("ai service did not receive contents: %#v", sawJob.Contents)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 1 {
		t.Fatalf("attempts = %d; want 1", attempts)
	}
}

func TestReviewWorkerNoContentsCompletesWithZeroFindings(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","findings":[]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if result.Findings == nil || len(result.Findings) != 0 {
		t.Fatalf("findings = %#v; want non-nil empty", result.Findings)
	}
}

func TestReviewWorkerDropsInvalidFindingsButCompletes(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","findings":[` +
			`{"severity":"bogus","file":"a.go","line":1,"title":"bad severity"},` +
			`{"severity":"low","file":"b.go","line":0,"title":"zero line"},` +
			`{"severity":"info","file":"c.go","line":2,"title":"kept","evidence":"func main() {}","validated":true}` +
			`]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "c.go", Content: "package main\nfunc main() {}"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if len(result.Findings) != 1 || result.Findings[0].Title != "kept" || !result.Findings[0].Validated || !result.Findings[0].CitationVerified {
		t.Fatalf("findings = %#v; want only the valid, citation-verified one", result.Findings)
	}
}

// --- Worker failure / retry ---

func TestReviewWorkerRetriesAfterFailureThenCompletes(t *testing.T) {
	var calls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if len(result.Findings) != 2 {
		t.Fatalf("findings = %#v; want 2 after retry", result.Findings)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 2 {
		t.Fatalf("attempts = %d; want 2", attempts)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("ai calls = %d; want 2", got)
	}
}

func TestReviewWorkerFailsAfterExhaustingRetries(t *testing.T) {
	var calls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateFailed)
	if len(result.Findings) != 0 {
		t.Fatalf("failed job findings = %#v; want none", result.Findings)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 2 {
		t.Fatalf("attempts = %d; want 2", attempts)
	}
	// Give the worker a moment to prove it does not retry past MaxAttempts.
	time.Sleep(100 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("ai calls = %d; want exactly MaxAttempts (2)", got)
	}
}

func TestReviewWorkerNetworkErrorFailsAfterRetries(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	// Nothing listens here: connection refused on every attempt.
	w := newWorkerTestWorker(o, "http://127.0.0.1:1/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateFailed)
	if attempts, _ := o.Attempts("job-1"); attempts != 2 {
		t.Fatalf("attempts = %d; want 2 (result %#v)", attempts, result)
	}
}

func TestReviewWorkerInvalidResponseFailsAfterRetries(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"not_json", `not json`},
		{"failed_status", `{"job_id":"job-1","status":"failed","findings":[],"error":{"code":"x","message":"y","retryable":true}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ai.Close()
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
			if _, _, err := o.Submit(testJob(), ""); err != nil {
				t.Fatal(err)
			}
			w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go w.run(ctx)
			waitForStatus(t, o, "job-1", StateFailed)
		})
	}
}

func TestReviewWorkerNeverProcessesCancelledJob(t *testing.T) {
	var calls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Cancel("job-1"); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	// Run several ticks; the cancelled job must stay cancelled and untouched.
	for i := 0; i < 20; i++ {
		if w.processOnce(ctx) {
			t.Fatal("worker claimed a cancelled job")
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("ai calls = %d; want 0 for cancelled job", got)
	}
	result, _ := o.Get("job-1")
	if result.Status != StateCancelled {
		t.Fatalf("status = %s; want %s", result.Status, StateCancelled)
	}
}

func TestReviewWorkerPersistsFindingsAcrossRestart(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	opts := PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(job, "persist-key"); err != nil {
		t.Fatal(err)
	}

	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)
	waitForStatus(t, o, "job-1", StateCompleted)
	cancel()

	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := recovered.Get("job-1")
	if !ok || result.Status != StateCompleted || len(result.Findings) != 2 {
		t.Fatalf("recovered result = %#v, ok=%v", result, ok)
	}
	if result.ModelStatus != "reviewed" {
		t.Fatalf("recovered model_status = %q; want reviewed (must survive restart)", result.ModelStatus)
	}
	if !result.Findings[0].Validated || !result.Findings[0].CitationVerified {
		t.Fatalf("recovered finding must keep its citation verification: %#v", result.Findings[0])
	}
	// Contents survive the round trip for idempotent replay fingerprinting.
	stored, ok := recovered.job("job-1")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("recovered job contents = %#v, ok=%v", stored.Contents, ok)
	}
}

// --- End to end over HTTP ---

func TestReviewWorkerEndToEndOverHTTP(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		if len(job.Contents) != 1 || job.Contents[0].Path != "main.go" {
			t.Errorf("ai request contents = %#v", job.Contents)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerFindingsFor(job.JobID)))
	}))
	defer ai.Close()

	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	authorizer, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(orchestrator, authorizer)
	w := newWorkerTestWorker(orchestrator, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	authed := func(req *http.Request) *http.Request {
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("X-Veriforge-Tenant", "test-tenant")
		return req
	}
	body := `{"job_id":"e2e-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","files":["main.go"],"contents":[{"path":"main.go","content":"package main"}]}`
	submit := authed(httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, submit)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		status := authed(httptest.NewRequest(http.MethodGet, "/v1/reviews/e2e-1", nil))
		statusRec := httptest.NewRecorder()
		handler.ServeHTTP(statusRec, status)
		if statusRec.Code != http.StatusOK {
			t.Fatalf("status lookup = %d, body = %s", statusRec.Code, statusRec.Body.String())
		}
		var result ReviewResult
		if err := json.Unmarshal(statusRec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Status == StateCompleted {
			if len(result.Findings) != 2 || result.Findings[0].Severity != "high" || !result.Findings[0].Validated || !result.Findings[0].CitationVerified {
				t.Fatalf("completed result = %#v", result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never completed; last result = %#v", result)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// --- Networking / env default ---

func TestAIAnalyzeURLFromEnvDefaultsToComposeService(t *testing.T) {
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", "")
	if got := aiAnalyzeURLFromEnv(); got != "http://ai:8090/v1/analyze" {
		t.Fatalf("default analyze URL = %q; want http://ai:8090/v1/analyze", got)
	}
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", "http://localhost:9999/v1/analyze")
	if got := aiAnalyzeURLFromEnv(); got != "http://localhost:9999/v1/analyze" {
		t.Fatalf("configured analyze URL = %q", got)
	}
	if got := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "").analyzeURL; got != "http://ai:8090/v1/analyze" {
		t.Fatalf("worker default URL = %q", got)
	}
}

func TestStagingComposeLetsPlatformReachAIAndBoundedOpenReviewEgress(t *testing.T) {
	// Walk up from this package directory to the repository root.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "docker-compose.staging.yml")); err == nil {
			data, err := os.ReadFile(filepath.Join(dir, "docker-compose.staging.yml"))
			if err != nil {
				t.Fatal(err)
			}
			compose := string(data)
			if !strings.Contains(compose, "VERIFORGE_AI_ANALYZE_URL") || !strings.Contains(compose, "http://ai:8090/v1/analyze") {
				t.Fatal("compose must set VERIFORGE_AI_ANALYZE_URL with the ai service default")
			}
			platformBlock := composeBlock(compose, "  platform:")
			if platformBlock == "" || !strings.Contains(platformBlock, "ai_net") {
				t.Fatalf("platform service must join ai_net:\n%s", platformBlock)
			}
			if !strings.Contains(platformBlock, "egress_net") {
				t.Fatalf("platform must join egress_net for fixed-host public GitHub review input:\n%s", platformBlock)
			}
			if strings.Contains(platformBlock, "ports:") {
				t.Fatalf("platform must stay unpublished on the host:\n%s", platformBlock)
			}
			dashboardBlock := composeBlock(compose, "  dashboard:")
			if !strings.Contains(dashboardBlock, "platform_net") {
				t.Fatalf("dashboard must join platform_net for the open-review proxy:\n%s", dashboardBlock)
			}
			aiBlock := composeBlock(compose, "  ai:")
			if !strings.Contains(aiBlock, "egress_net") {
				t.Fatalf("ai service must keep egress_net:\n%s", aiBlock)
			}
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("docker-compose.staging.yml not found above package directory")
		}
		dir = parent
	}
}

// composeBlock returns the service block starting at header (e.g. "  ai:") up
// to the next service/network header at the same indentation.
func composeBlock(compose, header string) string {
	start := strings.Index(compose, header)
	if start < 0 {
		return ""
	}
	rest := compose[start+len(header):]
	end := len(rest)
	for _, marker := range []string{"\n  platform:", "\n  ai:", "\n  security:", "\n  dashboard:", "\nnetworks:"} {
		if idx := strings.Index(rest, marker); idx >= 0 && idx < end {
			end = idx
		}
	}
	return rest[:end]
}

// --- Finding 1: aggregate content budget ---

func TestValidateReviewJobAggregateContentLimit(t *testing.T) {
	base := func() ReviewJob {
		return ReviewJob{JobID: "job-agg", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	}
	// Just above the chunked 2,000,000-character aggregate budget:
	// maxReviewContents files of 105,000 characters each pass every
	// per-file limit but must be rejected at admission, otherwise accepted
	// jobs could plan far more chunks than the worker will ever review.
	above := base()
	for i := 0; i < maxReviewContents; i++ {
		above.Contents = append(above.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", 105000)})
	}
	if err := validateReviewJob(above); err == nil {
		t.Fatal("contents totaling 2100000 chars must be rejected at admission")
	}

	// Exactly at the chunked total cap stays valid when the split stays
	// within the chunk cap: each file is a 40,000-character line, so the
	// maxReviewContents files total exactly 2,000,000 characters and pack
	// ten per 400,000-character chunk (5 chunks — with the raised
	// per-call budget the 20-chunk cap cannot bind at the admission total,
	// because every split segment is at most 200,000 runes and two of them
	// fit in every 400,000-rune chunk).
	atLimit := base()
	for i := 0; i < maxReviewContents; i++ {
		atLimit.Contents = append(atLimit.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", maxChunkedReviewTotalContentChars/maxReviewContents)})
	}
	if total := func() int {
		sum := 0
		for _, item := range atLimit.Contents {
			sum += len([]rune(item.Content))
		}
		return sum
	}(); total != maxChunkedReviewTotalContentChars {
		t.Fatalf("test fixture totals %d chars; want exactly %d", total, maxChunkedReviewTotalContentChars)
	}
	if err := validateReviewJob(atLimit); err != nil {
		t.Fatalf("contents totaling exactly 2000000 chars must stay valid: %v", err)
	}
	if plan := len(planJobChunks(atLimit.Contents)); plan != maxChunkedReviewTotalContentChars/maxReviewTotalContentChars {
		t.Fatalf("at-limit fixture plans %d chunks; want exactly %d", plan, maxChunkedReviewTotalContentChars/maxReviewTotalContentChars)
	}

	// One character over the chunked total is rejected.
	justOver := base()
	for i := 0; i < maxReviewContents; i++ {
		justOver.Contents = append(justOver.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", 100001)})
	}
	if err := validateReviewJob(justOver); err == nil {
		t.Fatal("contents totaling more than the 2000000-char chunked cap must be rejected")
	}

	// With the raised per-call budget (200,000 per item, 400,000 in total,
	// 400,000 per chunk) a job at the 2,000,000-character admission total
	// can no longer plan more than maxChunkedReviewChunks raw chunks:
	// every split segment is at most 200,000 runes, so at least two
	// segments pack into every 400,000-rune chunk. The plan-over-cap
	// admission guard remains for masked-content growth and legacy
	// persisted jobs; the boundary that still binds is the single-pass
	// per-call total — exactly at it the job stays one call, one character
	// over it moves to the chunked path while remaining valid at admission.
	atPerCallTotal := base()
	for i := 0; i < maxReviewContents; i++ {
		atPerCallTotal.Contents = append(atPerCallTotal.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", maxReviewTotalContentChars/maxReviewContents)})
	}
	if !isSinglePassContents(atPerCallTotal.Contents) {
		t.Fatal("contents at exactly the per-call total cap must stay single-pass")
	}
	overPerCallTotal := base()
	for i := 0; i < maxReviewContents; i++ {
		overPerCallTotal.Contents = append(overPerCallTotal.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", maxReviewTotalContentChars/maxReviewContents+1)})
	}
	if isSinglePassContents(overPerCallTotal.Contents) {
		t.Fatal("contents over the per-call total cap must go to the chunked path")
	}
	if err := validateReviewJob(overPerCallTotal); err != nil {
		t.Fatalf("contents over the per-call total but within the chunked caps must stay valid: %v", err)
	}
}

func TestReviewRouteRejectsAggregateOverLimit(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"job_id":"job-agg","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[`)
	for i := 0; i < maxReviewContents; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"path":"f` + strconv.Itoa(i) + `.go","content":"` + strings.Repeat("x", 105000) + `"}`)
	}
	sb.WriteString(`]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(sb.String()))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
}

// --- Finding 2: coordinated timeout covers slow provider responses ---

func TestReviewWorkerCompletesSlowProviderResponse(t *testing.T) {
	// The AI service budget is 60s per attempt with one retry; the default
	// worker HTTP timeout (defaultWorkerHTTPTimeout) must exceed that, and
	// a response slower than the old 15s cutoff must still complete. The
	// test uses a short absolute delay with a client timeout comfortably
	// above it, so it stays fast while proving >15s-class latency works by
	// construction (timeout > delay > old cutoff proportion is covered by
	// TestDefaultWorkerTimeoutCoversAIBudgets).
	if defaultWorkerHTTPTimeout <= 125*time.Second {
		t.Fatalf("default worker timeout = %v; must cover two 60s AI attempts plus headroom", defaultWorkerHTTPTimeout)
	}
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1200 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	// Timeout comfortably above the artificial delay, with the production
	// default also above it: a worker stuck at the old 15s would still pass
	// this delay, so the default-value assertion above is what pins the fix.
	w := newReviewWorkerWithTimeout(o, ai.URL+"/v1/analyze", time.Millisecond, 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if len(result.Findings) != 2 {
		t.Fatalf("slow response findings = %#v; want 2", result.Findings)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 1 {
		t.Fatalf("attempts = %d; want 1 (no timeout retry)", attempts)
	}
}

func TestDefaultWorkerTimeoutCoversAIBudgets(t *testing.T) {
	// AI service: server.py keeps its pipeline timeout 30s above the
	// provider socket timeout (DEFAULT_TIMEOUT_SECONDS = 300s in
	// model_adapter.py) with one retry, so two 330-second attempts must
	// fit inside the platform deadline.
	if defaultWorkerHTTPTimeout < 660*time.Second {
		t.Fatalf("defaultWorkerHTTPTimeout = %v; want >= 660s to cover 2 x 330s AI attempts", defaultWorkerHTTPTimeout)
	}
	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "90s")
	if got := workerHTTPTimeoutFromEnv(); got != 90*time.Second {
		t.Fatalf("env timeout override = %v; want 90s", got)
	}
	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "not-a-duration")
	if got := workerHTTPTimeoutFromEnv(); got != defaultWorkerHTTPTimeout {
		t.Fatalf("invalid env timeout = %v; want default %v", got, defaultWorkerHTTPTimeout)
	}
	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "")
	if got := workerHTTPTimeoutFromEnv(); got != defaultWorkerHTTPTimeout {
		t.Fatalf("empty env timeout = %v; want default %v", got, defaultWorkerHTTPTimeout)
	}
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", "")
	w := newReviewWorkerFromEnv(NewOrchestrator(RetryPolicy{MaxAttempts: 1}))
	if w.client.Timeout != defaultWorkerHTTPTimeout {
		t.Fatalf("prod worker client timeout = %v; want %v", w.client.Timeout, defaultWorkerHTTPTimeout)
	}
	if w.analyzeURL != defaultAIAnalyzeURL {
		t.Fatalf("prod worker analyze URL = %q; want %q", w.analyzeURL, defaultAIAnalyzeURL)
	}
}

// --- Finding 3: write failure then recovery without rerunning analysis ---

func TestReviewWorkerRecoversAfterSnapshotWriteFailure(t *testing.T) {
	var calls atomic.Int32
	var orch *Orchestrator
	var badPath string
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Analysis succeeded; break the completion save that follows
		// (definite pre-replacement failure: snapshot path is a directory,
		// so Rename fails, mirroring a full/read-only filesystem).
		if orch != nil {
			// Ordered before the worker reads the path (the handler runs
			// before the response reaches the worker), so no lock is
			// needed here; the restore below is.
			orch.mu.Lock()
			orch.store.setPathForTest(badPath)
			orch.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(workerTestFindingsJSON))
	}))
	defer ai.Close()

	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	orch = o
	badPath = t.TempDir()
	recoverJob := testJob()
	recoverJob.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(recoverJob, "recover-key"); err != nil {
		t.Fatal(err)
	}
	goodPath := o.store.path // read before the worker goroutine starts

	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	// Analysis runs once; the completed outcome cannot be persisted, so
	// the job must not be lost in running: it stays running with a
	// preserved pending outcome, and no second analysis happens.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if calls.Load() >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker never called the AI service")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if result, ok := o.Get("job-1"); !ok || result.Status == StateCompleted {
		t.Fatalf("job must not report completed before its outcome persists: %#v ok=%v", result, ok)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("ai calls before recovery = %d; want 1", got)
	}

	// Storage recovers (space freed / path fixed): the same worker, without
	// a restart and without rerunning analysis, persists the outcome. The
	// restore holds the orchestrator lock the worker uses when reading the
	// store path, so the write is ordered with those reads (the 200 ms
	// sleep above does not provide that ordering).
	o.mu.Lock()
	o.store.setPathForTest(goodPath)
	o.mu.Unlock()
	result := waitForStatus(t, o, "job-1", StateCompleted)
	if len(result.Findings) != 2 {
		t.Fatalf("recovered findings = %#v; want 2", result.Findings)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("ai calls after recovery = %d; want 1 (analysis must not rerun)", got)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 1 {
		t.Fatalf("attempts = %d; want 1", attempts)
	}
	cancel()

	// The recovered outcome is durable.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := recovered.Get("job-1"); !ok || result.Status != StateCompleted || len(result.Findings) != 2 {
		t.Fatalf("durable recovered result = %#v ok=%v", result, ok)
	}
}

// --- Finding 4: queued jobs survive retention window ---

func TestMemoryRetentionKeepsQueuedAndRunningJobs(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	o := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 3}, 100, time.Minute)
	o.clock = func() time.Time { return now }

	queued := testJob()
	queued.JobID = "job-queued"
	if _, _, err := o.Submit(queued, ""); err != nil {
		t.Fatal(err)
	}
	running := testJob()
	running.JobID = "job-running"
	if _, _, err := o.Submit(running, ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(running.JobID, StateRunning); err != nil {
		t.Fatal(err)
	}
	done := testJob()
	done.JobID = "job-done"
	if _, _, err := o.Submit(done, ""); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(done.JobID, StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := o.Transition(done.JobID, StateCompleted); err != nil {
		t.Fatal(err)
	}

	// Well past the retention window: terminal records expire, accepted
	// queued/running work must not vanish before it can run.
	now = now.Add(time.Hour)
	if _, ok := o.Get(queued.JobID); !ok {
		t.Fatal("queued job vanished through retention cleanup")
	}
	if _, ok := o.Get(running.JobID); !ok {
		t.Fatal("running job vanished through retention cleanup")
	}
	if _, ok := o.Get(done.JobID); ok {
		t.Fatal("terminal job should still expire after retention")
	}

	// The queued job is still claimable by the worker scheduler.
	if _, ok := o.claimNextQueued(); !ok {
		t.Fatal("retained queued job was not claimable")
	}
}

func TestClaimNextQueuedDoesNotPruneWaitingJob(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	o := NewBoundedOrchestrator(RetryPolicy{}, 100, time.Minute)
	o.clock = func() time.Time { return now }
	job := testJob()
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("claimNextQueued deleted the waiting job through retention cleanup")
	}
	if claimed.job.JobID != job.JobID {
		t.Fatalf("claimed job = %q; want %q", claimed.job.JobID, job.JobID)
	}
}

// --- Finding 5: log injection through job IDs ---

func TestSanitizeJobIDForLog(t *testing.T) {
	cases := map[string]string{
		"job-1\nforged log line":   `job-1\nforged log line`,
		"job-1\r\nforged log line": `job-1\r\nforged log line`,
		"plain-id_123":             "plain-id_123",
		"tab\tsep":                 `tab\tsep`,
		"ctrl\x01\x7f":             `ctrl\x01\x7f`,
		"unicode-✓":                "unicode-✓",
	}
	for in, want := range cases {
		if got := sanitizeJobIDForLog(in); got != want {
			t.Fatalf("sanitize(%q) = %q; want %q", in, got, want)
		}
		if strings.ContainsAny(sanitizeJobIDForLog(in), "\r\n") {
			t.Fatalf("sanitize(%q) still contains a line break: %q", in, sanitizeJobIDForLog(in))
		}
	}
}

func TestWorkerLogEscapesJobIDNewlines(t *testing.T) {
	// A cancelled-during-analysis job logs its caller-supplied ID; the log
	// entry must stay on one line even when the ID contains a newline.
	job := testJob()
	job.JobID = "evil\nforged log entry"

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	if err := o.Cancel(job.JobID); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	w := newWorkerTestWorker(o, "http://127.0.0.1:1/v1/analyze")
	w.runClaimed(context.Background(), claimed)

	out := buf.String()
	if out == "" {
		t.Fatal("expected a log line for the cancelled-during-analysis outcome")
	}
	if strings.Contains(out, "\nforged") || strings.Contains(out, "job evil\n") {
		t.Fatalf("job ID forged a new log line:\n%s", out)
	}
	if !strings.Contains(out, `evil\nforged log entry`) {
		t.Fatalf("log output missing escaped job ID:\n%s", out)
	}
	if n := strings.Count(strings.TrimRight(out, "\n"), "\n"); n != 0 {
		t.Fatalf("log entry spanned %d extra lines:\n%s", n, out)
	}
}

func TestReviewWorkerPropagatesModelStatusSkipped(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","model_status":"skipped","findings":[]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	// The queued platform result carries no model_status yet.
	if result, ok := o.Get("job-1"); !ok || result.ModelStatus != "" {
		t.Fatalf("queued result model_status = %q; want empty before completion", result.ModelStatus)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if result.ModelStatus != "skipped" {
		t.Fatalf("model_status = %q; want skipped", result.ModelStatus)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"model_status":"skipped"`) {
		t.Fatalf("result JSON missing model_status: %s", body)
	}
}

func TestReviewWorkerDropsUnknownModelStatus(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","model_status":"banana","findings":[]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if result.ModelStatus != "" {
		t.Fatalf("unknown model_status leaked into result: %q", result.ModelStatus)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "model_status") {
		t.Fatalf("result JSON must omit unknown model_status: %s", body)
	}
}

func TestWorkerLogEscapesErrorText(t *testing.T) {
	// An error built from caller-controlled text must not forge log lines
	// either: failClaimed logs the cause, so sanitize the whole message.
	job := testJob()
	job.JobID = "evil\nforged log entry"

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	if err := o.Cancel(job.JobID); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	w := newWorkerTestWorker(o, "http://127.0.0.1:1/v1/analyze")
	// The analyze failure embeds the request URL, not the job ID; use a
	// cause carrying the forged line to exercise the failClaimed log path.
	w.failClaimed(claimed, fmt.Errorf("analyze failed for job %s", job.JobID))

	out := buf.String()
	if out == "" {
		t.Fatal("expected a log line for the failed finish")
	}
	if strings.Contains(out, "\nforged log entry\n") || strings.Contains(out, "job evil\n") {
		t.Fatalf("cause text forged a new log line:\n%s", out)
	}
	if n := strings.Count(strings.TrimRight(out, "\n"), "\n"); n != 0 {
		t.Fatalf("log entry spanned %d extra lines:\n%s", n, out)
	}
}

// --- CodeRabbit review findings: response ID, size, trailing data, malformed findings ---

func TestReviewWorkerRejectsMismatchedResponseID(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"mismatched", `{"job_id":"someone-else","status":"completed","findings":[]}`},
		{"missing", `{"status":"completed","findings":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ai.Close()
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
			if _, _, err := o.Submit(testJob(), ""); err != nil {
				t.Fatal(err)
			}
			w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go w.run(ctx)
			result := waitForStatus(t, o, "job-1", StateFailed)
			if len(result.Findings) != 0 {
				t.Fatalf("mismatched response must not store findings: %#v", result.Findings)
			}
		})
	}
}

func TestReviewWorkerDropsMalformedFindingKeepsSibling(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","findings":[` +
			`{"severity":"high","file":"main.go","line":1,"title":"kept sibling","evidence":"package main"},` +
			`{"severity":"low","file":"b.go","line":1.5,"title":"fractional line"},` +
			`{"severity":"low","file":"c.go","line":"wat","title":"string line"}` +
			`]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)

	result := waitForStatus(t, o, "job-1", StateCompleted)
	if len(result.Findings) != 1 || result.Findings[0].Title != "kept sibling" {
		t.Fatalf("findings = %#v; want only the valid sibling", result.Findings)
	}
	if attempts, _ := o.Attempts("job-1"); attempts != 1 {
		t.Fatalf("attempts = %d; want 1 (malformed entry must not retry the job)", attempts)
	}
}

func TestReviewWorkerRejectsTrailingDataAfterResponse(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"second_object", `{"job_id":"job-1","status":"completed","findings":[]} {"job_id":"job-1"}`},
		{"trailing_garbage", `{"job_id":"job-1","status":"completed","findings":[]} not-json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ai.Close()
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
			if _, _, err := o.Submit(testJob(), ""); err != nil {
				t.Fatal(err)
			}
			w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go w.run(ctx)
			waitForStatus(t, o, "job-1", StateFailed)
		})
	}
}

func TestReviewWorkerAcceptsTrailingWhitespace(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","findings":[]}` + "\n  \t\r\n"))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)
	waitForStatus(t, o, "job-1", StateCompleted)
}

func TestDecodeAIAnalysisResponseAcceptsEscapedUnicodeWithinProviderBudget(t *testing.T) {
	// A provider response containing 200,000 literal é characters is about
	// 400 KiB, within the AI adapter's 1 MiB provider-response cap. The AI
	// service emits them as \u00e9 JSON escapes, expanding the analysis
	// response beyond the former 1 MiB worker limit.
	body := `{"job_id":"job-1","status":"completed","model_status":"reviewed","findings":[` +
		`{"severity":"high","file":"main.go","line":12,"title":"Unicode evidence","evidence":"` +
		strings.Repeat(`\u00e9`, 200_000) +
		`","validated":false}]}`
	if len(body) <= 1<<20 {
		t.Fatalf("regression fixture length = %d; want above the former 1 MiB limit", len(body))
	}

	analysis, err := decodeAIAnalysisResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("decode escaped Unicode response within the bounded budget: %v", err)
	}
	if len(analysis.Findings) != 1 || analysis.Findings[0].Evidence != strings.Repeat("é", 200_000) {
		t.Fatalf("findings count = %d; want one finding with 200,000 decoded evidence characters", len(analysis.Findings))
	}
}

func TestReviewWorkerRejectsOversizedResponse(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// The completed object is valid but padding pushes the body past
		// the limit; the LimitReader cap must not hide the overflow.
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","findings":[]}` + strings.Repeat(" ", maxAIResponseBytes)))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)
	waitForStatus(t, o, "job-1", StateFailed)
}

func TestValidateReviewJobRejectsOversizedForwardedBody(t *testing.T) {
	// Contents at the per-call rune caps plus a large file list of
	// ampersand paths: every '&' expands to 6 bytes under default HTML
	// escaping, so with a large file list the incoming body can fit under
	// 8 MiB while the forwarded job exceeds the AI limit (4 MiB).
	job := ReviewJob{JobID: "job-808", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	job.Contents = []ReviewContentItem{
		{Path: "a.go", Content: strings.Repeat("&", maxReviewContentChars)},
		{Path: "b.go", Content: strings.Repeat("&", maxReviewTotalContentChars-maxReviewContentChars)},
	}
	for i := 0; i < 15000; i++ {
		job.Files = append(job.Files, strings.Repeat("&", maxReviewContentPathChars))
	}
	if err := validateReviewJob(job); err == nil {
		t.Fatal("job whose forwarded encoding exceeds the AI limit must be rejected at admission")
	}
	if _, err := encodeReviewJobForAI(job); err == nil {
		t.Fatal("encodeReviewJobForAI must reject the oversized forwarded body")
	}

	// The boundary size itself stays valid.
	atLimit := testJob()
	atLimit.Contents = []ReviewContentItem{{Path: "a.go", Content: strings.Repeat("&", maxReviewContentChars)}}
	if err := validateReviewJob(atLimit); err != nil {
		t.Fatalf("forwarded body within the limit must stay valid: %v", err)
	}
}

func TestPersistentContentsEntrySurvivesRestartAndSkipsRewrites(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	if _, _, err := o.Submit(job, "contents-key"); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	admissionID := o.jobs[job.JobID].admissionID
	o.mu.RUnlock()
	entryPath := o.store.contentsEntryPath(job.JobID, admissionID)
	data, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("contents entry missing after submit: %v", err)
	}
	if !strings.Contains(string(data), "package main") {
		t.Fatalf("contents entry missing excerpts: %s", data)
	}
	beforeInfo, err := os.Stat(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	// The snapshot stays excerpt-free.
	snapshot, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(snapshot), "package main") {
		t.Fatalf("snapshot must not embed excerpts: %s", snapshot)
	}
	// A lifecycle-only change (claim) must not rewrite the entry.
	if _, _, err := o.Claim("job-1"); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("claim rewrote the contents entry")
	}
	// Restart without completion: queued contents and the fingerprint for
	// replay are preserved.
	recovered, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := recovered.job("job-1")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("recovered contents = %#v, ok=%v", stored.Contents, ok)
	}
	if _, duplicate, err := recovered.Submit(job, "contents-key"); err != nil || !duplicate {
		t.Fatalf("replay after restart = duplicate %v err %v; fingerprint must survive", duplicate, err)
	}
}

func TestPersistentLoadsSchemaOneSnapshotWithContents(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "lifecycle.json")
	legacy := `{"schema_version":1,"jobs":{"job-1":{"job":{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"main.go","content":"package main"}]},"state":"queued","attempts":0,"fingerprint":"` + jobFingerprint(mustJobWithContents()) + `","generation":1,"updated_at":"2026-12-09T00:00:00Z"}},"idempotency":{"legacy-key":"job-1"},"next_generation":2}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{MaxJobs: 4, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := o.job("job-1")
	if !ok || len(stored.Contents) != 1 || stored.Contents[0].Content != "package main" {
		t.Fatalf("schema-1 contents lost on load: %#v ok=%v", stored.Contents, ok)
	}
	// The load migrates the snapshot to schema 4 with an independent
	// contents entry.
	snapshot, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snapshot), `"schema_version": 4`) {
		t.Fatalf("snapshot not migrated to schema 4: %s", snapshot)
	}
	if !strings.Contains(string(snapshot), `"has_contents": true`) {
		t.Fatalf("migrated snapshot missing has_contents: %s", snapshot)
	}
	o.mu.RLock()
	admissionID := o.jobs["job-1"].admissionID
	o.mu.RUnlock()
	if data, err := os.ReadFile(o.store.contentsEntryPath("job-1", admissionID)); err != nil || !strings.Contains(string(data), "package main") {
		t.Fatalf("migration contents entry missing excerpts: %v %s", err, data)
	}
}

func mustJobWithContents() ReviewJob {
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "main.go", Content: "package main"}}
	return job
}

func TestPersistentExhaustedFailuresExpireWithRetention(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	o := newTestPersistent(t, &now, 2, time.Hour)
	// A retryable failed job (attempts left) must not expire.
	retryable := testJob()
	retryable.JobID = "retryable-job"
	if _, _, err := o.Submit(retryable, ""); err != nil {
		t.Fatal(err)
	}
	_, retryToken, err := o.Claim(retryable.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Fail(retryable.JobID, retryToken); err != nil {
		t.Fatal(err)
	}
	// An exhausted failed job (all attempts spent) expires like other
	// terminal records, freeing capacity for new submissions.
	exhausted := testJob()
	exhausted.JobID = "exhausted-job"
	if _, _, err := o.Submit(exhausted, ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		_, token, err := o.Claim(exhausted.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.Fail(exhausted.JobID, token); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := o.Retry(exhausted.JobID); err != nil {
				t.Fatal(err)
			}
		}
	}
	now = now.Add(2 * time.Hour)
	if _, ok := o.Get(retryable.JobID); !ok {
		t.Fatal("retryable failed job expired during retention")
	}
	if _, ok := o.Get(exhausted.JobID); ok {
		t.Fatal("exhausted failed job retained past retention in the durable store")
	}
}

func TestWorkerHTTPTimeoutCoversModelRetryBudget(t *testing.T) {
	// server.py budgets each adapter attempt at the provider timeout plus a
	// 30-second margin and retries once, so a client deadline shorter than
	// two attempts drops the findings of a retry that eventually succeeds.
	const perAttempt = 330 * time.Second
	const headroom = 30 * time.Second
	if want := 2*perAttempt + headroom; defaultWorkerHTTPTimeout < want {
		t.Fatalf("defaultWorkerHTTPTimeout = %s; want at least %s for two adapter attempts plus headroom", defaultWorkerHTTPTimeout, want)
	}

	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "")
	if got := workerHTTPTimeoutFromEnv(); got != defaultWorkerHTTPTimeout {
		t.Fatalf("workerHTTPTimeoutFromEnv() = %s; want the default %s", got, defaultWorkerHTTPTimeout)
	}

	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "45s")
	if got := workerHTTPTimeoutFromEnv(); got != 45*time.Second {
		t.Fatalf("workerHTTPTimeoutFromEnv() = %s; want the 45s override", got)
	}

	// The derived deadline moves with the provider budget the AI service
	// reads, so a longer provider timeout cannot leave the worker giving up
	// first: two attempts of provider+30s plus transport headroom.
	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "")
	t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", "600")
	if want := 2*(600*time.Second+30*time.Second) + 30*time.Second; workerHTTPTimeoutFromEnv() != want {
		t.Fatalf("workerHTTPTimeoutFromEnv() = %s; want %s derived from a 600s provider budget", workerHTTPTimeoutFromEnv(), want)
	}

	// A hexadecimal form is not in Python's float grammar, so the service
	// ignores it and keeps its default; the worker must not derive a longer
	// deadline from a value the service never honours.
	t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", "0x1p-2")
	if got := workerHTTPTimeoutFromEnv(); got != defaultWorkerHTTPTimeout {
		t.Fatalf("workerHTTPTimeoutFromEnv() = %s; want the default %s for a hex value", got, defaultWorkerHTTPTimeout)
	}
}

func TestWorkerTimeoutClampsOversizedProviderBudget(t *testing.T) {
	// Python clamps a finite provider budget above MAX_PROVIDER_TIMEOUT_SECONDS
	// to the cap instead of discarding it, so a 3580-second request runs with a
	// 3570-second provider budget on both sides. The worker deadline must
	// follow that budget rather than the 300-second default, or it gives up
	// while the service is still waiting on the provider.
	t.Setenv("VERIFORGE_AI_ANALYZE_TIMEOUT", "")
	t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", "3580")
	if want := 2*(3570*time.Second+30*time.Second) + 30*time.Second; workerHTTPTimeoutFromEnv() != want {
		t.Fatalf("workerHTTPTimeoutFromEnv() = %s; want %s derived from the clamped 3570s provider budget", workerHTTPTimeoutFromEnv(), want)
	}

	// Non-finite and non-positive values still fall back to the default, as
	// Python does.
	for _, raw := range []string{"inf", "-inf", "nan", "-1", "0"} {
		t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", raw)
		if got := workerHTTPTimeoutFromEnv(); got != defaultWorkerHTTPTimeout {
			t.Fatalf("workerHTTPTimeoutFromEnv() = %s for %q; want the default %s", got, raw, defaultWorkerHTTPTimeout)
		}
	}
}

func TestReviewWorkerStoresModelProvenance(t *testing.T) {
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1","status":"completed","model_status":"reviewed","model":"muse-ember-1.1","findings":[]}`))
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	if _, _, err := o.Submit(testJob(), ""); err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)
	result := waitForStatus(t, o, "job-1", StateCompleted)
	if result.Model != "muse-ember-1.1" {
		t.Fatalf("model provenance = %q", result.Model)
	}
}

func TestNormalizeModelNameCountsRunes(t *testing.T) {
	// The single-name 128-rune limit is enforced by the AI service before
	// reporting; the platform bound is the joined-label limit of 4096.
	model := strings.Repeat(string(rune(0x20ac)), 128)
	if got := normalizeModelName(model); got != model {
		t.Fatalf("128-rune unicode model was rejected: %q", got)
	}
	long := strings.Repeat(string(rune(0x20ac)), 4096)
	if got := normalizeModelName(long); got != long {
		t.Fatalf("4096-rune model was rejected: %d runes", utf8.RuneCountInString(got))
	}
	if got := normalizeModelName(long + "x"); got != "" {
		t.Fatalf("4097-rune model was accepted: %d runes", utf8.RuneCountInString(got))
	}
}

// --- Finding: admission validates the masked chunk plan ---

// maskedPlanOverChunkCapFixture builds maxReviewContents files whose raw
// total stays exactly at the 2,000,000-rune chunked cap (40,000 runes per
// file, packing into 5 raw chunks) while masking expands every file:
// the triple-quoted value a\nb\n masks to a marker eight runes longer,
// pushing the masked total past the 2,000,000-rune cap, so admission over
// the raw input would accept what the worker's masked plan violates.
func maskedPlanOverChunkCapFixture() ReviewJob {
	contents := make([]ReviewContentItem, 0, maxReviewContents)
	for i := 0; i < maxReviewContents; i++ {
		contents = append(contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat("x", 39977) + "\npassword = \"\"\"a\nb\n\"\"\"\n"})
	}
	return ReviewJob{JobID: "job-masked-plan", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: contents}
}

func TestValidateReviewJobPlansMaskedContentsAtChunkedCaps(t *testing.T) {
	// The worker masks multiline credentials BEFORE the chunk split
	// (maskedReviewContents), and the [REDACTED] markers can be longer than
	// the secrets they replace, so the admission plan must be computed on
	// the masked contents: admission and the worker must otherwise disagree
	// about the chunk split. With the raised per-call budget (200,000 per
	// item, 400,000 per chunk) masking growth can no longer push a plan
	// past the 20-chunk cap — every masked segment is at most 200,000
	// runes and at least two of them fit in every 400,000-rune chunk — so
	// the fixture stays at the chunked total cap and pins the remaining
	// invariant: the job whose masked total exceeds the raw total is still
	// planned from the masked contents, every planned chunk fits the
	// per-call caps, masking is idempotent, and the raw contents are never
	// mutated, stored, or logged.
	raw := maskedPlanOverChunkCapFixture()
	rawTotal := 0
	for _, item := range raw.Contents {
		rawTotal += utf8.RuneCountInString(item.Content)
		if runes := utf8.RuneCountInString(item.Content); runes > maxChunkedReviewTotalContentChars {
			t.Fatalf("file %q holds %d runes; must stay within %d", item.Path, runes, maxChunkedReviewTotalContentChars)
		}
	}
	if rawTotal != maxChunkedReviewTotalContentChars {
		t.Fatalf("raw fixture totals %d runes; want exactly %d", rawTotal, maxChunkedReviewTotalContentChars)
	}
	masked := maskedReviewContents(raw.Contents)
	maskedTotal := 0
	for i, item := range masked {
		if !strings.Contains(item.Content, "[REDACTED]") || strings.Contains(item.Content, "b\n") {
			t.Fatalf("file %d was not masked in place: %q", i, item.Content)
		}
		maskedTotal += utf8.RuneCountInString(item.Content)
	}
	if maskedTotal <= rawTotal {
		t.Fatalf("masked fixture totals %d runes; must exceed the raw total %d", maskedTotal, rawTotal)
	}
	// Admission accepts the job and must dispatch exactly the plan it
	// computed over the masked contents; every chunk stays within the
	// per-call caps the AI service enforces.
	if err := validateReviewJob(raw); err != nil {
		t.Fatalf("job at the chunked total cap must stay valid: %v", err)
	}
	plan := planJobChunks(masked)
	if len(plan) > maxChunkedReviewChunks {
		t.Fatalf("masked fixture plans %d chunks; want at most %d", len(plan), maxChunkedReviewChunks)
	}
	for i, chunk := range plan {
		total := 0
		for _, item := range chunk.Contents {
			runes := utf8.RuneCountInString(item.Content)
			if runes > maxReviewContentChars {
				t.Fatalf("chunk %d item %q holds %d runes; per-call cap is %d", i, item.Path, runes, maxReviewContentChars)
			}
			total += runes
		}
		if total > maxReviewTotalContentChars {
			t.Fatalf("chunk %d holds %d runes; per-call cap is %d", i, total, maxReviewTotalContentChars)
		}
	}
	if plan := len(planJobChunks(maskedReviewContents(masked))); plan != len(planJobChunks(masked)) {
		t.Fatal("re-masking the masked contents replanned the chunks")
	}
	if got := len(raw.Contents); got != maxReviewContents {
		t.Fatalf("raw contents = %d items; want %d (admission must not mutate the job)", got, maxReviewContents)
	}
}

func TestStoreRecordCoverageMarksTruncatedAdmissionIncomplete(t *testing.T) {
	coverage := &openReviewCoverage{ChunksTotal: 4, ChunksReviewed: 4, ChunksFailed: 0, FilesTotal: 2, FilesReviewed: 2, Complete: true, FailedChunks: []int{}}
	truncated := &reviewRecord{openInput: &openReviewJobMetadata{Truncated: true}}
	storeRecordCoverage(truncated, coverage)
	if truncated.openInput.Coverage == nil || truncated.openInput.Coverage.Complete {
		t.Fatalf("truncated admission stored complete coverage: %#v", truncated.openInput.Coverage)
	}
	if truncated.openInput.Coverage.ChunksReviewed != 4 || truncated.openInput.Coverage.FilesReviewed != 2 {
		t.Fatalf("truncation dropped the coverage numbers: %#v", truncated.openInput.Coverage)
	}
	complete := &reviewRecord{openInput: &openReviewJobMetadata{}}
	storeRecordCoverage(complete, coverage)
	if complete.openInput.Coverage == nil || !complete.openInput.Coverage.Complete {
		t.Fatalf("untruncated admission lost complete coverage: %#v", complete.openInput.Coverage)
	}
	holder := &reviewRecord{}
	storeRecordCoverage(holder, coverage)
	if holder.openInput == nil || holder.openInput.Coverage == nil || !holder.openInput.Coverage.Complete {
		t.Fatalf("authenticated coverage holder mishandled: %#v", holder.openInput)
	}
}

func TestCompleteClaimedWithCoverageRefusesCompleteOnTruncatedAdmission(t *testing.T) {
	// Public admission trimmed the PR to the chunk cap: the worker reviewed
	// every retained chunk, but the stored coverage must never claim the
	// whole input was reviewed, or comparison and export certify a false
	// negative from the trimmed part.
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	jobID := "open-0123456789abcdef01234591"
	job := ReviewJob{JobID: jobID, Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review", Contents: ReviewContents{{Path: "a.go", Content: "one"}}}
	if _, _, err := orchestrator.SubmitOwnedDeterministic(job, "truncated-coverage", openReviewTenant, openReviewJobMetadata{Truncated: true, Oversized: true}); err != nil {
		t.Fatal(err)
	}
	claimed, ok := orchestrator.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimable")
	}
	coverage := &openReviewCoverage{ChunksTotal: 2, ChunksReviewed: 2, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}}
	if err := orchestrator.completeClaimedWithCoverage(claimed, []ReviewFinding{}, "reviewed", "", coverage, nil); err != nil {
		t.Fatal(err)
	}
	_, _, metadata, ok := orchestrator.openSnapshotOwned(jobID, openReviewTenant)
	if !ok || metadata.Coverage == nil || metadata.Coverage.Complete {
		t.Fatalf("stored coverage kept the complete verdict on a truncated admission: %#v", metadata.Coverage)
	}
}

// --- Caps + fallback lane: model provenance and timeout coordination ---

func TestDerivedWorkerHTTPTimeoutCoversFallbackAttempt(t *testing.T) {
	t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", "")
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_NAME", "")
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS", "")
	base := derivedWorkerHTTPTimeout()
	if want := 2*(defaultAIProviderTimeout+30*time.Second) + 30*time.Second; base != want {
		t.Fatalf("derivedWorkerHTTPTimeout = %v; want %v", base, want)
	}
	// The API key alone is not the signal: the worker deadline only moves
	// when the non-secret fallback name is configured.
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_API_KEY", "irrelevant-here")
	if got := derivedWorkerHTTPTimeout(); got != base {
		t.Fatalf("fallback key without a name changed the deadline to %v; want %v", got, base)
	}
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_API_KEY", "")
	// With a fallback name the deadline adds one attempt at the SHARED
	// pipeline wait: server.py derives one wait from the larger of the two
	// provider timeouts, so with equal budgets the deadline is
	// 3*(provider+30s)+30s; an unset fallback timeout inherits the primary
	// one (mirroring build_fallback_adapter_from_env).
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_NAME", "muse-spark-contributor")
	if got := derivedWorkerHTTPTimeout(); got != base+defaultAIProviderTimeout+30*time.Second {
		t.Fatalf("derivedWorkerHTTPTimeout with fallback = %v; want %v", got, base+defaultAIProviderTimeout+30*time.Second)
	}
	// A smaller fallback timeout never shortens the shared wait: the AI
	// service still waits up to the primary budget on every attempt.
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS", "120")
	if got := derivedWorkerHTTPTimeout(); got != base+defaultAIProviderTimeout+30*time.Second {
		t.Fatalf("fallback timeout 120s deadline = %v; want the shared %v", got, base+defaultAIProviderTimeout+30*time.Second)
	}
	// Hexadecimal forms are refused for the fallback timeout exactly like
	// the primary one: Python's float grammar rejects them.
	t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS", "0x1p8")
	if got := derivedWorkerHTTPTimeout(); got != base+defaultAIProviderTimeout+30*time.Second {
		t.Fatalf("hex fallback timeout deadline = %v; want the inherited %v", got, base+defaultAIProviderTimeout+30*time.Second)
	}
}

func TestDerivedWorkerHTTPTimeoutBudgetsUnequalFallbackTimeoutsAtTheSharedWait(t *testing.T) {
	// server.py's pipeline wait is shared: max(primary, fallback) + 30s of
	// headroom applies to EVERY attempt, so with unequal timeouts all three
	// attempts must be budgeted at the larger wait in both directions —
	// budgeting the primary attempts at the shorter primary timeout would
	// let the worker abandon a valid fallback the service still waits on.
	for _, tc := range []struct {
		primary, fallback string
		want              time.Duration
	}{
		// primary 300s, fallback 900s: 3*(900+30)+30 = 2820s (budgeting
		// the primary attempts at 330s each would total 1020s and abandon
		// a fallback the service still waits up to 930s for).
		{"300", "900", 3*930*time.Second + 30*time.Second},
		// Reversed: the shared wait follows the larger primary budget.
		{"900", "300", 3*930*time.Second + 30*time.Second},
	} {
		t.Setenv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS", tc.primary)
		t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_NAME", "muse-spark-contributor")
		t.Setenv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS", tc.fallback)
		if got := derivedWorkerHTTPTimeout(); got != tc.want {
			t.Fatalf("primary %s fallback %s: derivedWorkerHTTPTimeout = %v; want %v", tc.primary, tc.fallback, got, tc.want)
		}
	}
}

func TestNormalizeModelNameAcceptsBoundedJoinedAggregate(t *testing.T) {
	joined := "muse-ember-1.1+muse-spark-contributor"
	if got := normalizeModelName(joined); got != joined {
		t.Fatalf("joined aggregate = %q; want %q", got, joined)
	}
	// A join of two maximal single names (257 runes) survives the
	// single-name limit inside the joined bound.
	twoMaximal := strings.Repeat("m", 128) + "+" + strings.Repeat("s", 128)
	if got := normalizeModelName(twoMaximal); got != twoMaximal {
		t.Fatalf("join of two 128-rune names was rejected: %q", got)
	}
	// "+" inside an already-validated identifier is never reinterpreted
	// as a join separator: a primary name ending in "+" joined with the
	// fallback's name contains "++" and must survive normalization (the
	// segment-split validation used to drop the whole label as an empty
	// segment).
	plusNamed := "muse-ember-1.1++muse-spark-contributor"
	if got := normalizeModelName(plusNamed); got != plusNamed {
		t.Fatalf("aggregate containing \"++\" = %q; want %q", got, plusNamed)
	}
	// The aggregate path produces exactly that label when the primary
	// model name itself ends in "+".
	executions := []chunkExecution{
		{httpOK: true, modelStatus: "reviewed", model: "muse-ember-1.1+"},
		{httpOK: true, modelStatus: "reviewed", model: "muse-spark-contributor"},
	}
	aggregated := aggregatedChunkModel(executions)
	if aggregated != plusNamed {
		t.Fatalf("aggregatedChunkModel = %q; want %q", aggregated, plusNamed)
	}
	if got := normalizeModelName(aggregated); got != plusNamed {
		t.Fatalf("aggregated label did not survive normalization: %q", got)
	}
	// Past the joined bound the label is dropped.
	over := strings.Repeat("m", 128)
	for i := 0; i < 33; i++ {
		over += "+" + strings.Repeat("s", 128)
	}
	if utf8.RuneCountInString(over) <= maxJoinedModelNameRunes {
		t.Fatalf("over-bound fixture is only %d runes", utf8.RuneCountInString(over))
	}
	if got := normalizeModelName(over); got != "" {
		t.Fatalf("over-bound joined aggregate was accepted: %d runes", utf8.RuneCountInString(got))
	}
	// Control characters stay rejected at any length.
	if got := normalizeModelName("muse-ember-1.1+bad\x07model"); got != "" {
		t.Fatalf("label with a control character was accepted: %q", got)
	}
}

func TestValidateReviewJobRejectsMaskedForwardedSizeOverAILimit(t *testing.T) {
	// The single-pass forwarded-size check runs on the MASKED contents the
	// worker dispatches: multiline secrets grow under masking (each
	// triple-quoted value gains 8 runes), so a job whose raw encoding fits
	// the 4 MiB AI limit can exceed it once masked. Admission must reject
	// it; the stored job keeps the raw contents either way.
	job := ReviewJob{JobID: "job-809", Repository: "org/repo", CommitSHA: "abcdef1", Mode: "review"}
	// Two files of 198,000 runes, each 9,000 triple-quoted secrets of 22
	// runes: raw total 396,000 runes (JSON-escaped ~556 KB), masked 540,000
	// (9,000 x 8 growth per file, ~702 KB escaped). The 7,100 file paths
	// add ~3.57 MB to both encodings, so the raw encoding stays under the
	// 4 MiB limit while the masked one crosses it.
	for _, path := range []string{"a.go", "b.go"} {
		job.Contents = append(job.Contents, ReviewContentItem{
			Path:    path,
			Content: strings.Repeat("password = \"\"\"a\nb\n\"\"\"\n", 9000),
		})
	}
	for i := 0; i < 7100; i++ {
		job.Files = append(job.Files, strings.Repeat("a", 500))
	}
	if _, err := encodeReviewJobForAI(job); err != nil {
		t.Fatalf("raw fixture must fit the AI limit: %v", err)
	}
	if err := validateReviewJob(job); err == nil {
		t.Fatal("a job whose masked forwarded encoding exceeds the AI limit must be rejected at admission")
	}
	// The raw contents were never mutated by admission.
	for _, item := range job.Contents {
		if strings.Contains(item.Content, "[REDACTED]") {
			t.Fatalf("file %q was mutated by admission", item.Path)
		}
	}
}
