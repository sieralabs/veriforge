package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func generateTestRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return key
}

func encodePKCS1PEM(key *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
}

func encodePKCS8PEM(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	})
}

func signGitHubWebhookBody(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newSignedGitHubAppRequest(event string, secret, body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github-app", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
	}
	if len(secret) > 0 {
		req.Header.Set("X-Hub-Signature-256", signGitHubWebhookBody(secret, body))
	}
	return req
}

func verifyTestRS256JWT(t *testing.T, token string, pub *rsa.PublicKey) (map[string]any, map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode JWT header: %v", err)
	}
	claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode JWT claims: %v", err)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode JWT signature: %v", err)
	}
	signingInput := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(signingInput))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
		t.Fatalf("RS256 signature verification failed: %v", err)
	}
	var header, claims map[string]any
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		t.Fatalf("unmarshal JWT header: %v", err)
	}
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		t.Fatalf("unmarshal JWT claims: %v", err)
	}
	return header, claims
}

func TestGitHubAppMintJWT(t *testing.T) {
	key := generateTestRSAKey(t)
	svc := newGitHubAppService(nil, githubAppConfig{
		AppID:      "123456",
		PrivateKey: key,
		APIBase:    defaultGitHubAppAPIBase,
	})
	now := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC)
	jwtToken, err := svc.mintJWT(now)
	if err != nil {
		t.Fatalf("mintJWT failed: %v", err)
	}
	header, claims := verifyTestRS256JWT(t, jwtToken, &key.PublicKey)
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Fatalf("unexpected JWT header: %+v", header)
	}
	if claims["iss"] != "123456" {
		t.Fatalf("expected iss=123456, got %v", claims["iss"])
	}
	iat := int64(claims["iat"].(float64))
	exp := int64(claims["exp"].(float64))
	if iat != now.Add(-60*time.Second).Unix() {
		t.Fatalf("unexpected iat: got %d want %d", iat, now.Add(-60*time.Second).Unix())
	}
	if exp != now.Add(9*time.Minute).Unix() {
		t.Fatalf("unexpected exp: got %d want %d", exp, now.Add(9*time.Minute).Unix())
	}
}

func TestGitHubAppInstallationTokenCacheAndRefresh(t *testing.T) {
	key := generateTestRSAKey(t)
	current := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC)
	var hits atomic.Int32

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/99/access_tokens" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			http.Error(w, "missing accept", http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-GitHub-Api-Version") != githubAppAPIVersion {
			http.Error(w, "missing api version", http.StatusBadRequest)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		verifyTestRS256JWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey)

		n := hits.Add(1)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      fmt.Sprintf("ghs_token_%d", n),
			"expires_at": current.Add(1 * time.Hour).Format(time.RFC3339),
		})
	}))
	defer api.Close()

	svc := newGitHubAppService(nil, githubAppConfig{
		AppID:      "42",
		PrivateKey: key,
		APIBase:    api.URL,
	})
	svc.now = func() time.Time { return current }

	tok1, err := svc.installationToken(context.Background(), 99)
	if err != nil {
		t.Fatalf("first installationToken failed: %v", err)
	}
	if tok1 != "ghs_token_1" || hits.Load() != 1 {
		t.Fatalf("expected ghs_token_1 with 1 hit, got %q hits=%d", tok1, hits.Load())
	}

	// Second call 10m later: still cached, does not re-hit API.
	current = current.Add(10 * time.Minute)
	tok2, err := svc.installationToken(context.Background(), 99)
	if err != nil {
		t.Fatalf("cached installationToken failed: %v", err)
	}
	if tok2 != "ghs_token_1" || hits.Load() != 1 {
		t.Fatalf("expected cached ghs_token_1 with 1 hit, got %q hits=%d", tok2, hits.Load())
	}

	// Advance to within 5m of expiry (56m after initial mint -> 4m remaining): must refresh.
	current = current.Add(46 * time.Minute)
	tok3, err := svc.installationToken(context.Background(), 99)
	if err != nil {
		t.Fatalf("refreshed installationToken failed: %v", err)
	}
	if tok3 != "ghs_token_2" || hits.Load() != 2 {
		t.Fatalf("expected refreshed ghs_token_2 with 2 hits, got %q hits=%d", tok3, hits.Load())
	}
}

func TestGitHubAppPrivateKeyParsingAndEnvConfig(t *testing.T) {
	rsaKey := generateTestRSAKey(t)
	pkcs1 := encodePKCS1PEM(rsaKey)
	pkcs8 := encodePKCS8PEM(t, rsaKey)

	if parsed, err := parseRSAPrivateKeyPEM(pkcs1); err != nil || parsed.N.Cmp(rsaKey.N) != 0 {
		t.Fatalf("expected PKCS#1 key to parse, got err=%v", err)
	}
	if parsed, err := parseRSAPrivateKeyPEM(pkcs8); err != nil || parsed.N.Cmp(rsaKey.N) != 0 {
		t.Fatalf("expected PKCS#8 key to parse, got err=%v", err)
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}
	if _, err := parseRSAPrivateKeyPEM(encodePKCS8PEM(t, ecKey)); err == nil {
		t.Fatal("expected non-RSA PKCS#8 key to be rejected")
	}
	if _, err := parseRSAPrivateKeyPEM([]byte("not a valid pem key at all")); err == nil {
		t.Fatal("expected garbage key to be rejected")
	}

	// Test env loading from path (PKCS#1).
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "app.pem")
	if err := os.WriteFile(keyFile, pkcs1, 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	t.Setenv("VERIFORGE_GITHUB_APP_ID", "777")
	t.Setenv("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET", "top-secret")
	t.Setenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_PATH", keyFile)
	t.Setenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64", "")
	cfg := githubAppConfigFromEnv()
	if cfg.AppID != "777" || cfg.PrivateKey == nil || string(cfg.WebhookSecret) != "top-secret" {
		t.Fatalf("unexpected env config from key path: appID=%q keyNil=%v", cfg.AppID, cfg.PrivateKey == nil)
	}

	// Test env loading from base64 with line wraps (PKCS#8) and secret fallback.
	wrapped := base64.StdEncoding.EncodeToString(pkcs8)
	wrapped = wrapped[:20] + "\n" + wrapped[20:40] + "\r\n" + wrapped[40:]
	t.Setenv("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET", "")
	t.Setenv("VERIFORGE_GITHUB_WEBHOOK_SECRET", "fallback-secret")
	t.Setenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_PATH", "")
	t.Setenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64", wrapped)
	cfg = githubAppConfigFromEnv()
	if cfg.PrivateKey == nil || string(cfg.WebhookSecret) != "fallback-secret" {
		t.Fatalf("unexpected env config from base64: keyNil=%v secret=%q", cfg.PrivateKey == nil, string(cfg.WebhookSecret))
	}

	// Garbage base64 key must degrade cleanly without panic.
	t.Setenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64", "%%%not-base64%%%")
	cfg = githubAppConfigFromEnv()
	if cfg.PrivateKey != nil {
		t.Fatal("expected nil PrivateKey for garbage base64")
	}

	// API base validation.
	validBases := []string{
		"https://api.github.com",
		"https://api.github.com/",
		"http://127.0.0.1:8080",
		"http://localhost:9000",
		"http://[::1]:8080",
	}
	for _, raw := range validBases {
		if _, err := validateGitHubAppAPIBase(raw); err != nil {
			t.Fatalf("expected valid API base %q, got err=%v", raw, err)
		}
	}
	invalidBases := []string{
		"http://api.github.com",
		"https://user:pass@api.github.com",
		"https://api.github.com?",
		"https://api.github.com?foo=bar",
		"https://api.github.com#frag",
		"https://api.github.com#",
		"ftp://api.github.com",
		"http://169.254.169.254",
	}
	for _, raw := range invalidBases {
		if _, err := validateGitHubAppAPIBase(raw); err == nil {
			t.Fatalf("expected invalid API base %q to fail", raw)
		}
	}
	for _, raw := range validBases {
		if _, err := validatePublicBaseURL(raw); err != nil {
			t.Fatalf("expected valid public base %q, got err=%v", raw, err)
		}
	}
	invalidPublicBases := []string{
		"http://veriforge.sieralabs.com",
		"http://example.com",
		"http://169.254.169.254",
		"https://user:pass@veriforge.sieralabs.com",
		"https://veriforge.sieralabs.com?",
		"https://:443",
		"https://veriforge.sieralabs.com#x",
		"ftp://veriforge.sieralabs.com",
	}
	for _, raw := range invalidPublicBases {
		if _, err := validatePublicBaseURL(raw); err == nil {
			t.Fatalf("expected invalid public base %q to fail", raw)
		}
	}
	t.Setenv("VERIFORGE_PUBLIC_BASE_URL", "http://public.example.com")
	if cfg := githubAppConfigFromEnv(); cfg.PublicBaseURL != defaultGitHubAppPublicBaseURL {
		t.Fatalf("expected non-loopback http public base URL to fall back to default, got %q", cfg.PublicBaseURL)
	}
}

