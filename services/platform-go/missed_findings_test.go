package main

import (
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

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

func missedComparisonForRecorder(t *testing.T, recorder *openReviewRecorder, jobID string) missedComparison {
	t.Helper()
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := &missedService{recorder: recorder, store: store, clock: func() time.Time { return time.Now().UTC() }}
	comparison, _, exists, err := svc.comparisonForJob(jobID)
	if err != nil || !exists {
		t.Fatalf("comparison for %s: exists=%v err=%v", jobID, exists, err)
	}
	return comparison
}

func missedTestComparison(findings []ReviewFinding, comments []openComparatorComment) missedComparison {
	pr := 58
	record := openReviewRecording{
		Version:            openRecordingVersion,
		JobID:              "open-0123456789abcdef01234567",
		Repository:         "org/repo",
		PullRequest:        &pr,
		CommitSHA:          strings.Repeat("a", 40),
		ComparatorComments: comments,
	}
	return buildMissedComparison(record, findings, nil, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}

func missedClassifications(comparison missedComparison) map[string]int {
	counts := make(map[string]int)
	for _, item := range comparison.Items {
		counts[item.Classification]++
	}
	return counts
}

func TestMissedMatchingSameFileLineAndSimilarText(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 1, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "The error return value is unchecked and ignored here"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 1 || counts[missedVeriforgeOnly] != 0 || counts[missedCodeRabbitOnly] != 0 {
		t.Fatalf("counts = %v, want one matched item: %#v", counts, comparison.Items)
	}
}

func TestMissedMatchingLineDriftWithinTolerance(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 2, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 13, Body: "The error return value is unchecked and silently ignored"}},
	)
	if missedClassifications(comparison)[missedMatched] != 1 {
		t.Fatalf("drift of 3 lines did not match: %#v", comparison.Items)
	}
}

func TestMissedMatchingLineDriftBeyondTolerance(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 3, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 40, Body: "The error return value is unchecked and ignored here"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 0 || counts[missedVeriforgeOnly] != 1 || counts[missedCodeRabbitOnly] != 1 {
		t.Fatalf("counts = %v, want both sides unmatched beyond tolerance", counts)
	}
}

func TestMissedMatchingGenericWordDoesNotMatch(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "main.go", Line: 10, Title: "Missing timeout on database request", Validated: true}},
		[]openComparatorComment{{ID: 81, Author: codeRabbitAuthor, Path: "main.go", Line: 10, Body: "Missing authorization on account update"}},
	)
	if missedClassifications(comparison)[missedMatched] != 0 {
		t.Fatalf("shared generic word matched unrelated findings: %#v", comparison.Items)
	}
}

func TestMissedMatchingSameFileDifferentIssue(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "SQL injection through string concatenation", Validated: true}},
		[]openComparatorComment{{ID: 4, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "Possible null pointer dereference may crash here"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 0 || counts[missedVeriforgeOnly] != 1 || counts[missedCodeRabbitOnly] != 1 {
		t.Fatalf("counts = %v, want different issues unmatched at the same line", counts)
	}
}

func TestMissedMatchingUnmatchedBothSides(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "low", File: "docs/guide.md", Line: 5, Title: "stale installation instruction", Validated: true}},
		[]openComparatorComment{{ID: 5, Author: codeRabbitAuthor, Path: "services/api/handler.go", Line: 9, Body: "missing timeout on the outbound client call"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 0 || counts[missedVeriforgeOnly] != 1 || counts[missedCodeRabbitOnly] != 1 {
		t.Fatalf("counts = %v, want one veriforge_only and one coderabbit_only", counts)
	}
}

func TestMissedMatchingPathNormalization(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 6, Author: codeRabbitAuthor, Path: "./cmd//main.go", Line: 11, Body: "The error return value is unchecked and ignored"}},
	)
	if missedClassifications(comparison)[missedMatched] != 1 {
		t.Fatalf("bare finding path did not resolve to the normalized comment path: %#v", comparison.Items)
	}
	// Comment paths are repository-relative and authoritative: a bare
	// comment path names the root file and never suffix-matches a
	// qualified finding path.
	rootComment := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 61, Author: codeRabbitAuthor, Path: "main.go", Line: 11, Body: "The error return value is unchecked and ignored"}},
	)
	if missedClassifications(rootComment)[missedMatched] != 0 {
		t.Fatalf("root comment path suffix-matched a qualified finding: %#v", rootComment.Items)
	}
	labeled := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "main.go", Line: 10, Title: "[Concurrency] Missing mutex around cache update", Validated: true}},
		[]openComparatorComment{{ID: 63, Author: codeRabbitAuthor, Path: "main.go", Line: 13, Body: "Missing mutex around cache update leads to a race"}},
	)
	if missedClassifications(labeled)[missedMatched] != 1 {
		t.Fatalf("bracketed label discarded the defect text: %#v", labeled.Items)
	}
	hiddenComment := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "Database credentials exposed", Validated: true}},
		[]openComparatorComment{{ID: 64, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Body: "Unchecked pointer dereference may crash the worker. <!-- Database credentials exposed in configuration --> Visible followup text here."}},
	)
	if missedClassifications(hiddenComment)[missedMatched] != 0 {
		t.Fatalf("hidden HTML comment text manufactured a match: %#v", hiddenComment.Items)
	}
	badge := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "Security policy bypass", Validated: true}},
		[]openComparatorComment{{ID: 62, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Body: "**<picture><img src=\"x\"></picture> Minor** · **Security & Privacy** · **Quick win**\n\nPossible null pointer dereference may crash here"}},
	)
	if missedClassifications(badge)[missedMatched] != 0 || missedClassifications(badge)[missedCodeRabbitOnly] != 1 {
		t.Fatalf("generated badge text manufactured a match: %#v", badge.Items)
	}
}

func TestMissedMatchingMissingLineUsesSimilarity(t *testing.T) {
	finding := []ReviewFinding{{Severity: "high", File: "cmd/main.go", Title: "unchecked error return value ignored", Validated: true}}
	similar := missedTestComparison(finding, []openComparatorComment{{ID: 7, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 99, Body: "The error return value is unchecked and ignored"}})
	if missedClassifications(similar)[missedMatched] != 1 {
		t.Fatalf("missing finding line with similar text did not match: %#v", similar.Items)
	}
	dissimilar := missedTestComparison(finding, []openComparatorComment{{ID: 8, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 99, Body: "documentation wording could be clearer here"}})
	if missedClassifications(dissimilar)[missedMatched] != 0 {
		t.Fatalf("missing finding line with dissimilar text matched: %#v", dissimilar.Items)
	}
}

func TestMissedMatchingEmptyTextRequiresExactLine(t *testing.T) {
	finding := []ReviewFinding{{Severity: "info", File: "cmd/main.go", Line: 10, Title: "x", Validated: true}}
	exact := missedTestComparison(finding, []openComparatorComment{{ID: 9, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "y"}})
	if missedClassifications(exact)[missedMatched] != 1 {
		t.Fatalf("empty-text exact location did not match: %#v", exact.Items)
	}
	drifted := missedTestComparison(finding, []openComparatorComment{{ID: 10, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 12, Body: "y"}})
	if missedClassifications(drifted)[missedMatched] != 0 {
		t.Fatalf("empty-text drifted location matched: %#v", drifted.Items)
	}
}

func TestMissedMatchingIsOneToOne(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{
			{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true},
			{Severity: "medium", File: "cmd/main.go", Line: 11, Title: "unchecked error return value", Validated: true},
		},
		[]openComparatorComment{{ID: 11, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "The error return value is unchecked and ignored"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 1 || counts[missedVeriforgeOnly] != 1 || counts[missedCodeRabbitOnly] != 0 {
		t.Fatalf("counts = %v, want one matched pair and one veriforge_only", counts)
	}
}

func TestMissedSummarySkipsMarkupLines(t *testing.T) {
	body := "<!-- coderabbit-ai-generated:v1 -->\n<picture><img src=\"x\"></picture>\n**unchecked error return value ignored**\nmore detail"
	if got := missedSummary(body); got != "unchecked error return value ignored" {
		t.Fatalf("summary = %q", got)
	}
	badge := "<!-- coderabbit-ai-generated:v1 -->\n\n**<picture><img src=\"x\"></picture> Minor** · **Security & Privacy** · **Quick win**\n\n**Sensitive Data Exposure**\n\n[View Security blast radius](https://example.com/runs/1)\n\n**Restore the token warning before the commands.**\n\nOn a shared host, another local user can read the file."
	if got := missedSummary(badge); got != "Restore the token warning before the commands." {
		t.Fatalf("badge summary = %q", got)
	}
	if got := missedSummary(""); got != "" {
		t.Fatalf("empty summary = %q", got)
	}
	multiLineComment := "<!--\nAutomated review generated this message for reviewers\n-->\n**Real defect title here now**\ndetail"
	if got := missedSummary(multiLineComment); got != "Real defect title here now" {
		t.Fatalf("multi-line comment summary = %q", got)
	}
	bracketed := "[Concurrency] Missing mutex around cache update"
	if got := missedSummary(bracketed); got != bracketed {
		t.Fatalf("bracketed label summary = %q", got)
	}
	linkOnly := "[View Security blast radius](https://example.com/runs/1)\n**Restore the token warning before the commands.**"
	if got := missedSummary(linkOnly); got != "Restore the token warning before the commands." {
		t.Fatalf("link-only line summary = %q", got)
	}
}

func TestMissedTokensKeepProseAfterLink(t *testing.T) {
	tokens := missedTokens("[Reference](https://example.com/docs) Unchecked pointer dereference may crash the worker.")
	for _, want := range []string{"unchecked", "pointer", "dereference", "crash", "worker"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after link", tokens, want)
		}
	}
	if got := missedTokens("[Security blast radius](https://example.com/runs/1)"); len(got) != 0 {
		t.Fatalf("pure metadata link tokens = %v, want none", got)
	}
}

func TestMissedTextIgnoresCommentOpenerInCodeSpan(t *testing.T) {
	body := "`<!--` is not HTML here because this pointer dereference crashes the worker"
	tokens := missedTokens(body)
	for _, want := range []string{"pointer", "dereference", "crashes", "worker"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q after code-span comment mention", tokens, want)
		}
	}
	if got := missedSummary(body); !strings.Contains(got, "pointer dereference crashes") {
		t.Fatalf("summary = %q, want issue text after code-span mention", got)
	}
	real := missedTokens("<!-- generated header --> unchecked error return value ignored")
	if !real["unchecked"] || !real["ignored"] {
		t.Fatalf("real HTML comment tokens = %v, want defect words kept", real)
	}
	hidden := missedTokens("<!-- generated `badge` header: Database credentials exposed in logs --> unchecked error ignored")
	for _, leaked := range []string{"database", "credentials", "exposed"} {
		if hidden[leaked] {
			t.Fatalf("tokens %v leaked %q from inside a comment containing backticks", hidden, leaked)
		}
	}
	if !hidden["unchecked"] || !hidden["ignored"] {
		t.Fatalf("tokens %v missing visible defect words after comment", hidden)
	}
}

func TestMissedStoreRetriesFailedDirSyncBeforeAck(t *testing.T) {
	originalSync := syncMissedDir
	t.Cleanup(func() { syncMissedDir = originalSync })
	syncMissedDir = func(parent string) error { return errors.New("injected sync failure") }
	store, err := newMissedStore(filepath.Join(t.TempDir(), "nested", "store"))
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, "open-0123456789abcdef01234567")
	item := missedAdjudication{ItemID: "coderabbit-1", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()}
	if err := store.update(key, func(loaded map[string]missedAdjudication) { loaded[item.ItemID] = item }); err == nil {
		t.Fatal("update acknowledged before directory sync succeeded")
	}
	syncMissedDir = originalSync
	if err := store.update(key, func(loaded map[string]missedAdjudication) { loaded[item.ItemID] = item }); err != nil {
		t.Fatalf("retry after failed dir sync: %v", err)
	}
	loaded, err := store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded[item.ItemID]; got.Status != missedStatusConfirmed {
		t.Fatalf("loaded status = %q after retry", got.Status)
	}
}

func TestMissedBuildExcludesLeftSideAndPathlessComments(t *testing.T) {
	comparison := missedTestComparison(nil, []openComparatorComment{
		{ID: 12, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 3, Side: "LEFT", Body: "old side note"},
		{ID: 13, Author: codeRabbitAuthor, Body: "no location note"},
		{ID: 14, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 3, Side: "RIGHT", Body: "real missed defect"},
	})
	if comparison.Counts.CodeRabbitOnly != 1 || len(comparison.Items) != 1 {
		t.Fatalf("comparison = %#v, want only the located RIGHT comment", comparison)
	}
	item := comparison.Items[0]
	if item.Status != missedStatusCandidate || item.Severity != missedSeverityUnknown {
		t.Fatalf("candidate = %#v, want candidate status with unknown severity", item)
	}
}

