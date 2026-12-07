package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	githubWebhookPath     = "/v1/webhooks/github"
	maxGitHubWebhookBytes = 1 << 20
	deliveryReplayTTL     = 24 * time.Hour
	githubCheckRunName    = "veriforge/review"
)

type githubWebhook struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
}

type webhookDelivery struct {
	Fingerprint string
	Result      ReviewResult
	ExpiresAt   time.Time
}

type GitHubWebhook struct {
	mu         sync.Mutex
	secret     []byte
	replayTTL  time.Duration
	deliveries map[string]webhookDelivery
	o          *Orchestrator
}

func NewGitHubWebhook(secret string, o *Orchestrator) *GitHubWebhook {
	return &GitHubWebhook{secret: []byte(secret), replayTTL: deliveryReplayTTL, deliveries: make(map[string]webhookDelivery), o: o}
}

func (h *GitHubWebhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "webhook requires POST")
		return
	}
	if len(h.secret) == 0 {
		writeError(w, http.StatusServiceUnavailable, "webhook_not_configured", "GitHub webhook secret is not configured")
		return
	}
	deliveryID := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
	if deliveryID == "" {
		writeError(w, http.StatusBadRequest, "missing_delivery_id", "X-GitHub-Delivery is required")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGitHubWebhookBytes))
	if err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "webhook body exceeds the maximum size")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_webhook", "webhook body is invalid")
		}
		return
	}
	if !verifyGitHubSignature(body, r.Header.Get("X-Hub-Signature-256"), h.secret) {
		writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is invalid")
		return
	}
	fingerprint := sha256.Sum256(body)
	fingerprintText := hex.EncodeToString(fingerprint[:])

	h.mu.Lock()
	now := time.Now()
	for id, delivery := range h.deliveries {
		if !now.Before(delivery.ExpiresAt) {
			delete(h.deliveries, id)
		}
	}
	if existing, ok := h.deliveries[deliveryID]; ok {
		h.mu.Unlock()
		if existing.Fingerprint != fingerprintText {
			writeError(w, http.StatusConflict, "delivery_conflict", "delivery ID was used with a different payload")
			return
		}
		w.Header().Set("X-Veriforge-Replay", "true")
		writeJSON(w, http.StatusOK, existing.Result)
		return
	}
	h.mu.Unlock()

	var event githubWebhook
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	if err := decoder.Decode(&event); err != nil || event.Repository.FullName == "" || event.PullRequest.Number < 1 || len(event.PullRequest.Head.SHA) < 7 {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "webhook payload is invalid")
		return
	}
	if event.Action != "opened" && event.Action != "reopened" && event.Action != "synchronize" {
		result := ReviewResult{JobID: "", Status: StateCompleted, Findings: []ReviewFinding{}}
		h.mu.Lock()
		h.deliveries[deliveryID] = webhookDelivery{Fingerprint: fingerprintText, Result: result, ExpiresAt: now.Add(h.replayTTL)}
		h.mu.Unlock()
		w.Header().Set("X-Veriforge-Event", "ignored")
		writeJSON(w, http.StatusAccepted, result)
		return
	}
	job := ReviewJob{JobID: "github-" + deliveryID, Repository: event.Repository.FullName, PullRequest: &event.PullRequest.Number, CommitSHA: event.PullRequest.Head.SHA, Mode: "review"}
	result, duplicate, err := h.o.Submit(job, "github:"+deliveryID)
	if err != nil {
		writeError(w, http.StatusConflict, "delivery_conflict", err.Error())
		return
	}
	// Record only after signature and payload validation, so invalid requests never consume a delivery ID.
	h.mu.Lock()
	h.deliveries[deliveryID] = webhookDelivery{Fingerprint: fingerprintText, Result: result, ExpiresAt: now.Add(h.replayTTL)}
	h.mu.Unlock()
	w.Header().Set("X-Veriforge-Event", "accepted")
	if duplicate {
		w.Header().Set("X-Veriforge-Replay", "true")
		writeJSON(w, http.StatusOK, result)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

func verifyGitHubSignature(payload []byte, header string, secret []byte) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) || len(header) != len(prefix)+sha256.Size*2 {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(payload)
	return hmac.Equal(provided, mac.Sum(nil))
}

type CheckRunStatus struct {
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	DetailsURL string `json:"details_url,omitempty"`
}

func checkRunFor(result ReviewResult, sha string) CheckRunStatus {
	status := "queued"
	conclusion := ""
	switch result.Status {
	case StateRunning:
		status = "in_progress"
	case StateCompleted:
		status, conclusion = "completed", "success"
	case StateFailed:
		status, conclusion = "completed", "failure"
	case StateCancelled:
		status, conclusion = "completed", "cancelled"
	}
	return CheckRunStatus{Name: githubCheckRunName, HeadSHA: sha, Status: status, Conclusion: conclusion}
}

// RetryDelivery invokes a bounded delivery operation. The callback owns transport and
// must return an error only when the delivery should be retried.
func RetryDelivery(policy RetryPolicy, deliver func(attempt int) error, sleep func(time.Duration)) error {
	policy = policy.normalize()
	for attempt := 1; attempt <= policy.MaxAttempts; attempt++ {
		if err := deliver(attempt); err == nil {
			return nil
		} else if attempt == policy.MaxAttempts {
			return fmt.Errorf("delivery failed after %d attempts: %w", attempt, err)
		}
		if sleep != nil {
			sleep(policy.Backoff * time.Duration(1<<(attempt-1)))
		}
	}
	return errors.New("delivery retry exhausted")
}
