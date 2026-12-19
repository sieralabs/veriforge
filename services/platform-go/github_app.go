package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultGitHubAppAPIBase           = "https://api.github.com"
	defaultGitHubAppPublicBaseURL     = "https://veriforge.sieralabs.com"
	defaultGitHubAppMaxReviewsPerHour = 20
	defaultGitHubAppConcurrency       = 4
	defaultGitHubAppQueueSize         = 32
	// Background reviews can take well over 15 minutes when queued behind
	// worker concurrency or running chunked primary+fallback model calls. Give
	// the post-submission wait loop a bounded 60-minute budget and keep
	// GitHub API preparation and comment posting separately bounded.
	defaultGitHubAppReviewTimeout   = 60 * time.Minute
	githubAppPrepTimeout            = 2 * time.Minute
	githubAppPostTimeout            = 2 * time.Minute
	githubAppPrepRetryAttempts      = 3
	githubAppRetryBaseDelay         = 200 * time.Millisecond
	githubAppRetryMaxDelay          = 2 * time.Second
	defaultGitHubAppMaxCommentPages = 50

	githubAppMaxWebhookBodyBytes     = int64(1 << 20)
	githubAppMaxPrivateKeyBytes      = int64(64 << 10)
	githubAppMaxAPIResponseBytes     = int64(4 << 20)
	githubAppJWTClockSkew            = 60 * time.Second
	githubAppJWTLifetime             = 9 * time.Minute
	githubAppTokenRefreshMargin      = 5 * time.Minute
	githubAppMaxTokenCacheEntries    = 1000
	githubAppCommentPageSize         = 100
	githubAppMaxCommentFindings      = 20
	githubAppMaxCommentTitleRunes    = 240
	githubAppMaxCommentEvidenceRunes = 240
	githubAppMaxCommentRunes         = 48000
	githubAppMaxCommentBytes         = 60000
	githubAppMinRSAKeyBits           = 2048

	githubAppAPIVersion = "2022-11-28"
	githubAppUserAgent  = "veriforge-github-app"
)

type githubAppConfig struct {
	AppID             string
	WebhookSecret     []byte
	PrivateKey        *rsa.PrivateKey
	APIBase           string
	PublicBaseURL     string
	MaxReviewsPerHour int
	Concurrency       int
	QueueSize         int
	ReviewTimeout     time.Duration
	ContextConfig     *githubContextConfig
}

type githubAppCachedToken struct {
	token     string
	expiresAt time.Time
}

type githubAppService struct {
	openReviews     *openReviewService
	outcomes        *outcomeBankService
	webhookSecret   []byte
	appID           string
	privateKey      *rsa.PrivateKey
	apiBase         string
	apiBaseURL      *url.URL
	publicBaseURL   string
	client          *http.Client
	contextFetcher  *githubContextFetcher
	limiter         *ipRateLimiter
	concurrency     int
	queueSize       int
	reviewTimeout   time.Duration
	maxCommentPages int
	retryBaseDelay  time.Duration
	now             func() time.Time
	waitForResult   func(ctx context.Context, jobID string, timeout time.Duration) ReviewResult

	tokenMu sync.Mutex
	tokens  map[int64]githubAppCachedToken

	queueMu  sync.Mutex
	running  int
	pending  []githubAppReviewRequest
	inFlight map[string]struct{}

	bgWG sync.WaitGroup
}

