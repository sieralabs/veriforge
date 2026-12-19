package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// maxOpenDiffReconstructionLines bounds the aggregate postimage
// reconstruction work per submission in lines. It moves to the chunked
// scale so a 2,000,000-character file reconstructs fully while still
// bounding sparse-hunk padding (a hunk near line 2,000,000 reconstructs
// ~2M mostly blank lines before the character caps clip it).
const maxOpenDiffReconstructionLines = maxChunkedReviewReconstructionWindow

const (
	maxOpenRateLimiterIPs    = 10000
	openReviewPrepareTimeout = 90 * time.Second
	openReviewTenant         = "open"
	openReviewJobPrefix      = "open-"
	defaultOpenRateLimit     = 30
	defaultOpenRateWindow    = time.Hour
	defaultOpenRateAllowlist = "159.89.197.202,localhost"
	defaultOpenReviewWait    = 10 * time.Minute
	maxOpenReviewWait        = 15 * time.Minute
	// maxOpenReviewBodyBytes bounds the open review submission body. It is
	// raised to 8 MiB for the chunked large-diff path, aligning with
	// maxGitHubDiffBytes: a diff carrying up to 2,000,000 content
	// characters plus JSON escaping must fit.
	maxOpenReviewBodyBytes     = 8 << 20
	defaultPreparationSlots    = 4
	maxPreparationSlots        = 32
	maxOpenReviewWaitersPerJob = 4
	maxGitHubRefsBytes         = 32 << 20
	maxGitHubDiffBytes         = 8 << 20
	// maxGitHubRawFileBytes is the absolute byte ceiling for one raw file
	// fetch: the chunked total (2,000,000 characters) at the worst-case
	// 4-byte UTF-8 expansion. rawFile derives the actual cap from the
	// remaining chunked content budget and never exceeds this ceiling.
	maxGitHubRawFileBytes  = maxChunkedReviewTotalContentChars*4 + 1
	openReviewPollInterval = 250 * time.Millisecond
)

var (
	githubPullPathPattern = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull/([1-9][0-9]*)/?$`)
	githubNamePattern     = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,99})?$`)
	diffHeaderPattern     = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)
	hexSHAPattern         = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type openReviewRequest struct {
	PullRequestURL    string         `json:"pull_request_url,omitempty"`
	Diff              string         `json:"diff,omitempty"`
	ContextFiles      ReviewContents `json:"context_files,omitempty"`
	FullFiles         ReviewContents `json:"full_files,omitempty"`
	Mode              string         `json:"mode,omitempty"`
	Wait              *bool          `json:"wait,omitempty"`
	WaitSeconds       *int           `json:"wait_seconds,omitempty"`
	pullRequestURLSet bool
	diffSet           bool
}

type openReviewResponse struct {
	JobID       string          `json:"job_id"`
	Status      JobState        `json:"status"`
	Findings    []ReviewFinding `json:"findings"`
	ModelStatus string          `json:"model_status,omitempty"`
	// Model is the model provenance of the review (empty when no model
	// produced it). A chunked review may report a "+"-joined label when
	// the primary and fallback models both produced chunk findings.
	Model          string `json:"model,omitempty"`
	Repository     string `json:"repository"`
	PullRequest    *int   `json:"pull_request,omitempty"`
	PullRequestURL string `json:"pull_request_url,omitempty"`
	CommitSHA      string `json:"commit_sha"`
	Mode           string `json:"mode"`
	FilesReviewed  int    `json:"files_reviewed"`
	Truncated      bool   `json:"truncated"`
	// Truncation is the explicit partial-review metadata: always present,
	// so a client never has to guess whether findings cover the whole
	// input. Truncation.Partial mirrors Truncated.
	Truncation *openReviewTruncation `json:"truncation"`
	Warnings   []string              `json:"warnings,omitempty"`
	RateLimit  openRateStatus        `json:"rate_limit"`
	Coverage   *openReviewCoverage   `json:"coverage,omitempty"`
	BugBank    *BugBankMetadata      `json:"bug_bank,omitempty"`
}

// openReviewCoverage reports how much of the review input was included for
// review. Complete is false when the input was truncated, so empty findings must
// not be read as proof the whole change was reviewed; model_status separately
// reports whether a real model review ran.
//
// Coverage is stored in the job metadata once a worker finishes a chunked
// review and then reports real per-chunk and per-file numbers. Without
// stored coverage the response derives coverage from the input: single-pass
// inputs keep the historical one-chunk shape, and chunkable inputs report
// the planned chunk totals with zero reviewed chunks until a completed
// legacy/recording fallback fills them in.
//
// The citation counts (CitationsVerified/CitationsDropped) are filled in
// from the job metadata for a completed job whose worker ran deterministic
// citation verification (see citation_verify.go) — zero counts included,
// so a checked-empty review stays distinguishable from one that never ran
// the verification; they are omitted otherwise, so a queued or running job
// never claims citation counts. They
// are never stored inside a chunked job's stored coverage: the counts live
// in the job metadata next to it.
type openReviewCoverage struct {
	ChunksTotal    int   `json:"chunks_total"`
	ChunksReviewed int   `json:"chunks_reviewed"`
	ChunksFailed   int   `json:"chunks_failed"`
	FilesTotal     int   `json:"files_total"`
	FilesReviewed  int   `json:"files_reviewed"`
	Complete       bool  `json:"complete"`
	FailedChunks   []int `json:"failed_chunks"`
	// CitationsVerified counts the findings whose quoted evidence was
	// machine-verified against the reviewed content; CitationsDropped
	// counts the findings removed because their evidence did not match.
	// Both are pointers so a completed verification with zero counts
	// still serializes them (omitempty on a pointer omits only nil): a
	// checked-empty review is distinguishable from verification that did
	// not run, where both stay nil and absent.
	CitationsVerified *int `json:"citations_verified,omitempty"`
	CitationsDropped  *int `json:"citations_dropped,omitempty"`
}

// cloneOpenReviewCoverage deep-copies a coverage value, including its
// failed-chunk list and citation-count pointers. An empty non-nil list
// stays non-nil: coverage is serialized into recordings, results, and
// persistence, and the schemas require failed_chunks to be an array, so a
// clone must never turn [] into a nil that marshals as null.
func cloneOpenReviewCoverage(in *openReviewCoverage) *openReviewCoverage {
	if in == nil {
		return nil
	}
	out := *in
	if in.FailedChunks != nil {
		out.FailedChunks = make([]int, len(in.FailedChunks))
		copy(out.FailedChunks, in.FailedChunks)
	}
	if in.CitationsVerified != nil {
		verified := *in.CitationsVerified
		out.CitationsVerified = &verified
	}
	if in.CitationsDropped != nil {
		dropped := *in.CitationsDropped
		out.CitationsDropped = &dropped
	}
	return &out
}

