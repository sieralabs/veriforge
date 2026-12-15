package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// --- Shared chunked E2E fixtures ---

const (
	chunkTestFile       = "big.txt"
	chunkTestLines      = 30000
	chunkTestMarker     = "VERIFORGE_MARKER"
	chunkTestMarkerLine = 7900
)

// chunkTestLine returns one 40-character postimage line; line
// chunkTestMarkerLine carries the unique marker inside the file (its chunk
// placement follows from the plan, the tests only need it forwarded by
// exactly one chunk's primary range).
func chunkTestLine(number int) string {
	if number == chunkTestMarkerLine {
		return chunkTestMarker + strings.Repeat("p", 40-len(chunkTestMarker))
	}
	return fmt.Sprintf("line %04d ", number) + strings.Repeat("a", 30)
}

func buildChunkTestDiff() string {
	var builder strings.Builder
	builder.WriteString("--- a/" + chunkTestFile + "\n+++ b/" + chunkTestFile + "\n@@ -0,0 +1," + fmt.Sprint(chunkTestLines) + " @@\n")
	for i := 1; i <= chunkTestLines; i++ {
		builder.WriteString("+")
		builder.WriteString(chunkTestLine(i))
		builder.WriteString("\n")
	}
	return builder.String()
}

// chunkAnalyzeServer records every analyze request, asserts each one respects
// the unchanged per-call AI budgets, echoes job_id, and emits a marker
// finding for every request item whose content contains the marker (overlap
// copies are dropped later by the primary-range rule).
func chunkAnalyzeServer(t *testing.T, failChunk int, mu *sync.Mutex, calls *[]ReviewJob) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readLimitedBody(r)
		if err != nil {
			t.Errorf("read ai request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var job ReviewJob
		if err := json.Unmarshal(body, &job); err != nil {
			t.Errorf("decode ai request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		*calls = append(*calls, job)
		mu.Unlock()
		// failChunk selects which chunk to fail by its alias chunk index:
		// >= 0 fails only that chunk, -1 fails none, and any value below
		// -1 fails every chunk.
		if failChunk >= 0 || failChunk < -1 {
			for _, item := range job.Contents {
				if failChunk < -1 || chunkIndexFromAlias(item.Path) == failChunk {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
		}
		findings := []map[string]any{}
		total := 0
		for _, item := range job.Contents {
			runes := utf8.RuneCountInString(item.Content)
			if runes > maxReviewContentChars {
				t.Errorf("chunk content %q has %d runes; per-call cap is %d", item.Path, runes, maxReviewContentChars)
			}
			total += runes
			if utf8.RuneCountInString(item.Path) > maxReviewContentPathChars {
				t.Errorf("alias path %q exceeds %d characters", item.Path, maxReviewContentPathChars)
			}
			if index := strings.Index(item.Content, chunkTestMarker); index >= 0 {
				line := 1 + strings.Count(item.Content[:index], "\n")
				findings = append(findings, map[string]any{"severity": "high", "file": item.Path, "line": line, "title": "marker finding", "evidence": chunkTestMarker})
			}
		}
		if total > maxReviewTotalContentChars {
			t.Errorf("chunk content total %d runes exceeds the per-call cap %d", total, maxReviewTotalContentChars)
		}
		if len(job.Contents) > maxReviewContents {
			t.Errorf("chunk carries %d items; per-call cap is %d", len(job.Contents), maxReviewContents)
		}
		seen := map[string]bool{}
		for _, item := range job.Contents {
			if seen[item.Path] {
				t.Errorf("chunk carries duplicate path %q", item.Path)
			}
			seen[item.Path] = true
		}
		if len(body) > maxAIForwardedBytes {
			t.Errorf("forwarded body is %d bytes; cap is %d", len(body), maxAIForwardedBytes)
		}
		response, err := json.Marshal(map[string]any{"job_id": job.JobID, "status": "completed", "model_status": "reviewed", "model": "chunk-test-model", "findings": findings})
		if err != nil {
			t.Errorf("marshal ai response: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
}

func readLimitedBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(r.Body)
}

// chunkIndexFromAlias extracts the chunk index from a "#chunkN-segM-L.."
// alias suffix, or -1 when the path is not an alias.
func chunkIndexFromAlias(path string) int {
	marker := "#chunk"
	index := strings.Index(path, marker)
	if index < 0 {
		return -1
	}
	rest := path[index+len(marker):]
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	if end == 0 {
		return -1
	}
	value := 0
	for _, r := range rest[:end] {
		value = value*10 + int(r-'0')
	}
	return value
}

func newChunkTestHandler(t *testing.T, o *Orchestrator) http.Handler {
	t.Helper()
	authorizer, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	return newTestHandlerWithOrchestrator(t, o, authorizer)
}

func postOpenReview(t *testing.T, handler http.Handler, diff string, wait bool) openReviewResponse {
	t.Helper()
	body := fmt.Sprintf(`{"diff":%q,"wait":%t}`, diff, wait)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func getOpenReviewStatus(t *testing.T, handler http.Handler, jobID string) openReviewResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+jobID, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("poll status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func assertCoverage(t *testing.T, label string, coverage *openReviewCoverage, wantTotal, wantReviewed, wantFailed, wantFilesTotal, wantFilesReviewed int, wantComplete bool, wantFailedChunks []int) {
	t.Helper()
	if coverage == nil {
		t.Fatalf("%s: coverage missing from response", label)
	}
	if coverage.ChunksTotal != wantTotal || coverage.ChunksReviewed != wantReviewed || coverage.ChunksFailed != wantFailed {
		t.Fatalf("%s: chunk coverage = %d/%d/%d; want %d/%d/%d", label, coverage.ChunksTotal, coverage.ChunksReviewed, coverage.ChunksFailed, wantTotal, wantReviewed, wantFailed)
	}
	if coverage.FilesTotal != wantFilesTotal || coverage.FilesReviewed != wantFilesReviewed {
		t.Fatalf("%s: file coverage = %d/%d; want %d/%d", label, coverage.FilesTotal, coverage.FilesReviewed, wantFilesTotal, wantFilesReviewed)
	}
	if coverage.Complete != wantComplete {
		t.Fatalf("%s: complete = %t; want %t", label, coverage.Complete, wantComplete)
	}
	if coverage.FailedChunks == nil {
		t.Fatalf("%s: failed_chunks is nil", label)
	}
	if len(coverage.FailedChunks) != len(wantFailedChunks) {
		t.Fatalf("%s: failed_chunks = %#v; want %#v", label, coverage.FailedChunks, wantFailedChunks)
	}
	for i, index := range coverage.FailedChunks {
		if index != wantFailedChunks[i] {
			t.Fatalf("%s: failed_chunks = %#v; want %#v", label, coverage.FailedChunks, wantFailedChunks)
		}
	}
}

// --- End-to-end: one giant file reviewed fully in chunks ---

func TestChunkedOpenReviewEndToEnd(t *testing.T) {
	diff := buildChunkTestDiff()
	if len(diff) <= 282*1024 {
		t.Fatalf("test diff is only %d bytes; must exceed 282KB", len(diff))
	}
	expectedContents, warnings, truncated := diffContents(parseUnifiedDiff(diff))
	if truncated || len(warnings) != 0 {
		t.Fatalf("chunked-cap diff must not be truncated: truncated=%v warnings=%#v", truncated, warnings)
	}
	plan := planJobChunks(expectedContents)
	if len(plan) < 2 {
		t.Fatalf("chunked-cap diff planned only %d chunks; the fixture must need several", len(plan))
	}

	var mu sync.Mutex
	var calls []ReviewJob
	ai := chunkAnalyzeServer(t, -1, &mu, &calls)
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, handler, diff, true)
	if response.Status != StateCompleted {
		t.Fatalf("job did not complete: status=%s warnings=%#v", response.Status, response.Warnings)
	}
	if response.Truncated {
		t.Fatal("chunked input must not be marked truncated")
	}
	if response.FilesReviewed != 1 {
		t.Fatalf("files_reviewed = %d; want 1", response.FilesReviewed)
	}

	mu.Lock()
	callCount := len(calls)
	mu.Unlock()
	if callCount != len(plan) {
		t.Fatalf("ai analyze calls = %d; want exactly the planned %d", callCount, len(plan))
	}
	mu.Lock()
	for _, job := range calls {
		if len(job.Files) != 1 || job.Files[0] != chunkTestFile {
			t.Fatalf("sub-job files = %#v; want the distinct original path [%s]", job.Files, chunkTestFile)
		}
	}
	mu.Unlock()

	if len(response.Findings) != 1 {
		t.Fatalf("findings = %#v; want exactly the remapped marker finding", response.Findings)
	}
	finding := response.Findings[0]
	if finding.File != chunkTestFile || finding.Line != chunkTestMarkerLine {
		t.Fatalf("finding = %#v; want file %s line %d (remapped from the alias path)", finding, chunkTestFile, chunkTestMarkerLine)
	}
	assertCoverage(t, "submit", response.Coverage, len(plan), len(plan), 0, 1, 1, true, []int{})

	polled := getOpenReviewStatus(t, handler, response.JobID)
	if polled.Status != StateCompleted {
		t.Fatalf("polled status = %s; want completed", polled.Status)
	}
	if len(polled.Findings) != 1 || polled.Findings[0].File != chunkTestFile || polled.Findings[0].Line != chunkTestMarkerLine {
		t.Fatalf("polled findings = %#v; want the remapped marker finding", polled.Findings)
	}
	assertCoverage(t, "poll", polled.Coverage, len(plan), len(plan), 0, 1, 1, true, []int{})
}

// --- End-to-end: partial chunk failure ---

func TestChunkedOpenReviewPartialChunkFailure(t *testing.T) {
	diff := buildChunkTestDiff()
	expectedContents, _, _ := diffContents(parseUnifiedDiff(diff))
	plan := planJobChunks(expectedContents)
	if len(plan) < 3 {
		t.Fatalf("fixture plans only %d chunks; the partial-failure test needs several", len(plan))
	}

	var mu sync.Mutex
	var calls []ReviewJob
	ai := chunkAnalyzeServer(t, 1, &mu, &calls) // fail the second chunk only
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, handler, diff, true)
	if response.Status != StateCompleted {
		t.Fatalf("job did not complete despite good chunks: status=%s", response.Status)
	}
	if len(response.Findings) != 1 || response.Findings[0].File != chunkTestFile || response.Findings[0].Line != chunkTestMarkerLine {
		t.Fatalf("findings from good chunks missing: %#v", response.Findings)
	}
	assertCoverage(t, "partial-failure", response.Coverage, len(plan), len(plan)-1, 1, 1, 1, false, []int{1})
	mu.Lock()
	callCount := len(calls)
	mu.Unlock()
	if callCount != len(plan) {
		t.Fatalf("ai analyze calls = %d; want %d (every chunk is attempted)", callCount, len(plan))
	}
}

// --- End-to-end: every chunk fails ---

func TestChunkedOpenReviewAllChunksFail(t *testing.T) {
	diff := buildChunkTestDiff()
	expectedContents, _, _ := diffContents(parseUnifiedDiff(diff))
	plan := planJobChunks(expectedContents)

	var mu sync.Mutex
	var calls []ReviewJob
	ai := chunkAnalyzeServer(t, -2, &mu, &calls) // fail every chunk
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, handler, diff, true)
	if response.Status != StateFailed {
		t.Fatalf("all-failed job status = %s; want failed", response.Status)
	}
	wantFailed := make([]int, 0, len(plan))
	for i := 0; i < len(plan); i++ {
		wantFailed = append(wantFailed, i)
	}
	assertCoverage(t, "all-failed", response.Coverage, len(plan), 0, len(plan), 1, 0, false, wantFailed)

	polled := getOpenReviewStatus(t, handler, response.JobID)
	assertCoverage(t, "all-failed-poll", polled.Coverage, len(plan), 0, len(plan), 1, 0, false, wantFailed)
}

// --- Worker level: duplicate segment aliasing maps to original lines ---

func TestChunkedAnalyzeMapsDuplicateSegmentFindings(t *testing.T) {
	// dup.go is 25,000 lines of 10 runes (250,000 runes): it exceeds the
	// 200,000-rune per-call item cap, so it splits into a 200,000-rune
	// segment and a remainder segment. The remainder plus other.go
	// (25,000 runes) fit the same 400,000-rune chunk, so one chunk carries
	// two segments of dup.go and the aliases must disambiguate them.
	dupLines := make([]string, 25000)
	for i := range dupLines {
		dupLines[i] = strings.Repeat("d", 9)
	}
	otherLines := make([]string, 2500)
	for i := range otherLines {
		otherLines[i] = strings.Repeat("o", 9)
	}
	job := testJob()
	job.Contents = []ReviewContentItem{
		{Path: "dup.go", Content: strings.Join(dupLines, "\n") + "\n"},
		{Path: "other.go", Content: strings.Join(otherLines, "\n") + "\n"},
	}
	plan := planJobChunks(job.Contents)
	if len(plan) != 1 {
		t.Fatalf("fixture plans %d chunks; want one chunk holding both dup.go segments", len(plan))
	}
	dupSegments := 0
	segmentIndex := -1
	for i, span := range plan[0].Spans {
		if span.Path == "dup.go" {
			dupSegments++
			if span.StartLine > 1 {
				segmentIndex = i
			}
		}
	}
	if dupSegments != 2 || segmentIndex < 0 {
		t.Fatalf("chunk does not carry two dup.go segments: spans=%#v", plan[0].Spans)
	}

	var mu sync.Mutex
	var calls []ReviewJob
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		if err := json.Unmarshal(data, &sub); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		mu.Lock()
		calls = append(calls, sub)
		mu.Unlock()
		// Report a finding on content line 100 of the SECOND dup.go
		// segment only, using its alias path.
		findings := []map[string]any{}
		for _, item := range sub.Contents {
			if strings.HasPrefix(item.Path, "dup.go#chunk0-") && chunkSegmentSuffixIndex(item.Path) == segmentIndex {
				findings = append(findings, map[string]any{"severity": "medium", "file": item.Path, "line": 100, "title": "dup segment finding", "evidence": strings.Repeat("d", 9)})
			}
		}
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	w := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	outcome, err := w.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.coverage == nil || !outcome.coverage.Complete {
		t.Fatalf("coverage = %#v; want complete", outcome.coverage)
	}
	expectedLine := plan[0].Spans[segmentIndex].ContentStartLine + 100 - 1
	if expectedLine < plan[0].Spans[segmentIndex].StartLine || expectedLine > plan[0].Spans[segmentIndex].EndLine {
		t.Fatalf("test fixture line %d is not primary in span %#v", expectedLine, plan[0].Spans[segmentIndex])
	}
	if len(outcome.findings) != 1 {
		t.Fatalf("findings = %#v; want one remapped finding", outcome.findings)
	}
	if outcome.findings[0].File != "dup.go" || outcome.findings[0].Line != expectedLine {
		t.Fatalf("finding = %#v; want dup.go line %d", outcome.findings[0], expectedLine)
	}
}

// chunkSegmentSuffixIndex extracts the segment index from a
// "#chunkN-segM-L.." alias suffix.
func chunkSegmentSuffixIndex(path string) int {
	marker := "-seg"
	index := strings.Index(path, marker)
	if index < 0 {
		return -1
	}
	rest := path[index+len(marker):]
	end := strings.IndexByte(rest, '-')
	if end < 0 {
		return -1
	}
	value := 0
	for _, r := range rest[:end] {
		if r < '0' || r > '9' {
			return -1
		}
		value = value*10 + int(r-'0')
	}
	return value
}

// --- Worker level: defensive plan over the chunk cap ---

func TestChunkedAnalyzeDefensivePlanOverTwenty(t *testing.T) {
	// A legacy persisted job whose plan exceeds maxChunkedReviewChunks.
	// Admission can no longer produce one: at the raised per-call budget
	// every item of at most 200,000 runes packs whole and two of them fit
	// in every 400,000-rune chunk, so the 2,000,000-rune admission total
	// caps the raw plan near ten chunks. The fixture is therefore over the
	// chunked total as well (a persisted pre-cap job); the worker must
	// review the first maxChunkedReviewChunks chunks and name the rest as
	// failed.
	job := testJob()
	for i := 0; i < maxReviewContents; i++ {
		job.Contents = append(job.Contents, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat(strings.Repeat("x", 19900)+"\n", 10)})
	}
	if total := len(job.Contents) * 199010; total <= maxChunkedReviewTotalContentChars {
		t.Fatalf("fixture totals %d runes; must exceed the chunked cap (admission rejects it)", total)
	}
	plan := planJobChunks(job.Contents)
	if len(plan) <= maxChunkedReviewChunks {
		t.Fatalf("fixture plans only %d chunks; want more than %d", len(plan), maxChunkedReviewChunks)
	}

	var mu sync.Mutex
	var calls []ReviewJob
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		_ = json.Unmarshal(data, &sub)
		mu.Lock()
		calls = append(calls, sub)
		mu.Unlock()
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	w := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	outcome, err := w.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	callCount := len(calls)
	mu.Unlock()
	if callCount != maxChunkedReviewChunks {
		t.Fatalf("ai analyze calls = %d; want %d", callCount, maxChunkedReviewChunks)
	}
	coverage := outcome.coverage
	if coverage == nil {
		t.Fatal("coverage missing from outcome")
	}
	if coverage.ChunksTotal != len(plan) || coverage.ChunksReviewed != maxChunkedReviewChunks || coverage.ChunksFailed != len(plan)-maxChunkedReviewChunks {
		t.Fatalf("coverage = %#v; want %d total, %d reviewed, %d failed", coverage, len(plan), maxChunkedReviewChunks, len(plan)-maxChunkedReviewChunks)
	}
	if coverage.Complete {
		t.Fatal("coverage must be incomplete when chunks were not reviewed")
	}
	if len(coverage.FailedChunks) != len(plan)-maxChunkedReviewChunks {
		t.Fatalf("failed_chunks = %#v; want the %d unreviewed chunks", coverage.FailedChunks, len(plan)-maxChunkedReviewChunks)
	}
}

// --- Worker level: single-pass boundary stays a single call ---

func TestSinglePassBoundaryMakesOneCall(t *testing.T) {
	// Exactly the single-pass caps: two items of maxReviewContentChars
	// runes each, maxReviewTotalContentChars runes in total (the item cap
	// of maxReviewContents is covered by the aggregate-limit tests). The
	// job must take exactly one analyze call and produce no chunk
	// coverage.
	job := testJob()
	job.Contents = []ReviewContentItem{
		{Path: "a.go", Content: strings.Repeat("x", maxReviewContentChars)},
		{Path: "b.go", Content: strings.Repeat("x", maxReviewContentChars)},
	}
	if total := len(job.Contents) * maxReviewContentChars; total != maxReviewTotalContentChars {
		t.Fatalf("fixture totals %d runes; want the single-pass total cap", total)
	}
	var mu sync.Mutex
	var calls []ReviewJob
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		_ = json.Unmarshal(data, &sub)
		mu.Lock()
		calls = append(calls, sub)
		mu.Unlock()
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	w := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	outcome, err := w.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	callCount := len(calls)
	forwardedWhole := len(calls) == 1 && len(calls[0].Contents) == 2
	mu.Unlock()
	if callCount != 1 {
		t.Fatalf("ai analyze calls = %d; want exactly 1 at the single-pass boundary", callCount)
	}
	if !forwardedWhole {
		t.Fatal("single-pass job was not forwarded whole")
	}
	if outcome.coverage != nil {
		t.Fatalf("single-pass outcome carried chunk coverage: %#v", outcome.coverage)
	}
}

// --- Trim helper ---

func TestTrimContentsToChunkedCaps(t *testing.T) {
	// Total over the chunked cap: the tail is clipped at a line boundary
	// until the total fits.
	overTotal := []ReviewContentItem{
		{Path: "a.go", Content: strings.Repeat("x", 1500000) + "\n" + strings.Repeat("y", 1499999)},
		{Path: "b.go", Content: strings.Repeat("z", 1500000)},
	}
	trimmed, trimmedPaths, changed := trimContentsToChunkedCaps(overTotal)
	if !changed {
		t.Fatal("oversized total was not trimmed")
	}
	total := 0
	for _, item := range trimmed {
		total += utf8.RuneCountInString(item.Content)
	}
	if total > maxChunkedReviewTotalContentChars {
		t.Fatalf("trimmed total = %d; exceeds %d", total, maxChunkedReviewTotalContentChars)
	}
	if len(trimmed) == 0 || trimmed[0].Path != "a.go" {
		t.Fatalf("trimmed contents lost the head: %#v", trimmed)
	}
	if !trimmedPaths["b.go"] {
		t.Fatalf("trimmed paths = %#v; must name the clipped tail", trimmedPaths)
	}
	if len(planJobChunks(trimmed)) > maxChunkedReviewChunks {
		t.Fatal("trimmed contents still plan more than the chunk cap")
	}

	// Plan over the chunk cap: with the raised per-call budget this needs
	// contents over the chunked total too (whole items of at most 200,000
	// runes pack two per 400,000-rune chunk, so 50 such items plan 25
	// chunks); trailing items are clipped/dropped until the plan fits.
	overPlan := make([]ReviewContentItem, 0, maxReviewContents)
	for i := 0; i < maxReviewContents; i++ {
		overPlan = append(overPlan, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat(strings.Repeat("x", 19900)+"\n", 10)})
	}
	if len(planJobChunks(overPlan)) <= maxChunkedReviewChunks {
		t.Fatal("fixture must plan more than the chunk cap before trimming")
	}
	trimmed, _, changed = trimContentsToChunkedCaps(overPlan)
	if !changed {
		t.Fatal("over-plan contents were not trimmed")
	}
	if len(planJobChunks(trimmed)) > maxChunkedReviewChunks {
		t.Fatalf("trimmed plan = %d chunks; exceeds %d", len(planJobChunks(trimmed)), maxChunkedReviewChunks)
	}
	if len(trimmed) == 0 {
		t.Fatal("trim dropped everything")
	}
	for _, item := range trimmed {
		if item.Content == "" {
			t.Fatal("trim kept an empty content item")
		}
	}

	// Within both caps: contents are returned unchanged and unchanged is
	// reported.
	balanced := []ReviewContentItem{{Path: "a.go", Content: "package main\n"}}
	kept, trimmedPaths, changed := trimContentsToChunkedCaps(balanced)
	if changed || len(kept) != 1 || kept[0].Content != balanced[0].Content || len(trimmedPaths) != 0 {
		t.Fatalf("in-bounds contents were modified: %#v %v %v", kept, trimmedPaths, changed)
	}

	// Termination and the never-violating invariant over a shrinking tail:
	// build contents that trim item by item and assert the result every
	// time.
	progressive := make([]ReviewContentItem, 0, maxReviewContents)
	for i := 0; i < maxReviewContents; i++ {
		progressive = append(progressive, ReviewContentItem{Path: fmt.Sprintf("g%d.go", i), Content: strings.Repeat(strings.Repeat("w", 9900)+"\n", 10)})
		out, _, _ := trimContentsToChunkedCaps(progressive)
		if !contentsWithinChunkedCaps(out) {
			t.Fatalf("trim result violates the chunked caps at %d items", i+1)
		}
	}
}

// --- Open-input truncation honesty ---

func TestOpenInputDiffTruncationHonesty(t *testing.T) {
	// Fifty multi-line files of ~99k characters: the total exceeds the
	// chunked cap, so the tail is trimmed: the input is marked truncated
	// with a warning naming the chunked limits, and the surviving contents
	// satisfy both bounds.
	var builder strings.Builder
	for i := 0; i < maxReviewContents; i++ {
		name := fmt.Sprintf("f%d.go", i)
		builder.WriteString(fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -0,0 +10,10 @@\n", name, name))
		for j := 0; j < 10; j++ {
			builder.WriteString("+" + strings.Repeat("x", 9900) + "\n")
		}
	}
	input, err := inputFromDiff(builder.String(), "review")
	if err != nil {
		t.Fatal(err)
	}
	if !input.truncated {
		t.Fatal("over-cap diff input was not marked truncated")
	}
	joined := strings.Join(input.warnings, "\n")
	if !strings.Contains(joined, "diff input was truncated to the review content limits") {
		t.Fatalf("truncation warning missing: %#v", input.warnings)
	}
	total := 0
	for _, item := range input.contents {
		total += utf8.RuneCountInString(item.Content)
	}
	if total > maxChunkedReviewTotalContentChars {
		t.Fatalf("input total = %d; exceeds the chunked cap %d", total, maxChunkedReviewTotalContentChars)
	}
	if len(planJobChunks(input.contents)) > maxChunkedReviewChunks {
		t.Fatal("input contents still plan more than the chunk cap")
	}
	result := ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted}
	response := openResponseFor(input, result, openRateStatus{})
	if response.Coverage == nil || response.Coverage.Complete {
		t.Fatalf("truncated input coverage must be incomplete: %#v", response.Coverage)
	}
}

// --- PR path: a large raw file is kept in full ---

func TestPullInputKeepsLargeRawFile(t *testing.T) {
	sha := strings.Repeat("5", 40)
	raw := strings.Repeat("r", 500000)
	client := &githubOpenClient{client: &http.Client{Transport: openRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(request.URL.Path, "/info/refs"):
			return openTestResponse(openTestRefs(sha, 7)), nil
		case strings.HasSuffix(request.URL.Path, ".diff"):
			return openTestResponse("--- a/big.txt\n+++ b/big.txt\n@@ -0,0 +1 @@\n+placeholder\n"), nil
		default:
			return openTestResponse(raw), nil
		}
	})}}
	input, err := client.inputFromPullRequest(t.Context(), openPullRequest{Owner: "o", Repo: "r", Full: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	if input.truncated {
		t.Fatal("a 500k raw file within the chunked cap must not be marked truncated")
	}
	if len(input.contents) != 1 || utf8.RuneCountInString(input.contents[0].Content) != len(raw) {
		t.Fatalf("large raw file was not kept in full: %#v", input.contents)
	}
	if len(planJobChunks(input.contents)) < 2 {
		t.Fatal("a 500k raw file must plan more than one chunk")
	}
}

// --- Queued planned coverage ---

func TestOpenReviewQueuedPlannedCoverage(t *testing.T) {
	diff := buildChunkTestDiff()
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	response := postOpenReview(t, handler, diff, false)
	if response.Status != StateQueued {
		t.Fatalf("queued status = %s; want queued", response.Status)
	}
	expectedContents, _, _ := diffContents(parseUnifiedDiff(diff))
	plan := planJobChunks(expectedContents)
	assertCoverage(t, "queued", response.Coverage, len(plan), 0, 0, 1, 0, false, []int{})
	if response.Truncated {
		t.Fatal("chunked-cap input must not be marked truncated")
	}
}

// --- Coverage validation ---

func TestValidateOpenReviewCoverageBounds(t *testing.T) {
	valid := openReviewCoverage{ChunksTotal: 4, ChunksReviewed: 3, ChunksFailed: 1, FilesTotal: 2, FilesReviewed: 2, Complete: false, FailedChunks: []int{1}}
	if err := validateOpenReviewCoverage(&valid); err != nil {
		t.Fatalf("valid coverage rejected: %v", err)
	}
	if err := validateOpenReviewCoverage(nil); err != nil {
		t.Fatalf("nil coverage must stay valid: %v", err)
	}
	negative := valid
	negative.ChunksReviewed = -1
	if err := validateOpenReviewCoverage(&negative); err == nil {
		t.Fatal("negative counts must be rejected")
	}
	overTotal := valid
	overTotal.ChunksReviewed = 3
	overTotal.ChunksFailed = 2
	if err := validateOpenReviewCoverage(&overTotal); err == nil {
		t.Fatal("reviewed+failed above the chunk total must be rejected")
	}
	tooMany := valid
	tooMany.ChunksTotal = maxOpenReviewCoverageChunks + 1
	if err := validateOpenReviewCoverage(&tooMany); err == nil {
		t.Fatal("an unbounded chunk total must be rejected")
	}
	outOfRange := valid
	outOfRange.FailedChunks = []int{4}
	if err := validateOpenReviewCoverage(&outOfRange); err == nil {
		t.Fatal("out-of-range failed indexes must be rejected")
	}
	unboundedList := valid
	unboundedList.FailedChunks = make([]int, maxOpenReviewCoverageChunks+1)
	if err := validateOpenReviewCoverage(&unboundedList); err == nil {
		t.Fatal("an unbounded failed list must be rejected")
	}
}

// --- Coverage plumbing: completion, terminal failure, retry clearing ---

func newCoverageTestOrchestrator(maxAttempts int) *Orchestrator {
	return NewOrchestrator(RetryPolicy{MaxAttempts: maxAttempts})
}

func chunkTestCoverage(chunksTotal int) *openReviewCoverage {
	failed := []int{}
	if chunksTotal > 1 {
		failed = []int{1}
	}
	return &openReviewCoverage{ChunksTotal: chunksTotal, ChunksReviewed: chunksTotal - 1, ChunksFailed: 1, FilesTotal: 1, FilesReviewed: 1, Complete: false, FailedChunks: failed}
}

func TestCoverageStoredOnCompleteAndTerminalFailure(t *testing.T) {
	coverage := chunkTestCoverage(4)
	o := newCoverageTestOrchestrator(1)
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "big.txt", Content: strings.Repeat("x", maxReviewTotalContentChars+1)}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	if err := o.completeClaimedWithCoverage(claimed, []ReviewFinding{}, "reviewed", "model-1", coverage, nil); err != nil {
		t.Fatal(err)
	}
	stored, ok := o.openInputMetadata(claimed.storageID)
	if !ok || stored.Coverage == nil || stored.Coverage.ChunksTotal != 4 || stored.Coverage.Complete {
		t.Fatalf("completed coverage not stored: %#v", stored.Coverage)
	}
	if stored.Coverage.FailedChunks == nil {
		t.Fatal("stored coverage failed_chunks must be non-nil")
	}
	// Cloned metadata must not alias the stored coverage.
	stored.Coverage.FailedChunks[0] = 99
	fresh, _ := o.openInputMetadata(claimed.storageID)
	if fresh.Coverage.FailedChunks[0] != 1 {
		t.Fatal("coverage was not deep-copied")
	}

	// Terminal failure stores coverage too.
	o2 := newCoverageTestOrchestrator(1)
	job2 := testJob()
	job2.JobID = "job-2"
	job2.Contents = job.Contents
	if _, _, err := o2.Submit(job2, ""); err != nil {
		t.Fatal(err)
	}
	claimed2, ok := o2.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	if err := o2.failClaimedWithCoverage(claimed2, coverage); err != nil {
		t.Fatal(err)
	}
	stored2, ok := o2.openInputMetadata(claimed2.storageID)
	if !ok || stored2.Coverage == nil || stored2.Coverage.ChunksTotal != 4 {
		t.Fatalf("terminal-failure coverage not stored: %#v", stored2.Coverage)
	}
}