type githubAppWebhookPayload struct {
	Action       string `json:"action"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Repository *struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"repository"`
	Sender *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"sender"`
	PullRequest *struct {
		Number int  `json:"number"`
		Draft  bool `json:"draft"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int `json:"number"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		ID          int64  `json:"id"`
		Body        string `json:"body"`
		Path        string `json:"path"`
		InReplyToID int64  `json:"in_reply_to_id"`
	} `json:"comment"`
}

func (s *githubAppService) setOutcomeBank(outcomes *outcomeBankService) {
	if s == nil {
		return
	}
	s.outcomes = outcomes
}

type githubAppReviewRequest struct {
	InstallationID int64
	Owner          string
	Repo           string
	FullName       string
	Private        bool
	PullRequest    int
	HeadSHA        string
}

type githubAppPullMetadata struct {
	HeadSHA string
	Private bool
}

func newGitHubAppServiceFromEnv(openReviews *openReviewService) *githubAppService {
	return newGitHubAppService(openReviews, githubAppConfigFromEnv())
}

func githubAppConfigFromEnv() githubAppConfig {
	cfg := githubAppConfig{
		APIBase:           defaultGitHubAppAPIBase,
		PublicBaseURL:     defaultGitHubAppPublicBaseURL,
		MaxReviewsPerHour: defaultGitHubAppMaxReviewsPerHour,
		Concurrency:       defaultGitHubAppConcurrency,
		ReviewTimeout:     defaultGitHubAppReviewTimeout,
	}

	secret := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET"))
	if secret == "" {
		secret = strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_SECRET"))
	}
	if secret != "" {
		cfg.WebhookSecret = []byte(secret)
	}

	if rawID := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_ID")); rawID != "" {
		if parsed, ok := parseGitHubAppID(rawID); ok {
			cfg.AppID = parsed
		} else {
			log.Printf("github app config: invalid VERIFORGE_GITHUB_APP_ID; pull_request deliveries disabled")
		}
	}

	keyPath := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_PATH"))
	keyB64 := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64"))
	if keyPath != "" {
		rawKey, err := readLimitedFile(keyPath, githubAppMaxPrivateKeyBytes)
		if err != nil {
			log.Printf("github app config: unable to read private key path: %s", sanitizeForLog(err.Error()))
		} else if parsed, err := parseRSAPrivateKeyPEM(rawKey); err != nil {
			log.Printf("github app config: invalid private key at configured path: %s", sanitizeForLog(err.Error()))
		} else {
			cfg.PrivateKey = parsed
		}
	} else if keyB64 != "" {
		rawKey, err := decodeBase64PrivateKey(keyB64)
		if err != nil {
			log.Printf("github app config: invalid base64 private key: %s", sanitizeForLog(err.Error()))
		} else if parsed, err := parseRSAPrivateKeyPEM(rawKey); err != nil {
			log.Printf("github app config: invalid private key from base64 env: %s", sanitizeForLog(err.Error()))
		} else {
			cfg.PrivateKey = parsed
		}
	}

	if rawAPIBase := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_API_BASE")); rawAPIBase != "" {
		validated, err := validateGitHubAppAPIBase(rawAPIBase)
		if err != nil {
			log.Printf("github app config: invalid VERIFORGE_GITHUB_APP_API_BASE: %s", sanitizeForLog(err.Error()))
			cfg.APIBase = ""
		} else {
			cfg.APIBase = validated
		}
	}

	if rawLimit := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			log.Printf("github app config: invalid VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR; using default %d", defaultGitHubAppMaxReviewsPerHour)
		} else {
			cfg.MaxReviewsPerHour = parsed
		}
	}

	if rawPublicBase := strings.TrimSpace(os.Getenv("VERIFORGE_PUBLIC_BASE_URL")); rawPublicBase != "" {
		validated, err := validatePublicBaseURL(rawPublicBase)
		if err != nil {
			log.Printf("github app config: invalid VERIFORGE_PUBLIC_BASE_URL; using default")
		} else {
			cfg.PublicBaseURL = validated
		}
	}

	ctxCfg := githubContextConfigFromEnv()
	cfg.ContextConfig = &ctxCfg

	return cfg
}

func newGitHubAppService(openReviews *openReviewService, cfg githubAppConfig) *githubAppService {
	if cfg.MaxReviewsPerHour <= 0 {
		cfg.MaxReviewsPerHour = defaultGitHubAppMaxReviewsPerHour
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = defaultGitHubAppConcurrency
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultGitHubAppQueueSize
	}
	if cfg.ReviewTimeout <= 0 {
		cfg.ReviewTimeout = defaultGitHubAppReviewTimeout
	}
	publicBase := defaultGitHubAppPublicBaseURL
	if strings.TrimSpace(cfg.PublicBaseURL) != "" {
		if validated, err := validatePublicBaseURL(cfg.PublicBaseURL); err == nil {
			publicBase = validated
		}
	}

	var validatedBase string
	var parsedBase *url.URL
	if strings.TrimSpace(cfg.APIBase) != "" {
		if validated, err := validateGitHubAppAPIBase(cfg.APIBase); err == nil {
			validatedBase = validated
			parsedBase, _ = url.Parse(validated)
		}
	}

	var appID string
	if strings.TrimSpace(cfg.AppID) != "" {
		if parsed, ok := parseGitHubAppID(cfg.AppID); ok {
			appID = parsed
		}
	}

	var secretCopy []byte
	if len(cfg.WebhookSecret) > 0 {
		secretCopy = append([]byte(nil), cfg.WebhookSecret...)
	}

	svc := &githubAppService{
		openReviews:     openReviews,
		webhookSecret:   secretCopy,
		appID:           appID,
		privateKey:      cfg.PrivateKey,
		apiBase:         validatedBase,
		apiBaseURL:      parsedBase,
		publicBaseURL:   publicBase,
		limiter:         newIPRateLimiter(cfg.MaxReviewsPerHour, time.Hour),
		concurrency:     cfg.Concurrency,
		queueSize:       cfg.QueueSize,
		reviewTimeout:   cfg.ReviewTimeout,
		maxCommentPages: defaultGitHubAppMaxCommentPages,
		retryBaseDelay:  githubAppRetryBaseDelay,
		now:             time.Now,
		tokens:          make(map[int64]githubAppCachedToken),
		inFlight:        make(map[string]struct{}),
	}
	if openReviews != nil {
		svc.waitForResult = openReviews.waitForResult
	}
	svc.client = newGitHubAppHTTPClient(parsedBase)
	ctxCfg := githubContextConfigFromEnv()
	if cfg.ContextConfig != nil {
		ctxCfg = cfg.ContextConfig.normalize()
	}
	if validatedBase != "" {
		svc.contextFetcher = newGitHubContextFetcher(validatedBase, ctxCfg)
	}
	return svc
}

var errGitHubAppRedirectBlocked = errors.New("github app redirect blocked")

func newGitHubAppHTTPClient(apiBaseURL *url.URL) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: redirect limit exceeded", errGitHubAppRedirectBlocked)
			}
			if apiBaseURL != nil && req.URL.User == nil &&
				strings.EqualFold(req.URL.Scheme, apiBaseURL.Scheme) &&
				strings.EqualFold(req.URL.Host, apiBaseURL.Host) {
				return nil
			}
			if apiBaseURL != nil && strings.EqualFold(apiBaseURL.Scheme, "https") &&
				(req.Method == http.MethodGet || req.Method == http.MethodHead) &&
				allowedGitHubOpenRedirect(req) {
				// Never forward GitHub App tokens across hosts on redirect.
				req.Header.Del("Authorization")
				return nil
			}
			return errGitHubAppRedirectBlocked
		},
	}
}

func parseGitHubAppID(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return "", false
		}
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || parsed <= 0 {
		return "", false
	}
	return strconv.FormatInt(parsed, 10), true
}

func readLimitedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open file")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, errors.New("cannot read file")
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds maximum allowed size")
	}
	return data, nil
}

func decodeBase64PrivateKey(raw string) ([]byte, error) {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r == ' ' {
			return -1
		}
		return r
	}, raw)
	if cleaned == "" {
		return nil, errors.New("empty base64 value")
	}
	if int64(base64.StdEncoding.DecodedLen(len(cleaned))) > githubAppMaxPrivateKeyBytes+4 {
		return nil, errors.New("decoded key exceeds maximum size")
	}
	decoded, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, errors.New("base64 decode failed")
		}
	}
	if int64(len(decoded)) > githubAppMaxPrivateKeyBytes {
		return nil, errors.New("decoded key exceeds maximum size")
	}
	return decoded, nil
}

func parseRSAPrivateKeyPEM(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	var key *rsa.PrivateKey
	if parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = parsed
	} else if parsedAny, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := parsedAny.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("PKCS#8 key is not RSA")
		}
		key = rsaKey
	} else {
		return nil, errors.New("unsupported or corrupt RSA private key")
	}
	if key == nil || key.N == nil || key.N.BitLen() < githubAppMinRSAKeyBits {
		return nil, errors.New("RSA key size is below 2048 bits")
	}
	if err := key.Validate(); err != nil {
		return nil, errors.New("RSA key validation failed")
	}
	return key, nil
}

func validateGitHubAppAPIBase(raw string) (string, error) {
	return validateHTTPSOrLoopbackHTTPURL(raw)
}

func validatePublicBaseURL(raw string) (string, error) {
	return validateHTTPSOrLoopbackHTTPURL(raw)
}

func validateHTTPSOrLoopbackHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.ContainsAny(trimmed, "?#") {
		return "", errors.New("URL must not contain query or fragment")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("malformed URL")
	}
	if u.User != nil {
		return "", errors.New("URL must not contain userinfo")
	}
	if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("URL must not contain query or fragment")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("URL must contain a host")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		// Allowed for any valid host.
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", errors.New("http scheme is only allowed for loopback hosts")
		}
	default:
		return "", errors.New("unsupported URL scheme")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var githubRepoNamePattern = regexp.MustCompile(`^[A-Za-z0-9.](?:[A-Za-z0-9_.-]{0,99})?$`)

func parseGitHubFullName(full string) (string, string, bool) {
	if strings.Count(full, "/") != 1 {
		return "", "", false
	}
	parts := strings.SplitN(full, "/", 2)
	owner, repo := parts[0], parts[1]
	if owner == "" || repo == "" || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return "", "", false
	}
	if !githubNamePattern.MatchString(owner) || !githubRepoNamePattern.MatchString(repo) {
		return "", "", false
	}
	return owner, repo, true
}

func (s *githubAppService) webhookConfigured() bool {
	return len(s.webhookSecret) > 0
}

func (s *githubAppService) appAuthConfigured() bool {
	return s.appID != "" && s.privateKey != nil && s.apiBase != "" && s.openReviews != nil
}

func (s *githubAppService) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *githubAppService) waitIdle() {
	s.bgWG.Wait()
}

func (s *githubAppService) mintJWT(now time.Time) (string, error) {
	if s.appID == "" || s.privateKey == nil {
		return "", errors.New("github app auth is not configured")
	}
	headerJSON, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{
		Alg: "RS256",
		Typ: "JWT",
	})
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}{
		Iss: s.appID,
		Iat: now.Add(-githubAppJWTClockSkew).Unix(),
		Exp: now.Add(githubAppJWTLifetime).Unix(),
	})
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (s *githubAppService) installationToken(ctx context.Context, installationID int64) (string, error) {
	if installationID <= 0 {
		return "", errors.New("invalid installation id")
	}
	now := s.currentTime()

	s.tokenMu.Lock()
	if cached, ok := s.tokens[installationID]; ok && now.Add(githubAppTokenRefreshMargin).Before(cached.expiresAt) {
		s.tokenMu.Unlock()
		return cached.token, nil
	}
	s.tokenMu.Unlock()

	jwtToken, err := s.mintJWT(now)
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", s.apiBase, installationID)
	_, body, _, err := s.doGitHubRequestWithRetry(
		ctx,
		func() (*http.Request, error) {
			return newGitHubAPIRequest(ctx, http.MethodPost, endpoint, "application/vnd.github+json", jwtToken, nil)
		},
		githubAppMaxAPIResponseBytes,
		func(status int) bool {
			return status == http.StatusCreated || status == http.StatusOK
		},
		"installation token",
	)
	if err != nil {
		return "", err
	}

	var parsed struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", errors.New("failed to decode installation token response")
	}
	if strings.TrimSpace(parsed.Token) == "" {
		return "", errors.New("installation token response missing token")
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(parsed.ExpiresAt))
	if err != nil {
		return "", errors.New("installation token response has invalid expires_at")
	}

	s.tokenMu.Lock()
	if len(s.tokens) >= githubAppMaxTokenCacheEntries {
		for id, entry := range s.tokens {
			if !now.Add(githubAppTokenRefreshMargin).Before(entry.expiresAt) {
				delete(s.tokens, id)
			}
		}
		if len(s.tokens) >= githubAppMaxTokenCacheEntries {
			s.tokens = make(map[int64]githubAppCachedToken)
		}
	}
	s.tokens[installationID] = githubAppCachedToken{
		token:     parsed.Token,
		expiresAt: expiresAt,
	}
	s.tokenMu.Unlock()

	return parsed.Token, nil
}

func (s *githubAppService) webhookHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "webhook requires POST")
			return
		}
		if !s.webhookConfigured() {
			writeError(w, http.StatusServiceUnavailable, "github_app_not_configured", "GitHub App webhook is not configured")
			return
		}

		body, err := readWebhookBody(w, r, githubAppMaxWebhookBodyBytes)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "webhook body exceeds the 1 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_body", "unable to read webhook body")
			return
		}

		if !verifyNativeGitHubSignature(s.webhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
			writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is invalid")
			return
		}

		event := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
		if event == "" {
			writeError(w, http.StatusBadRequest, "missing_webhook_headers", "X-GitHub-Event header is required")
			return
		}

		var payload githubAppWebhookPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "webhook payload is not valid JSON")
			return
		}

		switch event {
		case "ping":
			writeJSON(w, http.StatusOK, map[string]string{"status": "pong"})
			return

		case "installation", "installation_repositories":
			var installID int64
			if payload.Installation != nil {
				installID = payload.Installation.ID
			}
			log.Printf("github app event=%s action=%s installation_id=%d",
				sanitizeForLog(event), sanitizeForLog(payload.Action), installID)
			writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
			return

		case "pull_request_review_comment", "issue_comment":
			if s.handleCommentOutcomeEvent(w, event, payload) {
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "ignored",
				"reason": "comparator comments are collected by the review recording",
			})
			return

		case "pull_request":
			s.handlePullRequestEvent(w, payload)
			return

		default:
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
			return
		}
	}
}

func (s *githubAppService) handleCommentOutcomeEvent(w http.ResponseWriter, event string, payload githubAppWebhookPayload) bool {
	if s.outcomes == nil || payload.Action != "created" || payload.Comment == nil {
		return false
	}
	// Check if comment starts with `/veriforge outcome` before doing any work.
	firstLine := strings.TrimSpace(strings.SplitN(strings.ReplaceAll(payload.Comment.Body, "\r\n", "\n"), "\n", 2)[0])
	fields := strings.Fields(firstLine)
	if len(fields) < 2 || !strings.EqualFold(fields[0], "/veriforge") || !strings.EqualFold(fields[1], "outcome") {
		return false
	}
	// Ignore bot senders so automated comments cannot manipulate outcome stats.
	if payload.Sender != nil {
		if strings.EqualFold(strings.TrimSpace(payload.Sender.Type), "Bot") ||
			strings.HasSuffix(strings.ToLower(strings.TrimSpace(payload.Sender.Login)), "[bot]") {
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "skipped",
				"reason": "bot_sender",
			})
			return true
		}
	}
	if payload.Installation == nil || payload.Installation.ID <= 0 || payload.Repository == nil {
		writeError(w, http.StatusBadRequest, "invalid_outcome_event", "installation and repository fields are required")
		return true
	}
	owner, repo, ok := parseGitHubFullName(strings.TrimSpace(payload.Repository.FullName))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_outcome_event", "repository full_name must be owner/repo")
		return true
	}
	fullName := canonicalGitHubFullName(owner + "/" + repo)

	prNumber := 0
	if payload.PullRequest != nil && payload.PullRequest.Number > 0 {
		prNumber = payload.PullRequest.Number
	} else if event == "issue_comment" && payload.Issue != nil && payload.Issue.PullRequest != nil && payload.Issue.Number > 0 {
		prNumber = payload.Issue.Number
	}
	if prNumber < 1 {
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "ignored",
			"reason": "comment is not on a pull request",
		})
		return true
	}
	if payload.Comment.ID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_outcome_event", "comment id must be positive")
		return true
	}

	stored, updated, handled, err := s.outcomes.recordGitHubAppOutcome(
		payload.Installation.ID,
		fullName,
		prNumber,
		payload.Comment.ID,
		payload.Comment.InReplyToID,
		payload.Comment.Path,
		payload.Comment.Body,
	)
	if !handled {
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_outcome_command", err.Error())
		return true
	}
	status := http.StatusCreated
	if updated {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"status":              "recorded",
		"id":                  stored.ID,
		"updated":             updated,
		"finding_fingerprint": stored.FindingFingerprint,
		"outcome":             stored.Outcome,
		"source":              stored.Source,
	})
	return true
}

func (s *githubAppService) handlePullRequestEvent(w http.ResponseWriter, payload githubAppWebhookPayload) {
	if !s.appAuthConfigured() {
		writeError(w, http.StatusServiceUnavailable, "github_app_not_configured", "GitHub App authentication is not configured")
		return
	}

	switch payload.Action {
	case "opened", "reopened", "synchronize", "ready_for_review":
		// Supported review triggers.
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
		return
	}

	if payload.Installation == nil || payload.Installation.ID <= 0 ||
		payload.Repository == nil || payload.PullRequest == nil {
		writeError(w, http.StatusBadRequest, "invalid_pull_request_event", "installation, repository, and pull_request fields are required")
		return
	}

	owner, repo, ok := parseGitHubFullName(strings.TrimSpace(payload.Repository.FullName))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_pull_request_event", "repository full_name must be owner/repo")
		return
	}
	// Canonicalize owner/repo to lowercase for job identity, dedupe, markers,
	// and recording while preserving parsed casing for GitHub API URLs.
	fullName := canonicalGitHubFullName(owner + "/" + repo)

	prNumber := payload.PullRequest.Number
	if prNumber < 1 {
		writeError(w, http.StatusBadRequest, "invalid_pull_request_event", "pull_request.number must be >= 1")
		return
	}

	headSHA := strings.ToLower(strings.TrimSpace(payload.PullRequest.Head.SHA))
	if !hexSHAPattern.MatchString(headSHA) {
		writeError(w, http.StatusBadRequest, "invalid_pull_request_event", "pull_request.head.sha must be a 40-character hex SHA")
		return
	}

	if payload.PullRequest.Draft && payload.Action != "ready_for_review" {
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "skipped",
			"reason": "draft_pull_request",
		})
		return
	}

	if payload.Sender != nil {
		if strings.EqualFold(strings.TrimSpace(payload.Sender.Type), "Bot") ||
			strings.HasSuffix(strings.ToLower(strings.TrimSpace(payload.Sender.Login)), "[bot]") {
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "skipped",
				"reason": "bot_sender",
			})
			return
		}
	}

	inFlightKey := githubAppInFlightKey(fullName, prNumber, headSHA)

	s.queueMu.Lock()
	if _, exists := s.inFlight[inFlightKey]; exists {
		s.queueMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}
	s.queueMu.Unlock()

	rateKey := fmt.Sprintf("installation:%d", payload.Installation.ID)
	allowed, _, retryAfter, charge := s.limiter.allowWithCharge(rateKey)
	if !allowed {
		seconds := int(retryAfter.Seconds())
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "per-installation review rate limit exceeded")
		return
	}

	reviewReq := githubAppReviewRequest{
		InstallationID: payload.Installation.ID,
		Owner:          owner,
		Repo:           repo,
		FullName:       fullName,
		Private:        payload.Repository.Private,
		PullRequest:    prNumber,
		HeadSHA:        headSHA,
	}

	s.queueMu.Lock()
	if _, exists := s.inFlight[inFlightKey]; exists {
		s.queueMu.Unlock()
		s.limiter.refund(rateKey, charge)
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}
	queued := false
	switch {
	case s.running < s.concurrency:
		s.running++
		s.inFlight[inFlightKey] = struct{}{}
		s.bgWG.Add(1)
		s.queueMu.Unlock()
		go s.runWorker(reviewReq)
	case len(s.pending) < s.queueSize:
		s.pending = append(s.pending, reviewReq)
		s.inFlight[inFlightKey] = struct{}{}
		s.bgWG.Add(1)
		queued = true
		s.queueMu.Unlock()
	default:
		s.queueMu.Unlock()
		s.limiter.refund(rateKey, charge)
		writeError(w, http.StatusServiceUnavailable, "github_app_busy", "GitHub App review queue is full; redeliver shortly")
		return
	}

	resp := map[string]any{
		"status":       "accepted",
		"repository":   fullName,
		"pull_request": prNumber,
		"head_sha":     headSHA,
	}
	if queued {
		resp["queued"] = true
	}
	writeJSON(w, http.StatusAccepted, resp)
}

func canonicalGitHubFullName(fullName string) string {
	return strings.ToLower(strings.TrimSpace(fullName))
}

func githubAppInFlightKey(fullName string, prNumber int, headSHA string) string {
	return fmt.Sprintf("%s#%d@%s", canonicalGitHubFullName(fullName), prNumber, strings.ToLower(strings.TrimSpace(headSHA)))
}

func (s *githubAppService) runWorker(req githubAppReviewRequest) {
	for {
		s.processQueuedRequest(req)

		s.queueMu.Lock()
		if len(s.pending) == 0 {
			s.running--
			s.queueMu.Unlock()
			return
		}
		req = s.pending[0]
		copy(s.pending, s.pending[1:])
		s.pending[len(s.pending)-1] = githubAppReviewRequest{}
		s.pending = s.pending[:len(s.pending)-1]
		s.queueMu.Unlock()
	}
}

func (s *githubAppService) processQueuedRequest(req githubAppReviewRequest) {
	defer s.bgWG.Done()
	defer func() {
		key := githubAppInFlightKey(req.FullName, req.PullRequest, req.HeadSHA)
		s.queueMu.Lock()
		delete(s.inFlight, key)
		s.queueMu.Unlock()
	}()
	s.runPullRequestReview(req)
}

func (s *githubAppService) runPullRequestReview(req githubAppReviewRequest) {
	prepCtx, prepCancel := context.WithTimeout(context.Background(), githubAppPrepTimeout)
	defer prepCancel()

	token, err := s.installationToken(prepCtx, req.InstallationID)
	if err != nil {
		log.Printf("github app review token error repo=%s pr=%d installation=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, req.InstallationID, sanitizeForLog(err.Error()))
		return
	}

	// Verify the PR's current head SHA before fetching diff or checking comments
	// so a stale-head redelivery never attributes a newer diff to an old SHA.
	metaBefore, err := s.fetchPullMetadata(prepCtx, token, req.Owner, req.Repo, req.PullRequest)
	if err != nil {
		log.Printf("github app review metadata error repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		return
	}
	if metaBefore.Private {
		req.Private = true
	}
	if metaBefore.HeadSHA != req.HeadSHA {
		log.Printf("github app review skipped stale head repo=%s pr=%d delivered=%s current=%s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(req.HeadSHA), sanitizeForLog(metaBefore.HeadSHA))
		return
	}

	// Check for an existing app-attributed success/no-content review comment
	// BEFORE submitting so redeliveries after job archival do not rerun
	// deterministic jobs or mutate linked results under an already-posted
	// comment. Prior failure comments use a separate marker so same-head retries
	// after terminal failure can still run and post a success comment.
	successMarker := githubAppReviewMarker(req.FullName, req.PullRequest, req.HeadSHA)
	exists, err := s.hasReviewComment(prepCtx, token, req.Owner, req.Repo, req.PullRequest, successMarker)
	if err != nil {
		log.Printf("github app comment check error repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		return
	}
	if exists {
		log.Printf("github app comment already exists repo=%s pr=%d head=%s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(req.HeadSHA))
		return
	}

	diff, err := s.fetchPullDiff(prepCtx, token, req.Owner, req.Repo, req.PullRequest)
	if err != nil {
		log.Printf("github app review diff error repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		return
	}

	// Re-verify head SHA after fetching the diff to close the TOCTOU window
	// between metadata and diff endpoints.
	metaAfter, err := s.fetchPullMetadata(prepCtx, token, req.Owner, req.Repo, req.PullRequest)
	if err != nil {
		log.Printf("github app review post-diff metadata error repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		return
	}
	if metaAfter.Private {
		req.Private = true
	}
	if metaAfter.HeadSHA != req.HeadSHA {
		log.Printf("github app review skipped moved head repo=%s pr=%d delivered=%s current=%s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(req.HeadSHA), sanitizeForLog(metaAfter.HeadSHA))
		return
	}
	prepCancel()

	var fullFiles, contextFiles []ReviewContentItem
	if s.contextFetcher != nil {
		repoCtx := s.contextFetcher.FetchForDiff(context.Background(), token, req.Owner, req.Repo, req.HeadSHA, diff)
		fullFiles = repoCtx.FullFiles
		contextFiles = repoCtx.ContextFiles
	}

	input, err := inputFromDiffWithContext(diff, "review", fullFiles, contextFiles)
	if err != nil && (len(fullFiles) > 0 || len(contextFiles) > 0) {
		log.Printf("github app review context fallback repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		fullFiles = nil
		contextFiles = nil
		input, err = inputFromDiff(diff, "review")
	}
	if err != nil || len(input.contents) == 0 {
		diffFiles := parseUnifiedDiff(diff)
		commentBody := formatGitHubAppNoContentComment(successMarker, req, len(diffFiles) == 0)
		s.postCommentIfAbsent(req, "", commentBody, successMarker)
		return
	}

	prNum := req.PullRequest
	input.repository = req.FullName
	input.pullRequest = &prNum
	input.pullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", req.FullName, req.PullRequest)
	input.commitSHA = req.HeadSHA
	input.private = req.Private
	if req.Private {
		input.identity = fmt.Sprintf("private-pull\x00%s\x00%d\x00%s\x00%s", req.FullName, req.PullRequest, req.HeadSHA, diffHash(diff))
	} else {
		input.identity = fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", req.FullName, req.PullRequest, req.HeadSHA, diffHash(diff))
	}
	if len(fullFiles) > 0 || len(contextFiles) > 0 {
		input.warnings = append(input.warnings, "review input was prepared with full modified files and repository context via the GitHub App")
	} else {
		input.warnings = append(input.warnings, "review input was reconstructed from pull request diff excerpts via the GitHub App")
	}

	job, idempotencyKey := openJobFor(input)
	valErr := validateReviewJob(job)
	if valErr != nil && (len(fullFiles) > 0 || len(contextFiles) > 0) {
		log.Printf("github app review context validation fallback repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(valErr.Error()))
		if fallbackInput, fallbackErr := inputFromDiff(diff, "review"); fallbackErr == nil && len(fallbackInput.contents) > 0 {
			fallbackInput.repository = input.repository
			fallbackInput.pullRequest = input.pullRequest
			fallbackInput.pullRequestURL = input.pullRequestURL
			fallbackInput.commitSHA = input.commitSHA
			fallbackInput.private = input.private
			fallbackInput.identity = input.identity
			fallbackInput.warnings = append(fallbackInput.warnings, "review input was reconstructed from pull request diff excerpts via the GitHub App")
			input = fallbackInput
			job, idempotencyKey = openJobFor(input)
			valErr = validateReviewJob(job)
		}
	}
	if valErr != nil {
		log.Printf("github app review invalid job repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(valErr.Error()))
		return
	}

	metadata := openReviewJobMetadata{
		Private:    req.Private,
		Truncated:  input.truncated,
		Truncation: cloneOpenReviewTruncation(input.truncation),
		Warnings:   capOpenWarnings(input.warnings),
		Oversized:  !isSinglePassContents(input.contents),
	}

	result, admittedJob, admittedMetadata, _, err := s.openReviews.orchestrator.SubmitOwnedDeterministicWithWaitPinSnapshot(
		job, idempotencyKey, openReviewTenant, metadata,
	)
	if err != nil {
		log.Printf("github app review submit error repo=%s pr=%d job=%s: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(job.JobID), sanitizeForLog(err.Error()))
		return
	}

	storageID := scopedJobID(job.JobID, openReviewTenant)
	if s.openReviews.orchestrator.waitPinCount(storageID) > maxOpenReviewWaitersPerJob {
		s.openReviews.orchestrator.unpinJobForWait(storageID)
	} else {
		defer s.openReviews.orchestrator.unpinJobForWait(storageID)
	}

	admittedInput := openInputFromStoredJob(admittedJob)
	applyOpenInputMetadata(&admittedInput, admittedMetadata)
	if s.openReviews.recorder != nil {
		s.openReviews.recorder.recordSubmission(admittedInput, admittedJob, result)
	}

	// Start the wait budget after job submission so preparation time never eats
	// into the review wait window.
	if !terminalOpenState(result.Status) {
		waitFn := s.waitForResult
		if waitFn == nil {
			waitFn = s.openReviews.waitForResult
		}
		waitCtx, waitCancel := context.WithTimeout(context.Background(), s.reviewTimeout)
		result = waitFn(waitCtx, job.JobID, s.reviewTimeout)
		waitCancel()
	}
	if !terminalOpenState(result.Status) {
		log.Printf("github app review timed out waiting for terminal state repo=%s pr=%d job=%s status=%s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(job.JobID), sanitizeForLog(string(result.Status)))
		return
	}
	if _, refreshed, _, ok := s.openReviews.openSnapshot(job.JobID); ok {
		admittedInput = refreshed
	}

	if result.Status != StateCompleted {
		failureMarker := githubAppFailureMarker(req.FullName, req.PullRequest, req.HeadSHA)
		commentBody := formatGitHubAppComment(failureMarker, req, job.JobID, result, admittedInput, s.publicBaseURL)
		s.postCommentIfAbsent(req, job.JobID, commentBody, failureMarker, successMarker)
		return
	}

	commentBody := formatGitHubAppComment(successMarker, req, job.JobID, result, admittedInput, s.publicBaseURL)
	s.postCommentIfAbsent(req, job.JobID, commentBody, successMarker)
}

func (s *githubAppService) postCommentIfAbsent(req githubAppReviewRequest, jobID, commentBody string, dedupeMarkers ...string) {
	postCtx, postCancel := context.WithTimeout(context.Background(), githubAppPostTimeout)
	defer postCancel()

	// Refresh token if near expiry after waiting for review completion.
	postToken, err := s.installationToken(postCtx, req.InstallationID)
	if err != nil {
		log.Printf("github app comment token error repo=%s pr=%d installation=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, req.InstallationID, sanitizeForLog(err.Error()))
		return
	}

	exists, err := s.hasReviewComment(postCtx, postToken, req.Owner, req.Repo, req.PullRequest, dedupeMarkers...)
	if err != nil {
		log.Printf("github app comment check error repo=%s pr=%d: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(err.Error()))
		return
	}
	if exists {
		log.Printf("github app comment already exists repo=%s pr=%d head=%s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(req.HeadSHA))
		return
	}

	if err := s.postIssueComment(postCtx, postToken, req.Owner, req.Repo, req.PullRequest, commentBody); err != nil {
		log.Printf("github app comment post error repo=%s pr=%d job=%s: %s",
			sanitizeForLog(req.FullName), req.PullRequest, sanitizeForLog(jobID), sanitizeForLog(err.Error()))
		return
	}
}

func newGitHubAPIRequest(ctx context.Context, method, endpoint, accept, bearerToken string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", githubAppAPIVersion)
	req.Header.Set("User-Agent", githubAppUserAgent)
	return req, nil
}

func isTransientGitHubHTTPStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || (status >= 500 && status <= 599)
}

func (s *githubAppService) retryDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	base := s.retryBaseDelay
	if base <= 0 {
		base = githubAppRetryBaseDelay
	}
	delay := base << (attempt - 1)
	if delay > githubAppRetryMaxDelay {
		return githubAppRetryMaxDelay
	}
	return delay
}

func (s *githubAppService) doGitHubRequestWithRetry(
	ctx context.Context,
	buildReq func() (*http.Request, error),
	maxBytes int64,
	validStatus func(int) bool,
	reqLabel string,
) (int, []byte, http.Header, error) {
	var lastErr error
	for attempt := 0; attempt < githubAppPrepRetryAttempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(s.retryDelay(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return 0, nil, nil, ctx.Err()
			case <-timer.C:
			}
		}
		if err := ctx.Err(); err != nil {
			return 0, nil, nil, err
		}
		req, err := buildReq()
		if err != nil {
			return 0, nil, nil, fmt.Errorf("failed to construct %s request", reqLabel)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return 0, nil, nil, ctx.Err()
			}
			reqErr := fmt.Errorf("github %s request failed", reqLabel)
			if errors.Is(err, errGitHubAppRedirectBlocked) {
				return 0, nil, nil, reqErr
			}
			lastErr = reqErr
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		resp.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil {
				return 0, nil, nil, ctx.Err()
			}
			lastErr = fmt.Errorf("failed to read %s response", reqLabel)
			continue
		}
		if !validStatus(resp.StatusCode) {
			statusErr := fmt.Errorf("github %s request returned status %d", reqLabel, resp.StatusCode)
			if isTransientGitHubHTTPStatus(resp.StatusCode) {
				lastErr = statusErr
				continue
			}
			return resp.StatusCode, nil, nil, statusErr
		}
		if int64(len(body)) > maxBytes {
			return resp.StatusCode, nil, nil, fmt.Errorf("%s response exceeded size limit", reqLabel)
		}
		return resp.StatusCode, body, resp.Header, nil
	}
	return 0, nil, nil, lastErr
}

func (s *githubAppService) fetchPullMetadata(ctx context.Context, token, owner, repo string, prNumber int) (githubAppPullMetadata, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d",
		s.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber)
	_, body, _, err := s.doGitHubRequestWithRetry(
		ctx,
		func() (*http.Request, error) {
			return newGitHubAPIRequest(ctx, http.MethodGet, endpoint, "application/vnd.github+json", token, nil)
		},
		githubAppMaxAPIResponseBytes,
		func(status int) bool { return status == http.StatusOK },
		"pull metadata",
	)
	if err != nil {
		return githubAppPullMetadata{}, err
	}

	var parsed struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Repo *struct {
				Private bool `json:"private"`
			} `json:"repo"`
		} `json:"base"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return githubAppPullMetadata{}, errors.New("failed to decode pull metadata response")
	}
	headSHA := strings.ToLower(strings.TrimSpace(parsed.Head.SHA))
	if !hexSHAPattern.MatchString(headSHA) {
		return githubAppPullMetadata{}, errors.New("pull metadata response missing valid head SHA")
	}
	return githubAppPullMetadata{
		HeadSHA: headSHA,
		Private: parsed.Base.Repo != nil && parsed.Base.Repo.Private,
	}, nil
}