type openRateStatus struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"reset_at"`
	Unlimited bool      `json:"unlimited,omitempty"`
}

type openPullRequest struct {
	Owner  string
	Repo   string
	Number int
	Full   string
	URL    string
}

type openReviewInput struct {
	repository     string
	pullRequest    *int
	pullRequestURL string
	commitSHA      string
	mode           string
	contents       []ReviewContentItem
	contextFiles   []ReviewContentItem
	diffContext    string
	files          []string
	private        bool
	truncated      bool
	truncation     *openReviewTruncation
	warnings       []string
	identity       string
	// coverage is the stored chunk coverage from the job metadata (or the
	// recording fallback); nil when no worker coverage has been stored.
	coverage *openReviewCoverage
	// oversized records that the admitted input exceeded the single-pass
	// limits and took the chunked path, even when the excerpts themselves
	// are no longer available to re-derive that.
	oversized bool
	// citationsRun records that the worker ran deterministic citation
	// verification for this job (set only on a completed job's metadata);
	// the counts next to it are then reported in the response coverage.
	citationsRun        bool
	citationsVerified   int
	citationsDropped    int
	bugBank             *BugBankMetadata
	authenticatedUserID string
}

type openAPIError struct {
	status  int
	code    string
	message string
}

func (e *openAPIError) Error() string { return e.message }

func invalidOpenRequest(message string) *openAPIError {
	return &openAPIError{status: http.StatusBadRequest, code: "invalid_open_review", message: message}
}

func upstreamOpenError(message string) *openAPIError {
	return &openAPIError{status: http.StatusBadGateway, code: "github_unavailable", message: message}
}

// ipRateLimiter is a bounded in-memory sliding-window limiter. Together
// with the global anonymous budget in open_budget.go it is the abuse
// control on the open endpoints: no accounts, keys, or approvals.
type ipRateEntry struct {
	at  time.Time
	seq uint64
}

type ipRateLimiter struct {
	mu       sync.Mutex
	limit    int
	window   time.Duration
	requests map[string][]ipRateEntry
	nextSeq  uint64
	now      func() time.Time
}

func newIPRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	if limit < 1 {
		limit = defaultOpenRateLimit
	}
	if window <= 0 {
		window = defaultOpenRateWindow
	}
	return &ipRateLimiter{limit: limit, window: window, requests: make(map[string][]ipRateEntry), now: func() time.Time { return time.Now().UTC() }}
}

func (l *ipRateLimiter) pruneExpiredLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for ip, requests := range l.requests {
		kept := requests[:0]
		for _, entry := range requests {
			if entry.at.After(cutoff) {
				kept = append(kept, entry)
			}
		}
		if len(kept) == 0 {
			delete(l.requests, ip)
		} else {
			l.requests[ip] = kept
		}
	}
}

func (l *ipRateLimiter) activeRequestsLocked(ip string, now time.Time) []ipRateEntry {
	cutoff := now.Add(-l.window)
	requests := l.requests[ip]
	kept := requests[:0]
	for _, entry := range requests {
		if entry.at.After(cutoff) {
			kept = append(kept, entry)
		}
	}
	if len(kept) == 0 {
		delete(l.requests, ip)
	} else {
		l.requests[ip] = kept
	}
	return kept
}

func (l *ipRateLimiter) rateForLocked(ip string, now time.Time) openRateStatus {
	requests := l.activeRequestsLocked(ip, now)
	resetAt := now.Add(l.window)
	if len(requests) > 0 {
		resetAt = requests[0].at.Add(l.window)
	}
	remaining := l.limit - len(requests)
	if remaining < 0 {
		remaining = 0
	}
	return openRateStatus{Limit: l.limit, Remaining: remaining, ResetAt: resetAt}
}

func (l *ipRateLimiter) allowWithCharge(ip string) (bool, openRateStatus, time.Duration, uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if _, known := l.requests[ip]; !known && len(l.requests) >= maxOpenRateLimiterIPs {
		l.pruneExpiredLocked(now)
	}
	if _, known := l.requests[ip]; !known && len(l.requests) >= maxOpenRateLimiterIPs {
		rate := openRateStatus{Limit: l.limit, Remaining: 0, ResetAt: now.Add(l.window)}
		return false, rate, l.window, 0
	}
	rate := l.rateForLocked(ip, now)
	if len(l.requests[ip]) >= l.limit {
		retryAfter := rate.ResetAt.Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		rate.Remaining = 0
		return false, rate, retryAfter, 0
	}
	l.nextSeq++
	charge := l.nextSeq
	l.requests[ip] = append(l.requests[ip], ipRateEntry{at: now, seq: charge})
	rate = l.rateForLocked(ip, now)
	return true, rate, 0, charge
}

func (l *ipRateLimiter) allow(ip string) (bool, openRateStatus, time.Duration) {
	allowed, rate, retryAfter, _ := l.allowWithCharge(ip)
	return allowed, rate, retryAfter
}

func (l *ipRateLimiter) refund(ip string, charge uint64) {
	if charge == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	requests := l.requests[ip]
	for index := len(requests) - 1; index >= 0; index-- {
		if requests[index].seq == charge {
			copy(requests[index:], requests[index+1:])
			requests = requests[:len(requests)-1]
			break
		}
	}
	if len(requests) == 0 {
		delete(l.requests, ip)
	} else {
		l.requests[ip] = requests
	}
}

func (l *ipRateLimiter) status(ip string) openRateStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rateForLocked(ip, l.now())
}

type ipAllowlist struct {
	addresses map[netip.Addr]bool
	prefixes  []netip.Prefix
}

func addAllowlistEntry(list *ipAllowlist, entry string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return
	}
	if strings.EqualFold(entry, "localhost") {
		for _, localhost := range []string{"127.0.0.1", "::1"} {
			if addr, err := netip.ParseAddr(localhost); err == nil {
				list.addresses[addr] = true
			}
		}
		return
	}
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return
		}
		list.prefixes = append(list.prefixes, normalizeAllowlistPrefix(prefix))
		return
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return
	}
	list.addresses[addr.Unmap()] = true
}

func normalizeAllowlistPrefix(prefix netip.Prefix) netip.Prefix {
	prefix = prefix.Masked()
	addr := prefix.Addr()
	if addr.Is4In6() && prefix.Bits() >= 96 {
		return netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96).Masked()
	}
	return prefix
}

func parseIPAllowlist(raw string) *ipAllowlist {
	list := &ipAllowlist{addresses: make(map[netip.Addr]bool)}
	for _, entry := range strings.Split(raw, ",") {
		addAllowlistEntry(list, entry)
	}
	return list
}

func openRateAllowlistFromEnv() *ipAllowlist {
	raw := strings.TrimSpace(os.Getenv("VERIFORGE_RATE_LIMIT_ALLOWLIST"))
	if raw == "" {
		raw = defaultOpenRateAllowlist
	}
	return parseIPAllowlist(raw)
}

func (l *ipAllowlist) contains(raw string) bool {
	if l == nil {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if l.addresses[addr] {
		return true
	}
	for _, prefix := range l.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (l *ipRateLimiter) unlimitedStatus() openRateStatus {
	now := l.now()
	return openRateStatus{Limit: l.limit, Remaining: l.limit, ResetAt: now.Add(l.window), Unlimited: true}
}

func (s *openReviewService) rateAllowlisted(ip, loopbackProxy string) bool {
	if s.allowlist.contains(ip) {
		return true
	}
	return loopbackProxy != "" && s.allowlist.contains(loopbackProxy)
}

func (s *openReviewService) admissionRate(ip, loopbackProxy string, untrustedProxy bool) (bool, openRateStatus, time.Duration, uint64) {
	if !untrustedProxy && s.rateAllowlisted(ip, loopbackProxy) {
		return true, s.limiter.unlimitedStatus(), 0, 0
	}
	return s.limiter.allowWithCharge(ip)
}

func (s *openReviewService) statusRate(ip, loopbackProxy string, untrustedProxy bool) openRateStatus {
	if !untrustedProxy && s.rateAllowlisted(ip, loopbackProxy) {
		return s.limiter.unlimitedStatus()
	}
	return s.limiter.status(ip)
}

func hasUntrustedForwardedHeaders(r *http.Request, trustForwarded bool) bool {
	return !trustForwarded && strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != ""
}

func parseGitHubPullURL(raw string) (openPullRequest, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || (parsed.Hostname() != "github.com" && parsed.Hostname() != "www.github.com") {
		return openPullRequest{}, errors.New("pull_request_url must be an https github.com pull request URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil || parsed.Port() != "" {
		return openPullRequest{}, errors.New("pull_request_url must not include credentials, a port, a query, or a fragment")
	}
	match := githubPullPathPattern.FindStringSubmatch(parsed.EscapedPath())
	if match == nil {
		return openPullRequest{}, errors.New("pull_request_url must have the form https://github.com/owner/repo/pull/123")
	}
	owner, err := url.PathUnescape(match[1])
	if err != nil || !githubNamePattern.MatchString(owner) {
		return openPullRequest{}, errors.New("pull request owner is invalid")
	}
	repo, err := url.PathUnescape(match[2])
	if err != nil || !githubNamePattern.MatchString(repo) || strings.HasSuffix(repo, ".git") {
		return openPullRequest{}, errors.New("pull request repository is invalid")
	}
	number, err := strconv.Atoi(match[3])
	if err != nil || number < 1 {
		return openPullRequest{}, errors.New("pull request number is invalid")
	}
	canonical := fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, number)
	return openPullRequest{Owner: owner, Repo: repo, Number: number, Full: owner + "/" + repo, URL: canonical}, nil
}

type githubOpenClient struct {
	client *http.Client
}

var allowedGitHubOpenHosts = map[string]bool{
	"github.com":                       true,
	"www.github.com":                   true,
	"patch-diff.githubusercontent.com": true,
	"raw.githubusercontent.com":        true,
	"api.github.com":                   true,
}

func allowedGitHubOpenRedirect(req *http.Request) bool {
	return req.URL.Scheme == "https" && req.URL.User == nil && req.URL.Port() == "" && allowedGitHubOpenHosts[req.URL.Hostname()]
}

func newGitHubOpenClient() *githubOpenClient {
	return &githubOpenClient{client: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("github redirect limit exceeded")
		}
		if !allowedGitHubOpenRedirect(req) {
			return errors.New("github redirect left the allowed hosts")
		}
		return nil
	}}}
}

func (c *githubOpenClient) get(ctx context.Context, requestURL string, maxBytes int64) ([]byte, error) {
	body, _, err := c.getCounted(ctx, requestURL, maxBytes)
	return body, err
}

// getCounted performs an HTTP GET bounded by maxBytes and always reports the
// number of response body bytes read, even when the response is rejected.
func (c *githubOpenClient) getCounted(ctx context.Context, requestURL string, maxBytes int64) ([]byte, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "text/plain, application/octet-stream, */*")
	req.Header.Set("User-Agent", "veriforge-open-review/1")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, n, &openAPIError{status: http.StatusTooManyRequests, code: "github_rate_limited", message: "GitHub public rate limit was reached; retry later"}
	}
	if resp.StatusCode != http.StatusOK {
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, n, fmt.Errorf("github returned status %d", resp.StatusCode)
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	bytesRead := int64(len(body))
	if err != nil {
		return nil, bytesRead, err
	}
	if bytesRead > maxBytes {
		return nil, bytesRead, errors.New("github response exceeds the maximum size")
	}
	return body, bytesRead, nil
}

func parsePullHeadSHA(body []byte, number int) (string, bool) {
	needle := []byte(fmt.Sprintf(" refs/pull/%d/head\n", number))
	index := bytes.Index(body, needle)
	if index < 0 {
		return "", false
	}
	lineStart := bytes.LastIndexByte(body[:index], '\n') + 1
	line := body[lineStart : index+len(needle)]
	if len(line) < 4+40+len(needle) {
		return "", false
	}
	candidate := string(line[len(line)-len(needle)-40 : len(line)-len(needle)])
	if !hexSHAPattern.MatchString(candidate) {
		return "", false
	}
	return candidate, true
}

func (c *githubOpenClient) pullHeadSHA(ctx context.Context, pr openPullRequest) (string, error) {
	requestURL := fmt.Sprintf("https://github.com/%s/%s.git/info/refs?service=git-upload-pack", pr.Owner, pr.Repo)
	body, err := c.get(ctx, requestURL, maxGitHubRefsBytes)
	if err != nil {
		var openErr *openAPIError
		if errors.As(err, &openErr) && openErr.code == "github_rate_limited" {
			return "", err
		}
		return "", upstreamOpenError("pull request head could not be resolved from GitHub")
	}
	candidate, ok := parsePullHeadSHA(body, pr.Number)
	if !ok {
		return "", invalidOpenRequest("pull request was not found or is not public")
	}
	return candidate, nil
}

func (c *githubOpenClient) pullDiff(ctx context.Context, pr openPullRequest) (string, error) {
	requestURL := fmt.Sprintf("https://github.com/%s/%s/pull/%d.diff", pr.Owner, pr.Repo, pr.Number)
	body, err := c.get(ctx, requestURL, maxGitHubDiffBytes)
	if err != nil {
		var openErr *openAPIError
		if errors.As(err, &openErr) && openErr.code == "github_rate_limited" {
			return "", err
		}
		return "", upstreamOpenError("pull request diff could not be fetched from GitHub")
	}
	if !utf8.Valid(body) {
		return "", upstreamOpenError("pull request diff is not valid UTF-8")
	}
	return string(body), nil
}

func escapeRawPath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func validGitHubFilePath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, "\\") || utf8.RuneCountInString(path) > maxReviewContentPathChars {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// rawFile fetches one postimage file. maxChars is the remaining chunked
// content budget in runes for this file: the byte cap derives from the
// worst-case 4-byte UTF-8 expansion under the absolute maxGitHubRawFileBytes
// ceiling. A file larger than the remaining budget errors, and the caller
// falls back to the diff excerpt exactly as for any other fetch failure.
func (c *githubOpenClient) rawFile(ctx context.Context, pr openPullRequest, sha, path string, maxChars int) (string, error) {
	content, _, err := c.rawFileBudgeted(ctx, pr, sha, path, maxChars, maxGitHubRawFileBytes)
	return content, err
}

func (c *githubOpenClient) rawFileBudgeted(ctx context.Context, pr openPullRequest, sha, path string, maxChars int, maxDownloadBytes int64) (string, int64, error) {
	if !validGitHubFilePath(path) {
		return "", 0, errors.New("invalid file path")
	}
	if maxChars > maxChunkedReviewTotalContentChars {
		maxChars = maxChunkedReviewTotalContentChars
	}
	if maxChars < 1 || maxDownloadBytes < 1 {
		return "", 0, errors.New("file exceeds the remaining review content budget")
	}
	requestURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", pr.Owner, pr.Repo, sha, escapeRawPath(path))
	byteCap := min(int64(maxChars)*4+1, maxGitHubRawFileBytes)
	if maxDownloadBytes < byteCap {
		byteCap = maxDownloadBytes
	}
	body, bytesRead, err := c.getCounted(ctx, requestURL, byteCap)
	if err != nil {
		return "", bytesRead, err
	}
	if utf8.RuneCount(body) > maxChars || !utf8.Valid(body) {
		return "", bytesRead, errors.New("file is binary or exceeds the remaining review content budget")
	}
	return string(body), bytesRead, nil
}

type diffFile struct {
	oldPath string
	newPath string
	deleted bool
	binary  bool
	hunks   []openDiffHunk
}

type openDiffHunk struct {
	newStart     int
	remainingOld int
	remainingNew int
	lines        []string
}

func unquoteGitPath(path string) string {
	if len(path) >= 2 && path[0] == '"' {
		if unquoted, err := strconv.Unquote(path); err == nil {
			return unquoted
		}
	}
	return path
}

var diffGitHeaderPattern = regexp.MustCompile(`^diff --git ("a/(?:\\.|[^\\"])*"|a/[^\n]*) ("b/(?:\\.|[^\\"])*"|b/[^\n]*)$`)

func stripDiffGitPrefix(token, prefix string) (string, bool) {
	quotedPrefix := `"` + prefix
	if strings.HasPrefix(token, quotedPrefix) {
		return `"` + strings.TrimPrefix(token, quotedPrefix), true
	}
	if strings.HasPrefix(token, prefix) {
		return strings.TrimPrefix(token, prefix), true
	}
	return "", false
}

func splitDiffGitPaths(line string) (string, string, bool) {
	match := diffGitHeaderPattern.FindStringSubmatch(line)
	if match == nil {
		return "", "", false
	}
	oldToken, ok := stripDiffGitPrefix(match[1], "a/")
	if !ok {
		return "", "", false
	}
	newToken, ok := stripDiffGitPrefix(match[2], "b/")
	if !ok {
		return "", "", false
	}
	return unquoteGitPath(oldToken), unquoteGitPath(newToken), true
}

func plainDiffPath(value string) string {
	value = strings.TrimSuffix(value, "\r")
	if strings.HasPrefix(value, `"`) {
		end := 1
		escaped := false
		for end < len(value) {
			if escaped {
				escaped = false
			} else if value[end] == '\\' {
				escaped = true
			} else if value[end] == '"' {
				break
			}
			end++
		}
		if end < len(value) {
			value = value[:end+1]
		}
	} else if index := strings.IndexByte(value, '\t'); index >= 0 {
		value = value[:index]
	}
	if value == "/dev/null" {
		return value
	}
	value = unquoteGitPath(value)
	return value
}

func clipRunesAtLineBoundary(content string, maxChars int) string {
	if utf8.RuneCountInString(content) <= maxChars {
		return content
	}
	runes := []rune(content)
	clipped := string(runes[:maxChars])
	if strings.HasSuffix(clipped, "\n") {
		return clipped
	}
	if runes[maxChars] == '\n' {
		return strings.TrimSuffix(clipped, "\r")
	}
	if runes[maxChars] == '\r' && maxChars+1 < len(runes) && runes[maxChars+1] == '\n' {
		return clipped
	}
	if index := strings.LastIndexByte(clipped, '\n'); index >= 0 {
		return clipped[:index+1]
	}
	return ""
}