func TestGitHubAppWebhookValidationAndRouting(t *testing.T) {
	secret := []byte("webhook-secret-value")
	key := generateTestRSAKey(t)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	openReviews := newIsolatedOpenReviewService(t, o)
	sha := "0123456789abcdef0123456789abcdef01234567"

	prBody := func(action string, draft bool, senderType, senderLogin string) []byte {
		payload := map[string]any{
			"action":       action,
			"installation": map[string]any{"id": 101},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": senderType, "login": senderLogin},
			"pull_request": map[string]any{
				"number": 7,
				"draft":  draft,
				"head":   map[string]any{"sha": sha},
			},
		}
		b, _ := json.Marshal(payload)
		return b
	}

	t.Run("unconfigured secret returns 503", func(t *testing.T) {
		svc := newGitHubAppService(openReviews, githubAppConfig{})
		rec := httptest.NewRecorder()
		req := newSignedGitHubAppRequest("ping", secret, []byte(`{"zen":"ok"}`))
		svc.webhookHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "github_app_not_configured") {
			t.Fatalf("expected github_app_not_configured, got %s", rec.Body.String())
		}
	})

	t.Run("secret only acks ping and installation but rejects PR with 503", func(t *testing.T) {
		svc := newGitHubAppService(openReviews, githubAppConfig{WebhookSecret: secret})

		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("ping", secret, []byte(`{"zen":"ok"}`)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pong"`) {
			t.Fatalf("expected 200 pong, got %d %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("installation", secret, []byte(`{"action":"created","installation":{"id":55}}`)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"acknowledged"`) {
			t.Fatalf("expected 200 acknowledged, got %d %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("opened", false, "User", "alice")))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "github_app_not_configured") {
			t.Fatalf("expected 503 github_app_not_configured, got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("bad signature oversized body malformed JSON missing event", func(t *testing.T) {
		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "10",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       defaultGitHubAppAPIBase,
		})

		// Bad signature -> 401
		rec := httptest.NewRecorder()
		req := newSignedGitHubAppRequest("ping", []byte("wrong-secret"), []byte(`{}`))
		svc.webhookHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for bad signature, got %d", rec.Code)
		}

		// Oversized body -> 413
		oversized := bytes.Repeat([]byte("a"), int(githubAppMaxWebhookBodyBytes)+10)
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("ping", secret, oversized))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for oversized body, got %d", rec.Code)
		}

		// Malformed JSON -> 400
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("ping", secret, []byte(`{bad json`)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for malformed JSON, got %d", rec.Code)
		}

		// Missing X-GitHub-Event -> 400
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("", secret, []byte(`{}`)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for missing event, got %d", rec.Code)
		}
	})

	t.Run("skips draft and bots and ignores comments and unsupported events", func(t *testing.T) {
		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "10",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       defaultGitHubAppAPIBase,
		})

		// Draft PR on opened -> skipped
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("opened", true, "User", "alice")))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"skipped"`) {
			t.Fatalf("expected draft skip 200, got %d %s", rec.Code, rec.Body.String())
		}

		// Bot sender (type Bot) -> skipped
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("opened", false, "Bot", "renovate")))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"skipped"`) {
			t.Fatalf("expected bot type skip 200, got %d %s", rec.Code, rec.Body.String())
		}

		// Bot sender ([bot] login suffix) -> skipped
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("opened", false, "User", "dependabot[bot]")))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"skipped"`) {
			t.Fatalf("expected [bot] suffix skip 200, got %d %s", rec.Code, rec.Body.String())
		}

		// Comment events -> ignored with comparator reason
		for _, ev := range []string{"pull_request_review_comment", "issue_comment"} {
			rec = httptest.NewRecorder()
			svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest(ev, secret, []byte(`{"action":"created"}`)))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "comparator comments are collected by the review recording") {
				t.Fatalf("expected ignored comment event for %s, got %d %s", ev, rec.Code, rec.Body.String())
			}
		}

		// Unsupported event and unsupported PR action -> ignored
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("push", secret, []byte(`{"ref":"refs/heads/main"}`)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignored"`) {
			t.Fatalf("expected ignored push, got %d %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("closed", false, "User", "alice")))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignored"`) {
			t.Fatalf("expected ignored closed PR, got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rate limit 429 and duplicate in-flight 200", func(t *testing.T) {
		gate := make(chan struct{})
		var closeGateOnce sync.Once
		closeGate := func() { closeGateOnce.Do(func() { close(gate) }) }
		apiStarted := make(chan struct{}, 2)
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case apiStarted <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			http.Error(w, "stopped", http.StatusServiceUnavailable)
		}))
		defer api.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:             "10",
			WebhookSecret:     secret,
			PrivateKey:        key,
			APIBase:           api.URL,
			MaxReviewsPerHour: 1,
			Concurrency:       2,
		})
		svc.retryBaseDelay = time.Millisecond
		defer svc.waitIdle()
		defer closeGate()

		// First delivery accepted and blocks in background.
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("opened", false, "User", "alice")))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d %s", rec.Code, rec.Body.String())
		}
		<-apiStarted

		// Duplicate delivery for same repo#pr@head while in flight -> 200 duplicate.
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, prBody("synchronize", false, "User", "alice")))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate"`) {
			t.Fatalf("expected 200 duplicate, got %d %s", rec.Code, rec.Body.String())
		}

		// Distinct head on same installation exceeds per-installation rate limit -> 429.
		otherHeadBody, _ := json.Marshal(map[string]any{
			"action":       "ready_for_review",
			"installation": map[string]any{"id": 101},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 8,
				"draft":  true, // ready_for_review must not be skipped even if draft flag is true
				"head":   map[string]any{"sha": "fedcba9876543210fedcba9876543210fedcba98"},
			},
		})
		rec = httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, otherHeadBody))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 rate limit exceeded, got %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header on 429")
		}

		closeGate()
		svc.waitIdle()
	})
}

func TestGitHubAppEndToEndRealOrchestratorWorkerAndRecorder(t *testing.T) {
	secret := []byte("e2e-webhook-secret")
	key := generateTestRSAKey(t)
	headSHA := "1111111111111111111111111111111111111111"
	const testDiff = `diff --git a/app.go b/app.go
index 1111111..2222222 100644
--- a/app.go
+++ b/app.go
@@ -1,3 +1,4 @@
 package main
 func run() {
+	println("buggy")
 }
`

	// Isolate open review recordings and prevent comparator network fetches.
	recordingsDir := recordingsTempDir(t)
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsDir)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	openReviews := newOpenReviewService(o)
	openReviews.github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader("[]")),
		}, nil
	})

	var aiCalls atomic.Int32
	// Real AI analyze mock responding with a finding whose evidence matches the diff.
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aiCalls.Add(1)
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"job_id":       job.JobID,
			"status":       "completed",
			"model_status": "reviewed",
			"findings": []map[string]any{
				{
					"severity": "high",
					"file":     "app.go",
					"line":     3,
					"title":    "Debug println left in production path",
					"evidence": `println("buggy")`,
				},
			},
		})
	}))
	defer aiServer.Close()

	worker := newWorkerTestWorker(o, aiServer.URL+"/v1/analyze")
	workerCtx, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	go worker.run(workerCtx)

	var commentsMu sync.Mutex
	var postedComments []string
	var postCount atomic.Int32
	var tokenCount atomic.Int32

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/555/access_tokens":
			auth := r.Header.Get("Authorization")
			verifyTestRS256JWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey)
			tokenCount.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "ghs_e2e_token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})

		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/42":
			if r.Header.Get("Authorization") != "Bearer ghs_e2e_token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			switch r.Header.Get("Accept") {
			case "application/vnd.github+json":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 42,
					"head":   map[string]any{"sha": headSHA},
					"base": map[string]any{
						"repo": map[string]any{"private": false},
					},
				})
			case "application/vnd.github.diff":
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, testDiff)
			default:
				http.Error(w, "unexpected accept header", http.StatusNotAcceptable)
			}

		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/42/comments":
			if r.Header.Get("Authorization") != "Bearer ghs_e2e_token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			commentsMu.Lock()
			resp := make([]map[string]any, 0, len(postedComments))
			for _, body := range postedComments {
				resp = append(resp, map[string]any{
					"body": body,
					"user": map[string]any{
						"type":  "Bot",
						"login": "veriforge[bot]",
					},
					"performed_via_github_app": map[string]any{
						"id": 321,
					},
				})
			}
			commentsMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)

		case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/42/comments":
			if r.Header.Get("Authorization") != "Bearer ghs_e2e_token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var payload struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			commentsMu.Lock()
			postedComments = append(postedComments, payload.Body)
			commentsMu.Unlock()
			postCount.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":1}`)

		default:
			http.Error(w, "unexpected request: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer ghAPI.Close()

	svc := newGitHubAppService(openReviews, githubAppConfig{
		AppID:             "321",
		WebhookSecret:     secret,
		PrivateKey:        key,
		APIBase:           ghAPI.URL,
		PublicBaseURL:     "https://veriforge.example.com",
		MaxReviewsPerHour: 10,
		ReviewTimeout:     30 * time.Second,
	})

	payload, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 555},
		"repository":   map[string]any{"full_name": "octo/repo"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 42,
			"draft":  false,
			"head":   map[string]any{"sha": headSHA},
		},
	})

	// First delivery -> 202 Accepted.
	rec := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 accepted, got %d %s", rec.Code, rec.Body.String())
	}
	svc.waitIdle()

	// Verify expected deterministic jobID matches open PR identity.
	expectedIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 42, headSHA, diffHash(testDiff))
	expectedJob, _ := openJobFor(openReviewInput{identity: expectedIdentity, mode: "review"})

	if postCount.Load() != 1 {
		t.Fatalf("expected exactly 1 posted comment, got %d", postCount.Load())
	}
	commentsMu.Lock()
	comment := postedComments[0]
	commentsMu.Unlock()

	expectedMarker := githubAppReviewMarker("octo/repo", 42, headSHA)
	if !strings.HasPrefix(comment, expectedMarker+"\n") {
		t.Fatalf("expected comment to start with marker %q, got:\n%s", expectedMarker, comment)
	}
	for _, want := range []string{
		"[MAJOR]",
		"`app.go:3`",
		"Debug println left in production path",
		"https://veriforge.example.com/v1/open/reviews/" + expectedJob.JobID,
	} {
		if !strings.Contains(comment, want) {
			t.Fatalf("expected comment to contain %q, got:\n%s", want, comment)
		}
	}

	// Verify openReviewRecorder recorded the submission with the open PR identity
	// and wait for the async terminal recording to finish before temp dir cleanup.
	deadline := time.Now().Add(3 * time.Second)
	var recorded openReviewRecording
	for {
		recorded = readTestRecording(t, recordingsDir, expectedJob.JobID)
		if recorded.Status == StateCompleted && recorded.ComparatorFetch.Status != "" {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if recorded.Repository != "octo/repo" || recorded.PullRequest == nil || *recorded.PullRequest != 42 || recorded.CommitSHA != headSHA {
		t.Fatalf("unexpected recording metadata: repo=%q pr=%v sha=%q", recorded.Repository, recorded.PullRequest, recorded.CommitSHA)
	}
	if recorded.Status != StateCompleted || len(recorded.Findings) != 1 {
		t.Fatalf("expected completed recording with 1 finding, got status=%s findings=%d", recorded.Status, len(recorded.Findings))
	}

	// Redelivery of the same head after completion must find the marker BEFORE
	// submitting so it neither reruns the deterministic job nor posts a second comment.
	firstAdmission := recorded.AdmissionID
	rec2 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on redelivery, got %d %s", rec2.Code, rec2.Body.String())
	}
	svc.waitIdle()

	r2 := readTestRecording(t, recordingsDir, expectedJob.JobID)
	if r2.AdmissionID != firstAdmission {
		t.Fatalf("expected redelivery with existing comment not to resubmit job (admission %d -> %d)", firstAdmission, r2.AdmissionID)
	}
	if aiCalls.Load() != 1 {
		t.Fatalf("expected AI analyze to run only once, got %d calls", aiCalls.Load())
	}
	if postCount.Load() != 1 {
		t.Fatalf("expected marker search to prevent duplicate comment, got %d posts", postCount.Load())
	}
	if tokenCount.Load() != 1 {
		t.Fatalf("expected installation token to stay cached across redelivery, got %d mints", tokenCount.Load())
	}
}

