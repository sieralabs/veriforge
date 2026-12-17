package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenReviewStatusDeniesAnonymousReadsOfPrivateJobs(t *testing.T) {
	orch := NewOrchestrator(RetryPolicy{})
	recorder, err := newOpenReviewRecorder(recordingsTempDir(t), nil)
	if err != nil {
		t.Fatalf("newOpenReviewRecorder: %v", err)
	}
	t.Cleanup(recorder.close)
	svc := &openReviewService{
		orchestrator: orch,
		recorder:     recorder,
	}

	input := openReviewInput{
		private:    true,
		repository: "acme/private-repo",
		commitSHA:  strings.Repeat("a", 40),
		mode:       "review",
		contents: []ReviewContentItem{{
			Path:    "secret.go",
			Content: "package secret\n",
		}},
		files:    []string{"secret.go"},
		identity: "private-pull\x00acme/private-repo\x001\x00" + strings.Repeat("a", 40) + "\x00hash",
	}
	job, key := openJobFor(input)
	meta := openReviewJobMetadata{Private: true}
	res, admittedJob, _, _, err := orch.SubmitOwnedDeterministicWithWaitPinSnapshot(job, key, openReviewTenant, meta)
	if err != nil {
		t.Fatalf("submit private job: %v", err)
	}
	orch.unpinJobForWait(scopedJobID(job.JobID, openReviewTenant))
	recorder.recordSubmission(input, admittedJob, res)

	// Mark completed with a finding in the recording as well.
	completed := ReviewResult{
		JobID:       job.JobID,
		Status:      StateCompleted,
		ModelStatus: "reviewed",
		Findings:    []ReviewFinding{{Severity: "high", File: "secret.go", Line: 1, Title: "private finding", Validated: true}},
	}
	recorder.recordSubmission(input, admittedJob, completed)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/open/reviews/{job_id}", svc.statusHandler())

	// 1. Live private job must return 404 to anonymous readers.
	req := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+job.JobID, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("live private job status = %d, body = %s; want 404", rec.Code, rec.Body.String())
	}

	// 2. Archived-only private recording (after eviction from orchestrator) must also return 404.
	svcArchived := &openReviewService{
		orchestrator: NewOrchestrator(RetryPolicy{}),
		recorder:     recorder,
	}
	muxArchived := http.NewServeMux()
	muxArchived.HandleFunc("GET /v1/open/reviews/{job_id}", svcArchived.statusHandler())
	req2 := httptest.NewRequest(http.MethodGet, "/v1/open/reviews/"+job.JobID, nil)
	rec2 := httptest.NewRecorder()
	muxArchived.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("archived private recording status = %d, body = %s; want 404", rec2.Code, rec2.Body.String())
	}
}

func TestPullRequestPreparationEnforcesSharedDownloadBudgetAcrossRejectedFiles(t *testing.T) {
	headSHA := strings.Repeat("b", 40)
	// Build a diff with 40 rename-only entries (no hunks, so no diff fallback).
	var diffBuilder strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&diffBuilder, "diff --git a/old_%d.txt b/new_%d.txt\nrename from old_%d.txt\nrename to new_%d.txt\n", i, i, i, i)
	}
	diffText := diffBuilder.String()

	var rawFetches atomic.Int64
	oversizedChunk := strings.Repeat("x", 2*1024*1024)
	client := newGitHubOpenClient()
	client.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(req.URL.Path, "info/refs"):
			body := fmt.Sprintf("003f%s refs/pull/7/head\n0000", headSHA)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		case strings.HasSuffix(req.URL.Path, ".diff"):
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(diffText)), Header: make(http.Header)}, nil
		default:
			rawFetches.Add(1)
			// Return oversized body that exceeds the shared raw download budget.
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(oversizedChunk)), Header: make(http.Header)}, nil
		}
	})

	input, consistent, err := client.inputFromPullRequestAtStableHead(context.Background(), openPullRequest{Owner: "acme", Repo: "demo", Number: 7}, "review")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !consistent {
		t.Fatalf("expected consistent head")
	}
	if !input.truncated {
		t.Fatalf("expected truncated=true once download budget exhausted")
	}
	if got := rawFetches.Load(); got > 5 {
		t.Fatalf("expected shared download budget to stop oversized fetches early, got %d fetches", got)
	}
}