func diffHunkCount(raw string) int {
	if raw == "" {
		return 1
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count < 0 {
		return -1
	}
	return count
}

func consumeDiffHunkLine(hunk *openDiffHunk, line string) {
	hunk.lines = append(hunk.lines, line)
	switch {
	case strings.HasPrefix(line, "\\"):
		// No-newline metadata does not consume either side.
	case strings.HasPrefix(line, "+"):
		hunk.remainingNew--
	case strings.HasPrefix(line, "-"):
		hunk.remainingOld--
	default:
		// Context lines consume both sides. Some producers emit a blank
		// context line without its leading space; treating it as context is
		// conservative because valid hunk counts still terminate the hunk.
		hunk.remainingOld--
		hunk.remainingNew--
	}
}

func diffHunkComplete(hunk *openDiffHunk) bool {
	return hunk.remainingOld <= 0 && hunk.remainingNew <= 0
}

func parseUnifiedDiff(diff string) []diffFile {
	var files []diffFile
	var current *diffFile
	var currentHunk *openDiffHunk
	inGitMetadata := false
	lines := strings.Split(diff, "\n")
	for index := 0; index < len(lines); index++ {
		line := lines[index]
		if strings.HasPrefix(line, "diff --git ") {
			oldPath, newPath, ok := splitDiffGitPaths(line)
			if !ok {
				current = nil
				currentHunk = nil
				continue
			}
			files = append(files, diffFile{oldPath: strings.Clone(oldPath), newPath: strings.Clone(newPath)})
			current = &files[len(files)-1]
			currentHunk = nil
			inGitMetadata = true
			continue
		}
		if currentHunk == nil && strings.HasPrefix(line, "--- ") && index+1 < len(lines) && strings.HasPrefix(lines[index+1], "+++ ") {
			oldPath := plainDiffPath(strings.TrimPrefix(line, "--- "))
			newPath := plainDiffPath(strings.TrimPrefix(lines[index+1], "+++ "))
			if current != nil && inGitMetadata {
				if strings.HasPrefix(oldPath, "a/") {
					oldPath = strings.TrimPrefix(oldPath, "a/")
				}
				if strings.HasPrefix(newPath, "b/") {
					newPath = strings.TrimPrefix(newPath, "b/")
				}
				current.oldPath = strings.Clone(oldPath)
				current.newPath = strings.Clone(newPath)
				current.deleted = newPath == "/dev/null"
				inGitMetadata = false
				index++
				continue
			}
			if inGitMetadata {
				continue
			}
			oldUsesGitPrefix := strings.HasPrefix(oldPath, "a/")
			newUsesGitPrefix := strings.HasPrefix(newPath, "b/")
			if (oldUsesGitPrefix || oldPath == "/dev/null") && newUsesGitPrefix {
				newPath = strings.TrimPrefix(newPath, "b/")
			}
			if (newUsesGitPrefix || newPath == "/dev/null") && oldUsesGitPrefix {
				oldPath = strings.TrimPrefix(oldPath, "a/")
			}
			if oldPath == "" || newPath == "" {
				current = nil
				continue
			}
			files = append(files, diffFile{oldPath: strings.Clone(oldPath), newPath: strings.Clone(newPath), deleted: newPath == "/dev/null"})
			current = &files[len(files)-1]
			currentHunk = nil
			inGitMetadata = false
			index++
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "deleted file mode"):
			current.deleted = true
		case strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch":
			current.binary = true
		case strings.HasPrefix(line, "rename from "):
			current.oldPath = strings.Clone(unquoteGitPath(strings.TrimPrefix(line, "rename from ")))
		case strings.HasPrefix(line, "rename to "):
			current.newPath = strings.Clone(unquoteGitPath(strings.TrimPrefix(line, "rename to ")))
		case strings.HasPrefix(line, "@@ "):
			match := diffHeaderPattern.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			start, err := strconv.Atoi(match[3])
			oldCount := diffHunkCount(match[2])
			newCount := diffHunkCount(match[4])
			if err != nil || start < 0 || oldCount < 0 || newCount < 0 {
				continue
			}
			current.hunks = append(current.hunks, openDiffHunk{newStart: start, remainingOld: oldCount, remainingNew: newCount})
			currentHunk = &current.hunks[len(current.hunks)-1]
			if diffHunkComplete(currentHunk) {
				currentHunk = nil
			}
			inGitMetadata = false
		default:
			if currentHunk != nil {
				consumeDiffHunkLine(currentHunk, line)
				if diffHunkComplete(currentHunk) {
					currentHunk = nil
				}
			}
		}
	}
	return files
}

func postimageContent(file diffFile) string {
	content, _, _ := postimageContentWithinLineBudget(file, maxReviewContentChars)
	return content
}

func hunkWithinReconstructionWindow(hunk openDiffHunk) bool {
	// The window moves to the chunked scale so a 2,000,000-character file
	// reconstructs fully. A hunk starting near line 2,000,000 or later is
	// still omitted, truncated, and warned about, which bounds sparse-hunk
	// padding abuse: the padding of such a hunk would consume the whole
	// reconstruction budget for one useless blank excerpt.
	return hunk.newStart <= maxChunkedReviewReconstructionWindow
}

func postimageContentWithinLineBudget(file diffFile, maxLines int) (string, int, bool) {
	if file.deleted || file.binary || maxLines <= 0 {
		return "", 0, false
	}
	lines := make(map[int]string)
	maxLine := 0
	skippedOutOfWindow := false
	for _, hunk := range file.hunks {
		if !hunkWithinReconstructionWindow(hunk) {
			skippedOutOfWindow = true
			continue
		}
		lineNumber := hunk.newStart
		for _, line := range hunk.lines {
			switch {
			case strings.HasPrefix(line, "+"):
				lines[lineNumber] = strings.TrimPrefix(line, "+")
				lineNumber++
			case strings.HasPrefix(line, "-"), strings.HasPrefix(line, "\\"):
				// Removed lines and no-newline markers do not exist in the postimage.
			case strings.HasPrefix(line, " "):
				lines[lineNumber] = strings.TrimPrefix(line, " ")
				lineNumber++
			case line == "":
				lines[lineNumber] = ""
				lineNumber++
			}
			if lineNumber > maxLine {
				maxLine = lineNumber
			}
		}
	}
	if maxLine == 0 {
		return "", 0, false
	}
	availableLines := maxLine - 1
	// The line cap is the caller's budget: the chunked path passes a
	// chunked-scale budget, and the single-pass postimageContent helper
	// still passes the old per-item cap. No additional per-file cap is
	// applied here, so a 2,000,000-character file reconstructs fully.
	limit := min(availableLines, maxLines)
	var builder strings.Builder
	for lineNumber := 1; lineNumber <= limit; lineNumber++ {
		builder.WriteString(lines[lineNumber])
		builder.WriteByte('\n')
	}
	return builder.String(), limit, skippedOutOfWindow || availableLines > limit
}

type reconstructedDiffContents struct {
	contents       []ReviewContentItem
	warnings       []string
	truncated      bool
	truncatedPaths map[string]bool
	tracker        *truncationTracker
}

func diffContentsDetailed(files []diffFile) reconstructedDiffContents {
	contents := make([]ReviewContentItem, 0, len(files))
	warnings := []string{}
	truncated := false
	truncatedPaths := make(map[string]bool)
	tracker := newTruncationTracker()
	total := 0
	reconstructionLinesRemaining := maxOpenDiffReconstructionLines
	reconstructionBudgetWarned := false
	// Once a limit closes admission, remaining reviewable files are still
	// counted as received and dropped (without reconstructing them, so
	// received character/chunk counts become lower bounds) instead of
	// vanishing silently past a break.
	admissionClosed := false
	closeReason := ""
	for _, file := range files {
		path := file.newPath
		if file.deleted || file.binary || !validGitHubFilePath(path) {
			continue
		}
		if admissionClosed {
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
				truncatedPaths[path] = true
			}
			continue
		}
		if len(contents) >= maxReviewContents {
			truncated = true
			admissionClosed = true
			closeReason = truncationReasonFileLimit
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
				truncatedPaths[path] = true
			}
			continue
		}
		if reconstructionLinesRemaining <= 0 {
			truncated = true
			if !reconstructionBudgetWarned {
				warnings = append(warnings, "omitted remaining diff excerpts because reconstruction work exceeded the review limits")
				reconstructionBudgetWarned = true
			}
			admissionClosed = true
			closeReason = truncationReasonReconstructionLimit
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
				truncatedPaths[path] = true
			}
			continue
		}
		if len(file.hunks) > 0 {
			withinWindow := false
			for _, hunk := range file.hunks {
				if hunkWithinReconstructionWindow(hunk) {
					withinWindow = true
					break
				}
			}
			if !withinWindow {
				truncated = true
				warnings = append(warnings, "omitted diff excerpt for "+path+" because truncation removed every source line")
				tracker.receivedFile(-1)
				tracker.dropFile(path, truncationReasonReconstructionLimit)
				truncatedPaths[path] = true
				continue
			}
		}
		content, reconstructionLines, lineTruncated := postimageContentWithinLineBudget(file, reconstructionLinesRemaining)
		reconstructionLinesRemaining -= reconstructionLines
		if content == "" {
			continue
		}
		tracker.receivedFile(utf8.RuneCountInString(content))
		fileTruncated := lineTruncated
		clipReason := ""
		if lineTruncated {
			clipReason = truncationReasonReconstructionLimit
			tracker.partialFile(path, clipReason)
		}
		contentChars := utf8.RuneCountInString(content)
		// Per file, content is clipped only to the remaining chunked
		// total: the chunked path admits one file of up to
		// maxChunkedReviewTotalContentChars characters in full and the
		// worker splits it. The trim helper below enforces the plan cap.
		if total+contentChars > maxChunkedReviewTotalContentChars {
			remaining := maxChunkedReviewTotalContentChars - total
			if remaining <= 0 {
				truncated = true
				tracker.dropFile(path, truncationReasonCharacterLimit)
				truncatedPaths[path] = true
				admissionClosed = true
				closeReason = truncationReasonCharacterLimit
				continue
			}
			content = clipRunesAtLineBoundary(content, remaining)
			contentChars = utf8.RuneCountInString(content)
			fileTruncated = true
			clipReason = truncationReasonCharacterLimit
			tracker.partialFile(path, clipReason)
		}
		if fileTruncated {
			truncated = true
			truncatedPaths[path] = true
		}
		hasSourceLine := false
		for _, line := range strings.Split(content, "\n") {
			if strings.TrimSpace(line) != "" {
				hasSourceLine = true
				break
			}
		}
		if !hasSourceLine {
			truncated = true
			warnings = append(warnings, "omitted diff excerpt for "+path+" because truncation removed every source line")
			reason := clipReason
			if reason == "" {
				reason = truncationReasonReconstructionLimit
			}
			tracker.dropFile(path, reason)
			truncatedPaths[path] = true
			continue
		}
		contents = append(contents, ReviewContentItem{Path: path, Content: content})
		total += contentChars
	}
	// Both chunked bounds (total characters and chunk plan length) must
	// hold on the masked contents the worker dispatches: the [REDACTED]
	// markers can be longer than the secrets they replace, so bounds that
	// hold on the raw input can fail on the masked copies, and the trim
	// below clips the raw contents until the masked bounds hold. Trimming
	// from the tail is honest truncation: it marks the input truncated and
	// warns with the chunked limits. The raw contents are returned
	// unchanged in kind, so secrets are never stored; masking is
	// idempotent, so the worker masking of the trimmed contents changes
	// nothing.
	preTrim := contents
	tracker.notePreTrimContents(preTrim)
	var trimmedPaths map[string]bool
	var planTrimmed bool
	contents, trimmedPaths, planTrimmed = trimContentsToChunkedCaps(contents)
	if planTrimmed {
		truncated = true
		for path := range trimmedPaths {
			truncatedPaths[path] = true
		}
		trimReason := tracker.applyTrim(preTrim, contents, trimmedPaths)
		warnings = append(warnings, trimWarningMessage("diff input"))
		// Trimming can leave an excerpt with only blank lines; such an
		// excerpt has no reviewable code and must not be planned or sent.
		// Excerpts the trim never touched are kept as assembled.
		var dropped []string
		contents, dropped = dropBlankTrimmedExcerpts(contents, trimmedPaths)
		for _, path := range dropped {
			truncatedPaths[path] = true
			tracker.dropFile(path, trimReason)
			warnings = append(warnings, "omitted diff excerpt for "+path+" because truncation removed every source line")
		}
	}
	if truncated {
		warnings = append(warnings, "diff input was truncated to the review content limits")
	}
	return reconstructedDiffContents{contents: contents, warnings: warnings, truncated: truncated, truncatedPaths: truncatedPaths, tracker: tracker}
}

