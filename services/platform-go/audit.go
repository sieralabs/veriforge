package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

const (
	maxAuditBodyBytes         int64 = 8 << 20 // 8 MiB bundle limit
	maxAuditSubmittedFiles          = 500     // validated files accepted in one bundle before 50-file review cap
	maxAuditRepoChars               = 200
	maxAuditRefChars                = 128
	maxAuditFindingsPerResult       = 200
	maxAuditHintsPerFinding         = bugbank.MaxInjectedEntries // 5
	maxAuditRetainedRecords         = 256
	defaultAuditRateLimit           = 60
	defaultAuditRateWindow          = time.Hour
	defaultAuditWaitTimeout         = 5 * time.Minute
	maxAuditWaitSeconds             = 900
	auditJobPrefix                  = "audit-"
	auditPollInterval               = 200 * time.Millisecond
)

var (
	auditJobIDPattern       = regexp.MustCompile(`^audit-[0-9a-f]{24}$`)
	auditRepoAllowedPattern = regexp.MustCompile(`^[A-Za-z0-9._/@:-]+$`)
	auditRefAllowedPattern  = regexp.MustCompile(`^[A-Za-z0-9._/@:+-]+$`)
	auditEncodedTraversalRe = regexp.MustCompile(`(?i)%(?:2e|2f|5c|00)`)
	validAuditEcosystems    = map[string]bool{
		"":           true,
		"auto":       true,
		"wordpress":  true,
		"php":        true,
		"go":         true,
		"typescript": true,
		"javascript": true,
		"python":     true,
		"rust":       true,
		"generic":    true,
	}
)

type auditSubmitRequest struct {
	Repository  string              `json:"repository"`
	Ref         string              `json:"ref,omitempty"`
	Ecosystem   string              `json:"ecosystem,omitempty"`
	Files       []ReviewContentItem `json:"files"`
	Wait        *bool               `json:"wait,omitempty"`
	WaitSeconds *int                `json:"wait_seconds,omitempty"`
}

// AuditFinding is one risk-ranked codebase audit finding.
type AuditFinding struct {
	FindingID        string   `json:"finding_id"`
	Rank             int      `json:"rank"`
	RiskScore        int      `json:"risk_score"`
	Severity         string   `json:"severity"`
	Exposure         string   `json:"exposure"`
	File             string   `json:"file"`
	Line             int      `json:"line"`
	Category         string   `json:"category"`
	Title            string   `json:"title"`
	Evidence         string   `json:"evidence"`
	EvidenceRef      string   `json:"evidence_ref"`
	PatternHintIDs   []string `json:"pattern_hint_ids"`
	SurfaceEntry     string   `json:"surface_entry,omitempty"`
	Source           string   `json:"source"`
	Validated        bool     `json:"validated"`
	CitationVerified bool     `json:"citation_verified"`
}

// AuditBankContext exposes live counts from the Bug Patterns Bank and Security
// Patterns Bank alongside the production pattern IDs injected into this audit.
type AuditBankContext struct {
	BugBankAvailable      bool     `json:"bug_bank_available"`
	BugBankTotal          int      `json:"bug_bank_total"`
	BugBankSecurityTotal  int      `json:"bug_bank_security_total"`
	SecurityBankAvailable bool     `json:"security_bank_available"`
	SecurityBankTotal     int      `json:"security_bank_total"`
	InjectedHintIDs       []string `json:"injected_hint_ids"`
}

// AuditResult is the public API response for POST /v1/audits and GET /v1/audits/{job_id}.
type AuditResult struct {
	JobID             string                `json:"job_id"`
	Status            JobState              `json:"status"`
	Repository        string                `json:"repository"`
	Ref               string                `json:"ref"`
	Mode              string                `json:"mode"`
	SurfaceMap        AuditSurfaceMap       `json:"surface_map"`
	Findings          []AuditFinding        `json:"findings"`
	Truncation        *openReviewTruncation `json:"truncation"`
	Warnings          []string              `json:"warnings,omitempty"`
	ModelStatus       string                `json:"model_status,omitempty"`
	CitationsVerified *int                  `json:"citations_verified,omitempty"`
	CitationsDropped  *int                  `json:"citations_dropped,omitempty"`
	BankContext       AuditBankContext      `json:"bank_context"`
	RateLimit         openRateStatus        `json:"rate_limit"`
	CreatedAt         string                `json:"created_at"`
}

type auditStoredRecord struct {
	JobID                 string                      `json:"job_id"`
	OwnerKey              string                      `json:"owner_key"`
	OrchestratorTenant    string                      `json:"orchestrator_tenant"`
	Repository            string                      `json:"repository"`
	Ref                   string                      `json:"ref"`
	Ecosystem             string                      `json:"ecosystem,omitempty"`
	SurfaceMap            AuditSurfaceMap             `json:"surface_map"`
	DeterministicFindings []deterministicAuditFinding `json:"deterministic_findings,omitempty"`
	Truncation            *openReviewTruncation       `json:"truncation"`
	Warnings              []string                    `json:"warnings,omitempty"`
	CreatedAt             time.Time                   `json:"created_at"`
	// Finalized snapshot cached once the orchestrator job reaches a terminal state.
	TerminalStatus    JobState         `json:"terminal_status,omitempty"`
	TerminalFindings  []AuditFinding   `json:"terminal_findings,omitempty"`
	TerminalModelStat string           `json:"terminal_model_status,omitempty"`
	TerminalCitVer    *int             `json:"terminal_citations_verified,omitempty"`
	TerminalCitDrop   *int             `json:"terminal_citations_dropped,omitempty"`
	TerminalBugBank   *BugBankMetadata `json:"terminal_bug_bank,omitempty"`
	TerminalWarnings  []string         `json:"terminal_warnings,omitempty"`
	diskDirty         bool
}