func TestGitHubAppCommentDedupeTrustsOnlyAppComments(t *testing.T) {
	marker := githubAppReviewMarker("octo/repo", 77, "deadbeef")

	t.Run("configured app ID ignores user and other-app comments with marker", func(t *testing.T) {
		var commentsPayload string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/repos/octo/repo/issues/77/comments" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, commentsPayload)
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{
			AppID:   "321",
			APIBase: ghAPI.URL,
		})

		// User comment, other app comment, and generic bot without matching performed_via_github_app must NOT suppress.
		nonAppComments, _ := json.Marshal([]map[string]any{
			{
				"body": "spoofed by user " + marker,
				"user": map[string]any{"type": "User", "login": "mallory"},
			},
			{
				"body":                     "spoofed by other app " + marker,
				"user":                     map[string]any{"type": "Bot", "login": "other[bot]"},
				"performed_via_github_app": map[string]any{"id": 999},
			},
			{
				"body": "spoofed by unattributed bot " + marker,
				"user": map[string]any{"type": "Bot", "login": "generic[bot]"},
			},
		})
		commentsPayload = string(nonAppComments)
		exists, err := svc.hasReviewComment(context.Background(), "ghs_tok", "octo", "repo", 77, marker)
		if err != nil {
			t.Fatalf("unexpected error checking non-app comments: %v", err)
		}
		if exists {
			t.Fatal("expected user/other-app comments with marker NOT to suppress review comment")
		}

		// Comment performed via THIS GitHub App (id=321) MUST suppress.
		appComments, _ := json.Marshal([]map[string]any{
			{
				"body": "spoofed by user " + marker,
				"user": map[string]any{"type": "User", "login": "mallory"},
			},
			{
				"body":                     marker + "\n## Veriforge Review",
				"user":                     map[string]any{"type": "Bot", "login": "veriforge[bot]"},
				"performed_via_github_app": map[string]any{"id": 321},
			},
		})
		commentsPayload = string(appComments)
		exists, err = svc.hasReviewComment(context.Background(), "ghs_tok", "octo", "repo", 77, marker)
		if err != nil {
			t.Fatalf("unexpected error checking app comments: %v", err)
		}
		if !exists {
			t.Fatal("expected comment performed via configured GitHub App with marker to suppress")
		}
	})

	t.Run("missing app ID falls back to requiring Bot author type", func(t *testing.T) {
		var commentsPayload string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, commentsPayload)
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{APIBase: ghAPI.URL})

		userOnly, _ := json.Marshal([]map[string]any{
			{
				"body": marker,
				"user": map[string]any{"type": "User", "login": "mallory"},
			},
		})
		commentsPayload = string(userOnly)
		exists, err := svc.hasReviewComment(context.Background(), "ghs_tok", "octo", "repo", 77, marker)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if exists {
			t.Fatal("expected user comment NOT to suppress even when app ID is unset")
		}

		botComment, _ := json.Marshal([]map[string]any{
			{
				"body": marker,
				"user": map[string]any{"type": "Bot", "login": "veriforge[bot]"},
			},
		})
		commentsPayload = string(botComment)
		exists, err = svc.hasReviewComment(context.Background(), "ghs_tok", "octo", "repo", 77, marker)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !exists {
			t.Fatal("expected Bot comment to suppress when app ID is unavailable")
		}
	})
}

func TestGitHubAppTerminalFailureEmptyDiffAndBusySemaphore(t *testing.T) {
	secret := []byte("edge-webhook-secret")
	key := generateTestRSAKey(t)

	t.Run("terminal failure posts short failure comment with marker", func(t *testing.T) {
		recordingsDir := recordingsTempDir(t)
		t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsDir)
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newOpenReviewService(o)
		openReviews.github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader("[]")),
			}, nil
		})

		// AI server returns 500 so job hits terminal failed state after 1 attempt.
		aiFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "model down", http.StatusInternalServerError)
		}))
		defer aiFail.Close()

		worker := newWorkerTestWorker(o, aiFail.URL+"/v1/analyze")
		workerCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go worker.run(workerCtx)

		var posted []string
		var mu sync.Mutex
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_fail_token",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": "2222222222222222222222222222222222222222"},
					})
					return
				}
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				mu.Lock()
				posted = append(posted, p.Body)
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":1}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
			ReviewTimeout: 15 * time.Second,
		})

		headSHA := "2222222222222222222222222222222222222222"
		payload, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 600},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 9,
				"draft":  false,
				"head":   map[string]any{"sha": headSHA},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rec.Code)
		}
		svc.waitIdle()
		// Wait for async terminal failure recording to settle before TempDir cleanup.
		failIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 9, headSHA, diffHash(openTestDiff))
		failJob, _ := openJobFor(openReviewInput{identity: failIdentity, mode: "review"})
		failDeadline := time.Now().Add(3 * time.Second)
		for {
			if rec := readTestRecording(t, recordingsDir, failJob.JobID); rec.Status == StateFailed {
				break
			}
			if time.Now().After(failDeadline) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(posted) != 1 {
			t.Fatalf("expected 1 failure comment, got %d", len(posted))
		}
		marker := githubAppFailureMarker("octo/repo", 9, headSHA)
		if !strings.HasPrefix(posted[0], marker+"\n") || !strings.Contains(posted[0], "Veriforge Review Failed") {
			t.Fatalf("unexpected failure comment:\n%s", posted[0])
		}
	})

	t.Run("empty diff posts notice comment and full queue returns 503 with quota refund", func(t *testing.T) {
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)
		var posted []string
		var postedMu sync.Mutex
		gate := make(chan struct{})
		var closeGateOnce sync.Once
		closeGate := func() { closeGateOnce.Do(func() { close(gate) }) }
		started := make(chan struct{}, 2)

		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_empty_token",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": "3333333333333333333333333333333333333333"},
					})
					return
				}
				_, _ = io.WriteString(w, "   \n")
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				postedMu.Lock()
				posted = append(posted, p.Body)
				postedMu.Unlock()
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:             "321",
			WebhookSecret:     secret,
			PrivateKey:        key,
			APIBase:           ghAPI.URL,
			MaxReviewsPerHour: 3,
			Concurrency:       1,
			QueueSize:         1,
		})
		defer svc.waitIdle()
		defer closeGate()

		mkPayload := func(pr int, sha string) []byte {
			b, _ := json.Marshal(map[string]any{
				"action":       "opened",
				"installation": map[string]any{"id": 700},
				"repository":   map[string]any{"full_name": "octo/repo"},
				"sender":       map[string]any{"type": "User", "login": "alice"},
				"pull_request": map[string]any{
					"number": pr,
					"draft":  false,
					"head":   map[string]any{"sha": sha},
				},
			})
			return b
		}

		// Fill concurrency slot (1).
		rec1 := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec1, newSignedGitHubAppRequest("pull_request", secret, mkPayload(1, "3333333333333333333333333333333333333333")))
		if rec1.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rec1.Code)
		}
		<-started

		// Second distinct PR enters pending queue (1/1) -> 202.
		rec2 := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, mkPayload(2, "4444444444444444444444444444444444444444")))
		if rec2.Code != http.StatusAccepted {
			t.Fatalf("expected 202 queued, got %d %s", rec2.Code, rec2.Body.String())
		}

		// Third distinct PR hits full queue -> 503 and refunds quota.
		rec3 := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec3, newSignedGitHubAppRequest("pull_request", secret, mkPayload(3, "5555555555555555555555555555555555555555")))
		if rec3.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 github_app_busy, got %d %s", rec3.Code, rec3.Body.String())
		}

		closeGate()
		svc.waitIdle()
		postedMu.Lock()
		postedCount := len(posted)
		postedBody := ""
		if postedCount > 0 {
			postedBody = posted[0]
		}
		postedMu.Unlock()
		if postedCount != 1 || !strings.Contains(postedBody, "no reviewable content") {
			t.Fatalf("expected 1 no-content notice comment for PR 1, got count=%d body=%q", postedCount, postedBody)
		}

		// Because rec3 refunded its rate-limit charge, 1 of 3 hourly slots remains.
		rec4 := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec4, newSignedGitHubAppRequest("pull_request", secret, mkPayload(3, "5555555555555555555555555555555555555555")))
		if rec4.Code != http.StatusAccepted {
			t.Fatalf("expected 202 after quota refund, got %d %s", rec4.Code, rec4.Body.String())
		}
		svc.waitIdle()
	})
}

