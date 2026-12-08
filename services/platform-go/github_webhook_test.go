package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const webhookSecret = "test-webhook-secret"

type webhookSubmitterFunc func(ReviewJob, string) (ReviewResult, bool, error)

func (f webhookSubmitterFunc) SubmitOwned(job ReviewJob, key, _ string) (ReviewResult, bool, error) {
	return f(job, key)
}

func nativeWebhookRequest(t *testing.T, event, delivery, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write([]byte(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

func signedWebhookRequest(t *testing.T, event, delivery string, at time.Time, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(body))
	timestamp := strconvFormatInt(at.Unix())
	req.Header.Set("X-Veriforge-Timestamp", timestamp)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write([]byte(body + "\n" + timestamp + "\n" + delivery + "\n" + event))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

func strconvFormatInt(value int64) string {
	return strconv.FormatInt(value, 10)
}

func testWebhookHandler(now time.Time) http.Handler {
	return githubWebhookHandlerWith(NewOrchestrator(RetryPolicy{}), GitHubWebhookConfig{
		Secret: []byte(webhookSecret), Clock: func() time.Time { return now },
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github",
	})
}

const pullRequestPayload = `{"repository":{"full_name":"org/repo"},"sender":{"login":"bot"},"action":"opened","pull_request":{"number":7,"head":{"sha":"abcdef1234567"}},"unrelated":{"accepted":true}}`

func TestGitHubWebhookMapsPullRequestAndIsIdempotent(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	handler := testWebhookHandler(now)
	first := nativeWebhookRequest(t, "pull_request", "delivery-1", pullRequestPayload)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, first)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, body = %s", rec.Code, rec.Body.String())
	}
	second := nativeWebhookRequest(t, "pull_request", "delivery-redelivered", pullRequestPayload)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, second)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubWebhookRejectsSecurityFailuresAndPermissionDenials(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tests := []struct {
		name   string
		mutate func(*http.Request)
		want   int
	}{
		{"bad signature", func(req *http.Request) { req.Header.Set("X-Hub-Signature-256", "sha256=00") }, http.StatusUnauthorized},
		{"missing timestamp uses native GitHub verification", func(req *http.Request) { req.Header.Del("X-Veriforge-Timestamp") }, http.StatusAccepted},
		{"unsigned delivery metadata is not replay identity", func(req *http.Request) { req.Header.Set("X-GitHub-Delivery", "delivery-tampered") }, http.StatusAccepted},
		{"missing delivery", func(req *http.Request) { req.Header.Del("X-GitHub-Delivery") }, http.StatusBadRequest},
		{"forbidden repository", func(req *http.Request) {}, http.StatusAccepted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := nativeWebhookRequest(t, "pull_request", "delivery-security", pullRequestPayload)
			tc.mutate(req)
			rec := httptest.NewRecorder()
			testWebhookHandler(now).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, body = %s; want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
	badRepo := strings.Replace(pullRequestPayload, "org/repo", "org/other", 1)
	req := nativeWebhookRequest(t, "pull_request", "delivery-forbidden", badRepo)
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubWebhookRejectsUnsupportedAndOversizedEvents(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	unsupported := nativeWebhookRequest(t, "push", "delivery-push", `{"repository":{"full_name":"org/repo"}}`)
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, unsupported)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported status = %d", rec.Code)
	}
	oversized := nativeWebhookRequest(t, "pull_request", "delivery-large", strings.Repeat("x", 1<<20+1))
	rec = httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, oversized)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d", rec.Code)
	}
}

func TestGitHubWebhookMapsCheckRunRerequest(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	body := `{"repository":{"full_name":"org/repo"},"action":"rerequested","check_run":{"id":42,"name":"verify","head_sha":"abcdef1234567","pull_requests":[{"number":9}]}}`
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, nativeWebhookRequest(t, "check_run", "delivery-check", body))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubWebhookReturns503WhenQueueSubmissionFails(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var submitted ReviewJob
	var submittedKey string
	handler := githubWebhookHandlerWith(webhookSubmitterFunc(func(job ReviewJob, key string) (ReviewResult, bool, error) {
		submitted = job
		submittedKey = key
		return ReviewResult{}, false, errors.New("queue unavailable")
	}), GitHubWebhookConfig{
		Secret: []byte(webhookSecret), Clock: func() time.Time { return now },
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github",
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, nativeWebhookRequest(t, "pull_request", "delivery-queue-failure", pullRequestPayload))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("queue failure status = %d, body = %s", rec.Code, rec.Body.String())
	}
	expectedSum := sha256.Sum256([]byte(pullRequestPayload))
	expectedKey := "github:" + hex.EncodeToString(expectedSum[:])
	if submitted.Repository != "org/repo" || submittedKey != expectedKey {
		t.Fatalf("submission = %#v, key = %q", submitted, submittedKey)
	}
}

func TestGitHubWebhookStillAcceptsSignedRelayEnvelope(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, signedWebhookRequest(t, "pull_request", "delivery-envelope", now, pullRequestPayload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("envelope status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