func (s *githubAppService) fetchPullDiff(ctx context.Context, token, owner, repo string, prNumber int) (string, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d",
		s.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber)
	_, body, _, err := s.doGitHubRequestWithRetry(
		ctx,
		func() (*http.Request, error) {
			return newGitHubAPIRequest(ctx, http.MethodGet, endpoint, "application/vnd.github.diff", token, nil)
		},
		maxGitHubDiffBytes,
		func(status int) bool { return status == http.StatusOK },
		"pull diff",
	)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(body) {
		return "", errors.New("pull diff is not valid UTF-8")
	}
	return string(body), nil
}

func (s *githubAppService) configuredAppID() (int64, bool) {
	if s.appID == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(s.appID, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parseGitHubLinkLastPage(header string) int {
	if strings.TrimSpace(header) == "" {
		return 0
	}
	for _, part := range strings.Split(header, ",") {
		sections := strings.Split(part, ";")
		if len(sections) < 2 {
			continue
		}
		rawURL := strings.TrimSpace(sections[0])
		if !strings.HasPrefix(rawURL, "<") || !strings.HasSuffix(rawURL, ">") {
			continue
		}
		isLast := false
		for _, param := range sections[1:] {
			p := strings.TrimSpace(param)
			if p == `rel="last"` || p == "rel=last" {
				isLast = true
				break
			}
		}
		if !isLast {
			continue
		}
		u, err := url.Parse(rawURL[1 : len(rawURL)-1])
		if err != nil {
			return 0
		}
		page, err := strconv.Atoi(u.Query().Get("page"))
		if err != nil || page < 1 {
			return 0
		}
		return page
	}
	return 0
}

func (s *githubAppService) hasReviewComment(ctx context.Context, token, owner, repo string, prNumber int, markers ...string) (bool, error) {
	if len(markers) == 0 {
		return false, nil
	}
	maxPages := s.maxCommentPages
	if maxPages <= 0 {
		maxPages = defaultGitHubAppMaxCommentPages
	}
	wantAppID, hasAppID := s.configuredAppID()

	fetchPage := func(page int) (bool, int, string, error) {
		endpoint := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments?per_page=%d&page=%d",
			s.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber, githubAppCommentPageSize, page)
		_, body, headers, err := s.doGitHubRequestWithRetry(
			ctx,
			func() (*http.Request, error) {
				return newGitHubAPIRequest(ctx, http.MethodGet, endpoint, "application/vnd.github+json", token, nil)
			},
			githubAppMaxAPIResponseBytes,
			func(status int) bool { return status == http.StatusOK },
			"issue comments",
		)
		if err != nil {
			return false, 0, "", err
		}

		var comments []struct {
			Body string `json:"body"`
			User *struct {
				Type string `json:"type"`
			} `json:"user"`
			PerformedViaGitHubApp *struct {
				ID int64 `json:"id"`
			} `json:"performed_via_github_app"`
		}
		if err := json.Unmarshal(body, &comments); err != nil {
			return false, 0, "", errors.New("failed to decode issue comments response")
		}
		for _, c := range comments {
			matched := false
			for _, marker := range markers {
				if marker != "" && strings.Contains(c.Body, marker) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if hasAppID {
				// Require comments performed by this GitHub App so third parties cannot spoof the marker.
				if c.PerformedViaGitHubApp != nil && c.PerformedViaGitHubApp.ID == wantAppID {
					return true, len(comments), headers.Get("Link"), nil
				}
				continue
			}
			if c.User != nil && strings.EqualFold(c.User.Type, "Bot") {
				return true, len(comments), headers.Get("Link"), nil
			}
		}
		return false, len(comments), headers.Get("Link"), nil
	}

	found, count, linkHeader, err := fetchPage(1)
	if err != nil {
		return false, err
	}
	if found {
		return true, nil
	}
	if count < githubAppCommentPageSize {
		return false, nil
	}

	scanned := 1
	if lastPage := parseGitHubLinkLastPage(linkHeader); lastPage > 1 {
		// GitHub issue comments ascend by ID; scan newest pages down from rel="last"
		// so recent review markers on long PR threads are found immediately.
		for page := lastPage; page >= 2 && scanned < maxPages; page-- {
			found, _, _, err := fetchPage(page)
			if err != nil {
				return false, err
			}
			if found {
				return true, nil
			}
			scanned++
		}
		if lastPage > maxPages {
			log.Printf("github app comment scan reached page cap repo=%s pr=%d scanned_pages=%d total_pages=%d",
				sanitizeForLog(owner+"/"+repo), prNumber, scanned, lastPage)
		}
		return false, nil
	}

	for page := 2; page <= maxPages; page++ {
		found, count, _, err := fetchPage(page)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
		scanned++
		if count < githubAppCommentPageSize {
			return false, nil
		}
	}
	log.Printf("github app comment scan reached page cap repo=%s pr=%d scanned_pages=%d",
		sanitizeForLog(owner+"/"+repo), prNumber, scanned)
	return false, nil
}

func (s *githubAppService) postIssueComment(ctx context.Context, token, owner, repo string, prNumber int, commentBody string) error {
	payload, err := json.Marshal(struct {
		Body string `json:"body"`
	}{
		Body: commentBody,
	})
	if err != nil {
		return errors.New("failed to encode issue comment payload")
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments",
		s.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber)
	req, err := newGitHubAPIRequest(ctx, http.MethodPost, endpoint, "application/vnd.github+json", token, bytes.NewReader(payload))
	if err != nil {
		return errors.New("failed to construct issue comment request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("github issue comment post failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github issue comment post returned status %d", resp.StatusCode)
	}
	return nil
}

func githubAppReviewMarker(fullName string, prNumber int, headSHA string) string {
	return fmt.Sprintf("<!-- veriforge-review:%s#%d@%s -->",
		canonicalGitHubFullName(fullName), prNumber, strings.ToLower(strings.TrimSpace(headSHA)))
}

func githubAppFailureMarker(fullName string, prNumber int, headSHA string) string {
	return fmt.Sprintf("<!-- veriforge-review-failed:%s#%d@%s -->",
		canonicalGitHubFullName(fullName), prNumber, strings.ToLower(strings.TrimSpace(headSHA)))
}

func formatGitHubAppNoContentComment(marker string, req githubAppReviewRequest, emptyDiff bool) string {
	shortSHA := req.HeadSHA
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	var b strings.Builder
	b.WriteString(marker)
	b.WriteString("\n## Veriforge Review\n\n")
	if emptyDiff {
		fmt.Fprintf(&b, "Commit `%s` had no reviewable content (empty diff or no unified diff file headers).\n", shortSHA)
	} else {
		fmt.Fprintf(&b, "Commit `%s` had no reviewable content (only deletions, binary files, or empty diff excerpts).\n", shortSHA)
	}
	if req.Private {
		b.WriteString("\n---\n*Private repository: public status link omitted; findings are shown only in this comment.*")
	}
	return b.String()
}

func formatGitHubAppComment(
	marker string,
	req githubAppReviewRequest,
	jobID string,
	result ReviewResult,
	input openReviewInput,
	publicBaseURL string,
) string {
	shortSHA := req.HeadSHA
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	footer := "\n\n---\n*Private repository: public status link omitted; findings are shown only in this comment.*"
	if !req.Private {
		statusURL := fmt.Sprintf("%s/v1/open/reviews/%s", strings.TrimRight(publicBaseURL, "/"), url.PathEscape(jobID))
		footer = fmt.Sprintf("\n\n---\n[View full review](%s)", statusURL)
	}

	if result.Status != StateCompleted {
		body := fmt.Sprintf("%s\n## Veriforge Review Failed\n\nVeriforge could not complete the automated review for commit `%s` (status: `%s`).%s",
			marker, shortSHA, sanitizeGitHubInlineText(string(result.Status)), footer)
		return capGitHubCommentBody(marker, body, footer)
	}

	var b strings.Builder
	b.WriteString(marker)
	b.WriteString("\n## Veriforge Review\n\n")
	fmt.Fprintf(&b, "Commit `%s` reviewed via pull request diff excerpts.\n", shortSHA)
	if input.truncated {
		// Hard warning first: a truncated input is a partial review and
		// must never read as a full review of the pull request.
		truncation := truncationForResponse(input)
		b.WriteString("\n> **Partial review — input truncated.** ")
		b.WriteString(escapeGitHubMarkdownInline(truncation.Summary))
		b.WriteString("\n")
		if len(truncation.DroppedFiles) > 0 {
			b.WriteString("> Dropped files: ")
			names := make([]string, 0, len(truncation.DroppedFiles))
			for _, name := range truncation.DroppedFiles {
				names = append(names, "`"+strings.ReplaceAll(sanitizeGitHubInlineText(name), "`", "'")+"`")
			}
			b.WriteString(strings.Join(names, ", "))
			if truncation.DroppedFilesOmitted > 0 {
				fmt.Fprintf(&b, " and %d more", truncation.DroppedFilesOmitted)
			}
			b.WriteString("\n")
		}
		if len(truncation.PartialFiles) > 0 {
			b.WriteString("> Partially reviewed files: ")
			names := make([]string, 0, len(truncation.PartialFiles))
			for _, name := range truncation.PartialFiles {
				names = append(names, "`"+strings.ReplaceAll(sanitizeGitHubInlineText(name), "`", "'")+"`")
			}
			b.WriteString(strings.Join(names, ", "))
			if truncation.PartialFilesOmitted > 0 {
				fmt.Fprintf(&b, " and %d more", truncation.PartialFilesOmitted)
			}
			b.WriteString("\n")
		}
	}

	if len(result.Findings) == 0 {
		switch result.ModelStatus {
		case "reviewed":
			if input.truncated {
				b.WriteString("\nNo issues found in the partially reviewed diff. The dropped portion was not reviewed, so this is not a clean verdict for the whole pull request.\n")
			} else {
				b.WriteString("\nNo issues found in the reviewed diff.\n")
			}
		case "skipped":
			b.WriteString("\nReview was skipped; no model verdict was produced for this diff (not a clean result).\n")
		case "failed":
			b.WriteString("\nModel review failed; no model verdict was produced for this diff (not a clean result).\n")
		default:
			b.WriteString("\nNo model verdict was produced (model status unavailable); cannot report this diff as clean.\n")
		}
	} else {
		shown := len(result.Findings)
		if shown > githubAppMaxCommentFindings {
			shown = githubAppMaxCommentFindings
		}
		fmt.Fprintf(&b, "\nFound **%d** issue(s)", len(result.Findings))
		if len(result.Findings) > shown {
			fmt.Fprintf(&b, " (showing first %d)", shown)
		}
		b.WriteString(":\n\n")

		for i := 0; i < shown; i++ {
			f := result.Findings[i]
			sev := normalizeGitHubFindingSeverity(f.Severity)
			loc := formatFindingLocationForComment(f.File, f.Line)
			title := formatGitHubFindingTitle(f.Title)
			fmt.Fprintf(&b, "%d. **[%s]** %s — %s\n", i+1, sev, loc, title)
			if ev := truncateRunes(sanitizeGitHubInlineText(f.Evidence), githubAppMaxCommentEvidenceRunes); ev != "" {
				fmt.Fprintf(&b, "   - Evidence: `%s`\n", strings.ReplaceAll(ev, "`", "'"))
			}
		}

		if len(result.Findings) > shown {
			remaining := len(result.Findings) - shown
			if req.Private {
				fmt.Fprintf(&b, "\n*... and %d more finding(s) not shown (comment display is capped at %d findings; public status link is omitted for private repositories).*\n", remaining, githubAppMaxCommentFindings)
			} else {
				fmt.Fprintf(&b, "\n*... and %d more finding(s) not shown; see the full review link below.*\n", remaining)
			}
		}
	}

	var notes []string
	if input.truncated {
		notes = append(notes, "Partial review: findings reflect only the included diff excerpts; see the truncation warning above for received-versus-reviewed counts.")
	}
	if input.coverage != nil && !input.coverage.Complete {
		notes = append(notes, fmt.Sprintf("Partial coverage: reviewed %d of %d chunks (%d failed).",
			input.coverage.ChunksReviewed, input.coverage.ChunksTotal, input.coverage.ChunksFailed))
	}
	if result.ModelStatus != "" && result.ModelStatus != "reviewed" {
		notes = append(notes, fmt.Sprintf("Model status: `%s`.", sanitizeGitHubInlineText(result.ModelStatus)))
	}
	if len(notes) > 0 {
		b.WriteString("\n**Coverage notes:**\n")
		for _, note := range notes {
			b.WriteString("- ")
			b.WriteString(note)
			b.WriteString("\n")
		}
	}

	b.WriteString(footer)
	return capGitHubCommentBody(marker, b.String(), footer)
}

func normalizeGitHubFindingSeverity(raw string) string {
	switch strings.ToLower(sanitizeGitHubInlineText(raw)) {
	case "critical":
		return "CRITICAL"
	case "high", "major":
		return "MAJOR"
	case "medium", "minor":
		return "MINOR"
	case "low", "trivial":
		return "TRIVIAL"
	case "info", "nitpick":
		return "NITPICK"
	default:
		return "NITPICK"
	}
}

func formatGitHubFindingTitle(raw string) string {
	cleaned := sanitizeGitHubInlineText(raw)
	if cleaned == "" {
		return "Untitled finding"
	}
	return truncateEscapedMarkdownRunes(escapeGitHubMarkdownInline(cleaned), githubAppMaxCommentTitleRunes)
}

func escapeGitHubMarkdownInline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range s {
		if i == 0 && r == '-' {
			b.WriteString(`\-`)
			continue
		}
		switch r {
		case '\\', '[', ']', '(', ')', '`', '*', '_', '#', '>', '<', '!', '~', '|':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncateEscapedMarkdownRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	cut := maxRunes - 3
	trailingBackslashes := 0
	for idx := cut - 1; idx >= 0 && runes[idx] == '\\'; idx-- {
		trailingBackslashes++
	}
	if trailingBackslashes%2 == 1 {
		cut--
	}
	return string(runes[:cut]) + "..."
}

func formatFindingLocationForComment(file string, line int) string {
	cleanFile := strings.ReplaceAll(sanitizeGitHubPathText(file), "`", "'")
	if cleanFile == "" {
		return "(general)"
	}
	if line > 0 {
		return fmt.Sprintf("`%s:%d`", cleanFile, line)
	}
	return fmt.Sprintf("`%s`", cleanFile)
}

func stripHTMLComments(s string) string {
	for {
		prev := s
		for {
			start := strings.Index(s, "<!--")
			if start < 0 {
				break
			}
			rest := s[start+4:]
			endStd := strings.Index(rest, "-->")
			endBang := strings.Index(rest, "--!>")
			endIdx := -1
			endLen := 0
			if endStd >= 0 && (endBang < 0 || endStd < endBang) {
				endIdx = endStd
				endLen = 3
			} else if endBang >= 0 {
				endIdx = endBang
				endLen = 4
			}
			if endIdx < 0 {
				s = s[:start] + rest
			} else {
				s = s[:start] + rest[endIdx+endLen:]
			}
		}
		s = strings.ReplaceAll(s, "<!--", "")
		s = strings.ReplaceAll(s, "-->", "")
		s = strings.ReplaceAll(s, "--!>", "")
		if s == prev {
			return s
		}
	}
}

func collapseInlineWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f || !utf8.ValidRune(r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func sanitizeGitHubInlineText(s string) string {
	// Strip control characters first so delimiters split by NUL or control
	// characters cannot reassemble into live HTML comments afterward.
	cleaned := collapseInlineWhitespace(s)
	cleaned = stripHTMLComments(cleaned)
	// Never copy a raw secret into a GitHub comment, even if a finding
	// title or evidence somehow carried one past earlier redaction.
	return collapseInlineWhitespace(redactSecretsInText(cleaned))
}

// sanitizeGitHubPathText is sanitizeGitHubInlineText for file paths:
// known credential formats are masked, but ordinary filenames keep
// their names instead of being classified as secret-shaped literals.
func sanitizeGitHubPathText(s string) string {
	cleaned := collapseInlineWhitespace(s)
	cleaned = stripHTMLComments(cleaned)
	return collapseInlineWhitespace(redactKnownSecretsInText(cleaned))
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func capGitHubCommentBody(marker, body, footer string) string {
	if utf8.RuneCountInString(body) <= githubAppMaxCommentRunes && len(body) <= githubAppMaxCommentBytes {
		return body
	}
	truncNotice := "\n\n*(Comment truncated to fit GitHub comment size limits.)*"
	suffix := truncNotice + footer
	maxPrefixRunes := githubAppMaxCommentRunes - utf8.RuneCountInString(suffix)
	maxPrefixBytes := githubAppMaxCommentBytes - len(suffix)
	if maxPrefixRunes <= utf8.RuneCountInString(marker)+1 || maxPrefixBytes <= len(marker)+1 {
		return marker + suffix
	}

	prefix := strings.TrimSuffix(body, footer)
	var b strings.Builder
	runes := 0
	for _, r := range prefix {
		rLen := utf8.RuneLen(r)
		if rLen < 0 {
			rLen = 1
		}
		if runes+1 > maxPrefixRunes || b.Len()+rLen > maxPrefixBytes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	out := strings.TrimRight(b.String(), " \t\n") + suffix
	if !strings.HasPrefix(out, marker) {
		return marker + "\n" + suffix
	}
	return out
}
