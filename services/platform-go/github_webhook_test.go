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

func (f webhookSubmitterFunc) SubmitOwnedWithReservation(job ReviewJob, key, tenant string, _ func() bool) (ReviewResult, bool, error) {
	return f.SubmitOwned(job, key, tenant)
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
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github", TrustedRelayFreshness: true,
	})
}

const pullRequestPayload = `{"repository":{"full_name":"org/repo"},"sender":{"login":"bot"},"action":"opened","pull_request":{"number":7,"head":{"sha":"abcdef1234567"}},"unrelated":{"accepted":true}}`

func TestGitHubWebhookMapsPullRequestAndIsIdempotent(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	handler := testWebhookHandler(now)
	first := signedWebhookRequest(t, "pull_request", "delivery-1", now, pullRequestPayload)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, first)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, body = %s", rec.Code, rec.Body.String())
	}
	second := signedWebhookRequest(t, "pull_request", "delivery-1", now, pullRequestPayload)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, second)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func webhookBodyDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func TestGitHubWebhookAcceptsNativeGitHubDelivery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	h := githubWebhookHandlerWith(NewOrchestrator(RetryPolicy{}), GitHubWebhookConfig{Secret: []byte(webhookSecret), Clock: func() time.Time { return now }, AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github"})
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(pullRequestPayload))
	req.Header.Set("X-GitHub-Delivery", "native-delivery")
	req.Header.Set("X-GitHub-Event", "pull_request")
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write([]byte(pullRequestPayload))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("native status = %d, body = %s", rec.Code, rec.Body.String())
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
		{"missing timestamp", func(req *http.Request) { req.Header.Del("X-Veriforge-Timestamp") }, http.StatusUnauthorized},
		{"metadata tampering", func(req *http.Request) { req.Header.Set("X-GitHub-Delivery", "delivery-tampered") }, http.StatusUnauthorized},
		{"missing delivery", func(req *http.Request) { req.Header.Del("X-GitHub-Delivery") }, http.StatusBadRequest},
		{"forbidden repository", func(req *http.Request) {}, http.StatusAccepted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := signedWebhookRequest(t, "pull_request", "delivery-security", now, pullRequestPayload)
			tc.mutate(req)
			rec := httptest.NewRecorder()
			testWebhookHandler(now).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, body = %s; want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
	badRepo := strings.Replace(pullRequestPayload, "org/repo", "org/other", 1)
	req := signedWebhookRequest(t, "pull_request", "delivery-forbidden", now, badRepo)
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubWebhookRejectsUnsupportedAndOversizedEvents(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	unsupported := signedWebhookRequest(t, "push", "delivery-push", now, `{"repository":{"full_name":"org/repo"}}`)
	rec := httptest.NewRecorder()
	testWebhookHandler(now).ServeHTTP(rec, unsupported)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported status = %d", rec.Code)
	}
	oversized := signedWebhookRequest(t, "pull_request", "delivery-large", now, strings.Repeat("x", 1<<20+1))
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
	testWebhookHandler(now).ServeHTTP(rec, signedWebhookRequest(t, "check_run", "delivery-check", now, body))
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
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github", TrustedRelayFreshness: true,
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedWebhookRequest(t, "pull_request", "delivery-queue-failure", now, pullRequestPayload))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("queue failure status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if submitted.Repository != "org/repo" || !strings.HasPrefix(submittedKey, "github:delivery:pull_request:") {
		t.Fatalf("submission = %#v, key = %q", submitted, submittedKey)
	}
}

func TestGitHubWebhookSameBodyDifferentDeliveriesAreDistinct(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	h := githubWebhookHandlerWith(NewOrchestrator(RetryPolicy{}), GitHubWebhookConfig{
		Secret: []byte(webhookSecret), Clock: func() time.Time { return now },
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github", TrustedRelayFreshness: true,
	})
	first := httptest.NewRecorder()
	h.ServeHTTP(first, signedWebhookRequest(t, "pull_request", "delivery-a", now, pullRequestPayload))
	second := httptest.NewRecorder()
	h.ServeHTTP(second, signedWebhookRequest(t, "pull_request", "delivery-b", now, pullRequestPayload))
	if first.Code != http.StatusAccepted || second.Code != http.StatusAccepted {
		t.Fatalf("same-body deliveries = %d and %d; want two admissions", first.Code, second.Code)
	}
}

func TestNativeGitHubWebhookUsesTenantQuota(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{
		Token: "webhook-identity", Principal: Principal{ID: "github", TenantID: "tenant-github", Repository: "org/repo", Role: RoleService},
	}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	h := githubWebhookHandlerWithAuthorizer(NewOrchestrator(RetryPolicy{}), a, GitHubWebhookConfig{
		Secret: []byte(webhookSecret), Clock: func() time.Time { return now },
		AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github",
	})
	native := func(delivery string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", strings.NewReader(pullRequestPayload))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "pull_request")
		mac := hmac.New(sha256.New, []byte(webhookSecret))
		_, _ = mac.Write([]byte(pullRequestPayload))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		return req
	}
	first := httptest.NewRecorder()
	h.ServeHTTP(first, native("native-quota-a"))
	second := httptest.NewRecorder()
	h.ServeHTTP(second, native("native-quota-b"))
	if first.Code != http.StatusAccepted || second.Code != http.StatusOK {
		t.Fatalf("native quota statuses = %d and %d; want 202 then 200 body replay", first.Code, second.Code)
	}
}

func TestWebhookReservationSkipsReviewerIdentity(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "reviewer", Principal: Principal{ID: "reviewer", TenantID: "tenant-github", Repository: "org/repo", Role: RoleReviewer}},
		{Token: "service", Principal: Principal{ID: "service", TenantID: "tenant-github", Repository: "org/repo", Role: RoleService}},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !a.ReserveWebhook("tenant-github", "org/repo") {
		t.Fatal("reviewer-first webhook identity list was rejected despite eligible service identity")
	}
}
