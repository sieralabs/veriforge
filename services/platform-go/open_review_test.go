package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "reserved") {
		t.Fatalf("missing reserved-prefix error: %s", rec.Body.String())
	}
}

func TestOpenReviewDiffRequiresNoCredentials(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "10")
	body := fmt.Sprintf(`{"diff":%q,"wait":false}`, openTestDiff)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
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
			newHandler().ServeHTTP(rec, req)
			assertErrorResponse(t, rec, http.StatusBadRequest)
		})
	}
}

func TestOpenClientIPResistsDirectSpoofingAndSupportsTrustedProxyCount(t *testing.T) {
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
}

func TestOpenReviewRateLimitIsPerIP(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "2")
	t.Setenv("VERIFORGE_OPEN_RATE_WINDOW", "1m")
	handler := newHandler()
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
	result, duplicate, err := orchestrator.SubmitOwnedDeterministic(reFetched, "open:test", openReviewTenant)
	if err != nil || !duplicate || result.JobID != job.JobID {
		t.Fatalf("deterministic replay duplicate=%v result=%#v err=%v", duplicate, result, err)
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
	limiter.requests["192.0.2.99"] = []time.Time{now.Add(-2 * time.Minute)}
	limiter.requests["192.0.2.1"] = []time.Time{now}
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