type authenticatedAuditActor struct {
	actorKind          string // "user" or "tenant"
	ownerKey           string // "user:<id>" or "tenant:<tenant_id>"
	orchestratorTenant string // "audit-user:<id>" or "<tenant_id>"
	rateKey            string
	userID             string
	principal          *Principal
	tenantID           string
}

type auditService struct {
	orchestrator  *Orchestrator
	authorizer    *Authorizer
	openReviews   *openReviewService
	userAccounts  *userAccountService
	retrieverMu   sync.Mutex
	retriever     *bugbank.Retriever
	retrieverInit bool
	retrieverFn   func() *bugbank.Retriever
	limiter       *ipRateLimiter
	allowlist     *ipAllowlist
	storeDir      string
	now           func() time.Time
	mu            sync.Mutex
	records       map[string]*auditStoredRecord
	quotaMu       sync.Mutex
	quotaInFly    map[string]int
	quotaFallback map[string]int
}

func auditRateLimitFromEnv() (int, time.Duration) {
	limit := defaultAuditRateLimit
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_AUDIT_RATE_LIMIT")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= 10000 {
			limit = parsed
		}
	}
	window := defaultAuditRateWindow
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_AUDIT_RATE_WINDOW")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed >= time.Second && parsed <= 24*time.Hour {
			window = parsed
		}
	}
	return limit, window
}

func auditStoreDirFromEnv() string {
	if p := strings.TrimSpace(os.Getenv("VERIFORGE_AUDIT_STORE_DIR")); p != "" {
		return p
	}
	if dir := eval.DatasetDirFromEnv(os.Getenv); dir != "" {
		return filepath.Join(dir, "audits")
	}
	return ""
}

func newAuditService(
	o *Orchestrator,
	authorizer *Authorizer,
	openReviews *openReviewService,
	userAccounts *userAccountService,
) *auditService {
	limit, window := auditRateLimitFromEnv()
	svc := &auditService{
		orchestrator:  o,
		authorizer:    authorizer,
		openReviews:   openReviews,
		userAccounts:  userAccounts,
		limiter:       newIPRateLimiter(limit, window),
		allowlist:     openRateAllowlistFromEnv(),
		storeDir:      auditStoreDirFromEnv(),
		now:           func() time.Time { return time.Now().UTC() },
		records:       make(map[string]*auditStoredRecord),
		quotaInFly:    make(map[string]int),
		quotaFallback: make(map[string]int),
	}
	return svc
}

var (
	sharedAuditSeedRetrieverOnce sync.Once
	sharedAuditSeedRetriever     *bugbank.Retriever
)

func (s *auditService) getRetriever() *bugbank.Retriever {
	if s.retrieverFn != nil {
		if r := s.retrieverFn(); r != nil {
			return r
		}
	}
	s.retrieverMu.Lock()
	defer s.retrieverMu.Unlock()
	if s.retrieverInit {
		return s.retriever
	}
	s.retrieverInit = true
	if strings.TrimSpace(os.Getenv("VERIFORGE_SECBANK_PRODUCTION_DIR")) != "" {
		s.retriever = newAuditBankRetriever()
		return s.retriever
	}
	sharedAuditSeedRetrieverOnce.Do(func() {
		sharedAuditSeedRetriever = newAuditBankRetriever()
	})
	s.retriever = sharedAuditSeedRetriever
	return s.retriever
}

// newAuditBankRetriever builds a production-only retriever over the embedded
// Bug Patterns Bank seed plus any optional on-disk production directory (and
// optional operator-mounted production security-bank directory). Held-out and
// measurement entries are rejected unconditionally by bugbank.NewRetriever.
func newAuditBankRetriever() *bugbank.Retriever {
	entries, err := bugbank.SeedEntries()
	if err != nil {
		log.Printf("veriforge platform: audit bank seed load failed: %s", sanitizeForLog(err.Error()))
		entries = nil
	}
	cfg := bugbank.ConfigFromEnv(os.Getenv)
	if cfg.ProductionDir != "" {
		if dirEntries, _, dirErr := bugbank.LoadProductionDir(cfg.ProductionDir); dirErr == nil && len(dirEntries) > 0 {
			entries = bugbank.MergeEntries(dirEntries, entries)
		}
	}
	if secDir := strings.TrimSpace(os.Getenv("VERIFORGE_SECBANK_PRODUCTION_DIR")); secDir != "" {
		if secEntries, _, secErr := bugbank.LoadProductionDir(secDir); secErr == nil && len(secEntries) > 0 {
			entries = bugbank.MergeEntries(secEntries, entries)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), entries, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)
}

func generateAuditJobID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return auditJobPrefix + hex.EncodeToString(raw[:]), nil
}

func validateAuditPath(raw string) error {
	if raw == "" {
		return errors.New("file path must not be empty")
	}
	if utf8.RuneCountInString(raw) > maxReviewContentPathChars {
		return fmt.Errorf("file path exceeds maximum length of %d characters", maxReviewContentPathChars)
	}
	if strings.Contains(raw, "\\") {
		return errors.New("file path must use forward slashes")
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || strings.HasPrefix(raw, "./") {
		return errors.New("file path must be a clean relative path")
	}
	if auditEncodedTraversalRe.MatchString(raw) {
		return errors.New("file path must not contain percent-encoded traversal or separator characters")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' {
			return errors.New("file path must not contain control characters")
		}
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("file path must not contain empty, '.', or '..' traversal segments")
		}
	}
	return nil
}

func decodeAuditSubmitRequest(w http.ResponseWriter, r *http.Request) (auditSubmitRequest, error) {
	var req auditSubmitRequest
	if r.ContentLength > maxAuditBodyBytes {
		return req, &http.MaxBytesError{Limit: maxAuditBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxAuditBodyBytes))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return req, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return req, err
	}
	if err := validateAuditSubmitRequest(&req); err != nil {
		return req, err
	}
	return req, nil
}