func TestMissedFindingsAPIAdjudicationAndExport(t *testing.T) {
	recordingDir := recordingsTempDir(t)
	missedDir := t.TempDir()
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", missedDir)
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", filepath.Join(datasetDir, bugbank.DefaultProductionSubdir))

	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("b", 40)
	prNumber := 58
	contentLines := make([]string, 0, 50)
	for i := 1; i <= 50; i++ {
		contentLines = append(contentLines, fmt.Sprintf("line %d content", i))
	}
	record := openReviewRecording{
		Version:       openRecordingVersion,
		JobID:         jobID,
		Status:        StateCompleted,
		Repository:    "org/repo",
		PullRequest:   &prNumber,
		CommitSHA:     headSHA,
		Mode:          "review",
		ModelStatus:   "reviewed",
		FilesReviewed: 1,
		Contents:      []ReviewContentItem{{Path: "main.go", Content: strings.Join(contentLines, "\n") + "\n"}},
		Findings: []ReviewFinding{
			{Severity: "high", File: "main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true},
			{Severity: "medium", File: "other.go", Line: 5, Title: "SQL injection through string concatenation", Validated: true},
		},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		ComparatorComments: []openComparatorComment{
			{ID: 101, Author: codeRabbitAuthor, Path: "main.go", Line: 12, Side: "RIGHT", Body: "The error return value is unchecked and ignored here", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
			{ID: 102, Author: codeRabbitAuthor, Path: "main.go", Line: 40, Side: "RIGHT", Body: "Race condition between the check and the later use allows stale state", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
			{ID: 103, Author: codeRabbitAuthor, Path: "main.go", Line: 44, Side: "RIGHT", Body: "Missing bounds validation on the parsed offset value", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
			{ID: 104, Author: codeRabbitAuthor, Path: "main.go", Line: 2, Side: "LEFT", Body: "pre-image only note", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
		},
		SubmittedAt: time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := writeOpenRecordingAtomic(recordingDir+"/"+jobID+".json", record); err != nil {
		t.Fatal(err)
	}

	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-token", Principal: Principal{ID: "owner-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleOwner}},
		{Token: "reviewer-token", Principal: Principal{ID: "reviewer-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleReviewer}},
	}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)

	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("X-Veriforge-Tenant", openReviewTenant)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := do(http.MethodGet, "/v1/missed-findings?job_id="+jobID, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated list = %d, want 403", rec.Code)
	}
	rec := do(http.MethodGet, "/v1/missed-findings?job_id="+jobID, "reviewer-token", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reviewer list = %d: %s", rec.Code, rec.Body.String())
	}
	var comparison missedComparison
	if err := json.Unmarshal(rec.Body.Bytes(), &comparison); err != nil {
		t.Fatal(err)
	}
	if comparison.Counts != (missedCounts{Matched: 1, VeriforgeOnly: 1, CodeRabbitOnly: 2}) {
		t.Fatalf("counts = %#v, want matched=1 veriforge_only=1 coderabbit_only=2", comparison.Counts)
	}
	if comparison.PullRequest == nil || *comparison.PullRequest != 58 {
		t.Fatalf("pull request = %v, want 58", comparison.PullRequest)
	}
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := store.Count(); err != nil || count != 0 {
		t.Fatalf("bug bank count before export = %d err=%v, want 0", count, err)
	}

	revision := comparison.RecordingRevision
	confirmBody := `{"job_id":"` + jobID + `","status":"confirmed","recording_revision":"` + revision + `"}`
	exportBody := `{"job_id":"` + jobID + `","recording_revision":"` + revision + `"}`
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", "", confirmBody); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated adjudicate = %d, want 403", rec.Code)
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", "reviewer-token", confirmBody); rec.Code != http.StatusForbidden {
		t.Fatalf("reviewer adjudicate = %d, want 403", rec.Code)
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/export", "owner-token", exportBody); rec.Code != http.StatusConflict {
		t.Fatalf("export of unconfirmed candidate = %d, want 409", rec.Code)
	}
	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", "owner-token", confirmBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner adjudicate = %d: %s", rec.Code, rec.Body.String())
	}
	var adjudicated missedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &adjudicated); err != nil {
		t.Fatal(err)
	}
	if adjudicated.Status != missedStatusConfirmed || adjudicated.File != "main.go" || adjudicated.Line != 40 {
		t.Fatalf("adjudicated item = %#v", adjudicated)
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/matched-coderabbit-101/adjudicate", "owner-token", confirmBody); rec.Code != http.StatusConflict {
		t.Fatalf("adjudicate matched item = %d, want 409", rec.Code)
	}

	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", "owner-token", exportBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("owner export = %d: %s", rec.Code, rec.Body.String())
	}
	var exported struct {
		EntryID string `json:"entry_id"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exported); err != nil {
		t.Fatal(err)
	}
	if exported.EntryID == "" || exported.Status != "exported" {
		t.Fatalf("export result = %#v", exported)
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 1 || listed.Entries[0].ID != exported.EntryID {
		t.Fatalf("bug bank entries = %#v, want the exported entry", listed.Entries)
	}
	entry := listed.Entries[0]
	if entry.Status != eval.StatusConfirmed || entry.Origin != missedExportOrigin || entry.ConfirmedBy != "owner-1" || entry.ComparatorFinding.Line != 40 {
		t.Fatalf("exported entry = %#v", entry)
	}
	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", "owner-token", exportBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("second export = %d, want 200 already exported", rec.Code)
	}
	if listed, err := store.List(); err != nil || len(listed.Entries) != 1 {
		t.Fatalf("bug bank entries after second export = %d err=%v, want 1", len(listed.Entries), err)
	}

	rejectBody := `{"job_id":"` + jobID + `","status":"false_positive","recording_revision":"` + revision + `"}`
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/adjudicate", "owner-token", rejectBody); rec.Code != http.StatusOK {
		t.Fatalf("owner reject = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/export", "owner-token", exportBody); rec.Code != http.StatusConflict {
		t.Fatalf("export of false positive = %d, want 409", rec.Code)
	}

	rec = do(http.MethodGet, "/v1/missed-findings?repository=org/repo&pull_request=58", "reviewer-token", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("pull request lookup = %d: %s", rec.Code, rec.Body.String())
	}
	comparison = missedComparison{}
	if err := json.Unmarshal(rec.Body.Bytes(), &comparison); err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]missedItem)
	for _, item := range comparison.Items {
		byID[item.ID] = item
	}
	if byID["coderabbit-102"].Status != missedStatusConfirmed || byID["coderabbit-102"].ExportedEntryID != exported.EntryID {
		t.Fatalf("confirmed candidate after export = %#v", byID["coderabbit-102"])
	}
	if byID["coderabbit-103"].Status != missedStatusFalsePositive {
		t.Fatalf("rejected candidate = %#v", byID["coderabbit-103"])
	}
}

func TestMissedMatchingPrefersCurrentHeadComment(t *testing.T) {
	headSHA := strings.Repeat("a", 40)
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "cmd/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{
			{ID: 21, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "The error return value is unchecked and ignored", CommitSHA: strings.Repeat("c", 40)},
			{ID: 22, Author: codeRabbitAuthor, Path: "cmd/main.go", Line: 10, Body: "The error return value is unchecked and ignored", CommitSHA: headSHA},
		},
	)
	var matchedID int64
	var staleOnly bool
	for _, item := range comparison.Items {
		if item.Classification == missedMatched && item.CodeRabbitComment != nil {
			matchedID = item.CodeRabbitComment.ID
		}
		if item.Classification == missedCodeRabbitOnly && item.ID == "coderabbit-21" {
			staleOnly = true
		}
	}
	if matchedID != 22 || !staleOnly {
		t.Fatalf("matched comment = %d staleOnly=%v, want the current-head comment matched first: %#v", matchedID, staleOnly, comparison.Items)
	}
}

func TestMissedExportEntryGates(t *testing.T) {
	headSHA := strings.Repeat("d", 40)
	svc := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	baseRecord := func() openReviewRecording {
		pr := 58
		return openReviewRecording{
			Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
			Repository: "org/repo", PullRequest: &pr, CommitSHA: headSHA, ModelStatus: "reviewed",
			Contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}},
			Findings: []ReviewFinding{},
			ComparatorComments: []openComparatorComment{
				{ID: 31, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
			},
		}
	}
	exportErr := func(record openReviewRecording) error {
		comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
		item, ok := findMissedItem(comparison, "coderabbit-31")
		if !ok {
			t.Fatalf("candidate missing: %#v", comparison.Items)
		}
		_, err := svc.buildExportEntry(record, item, "owner-1")
		return err
	}
	if err := exportErr(baseRecord()); err != nil {
		t.Fatalf("valid export entry rejected: %v", err)
	}
	failed := baseRecord()
	failed.Status = StateFailed
	failed.ModelStatus = "skipped"
	if err := exportErr(failed); err == nil || !strings.Contains(err.Error(), "completed model review") {
		t.Fatalf("failed recording export err = %v", err)
	}
	stale := baseRecord()
	stale.ComparatorComments[0].CommitSHA = strings.Repeat("e", 40)
	if err := exportErr(stale); err == nil || !strings.Contains(err.Error(), "different head") {
		t.Fatalf("stale head export err = %v", err)
	}
	beyond := baseRecord()
	beyond.ComparatorComments[0].Line = 99
	if err := exportErr(beyond); err == nil || !strings.Contains(err.Error(), "outside the reviewed excerpt") {
		t.Fatalf("beyond excerpt export err = %v", err)
	}
	hunkOnly := baseRecord()
	hunkOnly.Contents = nil
	hunkOnly.ComparatorComments[0].DiffHunk = "@@ -1,2 +1,2 @@\n package main\n+func main() {}\n"
	hunkOnly.ComparatorComments[0].Line = 2
	if err := exportErr(hunkOnly); err == nil || !strings.Contains(err.Error(), "outside the reviewed excerpt") {
		t.Fatalf("hunk-only export err = %v, want rejection because the model never saw the line", err)
	}
	legacyBudget := baseRecord()
	legacyBudget.Warnings = []string{openRecordingBudgetWarning}
	if err := exportErr(legacyBudget); err == nil || !strings.Contains(err.Error(), "findings were truncated") {
		t.Fatalf("legacy budget-trimmed export err = %v, want rejection because findings integrity is unproven", err)
	}
	trimmedFindings := baseRecord()
	trimmedFindings.Warnings = []string{openRecordingFindingsTruncatedWarning}
	if err := exportErr(trimmedFindings); err == nil || !strings.Contains(err.Error(), "findings were truncated") {
		t.Fatalf("trimmed-findings export err = %v, want rejection because the recorded findings are incomplete", err)
	}
	covered := baseRecord()
	covered.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}}
	covered.ComparatorComments = append(covered.ComparatorComments, openComparatorComment{ID: 32, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA})
	coveredComparison := buildMissedComparison(covered, covered.Findings, nil, time.Now().UTC())
	duplicate, found := findMissedItem(coveredComparison, "coderabbit-32")
	if !found || duplicate.Classification != missedCodeRabbitOnly {
		t.Fatalf("duplicate candidate = %#v found=%v, want a coderabbit_only duplicate", duplicate, found)
	}
	if _, err := svc.buildExportEntry(covered, duplicate, "owner-1"); err == nil || !strings.Contains(err.Error(), "already covered by the recorded review") {
		t.Fatalf("covered duplicate export err = %v, want rejection because the review reported the defect", err)
	}
	ambiguous := baseRecord()
	ambiguous.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}}
	ambiguous.Contents = []ReviewContentItem{
		{Path: "src/main.go", Content: "package main\n\nfunc main() {}\n"},
		{Path: "vendor/main.go", Content: "package main\n\nfunc main() {}\n"},
	}
	ambiguous.ComparatorComments = []openComparatorComment{
		{ID: 41, Author: codeRabbitAuthor, Path: "src/main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
		{ID: 42, Author: codeRabbitAuthor, Path: "vendor/main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
	}
	ambiguousComparison := buildMissedComparison(ambiguous, ambiguous.Findings, nil, time.Now().UTC())
	vendorCandidate, found := findMissedItem(ambiguousComparison, "coderabbit-42")
	if !found || vendorCandidate.Classification != missedCodeRabbitOnly {
		t.Fatalf("ambiguous vendor candidate = %#v found=%v, want a coderabbit_only candidate", vendorCandidate, found)
	}
	if _, err := svc.buildExportEntry(ambiguous, vendorCandidate, "owner-1"); err == nil || !strings.Contains(err.Error(), "ambiguous path") {
		t.Fatalf("ambiguous basename export err = %v, want rejection because an ambiguous finding path may cover the candidate", err)
	}
	if vendorCandidate.ExportEligible || vendorCandidate.ExportReason != "A finding with an ambiguous path may cover this candidate" {
		t.Fatalf("ambiguous candidate advertised as exportable: %#v", vendorCandidate)
	}
	rootFinding := baseRecord()
	rootFinding.Findings = []ReviewFinding{{Severity: "high", File: "auth.go", Line: 3, Title: "unchecked error ignored", Validated: true}}
	rootFinding.Contents = []ReviewContentItem{
		{Path: "auth.go", Content: "package main\n\nfunc main() {}\n"},
		{Path: "vendor/auth.go", Content: "package main\n\nfunc main() {}\n"},
	}
	rootFinding.ComparatorComments = []openComparatorComment{
		{ID: 43, Author: codeRabbitAuthor, Path: "vendor/auth.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
	}
	if _, err := svc.buildExportEntry(rootFinding, mustMissedItem(t, rootFinding, "coderabbit-43"), "owner-1"); err != nil {
		t.Fatalf("root-file finding blocked vendor export: %v", err)
	}
	truncatedBody := baseRecord()
	truncatedFlag := true
	truncatedBody.ComparatorComments[0].BodyTruncated = &truncatedFlag
	if err := exportErr(truncatedBody); err == nil || !strings.Contains(err.Error(), "body was truncated") {
		t.Fatalf("truncated-body export err = %v, want rejection", err)
	}
	intactAtCapBody := baseRecord()
	intactAtCapBody.ComparatorFetch.Truncated = true
	intactFlag := false
	intactAtCapBody.ComparatorComments[0].BodyTruncated = &intactFlag
	intactAtCapBody.ComparatorComments[0].Body = strings.Repeat("x", maxComparatorCommentChars)
	if err := exportErr(intactAtCapBody); err != nil {
		t.Fatalf("proven-intact cap-length body export err = %v, want success", err)
	}
	legacyTruncatedBody := baseRecord()
	legacyTruncatedBody.ComparatorFetch.Truncated = true
	legacyTruncatedBody.ComparatorComments[0].Body = strings.Repeat("x", maxComparatorCommentChars)
	legacyByteTruncatedBody := baseRecord()
	legacyByteTruncatedBody.ComparatorFetch.Truncated = true
	legacyByteTruncatedBody.ComparatorComments[0].Body = strings.Repeat("\u20ac", 1666)
	if err := exportErr(legacyByteTruncatedBody); err == nil || !strings.Contains(err.Error(), "body was truncated") {
		t.Fatalf("legacy byte-truncated-body export err = %v, want rejection", err)
	}
	if err := exportErr(legacyTruncatedBody); err == nil || !strings.Contains(err.Error(), "body was truncated") {
		t.Fatalf("legacy truncated-body export err = %v, want rejection without per-comment proof", err)
	}
	noTokenAmbiguous := baseRecord()
	noTokenAmbiguous.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 9, Title: "***", Validated: true}}
	noTokenAmbiguous.Contents = []ReviewContentItem{
		{Path: "src/main.go", Content: "a\nb\u2028c\u2028d\u2028e\u2028f\u2028g\u2028h\ni\n"},
		{Path: "vendor/main.go", Content: "package main\n\nfunc main() {}\n"},
	}
	noTokenAmbiguous.ComparatorComments = []openComparatorComment{
		{ID: 45, Author: codeRabbitAuthor, Path: "src/main.go", Line: 3, Side: "RIGHT", Body: "***", CommitSHA: headSHA},
	}
	if _, err := svc.buildExportEntry(noTokenAmbiguous, mustMissedItem(t, noTokenAmbiguous, "coderabbit-45"), "owner-1"); err == nil || !strings.Contains(err.Error(), "ambiguous path") {
		t.Fatalf("no-token ambiguous export err = %v, want rejection because the finding may cover the candidate", err)
	}
	unconverted := baseRecord()
	unconverted.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 9, Title: "unchecked error ignored", Validated: true}}
	unconverted.Contents = []ReviewContentItem{
		{Path: "src/main.go", Content: "a\nb\u2028c\u2028d\u2028e\u2028f\u2028g\u2028h\ni\n"},
		{Path: "vendor/main.go", Content: "package main\n\nfunc main() {}\n"},
	}
	unconverted.ComparatorComments = []openComparatorComment{
		{ID: 44, Author: codeRabbitAuthor, Path: "src/main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
	}
	if _, err := svc.buildExportEntry(unconverted, mustMissedItem(t, unconverted, "coderabbit-44"), "owner-1"); err == nil || !strings.Contains(err.Error(), "ambiguous path") {
		t.Fatalf("unconverted ambiguous export err = %v, want rejection because the finding may cover the candidate", err)
	}
	// An unmappable finding whose path only possibly matches (never
	// definitely covers) must still signal ambiguity, exactly like
	// the normal possible-match path: possible coverage blocks the
	// export gate.
	unmappableAmbiguous := baseRecord()
	unmappableAmbiguous.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 0, Title: "unchecked error ignored", Validated: true, lineUnmappable: true}}
	unmappableAmbiguous.Contents = []ReviewContentItem{
		{Path: "src/main.go", Content: "package main\n\nfunc main() {}\n"},
		{Path: "vendor/main.go", Content: "package main\n\nfunc main() {}\n"},
	}
	unmappableAmbiguous.ComparatorComments = []openComparatorComment{
		{ID: 46, Author: codeRabbitAuthor, Path: "vendor/main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
	}
	if _, err := svc.buildExportEntry(unmappableAmbiguous, mustMissedItem(t, unmappableAmbiguous, "coderabbit-46"), "owner-1"); err == nil || !strings.Contains(err.Error(), "ambiguous path") {
		t.Fatalf("unmappable possible-match export err = %v, want rejection because the finding may cover the candidate", err)
	}
	// A tokenless finding with an unmappable line on a resolved file
	// is likewise only a possible cover of a located comment: it
	// must signal ambiguity instead of being dropped by the
	// tokenless line-delta check.
	tokenlessUnmappable := baseRecord()
	tokenlessUnmappable.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 0, Title: "***", Validated: true, lineUnmappable: true}}
	tokenlessUnmappable.ComparatorComments = []openComparatorComment{
		{ID: 47, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "***", CommitSHA: headSHA},
	}
	if _, err := svc.buildExportEntry(tokenlessUnmappable, mustMissedItem(t, tokenlessUnmappable, "coderabbit-47"), "owner-1"); err == nil || !strings.Contains(err.Error(), "ambiguous path") {
		t.Fatalf("tokenless unmappable export err = %v, want rejection because the finding may cover the candidate", err)
	}
}

func TestMissedAdjudicationSurvivesNewRecordingJob(t *testing.T) {
	recordingDir := t.TempDir()
	recorder, err := newOpenReviewRecorder(recordingDir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := &missedService{recorder: recorder, store: store, clock: func() time.Time { return time.Now().UTC() }}
	headSHA := strings.Repeat("f", 40)
	pr := 58
	for _, jobID := range []string{"open-0123456789abcdef01234567", "open-89abcdef0123456789abcdef"} {
		record := openReviewRecording{
			Version: openRecordingVersion, JobID: jobID, Repository: "org/repo", PullRequest: &pr,
			CommitSHA: headSHA, Findings: []ReviewFinding{},
			ComparatorComments: []openComparatorComment{
				{ID: 55, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
			},
		}
		if err := writeOpenRecordingAtomic(recordingDir+"/"+jobID+".json", record); err != nil {
			t.Fatal(err)
		}
	}
	record, exists, err := recorder.snapshot("open-0123456789abcdef01234567")
	if err != nil || !exists {
		t.Fatalf("snapshot: exists=%v err=%v", exists, err)
	}
	key := missedStoreKey(record.Repository, record.PullRequest, record.JobID)
	if err := store.update(key, func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-55", missedRecordingRevision(record))] = missedAdjudication{ItemID: "coderabbit-55", Status: missedStatusFalsePositive, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(), Revision: missedRecordingRevision(record)}
	}); err != nil {
		t.Fatal(err)
	}
	comparison, _, exists, err := svc.comparisonForJob("open-89abcdef0123456789abcdef")
	if err != nil || !exists {
		t.Fatalf("comparison: exists=%v err=%v", exists, err)
	}
	item, ok := findMissedItem(comparison, "coderabbit-55")
	if !ok || item.Status != missedStatusFalsePositive {
		t.Fatalf("decision did not survive the new job: %#v ok=%v", item, ok)
	}
}

func TestMissedExportConfirmsLegacyCandidateEntry(t *testing.T) {
	recordingDir := recordingsTempDir(t)
	missedDir := t.TempDir()
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", missedDir)
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", filepath.Join(datasetDir, bugbank.DefaultProductionSubdir))

	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	prNumber := 58
	contentLines := make([]string, 0, 50)
	for i := 1; i <= 50; i++ {
		contentLines = append(contentLines, fmt.Sprintf("line %d content", i))
	}
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, AdmissionID: 7, Status: StateCompleted, Repository: "org/repo",
		PullRequest: &prNumber, CommitSHA: headSHA, Mode: "review", ModelStatus: "reviewed", FilesReviewed: 1,
		Contents:        []ReviewContentItem{{Path: "main.go", Content: strings.Join(contentLines, "\n") + "\n"}},
		Findings:        []ReviewFinding{},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		ComparatorComments: []openComparatorComment{
			{ID: 201, Author: codeRabbitAuthor, Path: "main.go", Line: 40, Side: "RIGHT", Body: "Race condition between the check and the later use", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
		},
		SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := writeOpenRecordingAtomic(recordingDir+"/"+jobID+".json", record); err != nil {
		t.Fatal(err)
	}
	// Seed the legacy candidate entry the former promotion would have written.
	builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	item, ok := findMissedItem(comparison, "coderabbit-201")
	if !ok {
		t.Fatal("candidate missing")
	}
	legacy, err := builder.buildExportEntry(record, item, "seed")
	if err != nil {
		t.Fatal(err)
	}
	legacy.Status = eval.StatusCandidate
	legacy.ConfirmedAt = nil
	legacy.ConfirmedBy = ""
	legacy.Origin = "open-review"
	legacyEvent := githubCommentEvent{Repository: record.Repository, HeadSHA: headSHA, Path: "main.go", Line: 40, CommentID: 201, Author: codeRabbitAuthor}
	legacy.ID = legacyOpenReviewEntryIDForAdmission(legacyEvent, headReport{jobID: jobID, admissionID: 7}, headSHA, 7)
	datasetStore, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := datasetStore.Put(legacy); err != nil {
		t.Fatal(err)
	}

	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-token", Principal: Principal{ID: "owner-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleOwner}},
	}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer owner-token")
		req.Header.Set("X-Veriforge-Tenant", openReviewTenant)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	legacyRevision := missedRecordingRevision(record)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-201/adjudicate", `{"job_id":"`+jobID+`","status":"confirmed","recording_revision":"`+legacyRevision+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("adjudicate = %d: %s", rec.Code, rec.Body.String())
	}
	rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-201/export", `{"job_id":"`+jobID+`","recording_revision":"`+legacyRevision+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("export of legacy candidate = %d: %s", rec.Code, rec.Body.String())
	}
	var exportResult struct {
		EntryID string `json:"entry_id"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exportResult); err != nil {
		t.Fatal(err)
	}
	if exportResult.EntryID != legacy.ID || exportResult.Status != "already_exported" {
		t.Fatalf("export result = %#v, want the legacy entry %s", exportResult, legacy.ID)
	}
	stored, err := datasetStore.Get(legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != eval.StatusConfirmed || stored.ConfirmedBy != "owner-1" || stored.ConfirmedAt == nil {
		t.Fatalf("legacy entry after export = %#v", stored)
	}
}