func diffContents(files []diffFile) ([]ReviewContentItem, []string, bool) {
	reconstructed := diffContentsDetailed(files)
	return reconstructed.contents, reconstructed.warnings, reconstructed.truncated
}

func diffHash(diff string) string {
	sum := sha256.Sum256([]byte(diff))
	return hex.EncodeToString(sum[:])
}

func isLockfilePath(p string) bool {
	base := strings.ToLower(path.Base(strings.TrimSpace(p)))
	switch base {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "cargo.lock", "go.sum", "poetry.lock", "pipfile.lock", "composer.lock", "gemfile.lock":
		return true
	}
	return false
}

// buildDiffContext extracts a compact summary of hunk headers and removed ("-")
// lines from parsed unified diff files so the reviewer can detect regressions
// like dark/light token polarity flips or deleted guards even though postimage
// contents only contain post-change lines.
func buildDiffContext(files []diffFile) string {
	var b strings.Builder
	runes := 0
	appendLine := func(line string) bool {
		lineRunes := utf8.RuneCountInString(line) + 1
		if runes+lineRunes > maxReviewDiffContextChars {
			return false
		}
		b.WriteString(line)
		b.WriteByte('\n')
		runes += lineRunes
		return true
	}
	for _, f := range files {
		if f.binary {
			continue
		}
		p := f.newPath
		if f.deleted || p == "" {
			p = f.oldPath
		}
		if !validGitHubFilePath(p) || isLockfilePath(p) {
			continue
		}
		hasRemovals := false
		for _, h := range f.hunks {
			for _, line := range h.lines {
				if strings.HasPrefix(line, "-") {
					hasRemovals = true
					break
				}
			}
			if hasRemovals {
				break
			}
		}
		if !hasRemovals && !f.deleted {
			continue
		}
		header := "=== " + p + " ==="
		if f.deleted {
			header = "=== " + p + " (deleted) ==="
		}
		if !appendLine(header) {
			break
		}
		for _, h := range f.hunks {
			hunkRemovals := make([]string, 0)
			for _, line := range h.lines {
				if strings.HasPrefix(line, "-") {
					hunkRemovals = append(hunkRemovals, line)
				}
			}
			if len(hunkRemovals) == 0 {
				continue
			}
			if !appendLine(fmt.Sprintf("@@ +%d @@", h.newStart)) {
				return b.String()
			}
			for _, rem := range hunkRemovals {
				if !appendLine(rem) {
					return b.String()
				}
			}
		}
	}
	return b.String()
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 32 || (r >= 0x7f && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

func validateReviewContextFiles(items []ReviewContentItem) error {
	if len(items) > maxReviewContextFiles {
		return fmt.Errorf("context_files must contain at most %d items", maxReviewContextFiles)
	}
	total := 0
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		pathLen := utf8.RuneCountInString(item.Path)
		if pathLen < 1 || pathLen > maxReviewContentPathChars || hasControlRune(item.Path) || !validGitHubFilePath(item.Path) {
			return errors.New("context_files path is invalid")
		}
		if seen[item.Path] {
			return errors.New("duplicate context_files path")
		}
		seen[item.Path] = true
		n := utf8.RuneCountInString(item.Content)
		if n > maxReviewContextFileChars {
			return fmt.Errorf("context_files content must be at most %d characters", maxReviewContextFileChars)
		}
		total += n
		if total > maxReviewContextTotalChars {
			return fmt.Errorf("context_files total must be at most %d characters", maxReviewContextTotalChars)
		}
	}
	return nil
}

func validateOpenFullFiles(items []ReviewContentItem) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) > maxReviewContents {
		return nil, fmt.Errorf("full_files must contain at most %d items", maxReviewContents)
	}
	total := 0
	byPath := make(map[string]string, len(items))
	for _, item := range items {
		pathLen := utf8.RuneCountInString(item.Path)
		if pathLen < 1 || pathLen > maxReviewContentPathChars || hasControlRune(item.Path) || !validGitHubFilePath(item.Path) {
			return nil, errors.New("full_files path is invalid")
		}
		if _, dup := byPath[item.Path]; dup {
			return nil, errors.New("duplicate full_files path")
		}
		n := utf8.RuneCountInString(item.Content)
		if n > maxReviewContentChars {
			return nil, fmt.Errorf("full_files content must be at most %d characters", maxReviewContentChars)
		}
		total += n
		if total > maxChunkedReviewTotalContentChars {
			return nil, fmt.Errorf("full_files total must be at most %d characters", maxChunkedReviewTotalContentChars)
		}
		byPath[item.Path] = item.Content
	}
	return byPath, nil
}

func hashReviewItems(items []ReviewContentItem) string {
	if len(items) == 0 {
		return ""
	}
	h := sha256.New()
	for _, item := range items {
		fmt.Fprintf(h, "%d:%s|%d:%s|", len(item.Path), item.Path, len(item.Content), item.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func inputFromDiff(diff, mode string) (openReviewInput, error) {
	return inputFromDiffWithContext(diff, mode, nil, nil)
}

func inputFromDiffWithContext(diff, mode string, fullFiles, contextFiles []ReviewContentItem) (openReviewInput, error) {
	if strings.TrimSpace(diff) == "" {
		return openReviewInput{}, invalidOpenRequest("diff must not be empty")
	}
	if !utf8.ValidString(diff) {
		return openReviewInput{}, invalidOpenRequest("diff must be valid UTF-8")
	}
	if err := validateReviewContextFiles(contextFiles); err != nil {
		return openReviewInput{}, invalidOpenRequest(err.Error())
	}
	fullByPath, err := validateOpenFullFiles(fullFiles)
	if err != nil {
		return openReviewInput{}, invalidOpenRequest(err.Error())
	}
	files := parseUnifiedDiff(diff)
	if len(files) == 0 {
		return openReviewInput{}, invalidOpenRequest("diff must contain at least one unified diff file header")
	}
	reconstructed := diffContentsDetailed(files)
	contents, warnings, truncated := reconstructed.contents, reconstructed.warnings, reconstructed.truncated
	tracker := reconstructed.tracker
	if len(fullByPath) > 0 {
		// Upgrade modified diff files to their full postimage when supplied
		// by the caller so unchanged functions in modified files remain visible
		// while staying strictly bounded by the chunked review caps.
		upgraded := make([]ReviewContentItem, len(contents))
		totalRunes := 0
		for i, item := range contents {
			candidate := item.Content
			if full, ok := fullByPath[item.Path]; ok && strings.TrimSpace(full) != "" {
				candidate = full
			}
			n := utf8.RuneCountInString(candidate)
			if totalRunes+n > maxChunkedReviewTotalContentChars {
				candidate = item.Content
				n = utf8.RuneCountInString(candidate)
			}
			upgraded[i] = ReviewContentItem{Path: item.Path, Content: candidate}
			totalRunes += n
		}
		if contentsWithinChunkedCaps(maskedReviewContents(upgraded)) {
			contents = upgraded
			// Full-file upgrades review more than the diff excerpts the
			// received counts were measured on.
			tracker.lowerBounds = true
		}
	}
	truncation := tracker.finalize(contents, truncated)
	truncated = truncation.Truncated
	if truncated {
		// The hard partial-review warning leads the warning list so no
		// surface can present the findings as a full review.
		warnings = append([]string{truncation.Summary}, warnings...)
	}
	paths := make([]string, 0, len(contents))
	reviewedPathSet := make(map[string]bool, len(contents))
	for _, item := range contents {
		paths = append(paths, item.Path)
		reviewedPathSet[item.Path] = true
	}
	// Filter out any context_files that duplicate already-reviewed contents paths.
	filteredContext := make([]ReviewContentItem, 0, len(contextFiles))
	for _, item := range contextFiles {
		if !validGitHubFilePath(item.Path) || reviewedPathSet[item.Path] {
			continue
		}
		filteredContext = append(filteredContext, item)
	}
	diffCtx := buildDiffContext(files)
	sum := sha256.Sum256([]byte(diff))
	commit := "diff-" + hex.EncodeToString(sum[:8])
	identity := "diff\x00" + hex.EncodeToString(sum[:])
	if len(fullFiles) > 0 || len(filteredContext) > 0 {
		identity += "\x00" + hashReviewItems(contents) + "\x00" + hashReviewItems(filteredContext)
	}
	return openReviewInput{
		repository:   "external/diff",
		commitSHA:    commit,
		mode:         mode,
		contents:     contents,
		contextFiles: filteredContext,
		diffContext:  diffCtx,
		files:        paths,
		truncated:    truncated,
		truncation:   truncation,
		warnings:     warnings,
		identity:     identity,
	}, nil
}

func (c *githubOpenClient) inputFromPullRequest(ctx context.Context, pr openPullRequest, mode string) (openReviewInput, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		input, consistent, err := c.inputFromPullRequestAtStableHead(ctx, pr, mode)
		if err != nil {
			return openReviewInput{}, err
		}
		if consistent {
			return input, nil
		}
		lastErr = upstreamOpenError("pull request changed while review input was being prepared; retry the request")
	}
	return openReviewInput{}, lastErr
}

func (c *githubOpenClient) inputFromPullRequestAtStableHead(ctx context.Context, pr openPullRequest, mode string) (openReviewInput, bool, error) {
	headSHA, err := c.pullHeadSHA(ctx, pr)
	if err != nil {
		return openReviewInput{}, false, err
	}
	diff, err := c.pullDiff(ctx, pr)
	if err != nil {
		return openReviewInput{}, false, err
	}
	confirmedSHA, err := c.pullHeadSHA(ctx, pr)
	if err != nil {
		return openReviewInput{}, false, err
	}
	if confirmedSHA != headSHA {
		return openReviewInput{}, false, nil
	}
	diffFiles := parseUnifiedDiff(diff)
	fallback := diffContentsDetailed(diffFiles)
	fallbackContents := fallback.contents
	contents := make([]ReviewContentItem, 0, len(diffFiles))
	paths := make([]string, 0, len(diffFiles))
	warnings := []string{}
	truncated := false
	tracker := newTruncationTracker()
	total := 0
	attemptedFetches := 0
	// Share one cumulative download-byte budget across all raw responses
	// (including oversized or rejected downloads) and cap attempted fetches
	// independently of accepted files so rename-only or oversized files cannot
	// amplify bandwidth or stall PR preparation.
	remainingDownloadBytes := int64(maxGitHubRawFileBytes)
	type diffFallback struct {
		content   string
		truncated bool
	}
	fallbackByPath := make(map[string]diffFallback, len(fallbackContents))
	for _, item := range fallbackContents {
		fallbackByPath[item.Path] = diffFallback{content: item.Content, truncated: fallback.truncatedPaths[item.Path]}
	}
	// Once a limit closes admission, remaining reviewable files are still
	// counted as received and dropped (without fetching them, so received
	// character/chunk counts become lower bounds) instead of vanishing
	// silently past a break.
	admissionClosed := false
	closeReason := ""
	for _, file := range diffFiles {
		path := file.newPath
		if file.deleted || file.binary || !validGitHubFilePath(path) {
			continue
		}
		if admissionClosed {
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
			}
			continue
		}
		if len(contents) >= maxReviewContents || total >= maxChunkedReviewTotalContentChars {
			truncated = true
			admissionClosed = true
			closeReason = truncationReasonCharacterLimit
			if len(contents) >= maxReviewContents {
				closeReason = truncationReasonFileLimit
			}
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
			}
			continue
		}
		if attemptedFetches >= maxReviewContents || remainingDownloadBytes <= 0 {
			truncated = true
			admissionClosed = true
			closeReason = truncationReasonFileLimit
			if remainingDownloadBytes <= 0 {
				closeReason = truncationReasonCharacterLimit
			}
			if len(file.hunks) > 0 {
				tracker.receivedFile(-1)
				tracker.dropFile(path, closeReason)
			}
			continue
		}
		if ctx.Err() != nil {
			return openReviewInput{}, false, &openAPIError{status: http.StatusRequestTimeout, code: "preparation_timeout", message: "pull request preparation exceeded its deadline"}
		}
		attemptedFetches++
		// The raw fetch is bounded by both the remaining chunked content
		// budget and the shared cumulative download-byte budget across all
		// responses (including rejected ones).
		content, downloadedBytes, rawErr := c.rawFileBudgeted(ctx, pr, headSHA, path, maxChunkedReviewTotalContentChars-total, remainingDownloadBytes)
		remainingDownloadBytes -= downloadedBytes
		if remainingDownloadBytes < 0 {
			remainingDownloadBytes = 0
		}
		if rawErr != nil && (ctx.Err() != nil || errors.Is(rawErr, context.Canceled) || errors.Is(rawErr, context.DeadlineExceeded)) {
			return openReviewInput{}, false, &openAPIError{status: http.StatusRequestTimeout, code: "preparation_timeout", message: "pull request preparation exceeded its deadline"}
		}
		usedFallback := false
		if rawErr != nil || content == "" {
			if fallback, ok := fallbackByPath[path]; ok {
				content = fallback.content
				usedFallback = true
				truncated = truncated || fallback.truncated
				warnings = append(warnings, "used diff excerpts for "+path)
			} else {
				warnings = append(warnings, "omitted "+path+" because its content could not be retrieved")
				truncated = true
				tracker.receivedFile(-1)
				tracker.dropFile(path, truncationReasonContentUnavailable)
				continue
			}
		}
		contentChars := utf8.RuneCountInString(content)
		tracker.receivedFile(contentChars)
		if usedFallback && fallbackByPath[path].truncated {
			tracker.partialFile(path, truncationReasonCharacterLimit)
		}
		contentTruncated := false
		// Per file, content is clipped only to the remaining chunked
		// total; the chunked path keeps one giant file in full and the
		// worker splits it.
		if total+contentChars > maxChunkedReviewTotalContentChars {
			remaining := maxChunkedReviewTotalContentChars - total
			if remaining <= 0 {
				truncated = true
				tracker.dropFile(path, truncationReasonCharacterLimit)
				admissionClosed = true
				closeReason = truncationReasonCharacterLimit
				continue
			}
			content = clipRunesAtLineBoundary(content, remaining)
			contentChars = utf8.RuneCountInString(content)
			truncated = true
			contentTruncated = true
			tracker.partialFile(path, truncationReasonCharacterLimit)
		}
		hasSourceLine := false
		for _, line := range strings.Split(content, "\n") {
			if strings.TrimSpace(line) != "" {
				hasSourceLine = true
				break
			}
		}
		if contentTruncated && !hasSourceLine {
			warnings = append(warnings, "omitted "+path+" because truncation removed every source line")
			truncated = true
			tracker.dropFile(path, truncationReasonCharacterLimit)
			continue
		}
		contents = append(contents, ReviewContentItem{Path: path, Content: content})
		paths = append(paths, path)
		total += contentChars
	}
	if truncated {
		warnings = append(warnings, "pull request contents were truncated to the review content limits")
	}
	if len(contents) == 0 && len(fallbackContents) > 0 {
		contents = fallbackContents
		warnings = append(warnings, fallback.warnings...)
		truncated = truncated || fallback.truncated
		// The admitted input is the diff-excerpt fallback, so its
		// accounting is the fallback accounting.
		tracker = fallback.tracker
	}
	// Both chunked bounds must hold on the masked contents the worker
	// dispatches; trim from the tail when overlap pushed the masked plan
	// past the chunk count or the masked total over the chunked cap, and
	// rebuild the path list to stay parallel. The raw contents are
	// returned unchanged in kind, so secrets are never stored; masking is
	// idempotent, so the worker's own masking of the trimmed contents
	// changes nothing.
	preTrim := contents
	tracker.notePreTrimContents(preTrim)
	var planTrimmed bool
	var prTrimmedPaths map[string]bool
	contents, prTrimmedPaths, planTrimmed = trimContentsToChunkedCaps(contents)
	if planTrimmed {
		truncated = true
		trimReason := tracker.applyTrim(preTrim, contents, prTrimmedPaths)
		warnings = append(warnings, trimWarningMessage("pull request contents"))
		// Trimming can leave an excerpt with only blank lines; drop the
		// trimmed ones and keep the truncation mark and warning honest,
		// keeping excerpts the trim never touched as assembled.
		var dropped []string
		contents, dropped = dropBlankTrimmedExcerpts(contents, prTrimmedPaths)
		for _, path := range dropped {
			tracker.dropFile(path, trimReason)
			warnings = append(warnings, "omitted "+path+" because truncation removed every source line")
		}
	}
	truncation := tracker.finalize(contents, truncated)
	truncated = truncation.Truncated
	if truncated {
		warnings = append([]string{truncation.Summary}, warnings...)
	}
	paths = paths[:0]
	for _, item := range contents {
		paths = append(paths, item.Path)
	}
	identity := fmt.Sprintf("pull\x00%s\x00%d\x00%s\x00%s", pr.Full, pr.Number, headSHA, diffHash(diff))
	return openReviewInput{
		repository:     pr.Full,
		pullRequest:    &pr.Number,
		pullRequestURL: pr.URL,
		commitSHA:      headSHA,
		mode:           mode,
		contents:       contents,
		diffContext:    buildDiffContext(diffFiles),
		files:          paths,
		truncated:      truncated,
		truncation:     truncation,
		warnings:       warnings,
		identity:       identity,
	}, true, nil
}