func TestGitHubAppCommentFormatting(t *testing.T) {
	req := githubAppReviewRequest{
		FullName:    "octo/repo",
		PullRequest: 12,
		HeadSHA:     "abcdef0123456789abcdef0123456789abcdef01",
	}
	marker := githubAppReviewMarker(req.FullName, req.PullRequest, req.HeadSHA)

	t.Run("more than 20 findings shows remainder count and strips marker injection", func(t *testing.T) {
		findings := make([]ReviewFinding, 25)
		for i := range findings {
			findings[i] = ReviewFinding{
				Severity: "medium",
				File:     fmt.Sprintf("pkg/file%d.go", i),
				Line:     i + 1,
				Title:    fmt.Sprintf("Line 1\n<!-- veriforge-review:evil/repo#99@deadbeef --> <\x00!-- veriforge-review:split/repo#1@abcd --\x00> <!-- bogus-secret --!> <!<!----> Finding %d", i),
				Evidence: "bad <!-- hidden --> code\nline2",
			}
		}
		input := openReviewInput{
			truncated: true,
			coverage: &openReviewCoverage{
				ChunksTotal:    4,
				ChunksReviewed: 3,
				ChunksFailed:   1,
				Complete:       false,
			},
		}
		body := formatGitHubAppComment(marker, req, "open-1234567890abcdef12345678", ReviewResult{
			JobID:       "open-1234567890abcdef12345678",
			Status:      StateCompleted,
			ModelStatus: "reviewed",
			Findings:    findings,
		}, input, "https://veriforge.sieralabs.com")

		if !strings.HasPrefix(body, marker+"\n") {
			t.Fatalf("expected real marker on line 1, got:\n%s", body)
		}
		afterFirstLine := strings.TrimPrefix(body, marker)
		if strings.Contains(afterFirstLine, "<!--") || strings.Contains(afterFirstLine, "-->") || strings.Contains(afterFirstLine, "--!>") {
			t.Fatalf("HTML comment/marker injection survived sanitization:\n%s", afterFirstLine)
		}
		if strings.Contains(afterFirstLine, "evil/repo#99") || strings.Contains(afterFirstLine, "split/repo#1") || strings.Contains(afterFirstLine, "bogus-secret") {
			t.Fatalf("injected marker content survived sanitization:\n%s", afterFirstLine)
		}
		if !strings.Contains(body, "5 more finding(s) not shown") {
			t.Fatalf("expected honest remainder count for 25 findings, got:\n%s", body)
		}
		if strings.Contains(body, "pkg/file20.go") {
			t.Fatalf("expected only first 20 findings to be listed, found 21st:\n%s", body)
		}
		if !strings.Contains(body, "truncated") || !strings.Contains(body, "Partial coverage: reviewed 3 of 4 chunks (1 failed)") {
			t.Fatalf("expected truncation and partial coverage honesty, got:\n%s", body)
		}
		if !strings.Contains(body, "https://veriforge.sieralabs.com/v1/open/reviews/open-1234567890abcdef12345678") {
			t.Fatalf("expected status link in comment, got:\n%s", body)
		}
	})

	t.Run("no findings and failure comment and body cap", func(t *testing.T) {
		noFindings := formatGitHubAppComment(marker, req, "open-nofindings", ReviewResult{
			JobID:       "open-nofindings",
			Status:      StateCompleted,
			ModelStatus: "reviewed",
			Findings:    nil,
		}, openReviewInput{}, "https://veriforge.sieralabs.com")
		if !strings.Contains(noFindings, "No issues found") {
			t.Fatalf("expected explicit no-findings line, got:\n%s", noFindings)
		}

		failureMarker := githubAppFailureMarker(req.FullName, req.PullRequest, req.HeadSHA)
		failed := formatGitHubAppComment(failureMarker, req, "open-failed", ReviewResult{
			JobID:  "open-failed",
			Status: StateFailed,
		}, openReviewInput{}, "https://veriforge.sieralabs.com")
		if !strings.HasPrefix(failed, failureMarker+"\n") || !strings.Contains(failed, "Veriforge Review Failed") {
			t.Fatalf("unexpected failure comment:\n%s", failed)
		}
		if strings.Contains(failed, marker) {
			t.Fatalf("failure comment must not reuse success marker:\n%s", failed)
		}

		// Cap huge body well under GitHub's 65536 char limit while preserving marker and footer.
		hugeFooter := "\n\n---\n[View full review](https://veriforge.sieralabs.com/v1/open/reviews/open-big)"
		hugeBody := marker + "\n" + strings.Repeat("x", 70000) + hugeFooter
		capped := capGitHubCommentBody(marker, hugeBody, hugeFooter)
		if utf8.RuneCountInString(capped) > githubAppMaxCommentRunes || len(capped) > githubAppMaxCommentBytes || len(capped) >= 65536 {
			t.Fatalf("comment cap violated: runes=%d bytes=%d", utf8.RuneCountInString(capped), len(capped))
		}
		if !strings.HasPrefix(capped, marker) || !strings.HasSuffix(capped, hugeFooter) {
			t.Fatalf("capped comment must preserve marker and footer")
		}
	})

	t.Run("whitelists severity and escapes markdown injection in title", func(t *testing.T) {
		body := formatGitHubAppComment(marker, req, "open-md-inject", ReviewResult{
			JobID:       "open-md-inject",
			Status:      StateCompleted,
			ModelStatus: "reviewed",
			Findings: []ReviewFinding{
				{
					Severity: "critical](https://evil.example) *injected*",
					File:     "auth.go",
					Line:     10,
					Title:    "- [click me](https://evil.example) `code` *bold* _ital_ # heading > quote <img src=x> \\[bypass](https://evil.example) use-after-free",
				},
				{
					Severity: "Critical",
					File:     "db.go",
					Line:     20,
					Title:    strings.Repeat("[", 250),
				},
				{
					Severity: "warn",
					File:     "util.go",
					Line:     30,
					Title:    "low-level check",
				},
			},
		}, openReviewInput{}, "https://veriforge.sieralabs.com")

		if strings.Contains(body, "https://evil.example)") && !strings.Contains(body, `https://evil.example\)`) {
			t.Fatalf("unescaped markdown link closing paren survived:\n%s", body)
		}
		if !strings.Contains(body, "1. **[NITPICK]** `auth.go:10` — ") {
			t.Fatalf("expected injected severity to fall back to NITPICK, got:\n%s", body)
		}
		if !strings.Contains(body, "2. **[CRITICAL]** `db.go:20` — ") {
			t.Fatalf("expected whitelisted Critical severity to render CRITICAL, got:\n%s", body)
		}
		if !strings.Contains(body, "3. **[NITPICK]** `util.go:30` — low-level check") {
			t.Fatalf("expected unknown severity 'warn' -> NITPICK and internal hyphen preserved, got:\n%s", body)
		}
		expectedEscaped := `\- \[click me\]\(https://evil.example\) \` + "`code\\`" + ` \*bold\* \_ital\_ \# heading \> quote \<img src=x\> \\\[bypass\]\(https://evil.example\) use-after-free`
		if !strings.Contains(body, expectedEscaped) {
			t.Fatalf("expected readable escaped markdown title %q, got:\n%s", expectedEscaped, body)
		}
		// Truncated repeated '[' title must end with "..." without a dangling backslash.
		if !strings.Contains(body, `\[...`) || strings.Contains(body, `\[`+`\...`) {
			t.Fatalf("expected clean truncation without dangling backslash, got:\n%s", body)
		}
	})
}

func TestGitHubAppRouteRegisteredInHandler(t *testing.T) {
	t.Setenv("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET", "")
	t.Setenv("VERIFORGE_GITHUB_WEBHOOK_SECRET", "")
	handler := newTestHandler(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github-app", strings.NewReader(`{}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from registered /v1/webhooks/github-app route, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubAppStaleAndMovedHeadStopsWithoutReview(t *testing.T) {
	secret := []byte("stale-head-secret")
	key := generateTestRSAKey(t)
	shaOld := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaNew := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	runCase := func(t *testing.T, metaSHAs []string, wantDiffCalls int32) {
		t.Helper()
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)
		var metaCalls, diffCalls, commentCheckCalls, postCalls atomic.Int32

		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_stale_tok",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/15":
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					idx := int(metaCalls.Add(1)) - 1
					if idx >= len(metaSHAs) {
						idx = len(metaSHAs) - 1
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": metaSHAs[idx]},
					})
					return
				}
				diffCalls.Add(1)
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
				commentCheckCalls.Add(1)
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
				postCalls.Add(1)
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
		})

		payload, _ := json.Marshal(map[string]any{
			"action":       "synchronize",
			"installation": map[string]any{"id": 811},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 15,
				"draft":  false,
				"head":   map[string]any{"sha": shaOld},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d %s", rec.Code, rec.Body.String())
		}
		svc.waitIdle()

		if diffCalls.Load() != wantDiffCalls {
			t.Fatalf("expected diffCalls=%d, got %d", wantDiffCalls, diffCalls.Load())
		}
		if postCalls.Load() != 0 {
			t.Fatalf("expected no comment posted for stale/moved head, got %d", postCalls.Load())
		}
		expectedIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 15, shaOld, diffHash(openTestDiff))
		job, _ := openJobFor(openReviewInput{identity: expectedIdentity, mode: "review"})
		if _, _, _, ok := openReviews.openSnapshot(job.JobID); ok {
			t.Fatalf("expected no job submitted for stale/moved head")
		}
		if wantDiffCalls == 0 && commentCheckCalls.Load() != 0 {
			t.Fatalf("expected no comment check when head already moved before review, got %d", commentCheckCalls.Load())
		}
	}

	t.Run("stale head detected before diff fetch stops immediately", func(t *testing.T) {
		runCase(t, []string{shaNew}, 0)
	})

	t.Run("head moved between metadata and diff fetch stops before submit", func(t *testing.T) {
		runCase(t, []string{shaOld, shaNew}, 1)
	})
}

func TestGitHubAppBoundedQueueDedupeAndQuotaRefund(t *testing.T) {
	secret := []byte("queue-secret")
	key := generateTestRSAKey(t)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	openReviews := newIsolatedOpenReviewService(t, o)

	gate := make(chan struct{})
	var closeOnce sync.Once
	closeGate := func() { closeOnce.Do(func() { close(gate) }) }
	workerEntered := make(chan struct{}, 2)

	var seenMu sync.Mutex
	seenPRs := make(map[int]int)
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "ghs_queue_tok",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
			var pr int
			_, _ = fmt.Sscanf(r.URL.Path, "/repos/octo/repo/pulls/%d", &pr)
			if r.Header.Get("Accept") == "application/vnd.github+json" {
				if pr == 1 {
					select {
					case workerEntered <- struct{}{}:
					default:
					}
					select {
					case <-gate:
					case <-r.Context().Done():
						return
					}
				}
				seenMu.Lock()
				seenPRs[pr]++
				seenMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": "0000000000000000000000000000000000000000"},
				})
				return
			}
			_, _ = io.WriteString(w, "")
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghAPI.Close()

	svc := newGitHubAppService(openReviews, githubAppConfig{
		AppID:             "321",
		WebhookSecret:     secret,
		PrivateKey:        key,
		APIBase:           ghAPI.URL,
		MaxReviewsPerHour: 4,
		Concurrency:       1,
		QueueSize:         2,
	})
	defer svc.waitIdle()
	defer closeGate()

	mkPayload := func(pr int, sha string) []byte {
		b, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 901},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": pr,
				"draft":  false,
				"head":   map[string]any{"sha": sha},
			},
		})
		return b
	}

	sha1 := "1111111111111111111111111111111111111111"
	sha2 := "2222222222222222222222222222222222222222"
	sha3 := "3333333333333333333333333333333333333333"
	sha4 := "4444444444444444444444444444444444444444"
	sha5 := "5555555555555555555555555555555555555555"

	// PR 1 starts running immediately and blocks on gate -> 202.
	rec1 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec1, newSignedGitHubAppRequest("pull_request", secret, mkPayload(1, sha1)))
	if rec1.Code != http.StatusAccepted || strings.Contains(rec1.Body.String(), `"queued":true`) {
		t.Fatalf("expected immediate 202 acceptance for PR 1, got %d %s", rec1.Code, rec1.Body.String())
	}
	<-workerEntered

	// PR 2 and PR 3 enter bounded queue (size 2) -> 202 queued.
	rec2 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, mkPayload(2, sha2)))
	if rec2.Code != http.StatusAccepted || !strings.Contains(rec2.Body.String(), `"queued":true`) {
		t.Fatalf("expected 202 queued for PR 2, got %d %s", rec2.Code, rec2.Body.String())
	}

	// Duplicate of queued PR 2 while still pending -> 200 duplicate (no queue slot or quota consumed).
	dup2 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(dup2, newSignedGitHubAppRequest("pull_request", secret, mkPayload(2, sha2)))
	if dup2.Code != http.StatusOK || !strings.Contains(dup2.Body.String(), `"duplicate"`) {
		t.Fatalf("expected 200 duplicate for queued PR 2, got %d %s", dup2.Code, dup2.Body.String())
	}

	rec3 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec3, newSignedGitHubAppRequest("pull_request", secret, mkPayload(3, sha3)))
	if rec3.Code != http.StatusAccepted || !strings.Contains(rec3.Body.String(), `"queued":true`) {
		t.Fatalf("expected 202 queued for PR 3, got %d %s", rec3.Code, rec3.Body.String())
	}

	// PR 4 arrives when worker + queue (1+2) are full -> 503 and quota refunded.
	rec4 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec4, newSignedGitHubAppRequest("pull_request", secret, mkPayload(4, sha4)))
	if rec4.Code != http.StatusServiceUnavailable || !strings.Contains(rec4.Body.String(), "github_app_busy") {
		t.Fatalf("expected 503 github_app_busy when queue full, got %d %s", rec4.Code, rec4.Body.String())
	}

	closeGate()
	svc.waitIdle()

	seenMu.Lock()
	for _, pr := range []int{1, 2, 3} {
		if seenPRs[pr] != 1 {
			seenMu.Unlock()
			t.Fatalf("expected queued/running PR %d to execute once, got %d (seen=%v)", pr, seenPRs[pr], seenPRs)
		}
	}
	seenMu.Unlock()

	// Refunded 4th quota slot allows PR 4 now, while PR 5 hits 429.
	rec4Retry := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec4Retry, newSignedGitHubAppRequest("pull_request", secret, mkPayload(4, sha4)))
	if rec4Retry.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for PR 4 using refunded quota, got %d %s", rec4Retry.Code, rec4Retry.Body.String())
	}
	svc.waitIdle()

	rec5 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec5, newSignedGitHubAppRequest("pull_request", secret, mkPayload(5, sha5)))
	if rec5.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after all 4 quota slots used, got %d %s", rec5.Code, rec5.Body.String())
	}
}