func TestRequeuedRetryClearsCoverage(t *testing.T) {
	coverage := chunkTestCoverage(4)
	o := newCoverageTestOrchestrator(2)
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "big.txt", Content: strings.Repeat("x", maxReviewTotalContentChars+1)}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	// A retryable failure requeues the job and must clear the coverage.
	if err := o.failClaimedWithCoverage(claimed, coverage); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	record := o.jobs[claimed.storageID]
	state := record.state
	stored := cloneOpenReviewJobMetadata(record.openInput)
	o.mu.RUnlock()
	if state != StateQueued {
		t.Fatalf("retryable failure state = %s; want queued", state)
	}
	if stored != nil && stored.Coverage != nil {
		t.Fatalf("requeued retry kept stale coverage: %#v", stored.Coverage)
	}
	// A second attempt that reaches a terminal failure stores the failed
	// attempt's coverage instead.
	claimed2, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("requeued job was not claimed")
	}
	if err := o.failClaimedWithCoverage(claimed2, coverage); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	state2 := o.jobs[claimed2.storageID].state
	stored2 := cloneOpenReviewJobMetadata(o.jobs[claimed2.storageID].openInput)
	o.mu.RUnlock()
	if state2 != StateFailed {
		t.Fatalf("terminal failure state = %s; want failed", state2)
	}
	if stored2 == nil || stored2.Coverage == nil || stored2.Coverage.ChunksTotal != 4 {
		t.Fatalf("terminal-failure coverage not stored: %#v", stored2)
	}
}

