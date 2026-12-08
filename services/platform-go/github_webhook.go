package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHubWebhookConfig is intentionally scoped to the GitHub adapter. It does not
// change the shared review contracts; mapped jobs use the existing ReviewJob.
type GitHubWebhookConfig struct {
	Secret       []byte
	Clock        func() time.Time
	MaxSkew      time.Duration
	MaxBodyBytes int64
	AllowedRepos map[string]bool
	// TenantID is the configured owner for jobs accepted from this webhook.
	// GitHub does not provide tenant identity; deployments must bind the
	// installation/repository allowlist to one tenant at this boundary.
	TenantID string
}

// githubWebhookSubmitter is the narrow queue boundary used by the webhook
// adapter. Keeping the handler dependent on this interface lets queue errors
// be tested without coupling adapter tests to Orchestrator internals.
type githubWebhookSubmitter interface {
	SubmitOwned(ReviewJob, string, string) (ReviewResult, bool, error)
}

type githubWebhookEvent struct {
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
	Action      string `json:"action"`
	PullRequest *struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	CheckRun *struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		HeadSHA      string `json:"head_sha"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
	} `json:"check_run"`
}

type webhookDeliveryStore struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newWebhookDeliveryStore() *webhookDeliveryStore {
	return &webhookDeliveryStore{seen: make(map[string]time.Time)}
}

// claim returns false for a currently retained delivery. A key is only claimed
// after the downstream submission succeeds, so 5xx responses are retryable.
func (s *webhookDeliveryStore) claim(key string, now time.Time, retention time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for existing, at := range s.seen {
		if now.Sub(at) >= retention {
			delete(s.seen, existing)
		}
	}
	if _, exists := s.seen[key]; exists {
		return false
	}
	s.seen[key] = now
	return true
}

func validGitHubSignatureHeader(header string) ([]byte, bool) {
	if !strings.HasPrefix(header, "sha256=") {
		return nil, false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || len(provided) != sha256.Size {
		return nil, false
	}
	return provided, true
}

func verifyNativeGitHubSignature(secret, body []byte, header string) bool {
	provided, ok := validGitHubSignatureHeader(header)
	if len(secret) == 0 || !ok {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

func verifyEnvelopeGitHubSignature(secret, body []byte, timestamp, delivery, event, header string) bool {
	provided, ok := validGitHubSignatureHeader(header)
	if len(secret) == 0 || !ok {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(delivery))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(event))
	return hmac.Equal(provided, mac.Sum(nil))
}

func (c GitHubWebhookConfig) normalize() GitHubWebhookConfig {
	if c.Clock == nil {
		c.Clock = time.Now
	}
	if c.MaxSkew <= 0 {
		c.MaxSkew = 5 * time.Minute
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 1 << 20
	}
	return c
}

func readWebhookBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if r.ContentLength > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	reader := bufio.NewReader(http.MaxBytesReader(w, r.Body, limit))
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	return body, nil
}

func parseWebhookTimestamp(value string, now time.Time, maxSkew time.Duration) error {
	seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return errors.New("invalid webhook timestamp")
	}
	stamp := time.Unix(seconds, 0)
	if stamp.Before(now.Add(-maxSkew)) || stamp.After(now.Add(maxSkew)) {
		return errors.New("webhook timestamp is outside the replay window")
	}
	return nil
}

func mapGitHubWebhook(event, delivery string, body []byte) (ReviewJob, error) {
	var payload githubWebhookEvent
	if err := json.Unmarshal(body, &payload); err != nil {
		return ReviewJob{}, errors.New("invalid GitHub webhook JSON")
	}
	if payload.Repository.FullName == "" {
		return ReviewJob{}, errors.New("webhook repository is required")
	}
	job := ReviewJob{JobID: "github:" + event + ":" + delivery, Repository: payload.Repository.FullName, Mode: "review"}
	switch event {
	case "pull_request":
		if payload.PullRequest == nil || payload.PullRequest.Number < 1 || payload.PullRequest.Head.SHA == "" {
			return ReviewJob{}, errors.New("pull_request number and head sha are required")
		}
		if payload.Action != "opened" && payload.Action != "reopened" && payload.Action != "synchronize" {
			return ReviewJob{}, errors.New("unsupported pull_request action")
		}
		job.PullRequest = &payload.PullRequest.Number
		job.CommitSHA = payload.PullRequest.Head.SHA
	case "check_run":
		if payload.CheckRun == nil || payload.CheckRun.ID < 1 || payload.CheckRun.HeadSHA == "" {
			return ReviewJob{}, errors.New("check_run id and head sha are required")
		}
		if payload.Action != "requested" && payload.Action != "rerequested" {
			return ReviewJob{}, errors.New("unsupported check_run action")
		}
		job.CommitSHA = payload.CheckRun.HeadSHA
		if len(payload.CheckRun.PullRequests) > 0 && payload.CheckRun.PullRequests[0].Number > 0 {
			job.PullRequest = &payload.CheckRun.PullRequests[0].Number
		}
	default:
		return ReviewJob{}, errors.New("unsupported GitHub event")
	}
	return job, nil
}

func githubWebhookHandlerWith(o githubWebhookSubmitter, config GitHubWebhookConfig) http.HandlerFunc {
	config = config.normalize()
	store := newWebhookDeliveryStore()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "webhook requires POST")
			return
		}
		body, err := readWebhookBody(w, r, config.MaxBodyBytes)
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "webhook body exceeds the maximum size")
			return
		}
		timestamp := strings.TrimSpace(r.Header.Get("X-Veriforge-Timestamp"))
		delivery := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
		event := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
		if delivery == "" || event == "" {
			writeError(w, http.StatusBadRequest, "missing_webhook_headers", "GitHub delivery and event headers are required")
			return
		}
		signature := r.Header.Get("X-Hub-Signature-256")
		if timestamp == "" {
			if !verifyNativeGitHubSignature(config.Secret, body, signature) {
				writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is invalid")
				return
			}
		} else {
			if err := parseWebhookTimestamp(timestamp, config.Clock(), config.MaxSkew); err != nil {
				writeError(w, http.StatusUnauthorized, "invalid_timestamp", err.Error())
				return
			}
			if !verifyEnvelopeGitHubSignature(config.Secret, body, timestamp, delivery, event, signature) {
				writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is invalid")
				return
			}
		}
		// GitHub signs the body but not its metadata headers. Derive the
		// idempotency identity from the authenticated body instead of trusting
		// the unsigned delivery ID for replay protection.
		bodySum := sha256.Sum256(body)
		bodyDigest := hex.EncodeToString(bodySum[:])
		job, err := mapGitHubWebhook(event, bodyDigest, body)
		if err != nil {
			writeError(w, http.StatusBadRequest, "unsupported_webhook", err.Error())
			return
		}
		if len(config.AllowedRepos) == 0 || !config.AllowedRepos[job.Repository] {
			writeError(w, http.StatusForbidden, "webhook_forbidden", "repository is not authorized for webhook processing")
			return
		}
		if strings.TrimSpace(config.TenantID) == "" {
			writeError(w, http.StatusForbidden, "webhook_forbidden", "webhook tenant ownership is not configured")
			return
		}
		result, duplicate, err := o.SubmitOwned(job, "github:"+bodyDigest, config.TenantID)
		if err != nil {
			// A conflicting delivery key is permanent; downstream failures are retryable.
			if strings.Contains(err.Error(), "idempotency key") {
				writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
				return
			}
			writeError(w, http.StatusServiceUnavailable, "webhook_retryable", "webhook could not be queued; retry with the same delivery id")
			return
		}
		if duplicate || !store.claim(bodyDigest, config.Clock(), 24*time.Hour) {
			writeJSON(w, http.StatusOK, result)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	}
}

func githubWebhookConfigFromEnv() GitHubWebhookConfig {
	allowed := make(map[string]bool)
	for _, repository := range strings.Split(os.Getenv("VERIFORGE_GITHUB_ALLOWED_REPOSITORIES"), ",") {
		if repository = strings.TrimSpace(repository); repository != "" {
			allowed[repository] = true
		}
	}
	return GitHubWebhookConfig{Secret: []byte(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_SECRET")), AllowedRepos: allowed, TenantID: strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_TENANT"))}
}