func validateAuditSubmitRequest(req *auditSubmitRequest) error {
	req.Repository = strings.TrimSpace(req.Repository)
	if req.Repository == "" || utf8.RuneCountInString(req.Repository) > maxAuditRepoChars || !auditRepoAllowedPattern.MatchString(req.Repository) {
		return errors.New("repository must be a valid non-empty identifier (max 200 chars)")
	}
	req.Ref = strings.TrimSpace(req.Ref)
	if req.Ref == "" {
		req.Ref = "HEAD-0000000"
	} else if utf8.RuneCountInString(req.Ref) > maxAuditRefChars || !auditRefAllowedPattern.MatchString(req.Ref) {
		return errors.New("ref must be a valid branch, tag, or commit identifier (max 128 chars)")
	}
	req.Ecosystem = strings.ToLower(strings.TrimSpace(req.Ecosystem))
	if !validAuditEcosystems[req.Ecosystem] {
		return errors.New("ecosystem is not supported")
	}
	if req.WaitSeconds != nil && (*req.WaitSeconds < 1 || *req.WaitSeconds > maxAuditWaitSeconds) {
		return fmt.Errorf("wait_seconds must be between 1 and %d", maxAuditWaitSeconds)
	}
	if len(req.Files) == 0 {
		return errors.New("files must be a non-empty array")
	}
	if len(req.Files) > maxAuditSubmittedFiles {
		return fmt.Errorf("files must contain at most %d items per bundle", maxAuditSubmittedFiles)
	}
	seenPaths := make(map[string]bool, len(req.Files))
	parentDirs := make(map[string]bool)
	for _, item := range req.Files {
		if err := validateAuditPath(item.Path); err != nil {
			return fmt.Errorf("invalid path %q: %w", sanitizeForLog(item.Path), err)
		}
		if seenPaths[item.Path] {
			return fmt.Errorf("duplicate file path %q", sanitizeForLog(item.Path))
		}
		seenPaths[item.Path] = true
		parts := strings.Split(item.Path, "/")
		for i := 1; i < len(parts); i++ {
			parentDirs[strings.Join(parts[:i], "/")] = true
		}
		if strings.ContainsRune(item.Content, '\x00') {
			return fmt.Errorf("file %q must not contain NUL bytes", sanitizeForLog(item.Path))
		}
	}
	for p := range seenPaths {
		if parentDirs[p] {
			return fmt.Errorf("file path %q collides with a directory prefix", sanitizeForLog(p))
		}
	}
	return nil
}

func normalizeAuditCommitSHA(ref string) string {
	trimmed := strings.TrimSpace(ref)
	if utf8.RuneCountInString(trimmed) >= 7 {
		return trimmed
	}
	sum := sha256.Sum256([]byte("audit-ref:" + trimmed))
	return hex.EncodeToString(sum[:6])
}

// prioritizeAuditFiles orders bundle files so files containing higher-exposure
// surface-map entry points and source-code files are admitted first before the
// 50-file / 2,000,000-char / 20-chunk review limits are applied.
func prioritizeAuditFiles(files []ReviewContentItem, surface AuditSurfaceMap) []ReviewContentItem {
	fileScore := make(map[string]int, len(files))
	for _, ep := range surface.EntryPoints {
		score := auditExposureWeight(ep.Exposure) * 10
		if len(ep.MissingGuards) > 0 {
			score += 5
		}
		if score > fileScore[ep.File] {
			fileScore[ep.File] = score
		}
	}
	for _, f := range files {
		if fileScore[f.Path] == 0 && auditEcosystemForFile(f.Path, f.Content) != "" {
			fileScore[f.Path] = 2
		}
	}
	ordered := append([]ReviewContentItem(nil), files...)
	sort.SliceStable(ordered, func(i, j int) bool {
		si := fileScore[ordered[i].Path]
		sj := fileScore[ordered[j].Path]
		if si != sj {
			return si > sj
		}
		return ordered[i].Path < ordered[j].Path
	})
	return ordered
}

// prepareAuditBundleContents applies the review pipeline caps (50 files,
// 2,000,000 chars, 20 chunks) with PR #230 explicit truncation tracking.
func prepareAuditBundleContents(files []ReviewContentItem, surface AuditSurfaceMap) ([]ReviewContentItem, *openReviewTruncation, []string) {
	ordered := prioritizeAuditFiles(files, surface)
	tracker := newTruncationTracker()
	admitted := make([]ReviewContentItem, 0, min(len(ordered), maxReviewContents))

	for _, item := range ordered {
		chars := utf8.RuneCountInString(item.Content)
		tracker.receivedFile(chars)
		if len(admitted) >= maxReviewContents {
			tracker.dropFile(item.Path, truncationReasonFileLimit)
			continue
		}
		admitted = append(admitted, item)
	}

	preTrim := append([]ReviewContentItem(nil), admitted...)
	tracker.notePreTrimContents(preTrim)
	trimmedContents, trimmedPaths, trimmed := trimContentsToChunkedCaps(admitted)
	if trimmed {
		tracker.applyTrim(preTrim, trimmedContents, trimmedPaths)
		admitted = trimmedContents
	}

	trunc := tracker.finalize(admitted, len(tracker.dropped) > 0 || trimmed)
	var warnings []string
	if trunc.Truncated && trunc.Summary != "" {
		warnings = append(warnings, trunc.Summary)
	}
	return admitted, trunc, warnings
}

