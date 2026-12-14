package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

// reviewedHead builds an orchestrator holding one completed review for a
// head, mirroring what the worker leaves behind after a real run.
func reviewedHead(t *testing.T, repository, sha string, prNumber int, findings []ReviewFinding, contents []ReviewContentItem) *Orchestrator {
	t.Helper()
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	pr := prNumber
	job := ReviewJob{JobID: "github:pull_request:delivery-1", Repository: repository, CommitSHA: sha, Mode: "review", PullRequest: &pr, Contents: contents}
	if _, _, err := o.Submit(job, "key-1"); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("job not claimed")
	}
	if err := o.completeClaimed(claimed, findings, "reviewed"); err != nil {
		t.Fatal(err)
	}
	return o
}

func newTestRecorder(t *testing.T, o *Orchestrator) (*evalRecorder, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := eval.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	authors := map[string]bool{"coderabbitai[bot]": true, "devin-ai-integration[bot]": true}
	return &evalRecorder{store: store, orchestrator: o, authors: authors, clock: func() time.Time {
		return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	}}, dir
}

func signedCommentRequest(t *testing.T, event, delivery, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write([]byte(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

const reviewCommentPayload = `{"repository":{"full_name":"org/repo"},"action":"created","pull_request":{"number":7,"head":{"sha":"abcdef1234567"}},"comment":{"id":9101,"path":"tool/main.go","line":3,"diff_hunk":"@@ -1,3 +1,3 @@\n func dummy() {\n-  os.Chdir(name)\n+  if err := os.Chdir(name); err != nil {\n","body":"The Chdir error is unchecked, so a missing directory is silently ignored.","user":{"login":"coderabbitai[bot]"}}}`

func commentWebhookHandler(t *testing.T, o *Orchestrator, recorder *evalRecorder) http.Handler {
	t.Helper()
	return githubWebhookHandlerWith(o, GitHubWebhookConfig{
		Secret:       []byte(webhookSecret),
		AllowedRepos: map[string]bool{"org/repo": true},
		TenantID:     "tenant-github",
		Recorder:     recorder,
	})
}

func TestWebhookRecordsComparatorCommentOnReviewedHead(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, datasetDir := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-comment-1", reviewCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	id := response["id"]
	if !strings.HasPrefix(id, "vb-") {
		t.Fatalf("recorded id = %q", id)
	}
	entry, err := recorder.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Status != eval.StatusCandidate || entry.Purpose != eval.PurposeTag {
		t.Fatalf("entry status/purpose = %q/%q", entry.Status, entry.Purpose)
	}
	if entry.Kind != eval.KindFalseNegative || entry.Origin != "webhook" {
		t.Fatalf("entry kind/origin = %q/%q", entry.Kind, entry.Origin)
	}
	if entry.Language != "Go" || entry.DefectPattern != "unchecked-error" {
		t.Fatalf("entry language/pattern = %q/%q", entry.Language, entry.DefectPattern)
	}
	if entry.CommitSHA != "abcdef1234567" || entry.PRNumber == nil || *entry.PRNumber != 7 {
		t.Fatalf("entry head/pr = %q/%v", entry.CommitSHA, entry.PRNumber)
	}
	if entry.ComparatorFinding.Author != "coderabbitai[bot]" || entry.ComparatorFinding.Line != 3 {
		t.Fatalf("comparator finding = %#v", entry.ComparatorFinding)
	}
	if entry.FileContext.Path != "tool/main.go" || !strings.Contains(entry.FileContext.Excerpt, "os.Chdir") {
		t.Fatalf("file context = %#v", entry.FileContext)
	}
	if entry.VeriforgeReport.Reference != "github:pull_request:delivery-1" || len(entry.VeriforgeReport.Findings) != 0 {
		t.Fatalf("veriforge report = %#v", entry.VeriforgeReport)
	}
	// The file lives in the configured dataset directory only.
	if _, err := os.Stat(filepath.Join(datasetDir, id+".json")); err != nil {
		t.Fatalf("entry file not written to dataset dir: %v", err)
	}

	// A redelivery of the same comment must not create a duplicate entry.
	replay := httptest.NewRecorder()
	handler.ServeHTTP(replay, signedCommentRequest(t, "pull_request_review_comment", "delivery-comment-1-redelivered", reviewCommentPayload))
	if replay.Code != http.StatusOK {
		t.Fatalf("redelivery status = %d, body = %s", replay.Code, replay.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries after redelivery = %d; want 1", len(listing.Entries))
	}
}

func TestWebhookCommentRecordingGates(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 3, Title: "ignored error"}

	tests := []struct {
		name     string
		body     string
		event    string
		findings []ReviewFinding
	}{
		{
			name:     "no report for head",
			body:     strings.Replace(reviewCommentPayload, "abcdef1234567", "000000abcdef1", 1),
			findings: nil,
		}, {
			name:     "pipeline already reported at this location",
			body:     reviewCommentPayload,
			findings: []ReviewFinding{finding},
		},
		{
			name: "comment author not a comparator",
			body: strings.Replace(reviewCommentPayload, "coderabbitai[bot]", "someone[bot]", 1),
		},
		{
			name:  "unsupported comment file language",
			event: "pull_request_review_comment",
			body:  strings.Replace(reviewCommentPayload, "tool/main.go", "docs/README.md", 1),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := reviewedHead(t, "org/repo", "abcdef1234567", 7, tc.findings, contents)
			recorder, _ := newTestRecorder(t, o)
			handler := commentWebhookHandler(t, o, recorder)
			event := tc.event
			if event == "" {
				event = "pull_request_review_comment"
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, signedCommentRequest(t, event, "delivery-"+tc.name, tc.body))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "\"recorded\"") {
				t.Fatalf("comment should have been ignored: %s", rec.Body.String())
			}
			listing, err := recorder.store.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(listing.Entries) != 0 {
				t.Fatalf("entries = %d; want 0", len(listing.Entries))
			}
		})
	}
}

const issueCommentPayload = `{"repository":{"full_name":"org/repo"},"action":"created","issue":{"number":7,"pull_request":{"url":"https://api.github.com/repos/org/repo/pulls/7"}},"comment":{"id":9202,"body":"The run ignores invalid JSON input and crashes with a traceback instead of a clean error.","user":{"login":"devin-ai-integration[bot]"}}}`

func TestWebhookRecordsIssueCommentOnReviewedPRWithoutFindings(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "issue_comment", "delivery-issue-1", issueCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d; want 1", len(listing.Entries))
	}
	entry := listing.Entries[0]
	if entry.CommitSHA != "abcdef1234567" || entry.Language != "Go" {
		t.Fatalf("entry = %#v", entry)
	}
	if entry.DefectPattern != "empty-input-crash" {
		t.Fatalf("pattern = %q", entry.DefectPattern)
	}
	if entry.FileContext.Path != "" || entry.DiffHunk != "" {
		t.Fatalf("location should be unknown: %#v", entry.FileContext)
	}
	if entry.Note == "" {
		t.Fatal("expected a location-unknown note")
	}
}

