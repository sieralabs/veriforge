package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
		[]ReviewFinding{{Severity: "high", File: "./cmd//main.go", Line: 10, Title: "unchecked error return value ignored", Validated: true}},
		[]openComparatorComment{{ID: 6, Author: codeRabbitAuthor, Path: "main.go", Line: 11, Body: "The error return value is unchecked and ignored"}},
	)
	if missedClassifications(comparison)[missedMatched] != 1 {
		t.Fatalf("normalized paths did not match: %#v", comparison.Items)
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
	recordingDir := t.TempDir()
	missedDir := t.TempDir()
	datasetDir := t.TempDir()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingDir)
	t.Setenv("VERIFORGE_MISSED_FINDINGS_DIR", missedDir)
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", datasetDir)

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

	confirmBody := `{"job_id":"` + jobID + `","status":"confirmed"}`
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", "", confirmBody); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated adjudicate = %d, want 403", rec.Code)
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-102/adjudicate", "reviewer-token", confirmBody); rec.Code != http.StatusForbidden {
		t.Fatalf("reviewer adjudicate = %d, want 403", rec.Code)
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/export", "owner-token", `{"job_id":"`+jobID+`"}`); rec.Code != http.StatusConflict {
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

	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", "owner-token", `{"job_id":"`+jobID+`"}`)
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
	rec = do(http.MethodPost, "/v1/missed-findings/coderabbit-102/export", "owner-token", `{"job_id":"`+jobID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second export = %d, want 200 already exported", rec.Code)
	}
	if listed, err := store.List(); err != nil || len(listed.Entries) != 1 {
		t.Fatalf("bug bank entries after second export = %d err=%v, want 1", len(listed.Entries), err)
	}

	rejectBody := `{"job_id":"` + jobID + `","status":"false_positive"}`
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/adjudicate", "owner-token", rejectBody); rec.Code != http.StatusOK {
		t.Fatalf("owner reject = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/v1/missed-findings/coderabbit-103/export", "owner-token", `{"job_id":"`+jobID+`"}`); rec.Code != http.StatusConflict {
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