const publicIngressHeader = "X-Veriforge-Public-Ingress"

type openReviewService struct {
	orchestrator     *Orchestrator
	github           *githubOpenClient
	limiter          *ipRateLimiter
	budget           *openBudget
	allowlist        *ipAllowlist
	waitTimeout      time.Duration
	recorder         *openReviewRecorder
	preparationSlots chan struct{}
	userAccountsMu   sync.RWMutex
	userAccounts     *userAccountService
	ownersMu         sync.Mutex
	jobOwners        map[string]jobOwnerEntry
	quotaMu          sync.Mutex
	quotaReserved    map[string]int
	nextOwnerSeq     uint64
}

type jobOwnerEntry struct {
	owners []string
	seq    uint64
}

var openReviewJobIDPattern = regexp.MustCompile(`^open-[0-9a-f]{24}$`)

func openRateConfigFromEnv() (int, time.Duration) {
	limit := defaultOpenRateLimit
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	window := defaultOpenRateWindow
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_RATE_WINDOW")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			window = parsed
		}
	}
	return limit, window
}

func openPreparationConcurrencyFromEnv() int {
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_PREPARATION_CONCURRENCY")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= maxPreparationSlots {
			return parsed
		}
	}
	return defaultPreparationSlots
}

func openWaitTimeoutFromEnv() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_REVIEW_WAIT_TIMEOUT")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 && parsed <= maxOpenReviewWait {
			return parsed
		}
	}
	return defaultOpenReviewWait
}

func newOpenReviewService(o *Orchestrator) *openReviewService {
	limit, window := openRateConfigFromEnv()
	github := newGitHubOpenClient()
	service := &openReviewService{orchestrator: o, github: github, limiter: newIPRateLimiter(limit, window), budget: newOpenBudgetFromEnv(), allowlist: openRateAllowlistFromEnv(), waitTimeout: openWaitTimeoutFromEnv(), recorder: newOpenReviewRecorderFromEnv(github), preparationSlots: make(chan struct{}, openPreparationConcurrencyFromEnv()), jobOwners: make(map[string]jobOwnerEntry)}
	if service.recorder != nil {
		service.recorder.orchestrator = o
		o.openArchiveAcked = service.recorder.archiveAckedFor
	}
	if service.recorder != nil {
		recorder := service.recorder
		recorder.reserveRecordedAdmissions(o)
		o.addFinishListener(func(job ReviewJob, result ReviewResult, createdAt, finishedAt time.Time) {
			recorder.recordTerminalAttemptWithCreateAndTiming(job, result, 0, true, &openRecordingTiming{submittedAt: createdAt, completedAt: finishedAt})
		})
		recorder.goWork(func() { recorder.recoverTerminalRecordings(o) })
		recorder.goWork(func() { recorder.recoverComparatorRetries(o) })
	}
	o.addFinishListener(func(job ReviewJob, result ReviewResult, createdAt, finishedAt time.Time) {
		service.handleOpenReviewFinished(job, result, finishedAt)
	})
	return service
}

func (s *openReviewService) setUserAccounts(svc *userAccountService) {
	s.userAccountsMu.Lock()
	s.userAccounts = svc
	s.userAccountsMu.Unlock()
}

func (s *openReviewService) getUserAccounts() *userAccountService {
	s.userAccountsMu.RLock()
	svc := s.userAccounts
	s.userAccountsMu.RUnlock()
	return svc
}

func parsePersonalAPIKeyHeader(r *http.Request) (string, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		return "", false
	}
	const bearerPrefix = "bearer "
	if len(auth) <= len(bearerPrefix) || !strings.EqualFold(auth[:len(bearerPrefix)], bearerPrefix) {
		return "", false
	}
	token := strings.TrimSpace(auth[len(bearerPrefix):])
	if !strings.HasPrefix(token, "vf_live_") {
		return "", false
	}
	return token, true
}

// authenticatePersonalAPIKey validates an optional Authorization: Bearer vf_live_...
// header on open review endpoints. When no vf_live_ header is present it returns
// (nil, true) so anonymous behavior remains 100% unchanged.
func (s *openReviewService) authenticatePersonalAPIKey(w http.ResponseWriter, r *http.Request, requiredScopes ...string) (*UserAccount, bool) {
	rawKey, present := parsePersonalAPIKeyHeader(r)
	if !present {
		return nil, true
	}
	w.Header().Set("Cache-Control", "no-store")
	userSvc := s.getUserAccounts()
	if userSvc == nil || userSvc.initErr != nil || userSvc.store == nil {
		writeUserError(w, http.StatusUnauthorized, errInvalidAPIKey.Error())
		return nil, false
	}
	user, keyRec, err := userSvc.store.AuthenticateAPIKey(rawKey)
	if err != nil || user == nil || keyRec == nil {
		writeUserError(w, http.StatusUnauthorized, errInvalidAPIKey.Error())
		return nil, false
	}
	if !apiKeyHasScope(keyRec.Scopes, requiredScopes...) {
		writeUserError(w, http.StatusForbidden, errAPIKeyMissingScope.Error())
		return nil, false
	}
	return user, true
}

func (s *openReviewService) addJobOwner(jobID, userID string) {
	if jobID == "" || userID == "" {
		return
	}
	s.ownersMu.Lock()
	defer s.ownersMu.Unlock()
	if s.jobOwners == nil {
		s.jobOwners = make(map[string]jobOwnerEntry)
	}
	entry, exists := s.jobOwners[jobID]
	if !exists {
		if len(s.jobOwners) >= 10000 {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for k, v := range s.jobOwners {
				if first || v.seq < oldestSeq {
					oldestKey = k
					oldestSeq = v.seq
					first = false
				}
			}
			if oldestKey != "" {
				delete(s.jobOwners, oldestKey)
			}
		}
		s.nextOwnerSeq++
		entry.seq = s.nextOwnerSeq
	}
	for _, id := range entry.owners {
		if id == userID {
			return
		}
	}
	entry.owners = append(entry.owners, userID)
	s.jobOwners[jobID] = entry
}

func (s *openReviewService) removeJobOwner(jobID, userID string) {
	if jobID == "" || userID == "" {
		return
	}
	s.ownersMu.Lock()
	defer s.ownersMu.Unlock()
	entry, exists := s.jobOwners[jobID]
	if !exists || len(entry.owners) == 0 {
		return
	}
	kept := entry.owners[:0]
	for _, id := range entry.owners {
		if id != userID {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		delete(s.jobOwners, jobID)
	} else {
		entry.owners = kept
		s.jobOwners[jobID] = entry
	}
}

func (s *openReviewService) takeJobOwners(jobID string) []string {
	s.ownersMu.Lock()
	defer s.ownersMu.Unlock()
	entry := s.jobOwners[jobID]
	delete(s.jobOwners, jobID)
	return entry.owners
}

func buildUserReviewRecordFromOpenResult(job ReviewJob, result ReviewResult, finishedAt time.Time) UserReviewRecord {
	repo := strings.TrimSpace(job.Repository)
	if repo == "" {
		repo = "diff-review"
	}
	input := openInputFromStoredJob(job)
	kind := "diff"
	var prPtr *int
	if job.PullRequest != nil && *job.PullRequest > 0 {
		kind = "pr"
		v := *job.PullRequest
		prPtr = &v
	} else if strings.TrimSpace(input.pullRequestURL) != "" {
		kind = "pr"
	}
	mode := strings.TrimSpace(job.Mode)
	if mode == "" {
		mode = "review"
	}
	status := strings.TrimSpace(string(result.Status))
	if status == "" {
		status = "completed"
	}
	highCritical := 0
	for _, f := range result.Findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "high" || sev == "critical" {
			highCritical++
		}
	}
	var citationsPtr *int
	if job.openInput != nil && job.openInput.CitationsRun {
		v := job.openInput.CitationsVerified
		citationsPtr = &v
	}
	ts := finishedAt.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return UserReviewRecord{
		JobID:             job.JobID,
		Kind:              kind,
		Repository:        repo,
		PullRequest:       prPtr,
		PullRequestURL:    strings.TrimSpace(input.pullRequestURL),
		Mode:              mode,
		Status:            status,
		FindingsCount:     len(result.Findings),
		HighCriticalCount: highCritical,
		CitationsVerified: citationsPtr,
		ModelStatus:       strings.TrimSpace(result.ModelStatus),
		RecordedAt:        ts,
	}
}