func (s *auditService) authenticateAuditRequest(w http.ResponseWriter, r *http.Request) (authenticatedAuditActor, bool) {
	// 1. Personal API key (Authorization: Bearer vf_live_...)
	if _, hasPersonalKey := parsePersonalAPIKeyHeader(r); hasPersonalKey {
		if s.openReviews == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "personal API key authentication is unavailable")
			return authenticatedAuditActor{}, false
		}
		user, ok := s.openReviews.authenticatePersonalAPIKey(w, r, "review")
		if !ok {
			return authenticatedAuditActor{}, false
		}
		return authenticatedAuditActor{
			actorKind:          "user",
			ownerKey:           "user:" + user.ID,
			orchestratorTenant: "audit-user:" + user.ID,
			rateKey:            "audit:user:" + user.ID,
			userID:             user.ID,
		}, true
	}

	// 2. Platform bearer token (Authorization: Bearer <token>)
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		if s.authorizer != nil {
			if principal, ok := s.authorizer.Authenticate(r); ok {
				tenantHeader := strings.TrimSpace(r.Header.Get("X-Veriforge-Tenant"))
				if tenantHeader != "" && tenantHeader != principal.TenantID {
					writeDenied(w)
					return authenticatedAuditActor{}, false
				}
				p := principal
				return authenticatedAuditActor{
					actorKind:          "tenant",
					ownerKey:           "tenant:" + principal.TenantID,
					orchestratorTenant: principal.TenantID,
					rateKey:            "audit:tenant:" + principal.TenantID,
					principal:          &p,
					tenantID:           principal.TenantID,
				}, true
			}
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer credential")
		return authenticatedAuditActor{}, false
	}

	// 3. Dashboard session cookie (requires CSRF check on state-changing requests)
	if _, err := r.Cookie(sessionCookieName); err == nil {
		if s.userAccounts == nil || s.userAccounts.initErr != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "session authentication is unavailable")
			return authenticatedAuditActor{}, false
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.userAccounts.enforceCSRF(w, r, false) {
				return authenticatedAuditActor{}, false
			}
		}
		profile, ok := s.userAccounts.requireSession(w, r)
		if !ok {
			return authenticatedAuditActor{}, false
		}
		return authenticatedAuditActor{
			actorKind:          "user",
			ownerKey:           "user:" + profile.ID,
			orchestratorTenant: "audit-user:" + profile.ID,
			rateKey:            "audit:user:" + profile.ID,
			userID:             profile.ID,
		}, true
	}

	writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required (API key, bearer token, or dashboard session)")
	return authenticatedAuditActor{}, false
}

func (s *auditService) checkRateLimit(w http.ResponseWriter, r *http.Request, rateKey string) (openRateStatus, bool) {
	trustForwarded := trustForwardedHeaders()
	ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
	untrustedFwd := hasUntrustedForwardedHeaders(r, trustForwarded)
	bypass := !untrustedFwd && s.allowlist != nil && (s.allowlist.contains(ip) || (loopbackProxy != "" && s.allowlist.contains(loopbackProxy)))
	if bypass {
		return s.limiter.unlimitedStatus(), true
	}
	allowed, status, _, _ := s.limiter.allowWithCharge(rateKey)
	if !allowed {
		retryAfter := int(time.Until(status.ResetAt).Seconds())
		if retryAfter < 1 {
			retryAfter = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "audit submission rate limit exceeded")
		return status, false
	}
	return status, true
}