func TestMissedMatchingDistinctRepoPathsDoNotMatchBySuffix(t *testing.T) {
	comparison := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "src/auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 21, Author: codeRabbitAuthor, Path: "vendor/src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"}},
	)
	counts := missedClassifications(comparison)
	if counts[missedMatched] != 0 || counts[missedVeriforgeOnly] != 1 || counts[missedCodeRabbitOnly] != 1 {
		t.Fatalf("distinct repo paths matched by suffix: counts = %v", counts)
	}
	ambiguous := missedTestComparison(
		[]ReviewFinding{
			{Severity: "high", File: "src/auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true},
			{Severity: "high", File: "vendor/src/auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true},
		},
		[]openComparatorComment{{ID: 22, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"}},
	)
	if missedClassifications(ambiguous)[missedMatched] != 0 {
		t.Fatalf("ambiguous basename matched: %#v", ambiguous.Items)
	}
	unique := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 23, Author: codeRabbitAuthor, Path: "vendor/src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"}},
	)
	if missedClassifications(unique)[missedMatched] != 1 {
		t.Fatalf("unique bare finding basename did not match: %#v", unique.Items)
	}
	bareAmbiguous := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{
			{ID: 24, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
			{ID: 25, Author: codeRabbitAuthor, Path: "src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		},
	)
	if missedClassifications(bareAmbiguous)[missedMatched] != 0 {
		t.Fatalf("ambiguous bare-name equality matched: %#v", bareAmbiguous.Items)
	}
	bareUnique := missedTestComparison(
		[]ReviewFinding{{Severity: "high", File: "auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 26, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"}},
	)
	if missedClassifications(bareUnique)[missedMatched] != 1 {
		t.Fatalf("unambiguous bare-name equality did not match: %#v", bareUnique.Items)
	}
}

func TestMissedComparisonMarksIncompleteInputs(t *testing.T) {
	pr := 58
	base := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567",
		Status: StateCompleted, Repository: "org/repo", PullRequest: &pr,
		CommitSHA: strings.Repeat("a", 40), ModelStatus: "reviewed",
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	complete := buildMissedComparison(base, nil, nil, now)
	if !complete.Complete || complete.ModelStatus != "reviewed" || complete.ComparatorStatus != comparatorFetchSuccess {
		t.Fatalf("complete comparison = %#v", complete)
	}
	skipped := base
	skipped.ModelStatus = "skipped"
	if got := buildMissedComparison(skipped, nil, nil, now); got.Complete {
		t.Fatalf("skipped model review marked complete: %#v", got)
	}
	failedFetch := base
	failedFetch.ComparatorFetch = openComparatorFetch{Status: comparatorFetchFailed}
	if got := buildMissedComparison(failedFetch, nil, nil, now); got.Complete || got.ComparatorStatus != comparatorFetchFailed {
		t.Fatalf("failed comparator fetch marked complete: %#v", got)
	}
	truncated := base
	truncated.ComparatorFetch = openComparatorFetch{Status: comparatorFetchSuccess, Truncated: true}
	if got := buildMissedComparison(truncated, nil, nil, now); got.Complete {
		t.Fatalf("truncated comparator fetch marked complete: %#v", got)
	}
	findingsTrimmed := base
	findingsTrimmed.Warnings = []string{openRecordingFindingsTruncatedWarning}
	if got := buildMissedComparison(findingsTrimmed, nil, nil, now); got.Complete {
		t.Fatalf("findings-truncated recording marked complete: %#v", got)
	}
	inputTrimmed := base
	inputTrimmed.Truncated = true
	if got := buildMissedComparison(inputTrimmed, nil, nil, now); !got.Complete {
		t.Fatalf("input-only truncated recording marked incomplete: %#v", got)
	}
	legacyBudget := base
	legacyBudget.Warnings = []string{openRecordingBudgetWarning}
	if got := buildMissedComparison(legacyBudget, nil, nil, now); got.Complete {
		t.Fatalf("legacy budget-trimmed recording without findings markers marked complete: %#v", got)
	}
	intactBudget := base
	intactBudget.Warnings = []string{openRecordingBudgetWarning, openRecordingFindingsIntactWarning}
	if got := buildMissedComparison(intactBudget, nil, nil, now); !got.Complete {
		t.Fatalf("budget-trimmed recording with intact findings marked incomplete: %#v", got)
	}
	contentsDropped := base
	contentsDropped.Warnings = []string{openRecordingBudgetWarning, openRecordingFindingsIntactWarning}
	contentsDropped.FilesReviewed = 3
	if got := buildMissedComparison(contentsDropped, nil, nil, now); got.Complete {
		t.Fatalf("contents-dropped recording marked complete although matching inputs changed: %#v", got)
	}
}

func TestMissedActionRejectsTrailingJSON(t *testing.T) {
	jobID := "open-0123456789abcdef01234567"
	decode := func(body string) (missedActionRequest, bool, int) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/missed-findings/coderabbit-1/adjudicate", strings.NewReader(body))
		decoded, ok := decodeMissedAction(rec, req)
		return decoded, ok, rec.Code
	}
	if _, ok, code := decode(`{"job_id":"` + jobID + `","status":"confirmed","recording_revision":"rev-1"} {"extra":1}`); ok || code != http.StatusBadRequest {
		t.Fatalf("trailing JSON accepted: ok=%v code=%d", ok, code)
	}
	decoded, ok, _ := decode("{\"job_id\":\"" + jobID + "\",\"status\":\"confirmed\",\"recording_revision\":\"rev-1\"} \n")
	if !ok || decoded.JobID != jobID || decoded.Status != "confirmed" || decoded.RecordingRevision != "rev-1" {
		t.Fatalf("trailing whitespace rejected: ok=%v decoded=%#v", ok, decoded)
	}
	if _, ok, code := decode(`{"job_id":"` + jobID + `","status":"confirmed"}`); ok || code != http.StatusBadRequest {
		t.Fatalf("missing recording_revision accepted: ok=%v code=%d", ok, code)
	}
}

func TestMissedLoadAuthenticatesBeforeRecordingLookup(t *testing.T) {
	recordingDir := recordingsTempDir(t)
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", t.TempDir())
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", filepath.Join(datasetDir, bugbank.DefaultProductionSubdir))
	jobID := "open-0123456789abcdef01234567"
	prNumber := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted, Repository: "org/repo",
		PullRequest: &prNumber, CommitSHA: strings.Repeat("b", 40), Mode: "review", ModelStatus: "reviewed",
		Findings:        []ReviewFinding{},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		SubmittedAt:     time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := writeOpenRecordingAtomic(recordingDir+"/"+jobID+".json", record); err != nil {
		t.Fatal(err)
	}
	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-token", Principal: Principal{ID: "owner-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleOwner}},
		{Token: "other-token", Principal: Principal{ID: "owner-2", TenantID: openReviewTenant, Repository: "other/repo", Role: RoleOwner}},
	}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)
	do := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("X-Veriforge-Tenant", openReviewTenant)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	missing := "open-" + strings.Repeat("f", 24)
	if rec := do("/v1/missed-findings?job_id="+missing, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated missing job = %d, want 403 without a recording lookup", rec.Code)
	}
	if rec := do("/v1/missed-findings?job_id="+jobID, "other-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-repository job = %d, want 404 like a missing recording", rec.Code)
	}
	if rec := do("/v1/missed-findings?job_id="+missing, "owner-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing job = %d, want 404", rec.Code)
	}
}

