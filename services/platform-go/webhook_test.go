package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const webhookSecret = "test-webhook-secret"

func signedWebhookRequest(body, delivery string) *http.Request {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, githubWebhookPath, strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

func withWebhookSecret(t *testing.T) {
	t.Helper()
	previous, present := os.LookupEnv("VERIFORGE_GITHUB_WEBHOOK_SECRET")
	if err := os.Setenv("VERIFORGE_GITHUB_WEBHOOK_SECRET", webhookSecret); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv("VERIFORGE_GITHUB_WEBHOOK_SECRET", previous)
		} else {
			_ = os.Unsetenv("VERIFORGE_GITHUB_WEBHOOK_SECRET")
		}
	})
}

func TestGitHubWebhookAcceptsSignedPullRequestAndReplaysSafely(t *testing.T) {
	withWebhookSecret(t)
	handler := newHandler()
	body := `{"action":"synchronize","repository":{"full_name":"org/repo"},"pull_request":{"number":26,"head":{"sha":"abcdef1234567"}}}`

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, signedWebhookRequest(body, "delivery-1"))
	if first.Code != http.StatusAccepted || first.Header().Get("X-Veriforge-Event") != "accepted" {
		t.Fatalf("first response = %d %s", first.Code, first.Body.String())
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, signedWebhookRequest(body, "delivery-1"))
	if second.Code != http.StatusOK || second.Header().Get("X-Veriforge-Replay") != "true" {
		t.Fatalf("replay response = %d headers=%v body=%s", second.Code, second.Header(), second.Body.String())
	}
	if second.Body.String() != first.Body.String() {
		t.Fatalf("replay changed canonical result: first=%s second=%s", first.Body.String(), second.Body.String())
	}
}

func TestGitHubWebhookRejectsSecurityFailuresAndNeverConsumesDelivery(t *testing.T) {
	withWebhookSecret(t)
	handler := newHandler()
	body := `{"action":"opened","repository":{"full_name":"org/repo"},"pull_request":{"number":1,"head":{"sha":"abcdef1234567"}}}`
	bad := signedWebhookRequest(body, "delivery-2")
	bad.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, bad)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d", rec.Code)
	}
	missing := signedWebhookRequest(body, "")
	missing.Header.Del("X-GitHub-Delivery")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, missing)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing delivery status = %d", rec.Code)
	}
	malformed := signedWebhookRequest(`{"action":"opened"}`, "delivery-3")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, malformed)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed payload status = %d", rec.Code)
	}
}

func TestGitHubWebhookRejectsConflictingReplayAndIgnoresUnsupportedAction(t *testing.T) {
	withWebhookSecret(t)
	handler := newHandler()
	firstBody := `{"action":"opened","repository":{"full_name":"org/repo"},"pull_request":{"number":1,"head":{"sha":"abcdef1234567"}}}`
	secondBody := `{"action":"closed","repository":{"full_name":"org/repo"},"pull_request":{"number":1,"head":{"sha":"abcdef1234567"}}}`
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, signedWebhookRequest(firstBody, "delivery-4"))
	conflict := httptest.NewRecorder()
	handler.ServeHTTP(conflict, signedWebhookRequest(secondBody, "delivery-4"))
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflicting replay status = %d", conflict.Code)
	}
	ignored := httptest.NewRecorder()
	handler.ServeHTTP(ignored, signedWebhookRequest(secondBody, "delivery-5"))
	if ignored.Code != http.StatusAccepted || ignored.Header().Get("X-Veriforge-Event") != "ignored" {
		t.Fatalf("ignored event = %d headers=%v", ignored.Code, ignored.Header())
	}
}

func TestCheckRunStatusContractMapping(t *testing.T) {
	cases := []struct {
		state, status, conclusion string
	}{
		{string(StateQueued), "queued", ""},
		{string(StateRunning), "in_progress", ""},
		{string(StateCompleted), "completed", "success"},
		{string(StateFailed), "completed", "failure"},
		{string(StateCancelled), "completed", "cancelled"},
	}
	for _, tc := range cases {
		got := checkRunFor(ReviewResult{Status: JobState(tc.state)}, "abcdef1234567")
		if got.Name != githubCheckRunName || got.HeadSHA != "abcdef1234567" || got.Status != tc.status || got.Conclusion != tc.conclusion {
			t.Fatalf("%s mapped to %#v", tc.state, got)
		}
	}
}

func TestRetryDeliveryIsBoundedAndBacksOff(t *testing.T) {
	attempts := 0
	var waits []time.Duration
	err := RetryDelivery(RetryPolicy{MaxAttempts: 3, Backoff: time.Second}, func(attempt int) error {
		attempts++
		if attempt < 3 {
			return errors.New("temporary")
		}
		return nil
	}, func(delay time.Duration) { waits = append(waits, delay) })
	if err != nil || attempts != 3 || len(waits) != 2 || waits[0] != time.Second || waits[1] != 2*time.Second {
		t.Fatalf("retry success: err=%v attempts=%d waits=%v", err, attempts, waits)
	}
	attempts = 0
	err = RetryDelivery(RetryPolicy{MaxAttempts: 2}, func(int) error { attempts++; return errors.New("permanent") }, nil)
	if err == nil || attempts != 2 {
		t.Fatalf("retry exhaustion: err=%v attempts=%d", err, attempts)
	}
}