func (s *auditService) submitHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		actor, ok := s.authenticateAuditRequest(w, r)
		if !ok {
			return
		}

		req, err := decodeAuditSubmitRequest(w, r)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				r.Body = http.NoBody
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "audit bundle exceeds the 8 MiB maximum size")
				return
			}
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_audit_request", redactSecretsInText(err.Error()))
			return
		}

		// Platform bearer tokens enforce repository + role authorization matching /v1/reviews.
		if actor.actorKind == "tenant" && actor.principal != nil {
			if !s.authorizer.Authorize(*actor.principal, "audit_submit", actor.tenantID, req.Repository) {
				writeDenied(w)
				return
			}
		}

		// User accounts enforce monthly plan quota matching /v1/open/reviews.
		// Hold quotaMu across the quota lookup and in-flight reservation so
		// concurrent submissions cannot race past the monthly cap.
		quotaReleased := true
		quotaKey := ""
		if actor.actorKind == "user" && s.userAccounts != nil && s.userAccounts.store != nil {
			quotaKey = actor.userID + ":" + s.now().UTC().Format("2006-01")
			s.quotaMu.Lock()
			used, limit, plan, qerr := s.userAccounts.store.monthlyReviewQuota(actor.userID)
			if qerr != nil {
				s.quotaMu.Unlock()
				log.Printf("veriforge platform: audit monthly quota lookup failed for user %s: %s", sanitizeForLog(actor.userID), sanitizeForLog(qerr.Error()))
				writeError(w, http.StatusServiceUnavailable, "quota_unavailable", "could not verify monthly plan quota")
				return
			}
			if limit > 0 {
				if s.quotaInFly == nil {
					s.quotaInFly = make(map[string]int)
				}
				if used+s.quotaInFly[quotaKey]+s.quotaFallback[quotaKey] >= limit {
					s.quotaMu.Unlock()
					writeError(w, http.StatusTooManyRequests, "monthly_quota_exceeded", "monthly review quota exceeded for "+plan+" plan")
					return
				}
				s.quotaInFly[quotaKey]++
				quotaReleased = false
			}
			s.quotaMu.Unlock()
		}
		releaseUserQuota := func() {
			if !quotaReleased && quotaKey != "" {
				s.quotaMu.Lock()
				if s.quotaInFly[quotaKey] <= 1 {
					delete(s.quotaInFly, quotaKey)
				} else {
					s.quotaInFly[quotaKey]--
				}
				s.quotaMu.Unlock()
				quotaReleased = true
			}
		}
		defer releaseUserQuota()

		rateStatus, allowed := s.checkRateLimit(w, r, actor.rateKey)
		if !allowed {
			return
		}

		// Stage 1: deterministic surface map across validated bundle files.
		surface, detFindings := buildAuditSurfaceMap(req.Files, req.Ecosystem)

		// Stage 2: enforce bundle caps with PR #230 explicit truncation tracking.
		admittedContents, trunc, warnings := prepareAuditBundleContents(req.Files, surface)
		if len(admittedContents) == 0 {
			writeError(w, http.StatusBadRequest, "invalid_audit_request", "bundle contains no reviewable files within size limits")
			return
		}

		jobID, err := generateAuditJobID()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "could not allocate audit job identifier")
			return
		}

		job := ReviewJob{
			JobID:       jobID,
			Repository:  req.Repository,
			CommitSHA:   normalizeAuditCommitSHA(req.Ref),
			Mode:        "security",
			Files:       extractPaths(admittedContents),
			Contents:    admittedContents,
			DiffContext: formatAuditSurfaceContext(surface),
			contentKind: bugbank.ContentKindSource,
		}

		tenantReserved := false
		var submitErr error
		if actor.actorKind == "tenant" && actor.principal != nil {
			_, _, submitErr = s.orchestrator.SubmitOwnedWithReservation(job, "", actor.orchestratorTenant, func() bool {
				tenantReserved = s.authorizer.Reserve(*actor.principal, "audit_submit", actor.tenantID, req.Repository)
				return tenantReserved
			})
			if submitErr != nil && tenantReserved && !isUncertainPersistence(submitErr) {
				s.authorizer.Release(actor.tenantID)
			}
		} else {
			_, _, submitErr = s.orchestrator.SubmitOwned(job, "", actor.orchestratorTenant)
		}
		if errors.Is(submitErr, errTenantQuotaExceeded) || errors.Is(submitErr, errTenantOwnership) {
			writeDenied(w)
			return
		}
		if submitErr != nil {
			if errors.Is(submitErr, errLifecycleCapacity) {
				writeError(w, http.StatusConflict, "lifecycle_capacity_exceeded", submitErr.Error())
				return
			}
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "audit job could not be durably queued")
			return
		}

		now := s.now().UTC()
		rec := &auditStoredRecord{
			JobID:                 jobID,
			OwnerKey:              actor.ownerKey,
			OrchestratorTenant:    actor.orchestratorTenant,
			Repository:            req.Repository,
			Ref:                   req.Ref,
			Ecosystem:             req.Ecosystem,
			SurfaceMap:            surface,
			DeterministicFindings: detFindings,
			Truncation:            cloneOpenReviewTruncation(trunc),
			Warnings:              append([]string(nil), warnings...),
			CreatedAt:             now,
		}
		s.saveRecord(rec)

		// Record usage for user accounts on accepted submission so audits share the
		// exact same monthly plan quota accounting as review submissions. If durable
		// upsert fails transiently, preserve the usage count in quotaFallback so
		// the monthly cap still holds for this process lifetime.
		if actor.actorKind == "user" && s.userAccounts != nil && s.userAccounts.store != nil {
			if _, upsertErr := s.userAccounts.store.upsertReview(actor.userID, UserReviewRecord{
				JobID:      jobID,
				Kind:       "audit",
				Repository: req.Repository,
				Status:     string(StateQueued),
				Mode:       "security",
				RecordedAt: now,
			}); upsertErr != nil {
				log.Printf("veriforge platform: failed to record audit usage for user %s job %s: %s",
					sanitizeForLog(actor.userID), sanitizeJobIDForLog(jobID), sanitizeForLog(upsertErr.Error()))
				if quotaKey != "" {
					s.quotaMu.Lock()
					if s.quotaFallback == nil {
						s.quotaFallback = make(map[string]int)
					}
					s.quotaFallback[quotaKey]++
					s.quotaMu.Unlock()
				}
			}
		}
		releaseUserQuota()

		// Public Cloudflare ingress always returns 202 immediately so edge timeouts cannot occur.
		waitForCompletion := true
		if req.Wait != nil {
			waitForCompletion = *req.Wait
		}
		if strings.TrimSpace(r.Header.Get(publicIngressHeader)) == "1" {
			waitForCompletion = false
		}
		if waitForCompletion {
			timeout := defaultAuditWaitTimeout
			if req.WaitSeconds != nil {
				timeout = time.Duration(*req.WaitSeconds) * time.Second
			}
			s.waitForTerminal(r.Context(), rec, timeout)
		}

		res := s.buildAuditResult(rec, rateStatus)
		statusCode := http.StatusAccepted
		if res.Status == StateCompleted || res.Status == StateFailed || res.Status == StateCancelled {
			statusCode = http.StatusOK
		}
		w.Header().Set("Location", "/v1/audits/"+jobID)
		writeJSON(w, statusCode, res)
	}
}

func (s *auditService) statusHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		actor, ok := s.authenticateAuditRequest(w, r)
		if !ok {
			return
		}
		jobID := strings.TrimSpace(r.PathValue("job_id"))
		if !auditJobIDPattern.MatchString(jobID) {
			writeError(w, http.StatusNotFound, "job_not_found", "audit job not found")
			return
		}
		rec, found := s.loadRecord(jobID)
		if !found || rec.OwnerKey != actor.ownerKey {
			writeError(w, http.StatusNotFound, "job_not_found", "audit job not found")
			return
		}
		if actor.actorKind == "tenant" && actor.principal != nil {
			if !s.authorizer.Authorize(*actor.principal, "audit_read", actor.tenantID, rec.Repository) {
				writeDenied(w)
				return
			}
		}

		rateStatus := s.limiter.unlimitedStatus()
		writeJSON(w, http.StatusOK, s.buildAuditResult(rec, rateStatus))
	}
}