func TestGitHubAppReviewTimeoutBudget(t *testing.T) {
	t.Run("default timeout is 60 minutes", func(t *testing.T) {
		svc := newGitHubAppService(nil, githubAppConfig{})
		if svc.reviewTimeout != 60*time.Minute {
			t.Fatalf("expected default reviewTimeout=60m, got %v", svc.reviewTimeout)
		}
	})

	t.Run("wait budget starts after submission and post uses bounded post context", func(t *testing.T) {
		key := generateTestRSAKey(t)
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)
		headSHA := "6666666666666666666666666666666666666666"
		var posted atomic.Int32

		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_timeout_tok",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/19":
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": headSHA},
					})
					return
				}
				// Preparation sleep intentionally exceeds ReviewTimeout (60ms).
				time.Sleep(90 * time.Millisecond)
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
				posted.Add(1)
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
			ReviewTimeout: 60 * time.Millisecond,
		})
		var waitBudgetRemaining time.Duration
		svc.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatalf("expected waitCtx to carry a bounded deadline")
			}
			waitBudgetRemaining = time.Until(deadline)
			if err := ctx.Err(); err != nil {
				t.Fatalf("waitCtx expired before wait began: %v", err)
			}
			return ReviewResult{JobID: jobID, Status: StateCompleted, ModelStatus: "reviewed"}
		}

		svc.runPullRequestReview(githubAppReviewRequest{
			InstallationID: 12,
			Owner:          "octo",
			Repo:           "repo",
			FullName:       "octo/repo",
			PullRequest:    19,
			HeadSHA:        headSHA,
		})

		if waitBudgetRemaining < 30*time.Millisecond || waitBudgetRemaining > 70*time.Millisecond {
			t.Fatalf("expected waitCtx to start with ~60ms post-submission budget, got %v", waitBudgetRemaining)
		}
		if posted.Load() != 1 {
			t.Fatalf("expected review comment to post after wait, got %d", posted.Load())
		}
	})
}

func TestGitHubAppArchivedRedeliveryDoesNotResubmit(t *testing.T) {
	secret := []byte("archived-secret")
	key := generateTestRSAKey(t)
	headSHA := "7777777777777777777777777777777777777777"
	marker := githubAppReviewMarker("octo/repo", 21, headSHA)

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	openReviews := newIsolatedOpenReviewService(t, o)

	var diffCalls, postCalls atomic.Int32
	var commentsJSON string
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "ghs_archive_tok",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/21":
			if r.Header.Get("Accept") == "application/vnd.github+json" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": headSHA},
				})
				return
			}
			diffCalls.Add(1)
			_, _ = io.WriteString(w, openTestDiff)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/21/comments":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, commentsJSON)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/21/comments":
			postCalls.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghAPI.Close()

	svc := newGitHubAppService(openReviews, githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
		ReviewTimeout: 5 * time.Second,
	})

	payload, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 910},
		"repository":   map[string]any{"full_name": "octo/repo"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 21,
			"draft":  false,
			"head":   map[string]any{"sha": headSHA},
		},
	})

	// App-attributed existing comment stops before diff fetch or job submission.
	appComment, _ := json.Marshal([]map[string]any{{
		"body":                     marker + "\n## Veriforge Review",
		"user":                     map[string]any{"type": "Bot", "login": "veriforge[bot]"},
		"performed_via_github_app": map[string]any{"id": 321},
	}})
	commentsJSON = string(appComment)

	rec := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d %s", rec.Code, rec.Body.String())
	}
	svc.waitIdle()

	if diffCalls.Load() != 0 {
		t.Fatalf("expected no diff fetch when app comment already exists, got %d", diffCalls.Load())
	}
	if postCalls.Load() != 0 {
		t.Fatalf("expected no comment posted on redelivery, got %d", postCalls.Load())
	}
	expectedIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 21, headSHA, diffHash(openTestDiff))
	job, _ := openJobFor(openReviewInput{identity: expectedIdentity, mode: "review"})
	if _, _, _, ok := openReviews.openSnapshot(job.JobID); ok {
		t.Fatalf("expected deterministic job not to be submitted/reanimated when app comment already exists")
	}

	// A spoofed user comment with the marker must NOT block submission.
	spoofComment, _ := json.Marshal([]map[string]any{{
		"body": marker,
		"user": map[string]any{"type": "User", "login": "mallory"},
	}})
	commentsJSON = string(spoofComment)
	submitted := make(chan struct{}, 1)
	svc.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
		select {
		case submitted <- struct{}{}:
		default:
		}
		return ReviewResult{JobID: jobID, Status: StateCompleted, ModelStatus: "reviewed"}
	}
	rec2 := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec2.Code)
	}
	svc.waitIdle()
	select {
	case <-submitted:
	default:
		t.Fatal("expected spoofed non-app comment not to prevent job submission")
	}
	if diffCalls.Load() != 1 || postCalls.Load() != 1 {
		t.Fatalf("expected diffCalls=1 and postCalls=1 after spoofed comment, got diff=%d post=%d", diffCalls.Load(), postCalls.Load())
	}
}

func TestGitHubAppParseFullNameDotRepos(t *testing.T) {
	valid := []struct {
		full  string
		owner string
		repo  string
	}{
		{"octo/.github", "octo", ".github"},
		{"octo/.dotfiles", "octo", ".dotfiles"},
		{"octo/a.b", "octo", "a.b"},
		{"octo/repo_1-2.3", "octo", "repo_1-2.3"},
		{"org-1/.well-known", "org-1", ".well-known"},
	}
	for _, tc := range valid {
		owner, repo, ok := parseGitHubFullName(tc.full)
		if !ok || owner != tc.owner || repo != tc.repo {
			t.Fatalf("expected %q to parse as (%q, %q), got ok=%v (%q, %q)", tc.full, tc.owner, tc.repo, ok, owner, repo)
		}
	}

	invalid := []string{
		"octo/.",
		"octo/..",
		".octo/repo",
		"-octo/repo",
		"_octo/repo",
		"octo/-repo",
		"octo/_repo",
		"octo",
		"octo/a/b",
		"octo/",
		"/repo",
		"octo/bad space",
		"octo/" + strings.Repeat("a", 101),
		strings.Repeat("a", 101) + "/repo",
	}
	for _, full := range invalid {
		if _, _, ok := parseGitHubFullName(full); ok {
			t.Fatalf("expected %q to be rejected by parseGitHubFullName", full)
		}
	}

	// Webhook handler accepts octo/.github (not 400).
	secret := []byte("dot-repo-secret")
	key := generateTestRSAKey(t)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	openReviews := newIsolatedOpenReviewService(t, o)
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "stop", http.StatusServiceUnavailable)
	}))
	defer ghAPI.Close()
	svc := newGitHubAppService(openReviews, githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
	})
	payload, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 111},
		"repository":   map[string]any{"full_name": "octo/.github"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 1,
			"draft":  false,
			"head":   map[string]any{"sha": "8888888888888888888888888888888888888888"},
		},
	})
	rec := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
	svc.waitIdle()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for octo/.github repository, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubAppSkippedAndNoModelVerdictComments(t *testing.T) {
	req := githubAppReviewRequest{
		FullName:    "octo/repo",
		PullRequest: 33,
		HeadSHA:     "9999999999999999999999999999999999999999",
	}
	marker := githubAppReviewMarker(req.FullName, req.PullRequest, req.HeadSHA)

	for _, tc := range []struct {
		name        string
		modelStatus string
		wantSubstr  string
	}{
		{"skipped", "skipped", "Review was skipped; no model verdict was produced"},
		{"failed", "failed", "Model review failed; no model verdict was produced"},
		{"unavailable empty", "", "No model verdict was produced (model status unavailable)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := formatGitHubAppComment(marker, req, "open-skip1", ReviewResult{
				JobID:       "open-skip1",
				Status:      StateCompleted,
				ModelStatus: tc.modelStatus,
				Findings:    nil,
			}, openReviewInput{}, "https://veriforge.sieralabs.com")

			if strings.Contains(body, "No issues found") {
				t.Fatalf("must never claim 'No issues found' when model_status=%q:\n%s", tc.modelStatus, body)
			}
			if !strings.Contains(body, tc.wantSubstr) {
				t.Fatalf("expected %q in comment for model_status=%q, got:\n%s", tc.wantSubstr, tc.modelStatus, body)
			}
		})
	}

	t.Run("end to end skipped worker posts non-clean comment", func(t *testing.T) {
		recordingsDir := recordingsTempDir(t)
		t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsDir)
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newOpenReviewService(o)
		openReviews.github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader("[]")),
			}, nil
		})

		aiSkipped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var job ReviewJob
			_ = json.NewDecoder(r.Body).Decode(&job)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job_id":       job.JobID,
				"status":       "completed",
				"model_status": "skipped",
				"findings":     []any{},
			})
		}))
		defer aiSkipped.Close()

		worker := newWorkerTestWorker(o, aiSkipped.URL+"/v1/analyze")
		workerCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go worker.run(workerCtx)

		secret := []byte("skip-e2e-secret")
		key := generateTestRSAKey(t)
		var postedMu sync.Mutex
		var posted []string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_skip_tok",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"head": map[string]any{"sha": req.HeadSHA}})
					return
				}
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				postedMu.Lock()
				posted = append(posted, p.Body)
				postedMu.Unlock()
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
			ReviewTimeout: 15 * time.Second,
		})
		payload, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 920},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 33,
				"draft":  false,
				"head":   map[string]any{"sha": req.HeadSHA},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rec.Code)
		}
		svc.waitIdle()

		// Wait briefly for async terminal recording write before TempDir cleanup.
		skipIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 33, req.HeadSHA, diffHash(openTestDiff))
		skipJob, _ := openJobFor(openReviewInput{identity: skipIdentity, mode: "review"})
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if rec := readTestRecording(t, recordingsDir, skipJob.JobID); rec.Status == StateCompleted && rec.ComparatorFetch.Status != "" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		postedMu.Lock()
		defer postedMu.Unlock()
		if len(posted) != 1 {
			t.Fatalf("expected 1 comment, got %d", len(posted))
		}
		if strings.Contains(posted[0], "No issues found") {
			t.Fatalf("skipped model review must never say 'No issues found':\n%s", posted[0])
		}
		if !strings.Contains(posted[0], "Review was skipped; no model verdict was produced") {
			t.Fatalf("expected skipped notice in comment:\n%s", posted[0])
		}
	})
}