func TestWebhookIgnoresIssueCommentWhenReportHasFindings(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	findings := []ReviewFinding{{Severity: "medium", File: "tool/main.go", Line: 3, Title: "ignored error"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, findings, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "issue_comment", "delivery-issue-2", issueCommentPayload))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d; want 0", len(listing.Entries))
	}
}

func TestWebhookRecordsComparatorCommentWhenOnlyLowFindings(t *testing.T) {
	// The recall floor makes the pipeline return a low-severity suspicion for
	// any excerpt with logic, and informational findings state nothing. Neither
	// must count as coverage of the comparator's defect, or no comparator
	// comment would ever be recorded.
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	for _, severity := range []string{"low", "info"} {
		findings := []ReviewFinding{{Severity: severity, File: "tool/main.go", Line: 3, Title: "possible ignored error"}}
		o := reviewedHead(t, "org/repo", "abcdef1234567", 7, findings, contents)
		recorder, _ := newTestRecorder(t, o)
		handler := commentWebhookHandler(t, o, recorder)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-comment-"+severity, reviewCommentPayload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		listing, err := recorder.store.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(listing.Entries) != 1 {
			t.Fatalf("entries = %d; want 1 (a %s finding must not suppress a comparator comment)", len(listing.Entries), severity)
		}
	}
}