func TestMissedPRSubmittedLookupFindsNewestBeyondModTimeWindow(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	total := 201
	var newestJobID string
	for i := 0; i < total; i++ {
		jobID := fmt.Sprintf("open-%024x", i+1)
		newestJobID = jobID
		submitted := base.Add(time.Duration(i) * time.Hour)
		record := openReviewRecording{
			Version: openRecordingVersion, JobID: jobID, Status: StateCompleted, Repository: "org/repo",
			PullRequest: &pr, CommitSHA: strings.Repeat("b", 40), Mode: "review", ModelStatus: "reviewed",
			Findings: []ReviewFinding{}, ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
			SubmittedAt: submitted, UpdatedAt: submitted,
		}
		path := filepath.Join(dir, jobID+".json")
		if err := writeOpenRecordingAtomic(path, record); err != nil {
			t.Fatal(err)
		}
		// The newest submission ranks last by modification time (never
		// before its own submission), so a newest-files window alone
		// would miss it.
		modTime := base.Add(time.Duration(1200-i) * time.Hour)
		if i == total-1 {
			modTime = submitted
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	svc := &missedService{recorder: recorder}
	jobID, ok, limited, err := svc.jobForPullRequest("org/repo", pr)
	if err != nil || !ok || limited || jobID != newestJobID {
		t.Fatalf("PR lookup = (%q, %v, %v, %v), want the newest submission %s", jobID, ok, limited, err, newestJobID)
	}
}

func TestMissedExportRecoversAcrossRecordingJobs(t *testing.T) {
	recordingDir := recordingsTempDir(t)
	missedDir := t.TempDir()
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", missedDir)
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", filepath.Join(datasetDir, bugbank.DefaultProductionSubdir))

	jobA := "open-" + strings.Repeat("1", 24)
	jobB := "open-" + strings.Repeat("2", 24)
	headSHA := strings.Repeat("c", 40)
	prNumber := 58
	contentLines := make([]string, 0, 50)
	for i := 1; i <= 50; i++ {
		contentLines = append(contentLines, fmt.Sprintf("line %d content", i))
	}
	recordFor := func(jobID string) openReviewRecording {
		return openReviewRecording{
			Version: openRecordingVersion, JobID: jobID, Status: StateCompleted, Repository: "org/repo",
			PullRequest: &prNumber, CommitSHA: headSHA, Mode: "review", ModelStatus: "reviewed", FilesReviewed: 1,
			Contents:        []ReviewContentItem{{Path: "main.go", Content: strings.Join(contentLines, "\n") + "\n"}},
			Findings:        []ReviewFinding{},
			ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
			ComparatorComments: []openComparatorComment{
				{ID: 102, Author: codeRabbitAuthor, Path: "main.go", Line: 40, Side: "RIGHT", Body: "Race condition between the check and the later use allows stale state", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
			},
			SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}
	}
	for _, jobID := range []string{jobA, jobB} {
		if err := writeOpenRecordingAtomic(recordingDir+"/"+jobID+".json", recordFor(jobID)); err != nil {
			t.Fatal(err)
		}
	}
	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-token", Principal: Principal{ID: "owner-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleOwner}},
	}, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer owner-token")
		req.Header.Set("X-Veriforge-Tenant", openReviewTenant)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	revisionA := missedRecordingRevision(recordFor(jobA))
	revisionB := missedRecordingRevision(recordFor(jobB))
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", `{"job_id":"`+jobA+`","status":"confirmed","recording_revision":"`+revisionA+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("adjudicate via job A = %d: %s", rec.Code, rec.Body.String())
	}
	rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", `{"job_id":"`+jobA+`","recording_revision":"`+revisionA+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("export via job A = %d: %s", rec.Code, rec.Body.String())
	}
	var exported struct {
		EntryID string `json:"entry_id"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exported); err != nil {
		t.Fatal(err)
	}
	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", `{"job_id":"`+jobB+`","recording_revision":"`+revisionB+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("export via job B = %d: %s", rec.Code, rec.Body.String())
	}
	var recovered struct {
		EntryID string `json:"entry_id"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered.EntryID != exported.EntryID || recovered.Status != "already_exported" {
		t.Fatalf("cross-job recovery = %#v, want entry %s already exported", recovered, exported.EntryID)
	}
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := store.Count(); err != nil || count != 1 {
		t.Fatalf("dataset count after cross-job export = %d err=%v, want exactly 1", count, err)
	}
}

func TestMissedPRSubmittedLookupReportsUnreadableRecording(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newOpenReviewRecorder(dir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	jobID := "open-" + strings.Repeat("3", 24)
	if err := os.WriteFile(filepath.Join(dir, jobID+".json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &missedService{recorder: recorder}
	gotJob, ok, limited, err := svc.jobForPullRequest("org/repo", 58)
	if err == nil || ok || limited || gotJob != "" {
		t.Fatalf("unreadable PR lookup = (%q, %v, %v, %v), want a distinct read error instead of not-found or the read bound", gotJob, ok, limited, err)
	}
}

func TestMissedComparisonHidesMissingExportedEntry(t *testing.T) {
	recordingDir := t.TempDir()
	recorder, err := newOpenReviewRecorder(recordingDir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	jobID := "open-" + strings.Repeat("4", 24)
	headSHA := strings.Repeat("d", 40)
	prNumber := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, Status: StateCompleted, Repository: "org/repo",
		PullRequest: &prNumber, CommitSHA: headSHA, Mode: "review", ModelStatus: "reviewed", FilesReviewed: 1,
		Contents:        []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}},
		Findings:        []ReviewFinding{},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		ComparatorComments: []openComparatorComment{
			{ID: 55, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
		},
		SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.update(missedStoreKey(record.Repository, record.PullRequest, record.JobID), func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-55", missedRecordingRevision(record))] = missedAdjudication{ItemID: "coderabbit-55", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(), ExportedEntryID: "vb-0000000000000000", Revision: missedRecordingRevision(record)}
	}); err != nil {
		t.Fatal(err)
	}
	datasetStore, err := eval.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := &missedService{recorder: recorder, store: store, evalStore: datasetStore, clock: func() time.Time { return time.Now().UTC() }}
	comparison, _, exists, err := svc.comparisonForJob(jobID)
	if err != nil || !exists {
		t.Fatalf("comparison: exists=%v err=%v", exists, err)
	}
	item, found := findMissedItem(comparison, "coderabbit-55")
	if !found {
		t.Fatal("candidate missing")
	}
	if item.ExportedEntryID != "" {
		t.Fatalf("missing entry presented as exported: %#v", item)
	}
	adjudications, err := store.load(missedStoreKey(record.Repository, record.PullRequest, record.JobID))
	if err != nil || adjudications[missedAdjudicationKey("coderabbit-55", missedRecordingRevision(record))].ExportedEntryID != "vb-0000000000000000" {
		t.Fatalf("recovery marker lost: %v %#v", err, adjudications)
	}
}

func TestMissedLegacyLookupFallsBackAcrossRecordingJobs(t *testing.T) {
	datasetDir := t.TempDir()
	headSHA := strings.Repeat("e", 40)
	prNumber := 58
	contentLines := make([]string, 0, 50)
	for i := 1; i <= 50; i++ {
		contentLines = append(contentLines, fmt.Sprintf("line %d content", i))
	}
	recordFor := func(jobID string) openReviewRecording {
		return openReviewRecording{
			Version: openRecordingVersion, JobID: jobID, AdmissionID: 7, Status: StateCompleted, Repository: "org/repo",
			PullRequest: &prNumber, CommitSHA: headSHA, Mode: "review", ModelStatus: "reviewed", FilesReviewed: 1,
			Contents:        []ReviewContentItem{{Path: "main.go", Content: strings.Join(contentLines, "\n") + "\n"}},
			Findings:        []ReviewFinding{},
			ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
			ComparatorComments: []openComparatorComment{
				{ID: 77, Author: codeRabbitAuthor, Path: "main.go", Line: 40, Side: "RIGHT", Body: "Race condition between the check and the later use", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
			},
			SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}
	}
	jobA := "open-" + strings.Repeat("a", 24)
	jobB := "open-" + strings.Repeat("b", 24)
	recordA := recordFor(jobA)
	builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	comparisonA := buildMissedComparison(recordA, recordA.Findings, nil, time.Now().UTC())
	itemA, ok := findMissedItem(comparisonA, "coderabbit-77")
	if !ok {
		t.Fatal("candidate missing")
	}
	legacy, err := builder.buildExportEntry(recordA, itemA, "seed")
	if err != nil {
		t.Fatal(err)
	}
	legacy.Status = eval.StatusCandidate
	legacy.ConfirmedAt = nil
	legacy.ConfirmedBy = ""
	legacy.Origin = "open-review"
	legacyEvent := githubCommentEvent{Repository: recordA.Repository, HeadSHA: headSHA, Path: "main.go", Line: 40, CommentID: 77, Author: codeRabbitAuthor}
	legacy.ID = legacyOpenReviewEntryIDForAdmission(legacyEvent, headReport{jobID: jobA, admissionID: 7}, headSHA, 7)
	datasetStore, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := datasetStore.Put(legacy); err != nil {
		t.Fatal(err)
	}
	crossJobRecorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeOpenRecordingAtomic(filepath.Join(crossJobRecorder.dir, jobA+".json"), recordA); err != nil {
		t.Fatal(err)
	}
	svc := &missedService{recorder: crossJobRecorder, evalStore: datasetStore, clock: func() time.Time { return time.Now().UTC() }}
	recordB := recordFor(jobB)
	gotID, found, legacyErr := svc.findLegacyExportEntryID(recordB, recordB.ComparatorComments[0])
	if legacyErr != nil {
		t.Fatal(legacyErr)
	}
	if !found || gotID != legacy.ID {
		t.Fatalf("cross-job legacy lookup = (%q, %v), want the job A entry %s", gotID, found, legacy.ID)
	}
	edited := recordB.ComparatorComments[0]
	edited.Body = "Race condition (edited) between the check and the later use"
	if gotID, found, legacyErr := svc.findLegacyExportEntryID(recordB, edited); legacyErr != nil || !found || gotID != legacy.ID {
		t.Fatalf("edited-comment legacy lookup = (%q, %v), want the job A entry %s", gotID, found, legacy.ID)
	}
	duplicate := recordB.ComparatorComments[0]
	duplicate.ID = 78
	if gotID, found, legacyErr := svc.findLegacyExportEntryID(recordB, duplicate); legacyErr != nil || found || gotID != "" {
		t.Fatalf("duplicate comment adopted the existing entry by text alone: (%q, %v)", gotID, found)
	}
	// Derived-range admission ID from the source recording job.
	derivedRecordingDir := t.TempDir()
	derivedRecorder, err := newOpenReviewRecorder(derivedRecordingDir, newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	derivedRecord := recordFor(jobA)
	derivedAdmission := derivedAdmissionID("legacy-fingerprint", 1)
	derivedRecord.AdmissionID = derivedAdmission
	if err := writeOpenRecordingAtomic(filepath.Join(derivedRecordingDir, jobA+".json"), derivedRecord); err != nil {
		t.Fatal(err)
	}
	derivedComparison := buildMissedComparison(derivedRecord, derivedRecord.Findings, nil, time.Now().UTC())
	derivedItem, ok := findMissedItem(derivedComparison, "coderabbit-77")
	if !ok {
		t.Fatal("derived candidate missing")
	}
	derivedLegacy, err := builder.buildExportEntry(derivedRecord, derivedItem, "seed")
	if err != nil {
		t.Fatal(err)
	}
	derivedLegacy.Status = eval.StatusCandidate
	derivedLegacy.ConfirmedAt = nil
	derivedLegacy.ConfirmedBy = ""
	derivedLegacy.Origin = "open-review"
	derivedLegacy.ID = legacyOpenReviewEntryID(legacyEvent, headReport{jobID: jobA, admissionID: derivedAdmission}, headSHA)
	derivedStore, err := eval.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := derivedStore.Put(derivedLegacy); err != nil {
		t.Fatal(err)
	}
	derivedSvc := &missedService{recorder: derivedRecorder, evalStore: derivedStore, clock: func() time.Time { return time.Now().UTC() }}
	if gotID, found, legacyErr := derivedSvc.findLegacyExportEntryID(recordB, recordB.ComparatorComments[0]); legacyErr != nil || !found || gotID != derivedLegacy.ID {
		t.Fatalf("derived-admission cross-job lookup = (%q, %v, %v), want the derived entry %s", gotID, found, legacyErr, derivedLegacy.ID)
	}
	// Source recording evicted: without it the derived admission ID
	// cannot be recomputed, so the entry is not adopted on text alone.
	evictedRecorder, err := newOpenReviewRecorder(t.TempDir(), newGitHubOpenClient())
	if err != nil {
		t.Fatal(err)
	}
	evictedSvc := &missedService{recorder: evictedRecorder, evalStore: derivedStore, clock: func() time.Time { return time.Now().UTC() }}
	if gotID, found, legacyErr := evictedSvc.findLegacyExportEntryID(recordB, recordB.ComparatorComments[0]); legacyErr != nil || found || gotID != "" {
		t.Fatalf("derived lookup with source recording gone = (%q, %v, %v), want no adoption without identity proof", gotID, found, legacyErr)
	}
	if err := os.WriteFile(filepath.Join(evictedRecorder.dir, jobA+".json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if gotID, found, legacyErr := evictedSvc.findLegacyExportEntryID(recordB, recordB.ComparatorComments[0]); legacyErr == nil || found || gotID != "" {
		t.Fatalf("derived lookup with unreadable source = (%q, %v, %v), want the read error propagated", gotID, found, legacyErr)
	}
}

func TestMissedStoreShardsBeyondLegacyFileCap(t *testing.T) {
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, "open-0123456789abcdef01234567")
	// A legacy single-file record migrates into shards on the next save.
	legacyPath, err := store.path(key)
	if err != nil {
		t.Fatal(err)
	}
	legacyBody, err := json.MarshalIndent(missedAdjudicationFile{
		Key: key,
		Items: map[string]missedAdjudication{
			"coderabbit-1": {ItemID: "coderabbit-1", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, legacyBody, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.update(key, func(items map[string]missedAdjudication) {
		for i := 2; i <= 7000; i++ {
			id := fmt.Sprintf("coderabbit-%d", i)
			items[id] = missedAdjudication{ItemID: id, Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()}
		}
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 7000 {
		t.Fatalf("loaded %d adjudications, want 7000 across shards (legacy entry included)", len(loaded))
	}
	if loaded["coderabbit-1"].Status != missedStatusConfirmed {
		t.Fatalf("legacy entry lost in migration: %#v", loaded["coderabbit-1"])
	}
	unsharded, err := json.MarshalIndent(missedAdjudicationFile{Key: key, Items: loaded}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if len(unsharded) <= maxMissedAdjudicationFile {
		t.Fatalf("sharding fixture does not exceed the legacy file cap: %d bytes", len(unsharded))
	}
	if err := store.update(key, func(items map[string]missedAdjudication) {
		item := items["coderabbit-7000"]
		item.ExportedEntryID = "vb-0000000000000001"
		items["coderabbit-7000"] = item
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err = store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if loaded["coderabbit-7000"].ExportedEntryID != "vb-0000000000000001" || len(loaded) != 7000 {
		t.Fatalf("marker update after sharding failed: %#v count=%d", loaded["coderabbit-7000"], len(loaded))
	}
}

func TestMissedMatchingBareFindingRootClaimDoesNotSuffixMatch(t *testing.T) {
	pr := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Repository: "org/repo",
		PullRequest: &pr, CommitSHA: strings.Repeat("a", 40),
		Contents: []ReviewContentItem{{Path: "auth.go", Content: "package main\n"}},
		ComparatorComments: []openComparatorComment{
			{ID: 91, Author: codeRabbitAuthor, Path: "vendor/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		},
	}
	findings := []ReviewFinding{{Severity: "high", File: "auth.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}}
	comparison := buildMissedComparison(record, findings, nil, time.Now().UTC())
	if missedClassifications(comparison)[missedMatched] != 0 || missedClassifications(comparison)[missedCodeRabbitOnly] != 1 {
		t.Fatalf("root-claim bare finding matched a nested comment: %#v", comparison.Items)
	}
	ambiguousRecord := record
	ambiguousRecord.Contents = []ReviewContentItem{
		{Path: "src/auth.go", Content: "package main\n"},
		{Path: "vendor/auth.go", Content: "package main\n"},
	}
	ambiguousRecord.ComparatorComments = []openComparatorComment{
		{ID: 92, Author: codeRabbitAuthor, Path: "src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
	}
	ambiguous := buildMissedComparison(ambiguousRecord, findings, nil, time.Now().UTC())
	if missedClassifications(ambiguous)[missedMatched] != 0 {
		t.Fatalf("bare finding matched one of several reviewed files: %#v", ambiguous.Items)
	}
	rootRecord := record
	rootRecord.ComparatorComments = []openComparatorComment{
		{ID: 93, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		{ID: 94, Author: codeRabbitAuthor, Path: "src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
	}
	rootComparison := buildMissedComparison(rootRecord, findings, nil, time.Now().UTC())
	if missedClassifications(rootComparison)[missedMatched] != 1 || missedClassifications(rootComparison)[missedCodeRabbitOnly] != 1 {
		t.Fatalf("confirmed root pair did not match exactly: %#v", rootComparison.Items)
	}
	nestedOnlyRecord := record
	nestedOnlyRecord.Contents = []ReviewContentItem{{Path: "src/auth.go", Content: "package main\n"}}
	nestedOnlyRecord.ComparatorComments = []openComparatorComment{
		{ID: 95, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
	}
	nestedOnly := buildMissedComparison(nestedOnlyRecord, findings, nil, time.Now().UTC())
	if missedClassifications(nestedOnly)[missedMatched] != 0 {
		t.Fatalf("bare equal paths matched an unreviewed root file: %#v", nestedOnly.Items)
	}
	reviewedFirstRecord := record
	reviewedFirstRecord.Contents = []ReviewContentItem{{Path: "src/auth.go", Content: "package main\n"}}
	reviewedFirstRecord.ComparatorComments = []openComparatorComment{
		{ID: 96, Author: codeRabbitAuthor, Path: "src/auth.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		{ID: 97, Author: codeRabbitAuthor, Path: "auth.go", Line: 10, Body: "An unrelated root level observation about logging output"},
	}
	reviewedFirst := buildMissedComparison(reviewedFirstRecord, findings, nil, time.Now().UTC())
	if missedClassifications(reviewedFirst)[missedMatched] != 1 || missedClassifications(reviewedFirst)[missedCodeRabbitOnly] != 1 {
		t.Fatalf("reviewed path resolution did not match the nested comment: %#v", reviewedFirst.Items)
	}
	for _, item := range reviewedFirst.Items {
		if item.Classification == missedMatched && item.File != "src/auth.go" {
			t.Fatalf("matched item is not the reviewed nested comment: %#v", item)
		}
	}
}

func mustMissedItem(t *testing.T, record openReviewRecording, id string) missedItem {
	t.Helper()
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	item, found := findMissedItem(comparison, id)
	if !found {
		t.Fatalf("item %s missing", id)
	}
	return item
}

func TestMissedExportEligibilityReasons(t *testing.T) {
	now := time.Now().UTC()
	makeComparison := func(modelStatus string) missedComparison {
		pr := 58
		headSHA := strings.Repeat("f", 40)
		record := openReviewRecording{
			Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
			Repository: "org/repo", PullRequest: &pr, CommitSHA: headSHA, Mode: "review", ModelStatus: modelStatus,
			FilesReviewed:   1,
			Contents:        []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}},
			Findings:        []ReviewFinding{},
			ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
			ComparatorComments: []openComparatorComment{
				{ID: 88, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored here", CommitSHA: headSHA},
			},
		}
		return buildMissedComparison(record, record.Findings, nil, now)
	}
	skippedItem, found := findMissedItem(makeComparison("skipped"), "coderabbit-88")
	if !found || skippedItem.ExportEligible || !strings.Contains(skippedItem.ExportReason, "Model review did not complete") {
		t.Fatalf("skipped-model eligibility = %#v found=%v", skippedItem, found)
	}
	encoded, err := json.Marshal(skippedItem)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"export_eligible":false`) {
		t.Fatalf("ineligible candidate does not serialize export_eligible false: %s", encoded)
	}
	reviewedItem, found := findMissedItem(makeComparison("reviewed"), "coderabbit-88")
	if !found || !reviewedItem.ExportEligible || reviewedItem.ExportReason != "" {
		t.Fatalf("reviewed eligibility = %#v found=%v", reviewedItem, found)
	}
	zeroIDRecord := openReviewRecording{Status: StateCompleted, ModelStatus: "reviewed", Repository: "org/repo", CommitSHA: strings.Repeat("f", 40)}
	if reason := missedExportBlockReason(zeroIDRecord, openComparatorComment{Path: "main.go", Line: 1, Body: "x"}, "coderabbit-0"); reason != "Comment has no stable identity" {
		t.Fatalf("ID 0 eligibility reason = %q", reason)
	}
}

func TestMissedMatchingPathAliasesStayDistinct(t *testing.T) {
	pr := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Repository: "org/repo",
		PullRequest: &pr, CommitSHA: strings.Repeat("a", 40),
		Contents: []ReviewContentItem{
			{Path: "src\\main.go", Content: "package main\n"},
			{Path: "src/main.go", Content: "package main\n"},
		},
		ComparatorComments: []openComparatorComment{
			{ID: 71, Author: codeRabbitAuthor, Path: "src/main.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		},
	}
	findings := []ReviewFinding{{Severity: "high", File: "src\\main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}}
	comparison := buildMissedComparison(record, findings, nil, time.Now().UTC())
	if missedClassifications(comparison)[missedMatched] != 0 {
		t.Fatalf("aliased paths merged distinct recorded files: %#v", comparison.Items)
	}
}

func TestMissedMatchingComparatorAliasStaysDistinct(t *testing.T) {
	pr := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Repository: "org/repo",
		PullRequest: &pr, CommitSHA: strings.Repeat("a", 40),
		Contents: []ReviewContentItem{{Path: "src/main.go", Content: "package main\n"}},
		ComparatorComments: []openComparatorComment{
			{ID: 72, Author: codeRabbitAuthor, Path: "src\\main.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		},
	}
	findings := []ReviewFinding{{Severity: "high", File: "src/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}}
	comparison := buildMissedComparison(record, findings, nil, time.Now().UTC())
	if missedClassifications(comparison)[missedMatched] != 0 {
		t.Fatalf("comparator alias spelling merged with the reviewed path: %#v", comparison.Items)
	}
}

func TestMissedMatchingFindingSpellingDoesNotCreateAlias(t *testing.T) {
	pr := 58
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Repository: "org/repo",
		PullRequest: &pr, CommitSHA: strings.Repeat("a", 40),
		Contents: []ReviewContentItem{{Path: "src/main.go", Content: "package main\n"}},
		ComparatorComments: []openComparatorComment{
			{ID: 73, Author: codeRabbitAuthor, Path: "src/main.go", Line: 10, Body: "The error return value is unchecked and ignored here"},
		},
	}
	findings := []ReviewFinding{{Severity: "high", File: "./src/main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}}
	comparison := buildMissedComparison(record, findings, nil, time.Now().UTC())
	if missedClassifications(comparison)[missedMatched] != 1 {
		t.Fatalf("alternate finding spelling was treated as a distinct file: %#v", comparison.Items)
	}
}

func TestMissedStoreOverflowShardKeepsAccepting(t *testing.T) {
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, "open-0123456789abcdef01234567")
	items := map[string]missedAdjudication{}
	targetShard := missedShardFor("coderabbit-flood-0")
	for i := 0; len(items) < 7000; i++ {
		id := fmt.Sprintf("coderabbit-flood-%d", i)
		if missedShardFor(id) == targetShard {
			items[id] = missedAdjudication{ItemID: id, Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(), ExportedEntryID: "vb-0000000000000000"}
		}
	}
	if err := store.update(key, func(loaded map[string]missedAdjudication) {
		for id, item := range items {
			loaded[id] = item
		}
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 7000 {
		t.Fatalf("loaded %d decisions after shard overflow, want 7000", len(loaded))
	}
}

func TestMissedStoreReclaimsSupersededShardGenerations(t *testing.T) {
	store, err := newMissedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, "open-0123456789abcdef01234567")
	item := missedAdjudication{ItemID: "coderabbit-1", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()}
	if err := store.update(key, func(loaded map[string]missedAdjudication) { loaded[item.ItemID] = item }); err != nil {
		t.Fatal(err)
	}
	// Plant a full generation left behind when a later manifest sync
	// failed: the retry publish names only the immediately previous
	// generation, so the successful write must sweep this leftover.
	shardKey := missedShardKey(key, missedShardFor(item.ItemID))
	leftoverPath, err := store.path(shardKey + "-gen0-chunk0")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftoverPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	updated := item
	updated.Status = missedStatusFalsePositive
	if err := store.update(key, func(loaded map[string]missedAdjudication) { loaded[item.ItemID] = updated }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leftoverPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("superseded generation chunk remains after successful publish: stat err = %v", err)
	}
	loaded, err := store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded[item.ItemID]; got.Status != missedStatusFalsePositive {
		t.Fatalf("loaded status = %q after reclaim publish", got.Status)
	}
}

func TestMissedStoreSerializesAcrossHandles(t *testing.T) {
	dir := t.TempDir()
	storeA, err := newMissedStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := newMissedStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, "open-0123456789abcdef01234567")
	held := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseWorkers := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseWorkers)
	done := make(chan error, 1)
	go func() {
		done <- storeA.withLock(key, func(items map[string]missedAdjudication) error {
			close(held)
			<-release
			items["coderabbit-1"] = missedAdjudication{ItemID: "coderabbit-1", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()}
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("first handle failed before holding the lock: %v", err)
	}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- storeB.update(key, func(items map[string]missedAdjudication) {
			items["coderabbit-2"] = missedAdjudication{ItemID: "coderabbit-2", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC()}
		})
	}()
	select {
	case err := <-secondDone:
		releaseWorkers()
		t.Fatalf("second handle completed while the first held the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	releaseWorkers()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first handle did not finish after release")
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second handle did not finish after release")
	}
	loaded, err := storeB.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 2 {
		t.Fatalf("shared-directory decisions lost across handles: %#v", loaded)
	}
}

func missedExportTestRecord(jobID, headSHA string, commentID int64) openReviewRecording {
	prNumber := 58
	contentLines := make([]string, 0, 50)
	for i := 1; i <= 50; i++ {
		contentLines = append(contentLines, fmt.Sprintf("line %d content", i))
	}
	return openReviewRecording{
		Version: openRecordingVersion, JobID: jobID, AdmissionID: 7, Status: StateCompleted, Repository: "org/repo",
		PullRequest: &prNumber, CommitSHA: headSHA, Mode: "review", ModelStatus: "reviewed", FilesReviewed: 1,
		Contents:        []ReviewContentItem{{Path: "main.go", Content: strings.Join(contentLines, "\n") + "\n"}},
		Findings:        []ReviewFinding{},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		ComparatorComments: []openComparatorComment{
			{ID: commentID, Author: codeRabbitAuthor, Path: "main.go", Line: 40, Side: "RIGHT", Body: "Race condition between the check and the later use", CommitSHA: headSHA, CreatedAt: time.Now().UTC()},
		},
		SubmittedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
}

func setupMissedExportHandler(t *testing.T, datasetDir string, extraPrincipals []configuredPrincipal) (func(method, path, token, tenantID, body string) *httptest.ResponseRecorder, string, string) {
	t.Helper()
	return setupMissedExportHandlerWithProductionDir(t, datasetDir, filepath.Join(datasetDir, bugbank.DefaultProductionSubdir), extraPrincipals)
}

func setupMissedExportHandlerWithProductionDir(t *testing.T, datasetDir, prodDir string, extraPrincipals []configuredPrincipal) (func(method, path, token, tenantID, body string) *httptest.ResponseRecorder, string, string) {
	t.Helper()
	recordingDir := recordingsTempDir(t)
	missedDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", missedDir)
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)
	principals := []configuredPrincipal{
		{Token: "owner-token", Principal: Principal{ID: "owner-1", TenantID: openReviewTenant, Repository: "org/repo", Role: RoleOwner}},
	}
	principals = append(principals, extraPrincipals...)
	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, principals, defaultTenantQuota)
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), authorizer)
	do := func(method, path, token, tenantID, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if tenantID != "" {
			req.Header.Set("X-Veriforge-Tenant", tenantID)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	return do, recordingDir, missedDir
}

func missedComparisonViaHandler(t *testing.T, do func(method, path, token, tenantID, body string) *httptest.ResponseRecorder, jobID string) missedComparison {
	t.Helper()
	rec := do(http.MethodGet, "/v1/missed-findings?job_id="+jobID, "owner-token", openReviewTenant, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list comparison = %d: %s", rec.Code, rec.Body.String())
	}
	var comparison missedComparison
	if err := json.Unmarshal(rec.Body.Bytes(), &comparison); err != nil {
		t.Fatal(err)
	}
	return comparison
}

func TestUnmappableFindingCannotMatchLocatedComment(t *testing.T) {
	headSHA := strings.Repeat("1", 40)
	finding := ReviewFinding{Severity: "high", File: "main.go", Line: 0, Title: "unchecked error return value ignored", Evidence: "unchecked error return value ignored", Validated: true, lineUnmappable: true}
	located := openComparatorComment{ID: 401, Author: codeRabbitAuthor, Path: "main.go", Line: 2, Side: "RIGHT", Body: "unchecked error return value ignored", CommitSHA: headSHA}
	if pairs := matchMissedFindings([]ReviewFinding{finding}, []openComparatorComment{located}, headSHA, []string{"main.go"}, nil); len(pairs) != 0 {
		t.Fatalf("unmappable finding matched a located comment: %#v", pairs)
	}
	unlocated := located
	unlocated.Line = 0
	if pairs := matchMissedFindings([]ReviewFinding{finding}, []openComparatorComment{unlocated}, headSHA, []string{"main.go"}, nil); len(pairs) != 1 {
		t.Fatalf("unmappable finding did not match an unlocated comment: %#v", pairs)
	}
}

func TestMissedTokensKeepProseAfterDoubleBacktickSpan(t *testing.T) {
	body := "Intro ``code ` with <!-- literal opener`` unchecked error return value ignored here\n"
	if got := stripMissedHTMLComments(body); !strings.Contains(got, "unchecked error return value ignored here") {
		t.Fatalf("stripped text lost prose after double-backtick span: %q", got)
	}
	tokens := missedTokens(body)
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the span", tokens, want)
		}
	}
}

func TestMissedTokensKeepProseAfterFourBacktickSpan(t *testing.T) {
	body := "Intro ````code ``` credential inside ```` unchecked error return value ignored here\n"
	tokens := missedTokens(body)
	if tokens["credential"] {
		t.Fatalf("tokens %v leaked credential from inside the four-backtick span", tokens)
	}
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the span", tokens, want)
		}
	}
}

func TestMissedExportRetriesAfterAdoptedLegacyEntryMissing(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, _ := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 309)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	item, ok := findMissedItem(comparison, "coderabbit-309")
	if !ok {
		t.Fatal("candidate missing")
	}
	legacy, err := builder.buildExportEntry(record, item, "seed")
	if err != nil {
		t.Fatal(err)
	}
	legacy.Origin = "open-review"
	legacyEvent := githubCommentEvent{Repository: record.Repository, HeadSHA: headSHA, Path: "main.go", Line: 40, CommentID: 309, Author: codeRabbitAuthor}
	legacy.ID = legacyOpenReviewEntryIDForAdmission(legacyEvent, headReport{jobID: jobID, admissionID: 7}, headSHA, 7)
	datasetStore, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := datasetStore.Put(legacy); err != nil {
		t.Fatal(err)
	}
	revision := missedRecordingRevision(record)
	confirmBody := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobID, revision)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-309/adjudicate", "owner-token", openReviewTenant, confirmBody); rec.Code != http.StatusOK {
		t.Fatalf("adjudicate = %d: %s", rec.Code, rec.Body.String())
	}
	exportBody := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, revision)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-309/export", "owner-token", openReviewTenant, exportBody); rec.Code != http.StatusOK {
		t.Fatalf("adopting export = %d: %s", rec.Code, rec.Body.String())
	}
	if err := os.Remove(filepath.Join(datasetDir, legacy.ID+".json")); err != nil {
		t.Fatal(err)
	}
	rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-309/export", "owner-token", openReviewTenant, exportBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("retry after legacy entry missing = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		EntryID string `json:"entry_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.EntryID == legacy.ID {
		t.Fatalf("retry kept the missing legacy identity %s", result.EntryID)
	}
	if _, err := datasetStore.Get(result.EntryID); err != nil {
		t.Fatalf("canonical entry missing after retry: %v", err)
	}
}

func TestMissedTokensIgnoreTildeFencedBlocks(t *testing.T) {
	body := "Intro\n~~~\ncredential leaked words <!-- literal\n~~~\nunchecked error return value ignored here\n"
	if got := stripMissedHTMLComments(body); !strings.Contains(got, "unchecked error return value ignored here") {
		t.Fatalf("stripped text lost prose after the tilde fence: %q", got)
	}
	tokens := missedTokens(body)
	if tokens["credential"] || tokens["leaked"] {
		t.Fatalf("tokens %v leaked words from inside the tilde fence", tokens)
	}
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the tilde fence", tokens, want)
		}
	}
}

func TestMissedTokensKeepProseAfterFencedCommentOpener(t *testing.T) {
	body := "Intro text\n```\n<!-- literal opener inside code\n```\nunchecked error return value ignored here\n"
	tokens := missedTokens(body)
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the fence", tokens, want)
		}
	}
	if got := stripMissedHTMLComments(body); !strings.Contains(got, "unchecked error return value ignored here") {
		t.Fatalf("stripped text lost prose after the fence: %q", got)
	}
}

func TestMissedTokensTildeAfterCodeSpanIsNotFence(t *testing.T) {
	// Tildes immediately after an inline code span sit mid-line, not
	// at a fence position: the HTML comment on the next line must
	// still be stripped instead of copied verbatim under a fence.
	body := "`code`~~~\n<!-- credential leaked words -->\nunchecked error return value ignored here\n"
	if got := stripMissedHTMLComments(body); strings.Contains(got, "credential") {
		t.Fatalf("stripped text kept hidden comment under a mid-line tilde run: %q", got)
	}
	tokens := missedTokens(body)
	if tokens["credential"] || tokens["leaked"] {
		t.Fatalf("tokens %v leaked words from the hidden comment", tokens)
	}
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the span", tokens, want)
		}
	}
}

func TestMissedTokensTildeInsideBacktickFenceKeepsProse(t *testing.T) {
	// A tilde-only line inside a backtick fence is fence content, not
	// a new fence: prose after the closing backticks must survive.
	body := "Intro\n```\n~~~\ncredential leaked words\n```\nunchecked error return value ignored here\n"
	tokens := missedTokens(body)
	if tokens["credential"] || tokens["leaked"] {
		t.Fatalf("tokens %v leaked words from inside the backtick fence", tokens)
	}
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q from prose after the closing fence", tokens, want)
		}
	}
}

func TestMissedTokensInlineTripleBacktickSpanIsNotFence(t *testing.T) {
	// A line starting with an inline span whose info contains
	// backticks is prose with a code span, not a fence opener: the
	// rest of the comment must keep its tokens.
	body := "```example``` unchecked error return value ignored here\nsecond line keeps its tokens\n"
	tokens := missedTokens(body)
	for _, want := range []string{"unchecked", "error", "return", "value", "ignored", "second", "keeps", "tokens"} {
		if !tokens[want] {
			t.Fatalf("tokens %v missing %q after inline triple-backtick span", tokens, want)
		}
	}
}

func TestMissedCreateDirForeignDoesNotSuppressOwnReadError(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "store")
	store, err := newMissedStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The own leaf journal is unreadable (oversized).
	journalName := ".veriforge-missed-init-" + missedShortHash(store.dir) + ".pending"
	if err := os.WriteFile(filepath.Join(store.dir, journalName), []byte(strings.Repeat("a", maxMissedInitJournalBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	// An intact foreign journal in an ancestor must not suppress
	// the own-journal read error.
	if err := os.WriteFile(filepath.Join(root, ".veriforge-foreign.pending"), encodeMissedInitJournal([]string{root}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.createDirLocked(); err == nil {
		t.Fatal("foreign journal suppressed the unreadable own journal error")
	}
}

func TestMissedWithdrawRemovesStagedExportCandidate(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, missedDir := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 307)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	item, ok := findMissedItem(comparison, "coderabbit-307")
	if !ok {
		t.Fatal("candidate missing")
	}
	staged, err := builder.buildExportEntry(record, item, "seed")
	if err != nil {
		t.Fatal(err)
	}
	staged.Status = eval.StatusCandidate
	staged.ConfirmedAt = nil
	staged.ConfirmedBy = ""
	datasetStore, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := datasetStore.Put(staged); err != nil {
		t.Fatal(err)
	}
	revision := missedRecordingRevision(record)
	missedStore, err := newMissedStore(missedDir)
	if err != nil {
		t.Fatal(err)
	}
	storeKey := missedStoreKey(record.Repository, record.PullRequest, record.JobID)
	if err := missedStore.update(storeKey, func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-307", revision)] = missedAdjudication{
			ItemID: "coderabbit-307", Status: missedStatusConfirmed, UpdatedBy: "owner-1",
			UpdatedAt: time.Now().UTC(), Revision: revision,
			ExportedEntryID: staged.ID, ExportSourceJobID: jobID,
		}
	}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"job_id":"%s","status":"false_positive","recording_revision":"%s"}`, jobID, revision)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-307/adjudicate", "owner-token", openReviewTenant, body); rec.Code != http.StatusOK {
		t.Fatalf("withdraw confirmation = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := datasetStore.Get(staged.ID); err == nil {
		t.Fatal("staged candidate still occupies its dataset slot after withdrawal")
	}
}