func (s *auditService) waitForTerminal(ctx context.Context, rec *auditStoredRecord, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		res, _, _, ok := s.orchestrator.snapshotOwned(rec.JobID, rec.OrchestratorTenant)
		if ok && (res.Status == StateCompleted || res.Status == StateFailed || res.Status == StateCancelled) {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		timer := time.NewTimer(auditPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *auditService) buildAuditResult(rec *auditStoredRecord, rateStatus openRateStatus) AuditResult {
	s.mu.Lock()
	snap := *rec
	snap.Warnings = append([]string(nil), rec.Warnings...)
	snap.TerminalFindings = append([]AuditFinding(nil), rec.TerminalFindings...)
	snap.TerminalWarnings = append([]string(nil), rec.TerminalWarnings...)
	snap.TerminalBugBank = cloneBugBankMetadata(rec.TerminalBugBank)
	snap.Truncation = cloneOpenReviewTruncation(rec.Truncation)
	s.mu.Unlock()

	var reviewRes ReviewResult
	haveLive := false
	if s.orchestrator != nil {
		res, _, _, ok := s.orchestrator.snapshotOwned(snap.JobID, snap.OrchestratorTenant)
		if ok {
			reviewRes = res
			haveLive = true
		}
	}

	status := snap.TerminalStatus
	modelStatus := snap.TerminalModelStat
	citVer := snap.TerminalCitVer
	citDrop := snap.TerminalCitDrop
	bugBankMeta := snap.TerminalBugBank
	findings := snap.TerminalFindings
	warnings := append([]string(nil), snap.Warnings...)

	if haveLive {
		status = reviewRes.Status
		modelStatus = reviewRes.ModelStatus
		citVer = reviewRes.CitationsVerified
		citDrop = reviewRes.CitationsDropped
		bugBankMeta = reviewRes.BugBank
		for _, wMsg := range reviewRes.Warnings {
			redactedW := redactSecretsInText(wMsg)
			if !containsString(warnings, redactedW) {
				warnings = append(warnings, redactedW)
			}
		}
		if status == StateCompleted {
			findings = s.rankAndEnrichFindings(&snap, reviewRes.Findings, bugBankMeta)
			s.cacheTerminalOutcome(rec, status, findings, modelStatus, citVer, citDrop, bugBankMeta, warnings)
		} else if status == StateFailed || status == StateCancelled {
			findings = s.rankAndEnrichFindings(&snap, nil, bugBankMeta)
			s.cacheTerminalOutcome(rec, status, findings, modelStatus, citVer, citDrop, bugBankMeta, warnings)
		} else {
			findings = []AuditFinding{}
		}
	} else {
		if status == "" {
			status = StateQueued
		}
		if findings == nil {
			findings = []AuditFinding{}
		}
		for _, wMsg := range snap.TerminalWarnings {
			if !containsString(warnings, wMsg) {
				warnings = append(warnings, wMsg)
			}
		}
	}

	bankCtx := liveAuditBankContext(bugBankMeta)
	return AuditResult{
		JobID:             snap.JobID,
		Status:            status,
		Repository:        snap.Repository,
		Ref:               snap.Ref,
		Mode:              "audit",
		SurfaceMap:        snap.SurfaceMap,
		Findings:          findings,
		Truncation:        cloneOpenReviewTruncation(snap.Truncation),
		Warnings:          warnings,
		ModelStatus:       modelStatus,
		CitationsVerified: citVer,
		CitationsDropped:  citDrop,
		BankContext:       bankCtx,
		RateLimit:         rateStatus,
		CreatedAt:         snap.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func liveAuditBankContext(bugBankMeta *BugBankMetadata) AuditBankContext {
	bugAgg := bugBankAggregate()
	secAgg := loadSecBankAggregate()
	injected := []string{}
	if bugBankMeta != nil && bugBankMeta.Assisted {
		for _, entry := range bugBankMeta.Entries {
			if len(injected) >= maxAuditHintsPerFinding {
				break
			}
			injected = append(injected, entry.ID)
		}
	}
	return AuditBankContext{
		BugBankAvailable:      bugAgg.Available,
		BugBankTotal:          bugAgg.Total,
		BugBankSecurityTotal:  bugAgg.ByCategory["security"],
		SecurityBankAvailable: secAgg.Available,
		SecurityBankTotal:     secAgg.Total,
		InjectedHintIDs:       injected,
	}
}

func (s *auditService) rankAndEnrichFindings(rec *auditStoredRecord, aiFindings []ReviewFinding, bugBankMeta *BugBankMetadata) []AuditFinding {
	// Index file -> best surface exposure & entry symbol.
	fileExposure := make(map[string]string)
	fileEntrySymbol := make(map[string]string)
	for _, ep := range rec.SurfaceMap.EntryPoints {
		cur, exists := fileExposure[ep.File]
		if !exists || auditExposureWeight(ep.Exposure) > auditExposureWeight(cur) {
			fileExposure[ep.File] = ep.Exposure
			fileEntrySymbol[ep.File] = ep.Symbol
		}
	}

	var combined []AuditFinding
	seen := make(map[string]bool)

	addFinding := func(severity, file string, line int, category, exposure, title, evidence, surfaceEntry, source string, validated, citationVerified bool) {
		if len(combined) >= maxAuditFindingsPerResult {
			return
		}
		if line < 1 {
			line = 1
		}
		sev := strings.ToLower(strings.TrimSpace(severity))
		if !validFindingSeverities[sev] {
			sev = "medium"
		}
		cleanTitle := redactSecretsInText(strings.TrimSpace(title))
		cleanEvidence := sanitizeSurfaceSnippet(evidence)
		if cleanTitle == "" {
			return
		}
		dedupeKey := fmt.Sprintf("%s:%d:%s", file, line, strings.ToLower(category))
		if seen[dedupeKey] {
			return
		}
		seen[dedupeKey] = true

		if exposure == "" {
			exposure = fileExposure[file]
			if exposure == "" {
				exposure = AuditExposureUnknown
			}
		}
		if surfaceEntry == "" {
			surfaceEntry = fileEntrySymbol[file]
		}
		hintIDs := s.matchFindingHintIDs(file, category, cleanTitle, cleanEvidence, bugBankMeta)
		riskScore := auditSeverityWeight(sev) * auditExposureWeight(exposure)
		combined = append(combined, AuditFinding{
			FindingID:        auditFindingID(rec.JobID, file, line, cleanTitle),
			RiskScore:        riskScore,
			Severity:         sev,
			Exposure:         exposure,
			File:             file,
			Line:             line,
			Category:         category,
			Title:            cleanTitle,
			Evidence:         cleanEvidence,
			EvidenceRef:      fmt.Sprintf("%s:%d", file, line),
			PatternHintIDs:   hintIDs,
			SurfaceEntry:     surfaceEntry,
			Source:           source,
			Validated:        validated,
			CitationVerified: citationVerified,
		})
	}

	// 1. Add citation-verified AI review pipeline findings first.
	for _, f := range aiFindings {
		cat := inferAuditCategory(f.Title, f.Evidence)
		exp, sym := inferFindingExposure(f.File, f.Line, rec.SurfaceMap, fileExposure, fileEntrySymbol)
		addFinding(f.Severity, f.File, f.Line, cat, exp, f.Title, f.Evidence, sym, "review_pipeline", f.Validated, f.CitationVerified)
	}

	// 2. Add deterministic high-signal security findings (deduped against AI findings on same file:line:category).
	for _, df := range rec.DeterministicFindings {
		addFinding(df.Severity, df.File, df.Line, df.Category, df.Exposure, df.Title, df.Evidence, df.SurfaceEntry, "deterministic", true, true)
	}

	// 3. Risk-rank deterministically: risk_score DESC, exposure DESC (unauthenticated > authenticated > admin), severity DESC, file/line/title ASC.
	sort.Slice(combined, func(i, j int) bool {
		if combined[i].RiskScore != combined[j].RiskScore {
			return combined[i].RiskScore > combined[j].RiskScore
		}
		ei := auditExposureWeight(combined[i].Exposure)
		ej := auditExposureWeight(combined[j].Exposure)
		if ei != ej {
			return ei > ej
		}
		si := auditSeverityWeight(combined[i].Severity)
		sj := auditSeverityWeight(combined[j].Severity)
		if si != sj {
			return si > sj
		}
		if combined[i].File != combined[j].File {
			return combined[i].File < combined[j].File
		}
		if combined[i].Line != combined[j].Line {
			return combined[i].Line < combined[j].Line
		}
		return combined[i].Title < combined[j].Title
	})

	for i := range combined {
		combined[i].Rank = i + 1
	}
	if combined == nil {
		combined = []AuditFinding{}
	}
	return combined
}

func (s *auditService) matchFindingHintIDs(file, category, title, evidence string, bugBankMeta *BugBankMetadata) []string {
	ids := make([]string, 0, maxAuditHintsPerFinding)
	seen := make(map[string]bool, maxAuditHintsPerFinding)
	appendID := func(id string) {
		if id == "" || seen[id] || len(ids) >= maxAuditHintsPerFinding {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}

	if retriever := s.getRetriever(); retriever != nil {
		queryText := strings.TrimSpace(title + "\n" + evidence)
		matches := retriever.MatchHintsForFinding(file, category, queryText, maxAuditHintsPerFinding)
		for _, m := range matches {
			appendID(m.ID)
		}
	}
	if bugBankMeta != nil && bugBankMeta.Assisted {
		for _, e := range bugBankMeta.Entries {
			appendID(e.ID)
		}
	}
	return ids
}

func inferFindingExposure(file string, line int, surface AuditSurfaceMap, fileExposure, fileEntrySymbol map[string]string) (string, string) {
	// Prefer the closest surface entry point in the same file within 150 lines.
	bestDist := 151
	bestExp := ""
	bestSym := ""
	for _, ep := range surface.EntryPoints {
		if ep.File != file {
			continue
		}
		dist := line - ep.Line
		if dist < 0 {
			dist = -dist
		}
		if dist < bestDist || (dist == bestDist && auditExposureWeight(ep.Exposure) > auditExposureWeight(bestExp)) {
			bestDist = dist
			bestExp = ep.Exposure
			bestSym = ep.Symbol
		}
	}
	if bestExp != "" {
		return bestExp, bestSym
	}
	if exp := fileExposure[file]; exp != "" {
		return exp, fileEntrySymbol[file]
	}
	return AuditExposureUnknown, ""
}

func inferAuditCategory(title, evidence string) string {
	lower := strings.ToLower(title + " " + evidence)
	for _, kw := range []string{
		"sql", "xss", "csrf", "nonce", "capability", "auth", "permission", "bypass",
		"injection", "traversal", "unserialize", "deserializ", "eval", "exec", "shell",
		"ssrf", "rce", "lfi", "rfi", "secret", "token", "privilege", "idor", "access control",
		"unauthenticated", "sanitize", "escape", "redirect", "cors", "cookie",
	} {
		if strings.Contains(lower, kw) {
			return "security"
		}
	}
	for _, kw := range []string{"race", "mutex", "deadlock", "concurrent", "goroutine", "lock"} {
		if strings.Contains(lower, kw) {
			return "concurrency"
		}
	}
	for _, kw := range []string{"leak", "close", "defer", "file handle", "socket", "fd", "timeout"} {
		if strings.Contains(lower, kw) {
			return "resource-lifecycle"
		}
	}
	for _, kw := range []string{"error", "exception", "panic", "unchecked", "swallow"} {
		if strings.Contains(lower, kw) {
			return "error-handling"
		}
	}
	for _, kw := range []string{"overflow", "bom", "unicode", "encoding", "truncat", "corrupt", "parse"} {
		if strings.Contains(lower, kw) {
			return "data-integrity"
		}
	}
	return "security"
}

func auditFindingID(jobID, file string, line int, title string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("veriforge:audit-finding:v1:%s\x00%s\x00%d\x00%s", jobID, file, line, title)))
	return "audf-" + hex.EncodeToString(sum[:8])
}

func extractPaths(items []ReviewContentItem) []string {
	paths := make([]string, len(items))
	for i, item := range items {
		paths[i] = item.Path
	}
	return paths
}

func (s *auditService) evictOldestRecordLocked() {
	for len(s.records) >= maxAuditRetainedRecords {
		var oldestID string
		var oldestTime time.Time
		for id, r := range s.records {
			if oldestID == "" || r.CreatedAt.Before(oldestTime) {
				oldestID = id
				oldestTime = r.CreatedAt
			}
		}
		if oldestID == "" {
			return
		}
		delete(s.records, oldestID)
	}
}

func (s *auditService) saveRecord(rec *auditStoredRecord) {
	s.mu.Lock()
	s.evictOldestRecordLocked()
	rec.diskDirty = s.storeDir != ""
	s.records[rec.JobID] = rec
	storeDir := s.storeDir
	snap := *rec
	s.mu.Unlock()

	if storeDir != "" && s.persistRecordToDisk(storeDir, &snap) {
		s.mu.Lock()
		if cur, ok := s.records[rec.JobID]; ok && cur == rec && cur.TerminalStatus == snap.TerminalStatus {
			cur.diskDirty = false
		}
		s.mu.Unlock()
	}
}

func equalIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *auditService) cacheTerminalOutcome(
	rec *auditStoredRecord,
	status JobState,
	findings []AuditFinding,
	modelStatus string,
	citVer, citDrop *int,
	bugBank *BugBankMetadata,
	warnings []string,
) {
	s.mu.Lock()
	changed := rec.TerminalStatus != status ||
		rec.TerminalModelStat != modelStatus ||
		!equalIntPtr(rec.TerminalCitVer, citVer) ||
		!equalIntPtr(rec.TerminalCitDrop, citDrop) ||
		!reflect.DeepEqual(rec.TerminalFindings, findings) ||
		!reflect.DeepEqual(rec.TerminalBugBank, bugBank) ||
		!reflect.DeepEqual(rec.TerminalWarnings, warnings)
	rec.TerminalStatus = status
	rec.TerminalFindings = append([]AuditFinding(nil), findings...)
	rec.TerminalModelStat = modelStatus
	rec.TerminalCitVer = citVer
	rec.TerminalCitDrop = citDrop
	rec.TerminalBugBank = cloneBugBankMetadata(bugBank)
	rec.TerminalWarnings = append([]string(nil), warnings...)
	if changed && s.storeDir != "" {
		rec.diskDirty = true
	}
	shouldPersist := s.storeDir != "" && rec.diskDirty
	storeDir := s.storeDir
	snap := *rec
	s.mu.Unlock()

	if shouldPersist && s.persistRecordToDisk(storeDir, &snap) {
		s.mu.Lock()
		if cur, ok := s.records[rec.JobID]; ok && cur == rec &&
			cur.TerminalStatus == snap.TerminalStatus &&
			cur.TerminalModelStat == snap.TerminalModelStat &&
			len(cur.TerminalFindings) == len(snap.TerminalFindings) {
			cur.diskDirty = false
		}
		s.mu.Unlock()
	}
}

func (s *auditService) loadRecord(jobID string) (*auditStoredRecord, bool) {
	s.mu.Lock()
	rec, ok := s.records[jobID]
	storeDir := s.storeDir
	s.mu.Unlock()
	if ok {
		return rec, true
	}
	if storeDir == "" || !auditJobIDPattern.MatchString(jobID) {
		return nil, false
	}
	path := filepath.Join(storeDir, jobID+".json")
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var loaded auditStoredRecord
	if err := json.Unmarshal(data, &loaded); err != nil || loaded.JobID != jobID {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, exists := s.records[jobID]; exists {
		return existing, true
	}
	s.evictOldestRecordLocked()
	s.records[jobID] = &loaded
	return &loaded, true
}

func (s *auditService) persistRecordToDisk(storeDir string, rec *auditStoredRecord) bool {
	if !auditJobIDPattern.MatchString(rec.JobID) {
		return false
	}
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		log.Printf("veriforge platform: audit store mkdir failed: %s", sanitizeForLog(err.Error()))
		return false
	}
	data, err := json.Marshal(rec)
	if err != nil {
		log.Printf("veriforge platform: audit record marshal failed: %s", sanitizeForLog(err.Error()))
		return false
	}
	target := filepath.Join(storeDir, rec.JobID+".json")
	if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
		log.Printf("veriforge platform: refusing to overwrite symlink audit record %s", sanitizeJobIDForLog(rec.JobID))
		return false
	}
	tmp, err := os.CreateTemp(storeDir, rec.JobID+".*.tmp")
	if err != nil {
		log.Printf("veriforge platform: audit record temp file failed: %s", sanitizeForLog(err.Error()))
		return false
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		log.Printf("veriforge platform: audit record chmod failed for %s: %s", sanitizeJobIDForLog(rec.JobID), sanitizeForLog(err.Error()))
		_ = tmp.Close()
		return false
	}
	if _, err := tmp.Write(data); err != nil {
		log.Printf("veriforge platform: audit record write failed for %s: %s", sanitizeJobIDForLog(rec.JobID), sanitizeForLog(err.Error()))
		_ = tmp.Close()
		return false
	}
	if err := tmp.Sync(); err != nil {
		log.Printf("veriforge platform: audit record sync failed for %s: %s", sanitizeJobIDForLog(rec.JobID), sanitizeForLog(err.Error()))
		_ = tmp.Close()
		return false
	}
	if err := tmp.Close(); err != nil {
		log.Printf("veriforge platform: audit record close failed for %s: %s", sanitizeJobIDForLog(rec.JobID), sanitizeForLog(err.Error()))
		return false
	}
	if err := os.Rename(tmpPath, target); err != nil {
		log.Printf("veriforge platform: audit record rename failed: %s", sanitizeForLog(err.Error()))
		return false
	}
	cleanup = false
	return true
}