func TestGitHubAppDeletionOnlyAndEmptyDiffIdempotentComments(t *testing.T) {
	secret := []byte("deletion-secret")
	key := generateTestRSAKey(t)
	deletionDiff := `diff --git a/removed.go b/removed.go
deleted file mode 100644
index 1111111..0000000
--- a/removed.go
+++ /dev/null
@@ -1,3 +0,0 @@
-package old
-func gone() {}
`

	for _, tc := range []struct {
		name       string
		diff       string
		wantSubstr string
	}{
		{"deletion only diff", deletionDiff, "only deletions, binary files, or empty diff excerpts"},
		{"truly empty diff", "   \n", "empty diff or no unified diff file headers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
			openReviews := newIsolatedOpenReviewService(t, o)
			headSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

			var commentsMu sync.Mutex
			var comments []string
			ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"token":      "ghs_del_tok",
						"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
					})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/44":
					if r.Header.Get("Accept") == "application/vnd.github+json" {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{"head": map[string]any{"sha": headSHA}})
						return
					}
					_, _ = io.WriteString(w, tc.diff)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/44/comments":
					commentsMu.Lock()
					resp := make([]map[string]any, 0, len(comments))
					for _, c := range comments {
						resp = append(resp, map[string]any{
							"body":                     c,
							"user":                     map[string]any{"type": "Bot"},
							"performed_via_github_app": map[string]any{"id": 321},
						})
					}
					commentsMu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(resp)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/44/comments":
					var p struct {
						Body string `json:"body"`
					}
					_ = json.NewDecoder(r.Body).Decode(&p)
					commentsMu.Lock()
					comments = append(comments, p.Body)
					commentsMu.Unlock()
					w.WriteHeader(http.StatusCreated)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ghAPI.Close()

			svc := newGitHubAppService(openReviews, githubAppConfig{
				AppID:         "321",
				WebhookSecret: secret,
				PrivateKey:    key,
				APIBase:       ghAPI.URL,
			})
			payload, _ := json.Marshal(map[string]any{
				"action":       "opened",
				"installation": map[string]any{"id": 930},
				"repository":   map[string]any{"full_name": "octo/repo"},
				"sender":       map[string]any{"type": "User", "login": "alice"},
				"pull_request": map[string]any{
					"number": 44,
					"draft":  false,
					"head":   map[string]any{"sha": headSHA},
				},
			})

			rec1 := httptest.NewRecorder()
			svc.webhookHandler().ServeHTTP(rec1, newSignedGitHubAppRequest("pull_request", secret, payload))
			if rec1.Code != http.StatusAccepted {
				t.Fatalf("expected 202, got %d", rec1.Code)
			}
			svc.waitIdle()

			// Redelivery must stay idempotent and not post a second comment.
			rec2 := httptest.NewRecorder()
			svc.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, payload))
			if rec2.Code != http.StatusAccepted {
				t.Fatalf("expected 202 on redelivery, got %d", rec2.Code)
			}
			svc.waitIdle()

			commentsMu.Lock()
			defer commentsMu.Unlock()
			if len(comments) != 1 {
				t.Fatalf("expected 1 idempotent notice comment, got %d", len(comments))
			}
			expectedMarker := githubAppReviewMarker("octo/repo", 44, headSHA)
			if !strings.HasPrefix(comments[0], expectedMarker+"\n") {
				t.Fatalf("expected marker prefix %q, got:\n%s", expectedMarker, comments[0])
			}
			if !strings.Contains(comments[0], tc.wantSubstr) {
				t.Fatalf("expected %q in notice comment, got:\n%s", tc.wantSubstr, comments[0])
			}
		})
	}
}

func TestGitHubAppPrivateRepoOmitsPublicStatusLink(t *testing.T) {
	marker := githubAppReviewMarker("octo/secret", 55, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	findings25 := make([]ReviewFinding, 25)
	for i := range findings25 {
		findings25[i] = ReviewFinding{Severity: "medium", File: "f.go", Line: i + 1, Title: fmt.Sprintf("Finding %d", i)}
	}

	t.Run("formatting omits link when private and keeps link when public", func(t *testing.T) {
		privReq := githubAppReviewRequest{
			FullName:    "octo/secret",
			Private:     true,
			PullRequest: 55,
			HeadSHA:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}
		pubReq := privReq
		pubReq.Private = false

		privBody := formatGitHubAppComment(marker, privReq, "open-privjob123", ReviewResult{
			JobID:       "open-privjob123",
			Status:      StateCompleted,
			ModelStatus: "reviewed",
			Findings:    findings25,
		}, openReviewInput{}, "https://veriforge.example.com")
		if strings.Contains(privBody, "https://veriforge.example.com") || strings.Contains(privBody, "/v1/open/reviews/") || strings.Contains(privBody, "open-privjob123") {
			t.Fatalf("private repo comment leaked public status link:\n%s", privBody)
		}
		if strings.Contains(privBody, "see the full review link below") {
			t.Fatalf("private repo comment referenced omitted full review link:\n%s", privBody)
		}
		if !strings.Contains(privBody, "Private repository: public status link omitted; findings are shown only in this comment.") {
			t.Fatalf("expected private repo notice in comment:\n%s", privBody)
		}

		privFail := formatGitHubAppComment(marker, privReq, "open-privfail", ReviewResult{
			JobID:  "open-privfail",
			Status: StateFailed,
		}, openReviewInput{}, "https://veriforge.example.com")
		if strings.Contains(privFail, "/v1/open/reviews/") {
			t.Fatalf("private failed comment leaked public status link:\n%s", privFail)
		}

		pubBody := formatGitHubAppComment(marker, pubReq, "open-pubjob123", ReviewResult{
			JobID:       "open-pubjob123",
			Status:      StateCompleted,
			ModelStatus: "reviewed",
			Findings:    findings25,
		}, openReviewInput{}, "https://veriforge.example.com")
		if !strings.Contains(pubBody, "https://veriforge.example.com/v1/open/reviews/open-pubjob123") {
			t.Fatalf("expected public repo comment to keep status link:\n%s", pubBody)
		}
	})

	t.Run("end to end private webhook payload omits status link", func(t *testing.T) {
		secret := []byte("priv-webhook-secret")
		key := generateTestRSAKey(t)
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)
		headSHA := "cccccccccccccccccccccccccccccccccccccccc"

		var postedMu sync.Mutex
		var posted []string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_priv_tok",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/secret/pulls/55":
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": headSHA},
						"base": map[string]any{"repo": map[string]any{"private": true}},
					})
					return
				}
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/secret/issues/55/comments":
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/secret/issues/55/comments":
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				postedMu.Lock()
				posted = append(posted, p.Body)
				postedMu.Unlock()
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
			PublicBaseURL: "https://veriforge.example.com",
		})
		svc.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
			return ReviewResult{
				JobID:       jobID,
				Status:      StateCompleted,
				ModelStatus: "reviewed",
				Findings: []ReviewFinding{{
					Severity: "high",
					File:     "main.go",
					Line:     1,
					Title:    "Private repo finding",
				}},
			}
		}

		payload, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 940},
			"repository":   map[string]any{"full_name": "octo/secret", "private": true},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 55,
				"draft":  false,
				"head":   map[string]any{"sha": headSHA},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rec.Code)
		}
		svc.waitIdle()

		postedMu.Lock()
		defer postedMu.Unlock()
		if len(posted) != 1 {
			t.Fatalf("expected 1 posted comment, got %d", len(posted))
		}
		if strings.Contains(posted[0], "https://veriforge.example.com") || strings.Contains(posted[0], "/v1/open/reviews/") {
			t.Fatalf("private repo comment leaked public status link:\n%s", posted[0])
		}
		if !strings.Contains(posted[0], "Private repository: public status link omitted; findings are shown only in this comment.") {
			t.Fatalf("expected private repo notice in comment:\n%s", posted[0])
		}
		if !strings.Contains(posted[0], "Private repo finding") {
			t.Fatalf("expected finding inline in private repo comment:\n%s", posted[0])
		}
	})
}