func TestAuthenticatedCoverageDoesNotMakeJobPublic(t *testing.T) {
	coverage := chunkTestCoverage(2)
	o := newCoverageTestOrchestrator(1)
	job := testJob() // authenticated job id, no open- prefix
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	if err := o.completeClaimedWithCoverage(claimed, []ReviewFinding{}, "reviewed", "", coverage, nil); err != nil {
		t.Fatal(err)
	}
	o.mu.RLock()
	record := o.jobs[claimed.storageID]
	isPublic := isPublicOpenReviewRecord(o.owners[claimed.storageID], record)
	o.mu.RUnlock()
	if isPublic {
		t.Fatal("coverage metadata on an authenticated job must not classify it as a public open record")
	}
}

func TestPendingFinishRetryCarriesCoverage(t *testing.T) {
	coverage := chunkTestCoverage(3)
	o := newCoverageTestOrchestrator(1)
	job := testJob()
	job.Contents = []ReviewContentItem{{Path: "big.txt", Content: strings.Repeat("x", maxReviewTotalContentChars+1)}}
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}
	// Simulate a completed outcome whose durable save failed: the pending
	// outcome (including coverage) is preserved on the record and must be
	// re-applied, coverage included, without rerunning analysis.
	o.mu.Lock()
	record := o.jobs[claimed.storageID]
	record.pendingState = StateCompleted
	record.pendingFindings = []ReviewFinding{{Severity: "low", File: "big.txt", Line: 2, Title: "pending finding"}}
	record.pendingGeneration = claimed.generation
	record.pendingModelStatus = "reviewed"
	record.pendingModel = "model-1"
	record.pendingCoverage = cloneOpenReviewCoverage(coverage)
	o.mu.Unlock()
	if !o.retryPendingFinishes() {
		t.Fatal("pending finish was not retried")
	}
	stored, ok := o.openInputMetadata(claimed.storageID)
	if !ok || stored.Coverage == nil || stored.Coverage.ChunksTotal != 3 {
		t.Fatalf("pending coverage did not survive the finish retry: %#v", stored.Coverage)
	}
}

// --- Recording fallback carries coverage ---

func TestRecordingFallbackCarriesCoverage(t *testing.T) {
	coverage := chunkTestCoverage(5)
	record := openReviewRecording{Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted, Repository: "external/diff", CommitSHA: "diff-0001", Mode: "review", FilesReviewed: 1, Truncated: false, Coverage: coverage}
	input := openInputFromRecording(record)
	if input.coverage == nil || input.coverage.ChunksTotal != 5 {
		t.Fatalf("recording coverage not carried into the input: %#v", input.coverage)
	}
	// Old recordings without the field still load.
	legacy := openReviewRecording{Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted, FilesReviewed: 1}
	legacyInput := openInputFromRecording(legacy)
	if legacyInput.coverage != nil {
		t.Fatalf("legacy recording gained coverage: %#v", legacyInput.coverage)
	}
	result := openResultFromRecording(legacy)
	response := openResponseFor(legacyInput, result, openRateStatus{})
	if response.Coverage == nil {
		t.Fatal("legacy recording response lost coverage")
	}

	// recordSubmission copies input coverage into the recording.
	recordings := t.TempDir()
	recorder, recorderErr := newOpenReviewRecorder(recordings, nil)
	if recorderErr != nil {
		t.Fatal(recorderErr)
	}
	input, inputErr := inputFromDiff(openTestDiff, "review")
	if inputErr != nil {
		t.Fatal(inputErr)
	}
	input.coverage = cloneOpenReviewCoverage(coverage)
	job := ReviewJob{JobID: "open-0123456789abcdef01234568", Repository: input.repository, CommitSHA: input.commitSHA, Mode: input.mode, admissionID: 7}
	recorder.recordSubmission(input, job, ReviewResult{JobID: job.JobID, Status: StateQueued, Findings: []ReviewFinding{}})
	saved, exists, err := recorder.snapshot(job.JobID)
	if err != nil || !exists {
		t.Fatalf("recording snapshot missing: exists=%v err=%v", exists, err)
	}
	if saved.Coverage == nil || saved.Coverage.ChunksTotal != 5 {
		t.Fatalf("submission coverage not recorded: %#v", saved.Coverage)
	}
}