func TestWebhookRecordsIssueCommentWhenReportHasOnlyLowFindings(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "tool/main.go", Line: 3, Title: "possible ignored error"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, findings, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "issue_comment", "delivery-issue-low", issueCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d; want 1 (low-severity suspicions must not block a location-less comment)", len(listing.Entries))
	}
}

func TestWebhookRejectsCommentEventsWithoutRecorder(t *testing.T) {
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, []ReviewContentItem{{Path: "tool/main.go", Content: "x"}})
	handler := githubWebhookHandlerWith(o, GitHubWebhookConfig{
		Secret:       []byte(webhookSecret),
		AllowedRepos: map[string]bool{"org/repo": true},
		TenantID:     "tenant-github",
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-comment-x", reviewCommentPayload))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400 when recording is not configured", rec.Code)
	}
}

func TestWebhookStillVerifiesCommentSignatures(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(reviewCommentPayload))
	req.Header.Set("X-GitHub-Delivery", "delivery-comment-bad")
	req.Header.Set("X-GitHub-Event", "pull_request_review_comment")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(make([]byte, 32)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d; want 401 for a bad signature", rec.Code)
	}
}

func TestWebhookCommentOutsideAllowlistIsForbidden(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := githubWebhookHandlerWith(o, GitHubWebhookConfig{
		Secret:       []byte(webhookSecret),
		AllowedRepos: map[string]bool{"org/other": true},
		TenantID:     "tenant-github",
		Recorder:     recorder,
	})
	body := strings.Replace(reviewCommentPayload, "org/repo", "org/elsewhere", 1)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-comment-forbidden", body))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403 for a repository outside the allowlist", rec.Code)
	}
}

const leftSideCommentPayload = `{"repository":{"full_name":"org/repo"},"action":"created","pull_request":{"number":7,"head":{"sha":"abcdef1234567"}},"comment":{"id":9101,"path":"tool/main.go","line":3,"side":"LEFT","original_side":"LEFT","diff_hunk":"@@ -1,3 +1,3 @@\n func dummy() {\n-  os.Chdir(name)\n+  if err := os.Chdir(name); err != nil {\n","body":"The Chdir error is unchecked, so a missing directory is silently ignored.","user":{"login":"coderabbitai[bot]"}}}`

func TestWebhookSkipsLeftSideComment(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-left-1", leftSideCommentPayload))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d; want 0 (left-side lines cannot be mapped to the reviewed source)", len(listing.Entries))
	}
}

func TestWebhookRecordsExcerptFromDiffHunkWhenJobHasNoContents(t *testing.T) {
	// Native GitHub review jobs carry no contents, so the diff hunk is the
	// only source for a replayable excerpt.
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, nil)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-hunk-1", reviewCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	entry, err := recorder.store.Get(response["id"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(entry.FileContext.Excerpt, "if err := os.Chdir(name)") {
		t.Fatalf("excerpt not reconstructed from the diff hunk: %q", entry.FileContext.Excerpt)
	}
	if entry.FileContext.StartLine != 1 {
		t.Fatalf("start line = %d; want 1 (hunk new-side start)", entry.FileContext.StartLine)
	}
}

const originalCommitCommentPayload = `{"repository":{"full_name":"org/repo"},"action":"created","pull_request":{"number":7,"head":{"sha":"abcdef1234567"}},"comment":{"id":9301,"path":"tool/main.go","line":4,"original_line":3,"commit_id":"abcdef1234567","original_commit_id":"1111111234567","diff_hunk":"@@ -1,3 +1,3 @@\n func dummy() {\n-  os.Chdir(name)\n+  if err := os.Chdir(name); err != nil {\n","body":"The Chdir error is unchecked, so a missing directory is silently ignored.","user":{"login":"coderabbitai[bot]"}}}`

