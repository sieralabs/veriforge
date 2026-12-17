package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// All bug-bank fixtures in this E2E test file are TEST-ONLY synthetic entries.

func writeTestOnlyProductionEntry(t *testing.T, dir, filename string, entry bugbank.Entry) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filename), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeTestOnlyProductionBank(t *testing.T) (string, bugbank.Entry) {
	t.Helper()
	prodDir := filepath.Join(t.TempDir(), "production")
	pr := 109
	prodEntry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-e2e-go-traversal",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "Joining request file path with filepath.Join(baseDir, reqPath) before os.ReadFile",
		GuardMissing: "filepath.Clean and filepath.Rel prefix check preventing .. traversal escapes",
		Example:      "target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)",
		Trap:         "Do not flag when filepath.Rel verifies confinement inside baseDir",
		Provenance: &bugbank.Provenance{
			Source:        "test-only-e2e",
			Repository:    "private/secret-provenance-repo",
			CommitSHA:     "cafebabe0123456789",
			PRNumber:      &pr,
			AdjudicatedBy: "secret-adjudicator-handle",
			Note:          "provenance-must-never-enter-prompt",
			Tags:          []string{"test-only"},
		},
	}
	writeTestOnlyProductionEntry(t, prodDir, "pb-test-e2e-go-traversal.json", prodEntry)

	// Also drop a measurement / PR #52 held-out file into the same directory to
	// prove E2E that measurement entries are never loaded or injected.
	pr52 := 52
	measEntry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-e2e-meas-pr52",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "measurement-pr52-sentinel",
		Trigger:      "measurementSentinelPR52Func calling unsafeMeasurementOp(secretArg)",
		GuardMissing: "measurementSentinelGuard check before unsafeMeasurementOp",
		Example:      "measurementSentinelPR52Func(secretArg); unsafeMeasurementOp(secretArg)",
		Trap:         "Do not flag safe callers",
		Provenance: &bugbank.Provenance{
			Source:   "measurement-held-out",
			PRNumber: &pr52,
			HeldOut:  true,
		},
	}
	writeTestOnlyProductionEntry(t, prodDir, "pb-test-e2e-meas-pr52.json", measEntry)

	return prodDir, prodEntry
}

func newCapturingAnalyzeServer(t *testing.T) (*httptest.Server, *[]ReviewJob, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var captured []ReviewJob
	var rawBodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var bodyBuf bytes.Buffer
		_, _ = bodyBuf.ReadFrom(r.Body)
		raw := bodyBuf.String()

		var job ReviewJob
		if err := json.Unmarshal([]byte(raw), &job); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, job)
		rawBodies = append(rawBodies, raw)
		mu.Unlock()

		// Return a citation-verifiable finding referencing line 1 of the first
		// content item when hints were injected, or empty findings otherwise.
		findings := []ReviewFinding{}
		if len(job.Contents) > 0 && len(job.BugBankHints) > 0 {
			firstLine := strings.Split(job.Contents[0].Content, "\n")[0]
			findings = append(findings, ReviewFinding{
				Severity:  "high",
				File:      job.Contents[0].Path,
				Line:      1,
				Title:     "Potential " + job.BugBankHints[0].Class,
				Evidence:  strings.TrimSpace(firstLine),
				Validated: false,
			})
		}

		resp := map[string]any{
			"job_id":       job.JobID,
			"status":       "completed",
			"findings":     findings,
			"model_status": "reviewed",
			"model":        "fake-test-model",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &captured, &rawBodies, &mu
}