// --- CodeRabbit regression: ambiguous bare-path findings ---

func TestRemapAmbiguousBarePathFindingsResolveByPrimaryRange(t *testing.T) {
	// Two segments of dup.go in one chunk. The sub-job contents carry only
	// alias paths, so a bare dup.go finding with a usable line cannot be
	// attributed to one segment and is dropped before aggregation instead
	// of being remapped against the first segment at a wrong line.
	// No-line and unknown-file findings keep the aggregator's verbatim
	// edge rules.
	chunk := reviewChunk{Index: 0, Contents: []ReviewContentItem{
		{Path: "dup.go", Content: "a"},
		{Path: "dup.go", Content: "b"},
	}, Spans: []chunkSpan{
		{Path: "dup.go", ContentStartLine: 1, StartLine: 1, EndLine: 5000},
		{Path: "dup.go", ContentStartLine: 4981, StartLine: 5001, EndLine: 7000},
	}}
	aliases := chunkSegmentAliases(chunk, 0, nil)
	findings := []ReviewFinding{
		{Severity: "low", File: "dup.go", Line: 100, Title: "ambiguous line"},
		{Severity: "low", File: "unknown.go", Line: 3, Title: "unknown file"},
		{Severity: "low", File: "dup.go", Line: 0, Title: "no line"},
	}
	mapped := remapChunkFindingsToAliases(findings, chunk, aliases)
	if len(mapped) != 2 {
		t.Fatalf("mapped findings = %#v; want 2 (the ambiguous one dropped)", mapped)
	}
	// Aggregation keeps the verbatim edge cases.
	results := []chunkResult{{Index: 0, Spans: chunkSpansFor(chunk, aliases), Findings: mapped}}
	aggregated, summary := aggregateChunkResults(results)
	origins := chunkAliasOrigins([]reviewChunk{chunk}, [][]string{aliases})
	aggregated = rewriteAliasFindings(aggregated, origins)
	if len(aggregated) != 2 {
		t.Fatalf("aggregated findings = %#v; want 2", aggregated)
	}
	if aggregated[0].File != "dup.go" || aggregated[0].Line != 0 {
		t.Fatalf("no-line finding = %#v; want verbatim", aggregated[0])
	}
	if aggregated[1].File != "unknown.go" || aggregated[1].Line != 3 {
		t.Fatalf("unknown-file finding = %#v; want verbatim", aggregated[1])
	}
	if !summary.Complete {
		t.Fatalf("summary = %#v; want complete", summary)
	}
}

// --- CodeRabbit regression: submission snapshots keep terminal coverage ---

func TestRecordSubmissionKeepsTerminalCoverage(t *testing.T) {
	recordings := t.TempDir()
	recorder, recorderErr := newOpenReviewRecorder(recordings, nil)
	if recorderErr != nil {
		t.Fatal(recorderErr)
	}
	// The fast-worker path: the terminal listener writes the recording
	// first, with real coverage from a failed chunk (carried in the job's
	// open-input metadata, as reviewJobForRecord provides it).
	jobID := "open-0123456789abcdef01234569"
	terminalCoverage := &openReviewCoverage{ChunksTotal: 4, ChunksReviewed: 3, ChunksFailed: 1, FilesTotal: 1, FilesReviewed: 1, Complete: false, FailedChunks: []int{1}}
	job := ReviewJob{JobID: jobID, Repository: "external/diff", CommitSHA: "diff-0001", Mode: "review", admissionID: 3, openInput: &openReviewJobMetadata{Coverage: terminalCoverage}}
	recorder.recordTerminalAttempt(job, ReviewResult{JobID: jobID, Status: StateCompleted, Findings: []ReviewFinding{}}, 0)
	// The handler's submission snapshot lands afterwards with no coverage.
	input, inputErr := inputFromDiff(openTestDiff, "review")
	if inputErr != nil {
		t.Fatal(inputErr)
	}
	recorder.recordSubmission(input, job, ReviewResult{JobID: jobID, Status: StateQueued, Findings: []ReviewFinding{}})
	saved, exists, err := recorder.snapshot(jobID)
	if err != nil || !exists {
		t.Fatalf("recording snapshot missing: exists=%v err=%v", exists, err)
	}
	if saved.Status != StateCompleted {
		t.Fatalf("terminal status was overwritten: %s", saved.Status)
	}
	if saved.Coverage == nil || saved.Coverage.ChunksTotal != 4 || saved.Coverage.Complete {
		t.Fatalf("terminal coverage was not preserved: %#v", saved.Coverage)
	}
	// The recording fallback must surface the same coverage.
	fallbackInput := openInputFromRecording(saved)
	if fallbackInput.coverage == nil || fallbackInput.coverage.ChunksTotal != 4 {
		t.Fatalf("fallback input lost coverage: %#v", fallbackInput.coverage)
	}
}

// --- CodeRabbit regression: aliases stay distinct from real paths ---

func TestChunkSegmentAliasesAvoidRealPathCollisions(t *testing.T) {
	// A submitted path that literally looks like the generated alias of
	// another segment must not lose its identity: findings on the real
	// path must not be remapped through the other segment's span.
	impostor := "dup.go#chunk0-seg0-L1-5000"
	chunk := reviewChunk{Index: 0, Contents: []ReviewContentItem{
		{Path: "dup.go", Content: "a"},
		{Path: impostor, Content: "b"},
	}, Spans: []chunkSpan{
		{Path: "dup.go", ContentStartLine: 1, StartLine: 1, EndLine: 5000},
		{Path: impostor, ContentStartLine: 1, StartLine: 1, EndLine: 5000},
	}}
	aliases := chunkSegmentAliases(chunk, 0, nil)
	if aliases[0] == impostor {
		t.Fatalf("alias %q collides with a real submitted path", aliases[0])
	}
	// A real path from a LATER chunk of the same job must be avoided too:
	// otherwise a finding on that file would be remapped through this
	// chunk's alias origins. The reserved path uses this chunk's own
	// index (1), so the assertion fails if job-wide reservation is
	// removed.
	crossChunk := "other.go#chunk1-seg0-L1-5000"
	crossAliases := chunkSegmentAliases(reviewChunk{Index: 1, Contents: []ReviewContentItem{
		{Path: "other.go", Content: "a"},
	}, Spans: []chunkSpan{
		{Path: "other.go", ContentStartLine: 1, StartLine: 1, EndLine: 5000},
	}}, 1, map[string]bool{crossChunk: true})
	if crossAliases[0] == crossChunk {
		t.Fatalf("alias %q collides with a real path held by another chunk of the job", crossAliases[0])
	}
	if utf8.RuneCountInString(aliases[0]) > maxReviewContentPathChars || utf8.RuneCountInString(aliases[1]) > maxReviewContentPathChars {
		t.Fatalf("colliding aliases exceed the path limit: %q %q", aliases[0], aliases[1])
	}
	// The collision loop must terminate for adversarial path sets: many
	// paths shaped like the aliases of each other.
	adversarial := make([]ReviewContentItem, 4)
	for i := range adversarial {
		adversarial[i] = ReviewContentItem{Path: fmt.Sprintf("p%d#chunk0-seg%d-L1-5000", i, i), Content: "x"}
	}
	weird := reviewChunk{Index: 0, Contents: adversarial, Spans: []chunkSpan{
		{Path: adversarial[0].Path, ContentStartLine: 1, StartLine: 1, EndLine: 5000},
		{Path: adversarial[1].Path, ContentStartLine: 1, StartLine: 1, EndLine: 5000},
		{Path: adversarial[2].Path, ContentStartLine: 1, StartLine: 1, EndLine: 5000},
		{Path: adversarial[3].Path, ContentStartLine: 1, StartLine: 1, EndLine: 5000},
	}}
	weirdAliases := chunkSegmentAliases(weird, 0, nil)
	unique := map[string]bool{}
	for i, alias := range weirdAliases {
		if alias == weird.Contents[i].Path {
			t.Fatalf("alias %q equals its own path", alias)
		}
		if unique[alias] {
			t.Fatalf("alias %q is not unique: %#v", alias, weirdAliases)
		}
		for _, item := range weird.Contents {
			if alias == item.Path {
				t.Fatalf("alias %q collides with a real path", alias)
			}
		}
		if utf8.RuneCountInString(alias) > maxReviewContentPathChars {
			t.Fatalf("alias %q exceeds the path limit", alias)
		}
		unique[alias] = true
	}
	// A bare-path finding on the impostor is remapped through its own
	// segment, never through the dup.go segment alias.
	findings := []ReviewFinding{{Severity: "low", File: impostor, Line: 1, Title: "impostor finding"}}
	mapped := remapChunkFindingsToAliases(findings, chunk, aliases)
	if len(mapped) != 1 || mapped[0].File != aliases[1] {
		t.Fatalf("impostor finding = %#v; want remapped through its own segment alias %q", mapped, aliases[1])
	}
}

// --- CodeRabbit regression: findings dedupe on original paths ---

func TestDedupeRewrittenFindingsDedupesLinelessAcrossChunks(t *testing.T) {
	// The aggregator dedupes on the alias path. A line-less finding (no
	// usable line) kept verbatim in two chunks of one file carries two
	// different alias paths that rewrite to the same original path; the
	// post-rewrite pass must collapse them to one entry.
	findings := []ReviewFinding{
		{Severity: "low", File: "big.go", Line: 0, Title: "file-level concern"},
		{Severity: "low", File: "big.go", Line: 0, Title: "file-level concern"},
		{Severity: "low", File: "big.go", Line: 0, Title: "other concern"},
	}
	deduped := dedupeRewrittenFindings(findings)
	if len(deduped) != 2 {
		t.Fatalf("deduped = %#v; want 2 (identical pair collapsed)", deduped)
	}
	// Line-based findings from different segments stay distinct.
	distinct := []ReviewFinding{
		{Severity: "low", File: "big.go", Line: 10, Title: "same title"},
		{Severity: "low", File: "big.go", Line: 20, Title: "same title"},
	}
	if got := dedupeRewrittenFindings(distinct); len(got) != 2 {
		t.Fatalf("distinct line findings = %#v; want both kept", got)
	}
}

func TestChunkedAnalyzeKeepsPerSegmentFindingsDistinct(t *testing.T) {
	// Two chunks of one file each report a line-1 finding with the same
	// title: the remap sends them to different original lines and both
	// must survive aggregation and dedupe.
	contents := []ReviewContentItem{{Path: "big.go", Content: strings.Repeat(strings.Repeat("x", 19900)+"\n", 26)}}
	plan := planJobChunks(contents)
	if len(plan) < 2 {
		t.Fatal("fixture must split into at least two chunks")
	}
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		_ = json.Unmarshal(data, &sub)
		findings := []map[string]any{}
		for _, item := range sub.Contents {
			// Report the item's last content line: it is the segment's
			// primary end line, so the remap keeps it (chunk 2 starts
			// with overlap lines, whose findings belong to the owning
			// chunk by the primary-range rule).
			line := strings.Count(item.Content, "\n")
			findings = append(findings, map[string]any{"severity": "low", "file": item.Path, "line": line, "title": "same title", "evidence": strings.Repeat("x", 16)})
		}
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	worker := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	job := testJob()
	job.Contents = contents
	outcome, err := worker.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	segments := 0
	for _, chunk := range plan {
		segments += len(chunk.Spans)
	}
	if len(outcome.findings) != segments {
		t.Fatalf("findings = %#v; want one distinct finding per segment (%d)", outcome.findings, segments)
	}
	seen := map[int]bool{}
	for _, finding := range outcome.findings {
		if finding.File != "big.go" || seen[finding.Line] {
			t.Fatalf("finding = %#v; want distinct big.go lines", finding)
		}
		seen[finding.Line] = true
	}
}