func TestGitHubAppPrepTransientRetries(t *testing.T) {
	secret := []byte("retry-secret")
	key := generateTestRSAKey(t)
	headSHA := "dddddddddddddddddddddddddddddddddddddddd"

	t.Run("transient 5xx and transport failures recover across all prep endpoints", func(t *testing.T) {
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)

		var tokenCalls, metaCalls, commentScanCalls, diffCalls, postCalls atomic.Int32
		var postedMu sync.Mutex
		var posted []string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				n := tokenCalls.Add(1)
				if n <= 2 {
					http.Error(w, "upstream busy", http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_retry_tok",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/15":
				if r.Header.Get("Accept") == "application/vnd.github+json" {
					n := metaCalls.Add(1)
					if n == 1 {
						http.Error(w, "bad gateway", http.StatusBadGateway)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"head": map[string]any{"sha": headSHA},
					})
					return
				}
				n := diffCalls.Add(1)
				if n == 1 {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
					http.Error(w, "diff hiccup", http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, openTestDiff)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/15/comments":
				n := commentScanCalls.Add(1)
				if n == 1 {
					http.Error(w, "internal error", http.StatusInternalServerError)
					return
				}
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/15/comments":
				postCalls.Add(1)
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				postedMu.Lock()
				posted = append(posted, p.Body)
				postedMu.Unlock()
				w.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
		})
		svc.retryBaseDelay = 2 * time.Millisecond
		svc.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
			return ReviewResult{JobID: jobID, Status: StateCompleted, ModelStatus: "reviewed"}
		}

		payload, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 950},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 15,
				"draft":  false,
				"head":   map[string]any{"sha": headSHA},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d %s", rec.Code, rec.Body.String())
		}
		svc.waitIdle()

		if tokenCalls.Load() != 3 {
			t.Fatalf("expected 3 token attempts, got %d", tokenCalls.Load())
		}
		if metaCalls.Load() != 3 {
			// 2 attempts on metaBefore (1 failure + 1 success) + 1 on metaAfter.
			t.Fatalf("expected 3 metadata calls (metaBefore retry + metaAfter), got %d", metaCalls.Load())
		}
		if commentScanCalls.Load() != 3 {
			// 2 attempts on pre-submit scan (1 failure + 1 success) + 1 on postCommentIfAbsent.
			t.Fatalf("expected 3 comment scan calls, got %d", commentScanCalls.Load())
		}
		if diffCalls.Load() != 2 {
			t.Fatalf("expected 2 diff attempts, got %d", diffCalls.Load())
		}
		if postCalls.Load() != 1 {
			t.Fatalf("expected 1 posted comment after transient retries, got %d", postCalls.Load())
		}
	})

	t.Run("non-transient 4xx does not retry and cancelled context stops backoff", func(t *testing.T) {
		var metaCalls, tokenCalls atomic.Int32
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				tokenCalls.Add(1)
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
				metaCalls.Add(1)
				http.Error(w, "not found", http.StatusNotFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
		})
		svc.retryBaseDelay = 200 * time.Millisecond

		if _, err := svc.fetchPullMetadata(context.Background(), "tok", "octo", "repo", 1); err == nil {
			t.Fatal("expected 404 error")
		}
		if metaCalls.Load() != 1 {
			t.Fatalf("expected non-transient 404 not to retry, got %d attempts", metaCalls.Load())
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := svc.installationToken(ctx, 123); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded during backoff, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
			t.Fatalf("expected backoff to stop promptly on context cancel, took %s", elapsed)
		}
		if tokenCalls.Load() != 1 {
			t.Fatalf("expected only 1 token attempt before context deadline during backoff, got %d", tokenCalls.Load())
		}
	})
}