func (s *openReviewService) recordCompletedReviewForUser(userID string, job ReviewJob, result ReviewResult, finishedAt time.Time) {
	if userID == "" || !terminalOpenState(result.Status) {
		return
	}
	userSvc := s.getUserAccounts()
	if userSvc == nil || userSvc.initErr != nil || userSvc.store == nil {
		return
	}
	rev := buildUserReviewRecordFromOpenResult(job, result, finishedAt)
	if _, err := userSvc.store.upsertReview(userID, rev); err != nil {
		log.Printf("veriforge platform: failed to record open review %s for user %s: %v", sanitizeForLog(job.JobID), sanitizeForLog(userID), err)
		return
	}
	if rev.HighCriticalCount > 0 {
		if _, err := userSvc.store.syncHighCriticalFindingsToTriage(userID, rev, result.Findings); err != nil {
			log.Printf("veriforge platform: failed to sync triage findings for review %s user %s: %v", sanitizeForLog(job.JobID), sanitizeForLog(userID), err)
		}
	}
	userSvc.maybeNotifySpendAlert(userID)
}

func (s *openReviewService) handleOpenReviewFinished(job ReviewJob, result ReviewResult, finishedAt time.Time) {
	if !strings.HasPrefix(job.JobID, openReviewJobPrefix) {
		return
	}
	s.budget.finish(job.JobID)
	if result.Status != StateCompleted {
		s.takeJobOwners(job.JobID)
		return
	}
	seen := make(map[string]struct{})
	var ownerIDs []string
	if job.openInput != nil && strings.TrimSpace(job.openInput.AuthenticatedUserID) != "" {
		id := strings.TrimSpace(job.openInput.AuthenticatedUserID)
		seen[id] = struct{}{}
		ownerIDs = append(ownerIDs, id)
	}
	for _, id := range s.takeJobOwners(job.JobID) {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ownerIDs = append(ownerIDs, id)
		}
	}
	for _, userID := range ownerIDs {
		s.recordCompletedReviewForUser(userID, job, result, finishedAt)
	}
}

func remoteAddrIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		if ip := net.ParseIP(host); ip != nil {
			return ip.String()
		}
	}
	if ip := net.ParseIP(strings.TrimSpace(remoteAddr)); ip != nil {
		return ip.String()
	}
	return "unknown"
}

func clientIP(r *http.Request, trustForwarded bool) string {
	ip, _ := clientIPAndLoopbackProxy(r, trustForwarded)
	return ip
}

func clientIPAndLoopbackProxy(r *http.Request, trustForwarded bool) (string, string) {
	remote := remoteAddrIP(r.RemoteAddr)
	if !trustForwarded {
		return remote, ""
	}
	header := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if header == "" {
		return remote, ""
	}
	parts := strings.Split(header, ",")
	index := len(parts) - 1 - trustedProxyCount()
	if index < 0 {
		index = len(parts) - 1
	}
	if index >= 0 && index < len(parts) {
		selected := strings.TrimSpace(parts[index])
		if ip := net.ParseIP(selected); ip != nil {
			if len(parts) == 1 {
				return ip.String(), loopbackForSinglePrivateProxyHop(selected)
			}
			return ip.String(), ""
		}
	}
	return remote, ""
}

// Docker's userland proxy masquerades host-local callers to a loopback-published
// container as the bridge gateway. A single private forwarding hop cannot be a
// client-supplied spoof in that topology because a supplied X-Forwarded-For
// would add another entry; collapse only that hop so the localhost allowlist
// applies to the VPS itself. Longer chains still resolve to the client address.
func loopbackForSinglePrivateProxyHop(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if !addr.IsPrivate() && !addr.IsLinkLocalUnicast() {
		return ""
	}
	if addr.Is4() {
		return "127.0.0.1"
	}
	return "::1"
}

func openReservedAuthenticatedJobs(limit int) int {
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_AUTH_RESERVED_JOBS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
			if parsed >= limit {
				if limit == 1 {
					return 0
				}
				return limit - 1
			}
			return parsed
		}
	}
	if limit == 1 {
		return 0
	}
	reserved := limit / 10
	if reserved < 1 {
		reserved = 1
	}
	if reserved > 100 {
		reserved = 100
	}
	return reserved
}