func TestWebhookRecordsCommentOnOriginalCommitWhenHeadMovedOn(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	// The report exists only for the commit the comment was made on; the PR
	// head has already moved to a newer, unreviewed sha.
	o := reviewedHead(t, "org/repo", "1111111234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-original-1", originalCommitCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	entry, err := recorder.store.Get(response["id"])
	if err != nil {
		t.Fatal(err)
	}
	if entry.CommitSHA != "1111111234567" {
		t.Fatalf("entry commit = %q; want the comment's original commit", entry.CommitSHA)
	}
	if entry.ComparatorFinding.Line != 3 {
		t.Fatalf("entry line = %d; want the comment's original line", entry.ComparatorFinding.Line)
	}
}

func TestWebhookIssueCommentRedeliveryAfterLaterHeadStaysOneEntry(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "issue_comment", "delivery-issue-3", issueCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	first, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != 1 {
		t.Fatalf("entries = %d; want 1", len(first.Entries))
	}
	entryID := first.Entries[0].ID

	// A newer head on the same PR also completes a report.
	pr := 7
	job := ReviewJob{JobID: "github:pull_request:delivery-2", Repository: "org/repo", CommitSHA: "bbbbbbb2345678", Mode: "review", PullRequest: &pr, Contents: contents}
	if _, _, err := o.Submit(job, "key-2"); err != nil {
		t.Fatal(err)
	}
	claimed, ok := o.claimNextQueued()
	if !ok {
		t.Fatal("second job not claimed")
	}
	if err := o.completeClaimed(claimed, nil, "reviewed"); err != nil {
		t.Fatal(err)
	}

	// Redelivering the same comment must map to the same entry, not a new
	// candidate against the newer head.
	replay := httptest.NewRecorder()
	handler.ServeHTTP(replay, signedCommentRequest(t, "issue_comment", "delivery-issue-3-redelivered", issueCommentPayload))
	if replay.Code != http.StatusOK {
		t.Fatalf("redelivery status = %d, body = %s", replay.Code, replay.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].ID != entryID {
		t.Fatalf("entries after redelivery = %#v; want the single original entry %s", listing.Entries, entryID)
	}
}

func TestWebhookSkipsCommentWhenAnalysisNeverReviewed(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	tests := []struct {
		name string
		fail func(t *testing.T, o *Orchestrator, claimed claimedJob)
	}{
		{
			name: "analysis failed after retries",
			fail: func(t *testing.T, o *Orchestrator, claimed claimedJob) {
				if err := o.completeClaimed(claimed, nil, "failed"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "job failed",
			fail: func(t *testing.T, o *Orchestrator, claimed claimedJob) {
				if err := o.failClaimed(claimed); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
			pr := 7
			job := ReviewJob{JobID: "github:pull_request:delivery-1", Repository: "org/repo", CommitSHA: "abcdef1234567", Mode: "review", PullRequest: &pr, Contents: contents}
			if _, _, err := o.Submit(job, "key-1"); err != nil {
				t.Fatal(err)
			}
			claimed, ok := o.claimNextQueued()
			if !ok {
				t.Fatal("job not claimed")
			}
			tc.fail(t, o, claimed)

			recorder, _ := newTestRecorder(t, o)
			handler := commentWebhookHandler(t, o, recorder)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-unreviewed-1", reviewCommentPayload))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			listing, err := recorder.store.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(listing.Entries) != 0 {
				t.Fatalf("entries = %d; want 0 (an analysis that never returned a verdict is no false-negative baseline)", len(listing.Entries))
			}
		})
	}
}

func TestWebhookRejectsRecordingWhenDatasetAtCapacity(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	recorder.maxEntries = 1
	if err := recorder.store.Put(cliEntry("vb-capacity-existing")); err != nil {
		t.Fatal(err)
	}
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-capacity-1", reviewCommentPayload))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d; want 1 (the dataset stays capped)", len(listing.Entries))
	}
}

func TestWebhookRecordsWhenDatasetDirectoryDoesNotExistYet(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	// The dataset directory has not been created yet: the first eligible
	// comment must still record instead of failing the capacity count.
	store, err := eval.NewStore(filepath.Join(t.TempDir(), "eval-dataset"))
	if err != nil {
		t.Fatal(err)
	}
	recorder := &evalRecorder{store: store, orchestrator: o, authors: map[string]bool{"coderabbitai[bot]": true}, maxEntries: 1, clock: func() time.Time {
		return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	}}
	handler := commentWebhookHandler(t, o, recorder)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", "delivery-absent-1", reviewCommentPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s; want 202 (an absent dataset directory counts as empty)", rec.Code, rec.Body.String())
	}
	listing, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d; want 1", len(listing.Entries))
	}
}

