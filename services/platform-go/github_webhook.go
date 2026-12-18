package main

import (
	"bufio"
	"context"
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
	"time"
)

// GitHubWebhookConfig is intentionally scoped to the GitHub adapter. It does not
// change the shared review contracts; mapped jobs use the existing ReviewJob.
// commentRecorder records comparator review comments as bug-bank candidate
// entries. The webhook keeps only this narrow interface so adapter tests can
// exercise routing without a live dataset store.
type commentRecorder interface {
	record(githubCommentEvent, string) recordOutcome
}

// githubWebhookContextFetcher fetches bounded, secret-masked repository context
// for pull_request webhook deliveries. Implementations must be fail-open.
type githubWebhookContextFetcher interface {
	FetchPullRequestContext(ctx context.Context, repository string, prNumber int, headSHA string) []ReviewContentItem
}

type GitHubWebhookConfig struct {
	Secret       []byte
	Clock        func() time.Time
	MaxSkew      time.Duration
	MaxBodyBytes int64
	AllowedRepos map[string]bool
	// TenantID is the configured owner for jobs accepted from this webhook.
	// GitHub does not provide tenant identity; deployments must bind the
	// installation/repository allowlist to one tenant at this boundary.
	TenantID              string
	TrustedRelayFreshness bool
	// Recorder, when configured, turns comparator review comments into
	// bug-bank candidate entries. Comment events are rejected when it is
	// nil. It never submits jobs, so the tenant quota below does not apply.
	Recorder commentRecorder
	// ContextFetcher, when configured, enriches pull_request jobs with bounded
	// full-file and related-file repository context at the PR head SHA.
	ContextFetcher githubWebhookContextFetcher
}

const (
	defaultWebhookMaxSkew = 5 * time.Minute
	maxWebhookMaxSkew     = 24 * time.Hour
	// githubWebhookSyncContextBudget bounds optional synchronous context
	// enrichment on /v1/webhooks/github well below GitHub's 10-second webhook
	// delivery timeout so slow upstream responses never fail delivery.
	githubWebhookSyncContextBudget = 4 * time.Second
)

// webhookExistingJobLookup is optionally implemented by *Orchestrator so
// duplicate webhook deliveries return the original admitted job without
// re-fetching context or failing fingerprint comparison when fail-open
// context results differ on replay.
type webhookExistingJobLookup interface {
	snapshotOwned(id, tenant string) (ReviewResult, string, string, bool)
	job(jobID string) (ReviewJob, bool)
}

func sameWebhookJobIdentity(a, b ReviewJob) bool {
	if a.JobID != b.JobID || a.Repository != b.Repository || a.CommitSHA != b.CommitSHA || a.Mode != b.Mode {
		return false
	}
	if (a.PullRequest == nil) != (b.PullRequest == nil) {
		return false
	}
	if a.PullRequest != nil && *a.PullRequest != *b.PullRequest {
		return false
	}
	return true
}

func lookupDuplicateWebhookJob(o githubWebhookSubmitter, job ReviewJob, tenant string) (ReviewResult, bool) {
	lookup, ok := o.(webhookExistingJobLookup)
	if !ok {
		return ReviewResult{}, false
	}
	existingJob, found := lookup.job(scopedJobID(job.JobID, tenant))
	if !found || !sameWebhookJobIdentity(existingJob, job) {
		return ReviewResult{}, false
	}
	result, _, owner, ok := lookup.snapshotOwned(job.JobID, tenant)
	if !ok || owner != tenant {
		return ReviewResult{}, false
	}
	return result, true
}