func trustForwardedHeaders() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func trustedProxyCount() int {
	value := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_TRUSTED_PROXY_COUNT"))
	if value == "" {
		return 0
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 || parsed > 8 {
		return 0
	}
	return parsed
}

func decodeOpenReviewRequest(w http.ResponseWriter, r *http.Request) (openReviewRequest, error) {
	var request openReviewRequest
	if r.ContentLength > maxOpenReviewBodyBytes {
		return request, &http.MaxBytesError{Limit: maxOpenReviewBodyBytes}
	}
	var wire struct {
		PullRequestURL *string        `json:"pull_request_url,omitempty"`
		Diff           *string        `json:"diff,omitempty"`
		ContextFiles   ReviewContents `json:"context_files,omitempty"`
		FullFiles      ReviewContents `json:"full_files,omitempty"`
		Mode           string         `json:"mode,omitempty"`
		Wait           *bool          `json:"wait,omitempty"`
		WaitSeconds    *int           `json:"wait_seconds,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxOpenReviewBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return request, err
	}
	request.Mode = wire.Mode
	request.Wait = wire.Wait
	request.WaitSeconds = wire.WaitSeconds
	request.ContextFiles = wire.ContextFiles
	request.FullFiles = wire.FullFiles
	if wire.PullRequestURL != nil {
		request.PullRequestURL = *wire.PullRequestURL
		request.pullRequestURLSet = true
	}
	if wire.Diff != nil {
		request.Diff = *wire.Diff
		request.diffSet = true
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return request, errors.New("request body must contain exactly one JSON value")
		}
		return request, err
	}
	return request, nil
}

func validateOpenMode(mode string) (string, error) {
	if strings.TrimSpace(mode) == "" {
		return "review", nil
	}
	if mode != "review" && mode != "security" && mode != "qa" {
		return "", errors.New("mode must be one of review, security, or qa")
	}
	return mode, nil
}

func openJobFor(input openReviewInput) (ReviewJob, string) {
	identity := input.identity + "\x00" + input.mode
	sum := sha256.Sum256([]byte(identity))
	jobID := "open-" + hex.EncodeToString(sum[:12])
	job := ReviewJob{
		JobID:        jobID,
		Repository:   input.repository,
		PullRequest:  input.pullRequest,
		CommitSHA:    input.commitSHA,
		Mode:         input.mode,
		Files:        append([]string(nil), input.files...),
		Contents:     append([]ReviewContentItem(nil), input.contents...),
		ContextFiles: append([]ReviewContentItem(nil), input.contextFiles...),
		DiffContext:  input.diffContext,
		contentKind:  bugbank.ContentKindSource,
	}
	return job, "open:" + hex.EncodeToString(sum[:])
}

func openInputFromStoredJob(job ReviewJob) openReviewInput {
	input := openReviewInput{
		repository:  job.Repository,
		pullRequest: job.PullRequest,
		commitSHA:   job.CommitSHA,
		mode:        job.Mode,
		files:       append([]string(nil), job.Files...),
		contents:    append([]ReviewContentItem(nil), job.Contents...),
	}
	if job.PullRequest != nil && strings.Count(job.Repository, "/") == 1 {
		input.pullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", job.Repository, *job.PullRequest)
	}
	return input
}

func (s *openReviewService) admittedInput(jobID string, fallback openReviewInput) openReviewInput {
	job, ok := s.orchestrator.job(scopedJobID(jobID, openReviewTenant))
	if !ok {
		return fallback
	}
	input := openInputFromStoredJob(job)
	if metadata, ok := s.orchestrator.openInputMetadata(scopedJobID(jobID, openReviewTenant)); ok {
		applyOpenInputMetadata(&input, metadata)
	}
	return input
}

// applyOpenInputMetadata copies the admitted input metadata into an input:
// the admission truncation, warnings, stored coverage, the oversized
// marker that records the input took the chunked path (from the metadata or,
// when the excerpts are still present, from the excerpts themselves), and
// the deterministic citation-verification counts a completed run stored.
func applyOpenInputMetadata(input *openReviewInput, metadata openReviewJobMetadata) {
	input.private = input.private || metadata.Private
	input.truncated = metadata.Truncated
	input.truncation = cloneOpenReviewTruncation(metadata.Truncation)
	input.warnings = append([]string(nil), metadata.Warnings...)
	input.coverage = cloneOpenReviewCoverage(metadata.Coverage)
	input.oversized = metadata.Oversized || !isSinglePassContents(input.contents)
	input.citationsRun = metadata.CitationsRun
	input.citationsVerified = metadata.CitationsVerified
	input.citationsDropped = metadata.CitationsDropped
	input.bugBank = cloneBugBankMetadata(metadata.BugBank)
	input.authenticatedUserID = metadata.AuthenticatedUserID
}

// applyRecordingCitationFallback restores the persisted citation counts
// into an input whose lifecycle metadata no longer carries them, so the
// response keeps reporting the counts and the drop warning after the
// lifecycle record lost its metadata. An input whose live admission
// already ran the verification is never replaced: the lifecycle record is
// the primary source when it has the counts.
func applyRecordingCitationFallback(input *openReviewInput, record openReviewRecording) {
	if input.citationsRun {
		return
	}
	input.citationsRun = record.CitationsRun
	input.citationsVerified = record.CitationsVerified
	input.citationsDropped = record.CitationsDropped
}

// applyRecordingCoverageFallback fills a missing lifecycle coverage from the
// recording's surviving coverage. An existing coverage on the input is never
// replaced: the lifecycle record is the primary source when it has one.
func applyRecordingCoverageFallback(input *openReviewInput, record openReviewRecording) {
	if input.coverage != nil || record.Coverage == nil {
		return
	}
	input.coverage = cloneOpenReviewCoverage(record.Coverage)
}

func cloneOpenPullRequest(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

// openInputFromRecording rebuilds the review input from a recording for the
// status fallback. FilesReviewed is bounded before it sizes the placeholder
// contents slice: recordings cap at the 20-item admission limit, so a
// corrupted recording file cannot make this allocate an unbounded slice.
// The input's truncation is the admission truncation: the recording's
// Truncated flag is also set by archive trimming, which says nothing about
// how much of the input was admitted, so new recordings carry the admission
// flag separately and older ones fall back to Truncated.
func openInputFromRecording(record openReviewRecording) openReviewInput {
	filesReviewed := record.FilesReviewed
	if filesReviewed < 0 {
		filesReviewed = 0
	} else if filesReviewed > maxReviewContents {
		filesReviewed = maxReviewContents
	}
	truncated := record.Truncated
	if record.AdmissionTruncated != nil {
		truncated = *record.AdmissionTruncated
	}
	return openReviewInput{
		private:           record.Private,
		repository:        record.Repository,
		pullRequest:       cloneOpenPullRequest(record.PullRequest),
		pullRequestURL:    record.PullRequestURL,
		commitSHA:         record.CommitSHA,
		mode:              record.Mode,
		contents:          make([]ReviewContentItem, filesReviewed),
		truncated:         truncated,
		truncation:        cloneOpenReviewTruncation(record.Truncation),
		warnings:          append([]string(nil), record.Warnings...),
		coverage:          cloneOpenReviewCoverage(record.Coverage),
		oversized:         record.Chunked,
		citationsRun:      record.CitationsRun,
		citationsVerified: record.CitationsVerified,
		citationsDropped:  record.CitationsDropped,
		bugBank:           cloneBugBankMetadata(record.BugBank),
	}
}

func openResultFromRecording(record openReviewRecording) ReviewResult {
	result := ReviewResult{JobID: record.JobID, Status: record.Status, Findings: cloneFindings(record.Findings), ModelStatus: record.ModelStatus, Model: record.Model}
	applyCitationResultFields(&result, record.CitationsRun, record.CitationsVerified, record.CitationsDropped)
	if record.Status == StateCompleted && record.BugBank != nil && record.BugBank.Assisted {
		result.BugBank = cloneBugBankMetadata(record.BugBank)
	}
	return result
}

// applyCitationResultFields fills the citation-verification counts and the
// drop warning into a ReviewResult for a completed job whose verification
// ran, so the authenticated GET /v1/reviews/{job_id} response reports
// drops as honestly as the open-review response does: the counts are
// present even when both are zero (checked-empty), and anything dropped
// adds the citation-drop warning exactly once. Nothing is filled in for
// any other status or when verification did not run, so a queued or
// running job never claims counts.
func applyCitationResultFields(result *ReviewResult, citationsRun bool, verified, dropped int) {
	if result.Status != StateCompleted || !citationsRun {
		return
	}
	result.CitationsVerified = &verified
	result.CitationsDropped = &dropped
	if dropped > 0 {
		warning := citationDropWarning(dropped)
		if !containsWarning(result.Warnings, warning) {
			result.Warnings = append(result.Warnings, warning)
		}
	}
}

// openCoverageFor reports the response coverage. The result parameter stays
// in the signature for call-site stability; coverage no longer derives from
// the job status.
//
//   - Stored chunk coverage wins when present: it reports the real per-chunk
//     and per-file numbers from the worker, and Complete combines the stored
//     verdict with the admitted input truncation so a trimmed input never
//     claims complete coverage. FailedChunks is always non-nil.
//   - Without stored coverage, a single-pass input keeps exactly the
//     historical one-chunk shape (existing tests rely on it).
//   - Without stored coverage, a chunked-scale input (oversized by the
//     admission marker or by its excerpts) reports the planned totals with
//     nothing reviewed and Complete always false: the real per-chunk
//     outcome is unknown, and a completion status alone — for example a
//     status that survived a rollback that dropped the coverage — must
//     never be read as proof the whole input was reviewed.
func openCoverageFor(input openReviewInput, result ReviewResult) *openReviewCoverage {
	if input.coverage != nil {
		coverage := cloneOpenReviewCoverage(input.coverage)
		coverage.Complete = coverage.Complete && !input.truncated
		if coverage.FailedChunks == nil {
			coverage.FailedChunks = []int{}
		}
		applyCitationCounts(coverage, input, result)
		return coverage
	}
	// len(input.contents) is the same reviewed-file count the top-level
	// FilesReviewed field uses, so coverage never contradicts files_reviewed:
	// a reconstructed recording input has file names but this count still
	// matches, and an empty input reports zero instead of a false full count.
	reviewedFiles := len(input.contents)
	if !isSinglePassContents(input.contents) || input.oversized {
		// Without stored coverage the real per-chunk outcome is unknown:
		// report the planned totals with nothing reviewed and never claim
		// complete from the job status alone. The worker masks multiline
		// credentials before the chunk split, so the plan must be computed on
		// the masked contents: a plan over the raw input can undercount the
		// chunks the worker dispatches.
		chunks := planJobChunks(maskedReviewContents(input.contents))
		filesTotal := distinctContentPaths(input.contents)
		coverage := &openReviewCoverage{
			ChunksTotal:    len(chunks),
			ChunksReviewed: 0,
			ChunksFailed:   0,
			FilesTotal:     filesTotal,
			FilesReviewed:  0,
			Complete:       false,
			FailedChunks:   []int{},
		}
		applyCitationCounts(coverage, input, result)
		return coverage
	}
	if result.Status == StateFailed || result.Status == StateCancelled || result.ModelStatus == "failed" || result.ModelStatus == "skipped" {
		failedCount := 0
		failedChunks := []int{}
		if result.Status == StateFailed || result.ModelStatus == "failed" {
			failedCount = 1
			failedChunks = []int{0}
		}
		coverage := &openReviewCoverage{
			ChunksTotal:    1,
			ChunksReviewed: 0,
			ChunksFailed:   failedCount,
			FilesTotal:     reviewedFiles,
			FilesReviewed:  0,
			Complete:       false,
			FailedChunks:   failedChunks,
		}
		applyCitationCounts(coverage, input, result)
		return coverage
	}
	coverage := &openReviewCoverage{
		ChunksTotal:    1,
		ChunksReviewed: 1,
		ChunksFailed:   0,
		FilesTotal:     reviewedFiles,
		FilesReviewed:  reviewedFiles,
		Complete:       !input.truncated,
		FailedChunks:   []int{},
	}
	applyCitationCounts(coverage, input, result)
	return coverage
}

// applyCitationCounts fills the citation-verification counts into a response
// coverage, but only for a completed job whose worker actually ran the
// verification: a queued or running job must not claim counts, and a failed
// job has no findings to describe. The counts come from the job metadata
// (citationsRun), never from the input shape. Both counts are set whenever
// verification ran — including zero, which is why they are pointers.
func applyCitationCounts(coverage *openReviewCoverage, input openReviewInput, result ReviewResult) {
	if coverage == nil || result.Status != StateCompleted || !input.citationsRun {
		return
	}
	verified, dropped := input.citationsVerified, input.citationsDropped
	coverage.CitationsVerified = &verified
	coverage.CitationsDropped = &dropped
}

// truncationForResponse returns the stored admission truncation metadata,
// synthesizing honest legacy metadata for jobs recorded before it existed.
// The response always carries the object: complete inputs say so, and
// truncated inputs are always partial with numbers.
func truncationForResponse(input openReviewInput) *openReviewTruncation {
	if input.truncation != nil {
		out := cloneOpenReviewTruncation(input.truncation)
		if input.truncated && !out.Truncated {
			out.Truncated = true
			if len(out.Reasons) == 0 {
				out.Reasons = []string{truncationReasonUnknown}
			}
			out.Summary = truncationSummary(out)
		}
		// Partial always mirrors Truncated in the response, even if a
		// stored record disagrees.
		out.Partial = out.Truncated
		return out
	}
	return legacyTruncationFor(input.contents, input.truncated)
}

func openResponseFor(input openReviewInput, result ReviewResult, rate openRateStatus) openReviewResponse {
	findings := cloneFindings(result.Findings)
	if findings == nil {
		findings = []ReviewFinding{}
	}
	warnings := append([]string(nil), input.warnings...)
	coverage := openCoverageFor(input, result)
	// A dropped citation is never silent: when deterministic citation
	// verification removed findings, the response says so exactly once.
	if coverage != nil && coverage.CitationsDropped != nil && *coverage.CitationsDropped > 0 {
		if warning := citationDropWarning(*coverage.CitationsDropped); !containsWarning(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	var bugBank *BugBankMetadata
	if result.Status == StateCompleted {
		if result.BugBank != nil && result.BugBank.Assisted {
			bugBank = cloneBugBankMetadata(result.BugBank)
		} else if input.bugBank != nil && input.bugBank.Assisted {
			bugBank = cloneBugBankMetadata(input.bugBank)
		}
	}
	return openReviewResponse{
		JobID:          result.JobID,
		Status:         result.Status,
		Findings:       findings,
		ModelStatus:    result.ModelStatus,
		Model:          result.Model,
		Repository:     input.repository,
		PullRequest:    input.pullRequest,
		PullRequestURL: input.pullRequestURL,
		CommitSHA:      input.commitSHA,
		Mode:           input.mode,
		FilesReviewed:  len(input.contents),
		Truncated:      input.truncated,
		Truncation:     truncationForResponse(input),
		Warnings:       warnings,
		RateLimit:      rate,
		Coverage:       coverage,
		BugBank:        bugBank,
	}
}

// citationDropWarning is the single warning appended to a response whose
// citation verification dropped findings.
func citationDropWarning(dropped int) string {
	unit := "findings"
	if dropped == 1 {
		unit = "finding"
	}
	return fmt.Sprintf("citation verification dropped %d %s whose quoted evidence did not match the reviewed code", dropped, unit)
}

// containsWarning reports whether the warning list already carries the exact
// warning text.
func containsWarning(warnings []string, warning string) bool {
	for _, existing := range warnings {
		if existing == warning {
			return true
		}
	}
	return false
}

func (s *openReviewService) result(jobID string) (ReviewResult, bool) {
	result, _, _, ok := s.orchestrator.openSnapshotOwned(jobID, openReviewTenant)
	return result, ok
}

// openSnapshot returns the live result, input, and admission ID. The
// admission ID lets callers tie recording evidence to the admission the
// result came from.
func (s *openReviewService) openSnapshot(jobID string) (ReviewResult, openReviewInput, uint64, bool) {
	result, job, metadata, ok := s.orchestrator.openSnapshotOwned(jobID, openReviewTenant)
	if !ok {
		return ReviewResult{}, openReviewInput{}, 0, false
	}
	input := openInputFromStoredJob(job)
	applyOpenInputMetadata(&input, metadata)
	return result, input, job.admissionID, true
}

// openRecordingCoversAdmission reports whether the recording may speak for
// the live admission. The zero-ID wildcard matches sameOpenRecordingRun, so
// legacy recordings written before admission IDs still fall back.
func openRecordingCoversAdmission(record openReviewRecording, admissionID uint64) bool {
	return record.AdmissionID == 0 || admissionID == 0 || record.AdmissionID == admissionID
}

func terminalOpenState(state JobState) bool {
	return state == StateCompleted || state == StateFailed || state == StateCancelled
}

func openReviewWaitRequested(requested *bool, publicIngress bool) bool {
	if publicIngress {
		return false
	}
	if requested != nil {
		return *requested
	}
	return true
}

func (s *openReviewService) waitForResult(ctx context.Context, jobID string, timeout time.Duration) ReviewResult {
	deadline := time.Now().Add(timeout)
	for {
		result, ok := s.result(jobID)
		if ok && terminalOpenState(result.Status) {
			return result
		}
		if time.Now().After(deadline) {
			if ok {
				return result
			}
			return ReviewResult{JobID: jobID, Status: StateQueued, Findings: []ReviewFinding{}}
		}
		timer := time.NewTimer(openReviewPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			if result, ok := s.result(jobID); ok {
				return result
			}
			return ReviewResult{JobID: jobID, Status: StateQueued, Findings: []ReviewFinding{}}
		case <-timer.C:
		}
	}
}

func (s *openReviewService) loadInput(ctx context.Context, request openReviewRequest) (openReviewInput, error) {
	mode, err := validateOpenMode(request.Mode)
	if err != nil {
		return openReviewInput{}, invalidOpenRequest(err.Error())
	}
	hasPR := request.pullRequestURLSet
	hasDiff := request.diffSet
	if hasPR == hasDiff {
		return openReviewInput{}, invalidOpenRequest("exactly one of pull_request_url or diff is required")
	}
	if hasPR && strings.TrimSpace(request.PullRequestURL) == "" {
		return openReviewInput{}, invalidOpenRequest("pull_request_url must not be empty")
	}
	if hasDiff && request.Diff == "" {
		return openReviewInput{}, invalidOpenRequest("diff must not be empty")
	}
	if hasDiff {
		input, err := inputFromDiffWithContext(request.Diff, mode, request.FullFiles, request.ContextFiles)
		if err != nil {
			return openReviewInput{}, err
		}
		return input, nil
	}
	if len(request.FullFiles) > 0 || len(request.ContextFiles) > 0 {
		return openReviewInput{}, invalidOpenRequest("context_files and full_files are only supported with diff reviews")
	}
	pr, err := parseGitHubPullURL(request.PullRequestURL)
	if err != nil {
		return openReviewInput{}, invalidOpenRequest(err.Error())
	}
	return s.github.inputFromPullRequest(ctx, pr, mode)
}

func capOpenWarnings(warnings []string) []string {
	capped := make([]string, 0, min(len(warnings), maxOpenInputWarnings))
	total := 0
	for _, warning := range warnings {
		if utf8.RuneCountInString(warning) > maxOpenInputWarningChars {
			runes := []rune(warning)
			warning = string(runes[:maxOpenInputWarningChars])
		}
		chars := utf8.RuneCountInString(warning)
		if len(capped) >= maxOpenInputWarnings || total+chars > maxOpenInputWarningTotalChars {
			break
		}
		capped = append(capped, warning)
		total += chars
	}
	return capped
}

func writeOpenError(w http.ResponseWriter, err error) {
	var openErr *openAPIError
	if errors.As(err, &openErr) {
		writeError(w, openErr.status, openErr.code, openErr.message)
		return
	}
	writeError(w, http.StatusBadGateway, "open_review_unavailable", "review input could not be prepared")
}

func setRateHeaders(w http.ResponseWriter, rate openRateStatus) {
	w.Header().Set("RateLimit-Limit", strconv.Itoa(rate.Limit))
	w.Header().Set("RateLimit-Remaining", strconv.Itoa(rate.Remaining))
	w.Header().Set("RateLimit-Reset", strconv.FormatInt(rate.ResetAt.Unix(), 10))
}

func (s *openReviewService) submitHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authUser, authOK := s.authenticatePersonalAPIKey(w, r, "review")
		if !authOK {
			return
		}
		if authUser != nil {
			if userSvc := s.getUserAccounts(); userSvc != nil && userSvc.store != nil {
				if used, limit, plan, qerr := userSvc.store.monthlyReviewQuota(authUser.ID); qerr == nil && limit > 0 {
					key := authUser.ID + "|" + time.Now().UTC().Format("2006-01")
					s.quotaMu.Lock()
					if s.quotaReserved == nil {
						s.quotaReserved = make(map[string]int)
					}
					if used+s.quotaReserved[key] >= limit {
						s.quotaMu.Unlock()
						writeError(w, http.StatusTooManyRequests, "monthly_quota_exceeded", "monthly review quota exceeded for "+plan+" plan")
						return
					}
					s.quotaReserved[key]++
					s.quotaMu.Unlock()
				}
			}
		}
		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		untrustedProxy := hasUntrustedForwardedHeaders(r, trustForwarded)
		allowed, rate, retryAfter, charge := s.admissionRate(ip, loopbackProxy, untrustedProxy)
		setRateHeaders(w, rate)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "open review rate limit exceeded for this IP")
			return
		}
		// Anonymous submissions also charge the global budget, so rotating
		// source IPs cannot burn unbounded model quota. Authenticated
		// API-key requests (monthly plan quota) and allowlisted operator
		// addresses bypass the global budget; both keep the per-IP limit
		// above exactly as before.
		var budgetReservation *openBudgetReservation
		budgetSettled := false
		if authUser == nil && s.budget != nil && (untrustedProxy || !s.rateAllowlisted(ip, loopbackProxy)) {
			reservation, denial := s.budget.reserve(ip)
			if denial != nil {
				s.limiter.refund(ip, charge)
				setRateHeaders(w, s.statusRate(ip, loopbackProxy, untrustedProxy))
				setOpenBudgetHeaders(w, denial.budget)
				retrySeconds := int(denial.retryAfter.Seconds())
				if retrySeconds < 1 {
					retrySeconds = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
				writeError(w, denial.status, denial.code, denial.message)
				return
			}
			budgetReservation = reservation
			setOpenBudgetHeaders(w, s.budget.status())
			defer func() {
				if !budgetSettled {
					s.budget.release(budgetReservation, true)
				}
			}()
		}
		request, err := decodeOpenReviewRequest(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "open review body exceeds the maximum size")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_open_review", "open review request is invalid")
			return
		}
		if request.WaitSeconds != nil && (*request.WaitSeconds < 1 || *request.WaitSeconds > int(maxOpenReviewWait/time.Second)) {
			writeError(w, http.StatusBadRequest, "invalid_open_review", "wait_seconds must be between 1 and 900")
			return
		}
		select {
		case s.preparationSlots <- struct{}{}:
		default:
			s.limiter.refund(ip, charge)
			setRateHeaders(w, s.statusRate(ip, loopbackProxy, hasUntrustedForwardedHeaders(r, trustForwarded)))
			writeError(w, http.StatusServiceUnavailable, "preparation_busy", "too many open reviews are being prepared; retry shortly")
			return
		}
		prepareCtx, cancelPrepare := context.WithTimeout(r.Context(), openReviewPrepareTimeout)
		input, err := s.loadInput(prepareCtx, request)
		if err == nil && prepareCtx.Err() != nil {
			err = &openAPIError{status: http.StatusRequestTimeout, code: "preparation_timeout", message: "pull request preparation exceeded its deadline"}
		}
		cancelPrepare()
		<-s.preparationSlots
		if err != nil {
			writeOpenError(w, err)
			return
		}
		job, idempotencyKey := openJobFor(input)
		if budgetReservation != nil {
			s.budget.attachJob(budgetReservation, job.JobID)
		}
		if err := validateReviewJob(job); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_open_review", err.Error())
			return
		}
		wait := openReviewWaitRequested(request.Wait, r.Header.Get(publicIngressHeader) == "1")
		metadata := openReviewJobMetadata{Truncated: input.truncated, Truncation: cloneOpenReviewTruncation(input.truncation), Warnings: capOpenWarnings(input.warnings), Oversized: !isSinglePassContents(input.contents)}
		if authUser != nil {
			metadata.AuthenticatedUserID = authUser.ID
			s.addJobOwner(job.JobID, authUser.ID)
		}
		submit := s.orchestrator.SubmitOwnedDeterministicSnapshot
		if wait {
			submit = s.orchestrator.SubmitOwnedDeterministicWithWaitPinSnapshot
		}
		result, admittedJob, admittedMetadata, duplicate, err := submit(job, idempotencyKey, openReviewTenant, metadata)
		admittedInput := input
		if err == nil {
			admittedInput = openInputFromStoredJob(admittedJob)
			applyOpenInputMetadata(&admittedInput, admittedMetadata)
			s.recorder.recordSubmission(admittedInput, admittedJob, result)
			var budgetStatus *openBudgetStatus
			if budgetReservation != nil {
				status := s.budget.status()
				budgetStatus = &status
			}
			recordReviewMetering(authUser, admittedInput, budgetStatus)
			if budgetReservation != nil {
				if duplicate {
					// A replay of an existing job spends no new model
					// work, so the global charge is refunded.
					s.budget.release(budgetReservation, true)
				} else if terminalOpenState(result.Status) {
					s.budget.release(budgetReservation, false)
				}
				// Otherwise the finish listener releases the in-flight
				// slot when the admitted job reaches a terminal state.
				budgetSettled = true
				setOpenBudgetHeaders(w, s.budget.status())
			}
		}
		if err != nil {
			if authUser != nil {
				s.removeJobOwner(job.JobID, authUser.ID)
			}
			if errors.Is(err, errLifecycleCapacity) {
				writeError(w, http.StatusServiceUnavailable, "review_capacity_exceeded", "open review lifecycle capacity is exhausted and no terminal jobs can be evicted; retry after active jobs finish")
				return
			}
			if errors.Is(err, errIdempotencyConflict) || strings.Contains(err.Error(), "job_id already exists") {
				writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
				return
			}
			writeError(w, http.StatusServiceUnavailable, "review_unavailable", "review could not be durably queued")
			return
		}
		if wait {
			storageID := scopedJobID(job.JobID, openReviewTenant)
			if s.orchestrator.waitPinCount(storageID) > maxOpenReviewWaitersPerJob {
				s.orchestrator.unpinJobForWait(storageID)
				wait = false
			} else {
				defer s.orchestrator.unpinJobForWait(storageID)
			}
		}
		waitTimeout := s.waitTimeout
		if request.WaitSeconds != nil {
			requestedWait := time.Duration(*request.WaitSeconds) * time.Second
			if requestedWait < waitTimeout {
				waitTimeout = requestedWait
			}
		}
		if wait && !terminalOpenState(result.Status) {
			result = s.waitForResult(r.Context(), job.JobID, waitTimeout)
		}
		if wait && terminalOpenState(result.Status) {
			// The worker may have finished while this handler waited and
			// stored chunk coverage in the job metadata; refresh the
			// admitted input so the response reports the real coverage
			// instead of the submit-time planned totals. The wait pin
			// keeps the record alive until the deferred unpin.
			if _, refreshed, _, ok := s.openSnapshot(job.JobID); ok {
				admittedInput = refreshed
			}
		}
		if authUser != nil && result.Status == StateCompleted {
			recordJob := admittedJob
			recordMeta := admittedMetadata
			recordMeta.CitationsRun = admittedInput.citationsRun
			recordMeta.CitationsVerified = admittedInput.citationsVerified
			recordMeta.CitationsDropped = admittedInput.citationsDropped
			recordJob.openInput = &recordMeta
			s.recordCompletedReviewForUser(authUser.ID, recordJob, result, time.Now().UTC())
		}
		response := openResponseFor(admittedInput, result, rate)
		status := http.StatusOK
		if !terminalOpenState(result.Status) {
			status = http.StatusAccepted
			w.Header().Set("Location", "/v1/open/reviews/"+job.JobID)
		}
		writeJSON(w, status, response)
	}
}

func (s *openReviewService) statusHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, authOK := s.authenticatePersonalAPIKey(w, r, "read", "review"); !authOK {
			return
		}
		jobID := r.PathValue("job_id")
		if !openReviewJobIDPattern.MatchString(jobID) {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		result, input, admissionID, ok := s.openSnapshot(jobID)
		if !ok && s.recorder != nil {
			record, exists, recordErr := s.recorder.snapshot(jobID)
			if recordErr != nil {
				log.Printf("veriforge platform: could not read open review recording %s: %s", sanitizeForLog(jobID), sanitizeForLog(recordErr.Error()))
			} else if exists && terminalOpenState(record.Status) {
				result = openResultFromRecording(record)
				input = openInputFromRecording(record)
				ok = true
			}
		}
		if ok && s.recorder != nil && input.coverage == nil && terminalOpenState(result.Status) && input.oversized {
			// The lifecycle metadata can lose its stored coverage (for
			// example when an older binary rewrote the snapshot) while the
			// recording still carries it; the surviving recording coverage
			// is the better evidence and wins over the status fallback.
			// The read stays limited to terminal chunked admissions with
			// missing coverage: single-pass jobs never store chunk
			// coverage, so a live poll would only decode the whole
			// recording under the recorder lock for no effect, and an
			// in-flight job must not report a previous admission's
			// coverage as its own.
			if record, exists, recordErr := s.recorder.snapshot(jobID); recordErr == nil && exists && openRecordingCoversAdmission(record, admissionID) {
				if record.Private {
					input.private = true
				}
				applyRecordingCoverageFallback(&input, record)
				// The same lost-metadata rewrite that dropped the
				// stored coverage also dropped the citation counts;
				// the recording restores both, still only for the
				// matching admission so a previous run's counts
				// cannot leak into this admission.
				applyRecordingCitationFallback(&input, record)
			}
		}
		if !ok || input.private {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		rate := s.statusRate(ip, loopbackProxy, hasUntrustedForwardedHeaders(r, trustForwarded))
		setRateHeaders(w, rate)
		writeJSON(w, http.StatusOK, openResponseFor(input, result, rate))
	}
}

// recordReviewMetering appends one fail-open JSONL metering line per admitted
// review: plan, timestamp, input chars. Never blocks or fails a review.
// GitHub App installation-only reviews have no account plan and are not
// metered/quota-enforced here (documented limitation).
func recordReviewMetering(authUser *UserAccount, input openReviewInput, budgetStatus *openBudgetStatus) {
	defer func() { _ = recover() }()
	plan := "anonymous"
	if authUser != nil && authUser.Plan != "" {
		plan = authUser.Plan
	}
	chars := 0
	for _, c := range input.contents {
		chars += utf8.RuneCountInString(c.Content)
	}
	path := os.Getenv("VERIFORGE_METERING_LOG")
	if path == "" {
		path = "/tmp/veriforge-metering.jsonl"
	}
	line := fmt.Sprintf("{\"ts\":%q,\"plan\":%q,\"input_chars\":%d", time.Now().UTC().Format(time.RFC3339), plan, chars)
	if budgetStatus != nil {
		line += fmt.Sprintf(",\"open_budget_hourly_remaining\":%d,\"open_budget_daily_remaining\":%d", budgetStatus.HourlyRemaining, budgetStatus.DailyRemaining)
	}
	line += "}\n"
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return
	}
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_ = fh.Chmod(0o600)
	defer fh.Close()
	_, _ = fh.WriteString(line)
}