func TestWebhookConcurrentCommentsRespectDatasetCap(t *testing.T) {
	contents := []ReviewContentItem{{Path: "tool/main.go", Content: "package main\n\nfunc dummy() {\n\tos.Chdir(\"x\")\n}\n"}}
	o := reviewedHead(t, "org/repo", "abcdef1234567", 7, nil, contents)
	recorder, _ := newTestRecorder(t, o)
	recorder.maxEntries = 1
	handler := commentWebhookHandler(t, o, recorder)
	secondCommentPayload := strings.Replace(reviewCommentPayload, `"id":9101`, `"id":9102`, 1)

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, payload := range []string{reviewCommentPayload, secondCommentPayload} {
		wg.Add(1)
		go func(i int, payload string) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, signedCommentRequest(t, "pull_request_review_comment", fmt.Sprintf("delivery-concurrent-%d", i), payload))
			codes[i] = rec.Code
		}(i, payload)
	}
	wg.Wait()
	listing, err := recorder.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d; want 1 (the count-and-create path is serialized, so the cap holds under concurrent deliveries)", len(listing.Entries))
	}
	accepted, atCapacity := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusAccepted:
			accepted++
		case http.StatusServiceUnavailable:
			atCapacity++
		default:
			t.Fatalf("status = %d; want 202 or 503", code)
		}
	}
	if accepted != 1 || atCapacity != 1 {
		t.Fatalf("accepted = %d, at capacity = %d; want 1 and 1", accepted, atCapacity)
	}
}

func TestFindingCoversExactDoesNotUseSuffixForPinnedReports(t *testing.T) {
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 3, Title: "covered"}}
	if findingCoversExact(findings, "cmd/main.go", 3) {
		t.Fatal("exact pinned coverage matched a different file by suffix")
	}
	if findingCoversExact(findings, " main.go", 3) {
		t.Fatal("exact pinned coverage matched a different file after trimming whitespace")
	}
	if !findingCovers(findings, "cmd/main.go", 3) {
		t.Fatal("legacy webhook suffix coverage was not preserved")
	}
}

func TestOpenReviewDerivedAdmissionDoesNotScanAsSequential(t *testing.T) {
	derived := derivedAdmissionID("legacy-fingerprint", 1)
	if got := sequentialLegacyAdmissionUpper(derived, 3); got != 3 {
		t.Fatalf("derived upper = %d; want lifecycle sequential upper 3", got)
	}
	if got := sequentialLegacyAdmissionUpper(derived, 0); got != 0 {
		t.Fatalf("derived-only upper = %d; want zero", got)
	}

	dir := t.TempDir()
	store, err := eval.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &evalRecorder{store: store, authors: map[string]bool{codeRabbitAuthor: true}, clock: func() time.Time {
		return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	}}
	event := githubCommentEvent{Repository: "org/repo", PRNumber: 7, HeadSHA: "abcdef1234567", CommentID: 91, Author: codeRabbitAuthor, Body: "The Chdir error is unchecked.", Path: "main.go", Line: 3, HasLocation: true}
	report := headReport{jobID: "open-same-job", admissionID: derived, repository: "org/repo", commitSHA: "abcdef1234567", status: StateCompleted, modelStatus: "reviewed", contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}}
	outcome := recorder.recordForTenantWithReport(event, openReviewTenant, "open-review", &report)
	if outcome.status != http.StatusAccepted {
		t.Fatalf("outcome = %#v; want accepted derived-admission comment", outcome)
	}
}