// --- Regression: cancellation after partial chunk success must fail ---

func TestChunkedAnalyzeCanceledAfterSomeChunksSucceed(t *testing.T) {
	// A context that ends while the chunked analyze runs must fail the job
	// even when some chunks already succeeded, instead of completing it
	// with findings from only the finished chunks. The partial coverage
	// must still come back in the outcome so it can be stored.
	contents, _, _ := diffContents(parseUnifiedDiff(buildChunkTestDiff()))
	plan := planJobChunks(contents)
	if len(plan) < 4 {
		t.Fatalf("fixture plans %d chunks; the cancellation test needs at least 4", len(plan))
	}

	var mu sync.Mutex
	arrivals := 0
	releaseAll := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		// After cancellation the HTTP client aborts request bodies, so a
		// truncated body is expected here and must not fail the test.
		if err := json.Unmarshal(data, &sub); err != nil && ctx.Err() == nil {
			t.Errorf("decode ai request: %v", err)
		}
		if chunkIndexFromAlias(sub.Contents[0].Path) == len(plan)-1 {
			// The last chunk always fails, deterministically, so the
			// outcome has a failed chunk regardless of when the
			// cancellation lands.
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		arrivals++
		first := arrivals == 1
		mu.Unlock()
		// Every chunk after the first stays blocked until releaseAll, so
		// the test controls exactly when the remaining chunks finish
		// relative to the cancellation.
		if !first {
			<-releaseAll
		}
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()
	// A t.Fatal below must not leave the blocked handlers holding the
	// server open: httptest.Close waits for active handlers, so the
	// release has to happen before the server closes. The explicit
	// release below and this deferred one share a sync.Once.
	releaseOnce := sync.Once{}
	defer releaseOnce.Do(func() { close(releaseAll) })

	worker := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	// firstClassified closes when the first chunk result has been
	// classified successful — after the response was written and decoded —
	// so cancelling then cannot race the classification the way a fixed
	// sleep can.
	firstClassified := make(chan struct{})
	var once sync.Once
	worker.onChunkClassified = func(index int, execution chunkExecution, result chunkResult) {
		if execution.httpOK && execution.modelStatus == "reviewed" {
			once.Do(func() { close(firstClassified) })
		}
	}
	job := testJob()
	job.Contents = contents
	type chunkedResult struct {
		outcome analysisOutcome
		err     error
	}
	done := make(chan chunkedResult, 1)
	go func() {
		outcome, err := worker.analyzeChunked(ctx, job, nil)
		done <- chunkedResult{outcome, err}
	}()
	// Wait until the first chunk was classified successful, then cancel
	// while the other chunk calls are still blocked, so the outcome
	// provably holds at least one reviewed chunk at the moment the context
	// ends. Bounded wait, no fixed sleep as the sync mechanism.
	select {
	case <-firstClassified:
	case <-time.After(10 * time.Second):
		t.Fatal("no chunk was classified successful; the blocked fixture never let one through")
	}
	cancel()
	releaseOnce.Do(func() { close(releaseAll) })

	result := <-done
	if result.err == nil {
		t.Fatal("canceled chunked analyze returned nil error; the job would complete with partial findings")
	}
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("error = %v; want it to wrap context.Canceled", result.err)
	}
	coverage := result.outcome.coverage
	if coverage == nil {
		t.Fatal("coverage missing from canceled outcome; chunk outcomes would be dropped")
	}
	if coverage.Complete {
		t.Fatal("coverage of a canceled chunked analyze must not be complete")
	}
	if coverage.ChunksReviewed < 1 {
		t.Fatalf("coverage reports %d reviewed chunks; the test requires at least one chunk to succeed before cancellation", coverage.ChunksReviewed)
	}
	if coverage.ChunksFailed < 1 {
		t.Fatalf("coverage reports %d failed chunks; want the last chunk to fail deterministically", coverage.ChunksFailed)
	}
}

// --- Regression: multiline credentials masked before the chunk split ---

func TestChunkedAnalyzeMasksMultilineCredentialAcrossChunks(t *testing.T) {
	// A multiline credential whose assignment line lands in one chunk and
	// whose continuation lines land in the next must reach the AI backend
	// masked in every chunk. The Python service redacts each excerpt
	// independently, and the next chunk's overlap does not always carry
	// the assignment line, so only pre-split masking on the full admitted
	// content can cover the continuation lines. Masking must keep the
	// physical line structure: line counts and chunk spans are unchanged.
	// 80 lines of exactly 10,000 runes (9,999 + newline) plan 20 chunks;
	// chunk 0 holds lines 1-4 and chunk 1 starts at line 4 with a single
	// 10,000-rune overlap line, so an assignment on line 3 with its secret
	// body on lines 4-5 straddles the boundary with no assignment line in
	// chunk 1.
	lines := make([]string, 80)
	for i := range lines {
		lines[i] = fmt.Sprintf("L%04d %s", i, strings.Repeat("a", 9993))
	}
	base := strings.Join(lines, "\n") + "\n"
	plainPlan := planJobChunks([]ReviewContentItem{{Path: "secrets.cfg", Content: base}})
	if len(plainPlan) < 2 {
		t.Fatalf("fixture plans %d chunks; the credential must straddle a chunk boundary", len(plainPlan))
	}
	assignment := plainPlan[0].Spans[len(plainPlan[0].Spans)-1].EndLine - 1
	if assignment < 1 || assignment+3 > len(lines) {
		t.Fatalf("fixture has no room for the credential body: assignment line %d", assignment)
	}
	updated := append([]string(nil), lines...)
	updated[assignment-1] = `api_key = """` + updated[assignment-1][len(updated[assignment-1])-9993:]
	fragments := []string{}
	for secret := assignment + 1; secret <= assignment+2; secret++ {
		fragment := fmt.Sprintf("SECRET_BODY_%d", secret)
		fragments = append(fragments, fragment)
		updated[secret-1] = fragment + strings.Repeat("s", 26)
	}
	updated[assignment+2] = `"""` + updated[assignment+2][3:]
	credential := strings.Join(updated, "\n") + "\n"
	contents := []ReviewContentItem{{Path: "secrets.cfg", Content: credential}}

	// The straddle must be real: the assignment opener in chunk 0, raw
	// secret body lines in chunk 1.
	straddlePlan := planJobChunks(contents)
	if len(straddlePlan) < 2 {
		t.Fatalf("credential plans %d chunks; must straddle a boundary", len(straddlePlan))
	}
	openerInChunk0, bodyInChunk1 := false, false
	for _, item := range straddlePlan[0].Contents {
		if strings.Contains(item.Content, `api_key = """`) {
			openerInChunk0 = true
		}
	}
	for _, item := range straddlePlan[1].Contents {
		if strings.Contains(item.Content, "SECRET_BODY_") {
			bodyInChunk1 = true
		}
	}
	if !openerInChunk0 || !bodyInChunk1 {
		t.Fatalf("credential did not straddle the boundary: chunk0 opener=%t chunk1 body=%t", openerInChunk0, bodyInChunk1)
	}

	var mu sync.Mutex
	var calls []ReviewJob
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := readLimitedBody(r)
		var sub ReviewJob
		if err := json.Unmarshal(data, &sub); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		mu.Lock()
		calls = append(calls, sub)
		mu.Unlock()
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	worker := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	job := testJob()
	job.Contents = contents
	if _, err := worker.analyze(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	dispatched := len(straddlePlan)
	if dispatched > maxChunkedReviewChunks {
		dispatched = maxChunkedReviewChunks
	}
	if len(calls) != dispatched {
		t.Fatalf("ai analyze calls = %d; want %d", len(calls), dispatched)
	}
	for _, sub := range calls {
		for _, item := range sub.Contents {
			for _, fragment := range fragments {
				if strings.Contains(item.Content, fragment) {
					t.Fatalf("secret fragment %q reached the AI backend in %q", fragment, item.Path)
				}
			}
		}
	}
	// The assignment line keeps its opener so the physical line structure
	// is unchanged, and the closing quote survives in its chunk.
	openerMasked, closerKept := false, false
	for _, sub := range calls {
		for _, item := range sub.Contents {
			if strings.Contains(item.Content, `api_key = """[REDACTED]`) {
				openerMasked = true
			}
			// The masked opener also contains triple quotes, so the
			// closing delimiter must be asserted on its own line, as
			// its own token: a bare substring check would pass on the
			// opener alone even if the closing quote never survived.
			for _, line := range strings.Split(item.Content, "\n") {
				trimmedLine := strings.TrimRight(line, " \t\r")
				if strings.HasPrefix(trimmedLine, `"""`) && !strings.Contains(trimmedLine, "api_key") {
					closerKept = true
				}
			}
		}
	}
	if !openerMasked {
		t.Fatal("assignment opener was not masked in place")
	}
	if !closerKept {
		t.Fatal("closing quote did not survive in its chunk")
	}
}

// replayChunkedHandler fails the marker-carrying chunk requests and answers
// the others with one finding on the alias path the request carried, the way
// the AI service reports on the paths its prompt named. The finding cites
// line 1 of that segment and quotes it, so it passes deterministic citation
// verification against the dispatched chunk content; caught vs unmatched is
// decided by the matcher alone (a far-away comparator line stays unmatched).
func replayChunkedHandler(marker string, failMarker bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := readLimitedBody(r)
		var sub ReviewJob
		_ = json.Unmarshal(data, &sub)
		path := "unrelated/other.go"
		if len(sub.Contents) > 0 {
			path = sub.Contents[0].Path
		}
		if failMarker && strings.Contains(string(data), marker) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		evidence := ""
		if len(sub.Contents) > 0 {
			evidence = excerptLineText(sub.Contents[0].Content, 1)
			if runes := []rune(evidence); len(runes) > 16 {
				evidence = string(runes[:16])
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []any{map[string]any{"severity": "low", "file": path, "line": 1, "title": "no match", "evidence": evidence}}})
	})
}

// --- Regression: every masking leak form is closed ---

// assertMaskingKeepsLineStructure fails the test when masking changed the
// number of physical lines: masking must keep every line-break character in
// place so chunk spans, line mapping, and primary ranges stay valid.
func assertMaskingKeepsLineStructure(t *testing.T, input, output string) {
	t.Helper()
	before, after := strings.Count(input, "\n"), strings.Count(output, "\n")
	if before != after {
		t.Fatalf("masking changed the line count: %d -> %d\ninput: %q\noutput: %q", before, after, input, output)
	}
}