// githubWebhookSubmitter is the narrow queue boundary used by the webhook
// adapter. Keeping the handler dependent on this interface lets queue errors
// be tested without coupling adapter tests to Orchestrator internals.
type githubWebhookSubmitter interface {
	SubmitOwned(ReviewJob, string, string) (ReviewResult, bool, error)
	SubmitOwnedWithReservation(ReviewJob, string, string, func() bool) (ReviewResult, bool, error)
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

func verifyNativeGitHubSignature(secret, body []byte, header string) bool {
	if len(secret) == 0 || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || len(provided) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

func verifyGitHubSignature(secret, body []byte, timestamp, delivery, event, header string) bool {
	if len(secret) == 0 || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || len(provided) != sha256.Size {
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
		c.MaxSkew = defaultWebhookMaxSkew
	} else if c.MaxSkew > maxWebhookMaxSkew {
		c.MaxSkew = maxWebhookMaxSkew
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
	return githubWebhookHandlerWithAdmission(o, config, nil, nil)
}

func githubWebhookHandlerWithAuthorizer(o githubWebhookSubmitter, authorizer *Authorizer, config GitHubWebhookConfig) http.HandlerFunc {
	return githubWebhookHandlerWithAdmission(o, config, func(tenant, repository string) bool {
		return authorizer.ReserveWebhook(tenant, repository)
	}, authorizer.Release)
}

func githubWebhookHandlerWithAdmission(o githubWebhookSubmitter, config GitHubWebhookConfig, reserve func(string, string) bool, release func(string)) http.HandlerFunc {
	config = config.normalize()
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
		validSignature := false
		if config.TrustedRelayFreshness {
			if timestamp == "" {
				writeError(w, http.StatusUnauthorized, "invalid_timestamp", "webhook timestamp is required")
				return
			}
			if err := parseWebhookTimestamp(timestamp, config.Clock(), config.MaxSkew); err != nil {
				writeError(w, http.StatusUnauthorized, "invalid_timestamp", err.Error())
				return
			}
			validSignature = verifyGitHubSignature(config.Secret, body, timestamp, delivery, event, r.Header.Get("X-Hub-Signature-256"))
		} else {
			// Native GitHub signs only the raw body. Delivery/event are routing metadata,
			// never freshness or authenticity claims; dedupe below uses the body digest.
			validSignature = verifyNativeGitHubSignature(config.Secret, body, r.Header.Get("X-Hub-Signature-256"))
		}
		if !validSignature {
			writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is invalid")
			return
		}
		if event == "pull_request_review_comment" || event == "issue_comment" {
			handleCommentDelivery(w, config, event, body)
			return
		}
		job, err := mapGitHubWebhook(event, delivery, body)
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
		// Trusted-relay signatures authenticate the delivery metadata, so relay
		// deliveries can be deduplicated by delivery ID. Native GitHub signs only
		// the body; there the authenticated body digest must form replay identity
		// because delivery metadata is unsigned and caller-controlled.
		dedupeID := delivery
		keyPrefix := "github:delivery:"
		if !config.TrustedRelayFreshness {
			bodySum := sha256.Sum256(body)
			dedupeID = hex.EncodeToString(bodySum[:])
			keyPrefix = "github:body:"
		}
		idempotencyKey := keyPrefix + event + ":" + dedupeID
		job.JobID = "github:" + event + ":" + dedupeID
		if event == "pull_request" && config.ContextFetcher != nil && job.PullRequest != nil {
			if existing, ok := lookupDuplicateWebhookJob(o, job, config.TenantID); ok {
				writeJSON(w, http.StatusOK, existing)
				return
			}
			fetchCtx, fetchCancel := context.WithTimeout(r.Context(), githubWebhookSyncContextBudget)
			contextFiles := config.ContextFetcher.FetchPullRequestContext(fetchCtx, job.Repository, *job.PullRequest, job.CommitSHA)
			fetchCancel()
			job.ContextFiles = sanitizeWebhookContextFiles(contextFiles)
		}
		reserved := false
		result, duplicate, err := o.SubmitOwnedWithReservation(job, idempotencyKey, config.TenantID, func() bool {
			if reserve == nil {
				reserved = true // direct adapter tests use an intentionally unconfigured queue
				return true
			}
			reserved = reserve(config.TenantID, job.Repository)
			return reserved
		})
		if err != nil && reserved && release != nil && !isUncertainPersistence(err) {
			release(config.TenantID)
		}
		if err != nil {
			if errors.Is(err, errTenantQuotaExceeded) || errors.Is(err, errTenantOwnership) {
				writeError(w, http.StatusForbidden, "webhook_forbidden", "webhook tenant admission is not authorized")
				return
			}
			if errors.Is(err, errLifecycleCapacity) {
				writeError(w, http.StatusConflict, "lifecycle_capacity_exceeded", err.Error())
				return
			}
			// A conflicting delivery key is permanent unless the conflict came
			// from a concurrent replay whose fail-open context fetch differed.
			if errors.Is(err, errIdempotencyConflict) || strings.Contains(err.Error(), "job_id already exists") {
				if config.ContextFetcher != nil {
					if existing, ok := lookupDuplicateWebhookJob(o, job, config.TenantID); ok {
						writeJSON(w, http.StatusOK, existing)
						return
					}
				}
				writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
				return
			}
			writeError(w, http.StatusServiceUnavailable, "webhook_retryable", "webhook could not be queued; retry with the same delivery id")
			return
		}
		if duplicate {
			writeJSON(w, http.StatusOK, result)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	}
}

// handleCommentDelivery processes comparator review comment events. These
// deliveries never enter the review queue: they either become a bug-bank
// candidate entry or are ignored, and they do not consume tenant quota.
// Signature verification already ran on the raw body before this point.
func handleCommentDelivery(w http.ResponseWriter, config GitHubWebhookConfig, event string, body []byte) {
	if config.Recorder == nil {
		writeError(w, http.StatusBadRequest, "unsupported_webhook", "comparator comment recording is not configured")
		return
	}
	var comment githubCommentEvent
	var err error
	switch event {
	case "pull_request_review_comment":
		comment, err = parseReviewCommentEvent(body)
	case "issue_comment":
		comment, err = parseIssueCommentEvent(body)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "unsupported_webhook", err.Error())
		return
	}
	if len(config.AllowedRepos) == 0 || !config.AllowedRepos[comment.Repository] {
		writeError(w, http.StatusForbidden, "webhook_forbidden", "repository is not authorized for webhook processing")
		return
	}
	// Comment recording reads tenant-owned reports; without a configured
	// tenant it could match another tenant's report for the same head, so
	// the same tenant admission rule as review deliveries applies here.
	if strings.TrimSpace(config.TenantID) == "" {
		writeError(w, http.StatusForbidden, "webhook_forbidden", "webhook tenant ownership is not configured")
		return
	}
	outcome := config.Recorder.record(comment, event)
	writeJSON(w, outcome.status, outcome.body)
}

func githubWebhookConfigFromEnv() GitHubWebhookConfig {
	allowed := make(map[string]bool)
	for _, repository := range strings.Split(os.Getenv("VERIFORGE_GITHUB_ALLOWED_REPOSITORIES"), ",") {
		if repository = strings.TrimSpace(repository); repository != "" {
			allowed[repository] = true
		}
	}
	maxSkew := defaultWebhookMaxSkew
	if value := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_MAX_SKEW")); value != "" {
		if parsed, err := time.ParseDuration(value); err == nil && parsed > 0 && parsed <= maxWebhookMaxSkew {
			maxSkew = parsed
		}
	}
	trustedRelay := false
	switch strings.ToLower(strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_TRUSTED_RELAY_FRESHNESS"))) {
	case "1", "true", "yes":
		trustedRelay = true
	}
	var contextFetcher githubWebhookContextFetcher
	ctxCfg := githubContextConfigFromEnv()
	if ctxCfg.Enabled {
		if token := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_TOKEN")); token != "" {
			apiBase := defaultGitHubAppAPIBase
			if rawBase := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_API_BASE")); rawBase != "" {
				if validated, err := validateGitHubAppAPIBase(rawBase); err == nil {
					apiBase = validated
				} else {
					apiBase = ""
				}
			}
			if apiBase != "" {
				contextFetcher = newGitHubWebhookContextFetcher(apiBase, token, ctxCfg)
			}
		}
	}
	return GitHubWebhookConfig{
		Secret:                []byte(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_SECRET")),
		AllowedRepos:          allowed,
		TenantID:              strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_TENANT")),
		MaxSkew:               maxSkew,
		TrustedRelayFreshness: trustedRelay,
		ContextFetcher:        contextFetcher,
	}
}