func TestOpenReviewLegacyEntriesDedupeAcrossAdmissionIdentities(t *testing.T) {
	for _, legacyAdmission := range []uint64{0, 11} {
		t.Run(fmt.Sprintf("admission-%d", legacyAdmission), func(t *testing.T) {
			dir := t.TempDir()
			store, err := eval.NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			recorder := &evalRecorder{store: store, authors: map[string]bool{codeRabbitAuthor: true}, clock: func() time.Time {
				return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			}}
			event := githubCommentEvent{Repository: "org/repo", PRNumber: 7, HeadSHA: "abcdef1234567", CommentID: 91, Author: codeRabbitAuthor, Body: "The Chdir error is unchecked.", Path: "main.go", Line: 3, DiffHunk: "hunk", HasLocation: true}
			report := headReport{jobID: "open-same-job", admissionID: 12, repository: "org/repo", commitSHA: "abcdef1234567", status: StateCompleted, modelStatus: "reviewed", contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}}
			legacyReport := report
			legacyReport.admissionID = legacyAdmission
			legacyEntry, err := recorder.buildEntry(event, legacyReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
			if err != nil {
				t.Fatal(err)
			}
			legacyEntry.ID = legacyOpenReviewEntryID(event, legacyReport, event.HeadSHA)
			confirmedAt := recorder.clock()
			legacyEntry.Status = eval.StatusConfirmed
			legacyEntry.ConfirmedAt = &confirmedAt
			legacyEntry.ConfirmedBy = "owner"
			if err := store.Put(legacyEntry); err != nil {
				t.Fatal(err)
			}

			outcome := recorder.recordForTenantWithReport(event, openReviewTenant, "open-review", &report)
			if outcome.status != http.StatusOK || outcome.body["reason"] != "entry already recorded" {
				t.Fatalf("outcome = %#v; want existing-entry ignore", outcome)
			}
			listing, err := store.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(listing.Entries) != 1 || listing.Entries[0].ID != legacyEntry.ID {
				t.Fatalf("entries = %#v; want only the legacy entry", listing.Entries)
			}
			if listing.Entries[0].Status != eval.StatusConfirmed || listing.Entries[0].ConfirmedBy != "owner" {
				t.Fatalf("curated entry state changed: %#v", listing.Entries[0])
			}
		})
	}
}

func TestOpenReviewLegacyDedupeUsesLifecycleAdmissionUpperBound(t *testing.T) {
	dir := t.TempDir()
	store, err := eval.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	orchestrator.nextAdmission = 20
	recorder := &evalRecorder{store: store, orchestrator: orchestrator, authors: map[string]bool{codeRabbitAuthor: true}, clock: func() time.Time {
		return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	}}
	event := githubCommentEvent{Repository: "org/repo", PRNumber: 7, HeadSHA: "abcdef1234567", CommentID: 91, Author: codeRabbitAuthor, Body: "The Chdir error is unchecked.", Path: "main.go", Line: 3, HasLocation: true}
	report := headReport{jobID: "open-same-job", admissionID: 12, repository: "org/repo", commitSHA: "abcdef1234567", status: StateCompleted, modelStatus: "reviewed", contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}}
	legacyReport := report
	legacyReport.admissionID = 18
	legacyEntry, err := recorder.buildEntry(event, legacyReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
	if err != nil {
		t.Fatal(err)
	}
	legacyEntry.ID = legacyOpenReviewEntryID(event, legacyReport, event.HeadSHA)
	if err := store.Put(legacyEntry); err != nil {
		t.Fatal(err)
	}
	outcome := recorder.recordForTenantWithReport(event, openReviewTenant, "open-review", &report)
	if outcome.status != http.StatusOK || outcome.body["reason"] != "entry already recorded" {
		t.Fatalf("outcome = %#v; want existing-entry ignore", outcome)
	}
}