func TestGitHubAppCanonicalRepositoryIdentity(t *testing.T) {
	secret := []byte("canon-secret")
	key := generateTestRSAKey(t)
	recordingsDir := recordingsTempDir(t)
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsDir)
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	openReviews := newOpenReviewService(o)
	openReviews.github.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader("[]")),
		}, nil
	})

	headSHA := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	var apiPaths []string
	var posted []string
	var comments []map[string]any
	var mu sync.Mutex
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		apiPaths = append(apiPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "ghs_canon_tok",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && strings.EqualFold(r.URL.Path, "/repos/octo/repo/pulls/12"):
			if r.Header.Get("Accept") == "application/vnd.github+json" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": headSHA},
				})
				return
			}
			_, _ = io.WriteString(w, openTestDiff)
		case r.Method == http.MethodGet && strings.EqualFold(r.URL.Path, "/repos/octo/repo/issues/12/comments"):
			mu.Lock()
			payload, _ := json.Marshal(comments)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		case r.Method == http.MethodPost && strings.EqualFold(r.URL.Path, "/repos/octo/repo/issues/12/comments"):
			var p struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			posted = append(posted, p.Body)
			comments = append(comments, map[string]any{
				"body":                     p.Body,
				"user":                     map[string]any{"type": "Bot", "login": "veriforge[bot]"},
				"performed_via_github_app": map[string]any{"id": 321},
			})
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghAPI.Close()

	svc := newGitHubAppService(openReviews, githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
	})
	svc.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
		return ReviewResult{JobID: jobID, Status: StateCompleted, ModelStatus: "reviewed"}
	}

	mixedBody, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 960},
		"repository":   map[string]any{"full_name": "Octo/Repo"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 12,
			"draft":  false,
			"head":   map[string]any{"sha": headSHA},
		},
	})
	rec := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, mixedBody))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"repository":"octo/repo"`) {
		t.Fatalf("expected 202 with canonical repository octo/repo, got %d %s", rec.Code, rec.Body.String())
	}
	svc.waitIdle()

	canonicalIdentity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", "octo/repo", 12, headSHA, diffHash(openTestDiff))
	expectedJob, _ := openJobFor(openReviewInput{identity: canonicalIdentity, mode: "review"})
	recData := readTestRecording(t, recordingsDir, expectedJob.JobID)
	if recData.Repository != "octo/repo" {
		t.Fatalf("expected recorded repository octo/repo, got %q", recData.Repository)
	}
	if recData.PullRequestURL != "https://github.com/octo/repo/pull/12" {
		t.Fatalf("expected canonical PR URL, got %q", recData.PullRequestURL)
	}

	mu.Lock()
	if len(posted) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 comment, got %d (paths=%v)", len(posted), apiPaths)
	}
	wantMarker := "<!-- veriforge-review:octo/repo#12@" + headSHA + " -->"
	if !strings.HasPrefix(posted[0], wantMarker+"\n") {
		mu.Unlock()
		t.Fatalf("expected canonical lowercase marker %q, got:\n%s", wantMarker, posted[0])
	}
	mu.Unlock()
	if githubAppInFlightKey("OCTO/REPO", 12, headSHA) != githubAppInFlightKey("octo/repo", 12, headSHA) {
		t.Fatal("expected case-insensitive canonical in-flight key")
	}

	// Subsequent delivery with lowercase "octo/repo" matches the canonical marker and does not repost.
	lowerBody, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 960},
		"repository":   map[string]any{"full_name": "octo/repo"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 12,
			"draft":  false,
			"head":   map[string]any{"sha": headSHA},
		},
	})
	recLower := httptest.NewRecorder()
	svc.webhookHandler().ServeHTTP(recLower, newSignedGitHubAppRequest("pull_request", secret, lowerBody))
	if recLower.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d %s", recLower.Code, recLower.Body.String())
	}
	svc.waitIdle()
	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 1 {
		t.Fatalf("expected canonical marker from Octo/Repo to dedupe octo/repo delivery, got %d posts", len(posted))
	}
}

func TestGitHubAppFailureMarkerAllowsRetrySuccessAndDedupesRepeatedFailures(t *testing.T) {
	secret := []byte("failure-marker-secret")
	key := generateTestRSAKey(t)
	headSHA := "ffffffffffffffffffffffffffffffffffffffff"
	successMarker := githubAppReviewMarker("octo/repo", 31, headSHA)
	failureMarker := githubAppFailureMarker("octo/repo", 31, headSHA)

	var commentsMu sync.Mutex
	var storedComments []map[string]any
	var diffCalls, postCalls atomic.Int32

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "ghs_fail_retry_tok",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/31":
			if r.Header.Get("Accept") == "application/vnd.github+json" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"head": map[string]any{"sha": headSHA},
				})
				return
			}
			diffCalls.Add(1)
			_, _ = io.WriteString(w, openTestDiff)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/31/comments":
			commentsMu.Lock()
			payload, _ := json.Marshal(storedComments)
			commentsMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/31/comments":
			postCalls.Add(1)
			var p struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			commentsMu.Lock()
			storedComments = append(storedComments, map[string]any{
				"body":                     p.Body,
				"user":                     map[string]any{"type": "Bot", "login": "veriforge[bot]"},
				"performed_via_github_app": map[string]any{"id": 321},
			})
			commentsMu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghAPI.Close()

	payload, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"installation": map[string]any{"id": 970},
		"repository":   map[string]any{"full_name": "octo/repo"},
		"sender":       map[string]any{"type": "User", "login": "alice"},
		"pull_request": map[string]any{
			"number": 31,
			"draft":  false,
			"head":   map[string]any{"sha": headSHA},
		},
	})

	// Delivery 1 fails terminally and posts failure marker comment.
	svc1 := newGitHubAppService(newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{MaxAttempts: 1})), githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
	})
	svc1.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
		return ReviewResult{JobID: jobID, Status: StateFailed}
	}
	rec1 := httptest.NewRecorder()
	svc1.webhookHandler().ServeHTTP(rec1, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on delivery 1, got %d", rec1.Code)
	}
	svc1.waitIdle()
	if postCalls.Load() != 1 {
		t.Fatalf("expected 1 failure comment posted, got %d", postCalls.Load())
	}

	// Delivery 2 also fails terminally -> failure marker dedupes repeated failure comment.
	svc2 := newGitHubAppService(newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{MaxAttempts: 1})), githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
	})
	svc2.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
		return ReviewResult{JobID: jobID, Status: StateFailed}
	}
	rec2 := httptest.NewRecorder()
	svc2.webhookHandler().ServeHTTP(rec2, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on delivery 2, got %d", rec2.Code)
	}
	svc2.waitIdle()
	if postCalls.Load() != 1 {
		t.Fatalf("expected repeated failure not to post duplicate failure comment, got %d total posts", postCalls.Load())
	}

	// Delivery 3 succeeds on the same head SHA -> failure comment does NOT block success comment.
	svc3 := newGitHubAppService(newIsolatedOpenReviewService(t, NewOrchestrator(RetryPolicy{MaxAttempts: 1})), githubAppConfig{
		AppID:         "321",
		WebhookSecret: secret,
		PrivateKey:    key,
		APIBase:       ghAPI.URL,
	})
	svc3.waitForResult = func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
		return ReviewResult{JobID: jobID, Status: StateCompleted, ModelStatus: "reviewed"}
	}
	rec3 := httptest.NewRecorder()
	svc3.webhookHandler().ServeHTTP(rec3, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec3.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on delivery 3, got %d", rec3.Code)
	}
	svc3.waitIdle()
	if postCalls.Load() != 2 {
		t.Fatalf("expected success comment posted after failure comment, got %d total posts", postCalls.Load())
	}

	commentsMu.Lock()
	if len(storedComments) != 2 {
		commentsMu.Unlock()
		t.Fatalf("expected 2 stored comments, got %d", len(storedComments))
	}
	firstBody, _ := storedComments[0]["body"].(string)
	secondBody, _ := storedComments[1]["body"].(string)
	commentsMu.Unlock()
	if !strings.HasPrefix(firstBody, failureMarker+"\n") {
		t.Fatalf("expected first comment to have failure marker, got:\n%s", firstBody)
	}
	if !strings.HasPrefix(secondBody, successMarker+"\n") {
		t.Fatalf("expected second comment to have success marker, got:\n%s", secondBody)
	}

	// Delivery 4 after success comment exists stops before diff fetch.
	beforeDiff := diffCalls.Load()
	rec4 := httptest.NewRecorder()
	svc3.webhookHandler().ServeHTTP(rec4, newSignedGitHubAppRequest("pull_request", secret, payload))
	if rec4.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on delivery 4, got %d", rec4.Code)
	}
	svc3.waitIdle()
	if diffCalls.Load() != beforeDiff || postCalls.Load() != 2 {
		t.Fatalf("expected success marker to block subsequent diff fetch and post")
	}
}

func TestGitHubAppCommentScanPagination(t *testing.T) {
	key := generateTestRSAKey(t)
	headSHA := "abababababababababababababababababababab"
	marker := githubAppReviewMarker("octo/repo", 88, headSHA)

	makePage := func(n int, includeMarker bool) []byte {
		items := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			body := fmt.Sprintf("filler comment %d", i)
			if includeMarker && i == n-1 {
				body = marker + "\n## Veriforge Review"
			}
			items = append(items, map[string]any{
				"body":                     body,
				"user":                     map[string]any{"type": "Bot", "login": "veriforge[bot]"},
				"performed_via_github_app": map[string]any{"id": 321},
			})
		}
		b, _ := json.Marshal(items)
		return b
	}

	t.Run("finds marker beyond page 5 when Link header is absent", func(t *testing.T) {
		var mu sync.Mutex
		var queries []string
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			queries = append(queries, r.URL.RawQuery)
			mu.Unlock()
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			w.Header().Set("Content-Type", "application/json")
			switch {
			case page >= 1 && page <= 6:
				_, _ = w.Write(makePage(100, false))
			case page == 7:
				_, _ = w.Write(makePage(25, true))
			default:
				_, _ = w.Write([]byte("[]"))
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{
			AppID:      "321",
			PrivateKey: key,
			APIBase:    ghAPI.URL,
		})
		found, err := svc.hasReviewComment(context.Background(), "tok", "octo", "repo", 88, marker)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !found {
			t.Fatal("expected marker on page 7 (>500 comments) to be found")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queries) != 7 {
			t.Fatalf("expected 7 page requests, got %d (%v)", len(queries), queries)
		}
		for i, q := range queries {
			want := fmt.Sprintf("per_page=100&page=%d", i+1)
			if q != want {
				t.Fatalf("query[%d] = %q, want %q", i, q, want)
			}
		}
	})

	t.Run("uses Link rel=last to scan newest comments first", func(t *testing.T) {
		var mu sync.Mutex
		var pages []int
		var ghAPI *httptest.Server
		ghAPI = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			mu.Lock()
			pages = append(pages, page)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/octo/repo/issues/88/comments?per_page=100&page=12>; rel="last"`, ghAPI.URL))
			switch page {
			case 1:
				_, _ = w.Write(makePage(100, false))
			case 12:
				_, _ = w.Write(makePage(40, true))
			default:
				_, _ = w.Write(makePage(100, false))
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{
			AppID:      "321",
			PrivateKey: key,
			APIBase:    ghAPI.URL,
		})
		found, err := svc.hasReviewComment(context.Background(), "tok", "octo", "repo", 88, marker)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !found {
			t.Fatal("expected marker on page 12 via rel=last scan to be found")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(pages) != 2 || pages[0] != 1 || pages[1] != 12 {
			t.Fatalf("expected pages [1, 12], got %v", pages)
		}
	})

	t.Run("stops honestly at maxCommentPages cap without spinning", func(t *testing.T) {
		var mu sync.Mutex
		var pages []int
		var ghAPI *httptest.Server
		ghAPI = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			mu.Lock()
			pages = append(pages, page)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/octo/repo/issues/88/comments?per_page=100&page=10>; rel="last"`, ghAPI.URL))
			_, _ = w.Write(makePage(100, false))
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(nil, githubAppConfig{
			AppID:      "321",
			PrivateKey: key,
			APIBase:    ghAPI.URL,
		})
		svc.maxCommentPages = 3
		found, err := svc.hasReviewComment(context.Background(), "tok", "octo", "repo", 88, marker)
		if err != nil {
			t.Fatalf("unexpected error at cap: %v", err)
		}
		if found {
			t.Fatal("expected found=false when marker is absent within cap")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(pages) != 3 || pages[0] != 1 || pages[1] != 10 || pages[2] != 9 {
			t.Fatalf("expected capped scan pages [1, 10, 9], got %v", pages)
		}
	})
}

func TestGitHubAppEndToEndPopulatesFullAndSiblingContext(t *testing.T) {
	secret := []byte("ctx-e2e-secret")
	key := generateTestRSAKey(t)
	headSHA := "2222222222222222222222222222222222222222"

	const testDiff = `diff --git a/pkg/handler.go b/pkg/handler.go
index 1111111..2222222 100644
--- a/pkg/handler.go
+++ b/pkg/handler.go
@@ -6,3 +6,4 @@
 func Handle(req string) bool {
-	return false
+	return verifyCaller(req)
 }
`
	const fullHandler = "package pkg\n\nfunc unchangedHelper() string {\n\treturn \"keep-visible\"\n}\n\nfunc Handle(req string) bool {\n\treturn verifyCaller(req)\n}\n"
	const siblingAuth = "package pkg\n\nconst apiKey = \"sk-live-secretvalue1234567890\"\n\nfunc verifyCaller(req string) bool {\n\treturn req != \"\"\n}\n"

	runCase := func(t *testing.T, enabled bool) (ReviewJob, int32) {
		t.Helper()
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILE_BYTES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_TOTAL_BYTES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT", "")
		if !enabled {
			t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED", "false")
		} else {
			t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED", "true")
		}
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
		openReviews := newIsolatedOpenReviewService(t, o)

		var aiMu sync.Mutex
		var capturedJob ReviewJob
		aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var job ReviewJob
			if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			aiMu.Lock()
			capturedJob = job
			aiMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job_id":       job.JobID,
				"status":       "completed",
				"model_status": "reviewed",
				"findings":     []any{},
			})
		}))
		defer aiServer.Close()

		worker := newWorkerTestWorker(o, aiServer.URL+"/v1/analyze")
		workerCtx, cancelWorker := context.WithCancel(context.Background())
		defer cancelWorker()
		go worker.run(workerCtx)

		var contentsHits atomic.Int32
		ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/app/installations/777/access_tokens":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"token":      "ghs_ctx_token",
					"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/pulls/9":
				if r.Header.Get("Accept") == "application/vnd.github.diff" {
					_, _ = io.WriteString(w, testDiff)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 9,
					"head":   map[string]any{"sha": headSHA},
					"base":   map[string]any{"repo": map[string]any{"private": false}},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/repo/issues/9/comments":
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodPost && r.URL.Path == "/repos/octo/repo/issues/9/comments":
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":1}`)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/octo/repo/contents"):
				contentsHits.Add(1)
				if r.URL.Query().Get("ref") != headSHA {
					http.Error(w, "wrong ref", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/octo/repo/contents/pkg/handler.go":
					_, _ = w.Write(encodeGitHubContentsFile(t, "pkg/handler.go", fullHandler))
				case "/repos/octo/repo/contents/pkg":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"name": "handler.go", "path": "pkg/handler.go", "type": "file", "size": len(fullHandler)},
						{"name": "auth.go", "path": "pkg/auth.go", "type": "file", "size": len(siblingAuth)},
						{"name": "handler_test.go", "path": "pkg/handler_test.go", "type": "file", "size": 50},
					})
				case "/repos/octo/repo/contents/pkg/auth.go":
					_, _ = w.Write(encodeGitHubContentsFile(t, "pkg/auth.go", siblingAuth))
				default:
					http.NotFound(w, r)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghAPI.Close()

		svc := newGitHubAppService(openReviews, githubAppConfig{
			AppID:         "321",
			WebhookSecret: secret,
			PrivateKey:    key,
			APIBase:       ghAPI.URL,
			ReviewTimeout: 30 * time.Second,
		})

		payload, _ := json.Marshal(map[string]any{
			"action":       "opened",
			"installation": map[string]any{"id": 777},
			"repository":   map[string]any{"full_name": "octo/repo"},
			"sender":       map[string]any{"type": "User", "login": "alice"},
			"pull_request": map[string]any{
				"number": 9,
				"draft":  false,
				"head":   map[string]any{"sha": headSHA},
			},
		})
		rec := httptest.NewRecorder()
		svc.webhookHandler().ServeHTTP(rec, newSignedGitHubAppRequest("pull_request", secret, payload))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d %s", rec.Code, rec.Body.String())
		}
		svc.waitIdle()

		aiMu.Lock()
		defer aiMu.Unlock()
		return capturedJob, contentsHits.Load()
	}

	t.Run("enabled upgrades modified file and attaches masked sibling context", func(t *testing.T) {
		job, hits := runCase(t, true)
		if hits < 3 {
			t.Fatalf("expected GitHub Contents API calls, got %d", hits)
		}
		if len(job.Contents) != 1 || !strings.Contains(job.Contents[0].Content, "unchangedHelper") {
			t.Fatalf("expected full modified file in job.Contents, got %+v", job.Contents)
		}
		if len(job.ContextFiles) != 1 || job.ContextFiles[0].Path != "pkg/auth.go" {
			t.Fatalf("expected sibling pkg/auth.go in job.ContextFiles, got %+v", job.ContextFiles)
		}
		if strings.Contains(job.ContextFiles[0].Content, "sk-live-secretvalue1234567890") {
			t.Fatalf("secret leaked in job.ContextFiles: %s", job.ContextFiles[0].Content)
		}
		if !strings.Contains(job.ContextFiles[0].Content, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] in job.ContextFiles: %s", job.ContextFiles[0].Content)
		}
	})

	t.Run("disabled flag skips all GitHub Contents API calls", func(t *testing.T) {
		job, hits := runCase(t, false)
		if hits != 0 {
			t.Fatalf("expected 0 GitHub Contents API calls when disabled, got %d", hits)
		}
		if len(job.ContextFiles) != 0 {
			t.Fatalf("expected empty job.ContextFiles when disabled, got %+v", job.ContextFiles)
		}
		if len(job.Contents) != 1 || strings.Contains(job.Contents[0].Content, "unchangedHelper") {
			t.Fatalf("expected diff-only excerpt when disabled, got %+v", job.Contents)
		}
	})
}