func TestBugBankE2E_InjectFlagUnrelatedAndMeasurementExclusion(t *testing.T) {
	prodDir, prodEntry := makeTestOnlyProductionBank(t)
	aiServer, captured, rawBodies, mu := newCapturingAnalyzeServer(t)

	entries, _, err := bugbank.LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newWorkerTestWorker(o, aiServer.URL)
	w.bugBank = retriever

	// --- Case 1: Diff matching known production bank pattern ---
	matchingJob := ReviewJob{
		JobID:      "job-bugbank-match",
		Repository: "org/repo",
		CommitSHA:  "1111111abcdef",
		Mode:       "review",
		Files:      []string{"pkg/files.go"},
		Contents: ReviewContents{{
			Path: "pkg/files.go",
			Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file"))
data, err := os.ReadFile(target)
if err != nil { return err }`,
		}},
	}
	if _, _, err := o.Submit(matchingJob, "k-match"); err != nil {
		t.Fatalf("Submit match failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim matching job")
	}

	resMatch, ok := o.Get(matchingJob.JobID)
	if !ok || resMatch.Status != StateCompleted {
		t.Fatalf("matching job status = %+v, ok=%v", resMatch, ok)
	}
	if resMatch.BugBank == nil || !resMatch.BugBank.Assisted || len(resMatch.BugBank.Entries) != 1 {
		t.Fatalf("expected bank-assisted metadata with 1 entry, got %+v", resMatch.BugBank)
	}
	gotEntry := resMatch.BugBank.Entries[0]
	if gotEntry.ID != prodEntry.ID || gotEntry.Class != prodEntry.Class || gotEntry.Language != "Go" || gotEntry.Similarity < bugbank.DefaultMinSimilarity {
		t.Fatalf("unexpected bug_bank trace entry: %+v", gotEntry)
	}

	// Verify exact forwarded AI payload: compressed hint present, provenance ABSENT.
	mu.Lock()
	if len(*captured) != 1 {
		mu.Unlock()
		t.Fatalf("captured %d AI calls, want 1", len(*captured))
	}
	sentMatch := (*captured)[0]
	rawMatch := (*rawBodies)[0]
	mu.Unlock()

	if len(sentMatch.BugBankHints) != 1 {
		t.Fatalf("expected 1 injected hint in AI request, got %d", len(sentMatch.BugBankHints))
	}
	if sentMatch.BugBankHints[0].Class != prodEntry.Class {
		t.Fatalf("hint class = %q, want %q", sentMatch.BugBankHints[0].Class, prodEntry.Class)
	}
	for _, forbidden := range []string{
		"secret-provenance-repo",
		"cafebabe0123456789",
		"secret-adjudicator-handle",
		"provenance-must-never-enter-prompt",
		prodEntry.ID,
	} {
		if strings.Contains(rawMatch, forbidden) {
			t.Fatalf("provenance/id %q leaked into AI request body: %s", forbidden, rawMatch)
		}
	}

	// --- Case 2: Unrelated diff injects NOTHING ---
	unrelatedJob := ReviewJob{
		JobID:      "job-bugbank-unrelated",
		Repository: "org/repo",
		CommitSHA:  "2222222abcdef",
		Mode:       "review",
		Files:      []string{"math/fib.go"},
		Contents: ReviewContents{{
			Path:    "math/fib.go",
			Content: "func fib(n int) int {\n\tif n <= 1 { return n }\n\treturn fib(n-1) + fib(n-2)\n}",
		}},
	}
	if _, _, err := o.Submit(unrelatedJob, "k-unrelated"); err != nil {
		t.Fatalf("Submit unrelated failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim unrelated job")
	}

	resUnrel, ok := o.Get(unrelatedJob.JobID)
	if !ok || resUnrel.Status != StateCompleted {
		t.Fatalf("unrelated job status = %+v, ok=%v", resUnrel, ok)
	}
	if resUnrel.BugBank != nil {
		t.Fatalf("unrelated diff must not carry bug_bank metadata, got %+v", resUnrel.BugBank)
	}
	mu.Lock()
	sentUnrel := (*captured)[1]
	rawUnrel := (*rawBodies)[1]
	mu.Unlock()
	if len(sentUnrel.BugBankHints) != 0 || strings.Contains(rawUnrel, "bug_bank_hints") {
		t.Fatalf("unrelated diff injected hints into AI request: %s", rawUnrel)
	}

	// --- Case 3: Measurement / PR #52 pattern NEVER injected ---
	measJob := ReviewJob{
		JobID:      "job-bugbank-measurement",
		Repository: "org/repo",
		CommitSHA:  "3333333abcdef",
		Mode:       "review",
		Files:      []string{"pkg/meas.go"},
		Contents: ReviewContents{{
			Path:    "pkg/meas.go",
			Content: "func run(secretArg string) {\n\tmeasurementSentinelPR52Func(secretArg)\n\tunsafeMeasurementOp(secretArg)\n}",
		}},
	}
	if _, _, err := o.Submit(measJob, "k-meas"); err != nil {
		t.Fatalf("Submit measurement job failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim measurement job")
	}

	resMeas, ok := o.Get(measJob.JobID)
	if !ok || resMeas.Status != StateCompleted {
		t.Fatalf("measurement job status = %+v, ok=%v", resMeas, ok)
	}
	if resMeas.BugBank != nil {
		t.Fatalf("measurement entry must NEVER be injected, got %+v", resMeas.BugBank)
	}
	mu.Lock()
	sentMeas := (*captured)[2]
	rawMeas := (*rawBodies)[2]
	mu.Unlock()
	if len(sentMeas.BugBankHints) != 0 || strings.Contains(rawMeas, "measurement-pr52-sentinel") {
		t.Fatalf("measurement entry leaked into AI request: %s", rawMeas)
	}
}

func TestBugBankE2E_FlagDefaultSafeAndClientSpoofRejected(t *testing.T) {
	prodDir, _ := makeTestOnlyProductionBank(t)
	aiServer, captured, _, mu := newCapturingAnalyzeServer(t)

	// Point env at populated production dir, but leave VERIFORGE_BUGBANK_ENABLED unset.
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", aiServer.URL)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newReviewWorkerFromEnv(o)
	if w.bugBank != nil {
		t.Fatalf("expected bugBank retriever to be nil when VERIFORGE_BUGBANK_ENABLED is unset")
	}

	job := ReviewJob{
		JobID:      "job-flag-off",
		Repository: "org/repo",
		CommitSHA:  "4444444abcdef",
		Mode:       "review",
		Files:      []string{"pkg/files.go"},
		Contents: ReviewContents{{
			Path:    "pkg/files.go",
			Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`,
		}},
	}
	if _, _, err := o.Submit(job, "k-flag-off"); err != nil {
		t.Fatal(err)
	}
	w.processOnce(context.Background())

	res, _ := o.Get(job.JobID)
	if res.BugBank != nil {
		t.Fatalf("flag-off run must not set bug_bank metadata: %+v", res.BugBank)
	}
	mu.Lock()
	if len(*captured) != 1 || len((*captured)[0].BugBankHints) != 0 {
		mu.Unlock()
		t.Fatalf("flag-off run must not inject hints")
	}
	mu.Unlock()

	// External HTTP callers on POST /v1/reviews cannot spoof bug_bank_hints.
	handler := newHandler()
	spoofPayload := `{
		"job_id": "job-spoof-1",
		"repository": "org/repo",
		"commit_sha": "5555555abcdef",
		"mode": "review",
		"bug_bank_hints": [{
			"class": "spoof",
			"trigger": "t",
			"guard_missing": "g",
			"example": "e",
			"trap": "x"
		}]
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(spoofPayload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /v1/reviews with client bug_bank_hints status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestBugBankE2E_OpenReviewMetadataFlagged(t *testing.T) {
	prodDir, prodEntry := makeTestOnlyProductionBank(t)
	aiServer, _, _, _ := newCapturingAnalyzeServer(t)

	entries, _, err := bugbank.LoadProductionDir(prodDir)
	if err != nil {
		t.Fatal(err)
	}

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newWorkerTestWorker(o, aiServer.URL)
	w.bugBank = bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.processOnce(ctx)
			}
		}
	}()

	recDir := filepath.Join(recordingsTempDir(t), "open-reviews")
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recDir)
	auth, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{
		Token:     "tok",
		Principal: Principal{ID: "u", TenantID: "t", Repository: "org/repo", Role: RoleOwner},
	}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(o, auth)

	diff := `diff --git a/pkg/files.go b/pkg/files.go
new file mode 100644
--- /dev/null
+++ b/pkg/files.go
@@ -0,0 +1,4 @@
+package files
+func read(baseDir string, r *http.Request) ([]byte, error) {
+	target := filepath.Join(baseDir, r.URL.Query().Get("file"))
+	return os.ReadFile(target)
+}
`
	body, _ := json.Marshal(map[string]any{"diff": diff, "wait": true, "wait_seconds": 10})
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/open/reviews status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode open review response: %v", err)
	}
	if resp.Status != StateCompleted {
		t.Fatalf("open review status = %q, want completed", resp.Status)
	}
	if resp.BugBank == nil || !resp.BugBank.Assisted || len(resp.BugBank.Entries) != 1 || resp.BugBank.Entries[0].ID != prodEntry.ID {
		t.Fatalf("open review missing expected bug_bank metadata: %+v", resp.BugBank)
	}

	// Wait for the async terminal recording to settle so both recording
	// persistence of bug_bank is verified and t.TempDir cleanup never races.
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, err := os.ReadFile(filepath.Join(recDir, resp.JobID+".json"))
		if err == nil {
			var archived openReviewRecording
			if json.Unmarshal(raw, &archived) == nil && archived.Status == StateCompleted && archived.ComparatorFetch.Status == comparatorFetchNotApplicable {
				if archived.BugBank == nil || !archived.BugBank.Assisted || len(archived.BugBank.Entries) != 1 || archived.BugBank.Entries[0].ID != prodEntry.ID {
					t.Fatalf("archived open recording bug_bank = %+v, want [%s]", archived.BugBank, prodEntry.ID)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for open review recording %s", resp.JobID)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestBugBankE2E_ChunkedAggregationAndPersistence(t *testing.T) {
	prodDir, prodEntry := makeTestOnlyProductionBank(t)
	aiServer, captured, _, mu := newCapturingAnalyzeServer(t)

	entries, _, err := bugbank.LoadProductionDir(prodDir)
	if err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(t.TempDir(), "state.json")
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, statePath, PersistenceOptions{MaxJobs: 10})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorkerTestWorker(o, aiServer.URL)
	w.bugBank = bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

	// Build a two-file job that exceeds single-pass total cap (400k runes) so
	// analyzeChunked splits it into 2 chunks: chunk 0 matches the production
	// path-traversal pattern; chunk 1 is unrelated padding.
	padLine := "// filler comment line for chunk splitting 0123456789abcdef0123456789abcdef\n"
	pad := strings.Repeat(padLine, 3500) // ~262k runes > 200k per file? keep under 200k per file -> 2500*75 = 187,500
	pad = strings.Repeat(padLine, 2500)
	matchContent := "package files\nfunc read(baseDir string, r *http.Request) ([]byte, error) {\n\ttarget := filepath.Join(baseDir, r.URL.Query().Get(\"file\"))\n\treturn os.ReadFile(target)\n}\n" + pad
	unrelContent := "package mathx\nfunc add(a, b int) int { return a + b }\n" + pad
	extraContent := "package mathy\nfunc sub(a, b int) int { return a - b }\n" + pad

	job := ReviewJob{
		JobID:      "job-bugbank-chunked",
		Repository: "org/repo",
		CommitSHA:  "6666666abcdef",
		Mode:       "review",
		Files:      []string{"pkg/files.go", "pkg/mathx.go", "pkg/mathy.go"},
		Contents: ReviewContents{
			{Path: "pkg/files.go", Content: matchContent},
			{Path: "pkg/mathx.go", Content: unrelContent},
			{Path: "pkg/mathy.go", Content: extraContent},
		},
	}
	if _, _, err := o.Submit(job, "k-chunked"); err != nil {
		t.Fatalf("Submit chunked failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim chunked job")
	}

	res, ok := o.Get(job.JobID)
	if !ok || res.Status != StateCompleted {
		t.Fatalf("chunked job status = %+v, ok=%v", res, ok)
	}
	if res.BugBank == nil || !res.BugBank.Assisted || len(res.BugBank.Entries) != 1 || res.BugBank.Entries[0].ID != prodEntry.ID {
		t.Fatalf("chunked job bug_bank = %+v, want [%s]", res.BugBank, prodEntry.ID)
	}

	// Verify chunked calls happened (>1 AI call) and only the matching chunk got hints.
	mu.Lock()
	calls := len(*captured)
	hintedCalls := 0
	for _, c := range *captured {
		if len(c.BugBankHints) > 0 {
			hintedCalls++
		}
	}
	mu.Unlock()
	if calls < 2 {
		t.Fatalf("expected >=2 chunked AI calls, got %d", calls)
	}
	if hintedCalls != 1 {
		t.Fatalf("expected exactly 1 chunk call to receive hints, got %d of %d", hintedCalls, calls)
	}

	// Reload persisted orchestrator from disk and confirm bug_bank metadata survives restart.
	reloaded, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 1}, statePath, PersistenceOptions{MaxJobs: 10})
	if err != nil {
		t.Fatalf("reload orchestrator: %v", err)
	}
	resReloaded, ok := reloaded.Get(job.JobID)
	if !ok || resReloaded.BugBank == nil || !resReloaded.BugBank.Assisted || len(resReloaded.BugBank.Entries) != 1 || resReloaded.BugBank.Entries[0].ID != prodEntry.ID {
		t.Fatalf("reloaded bug_bank metadata = %+v, want [%s]", resReloaded.BugBank, prodEntry.ID)
	}
}

func TestBugBankE2E_EmbeddedPatchFixtureInSourceReceivesHints(t *testing.T) {
	prodDir, prodEntry := makeTestOnlyProductionBank(t)
	aiServer, captured, _, mu := newCapturingAnalyzeServer(t)

	entries, _, err := bugbank.LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newWorkerTestWorker(o, aiServer.URL)
	w.bugBank = retriever

	sourceWithEmbeddedDiff := "package files\n" +
		"func read(baseDir string, r *http.Request) ([]byte, error) {\n" +
		"\ttarget := filepath.Join(baseDir, r.URL.Query().Get(\"file\"))\n" +
		"\treturn os.ReadFile(target)\n" +
		"}\n" +
		"const samplePatchFixture = `\n" +
		"diff --git a/other/fixture.go b/other/fixture.go\n" +
		"--- a/other/fixture.go\n" +
		"+++ b/other/fixture.go\n" +
		"@@ -1,2 +1,2 @@\n" +
		"-oldLine := 1\n" +
		"+newLine := 2\n" +
		" keepLine()\n" +
		"`\n"

	// --- Part 1: Direct worker review ---
	directJob := ReviewJob{
		JobID:      "job-bugbank-embedded-patch",
		Repository: "org/repo",
		CommitSHA:  "7777777abcdef",
		Mode:       "review",
		Files:      []string{"pkg/files_test.go"},
		Contents: ReviewContents{{
			Path:    "pkg/files_test.go",
			Content: sourceWithEmbeddedDiff,
		}},
	}
	if _, _, err := o.Submit(directJob, "k-embedded-direct"); err != nil {
		t.Fatalf("Submit direct embedded-patch job failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim direct embedded-patch job")
	}

	resDirect, ok := o.Get(directJob.JobID)
	if !ok || resDirect.Status != StateCompleted {
		t.Fatalf("direct embedded-patch job status = %+v, ok=%v", resDirect, ok)
	}
	if resDirect.BugBank == nil || !resDirect.BugBank.Assisted || len(resDirect.BugBank.Entries) != 1 || resDirect.BugBank.Entries[0].ID != prodEntry.ID {
		t.Fatalf("direct embedded-patch job bug_bank = %+v, want [%s]", resDirect.BugBank, prodEntry.ID)
	}
	mu.Lock()
	if len(*captured) != 1 || len((*captured)[0].BugBankHints) != 1 || (*captured)[0].BugBankHints[0].Class != prodEntry.Class {
		mu.Unlock()
		t.Fatalf("direct embedded-patch job hints mismatch: %+v", *captured)
	}
	mu.Unlock()

	// Verify chunkSubJob propagates contentKind so chunked source reviews keep explicit kind.
	sub := chunkSubJob(
		ReviewJob{JobID: "job-chunk-kind", contentKind: bugbank.ContentKindSource},
		reviewChunk{
			Contents: []ReviewContentItem{{Path: "pkg/files.go", Content: "package files\n"}},
			Spans:    []chunkSpan{{Path: "pkg/files.go", ContentStartLine: 1, StartLine: 1, EndLine: 1}},
		},
		0,
		[]string{"pkg/files.go#chunk0-seg0-L1-1"},
	)
	if sub.contentKind != bugbank.ContentKindSource {
		t.Fatalf("chunkSubJob contentKind = %q, want %q", sub.contentKind, bugbank.ContentKindSource)
	}

	// --- Part 2: /v1/open/reviews ---
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.processOnce(ctx)
			}
		}
	}()

	recDir := filepath.Join(recordingsTempDir(t), "open-reviews")
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recDir)
	auth, err := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{
		Token:     "tok",
		Principal: Principal{ID: "u", TenantID: "t", Repository: "org/repo", Role: RoleOwner},
	}}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(o, auth)

	srcLines := strings.Split(strings.TrimSuffix(sourceWithEmbeddedDiff, "\n"), "\n")
	var diffBuf strings.Builder
	fmt.Fprintf(&diffBuf, "diff --git a/pkg/files_test.go b/pkg/files_test.go\nnew file mode 100644\n--- /dev/null\n+++ b/pkg/files_test.go\n@@ -0,0 +1,%d @@\n", len(srcLines))
	for _, line := range srcLines {
		diffBuf.WriteByte('+')
		diffBuf.WriteString(line)
		diffBuf.WriteByte('\n')
	}

	body, _ := json.Marshal(map[string]any{"diff": diffBuf.String(), "wait": true, "wait_seconds": 10})
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/open/reviews status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp openReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode open review response: %v", err)
	}
	if resp.Status != StateCompleted {
		t.Fatalf("open review status = %q, want completed", resp.Status)
	}
	if resp.BugBank == nil || !resp.BugBank.Assisted || len(resp.BugBank.Entries) != 1 || resp.BugBank.Entries[0].ID != prodEntry.ID {
		t.Fatalf("open review embedded-patch bug_bank = %+v, want [%s]", resp.BugBank, prodEntry.ID)
	}
	mu.Lock()
	if len(*captured) != 2 || len((*captured)[1].BugBankHints) != 1 || (*captured)[1].BugBankHints[0].Class != prodEntry.Class {
		mu.Unlock()
		t.Fatalf("open review embedded-patch hints mismatch: %+v", *captured)
	}
	mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, err := os.ReadFile(filepath.Join(recDir, resp.JobID+".json"))
		if err == nil {
			var archived openReviewRecording
			if json.Unmarshal(raw, &archived) == nil && archived.Status == StateCompleted && archived.ComparatorFetch.Status == comparatorFetchNotApplicable {
				if archived.BugBank == nil || !archived.BugBank.Assisted || len(archived.BugBank.Entries) != 1 || archived.BugBank.Entries[0].ID != prodEntry.ID {
					t.Fatalf("archived open recording bug_bank = %+v, want [%s]", archived.BugBank, prodEntry.ID)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for open review recording %s", resp.JobID)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestBugBankE2E_ChunkedLongPathPreservesLanguageAndRemapsFinding(t *testing.T) {
	prodDir, prodEntry := makeTestOnlyProductionBank(t)
	aiServer, captured, rawBodies, mu := newCapturingAnalyzeServer(t)

	entries, _, err := bugbank.LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newWorkerTestWorker(o, aiServer.URL)
	w.bugBank = retriever

	// Build a permitted ~500-character .go path (under maxReviewContentPathChars=512)
	// long enough that chunkSegmentAliases truncates off ".go" before appending
	// "#chunkN-segM-L...".
	longGoPath := strings.Repeat("deep/nested/", 41) + "handler_file.go" // 492 + 15 = 507 chars
	if n := utf8.RuneCountInString(longGoPath); n < 495 || n > maxReviewContentPathChars {
		t.Fatalf("longGoPath length = %d, want in [495, %d]", n, maxReviewContentPathChars)
	}

	// Single oversized file (> maxReviewTotalContentChars=400k) forces analyzeChunked
	// to split longGoPath across >=2 chunks. Chunk 0 carries the matching Go
	// path-traversal pattern at lines 1-5; later chunks carry unrelated padding.
	padLine := "// filler comment line for chunk splitting 0123456789abcdef0123456789abcdef\n"
	content := "package files\nfunc read(baseDir string, r *http.Request) ([]byte, error) {\n\ttarget := filepath.Join(baseDir, r.URL.Query().Get(\"file\"))\n\treturn os.ReadFile(target)\n}\n" +
		strings.Repeat(padLine, 6000) // ~456k runes > maxReviewTotalContentChars

	job := ReviewJob{
		JobID:      "job-bugbank-chunked-long-path",
		Repository: "org/repo",
		CommitSHA:  "8888888abcdef",
		Mode:       "review",
		Files:      []string{longGoPath},
		Contents: ReviewContents{{
			Path:    longGoPath,
			Content: content,
		}},
	}
	if _, _, err := o.Submit(job, "k-chunked-long-path"); err != nil {
		t.Fatalf("Submit chunked long-path job failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim chunked long-path job")
	}

	res, ok := o.Get(job.JobID)
	if !ok || res.Status != StateCompleted {
		t.Fatalf("chunked long-path job status = %+v, ok=%v", res, ok)
	}

	// Verify chunked execution, truncated alias paths, absence of unexported
	// contentOriginalPaths in forwarded JSON, and Go hint injection.
	mu.Lock()
	calls := append([]ReviewJob(nil), (*captured)...)
	bodies := append([]string(nil), (*rawBodies)...)
	mu.Unlock()

	if len(calls) < 2 {
		t.Fatalf("expected >=2 chunked AI calls, got %d", len(calls))
	}
	for i, raw := range bodies {
		if strings.Contains(raw, "contentOriginalPaths") {
			t.Fatalf("call %d leaked contentOriginalPaths into forwarded AI JSON: %s", i, raw)
		}
	}

	hintedCalls := 0
	for i, c := range calls {
		if len(c.Contents) == 0 {
			t.Fatalf("call %d forwarded empty Contents", i)
		}
		for _, item := range c.Contents {
			if !strings.Contains(item.Path, "#chunk") {
				t.Fatalf("call %d alias path %q missing #chunk suffix", i, item.Path)
			}
			if strings.HasSuffix(item.Path, ".go") {
				t.Fatalf("call %d alias path %q unexpectedly ends in .go", i, item.Path)
			}
			base, _, _ := strings.Cut(item.Path, "#chunk")
			if strings.HasSuffix(base, ".go") {
				t.Fatalf("call %d alias base %q still ends in .go; truncation did not occur", i, base)
			}
			if lang, detected := bugbank.LanguageFromPath(item.Path); detected {
				t.Fatalf("call %d LanguageFromPath(%q) = %q, want undetected (truncated extension)", i, item.Path, lang)
			}
		}
		if len(c.BugBankHints) > 0 {
			hintedCalls++
			if len(c.BugBankHints) != 1 || c.BugBankHints[0].Class != prodEntry.Class {
				t.Fatalf("call %d injected hints = %+v, want [%s]", i, c.BugBankHints, prodEntry.Class)
			}
		}
	}
	if hintedCalls != 1 {
		t.Fatalf("expected exactly 1 hinted chunk call, got %d of %d", hintedCalls, len(calls))
	}

	// Completed job metadata must report Assisted: true with the Go entry.
	if res.BugBank == nil || !res.BugBank.Assisted || len(res.BugBank.Entries) != 1 {
		t.Fatalf("chunked long-path bug_bank metadata = %+v, want Assisted with 1 entry", res.BugBank)
	}
	gotEntry := res.BugBank.Entries[0]
	if gotEntry.ID != prodEntry.ID || gotEntry.Class != prodEntry.Class || gotEntry.Language != "Go" || gotEntry.Similarity < bugbank.DefaultMinSimilarity {
		t.Fatalf("unexpected bug_bank trace entry: %+v", gotEntry)
	}

	// Finding emitted by the fake AI server on the truncated alias path must be
	// remapped back to the original ~500-character .go path.
	if len(res.Findings) != 1 {
		t.Fatalf("expected 1 remapped finding, got %d: %+v", len(res.Findings), res.Findings)
	}
	if res.Findings[0].File != longGoPath {
		t.Fatalf("finding File = %q, want original path %q", res.Findings[0].File, longGoPath)
	}
	if res.Findings[0].Line != 1 || !res.Findings[0].CitationVerified {
		t.Fatalf("unexpected remapped finding details: %+v", res.Findings[0])
	}
}

func makeTestOnlyRefreshEntry() (bugbank.Entry, ReviewJob) {
	pr := 204
	entry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-refresh-go-traversal",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "Joining request file path with filepath.Join(baseDir, reqPath) before os.ReadFile",
		GuardMissing: "filepath.Clean and filepath.Rel prefix check preventing .. traversal escapes",
		Example:      "target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)",
		Trap:         "Do not flag when filepath.Rel verifies confinement inside baseDir",
		Provenance: &bugbank.Provenance{
			Source:        "test-only-refresh",
			Repository:    "org/repo",
			CommitSHA:     "abcdef0123456789",
			PRNumber:      &pr,
			AdjudicatedBy: "test-adjudicator",
		},
	}
	matchingJob := ReviewJob{
		JobID:      "job-bugbank-refresh-match",
		Repository: "org/repo",
		CommitSHA:  "9999999abcdef",
		Mode:       "review",
		Files:      []string{"pkg/files.go"},
		Contents: ReviewContents{{
			Path: "pkg/files.go",
			Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file"))
data, err := os.ReadFile(target)
if err != nil { return err }`,
		}},
	}
	return entry, matchingJob
}

func TestBugBankRetrieverRefreshesOnPromotedEntryAndSkipsUnchanged(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newReviewWorkerFromEnv(o)

	entry, matchingJob := makeTestOnlyRefreshEntry()

	// 1. Empty bank dir: no hints attached, no reload triggered.
	job1, meta1 := w.attachBugBankHints(matchingJob)
	if meta1 != nil || len(job1.BugBankHints) != 0 {
		t.Fatalf("empty bank attach = hints:%+v meta:%+v, want none", job1.BugBankHints, meta1)
	}
	if w.bugBankReloadCount != 0 {
		t.Fatalf("bugBankReloadCount after empty check = %d, want 0", w.bugBankReloadCount)
	}

	// 2. Promote a new entry into the live production directory without restart.
	created, err := bugbank.WriteProductionEntry(prodDir, entry)
	if err != nil || !created {
		t.Fatalf("WriteProductionEntry = (%v, %v), want (true, nil)", created, err)
	}

	job2, meta2 := w.attachBugBankHints(matchingJob)
	if meta2 == nil || !meta2.Assisted || len(meta2.Entries) != 1 || meta2.Entries[0].ID != entry.ID {
		t.Fatalf("refreshed attach meta = %+v, want Assisted with [%s]", meta2, entry.ID)
	}
	if len(job2.BugBankHints) != 1 || job2.BugBankHints[0].Class != entry.Class {
		t.Fatalf("refreshed attach hints = %+v, want [%s]", job2.BugBankHints, entry.Class)
	}
	if w.bugBankReloadCount != 1 {
		t.Fatalf("bugBankReloadCount after promotion = %d, want 1", w.bugBankReloadCount)
	}

	// 3. Unchanged directory signature must NOT reload again.
	job3, meta3 := w.attachBugBankHints(matchingJob)
	if meta3 == nil || !meta3.Assisted || len(meta3.Entries) != 1 || meta3.Entries[0].ID != entry.ID {
		t.Fatalf("unchanged attach meta = %+v, want Assisted with [%s]", meta3, entry.ID)
	}
	if len(job3.BugBankHints) != 1 || job3.BugBankHints[0].Class != entry.Class {
		t.Fatalf("unchanged attach hints = %+v, want [%s]", job3.BugBankHints, entry.Class)
	}
	if w.bugBankReloadCount != 1 {
		t.Fatalf("bugBankReloadCount after unchanged dir = %d, want 1 (no reload)", w.bugBankReloadCount)
	}
}

func TestBugBankRetrieverKeepsOldRetrieverOnReloadError(t *testing.T) {
	baseDir := t.TempDir()
	prodDir := filepath.Join(baseDir, "production")
	entry, matchingJob := makeTestOnlyRefreshEntry()

	if created, err := bugbank.WriteProductionEntry(prodDir, entry); err != nil || !created {
		t.Fatalf("WriteProductionEntry = (%v, %v), want (true, nil)", created, err)
	}

	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newReviewWorkerFromEnv(o)

	// Confirm initial load works before inducing errors.
	_, initialMeta := w.attachBugBankHints(matchingJob)
	if initialMeta == nil || !initialMeta.Assisted || len(initialMeta.Entries) != 1 || initialMeta.Entries[0].ID != entry.ID {
		t.Fatalf("initial attach meta = %+v, want Assisted with [%s]", initialMeta, entry.ID)
	}
	if w.bugBankReloadCount != 0 {
		t.Fatalf("initial bugBankReloadCount = %d, want 0", w.bugBankReloadCount)
	}

	// Error case 1: directory signature error (replace directory with a regular file; works as root).
	backupDir := prodDir + ".bak"
	if err := os.Rename(prodDir, backupDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prodDir, []byte("not-a-directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	jobSigErr, metaSigErr := w.attachBugBankHints(matchingJob)
	if metaSigErr == nil || !metaSigErr.Assisted || len(metaSigErr.Entries) != 1 || metaSigErr.Entries[0].ID != entry.ID {
		t.Fatalf("signature-error attach meta = %+v, want preserved [%s]", metaSigErr, entry.ID)
	}
	if len(jobSigErr.BugBankHints) != 1 || jobSigErr.BugBankHints[0].Class != entry.Class {
		t.Fatalf("signature-error attach hints = %+v, want preserved [%s]", jobSigErr.BugBankHints, entry.Class)
	}
	if w.bugBankReloadCount != 0 {
		t.Fatalf("bugBankReloadCount after signature error = %d, want 0", w.bugBankReloadCount)
	}

	// Restore directory cleanly before testing LoadProductionDir error.
	if err := os.Remove(prodDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backupDir, prodDir); err != nil {
		t.Fatal(err)
	}

	// Error case 2: signature succeeds with changed contents, but LoadProductionDir rejects forbidden dir.
	heldOutDir := filepath.Join(baseDir, "held-out")
	if err := os.MkdirAll(heldOutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(heldOutDir, "pb-different.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w.bugBankMu.Lock()
	origSig := w.bugBankDirSig
	w.bugBankCfg.ProductionDir = heldOutDir
	w.bugBankMu.Unlock()

	jobLoadErr, metaLoadErr := w.attachBugBankHints(matchingJob)
	if metaLoadErr == nil || !metaLoadErr.Assisted || len(metaLoadErr.Entries) != 1 || metaLoadErr.Entries[0].ID != entry.ID {
		t.Fatalf("load-error attach meta = %+v, want preserved [%s]", metaLoadErr, entry.ID)
	}
	if len(jobLoadErr.BugBankHints) != 1 || jobLoadErr.BugBankHints[0].Class != entry.Class {
		t.Fatalf("load-error attach hints = %+v, want preserved [%s]", jobLoadErr.BugBankHints, entry.Class)
	}
	if w.bugBankReloadCount != 0 {
		t.Fatalf("bugBankReloadCount after load error = %d, want 0", w.bugBankReloadCount)
	}
	w.bugBankMu.Lock()
	gotSig := w.bugBankDirSig
	w.bugBankMu.Unlock()
	if gotSig != origSig {
		t.Fatalf("bugBankDirSig changed on failed reload: got %q, want %q", gotSig, origSig)
	}
}

func TestBugBankRetrieverDisabledDoesNotRefreshAndDirectWorkerUnchanged(t *testing.T) {
	entry, matchingJob := makeTestOnlyRefreshEntry()

	// Part 1: Disabled opt-in flag stays disabled even after an entry is written to the directory.
	disabledDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(disabledDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "false")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", disabledDir)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	wDisabled := newReviewWorkerFromEnv(o)
	if wDisabled.bugBank != nil {
		t.Fatalf("disabled worker initialized non-nil retriever")
	}

	if created, err := bugbank.WriteProductionEntry(disabledDir, entry); err != nil || !created {
		t.Fatalf("WriteProductionEntry = (%v, %v), want (true, nil)", created, err)
	}

	jobDisabled, metaDisabled := wDisabled.attachBugBankHints(matchingJob)
	if metaDisabled != nil || len(jobDisabled.BugBankHints) != 0 {
		t.Fatalf("disabled worker attached hints/meta after write: hints=%+v meta=%+v", jobDisabled.BugBankHints, metaDisabled)
	}
	if wDisabled.bugBank != nil || wDisabled.bugBankReloadCount != 0 {
		t.Fatalf("disabled worker mutated retriever or reload count: retriever=%v reloads=%d", wDisabled.bugBank, wDisabled.bugBankReloadCount)
	}

	// Part 2: Direct test-constructed worker (bugBank set, no env config) retrieves
	// without touching the filesystem or incrementing reload count.
	entries, _, err := bugbank.LoadProductionDir(disabledDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	retriever := bugbank.NewRetriever(
		bugbank.NewHashedNGramEmbedder(),
		entries,
		bugbank.DefaultMinSimilarity,
		bugbank.MaxInjectedEntries,
		bugbank.MaxInjectedTokens,
	)
	wDirect := newWorkerTestWorker(o, "http://127.0.0.1:0/unused")
	wDirect.bugBank = retriever

	// Remove the directory to prove direct workers do not touch the filesystem.
	if err := os.RemoveAll(disabledDir); err != nil {
		t.Fatal(err)
	}

	jobDirect, metaDirect := wDirect.attachBugBankHints(matchingJob)
	if metaDirect == nil || !metaDirect.Assisted || len(metaDirect.Entries) != 1 || metaDirect.Entries[0].ID != entry.ID {
		t.Fatalf("direct worker attach meta = %+v, want Assisted with [%s]", metaDirect, entry.ID)
	}
	if len(jobDirect.BugBankHints) != 1 || jobDirect.BugBankHints[0].Class != entry.Class {
		t.Fatalf("direct worker attach hints = %+v, want [%s]", jobDirect.BugBankHints, entry.Class)
	}
	if wDirect.bugBankReloadCount != 0 {
		t.Fatalf("direct worker bugBankReloadCount = %d, want 0", wDirect.bugBankReloadCount)
	}
}

func TestValidateBugBankMetadataAcceptsMarkdownAndRejectsInvalid(t *testing.T) {
	for _, lang := range []string{"Go", "Rust", "TypeScript", "Python", "Gno", "Markdown", "CSS"} {
		meta := &BugBankMetadata{
			Assisted: true,
			Entries: []BugBankInjectedEntry{{
				ID:         "pb-md-webhook-tenant-identity",
				Class:      "docs-missing-webhook-tenant-identity",
				Language:   lang,
				Similarity: 0.45,
			}},
		}
		if err := validateBugBankMetadata(meta); err != nil {
			t.Errorf("validateBugBankMetadata(%q) returned unexpected error: %v", lang, err)
		}
	}

	for _, badLang := range []string{"", "Ruby", "Java", "markdown", "MD", "css", "Css", "SCSS"} {
		meta := &BugBankMetadata{
			Assisted: true,
			Entries: []BugBankInjectedEntry{{
				ID:         "pb-test-bad-lang",
				Class:      "some-class",
				Language:   badLang,
				Similarity: 0.45,
			}},
		}
		if err := validateBugBankMetadata(meta); err == nil {
			t.Errorf("validateBugBankMetadata(%q) succeeded, want error", badLang)
		}
	}
}

func TestBugBankE2E_EmbeddedSeedActivatedWithEmptyOrMissingDir(t *testing.T) {
	aiServer, captured, rawBodies, mu := newCapturingAnalyzeServer(t)

	// Point production dir at a missing directory; embedded seed still activates when flag is true.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "production")
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", missingDir)
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", aiServer.URL)

	seeds, err := bugbank.SeedEntries()
	if err != nil {
		t.Fatalf("bugbank.SeedEntries() failed: %v", err)
	}
	seedCount := len(seeds)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newReviewWorkerFromEnv(o)
	if w.bugBank == nil {
		t.Fatal("expected non-nil bugBank retriever from embedded seed when VERIFORGE_BUGBANK_ENABLED=true")
	}
	if got := w.bugBank.EntryCount(); got != seedCount {
		t.Fatalf("bugBank.EntryCount() = %d, want %d (embedded seed)", got, seedCount)
	}

	// Case 1: Realistic Markdown docs excerpt (PR #58 docs/configuration.md webhook + TLS proxy lines)
	// should retrieve both embedded Markdown seed entries and never leak provenance.
	pr58ConfigSnippet := `Webhooks need both settings and ingress:
add ` + "`VERIFORGE_GITHUB_WEBHOOK_SECRET`" + `,
` + "`VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`" + `, and
` + "`VERIFORGE_GITHUB_WEBHOOK_TENANT`" + ` to the platform environment in the
Compose override (setting them in ` + "`staging.env`" + ` alone does not pass them
into the container), and place a TLS reverse proxy on a network that also
reaches the platform on port 8080, route ` + "`POST /v1/webhooks/github`" + ` to it,
and publish only the proxy — the platform publishes no port and sits on
internal networks.`

	matchJob := ReviewJob{
		JobID:      "job-seed-md-match",
		Repository: "sieralabs/veriforge",
		CommitSHA:  "aaaaaaa123456",
		Mode:       "review",
		Files:      []string{"docs/configuration.md"},
		Contents: ReviewContents{{
			Path:    "docs/configuration.md",
			Content: pr58ConfigSnippet,
		}},
	}
	if _, _, err := o.Submit(matchJob, "k-seed-md-match"); err != nil {
		t.Fatalf("Submit match failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim seed Markdown job")
	}

	resMatch, ok := o.Get(matchJob.JobID)
	if !ok || resMatch.Status != StateCompleted {
		t.Fatalf("seed Markdown job status = %+v, ok=%v", resMatch, ok)
	}
	if resMatch.BugBank == nil || !resMatch.BugBank.Assisted {
		t.Fatalf("expected bank-assisted metadata for Markdown docs match, got %+v", resMatch.BugBank)
	}
	if err := validateBugBankMetadata(resMatch.BugBank); err != nil {
		t.Fatalf("validateBugBankMetadata rejected seed metadata: %v", err)
	}
	matchedIDs := make(map[string]float64, len(resMatch.BugBank.Entries))
	for _, e := range resMatch.BugBank.Entries {
		if e.Language != "Markdown" {
			t.Fatalf("expected Markdown entry, got %+v", e)
		}
		if e.Similarity < bugbank.DefaultMinSimilarity {
			t.Fatalf("entry %s similarity %.4f < %.2f", e.ID, e.Similarity, bugbank.DefaultMinSimilarity)
		}
		matchedIDs[e.ID] = e.Similarity
		t.Logf("E2E PR#58 docs/configuration.md matched seed %s (similarity=%.4f)", e.ID, e.Similarity)
	}
	for _, wantID := range []string{"pb-md-webhook-tenant-identity", "pb-md-tls-proxy-external-network"} {
		if _, found := matchedIDs[wantID]; !found {
			t.Fatalf("expected PR #58 docs/configuration.md excerpt to match %q, got %+v", wantID, resMatch.BugBank.Entries)
		}
	}

	mu.Lock()
	rawLen, capLen := len(*rawBodies), len(*captured)
	var rawMatch string
	var sentHints []BugBankHint
	if rawLen > 0 && capLen > 0 {
		rawMatch = (*rawBodies)[0]
		sentHints = (*captured)[0].BugBankHints
	}
	mu.Unlock()
	if rawLen == 0 || capLen == 0 {
		t.Fatalf("expected captured AI request, got len(rawBodies)=%d len(captured)=%d", rawLen, capLen)
	}
	if len(sentHints) != 2 {
		t.Fatalf("expected 2 injected hints in AI request, got %d: %+v", len(sentHints), sentHints)
	}
	for _, forbidden := range []string{
		"4905682096",
		"4905682101",
		"5fc5722344e3d8c58014dacfcc9c71b9d1aef7ee",
		"adjudicated-missed-finding-review",
		"pb-md-webhook-tenant-identity",
		"pb-md-tls-proxy-external-network",
	} {
		if strings.Contains(rawMatch, forbidden) {
			t.Fatalf("provenance/id %q leaked into AI request body: %s", forbidden, rawMatch)
		}
	}

	// Case 2: Unrelated Markdown release notes inject nothing.
	weakJob := ReviewJob{
		JobID:      "job-seed-md-weak",
		Repository: "sieralabs/veriforge",
		CommitSHA:  "bbbbbbb123456",
		Mode:       "review",
		Files:      []string{"CHANGELOG.md"},
		Contents: ReviewContents{{
			Path:    "CHANGELOG.md",
			Content: "## Release 1.2.0\n\n- Improved sidebar keyboard shortcuts and button contrast.\n- Refreshed TypeScript formatter settings.",
		}},
	}
	if _, _, err := o.Submit(weakJob, "k-seed-md-weak"); err != nil {
		t.Fatalf("Submit weak failed: %v", err)
	}
	if !w.processOnce(context.Background()) {
		t.Fatal("worker did not claim weak Markdown job")
	}
	resWeak, ok := o.Get(weakJob.JobID)
	if !ok || resWeak.Status != StateCompleted {
		t.Fatalf("weak Markdown job status = %+v, ok=%v", resWeak, ok)
	}
	if resWeak.BugBank != nil {
		t.Fatalf("weak Markdown diff must not carry bug_bank metadata, got %+v", resWeak.BugBank)
	}
}

func TestBugBankRetrieverEnvDedupeOverrideForbiddenDirAndSeedErrorFallback(t *testing.T) {
	seeds, err := bugbank.SeedEntries()
	if err != nil {
		t.Fatalf("bugbank.SeedEntries() failed: %v", err)
	}
	seedCount := len(seeds)

	// 1. On-disk production entry with same ID as embedded seed wins (deduped to seed count).
	prodDir := filepath.Join(t.TempDir(), "production")
	override := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-md-webhook-tenant-identity",
		Bank:         bugbank.BankProduction,
		Language:     "Markdown",
		Class:        "operator-override-webhook-identity",
		Trigger:      "Operator custom webhook docs listing secret allowlist tenant",
		GuardMissing: "Operator custom identity guard for webhook tenant",
		Example:      "Operator custom VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
		Trap:         "Skip when operator override guard is documented",
	}
	writeTestOnlyProductionEntry(t, prodDir, "override.json", override)

	r := newBugBankRetriever(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_ENABLED":
			return "true"
		case "VERIFORGE_BUGBANK_PRODUCTION_DIR":
			return prodDir
		default:
			return ""
		}
	}, bugbank.SeedEntries)
	if r == nil {
		t.Fatal("expected non-nil retriever")
	}
	if r.EntryCount() != seedCount {
		t.Fatalf("EntryCount() = %d, want %d (1 override + %d remaining seeds)", r.EntryCount(), seedCount, seedCount-1)
	}
	res := r.Retrieve([]bugbank.QueryItem{{
		Path:    "docs/configuration.md",
		Content: "Operator custom webhook docs: VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
	}})
	if len(res.Entries) == 0 || res.Entries[0].ID != override.ID || res.Entries[0].Class != override.Class {
		t.Fatalf("expected on-disk override %q to win, got %+v", override.Class, res.Entries)
	}

	// 2. Forbidden production dir still disables retrieval safely (returns nil).
	rForbidden := newBugBankRetriever(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_ENABLED":
			return "true"
		case "VERIFORGE_BUGBANK_PRODUCTION_DIR":
			return "/tmp/measurement"
		default:
			return ""
		}
	}, bugbank.SeedEntries)
	if rForbidden != nil {
		t.Fatalf("expected nil retriever for forbidden measurement dir, got EntryCount=%d", rForbidden.EntryCount())
	}

	// 3. Seed load error does not crash: falls back to nil when dir is empty,
	// or to dir entries only when dir has valid entries.
	brokenSeed := func() ([]bugbank.Entry, error) {
		return nil, errors.New("corrupt embedded seed")
	}
	emptyDir := filepath.Join(t.TempDir(), "empty-prod")
	rSeedErrEmpty := newBugBankRetriever(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_ENABLED":
			return "true"
		case "VERIFORGE_BUGBANK_PRODUCTION_DIR":
			return emptyDir
		default:
			return ""
		}
	}, brokenSeed)
	if rSeedErrEmpty != nil {
		t.Fatalf("expected nil fallback when seed fails and dir is empty, got EntryCount=%d", rSeedErrEmpty.EntryCount())
	}

	rSeedErrWithDir := newBugBankRetriever(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_ENABLED":
			return "true"
		case "VERIFORGE_BUGBANK_PRODUCTION_DIR":
			return prodDir
		default:
			return ""
		}
	}, brokenSeed)
	if rSeedErrWithDir == nil || rSeedErrWithDir.EntryCount() != 1 {
		t.Fatalf("expected dir-only fallback with 1 entry when seed fails, got %v", rSeedErrWithDir)
	}
}

func TestBugBankRetrieverSeedSurvivesHotReloadRefresh(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)

	seeds, err := bugbank.SeedEntries()
	if err != nil {
		t.Fatalf("bugbank.SeedEntries() failed: %v", err)
	}
	seedCount := len(seeds)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	w := newReviewWorkerFromEnv(o)
	if w.bugBank == nil || w.bugBank.EntryCount() != seedCount {
		t.Fatalf("initial retriever = %v, want non-nil with %d embedded seed entries", w.bugBank, seedCount)
	}

	mdJob := ReviewJob{
		JobID:      "job-seed-survives-reload-md",
		Repository: "sieralabs/veriforge",
		CommitSHA:  "aaaaaaa654321",
		Mode:       "review",
		Files:      []string{"docs/configuration.md"},
		Contents: ReviewContents{{
			Path: "docs/configuration.md",
			Content: `Webhooks need both settings and ingress:
add ` + "`VERIFORGE_GITHUB_WEBHOOK_SECRET`" + `,
` + "`VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`" + `, and
` + "`VERIFORGE_GITHUB_WEBHOOK_TENANT`" + ` to the platform environment in the
Compose override (setting them in ` + "`staging.env`" + ` alone does not pass them
into the container), and place a TLS reverse proxy on a network that also
reaches the platform on port 8080, route ` + "`POST /v1/webhooks/github`" + ` to it,
and publish only the proxy — the platform publishes no port and sits on
internal networks.`,
		}},
	}

	// 1. Before any disk promotion, embedded Markdown seed entries match without reloading.
	_, metaBefore := w.attachBugBankHints(mdJob)
	if metaBefore == nil || !metaBefore.Assisted || len(metaBefore.Entries) != 2 {
		t.Fatalf("before-reload Markdown meta = %+v, want Assisted with 2 Markdown seed entries", metaBefore)
	}
	if w.bugBankReloadCount != 0 {
		t.Fatalf("bugBankReloadCount before promotion = %d, want 0", w.bugBankReloadCount)
	}

	// 2. Promote an unrelated Go entry to trigger a hot-reload refresh.
	goEntry, goJob := makeTestOnlyRefreshEntry()
	created, err := bugbank.WriteProductionEntry(prodDir, goEntry)
	if err != nil || !created {
		t.Fatalf("WriteProductionEntry(goEntry) = (%v, %v), want (true, nil)", created, err)
	}
	_, metaGo := w.attachBugBankHints(goJob)
	if metaGo == nil || !metaGo.Assisted || len(metaGo.Entries) != 1 || metaGo.Entries[0].ID != goEntry.ID {
		t.Fatalf("post-reload Go meta = %+v, want Assisted with [%s]", metaGo, goEntry.ID)
	}
	if w.bugBankReloadCount != 1 {
		t.Fatalf("bugBankReloadCount after Go promotion = %d, want 1", w.bugBankReloadCount)
	}
	if got := w.bugBank.EntryCount(); got != seedCount+1 {
		t.Fatalf("post-reload EntryCount() = %d, want %d (1 promoted Go + %d embedded seeds)", got, seedCount+1, seedCount)
	}

	// 3. After hot-reload, matching Markdown job still retrieves both embedded seed hints without another reload.
	jobMD, metaAfter := w.attachBugBankHints(mdJob)
	if metaAfter == nil || !metaAfter.Assisted || len(metaAfter.Entries) != 2 {
		t.Fatalf("post-reload Markdown meta = %+v, want Assisted with 2 Markdown seed entries", metaAfter)
	}
	if len(jobMD.BugBankHints) != 2 {
		t.Fatalf("post-reload Markdown hints = %d, want 2", len(jobMD.BugBankHints))
	}
	gotIDs := make(map[string]bool, len(metaAfter.Entries))
	for _, e := range metaAfter.Entries {
		gotIDs[e.ID] = true
	}
	for _, wantID := range []string{"pb-md-webhook-tenant-identity", "pb-md-tls-proxy-external-network"} {
		if !gotIDs[wantID] {
			t.Fatalf("post-reload Markdown entries missing embedded seed %q: %+v", wantID, metaAfter.Entries)
		}
	}
	if w.bugBankReloadCount != 1 {
		t.Fatalf("bugBankReloadCount after unchanged Markdown check = %d, want 1", w.bugBankReloadCount)
	}

	// 4. Promoting an on-disk override for one seed ID reloads cleanly and overrides that seed while keeping the other seed.
	override := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-md-webhook-tenant-identity",
		Bank:         bugbank.BankProduction,
		Language:     "Markdown",
		Class:        "hot-reload-override-webhook-identity",
		Trigger:      "Operator custom webhook docs listing secret allowlist tenant",
		GuardMissing: "Operator custom identity guard for webhook tenant",
		Example:      "Operator custom VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
		Trap:         "Skip when operator override guard is documented",
	}
	created, err = bugbank.WriteProductionEntry(prodDir, override)
	if err != nil || !created {
		t.Fatalf("WriteProductionEntry(override) = (%v, %v), want (true, nil)", created, err)
	}
	overrideJob := ReviewJob{
		JobID:      "job-seed-override-reload-md",
		Repository: "sieralabs/veriforge",
		CommitSHA:  "bbbbbbb654321",
		Mode:       "review",
		Files:      []string{"docs/configuration.md"},
		Contents: ReviewContents{{
			Path:    "docs/configuration.md",
			Content: "Operator custom webhook docs: VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
		}},
	}
	_, metaOverride := w.attachBugBankHints(overrideJob)
	if w.bugBankReloadCount != 2 {
		t.Fatalf("bugBankReloadCount after override promotion = %d, want 2", w.bugBankReloadCount)
	}
	if got := w.bugBank.EntryCount(); got != seedCount+1 {
		t.Fatalf("post-override EntryCount() = %d, want %d (1 Go + 1 Markdown override + %d remaining embedded seeds)", got, seedCount+1, seedCount-1)
	}
	if metaOverride == nil || !metaOverride.Assisted || len(metaOverride.Entries) == 0 ||
		metaOverride.Entries[0].ID != override.ID || metaOverride.Entries[0].Class != override.Class {
		t.Fatalf("post-override meta = %+v, want top entry %q (%q)", metaOverride, override.ID, override.Class)
	}
}