func TestMissedAdjudicationBindsToRecordingRevision(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, _ := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 301)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	comparison := missedComparisonViaHandler(t, do, jobID)
	revision1 := comparison.RecordingRevision
	if revision1 == "" {
		t.Fatal("comparison carries no recording revision")
	}
	confirm1 := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobID, revision1)
	var seq1 uint64
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-301/adjudicate", "owner-token", openReviewTenant, confirm1); rec.Code != http.StatusOK {
		t.Fatalf("confirm at displayed revision = %d: %s", rec.Code, rec.Body.String())
	} else {
		var item missedItem
		if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		seq1 = item.AdjudicatedSeq
		if seq1 == 0 {
			t.Fatal("adjudication response carries no decision version")
		}
	}
	// Refresh the same job with different evidence (a new finding).
	refreshed := record
	refreshed.Findings = []ReviewFinding{{Severity: "low", File: "other.go", Line: 1, Title: "unrelated finding elsewhere", Validated: true}}
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), refreshed); err != nil {
		t.Fatal(err)
	}
	rejectStale := fmt.Sprintf(`{"job_id":"%s","status":"false_positive","recording_revision":"%s"}`, jobID, revision1)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-301/adjudicate", "owner-token", openReviewTenant, rejectStale); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"missed_stale_revision"`) {
		t.Fatalf("adjudicate at stale revision = %d, want 409 missed_stale_revision: %s", rec.Code, rec.Body.String())
	}
	comparison = missedComparisonViaHandler(t, do, jobID)
	if comparison.RecordingRevision == revision1 {
		t.Fatal("refresh did not change the recording revision")
	}
	item, ok := findMissedItem(comparison, "coderabbit-301")
	if !ok || item.Status != missedStatusCandidate {
		t.Fatalf("pre-refresh confirmation carried onto new evidence: %#v ok=%v", item, ok)
	}
	exportStale := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, revision1)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-301/export", "owner-token", openReviewTenant, exportStale); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"missed_stale_revision"`) {
		t.Fatalf("export at stale revision = %d, want 409 missed_stale_revision: %s", rec.Code, rec.Body.String())
	}
	confirm2 := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobID, comparison.RecordingRevision)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-301/adjudicate", "owner-token", openReviewTenant, confirm2); rec.Code != http.StatusOK {
		t.Fatalf("confirm at refreshed revision = %d: %s", rec.Code, rec.Body.String())
	} else {
		var item missedItem
		if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		if item.AdjudicatedSeq <= seq1 {
			t.Fatalf("decision version did not increase under the store lock: first=%d second=%d", seq1, item.AdjudicatedSeq)
		}
	}
	export2 := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, comparison.RecordingRevision)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-301/export", "owner-token", openReviewTenant, export2); rec.Code != http.StatusCreated {
		t.Fatalf("export at refreshed revision = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMissedExportAdoptionGatesOnStoredEvidence(t *testing.T) {
	run := func(t *testing.T, confirmed bool) {
		datasetDir := t.TempDir()
		do, recordingDir, _ := setupMissedExportHandler(t, datasetDir, nil)
		jobID := "open-0123456789abcdef01234567"
		headSHA := strings.Repeat("1", 40)
		record := missedExportTestRecord(jobID, headSHA, 302)
		if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
			t.Fatal(err)
		}
		// Seed a legacy entry for the same comment holding different
		// comparator text than the evidence the operator approves.
		builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
		comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
		item, ok := findMissedItem(comparison, "coderabbit-302")
		if !ok {
			t.Fatal("candidate missing")
		}
		legacy, err := builder.buildExportEntry(record, item, "seed")
		if err != nil {
			t.Fatal(err)
		}
		legacy.ComparatorFinding.Text = "stale text from an earlier recording"
		legacy.Origin = "open-review"
		legacyEvent := githubCommentEvent{Repository: record.Repository, HeadSHA: headSHA, Path: "main.go", Line: 40, CommentID: 302, Author: codeRabbitAuthor}
		legacy.ID = legacyOpenReviewEntryIDForAdmission(legacyEvent, headReport{jobID: jobID, admissionID: 7}, headSHA, 7)
		if confirmed {
			legacy.Status = eval.StatusConfirmed
		} else {
			legacy.Status = eval.StatusCandidate
			legacy.ConfirmedAt = nil
			legacy.ConfirmedBy = ""
		}
		datasetStore, err := eval.NewStore(datasetDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := datasetStore.Put(legacy); err != nil {
			t.Fatal(err)
		}
		revision := missedRecordingRevision(record)
		confirmBody := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobID, revision)
		if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-302/adjudicate", "owner-token", openReviewTenant, confirmBody); rec.Code != http.StatusOK {
			t.Fatalf("adjudicate = %d: %s", rec.Code, rec.Body.String())
		}
		exportBody := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, revision)
		rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-302/export", "owner-token", openReviewTenant, exportBody)
		stored, getErr := datasetStore.Get(legacy.ID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if confirmed {
			if rec.Code != http.StatusConflict {
				t.Fatalf("export against confirmed differing entry = %d, want 409: %s", rec.Code, rec.Body.String())
			}
			if stored.ComparatorFinding.Text != "stale text from an earlier recording" || stored.ConfirmedBy != "seed" {
				t.Fatalf("conflicting confirmed entry was modified: %+v", stored.ComparatorFinding)
			}
			return
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("export adopting candidate entry = %d: %s", rec.Code, rec.Body.String())
		}
		if stored.Status != eval.StatusConfirmed || stored.ComparatorFinding.Text != "Race condition between the check and the later use" {
			t.Fatalf("adopted entry does not carry the approved evidence: status=%s text=%q", stored.Status, stored.ComparatorFinding.Text)
		}
	}
	t.Run("candidate payload is replaced by approved evidence", func(t *testing.T) { run(t, false) })
	t.Run("confirmed differing payload conflicts unchanged", func(t *testing.T) { run(t, true) })
}

