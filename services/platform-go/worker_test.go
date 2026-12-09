package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const workerTestFindingsJSON = `{"job_id":"job-1","status":"completed","findings":[` +
	`{"severity":"high","file":"main.go","line":12,"title":"SQL injection risk","evidence":"user input concatenated into query","validated":true},` +
	`{"severity":"medium","file":"util.go","line":3,"title":"Missing error check","evidence":"error ignored","validated":false}` +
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
		t.Fatal("21 contents items must be rejected")
	}

	oversized := base()
	oversized.Contents = []ReviewContentItem{{Path: "main.go", Content: strings.Repeat("x", maxReviewContentChars+1)}}
	if err := validateReviewJob(oversized); err == nil {
		t.Fatal("content over 50000 chars must be rejected")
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
		{"oversized_content", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go","content":"` + strings.Repeat("x", maxReviewContentChars+1) + `"}]}`},
		{"empty_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"","content":"x"}]}`},
		{"long_path", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"` + strings.Repeat("a", maxReviewContentPathChars+1) + `","content":"x"}]}`},
		{"unknown_content_field", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"a.go","content":"x","extra":1}]}`},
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
	if len(result.Findings) != 2 {
		t.Fatalf("findings = %#v; want 2", result.Findings)
	}
	want0 := ReviewFinding{Severity: "high", File: "main.go", Line: 12, Title: "SQL injection risk", Evidence: "user input concatenated into query", Validated: false}
	if result.Findings[0] != want0 {
		t.Fatalf("finding[0] = %#v; want %#v", result.Findings[0], want0)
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
			`{"severity":"info","file":"c.go","line":5,"title":"kept","validated":true}` +
			`]}`))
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
	if len(result.Findings) != 1 || result.Findings[0].Title != "kept" || result.Findings[0].Validated {
		t.Fatalf("findings = %#v; want only the valid one, unvalidated", result.Findings)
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
	if _, _, err := o.Submit(testJob(), ""); err != nil {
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
	if result.Findings[0].Validated {
		t.Fatalf("recovered finding must stay unvalidated: %#v", result.Findings[0])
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
		_, _ = w.Write([]byte(workerTestFindingsJSON))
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
			if len(result.Findings) != 2 || result.Findings[0].Severity != "high" || result.Findings[0].Validated {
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

func TestStagingComposeLetsPlatformReachAIWithoutEgress(t *testing.T) {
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
			if strings.Contains(platformBlock, "egress_net") {
				t.Fatalf("platform must not get internet egress:\n%s", platformBlock)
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