func TestOpenReviewIdenticalCommentsWithDistinctIDsBothRecord(t *testing.T) {
	dir := t.TempDir()
	store, err := eval.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &evalRecorder{store: store, authors: map[string]bool{codeRabbitAuthor: true}, clock: func() time.Time {
		return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	}}
	event := githubCommentEvent{Repository: "org/repo", PRNumber: 7, HeadSHA: "abcdef1234567", CommentID: 91, Author: codeRabbitAuthor, Body: "The Chdir error is unchecked.", Path: "main.go", Line: 3, DiffHunk: "hunk", HasLocation: true}
	report := headReport{jobID: "open-same-job", admissionID: 12, repository: "org/repo", commitSHA: "abcdef1234567", status: StateCompleted, modelStatus: "reviewed", contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}}
	first := recorder.recordForTenantWithReport(event, openReviewTenant, "open-review", &report)
	if first.status != http.StatusAccepted {
		t.Fatalf("first outcome = %#v; want accepted", first)
	}
	secondEvent := event
	secondEvent.CommentID = 92
	second := recorder.recordForTenantWithReport(secondEvent, openReviewTenant, "open-review", &report)
	if second.status != http.StatusAccepted {
		t.Fatalf("second outcome = %#v; want accepted for a distinct comment ID", second)
	}
	listing, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 2 || listing.Entries[0].ID == listing.Entries[1].ID {
		t.Fatalf("entries = %#v; want two distinct entries", listing.Entries)
	}
}

func TestOpenReviewEntryIDIncludesReportIdentity(t *testing.T) {
	recorder := &evalRecorder{clock: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }}
	event := githubCommentEvent{Repository: "org/repo", PRNumber: 7, HeadSHA: "abcdef1234567", CommentID: 91, Author: codeRabbitAuthor, Body: "missed defect", Path: "main.go", Line: 1, HasLocation: true}
	base := headReport{repository: "org/repo", commitSHA: "abcdef1234567", status: StateCompleted, contents: []ReviewContentItem{{Path: "main.go", Content: "package main\n"}}}
	firstReport := base
	firstReport.jobID = "open-first"
	secondReport := base
	secondReport.jobID = "open-second"
	firstReport.admissionID = 11
	secondReport.admissionID = 11
	first, err := recorder.buildEntry(event, firstReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
	if err != nil {
		t.Fatal(err)
	}
	second, err := recorder.buildEntry(event, secondReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatalf("distinct open-review reports collided on %s", first.ID)
	}
	retry, err := recorder.buildEntry(event, firstReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
	if err != nil {
		t.Fatal(err)
	}
	if retry.ID != first.ID {
		t.Fatalf("same open-review report is not idempotent: %s != %s", retry.ID, first.ID)
	}
	readmittedReport := firstReport
	readmittedReport.admissionID = 12
	readmitted, err := recorder.buildEntry(event, readmittedReport, event.HeadSHA, event.HeadSHA, "Go", "open-review")
	if err != nil {
		t.Fatal(err)
	}
	if readmitted.ID != first.ID {
		t.Fatalf("resubmission of the same open-review job must dedupe: %s != %s", readmitted.ID, first.ID)
	}
	webhookFirst, err := recorder.buildEntry(event, firstReport, event.HeadSHA, event.HeadSHA, "Go", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	webhookSecond, err := recorder.buildEntry(event, secondReport, event.HeadSHA, event.HeadSHA, "Go", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	if webhookFirst.ID != webhookSecond.ID {
		t.Fatal("webhook redelivery identity no longer stays comment-based")
	}
}