func TestMissedExportRecoversPendingMarkerWithMissingSource(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, missedDir := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 303)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	store, err := newMissedStore(missedDir)
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, jobID)
	if err := store.update(key, func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-303", missedRecordingRevision(record))] = missedAdjudication{
			ItemID: "coderabbit-303", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(),
			ExportedEntryID: "vb-pending0000000000", ExportSourceJobID: "open-999999999999999999999999",
			Revision: missedRecordingRevision(record),
		}
	}); err != nil {
		t.Fatal(err)
	}
	exportBody := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, missedRecordingRevision(record))
	rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-303/export", "owner-token", openReviewTenant, exportBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("export recovering pending marker with missing source = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		EntryID string `json:"entry_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.load(key)
	if err != nil {
		t.Fatal(err)
	}
	decision := loaded[missedAdjudicationKey("coderabbit-303", missedRecordingRevision(record))]
	if decision.ExportedEntryID != result.EntryID || decision.ExportSourceJobID != jobID {
		t.Fatalf("recovered marker not replaced with current evidence identity: %#v", decision)
	}
}

func TestMissedFirstExportCreatesDatasetDir(t *testing.T) {
	datasetDir := filepath.Join(t.TempDir(), "missing", "dataset")
	do, recordingDir, missedDir := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 304)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	store, err := newMissedStore(missedDir)
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, jobID)
	if err := store.update(key, func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-304", missedRecordingRevision(record))] = missedAdjudication{
			ItemID: "coderabbit-304", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(),
			Revision: missedRecordingRevision(record),
		}
	}); err != nil {
		t.Fatal(err)
	}
	exportBody := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, missedRecordingRevision(record))
	rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-304/export", "owner-token", openReviewTenant, exportBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first export into a missing dataset dir = %d: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		EntryID string `json:"entry_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	datasetStore, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := datasetStore.Get(result.EntryID); err != nil {
		t.Fatalf("entry missing after first export: %v", err)
	}
}