func TestMaskMultilineCredentialsBareValueDoesNotHideLaterSecret(t *testing.T) {
	// A bare (unquoted) credential value must not end the masking scan:
	// the old code copied the rest of the content verbatim, so a later
	// multiline secret reached the chunks unmasked.
	input := "api_key = token\nother_secret = \"\"\"\nSECRET_BODY_ONE\nSECRET_BODY_TWO\n\"\"\"\n"
	masked := maskMultilineCredentials(input)
	for _, fragment := range []string{"SECRET_BODY_ONE", "SECRET_BODY_TWO"} {
		if strings.Contains(masked, fragment) {
			t.Fatalf("secret fragment %q survived masking: %q", fragment, masked)
		}
	}
	if !strings.Contains(masked, "other_secret = \"\"\"[REDACTED]") {
		t.Fatalf("later triple-quoted secret was not masked in place: %q", masked)
	}
	if !strings.Contains(masked, "api_key = token\n") {
		t.Fatalf("bare value line was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsMasksTripleQuotedContinuationLiteral(t *testing.T) {
	// An operator-continued statement whose continuation line opens a
	// triple-quoted literal: the old code read a single quote character
	// off the continuation line and copied the secret body verbatim.
	input := "api_key = \"start\" +\n\"\"\"\nSECRET_BODY_ONE\nSECRET_BODY_TWO\n\"\"\"\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	for _, fragment := range []string{"SECRET_BODY_ONE", "SECRET_BODY_TWO"} {
		if strings.Contains(masked, fragment) {
			t.Fatalf("secret fragment %q survived masking: %q", fragment, masked)
		}
	}
	if !strings.Contains(masked, "after = \"safe\"\n") {
		t.Fatalf("code after the closed statement was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsMasksRestOfContinuationLine(t *testing.T) {
	// After a continued literal closes, the rest of the same line can
	// carry another literal: the old code copied that remainder verbatim.
	input := "api_key = \"a\" +\n\"tail\" + \"SECRET_BODY_ONE\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_BODY_ONE") {
		t.Fatalf("secret fragment survived masking: %q", masked)
	}
	if !strings.Contains(masked, "\"[REDACTED]\" + \"[REDACTED]\"") {
		t.Fatalf("continuation line structure was not kept: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsMasksParenthesizedContinuation(t *testing.T) {
	// The parentheses open after the quoted value on the assignment line:
	// the old code counted parentheses inside the quoted value only, saw
	// a balanced pair count of zero, and never masked the continuation.
	input := "api_key = (\"head\"\n\"SECRET_BODY_ONE\")\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_BODY_ONE") {
		t.Fatalf("secret fragment survived masking: %q", masked)
	}
	if !strings.Contains(masked, "(") || !strings.Contains(masked, ")") {
		t.Fatalf("parentheses were not kept in place: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsNeverTruncatesUnterminatedContinuation(t *testing.T) {
	// An unterminated continuation literal must mask the rest of the
	// content without dropping it: the old code returned the scan
	// position without writing the remaining lines.
	input := "api_key = \"a\" +\n\"SECRET_BODY_ONE\nstill_secret\n"
	masked := maskMultilineCredentials(input)
	for _, fragment := range []string{"SECRET_BODY_ONE", "still_secret"} {
		if strings.Contains(masked, fragment) {
			t.Fatalf("secret fragment %q survived masking: %q", fragment, masked)
		}
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskSecretSpanKeepsU0085Separator(t *testing.T) {
	// U+0085 is a Python splitlines separator: masking must keep the rune
	// itself (not its raw trailing byte) so the line structure the chunker
	// and the prompt numbering see is unchanged.
	masked := maskSecretSpan("secret\u0085more")
	if masked != "[REDACTED]\u0085" {
		t.Fatalf("masked span = %q; want the U+0085 separator kept in place", masked)
	}
	// The same holds inside a masked multiline credential value.
	input := "api_key = \"\"\"a\u0085SECRET_BODY_ONE\"\"\"\n"
	masked = maskMultilineCredentials(input)
	if !strings.Contains(masked, "\u0085") {
		t.Fatalf("masked credential %q lost the U+0085 separator", masked)
	}
	if strings.Contains(masked, "SECRET_BODY_ONE") {
		t.Fatalf("secret fragment survived masking: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskPEMPrivateKeysMasksEveryBlockAndKeepsStructure(t *testing.T) {
	// Every PEM block in the content is masked in one pass, the markers
	// survive, and the text between the blocks is untouched.
	key := "-----BEGIN RSA PRIVATE KEY-----\nabc\nSECRET_BODY\n-----END RSA PRIVATE KEY-----"
	input := "before\n" + key + "\nmiddle\n" + key + "\nafter\n"
	masked := maskPEMPrivateKeys(input)
	if strings.Contains(masked, "SECRET_BODY") {
		t.Fatalf("key body survived masking: %q", masked)
	}
	if strings.Count(masked, "-----BEGIN RSA PRIVATE KEY-----") != 2 || strings.Count(masked, "-----END RSA PRIVATE KEY-----") != 2 {
		t.Fatalf("PEM markers were not kept: %q", masked)
	}
	for _, keep := range []string{"before\n", "middle\n", "after\n"} {
		if !strings.Contains(masked, keep) {
			t.Fatalf("text around the blocks was altered: %q", masked)
		}
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsApostropheInTrailingCommentDoesNotOverMask(t *testing.T) {
	// An apostrophe inside a trailing comment is not code: the old scanner
	// read it as an opening single quote, the unterminated literal masked
	// every following line to the end of the content.
	input := "api_key = \"start\" +\n\"SECRET_TAIL\"  # user's token\nafter = \"safe\"\nmore = \"also safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_TAIL") {
		t.Fatalf("secret fragment survived masking: %q", masked)
	}
	if !strings.Contains(masked, "# user's token") {
		t.Fatalf("trailing comment was not kept verbatim: %q", masked)
	}
	for _, keep := range []string{"after = \"safe\"\n", "more = \"also safe\"\n"} {
		if !strings.Contains(masked, keep) {
			t.Fatalf("ordinary code after the comment was masked: %q", masked)
		}
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsCommentAfterOperatorDoesNotLeakContinuation(t *testing.T) {
	// A comment between the operator and the next line is not a statement
	// end: the old continuation check read the comment text as the line's
	// last code and stopped masking, leaking the continued literal.
	input := "api_key = \"start\" +  # concatenate with the next line\n\"SECRET_TAIL_BODY\"\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_TAIL_BODY") {
		t.Fatalf("continued literal leaked past a trailing comment: %q", masked)
	}
	if !strings.Contains(masked, "# concatenate with the next line") {
		t.Fatalf("comment between the lines was not kept: %q", masked)
	}
	if !strings.Contains(masked, "after = \"safe\"\n") {
		t.Fatalf("code after the closed statement was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsMasksBacktickContinuationLiteral(t *testing.T) {
	// A backtick raw string on a continuation line: the old scanner only
	// knew single and double quotes, so the raw literal leaked.
	input := "api_key = \"start\" +\n`SECRET_RAW_BODY`\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_RAW_BODY") {
		t.Fatalf("raw string literal survived masking: %q", masked)
	}
	if strings.Count(masked, "`") != 2 {
		t.Fatalf("backtick delimiters were not kept in place: %q", masked)
	}
	if !strings.Contains(masked, "after = \"safe\"\n") {
		t.Fatalf("code after the closed statement was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskMultilineCredentialsMasksDotContinuedChainLiteral(t *testing.T) {
	// A call chain continued by a trailing dot: the old continuation check
	// only knew backslash and plus, so the chained line's literal leaked.
	input := "api_key = decode(\"start\").\n  replace(\"SECRET_BODY_ONE\", \"x\")\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_BODY_ONE") {
		t.Fatalf("dot-continued literal leaked: %q", masked)
	}
	if !strings.Contains(masked, "after = \"safe\"\n") {
		t.Fatalf("code after the closed statement was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

func TestMaskPEMPrivateKeysMasksSSH2AndPGPBlocks(t *testing.T) {
	// The BEGIN/END grammar covers more header spellings than "words and
	// spaces around PRIVATE KEY": SSH2 markers carry a digit, the PGP
	// marker carries a trailing BLOCK word, and a cut-off block still runs
	// to the end of the content.
	ssh2 := "-----BEGIN SSH2 ENCRYPTED PRIVATE KEY-----\nSSH2_SECRET_BODY\n-----END SSH2 ENCRYPTED PRIVATE KEY-----"
	pgp := "-----BEGIN PGP PRIVATE KEY BLOCK-----\nPGP_SECRET_BODY\n-----END PGP PRIVATE KEY BLOCK-----"
	input := "before\n" + ssh2 + "\nmiddle\n" + pgp + "\nafter\n"
	masked := maskPEMPrivateKeys(input)
	for _, fragment := range []string{"SSH2_SECRET_BODY", "PGP_SECRET_BODY"} {
		if strings.Contains(masked, fragment) {
			t.Fatalf("key body %q survived masking: %q", fragment, masked)
		}
	}
	for _, marker := range []string{
		"-----BEGIN SSH2 ENCRYPTED PRIVATE KEY-----", "-----END SSH2 ENCRYPTED PRIVATE KEY-----",
		"-----BEGIN PGP PRIVATE KEY BLOCK-----", "-----END PGP PRIVATE KEY BLOCK-----",
	} {
		if !strings.Contains(masked, marker) {
			t.Fatalf("marker %q was not kept: %q", marker, masked)
		}
	}
	for _, keep := range []string{"before\n", "middle\n", "after\n"} {
		if !strings.Contains(masked, keep) {
			t.Fatalf("text around the blocks was altered: %q", masked)
		}
	}
	assertMaskingKeepsLineStructure(t, input, masked)
	// A cut-off block with no END marker masks to the end of the content.
	cut := "-----BEGIN PGP PRIVATE KEY BLOCK-----\nPGP_CUT_BODY"
	masked = maskPEMPrivateKeys(cut)
	if strings.Contains(masked, "PGP_CUT_BODY") {
		t.Fatalf("cut-off key body survived masking: %q", masked)
	}
	if !strings.Contains(masked, "-----BEGIN PGP PRIVATE KEY BLOCK-----") {
		t.Fatalf("cut-off block's BEGIN marker was not kept: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, cut, masked)
}

func TestMaskMultilineCredentialsBlockCommentKeepsContinuationAndStopsMasking(t *testing.T) {
	// A block comment may carry apostrophes and span lines; it is not
	// code. The scanner must not open a literal from inside it, and a
	// continuation operator before the comment still reaches the operand
	// line after the comment closes — while code after the statement ends
	// stays verbatim.
	input := "api_key = \"start\" + /* user's\nmulti-line note */\n\"SECRET_TAIL\"\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_TAIL") {
		t.Fatalf("literal after the closed block comment leaked: %q", masked)
	}
	for _, keep := range []string{"/* user's", "multi-line note */", "after = \"safe\"\n"} {
		if !strings.Contains(masked, keep) {
			t.Fatalf("comment text or later code was altered: %q", masked)
		}
	}
	assertMaskingKeepsLineStructure(t, input, masked)
	// Without a continuation operator before the comment, the statement
	// ends at the comment and a following literal is a separate statement
	// that must not be masked.
	plain := "api_key = \"start\" /* note's */\n\"not part of the value\"\n"
	masked = maskMultilineCredentials(plain)
	if !strings.Contains(masked, "\"not part of the value\"") {
		t.Fatalf("separate statement after a closed statement was masked: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, plain, masked)
}

func TestMaskMultilineCredentialsBacktickRawStringShieldsCommentMarkers(t *testing.T) {
	// Comment markers inside a raw string literal are literal text: the
	// raw string stays open across them and the continued literal on the
	// next line is still masked.
	input := "api_key = `http://x # not a comment` +\n`SECRET_RAW_BODY`\nafter = \"safe\"\n"
	masked := maskMultilineCredentials(input)
	if strings.Contains(masked, "SECRET_RAW_BODY") {
		t.Fatalf("raw string literal survived masking: %q", masked)
	}
	if !strings.Contains(masked, "after = \"safe\"\n") {
		t.Fatalf("code after the closed statement was altered: %q", masked)
	}
	assertMaskingKeepsLineStructure(t, input, masked)
}

// --- Regression: cancelled claims stop dispatching chunks ---

func TestChunkedAnalyzeStopsDispatchingWhenClaimCancelled(t *testing.T) {
	// Cancelling a running chunked review through cancelOwned's state
	// transition must stop chunk dispatch: chunks that already reached the
	// AI service may finish (here they are aborted with the derived
	// context), but no new chunk request may arrive after cancellation,
	// and the worker must proceed to other jobs. 240 lines of exactly
	// 10,000 runes plan 6 chunks (40 lines per 400,000-rune chunk), far
	// more than the concurrency of 4, so undispatched chunks exist at
	// cancellation time.
	denseLines := make([]string, 240)
	for i := range denseLines {
		denseLines[i] = fmt.Sprintf("L%04d %s", i, strings.Repeat("a", 9993))
	}
	contents := []ReviewContentItem{{Path: "big.txt", Content: strings.Join(denseLines, "\n") + "\n"}}
	plan := planJobChunks(contents)
	if len(plan) < 5 {
		t.Fatalf("fixture plans %d chunks; the cancellation test needs several", len(plan))
	}

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := testJob()
	job.Contents = contents
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}

	release := make(chan struct{})
	var mu sync.Mutex
	arrivals := 0
	arrivalsAtCancel := -1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := readLimitedBody(r)
		var sub ReviewJob
		if err := json.Unmarshal(data, &sub); err != nil && ctx.Err() == nil {
			t.Errorf("decode ai request: %v", err)
		}
		mu.Lock()
		arrivals++
		mu.Unlock()
		// Every chunk blocks until released, so dispatch behavior after
		// the cancellation is observable.
		<-release
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()
	// A t.Fatal below must not leave the blocked handlers holding the
	// server open: httptest.Close waits for active handlers, so the
	// release has to happen before the server closes. The explicit
	// release below and this deferred one share a sync.Once.
	releaseOnce := sync.Once{}
	defer releaseOnce.Do(func() { close(release) })

	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	type chunkedResult struct {
		outcome analysisOutcome
		err     error
	}
	done := make(chan chunkedResult, 1)
	go func() {
		outcome, err := worker.analyzeClaimed(ctx, claimed)
		done <- chunkedResult{outcome, err}
	}()

	// Bounded wait until at least one chunk request arrived (the semaphore
	// lets several run in parallel), then cancel through the exact state
	// transition cancelOwned performs on the claimed record.
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		seen := arrivals
		mu.Unlock()
		if seen >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("chunk analyze calls never reached the AI service")
		}
		time.Sleep(5 * time.Millisecond)
	}
	o.mu.Lock()
	record := o.jobs[claimed.storageID]
	if record.state != StateRunning || record.generation != claimed.generation {
		o.mu.Unlock()
		t.Fatalf("claim not active: state=%s generation=%d want %d", record.state, record.generation, claimed.generation)
	}
	record.state = StateCancelled
	record.updatedAt = o.now()
	o.mu.Unlock()
	mu.Lock()
	arrivalsAtCancel = arrivals
	mu.Unlock()

	// The derived job context aborts the in-flight blocked calls, so the
	// analyze returns without dispatching further chunks.
	result := <-done
	if result.err == nil || !errors.Is(result.err, context.Canceled) {
		t.Fatalf("error = %v; want it to wrap context.Canceled", result.err)
	}
	coverage := result.outcome.coverage
	if coverage == nil {
		t.Fatal("coverage missing from cancelled outcome")
	}
	if coverage.Complete {
		t.Fatal("cancelled review must not report complete coverage")
	}
	if coverage.ChunksFailed < 1 {
		t.Fatalf("coverage reports %d failed chunks; cancelled and undispatched chunks must be named", coverage.ChunksFailed)
	}

	// Unblock the stranded handlers so they can finish. The dispatcher has
	// stopped, so the arrival count must now be stable: only the chunks
	// dispatched before the cancellation (bounded by the analyze
	// concurrency) ever reach the backend.
	releaseOnce.Do(func() { close(release) })
	deadline = time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		seen := arrivals
		mu.Unlock()
		if seen >= arrivalsAtCancel {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("chunk requests that were dispatched before cancellation never arrived: %d of %d", seen, arrivalsAtCancel)
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	stable := arrivals
	mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	after := arrivals
	mu.Unlock()
	if after != stable {
		t.Fatalf("backend received %d chunk requests after the dispatcher stopped", after-stable)
	}
	if after > maxChunkedAnalyzeConcurrency {
		t.Fatalf("backend received %d chunk requests; chunks beyond the pre-cancellation dispatch window must never start", after)
	}
	if after >= len(plan) {
		t.Fatalf("all %d chunks were dispatched; fixture cannot observe undispatched chunks", after)
	}

	// The worker proceeds: a fresh single-pass job claims, runs, and
	// completes after the cancelled review stopped.
	job2 := testJob()
	job2.JobID = "job-2"
	if _, _, err := o.Submit(job2, ""); err != nil {
		t.Fatal(err)
	}
	claimed2, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("worker could not claim the next job after cancellation")
	}
	done2 := make(chan error, 1)
	go func() {
		_, err := worker.analyzeClaimed(context.Background(), claimed2)
		done2 <- err
	}()
	if err := <-done2; err != nil {
		t.Fatalf("next job analyze failed: %v", err)
	}
	if err := o.completeClaimed(claimed2, []ReviewFinding{}, "reviewed"); err != nil {
		t.Fatalf("next job could not complete after cancellation: %v", err)
	}
}

// --- Regression: a queued one-chunk plan reports status-aware coverage ---

func TestOpenReviewQueuedOneChunkPlanCoverage(t *testing.T) {
	// One file over the per-item single-pass cap (one rune past
	// maxReviewContentChars), so the input is chunked even though it fits
	// a single chunk. While queued,
	// the coverage must follow the job status (nothing reviewed yet), not
	// the single-pass shape that reports one reviewed chunk.
	var builder strings.Builder
	builder.WriteString("--- a/one.txt\n+++ b/one.txt\n@@ -0,0 +1,20001 @@\n")
	for i := 1; i <= 20001; i++ {
		builder.WriteString("+")
		builder.WriteString(fmt.Sprintf("%010d", i))
		builder.WriteString("\n")
	}
	diff := builder.String()

	contents, _, _ := diffContents(parseUnifiedDiff(diff))
	if isSinglePassContents(contents) {
		t.Fatal("fixture must be chunked (over the per-item cap)")
	}
	if plan := planJobChunks(contents); len(plan) != 1 {
		t.Fatalf("fixture plans %d chunks; want exactly one", len(plan))
	}

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	response := postOpenReview(t, handler, diff, false)
	if response.Status != StateQueued {
		t.Fatalf("queued status = %s; want queued", response.Status)
	}
	assertCoverage(t, "queued-one-chunk-plan", response.Coverage, 1, 0, 0, 1, 0, false, []int{})
}

// --- Regression: findings survive Unicode separators end to end ---

func TestChunkedAnalyzeRemapsFindingsAcrossUnicodeSeparators(t *testing.T) {
	// The Python adapter numbers the prompt with str.splitlines, which also
	// breaks on U+2028; the chunker counts only LF lines. A U+2028 inside
	// chunk 1's first primary line makes the model's line numbers run one
	// ahead of the physical lines for the rest of the chunk: the old
	// arithmetic misplaces the finding after the separator and drops the
	// chunk's last-line finding past EndLine. 240 lines of exactly 10,000
	// runes plan 8 chunks (40 lines per 400,000-rune chunk, 20-line
	// segments with a 4-line overlap); the U+2028 sits on physical line
	// 37, chunk 1's first primary line.
	denseLines := make([]string, 240)
	for i := range denseLines {
		body := strings.Repeat("a", 9993)
		if i == 36 {
			body = strings.Repeat("a", 4996) + "\u2028" + strings.Repeat("b", 4996)
		}
		denseLines[i] = fmt.Sprintf("L%04d %s", i, body)
	}
	contents := []ReviewContentItem{{Path: "big.txt", Content: strings.Join(denseLines, "\n") + "\n"}}
	plan := planJobChunks(contents)
	if len(plan) < 5 {
		t.Fatalf("fixture plans %d chunks; needs several", len(plan))
	}
	if plan[1].Spans[0].ContentStartLine != 33 || plan[1].Spans[0].StartLine != 37 || plan[1].Spans[0].EndLine != 52 {
		t.Fatalf("unexpected chunk 1 span: %+v; fixture premise broken", plan[1].Spans[0])
	}

	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		if err := json.Unmarshal(data, &sub); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		// Report findings the way the model numbers the prompt: on the last
		// splitlines line of every excerpt, and on the line right after the
		// U+2028 when the excerpt carries one.
		findings := []map[string]any{}
		for _, item := range sub.Contents {
			lineMap := pythonSplitLineMap(item.Content)
			// Quote the cited line (shortened to a 16-rune excerpt) so the
			// finding passes deterministic citation verification against
			// the dispatched segment, as a real model quote would.
			quote := func(line int) string {
				lines := pythonSplitLines(item.Content)
				if line-1 < 0 || line-1 >= len(lines) {
					return ""
				}
				if runes := []rune(lines[line-1]); len(runes) > 16 {
					return string(runes[:16])
				} else {
					return string(runes)
				}
			}
			findings = append(findings, map[string]any{"severity": "low", "file": item.Path, "line": len(lineMap), "title": "last logical line", "evidence": quote(len(lineMap))})
			if index := strings.Index(item.Content, "\u2028"); index >= 0 {
				after := len(pythonSplitLineMap(item.Content[:index])) + 1
				findings = append(findings, map[string]any{"severity": "low", "file": item.Path, "line": after, "title": "after the separator", "evidence": quote(after)})
			}
		}
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	worker := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	job := testJob()
	job.Contents = contents
	outcome, err := worker.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	// Every chunk reports its last primary line (the span EndLines) and
	// chunk 1 additionally reports the second half of the U+2028 line (its
	// first primary line, 37). The old arithmetic produced line 38 for it
	// and dropped the line-52 finding past EndLine.
	expected := map[int]bool{plan[1].Spans[0].StartLine: true}
	for chunk := 0; chunk < len(plan); chunk++ {
		for _, span := range plan[chunk].Spans {
			expected[span.EndLine] = true
		}
	}
	if len(outcome.findings) != len(expected) {
		t.Fatalf("findings = %#v; want %d findings, got %d", outcome.findings, len(expected), len(outcome.findings))
	}
	for _, finding := range outcome.findings {
		if finding.File != "big.txt" || !expected[finding.Line] {
			t.Fatalf("finding = %+v; want big.txt at one of %v", finding, expected)
		}
		delete(expected, finding.Line)
	}
	if len(expected) != 0 {
		t.Fatalf("missing findings at lines %v; the boundary finding was dropped", expected)
	}
}

// --- Regression: trimming keeps a fitting prefix, not half ---

func TestTrimContentsToChunkedCapsKeepsFittingPrefix(t *testing.T) {
	// 651 lines of exactly 10,000 runes plan 21 chunks: each
	// 400,000-rune chunk advances 32 lines (two 20-line segments minus the
	// 4-line overlap), so the total sits far past the 2,000,000-rune cap.
	// Halving the file (the old behavior) would drop almost everything;
	// trimming to the maximal fitting prefix must keep a line-aligned clip
	// close to the full 2,000,000-rune budget.
	lines := make([]string, 651)
	for i := range lines {
		lines[i] = fmt.Sprintf("L%04d %s", i, strings.Repeat("a", 9993))
	}
	contents := []ReviewContentItem{{Path: "big.txt", Content: strings.Join(lines, "\n") + "\n"}}
	originalRunes := utf8.RuneCountInString(contents[0].Content)
	if len(planJobChunks(contents)) != maxChunkedReviewChunks+1 {
		t.Fatalf("fixture plans %d chunks; want exactly %d+1", len(planJobChunks(contents)), maxChunkedReviewChunks)
	}
	trimmed, trimmedPaths, changed := trimContentsToChunkedCaps(contents)
	if !changed {
		t.Fatal("over-cap contents were not trimmed")
	}
	if !contentsWithinChunkedCaps(trimmed) {
		t.Fatal("trimmed contents violate the chunked caps")
	}
	plan := planJobChunks(trimmed)
	// The clip is line-aligned to the total cap; the overlap-aware plan
	// over the surviving lines sits between the minimal packing (2M runes
	// at 400k per chunk) and the chunk cap.
	if minPlan := maxChunkedReviewTotalContentChars / maxReviewTotalContentChars; len(plan) < minPlan || len(plan) > maxChunkedReviewChunks {
		t.Fatalf("trimmed plan = %d chunks; want between %d and %d", len(plan), minPlan, maxChunkedReviewChunks)
	}
	keptRunes := 0
	for _, item := range trimmed {
		keptRunes += utf8.RuneCountInString(item.Content)
	}
	if keptRunes < maxChunkedReviewTotalContentChars-10000 {
		t.Fatalf("trim kept %d of %d runes; a fitting prefix keeps close to the %d-rune budget", keptRunes, originalRunes, maxChunkedReviewTotalContentChars)
	}
	if len(trimmedPaths) != 1 || !trimmedPaths["big.txt"] {
		t.Fatalf("trimmed paths = %#v; must name the clipped file", trimmedPaths)
	}
}

// --- Regression: blank excerpts are dropped after trimming ---

func TestTrimmedBlankExcerptDroppedFromInput(t *testing.T) {
	// File a.txt holds 199 lines of 10,000 runes (1,990,000 runes). File
	// b.txt is 100,000 blank lines followed by one content line, which
	// pushes the combined total past the chunked cap, so b.txt is clipped
	// at a line boundary to the remaining budget — landing entirely inside
	// the blank lines. Such an excerpt has no reviewable code: it must be
	// dropped, the path marked truncated, and the truncation warning kept.
	var builder strings.Builder
	builder.WriteString("--- a/a.txt\n+++ b/a.txt\n@@ -0,0 +1,199 @@\n")
	for i := 1; i <= 199; i++ {
		builder.WriteString("+")
		builder.WriteString(fmt.Sprintf("L%04d %s", i, strings.Repeat("a", 9993)))
		builder.WriteString("\n")
	}
	builder.WriteString("--- a/b.txt\n+++ b/b.txt\n@@ -0,0 +1,100001 @@\n")
	for i := 1; i <= 100000; i++ {
		builder.WriteString("+\n")
	}
	builder.WriteString("+")
	builder.WriteString(strings.Repeat("c", 9999))
	builder.WriteString("\n")

	input, err := inputFromDiff(builder.String(), "review")
	if err != nil {
		t.Fatal(err)
	}
	if !input.truncated {
		t.Fatal("over-cap input was not marked truncated")
	}
	joined := strings.Join(input.warnings, "\n")
	if !strings.Contains(joined, "omitted diff excerpt for b.txt because truncation removed every source line") {
		t.Fatalf("blank-excerpt warning missing: %#v", input.warnings)
	}
	if !strings.Contains(joined, "diff input was truncated to the review content limits") {
		t.Fatalf("truncation warning missing: %#v", input.warnings)
	}
	for _, item := range input.contents {
		if item.Path == "b.txt" {
			t.Fatal("blank trimmed excerpt was kept in the input")
		}
		if item.Path == "a.txt" && len(planJobChunks(input.contents)) > maxChunkedReviewChunks {
			t.Fatal("remaining contents still plan more than the chunk cap")
		}
	}
	found := false
	for _, item := range input.contents {
		if item.Path == "a.txt" {
			found = true
		}
	}
	if !found {
		t.Fatal("the reviewed file a.txt was lost")
	}
}

// --- Finding: trim to the masked bounds the worker dispatches ---

func TestTrimContentsToChunkedCapsTrimsToTheMaskedBounds(t *testing.T) {
	// The trim clips raw contents until the MASKED bounds hold: the
	// [REDACTED] markers can be longer than the secrets they replace, so
	// bounds that hold on the raw input can fail on the masked copies the
	// worker dispatches. The fixture keeps the raw plan and raw total
	// within every cap while masking pushes the masked total past the
	// chunked cap (maskedPlanOverChunkCapFixture), so a trim that only
	// bounded the raw input would return contents the worker still
	// dispatches past the caps.
	raw := []ReviewContentItem(maskedPlanOverChunkCapFixture().Contents)
	if plan := len(planJobChunks(raw)); plan > maxChunkedReviewChunks {
		t.Fatalf("raw fixture plans %d chunks; want at most %d", plan, maxChunkedReviewChunks)
	}
	out, trimmedPaths, trimmed := trimContentsToChunkedCaps(raw)
	if !contentsWithinChunkedCaps(maskedReviewContents(out)) {
		t.Fatalf("trim left the masked bounds violated: %d items", len(out))
	}
	if plan := len(planJobChunks(maskedReviewContents(out))); plan > maxChunkedReviewChunks {
		t.Fatalf("trimmed masked plan = %d chunks; want at most %d", plan, maxChunkedReviewChunks)
	}
	if !trimmed {
		t.Fatal("trim reported no trim")
	}
	if len(trimmedPaths) == 0 {
		t.Fatal("trim reported no trimmed paths")
	}
	// The trim returns raw contents: the caller stores them unchanged in
	// kind, so secrets are never stored, and masking is idempotent, so the
	// worker's own masking of the trimmed contents changes nothing.
	for _, item := range out {
		if strings.Contains(item.Content, "[REDACTED]") {
			t.Fatalf("trim returned masked contents for %q", item.Path)
		}
	}
}

// --- Caps + fallback lane: chunk model provenance ---

func TestAggregatedChunkModelJoinsDistinctModelsInChunkOrder(t *testing.T) {
	// A chunked review may mix the primary and fallback models when the
	// primary times out on some chunks: the label reports every distinct
	// model in chunk order, joined with "+", and skips chunks that
	// reported no model (skipped chunks, failed transports).
	executions := []chunkExecution{
		{httpOK: true, modelStatus: "reviewed", model: "muse-ember-1.1"},
		{httpOK: true, modelStatus: "skipped"},
		{httpOK: true, modelStatus: "reviewed", model: "muse-spark-contributor"},
		{httpOK: true, modelStatus: "reviewed", model: "muse-ember-1.1"},
		{httpOK: false, modelStatus: "", model: ""},
	}
	if got := aggregatedChunkModel(executions); got != "muse-ember-1.1+muse-spark-contributor" {
		t.Fatalf("aggregatedChunkModel = %q; want the distinct join in chunk order", got)
	}
	if got := aggregatedChunkModel([]chunkExecution{{httpOK: true, modelStatus: "skipped"}}); got != "" {
		t.Fatalf("aggregatedChunkModel without models = %q; want empty", got)
	}
}

// --- Devin review round: single-pass claim cancellation + masking ---

func TestSinglePassAnalyzeCancelsWithClaim(t *testing.T) {
	// A cancelled single-pass review must abort its in-flight analyze call
	// like a chunked one does, so the cancelled review cannot keep the
	// sole worker busy until the AI service responds. The error wraps
	// context.Canceled, and the worker proceeds to the next queued job.
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	job := testJob()
	if _, _, err := o.Submit(job, ""); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job was not claimed")
	}

	release := make(chan struct{})
	releaseOnce := sync.Once{}
	defer releaseOnce.Do(func() { close(release) })
	var mu sync.Mutex
	arrivals := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := readLimitedBody(r)
		var sub ReviewJob
		_ = json.Unmarshal(data, &sub)
		mu.Lock()
		arrivals++
		mu.Unlock()
		// Blocks until released, so the abort is observable: the client
		// must leave through the derived context, not the response.
		<-release
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	type analyzeResult struct {
		outcome analysisOutcome
		err     error
	}
	done := make(chan analyzeResult, 1)
	go func() {
		outcome, err := worker.analyzeClaimed(ctx, claimed)
		done <- analyzeResult{outcome, err}
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		seen := arrivals
		mu.Unlock()
		if seen >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("single-pass analyze call never reached the AI service")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Cancel through the exact state transition cancelOwned performs on
	// the claimed record.
	o.mu.Lock()
	record := o.jobs[claimed.storageID]
	if record.state != StateRunning || record.generation != claimed.generation {
		o.mu.Unlock()
		t.Fatalf("claim not active: state=%s generation=%d want %d", record.state, record.generation, claimed.generation)
	}
	record.state = StateCancelled
	record.updatedAt = o.now()
	o.mu.Unlock()

	// The derived job context aborts the blocked call within the watcher
	// tick, long before the handler is released.
	result := <-done
	if result.err == nil || !errors.Is(result.err, context.Canceled) {
		t.Fatalf("error = %v; want it to wrap context.Canceled", result.err)
	}

	// Unblock the stranded handler; the arrival count must stay stable.
	releaseOnce.Do(func() { close(release) })
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	after := arrivals
	mu.Unlock()
	if after != 1 {
		t.Fatalf("backend received %d requests; no request may follow the cancellation", after)
	}

	// The worker proceeds: a fresh single-pass job claims, runs, and
	// completes after the cancelled review stopped.
	job2 := testJob()
	job2.JobID = "job-2"
	if _, _, err := o.Submit(job2, ""); err != nil {
		t.Fatal(err)
	}
	claimed2, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("worker could not claim the next job after cancellation")
	}
	done2 := make(chan error, 1)
	go func() {
		_, err := worker.analyzeClaimed(context.Background(), claimed2)
		done2 <- err
	}()
	if err := <-done2; err != nil {
		t.Fatalf("next job analyze failed: %v", err)
	}
}

func TestSinglePassAnalyzeMasksCredentialsBeforeDispatch(t *testing.T) {
	// A single-pass job carrying a standalone PEM private key block and a
	// multiline secret must reach the AI service masked: the Python
	// redactor does not remove standalone PEM blocks, and the raised
	// per-call caps route previously-chunked excerpts single-pass. Masking
	// preserves the line structure, so findings keep their line numbers.
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQ\nsecond-key-material-line\n-----END PRIVATE KEY-----\n"
	content := pem + "password = \"\"\"a\nb\n\"\"\"\n" + "after = 1\n"
	passwordLine := 1 + strings.Count(content[:strings.Index(content, "password")], "\n")

	for _, tc := range []struct {
		name string
		run  func(*reviewWorker, claimedJob, ReviewJob) (analysisOutcome, error)
	}{
		{"analyze", func(w *reviewWorker, _ claimedJob, job ReviewJob) (analysisOutcome, error) {
			return w.analyze(context.Background(), job)
		}},
		{"analyzeClaimed", func(w *reviewWorker, claimed claimedJob, _ ReviewJob) (analysisOutcome, error) {
			return w.analyzeClaimed(context.Background(), claimed)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
			job := testJob()
			job.Contents = []ReviewContentItem{{Path: "secret.go", Content: content}}
			var claimed claimedJob
			if tc.name == "analyzeClaimed" {
				if _, _, err := o.Submit(job, ""); err != nil {
					t.Fatal(err)
				}
				var ok bool
				claimed, ok = o.claimNextQueued()
				if !ok {
					t.Fatal("job was not claimed")
				}
			}

			var mu sync.Mutex
			var bodies []string
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := readLimitedBody(r)
				mu.Lock()
				bodies = append(bodies, string(data))
				mu.Unlock()
				response, _ := json.Marshal(map[string]any{"job_id": "job-1", "status": "completed", "model_status": "reviewed", "findings": []map[string]any{
					{"severity": "high", "file": "secret.go", "line": passwordLine, "title": "masked assignment", "evidence": "[REDACTED]"},
				}})
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(response)
			}))
			defer ai.Close()

			worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
			outcome, err := tc.run(worker, claimed, job)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("ai requests = %d; want 1", len(bodies))
			}
			if strings.Contains(bodies[0], "MIIEvQ") || strings.Contains(bodies[0], "second-key-material-line") {
				t.Fatal("PEM private key material reached the AI service unmasked")
			}
			// The triple-quoted value a\nb\n is masked to """[REDACTED]
			// with its line breaks preserved, so the escaped secret body
			// "a\nb\n" must not appear anywhere in the forwarded body.
			if strings.Contains(bodies[0], `a\nb\n`) {
				t.Fatal("multiline secret reached the AI service unmasked")
			}
			if !strings.Contains(bodies[0], "[REDACTED]") {
				t.Fatal("dispatched content carries no [REDACTED] markers")
			}
			// The forwarded excerpt keeps the raw line structure, so the
			// finding's line number still maps to the original source.
			if strings.Count(bodies[0], "\\n") != strings.Count(content, "\n") {
				t.Fatalf("forwarded excerpt line structure changed: %d escaped newlines; want %d", strings.Count(bodies[0], "\\n"), strings.Count(content, "\n"))
			}
			if len(outcome.findings) != 1 || outcome.findings[0].Line != passwordLine {
				t.Fatalf("findings = %#v; want the line-%d mapping through the masked excerpt", outcome.findings, passwordLine)
			}
		})
	}
}
