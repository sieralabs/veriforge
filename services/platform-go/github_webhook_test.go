package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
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

func TestGitHubWebhookPopulatesReviewJobContextFiles(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	headSHA := "0123456789abcdef0123456789abcdef01234567"
	prPayload := `{"repository":{"full_name":"org/repo"},"sender":{"login":"alice"},"action":"opened","pull_request":{"number":7,"head":{"sha":"` + headSHA + `"}}}`

	t.Run("attaches full modified and relative-import context with secret masking", func(t *testing.T) {
		files := map[string]string{
			"src/handler.ts": "import { checkAuth } from \"./auth\";\nconst apiKey = \"sk-live-secretvalue1234567890\";\nexport function handle() { return checkAuth(); }\n",
			"src/auth.ts":    "export function checkAuth(): boolean { return true; }\n",
		}
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer gh_webhook_tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/repos/org/repo/pulls/7" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": headSHA},
				})
				return
			}
			if r.URL.Path == "/repos/org/repo/pulls/7/files" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"filename": "src/handler.ts", "status": "modified"},
					{"filename": "src/deleted.ts", "status": "removed"},
				})
				return
			}
			const prefix = "/repos/org/repo/contents/"
			if strings.HasPrefix(r.URL.Path, prefix) {
				if r.URL.Query().Get("ref") != headSHA {
					http.Error(w, "wrong ref", http.StatusBadRequest)
					return
				}
				p := strings.TrimPrefix(r.URL.Path, prefix)
				if content, ok := files[p]; ok {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(encodeGitHubContentsFile(t, p, content))
					return
				}
			}
			http.NotFound(w, r)
		}))
		defer api.Close()

		var submitted ReviewJob
		handler := githubWebhookHandlerWith(webhookSubmitterFunc(func(job ReviewJob, _ string) (ReviewResult, bool, error) {
			submitted = job
			return ReviewResult{JobID: job.JobID, Status: StateQueued}, false, nil
		}), GitHubWebhookConfig{
			Secret:                []byte(webhookSecret),
			Clock:                 func() time.Time { return now },
			AllowedRepos:          map[string]bool{"org/repo": true},
			TenantID:              "tenant-github",
			TrustedRelayFreshness: true,
			ContextFetcher:        newGitHubWebhookContextFetcher(api.URL, "gh_webhook_tok", defaultGitHubContextConfig()),
		})

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedWebhookRequest(t, "pull_request", "delivery-ctx-1", now, prPayload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if len(submitted.ContextFiles) != 2 {
			t.Fatalf("expected 2 ContextFiles on ReviewJob, got %d: %+v", len(submitted.ContextFiles), submitted.ContextFiles)
		}
		if submitted.ContextFiles[0].Path != "src/handler.ts" || submitted.ContextFiles[1].Path != "src/auth.ts" {
			t.Fatalf("unexpected ContextFiles paths: %+v", submitted.ContextFiles)
		}
		if strings.Contains(submitted.ContextFiles[0].Content, "sk-live-secretvalue1234567890") {
			t.Fatalf("secret was not masked in ReviewJob.ContextFiles: %s", submitted.ContextFiles[0].Content)
		}
		if !strings.Contains(submitted.ContextFiles[0].Content, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] in masked context: %s", submitted.ContextFiles[0].Content)
		}
	})

	t.Run("fail-open on GitHub 500 still accepts webhook with empty context", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		}))
		defer api.Close()

		var submitted ReviewJob
		handler := githubWebhookHandlerWith(webhookSubmitterFunc(func(job ReviewJob, _ string) (ReviewResult, bool, error) {
			submitted = job
			return ReviewResult{JobID: job.JobID, Status: StateQueued}, false, nil
		}), GitHubWebhookConfig{
			Secret:                []byte(webhookSecret),
			Clock:                 func() time.Time { return now },
			AllowedRepos:          map[string]bool{"org/repo": true},
			TenantID:              "tenant-github",
			TrustedRelayFreshness: true,
			ContextFetcher:        newGitHubWebhookContextFetcher(api.URL, "gh_webhook_tok", defaultGitHubContextConfig()),
		})

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedWebhookRequest(t, "pull_request", "delivery-ctx-failopen", now, prPayload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202 fail-open, got %d body=%s", rec.Code, rec.Body.String())
		}
		if len(submitted.ContextFiles) != 0 {
			t.Fatalf("expected empty ContextFiles on API failure, got %+v", submitted.ContextFiles)
		}
	})

	t.Run("disabled context flag skips GitHub API calls", func(t *testing.T) {
		var calls atomic.Int32
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.NotFound(w, r)
		}))
		defer api.Close()

		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED", "false")
		cfg := githubContextConfigFromEnv()

		var submitted ReviewJob
		handler := githubWebhookHandlerWith(webhookSubmitterFunc(func(job ReviewJob, _ string) (ReviewResult, bool, error) {
			submitted = job
			return ReviewResult{JobID: job.JobID, Status: StateQueued}, false, nil
		}), GitHubWebhookConfig{
			Secret:                []byte(webhookSecret),
			Clock:                 func() time.Time { return now },
			AllowedRepos:          map[string]bool{"org/repo": true},
			TenantID:              "tenant-github",
			TrustedRelayFreshness: true,
			ContextFetcher:        newGitHubWebhookContextFetcher(api.URL, "gh_webhook_tok", cfg),
		})

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedWebhookRequest(t, "pull_request", "delivery-ctx-disabled", now, prPayload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d body=%s", rec.Code, rec.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 GitHub API calls when disabled, got %d", calls.Load())
		}
		if len(submitted.ContextFiles) != 0 {
			t.Fatalf("expected empty ContextFiles when disabled, got %+v", submitted.ContextFiles)
		}
	})

	t.Run("replayed delivery with failing context fetch returns 200 duplicate not 409", func(t *testing.T) {
		var failUpstream atomic.Bool
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failUpstream.Load() {
				http.Error(w, "upstream down", http.StatusInternalServerError)
				return
			}
			switch r.URL.Path {
			case "/repos/org/repo/pulls/7":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": headSHA},
				})
			case "/repos/org/repo/pulls/7/files":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"filename": "src/handler.ts", "status": "modified"},
				})
			case "/repos/org/repo/contents/src/handler.ts":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(encodeGitHubContentsFile(t, "src/handler.ts", "export const ok = true;\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer api.Close()

		orch := NewOrchestrator(RetryPolicy{})
		handler := githubWebhookHandlerWith(orch, GitHubWebhookConfig{
			Secret:                []byte(webhookSecret),
			Clock:                 func() time.Time { return now },
			AllowedRepos:          map[string]bool{"org/repo": true},
			TenantID:              "tenant-github",
			TrustedRelayFreshness: true,
			ContextFetcher:        newGitHubWebhookContextFetcher(api.URL, "gh_webhook_tok", defaultGitHubContextConfig()),
		})

		first := httptest.NewRecorder()
		handler.ServeHTTP(first, signedWebhookRequest(t, "pull_request", "delivery-replay-ctx", now, prPayload))
		if first.Code != http.StatusAccepted {
			t.Fatalf("first status = %d, body = %s", first.Code, first.Body.String())
		}
		var firstRes ReviewResult
		if err := json.Unmarshal(first.Body.Bytes(), &firstRes); err != nil {
			t.Fatalf("decode first result: %v", err)
		}

		// Simulate upstream failure on replay: must still return 200 with original job, not 409.
		failUpstream.Store(true)
		replay := httptest.NewRecorder()
		handler.ServeHTTP(replay, signedWebhookRequest(t, "pull_request", "delivery-replay-ctx", now, prPayload))
		if replay.Code != http.StatusOK {
			t.Fatalf("replay status = %d, body = %s; want 200", replay.Code, replay.Body.String())
		}
		var replayRes ReviewResult
		if err := json.Unmarshal(replay.Body.Bytes(), &replayRes); err != nil {
			t.Fatalf("decode replay result: %v", err)
		}
		if replayRes.JobID != firstRes.JobID {
			t.Fatalf("replay job_id = %q, want %q", replayRes.JobID, firstRes.JobID)
		}
		stored, ok := orch.job(scopedJobID(firstRes.JobID, "tenant-github"))
		if !ok || len(stored.ContextFiles) != 1 || stored.ContextFiles[0].Path != "src/handler.ts" {
			t.Fatalf("expected original stored job ContextFiles preserved, got ok=%v files=%+v", ok, stored.ContextFiles)
		}
	})
}