func TestMissedJobLookupMasksOtherTenant(t *testing.T) {
	extra := []configuredPrincipal{
		{Token: "other-tenant-token", Principal: Principal{ID: "owner-9", TenantID: "other-tenant", Repository: "org/repo", Role: RoleOwner}},
	}
	do, recordingDir, _ := setupMissedExportHandler(t, t.TempDir(), extra)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 305)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	existing := do(http.MethodGet, "/v1/missed-findings?job_id="+jobID, "other-tenant-token", "other-tenant", "")
	missing := do(http.MethodGet, "/v1/missed-findings?job_id=open-ffffffffffffffffffffffff", "other-tenant-token", "other-tenant", "")
	if existing.Code != http.StatusNotFound || missing.Code != http.StatusNotFound {
		t.Fatalf("other-tenant lookup existing=%d missing=%d, want both 404", existing.Code, missing.Code)
	}
	if existing.Body.String() != missing.Body.String() {
		t.Fatalf("other-tenant responses differ: %q vs %q", existing.Body.String(), missing.Body.String())
	}
}

func TestMissedVisibleExportedEntryIDRequiresDurableSync(t *testing.T) {
	datasetStore, err := eval.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := &missedService{evalStore: datasetStore}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", false, true, false, true); got != "" {
		t.Fatalf("pending marker visible after failed durability sync: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", true, false, false, true); got != "" {
		t.Fatalf("missing entry marker visible: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", true, true, false, false); got != "" {
		t.Fatalf("pending candidate entry displayed as exported: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", false, true, true, true); got != "" {
		t.Fatalf("completed confirmed marker visible without durable sync: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", true, true, true, true); got != "vb-0000000000000000" {
		t.Fatalf("durable completed confirmed marker hidden: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", true, true, true, false); got != "" {
		t.Fatalf("completed candidate entry displayed as exported: %q", got)
	}
	if got := svc.visibleExportedEntryID("vb-0000000000000000", true, false, true, false); got != "" {
		t.Fatalf("completed marker with missing entry visible: %q", got)
	}
	// A durably synced existing entry stays visible.
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord("open-0123456789abcdef01234567", headSHA, 306)
	builder := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	item, ok := findMissedItem(comparison, "coderabbit-306")
	if !ok {
		t.Fatal("candidate missing")
	}
	entry, err := builder.buildExportEntry(record, item, "seed")
	if err != nil {
		t.Fatal(err)
	}
	if err := datasetStore.Put(entry); err != nil {
		t.Fatal(err)
	}
	if got := svc.visibleExportedEntryID(entry.ID, false, true, false, true); got != "" {
		t.Fatalf("existing entry visible after failed durability sync: %q", got)
	}
	// The seeded entry is a candidate: pending markers stay hidden
	// until the entry is confirmed, then become visible when durable.
	if got := svc.visibleExportedEntryID(entry.ID, true, true, false, false); got != "" {
		t.Fatalf("pending candidate entry displayed as exported: %q", got)
	}
	if got := svc.visibleExportedEntryID(entry.ID, true, true, false, true); got != entry.ID {
		t.Fatalf("durable confirmed entry hidden: %q", got)
	}
}

func TestMissedPendingMarkerNotCarriedAcrossRevisions(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, missedDir := setupMissedExportHandler(t, datasetDir, nil)
	jobID := "open-0123456789abcdef01234567"
	headSHA := strings.Repeat("1", 40)
	record := missedExportTestRecord(jobID, headSHA, 307)
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), record); err != nil {
		t.Fatal(err)
	}
	// A pending export marker (entry never created) tied to revision 1.
	store, err := newMissedStore(missedDir)
	if err != nil {
		t.Fatal(err)
	}
	pr := 58
	key := missedStoreKey("org/repo", &pr, jobID)
	revision1 := missedRecordingRevision(record)
	if err := store.update(key, func(items map[string]missedAdjudication) {
		items[missedAdjudicationKey("coderabbit-307", revision1)] = missedAdjudication{
			ItemID: "coderabbit-307", Status: missedStatusConfirmed, UpdatedBy: "owner-1", UpdatedAt: time.Now().UTC(),
			ExportedEntryID: "vb-pending0000000000", ExportSourceJobID: jobID, Revision: revision1,
		}
	}); err != nil {
		t.Fatal(err)
	}
	// Refresh the recording to new evidence and confirm that instead.
	refreshed := record
	refreshed.Findings = []ReviewFinding{{Severity: "low", File: "other.go", Line: 1, Title: "unrelated finding elsewhere", Validated: true}}
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobID+".json"), refreshed); err != nil {
		t.Fatal(err)
	}
	comparison := missedComparisonViaHandler(t, do, jobID)
	revision2 := comparison.RecordingRevision
	if revision2 == revision1 {
		t.Fatal("refresh did not change the revision")
	}
	confirmBody := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobID, revision2)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-307/adjudicate", "owner-token", openReviewTenant, confirmBody); rec.Code != http.StatusOK {
		t.Fatalf("confirm new evidence = %d: %s", rec.Code, rec.Body.String())
	}
	exportBody := fmt.Sprintf(`{"job_id":"%s","recording_revision":"%s"}`, jobID, revision2)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-307/export", "owner-token", openReviewTenant, exportBody); rec.Code != http.StatusCreated {
		t.Fatalf("export new evidence past obsolete pending marker = %d, want 201: %s", rec.Code, rec.Body.String())
	}
}

func TestMissedOlderRecordingDecisionDoesNotOverwriteNewer(t *testing.T) {
	datasetDir := t.TempDir()
	do, recordingDir, _ := setupMissedExportHandler(t, datasetDir, nil)
	jobA := "open-" + strings.Repeat("a", 24)
	jobB := "open-" + strings.Repeat("b", 24)
	headSHA := strings.Repeat("1", 40)
	recordA := missedExportTestRecord(jobA, headSHA, 308)
	recordB := missedExportTestRecord(jobB, headSHA, 308)
	recordB.Findings = []ReviewFinding{{Severity: "low", File: "other.go", Line: 1, Title: "unrelated finding elsewhere", Validated: true}}
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobA+".json"), recordA); err != nil {
		t.Fatal(err)
	}
	if err := writeOpenRecordingAtomic(filepath.Join(recordingDir, jobB+".json"), recordB); err != nil {
		t.Fatal(err)
	}
	revisionA := missedRecordingRevision(recordA)
	revisionB := missedRecordingRevision(recordB)
	if revisionA == revisionB {
		t.Fatal("job evidence revisions unexpectedly equal")
	}
	confirmB := fmt.Sprintf(`{"job_id":"%s","status":"confirmed","recording_revision":"%s"}`, jobB, revisionB)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-308/adjudicate", "owner-token", openReviewTenant, confirmB); rec.Code != http.StatusOK {
		t.Fatalf("confirm via newer job B = %d: %s", rec.Code, rec.Body.String())
	}
	rejectA := fmt.Sprintf(`{"job_id":"%s","status":"false_positive","recording_revision":"%s"}`, jobA, revisionA)
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-308/adjudicate", "owner-token", openReviewTenant, rejectA); rec.Code != http.StatusOK {
		t.Fatalf("reject via older job A = %d: %s", rec.Code, rec.Body.String())
	}
	comparisonB := missedComparisonViaHandler(t, do, jobB)
	if item, ok := findMissedItem(comparisonB, "coderabbit-308"); !ok || item.Status != missedStatusConfirmed {
		t.Fatalf("older job decision overwrote newer evidence decision: %#v ok=%v", item, ok)
	}
	comparisonA := missedComparisonViaHandler(t, do, jobA)
	if item, ok := findMissedItem(comparisonA, "coderabbit-308"); !ok || item.Status != missedStatusFalsePositive {
		t.Fatalf("older job decision not visible on its own evidence: %#v ok=%v", item, ok)
	}
}

// --- Regression: chunked findings are already in Git coordinates ---

func TestRecordedChunkedFindingsAreNotReconverted(t *testing.T) {
	// Chunked jobs store findings whose lines the chunk aggregator already
	// remapped to original-file lines. The recording below carries such a
	// finding on a file whose content contains U+2028: converting it again
	// with gitNumberedFindings would walk the splitlines numbering and move
	// line 3 to line 2. Stored chunk coverage marks the coordinate system,
	// so the conversion must be skipped.
	head := strings.Repeat("c", 40)
	pr := 7
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567",
		Status: StateCompleted, Repository: "org/repo", PullRequest: &pr,
		CommitSHA: head, ModelStatus: "reviewed",
		Contents:        []ReviewContentItem{{Path: "main.go", Content: "alpha\nbeta\u2028BETA\ngamma\n"}},
		Findings:        []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}},
		Coverage:        &openReviewCoverage{ChunksTotal: 2, ChunksReviewed: 2, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
	}
	// Sanity: the legacy conversion WOULD move the line, so this test
	// fails on the old behavior.
	converted := gitNumberedFindings(record.Findings, record.Contents)
	if converted[0].Line == 3 {
		t.Fatal("fixture premise broken: the legacy conversion does not move this line")
	}
	got := recordedFindingsForComparison(record)
	if len(got) != 1 || got[0].Line != 3 {
		t.Fatalf("chunked finding reconverted: %+v; want line 3 untouched", got)
	}
	// The matcher sees the untouched line: a comment on line 3 with similar
	// text is covered by the finding.
	covered, ambiguous := missedCoverage(record, openComparatorComment{ID: 5, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: head}, "coderabbit-5")
	if !covered || ambiguous {
		t.Fatalf("coverage = %t/%t; want the line-3 comment covered by the recorded finding", covered, ambiguous)
	}
}

// --- Regression: failed chunks make export uncertifiable ---

func TestMissedExportRefusedWhenChunkCoverageIncomplete(t *testing.T) {
	// When some chunks failed, the archived excerpts still hold the full
	// admitted text, but the model never reviewed the failed chunks' lines.
	// A comparator comment on such a line must not be exported as a
	// confirmed false negative, and the comparison must not be labelled
	// complete. Complete coverage keeps exporting.
	headSHA := strings.Repeat("d", 40)
	svc := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	baseRecord := func(coverage *openReviewCoverage) openReviewRecording {
		pr := 58
		return openReviewRecording{
			Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
			Repository: "org/repo", PullRequest: &pr, CommitSHA: headSHA, ModelStatus: "reviewed",
			Contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}},
			Findings: []ReviewFinding{},
			Coverage: coverage,
			ComparatorComments: []openComparatorComment{
				{ID: 31, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
			},
			ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
		}
	}
	complete := &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 3, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}}
	partial := &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 2, ChunksFailed: 1, FilesTotal: 1, FilesReviewed: 1, Complete: false, FailedChunks: []int{1}}

	// The comment under test, in its raw recorded form.
	rawComment := openComparatorComment{ID: 31, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA}

	// Complete coverage still exports and reads as a complete comparison.
	completeRecord := baseRecord(complete)
	comparison := buildMissedComparison(completeRecord, completeRecord.Findings, nil, time.Now().UTC())
	if !comparison.Complete {
		t.Fatalf("complete-coverage comparison = %#v; want complete", comparison)
	}
	item, ok := findMissedItem(comparison, "coderabbit-31")
	if !ok {
		t.Fatalf("candidate missing: %#v", comparison.Items)
	}
	if _, err := svc.buildExportEntry(completeRecord, item, "owner-1"); err != nil {
		t.Fatalf("complete-coverage export rejected: %v", err)
	}
	if reason := missedExportBlockReason(completeRecord, rawComment, item.ID); reason != "" {
		t.Fatalf("complete-coverage export blocked: %s", reason)
	}

	// Partial coverage: the comment sits on a line inside the archived
	// excerpt, but that line may belong to the failed chunk.
	partialRecord := baseRecord(partial)
	comparison = buildMissedComparison(partialRecord, partialRecord.Findings, nil, time.Now().UTC())
	if comparison.Complete {
		t.Fatalf("partial-coverage comparison marked complete: %#v", comparison)
	}
	item, ok = findMissedItem(comparison, "coderabbit-31")
	if !ok {
		t.Fatalf("candidate missing: %#v", comparison.Items)
	}
	if _, err := svc.buildExportEntry(partialRecord, item, "owner-1"); err == nil || !strings.Contains(err.Error(), "chunk coverage incomplete") {
		t.Fatalf("partial-coverage export err = %v; want refusal", err)
	}
	if reason := missedExportBlockReason(partialRecord, rawComment, item.ID); reason != "Chunk coverage was incomplete" {
		t.Fatalf("partial-coverage block reason = %q; want the coverage reason", reason)
	}
}

// --- Regression: a chunked recording without stored coverage proves nothing ---

func TestChunkedRecordingWithoutCoverageStaysPartialAndUncertifiable(t *testing.T) {
	// A chunked recording whose stored coverage was lost (archive trim,
	// legacy writer) cannot prove completeness: its findings must not be
	// re-converted (they are already in Git coordinates), the comparison
	// must stay incomplete, and a candidate on a recorded line must not
	// export as a certified false negative.
	headSHA := strings.Repeat("e", 40)
	svc := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	pr := 59
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
		Repository: "org/repo", PullRequest: &pr, CommitSHA: headSHA, ModelStatus: "reviewed",
		Chunked:  true,
		Contents: []ReviewContentItem{{Path: "main.go", Content: "alpha\nbeta\u2028BETA\ngamma\n"}},
		Findings: []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}},
		ComparatorComments: []openComparatorComment{
			{ID: 41, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
		},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
	}
	// Sanity: the legacy conversion WOULD move the line, so this test
	// fails if the Chunked marker stops marking the coordinate system.
	converted := gitNumberedFindings(record.Findings, record.Contents)
	if converted[0].Line == 3 {
		t.Fatal("fixture premise broken: the legacy conversion does not move this line")
	}
	findings := recordedFindingsForComparison(record)
	if len(findings) != 1 || findings[0].Line != 3 {
		t.Fatalf("chunked-without-coverage findings reconverted: %+v; want line 3 untouched", findings)
	}
	comparison := buildMissedComparison(record, findings, nil, time.Now().UTC())
	if comparison.Complete {
		t.Fatalf("comparison of a chunked recording without coverage marked complete: %#v", comparison)
	}
	item, ok := findMissedItem(comparison, "matched-coderabbit-41")
	if !ok {
		t.Fatalf("candidate missing: %#v", comparison.Items)
	}
	if _, err := svc.buildExportEntry(record, item, "owner-1"); err == nil || !strings.Contains(err.Error(), "no stored coverage") {
		t.Fatalf("export err = %v; want refusal for the missing coverage", err)
	}
	if reason := missedExportBlockReason(record, record.ComparatorComments[0], item.ID); reason != "Chunked review has no stored coverage" {
		t.Fatalf("block reason = %q; want the missing-coverage reason", reason)
	}
}

// --- Regression: the recording revision stays stable without coverage ---

func TestMissedRecordingRevisionStableWithoutCoverage(t *testing.T) {
	// A recording without stored coverage and without unmappable-line
	// markers hashes exactly as it did before those fields existed, so
	// its revision stays stable across the upgrade: an empty marker list
	// must not change the hash, while real coverage or real markers must.
	base := missedExportTestRecord("open-0123456789abcdef01234567", strings.Repeat("2", 40), 301)
	base.Findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "unchecked error ignored", Validated: true}}
	base.Coverage = nil
	base.UnmappableFindings = nil
	baseline := missedRecordingRevision(base)

	emptyMarkers := base
	emptyMarkers.UnmappableFindings = []int{}
	if missedRecordingRevision(emptyMarkers) != baseline {
		t.Fatal("an empty unmappable-marker list changed the recording revision")
	}

	covered := base
	covered.Coverage = &openReviewCoverage{ChunksTotal: 1, ChunksReviewed: 1, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}}
	if missedRecordingRevision(covered) == baseline {
		t.Fatal("adding stored coverage did not change the recording revision")
	}

	marked := base
	marked.UnmappableFindings = []int{0}
	if missedRecordingRevision(marked) == baseline {
		t.Fatal("unmappable-line markers did not change the recording revision")
	}
}

// --- Regression: admission truncation keeps the comparison partial ---

func TestMissedExportRefusedWhenAdmissionTruncated(t *testing.T) {
	// Recordings written before the stored coverage was corrected keep
	// Complete: true on a truncated input, so the comparison and both
	// export gates must refuse through the admission flag itself.
	headSHA := strings.Repeat("d", 40)
	svc := &missedService{clock: func() time.Time { return time.Now().UTC() }}
	pr := 58
	truncated := true
	record := openReviewRecording{
		Version: openRecordingVersion, JobID: "open-0123456789abcdef01234567", Status: StateCompleted,
		Repository: "org/repo", PullRequest: &pr, CommitSHA: headSHA, ModelStatus: "reviewed",
		Contents:           []ReviewContentItem{{Path: "main.go", Content: "package main\n\nfunc main() {}\n"}},
		Findings:           []ReviewFinding{},
		Coverage:           &openReviewCoverage{ChunksTotal: 3, ChunksReviewed: 3, ChunksFailed: 0, FilesTotal: 1, FilesReviewed: 1, Complete: true, FailedChunks: []int{}},
		AdmissionTruncated: &truncated,
		ComparatorComments: []openComparatorComment{
			{ID: 31, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA},
		},
		ComparatorFetch: openComparatorFetch{Status: comparatorFetchSuccess},
	}
	comparison := buildMissedComparison(record, record.Findings, nil, time.Now().UTC())
	if comparison.Complete {
		t.Fatalf("truncated-admission comparison marked complete: %#v", comparison)
	}
	item, ok := findMissedItem(comparison, "coderabbit-31")
	if !ok {
		t.Fatalf("candidate missing: %#v", comparison.Items)
	}
	if _, err := svc.buildExportEntry(record, item, "owner-1"); err == nil || !strings.Contains(err.Error(), "chunk coverage incomplete") {
		t.Fatalf("truncated-admission export err = %v; want refusal", err)
	}
	rawComment := openComparatorComment{ID: 31, Author: codeRabbitAuthor, Path: "main.go", Line: 3, Side: "RIGHT", Body: "unchecked error ignored", CommitSHA: headSHA}
	if reason := missedExportBlockReason(record, rawComment, item.ID); reason != "Chunk coverage was incomplete" {
		t.Fatalf("truncated-admission block reason = %q; want the coverage reason", reason)
	}
	// Sanity: the same recording without the admission flag still exports,
	// so the flag itself is what blocks, not the shape of the fixture.
	unflagged := record
	unflagged.AdmissionTruncated = nil
	if _, err := svc.buildExportEntry(unflagged, item, "owner-1"); err != nil {
		t.Fatalf("unflagged recording export rejected: %v", err)
	}
}
