package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultGitHubContextEnabled       = true
	defaultGitHubContextMaxFiles      = 12
	maxGitHubContextMaxFiles          = maxReviewContextFiles
	defaultGitHubContextMaxFileBytes  = 65536
	maxGitHubContextMaxFileBytes      = maxReviewContextFileChars
	defaultGitHubContextMaxTotalBytes = 393280
	maxGitHubContextMaxTotalBytes     = 1 << 20
	defaultGitHubContextTimeout       = 8 * time.Second
	maxGitHubContextTimeout           = 30 * time.Second

	githubContextAPIResponseOverhead = 64 << 10
	githubContextMaxDirListingBytes  = 512 << 10
	githubContextMaxPRFilesBytes     = 512 << 10
	githubContextMaxPRMetaBytes      = 256 << 10
	githubContextMaxTreeBytes        = 2 << 20
	githubContextMaxPRFilePages      = 5
	githubContextPRFilesPageSize     = 100
	githubContextMaxDirLookups       = 6
	githubContextMaxRelatedPerFile   = 12
)

var errGitHubContextRedirectBlocked = errors.New("github context redirect blocked")

type githubContextConfig struct {
	Enabled       bool
	MaxFiles      int
	MaxFileBytes  int
	MaxTotalBytes int
	Timeout       time.Duration
}

func defaultGitHubContextConfig() githubContextConfig {
	return githubContextConfig{
		Enabled:       defaultGitHubContextEnabled,
		MaxFiles:      defaultGitHubContextMaxFiles,
		MaxFileBytes:  defaultGitHubContextMaxFileBytes,
		MaxTotalBytes: defaultGitHubContextMaxTotalBytes,
		Timeout:       defaultGitHubContextTimeout,
	}
}

func (c githubContextConfig) normalize() githubContextConfig {
	if c.MaxFiles <= 0 {
		c.MaxFiles = defaultGitHubContextMaxFiles
	} else if c.MaxFiles > maxGitHubContextMaxFiles {
		c.MaxFiles = maxGitHubContextMaxFiles
	}
	if c.MaxFileBytes <= 0 {
		c.MaxFileBytes = defaultGitHubContextMaxFileBytes
	} else if c.MaxFileBytes > maxGitHubContextMaxFileBytes {
		c.MaxFileBytes = maxGitHubContextMaxFileBytes
	}
	if c.MaxTotalBytes <= 0 {
		c.MaxTotalBytes = defaultGitHubContextMaxTotalBytes
	} else if c.MaxTotalBytes > maxGitHubContextMaxTotalBytes {
		c.MaxTotalBytes = maxGitHubContextMaxTotalBytes
	}
	if c.Timeout <= 0 {
		c.Timeout = defaultGitHubContextTimeout
	} else if c.Timeout > maxGitHubContextTimeout {
		c.Timeout = maxGitHubContextTimeout
	}
	return c
}

func githubContextConfigFromEnv() githubContextConfig {
	cfg := defaultGitHubContextConfig()
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED")); raw != "" {
		switch strings.ToLower(raw) {
		case "0", "false", "no", "off":
			cfg.Enabled = false
		case "1", "true", "yes", "on":
			cfg.Enabled = true
		default:
			log.Printf("github context config: invalid VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED; using default %t", defaultGitHubContextEnabled)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			cfg.MaxFiles = parsed
		} else {
			log.Printf("github context config: invalid VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES; using default %d", defaultGitHubContextMaxFiles)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILE_BYTES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			cfg.MaxFileBytes = parsed
		} else {
			log.Printf("github context config: invalid VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILE_BYTES; using default %d", defaultGitHubContextMaxFileBytes)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_TOTAL_BYTES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			cfg.MaxTotalBytes = parsed
		} else {
			log.Printf("github context config: invalid VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_TOTAL_BYTES; using default %d", defaultGitHubContextMaxTotalBytes)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			cfg.Timeout = parsed
		} else {
			log.Printf("github context config: invalid VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT; using default %s", defaultGitHubContextTimeout)
		}
	}
	return cfg.normalize()
}

// githubRepoContext holds bounded, secret-masked source files fetched from
// GitHub at the pull request head SHA.
//
// FullFiles holds Priority 1 full modified source files; ContextFiles holds
// Priority 2 related/sibling read-only context files.
type githubRepoContext struct {
	FullFiles    []ReviewContentItem
	ContextFiles []ReviewContentItem
}

// CombinedContextFiles returns Priority 1 followed by Priority 2 items bounded
// strictly to ReviewJob.ContextFiles validation limits.
func (c githubRepoContext) CombinedContextFiles() []ReviewContentItem {
	combined := make([]ReviewContentItem, 0, len(c.FullFiles)+len(c.ContextFiles))
	combined = append(combined, c.FullFiles...)
	combined = append(combined, c.ContextFiles...)
	return sanitizeWebhookContextFiles(combined)
}

type githubContextFetcher struct {
	apiBase string
	cfg     githubContextConfig
	client  *http.Client
}

func newGitHubContextHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Block all redirects so installation/API bearer tokens never leak
			// across hosts or downgraded schemes.
			return errGitHubContextRedirectBlocked
		},
	}
}

func newGitHubContextFetcher(apiBase string, cfg githubContextConfig) *githubContextFetcher {
	normalized := cfg.normalize()
	validatedBase := ""
	if strings.TrimSpace(apiBase) != "" {
		if v, err := validateGitHubAppAPIBase(apiBase); err == nil {
			validatedBase = v
		}
	}
	return &githubContextFetcher{
		apiBase: validatedBase,
		cfg:     normalized,
		client:  newGitHubContextHTTPClient(normalized.Timeout),
	}
}

// githubWebhookPRContextFetcher adapts githubContextFetcher to the narrow
// githubWebhookContextFetcher interface used by /v1/webhooks/github.
type githubWebhookPRContextFetcher struct {
	fetcher *githubContextFetcher
	token   string
}

func newGitHubWebhookContextFetcher(apiBase, token string, cfg githubContextConfig) *githubWebhookPRContextFetcher {
	return &githubWebhookPRContextFetcher{
		fetcher: newGitHubContextFetcher(apiBase, cfg),
		token:   strings.TrimSpace(token),
	}
}

func (w *githubWebhookPRContextFetcher) FetchPullRequestContext(ctx context.Context, repository string, prNumber int, headSHA string) []ReviewContentItem {
	if w == nil || w.fetcher == nil || !w.fetcher.cfg.Enabled {
		return nil
	}
	owner, repo, ok := parseGitHubFullName(strings.TrimSpace(repository))
	if !ok || prNumber < 1 {
		return nil
	}
	repoCtx := w.fetcher.FetchForPullRequest(ctx, w.token, owner, repo, prNumber, headSHA)
	return repoCtx.CombinedContextFiles()
}

// FetchForDiff fetches Priority 1 full modified source files and Priority 2
// related/sibling files at headSHA from a unified diff. It is 100% fail-open:
// errors, timeouts, rate limits, and decode failures log a concise non-secret
// warning and return whatever bounded context was fetched so far.
func (f *githubContextFetcher) FetchForDiff(ctx context.Context, token, owner, repo, headSHA, diff string) githubRepoContext {
	if f == nil || !f.cfg.Enabled || f.apiBase == "" {
		return githubRepoContext{}
	}
	validatedOwner, validatedRepo, validatedSHA, ok := validateGitHubContextTarget(owner, repo, headSHA)
	if !ok {
		log.Printf("github context fetch skipped: invalid repository or head SHA")
		return githubRepoContext{}
	}
	diffFiles := parseUnifiedDiff(diff)
	symlinkPaths := extractDiffSymlinkPaths(diff)
	modifiedPaths := make([]string, 0, len(diffFiles))
	for _, df := range diffFiles {
		if df.deleted || df.binary {
			continue
		}
		if df.newPath == "" || symlinkPaths[df.newPath] {
			continue
		}
		modifiedPaths = append(modifiedPaths, df.newPath)
	}
	if len(modifiedPaths) == 0 {
		return githubRepoContext{}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, f.cfg.Timeout)
	defer cancel()
	return f.fetchWithActiveContext(fetchCtx, token, validatedOwner, validatedRepo, validatedSHA, modifiedPaths, symlinkPaths)
}

// FetchForPullRequest lists the PR's changed files via GitHub API and fetches
// Priority 1 full modified files and Priority 2 related/sibling files at
// headSHA. It verifies that the PR's head SHA matches headSHA before and after
// listing files so a moved head never mixes changed paths from a newer commit
// with contents from an older SHA. It is 100% fail-open.
func (f *githubContextFetcher) FetchForPullRequest(ctx context.Context, token, owner, repo string, prNumber int, headSHA string) githubRepoContext {
	if f == nil || !f.cfg.Enabled || f.apiBase == "" || prNumber < 1 {
		return githubRepoContext{}
	}
	validatedOwner, validatedRepo, validatedSHA, ok := validateGitHubContextTarget(owner, repo, headSHA)
	if !ok {
		log.Printf("github context fetch skipped: invalid repository or head SHA")
		return githubRepoContext{}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, f.cfg.Timeout)
	defer cancel()

	matched, err := f.verifyPRHeadSHA(fetchCtx, token, validatedOwner, validatedRepo, prNumber, validatedSHA)
	if err != nil {
		log.Printf("github context pr metadata fail-open repo=%s/%s pr=%d: %s",
			sanitizeForLog(validatedOwner), sanitizeForLog(validatedRepo), prNumber, sanitizeForLog(err.Error()))
		return githubRepoContext{}
	}
	if !matched {
		log.Printf("github context skipped moved head repo=%s/%s pr=%d",
			sanitizeForLog(validatedOwner), sanitizeForLog(validatedRepo), prNumber)
		return githubRepoContext{}
	}

	modifiedPaths, err := f.fetchPRModifiedPaths(fetchCtx, token, validatedOwner, validatedRepo, prNumber)
	if err != nil {
		log.Printf("github context pr files fail-open repo=%s/%s pr=%d: %s",
			sanitizeForLog(validatedOwner), sanitizeForLog(validatedRepo), prNumber, sanitizeForLog(err.Error()))
		return githubRepoContext{}
	}

	// Re-verify head SHA after listing files to close the TOCTOU window.
	matchedAfter, err := f.verifyPRHeadSHA(fetchCtx, token, validatedOwner, validatedRepo, prNumber, validatedSHA)
	if err != nil || !matchedAfter {
		log.Printf("github context skipped post-files head mismatch repo=%s/%s pr=%d",
			sanitizeForLog(validatedOwner), sanitizeForLog(validatedRepo), prNumber)
		return githubRepoContext{}
	}
	return f.fetchWithActiveContext(fetchCtx, token, validatedOwner, validatedRepo, validatedSHA, modifiedPaths, nil)
}

// FetchForModifiedPaths fetches Priority 1 full modified source files and
// Priority 2 related/sibling files at headSHA for the given modified file paths.
func (f *githubContextFetcher) FetchForModifiedPaths(ctx context.Context, token, owner, repo, headSHA string, modifiedPaths []string) githubRepoContext {
	if f == nil || !f.cfg.Enabled || f.apiBase == "" || len(modifiedPaths) == 0 {
		return githubRepoContext{}
	}
	validatedOwner, validatedRepo, validatedSHA, ok := validateGitHubContextTarget(owner, repo, headSHA)
	if !ok {
		log.Printf("github context fetch skipped: invalid repository or head SHA")
		return githubRepoContext{}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, f.cfg.Timeout)
	defer cancel()
	return f.fetchWithActiveContext(fetchCtx, token, validatedOwner, validatedRepo, validatedSHA, modifiedPaths, nil)
}

type githubContextFetchStatus int

const (
	contextFetchOK githubContextFetchStatus = iota
	contextFetchSkipFile
	contextFetchAbortAll
)

func (f *githubContextFetcher) fetchWithActiveContext(
	ctx context.Context,
	token, owner, repo, headSHA string,
	modifiedPaths []string,
	diffNonRegular map[string]bool,
) githubRepoContext {
	var result githubRepoContext
	attempted := make(map[string]bool, len(modifiedPaths)*2)
	succeeded := make(map[string]bool, len(modifiedPaths)*2)
	nonRegularPaths := make(map[string]bool, len(diffNonRegular))
	for p := range diffNonRegular {
		nonRegularPaths[p] = true
	}
	// Check Git blob modes at headSHA so symlinks (mode 120000) and submodules
	// (mode 160000) are rejected before Contents API can dereference them.
	treeNonRegular, treeStatus, treeErr := f.fetchTreeNonRegularPaths(ctx, token, owner, repo, headSHA)
	if treeStatus == contextFetchAbortAll {
		if treeErr != nil {
			log.Printf("github context tree check aborted repo=%s/%s: %s",
				sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(treeErr.Error()))
		}
		return result
	}
	for p := range treeNonRegular {
		nonRegularPaths[p] = true
	}

	totalFiles := 0
	totalBytes := 0

	// Priority 1: Full modified source files at headSHA.
	for _, rawPath := range modifiedPaths {
		if ctx.Err() != nil || totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes {
			break
		}
		cleanPath, ok := normalizeGitHubContextPath(rawPath)
		if !ok || shouldSkipContextPath(cleanPath, false) || nonRegularPaths[cleanPath] {
			continue
		}
		if attempted[cleanPath] {
			continue
		}
		attempted[cleanPath] = true

		content, status, err := f.fetchFileAtRef(ctx, token, owner, repo, headSHA, cleanPath, nonRegularPaths)
		if status == contextFetchAbortAll {
			if err != nil {
				log.Printf("github context fetch aborted repo=%s/%s: %s",
					sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(err.Error()))
			}
			return result
		}
		if status != contextFetchOK {
			if err != nil {
				log.Printf("github context skip repo=%s/%s path=%s: %s",
					sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(cleanPath), sanitizeForLog(err.Error()))
			}
			continue
		}
		masked := maskGitHubContextContent(content)
		if utf8.RuneCountInString(masked) > maxReviewContextFileChars {
			continue
		}
		if totalBytes+len(masked) > f.cfg.MaxTotalBytes {
			continue
		}
		result.FullFiles = append(result.FullFiles, ReviewContentItem{
			Path:    cleanPath,
			Content: masked,
		})
		succeeded[cleanPath] = true
		totalFiles++
		totalBytes += len(masked)
	}

	if ctx.Err() != nil || totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes {
		return result
	}

	// Priority 2: Related relative imports and Go same-package sibling files
	// within remaining budget.
	contextRunes := 0
	candidateGroups := collectRelativeImportCandidateGroups(result.FullFiles)
	for _, group := range candidateGroups {
		if ctx.Err() != nil || totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes ||
			len(result.ContextFiles) >= maxReviewContextFiles || contextRunes >= maxReviewContextTotalChars {
			break
		}
		resolved := false
		for _, candidate := range group {
			if resolved || ctx.Err() != nil {
				break
			}
			cleanPath, ok := normalizeGitHubContextPath(candidate)
			if !ok || shouldSkipContextPath(cleanPath, true) || nonRegularPaths[cleanPath] {
				continue
			}
			if succeeded[cleanPath] {
				// Already fetched (e.g. as a modified file or earlier import);
				// skip probing alternative extensions for this import group.
				resolved = true
				continue
			}
			if attempted[cleanPath] {
				continue
			}
			attempted[cleanPath] = true

			content, status, err := f.fetchFileAtRef(ctx, token, owner, repo, headSHA, cleanPath, nonRegularPaths)
			if status == contextFetchAbortAll {
				if err != nil {
					log.Printf("github context related fetch aborted repo=%s/%s: %s",
						sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(err.Error()))
				}
				return result
			}
			if status != contextFetchOK {
				continue
			}
			masked := maskGitHubContextContent(content)
			runes := utf8.RuneCountInString(masked)
			if runes > maxReviewContextFileChars ||
				totalBytes+len(masked) > f.cfg.MaxTotalBytes ||
				contextRunes+runes > maxReviewContextTotalChars {
				resolved = true
				continue
			}
			result.ContextFiles = append(result.ContextFiles, ReviewContentItem{
				Path:    cleanPath,
				Content: masked,
			})
			succeeded[cleanPath] = true
			totalFiles++
			totalBytes += len(masked)
			contextRunes += runes
			resolved = true
		}
	}

	if ctx.Err() != nil || totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes ||
		len(result.ContextFiles) >= maxReviewContextFiles || contextRunes >= maxReviewContextTotalChars {
		return result
	}

	// Go same-package sibling files via GitHub Contents directory listing.
	goDirs := collectModifiedGoDirs(result.FullFiles, modifiedPaths)
	for i, dir := range goDirs {
		if i >= githubContextMaxDirLookups || ctx.Err() != nil ||
			totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes ||
			len(result.ContextFiles) >= maxReviewContextFiles || contextRunes >= maxReviewContextTotalChars {
			break
		}
		siblings, status, err := f.listGoSiblingFiles(ctx, token, owner, repo, headSHA, dir)
		if status == contextFetchAbortAll {
			if err != nil {
				log.Printf("github context dir listing aborted repo=%s/%s: %s",
					sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(err.Error()))
			}
			return result
		}
		if status != contextFetchOK {
			if err != nil {
				log.Printf("github context dir skip repo=%s/%s dir=%s: %s",
					sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(dir), sanitizeForLog(err.Error()))
			}
			continue
		}
		for _, siblingPath := range siblings {
			if ctx.Err() != nil || totalFiles >= f.cfg.MaxFiles || totalBytes >= f.cfg.MaxTotalBytes ||
				len(result.ContextFiles) >= maxReviewContextFiles || contextRunes >= maxReviewContextTotalChars {
				break
			}
			if attempted[siblingPath] || nonRegularPaths[siblingPath] {
				continue
			}
			attempted[siblingPath] = true

			content, fStatus, fErr := f.fetchFileAtRef(ctx, token, owner, repo, headSHA, siblingPath, nonRegularPaths)
			if fStatus == contextFetchAbortAll {
				if fErr != nil {
					log.Printf("github context sibling fetch aborted repo=%s/%s: %s",
						sanitizeForLog(owner), sanitizeForLog(repo), sanitizeForLog(fErr.Error()))
				}
				return result
			}
			if fStatus != contextFetchOK {
				continue
			}
			masked := maskGitHubContextContent(content)
			runes := utf8.RuneCountInString(masked)
			if runes > maxReviewContextFileChars ||
				totalBytes+len(masked) > f.cfg.MaxTotalBytes ||
				contextRunes+runes > maxReviewContextTotalChars {
				continue
			}
			result.ContextFiles = append(result.ContextFiles, ReviewContentItem{
				Path:    siblingPath,
				Content: masked,
			})
			succeeded[siblingPath] = true
			totalFiles++
			totalBytes += len(masked)
			contextRunes += runes
		}
	}

	return result
}

func validateGitHubContextTarget(owner, repo, headSHA string) (string, string, string, bool) {
	parsedOwner, parsedRepo, ok := parseGitHubFullName(strings.TrimSpace(owner) + "/" + strings.TrimSpace(repo))
	if !ok {
		return "", "", "", false
	}
	sha := strings.ToLower(strings.TrimSpace(headSHA))
	if !hexSHAPattern.MatchString(sha) {
		return "", "", "", false
	}
	return parsedOwner, parsedRepo, sha, true
}

func (f *githubContextFetcher) newRequest(ctx context.Context, endpoint, token string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAppAPIVersion)
	req.Header.Set("User-Agent", githubAppUserAgent)
	return req, nil
}

func isGitHubContextRateLimited(status int, header http.Header) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status == http.StatusForbidden && strings.TrimSpace(header.Get("X-RateLimit-Remaining")) == "0" {
		return true
	}
	return false
}

func (f *githubContextFetcher) verifyPRHeadSHA(ctx context.Context, token, owner, repo string, prNumber int, expectedSHA string) (bool, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d",
		f.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber)
	req, err := f.newRequest(ctx, endpoint, token)
	if err != nil {
		return false, errors.New("failed to construct pull metadata request")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, errGitHubContextRedirectBlocked) {
			return false, errGitHubContextRedirectBlocked
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, errors.New("pull metadata request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false, fmt.Errorf("pull metadata returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, githubContextMaxPRMetaBytes+1))
	if err != nil {
		return false, errors.New("failed to read pull metadata response")
	}
	if int64(len(body)) > githubContextMaxPRMetaBytes {
		return false, errors.New("pull metadata response exceeded size limit")
	}
	var parsed struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, errors.New("failed to decode pull metadata response")
	}
	headSHA := strings.ToLower(strings.TrimSpace(parsed.Head.SHA))
	if !hexSHAPattern.MatchString(headSHA) {
		return false, errors.New("pull metadata missing valid head SHA")
	}
	return headSHA == expectedSHA, nil
}

func (f *githubContextFetcher) fetchPRModifiedPaths(ctx context.Context, token, owner, repo string, prNumber int) ([]string, error) {
	var paths []string
	eligible := 0
	for page := 1; page <= githubContextMaxPRFilePages; page++ {
		if ctx.Err() != nil {
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, ctx.Err()
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/files?per_page=%d&page=%d",
			f.apiBase, url.PathEscape(owner), url.PathEscape(repo), prNumber, githubContextPRFilesPageSize, page)
		req, err := f.newRequest(ctx, endpoint, token)
		if err != nil {
			return nil, errors.New("failed to construct pull files request")
		}
		resp, err := f.client.Do(req)
		if err != nil {
			if errors.Is(err, errGitHubContextRedirectBlocked) {
				return nil, errGitHubContextRedirectBlocked
			}
			if ctx.Err() != nil {
				if len(paths) > 0 {
					return paths, nil
				}
				return nil, ctx.Err()
			}
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, errors.New("pull files request failed")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, githubContextMaxPRFilesBytes+1))
		statusCode := resp.StatusCode
		resp.Body.Close()

		if statusCode != http.StatusOK {
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, fmt.Errorf("pull files returned status %d", statusCode)
		}
		if readErr != nil {
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, errors.New("failed to read pull files response")
		}
		if int64(len(body)) > githubContextMaxPRFilesBytes {
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, errors.New("pull files response exceeded size limit")
		}
		var entries []struct {
			Filename string `json:"filename"`
			Status   string `json:"status"`
		}
		if err := json.Unmarshal(body, &entries); err != nil {
			if len(paths) > 0 {
				return paths, nil
			}
			return nil, errors.New("failed to decode pull files response")
		}
		for _, entry := range entries {
			if strings.EqualFold(strings.TrimSpace(entry.Status), "removed") {
				continue
			}
			filename := strings.TrimSpace(entry.Filename)
			if filename == "" {
				continue
			}
			paths = append(paths, filename)
			if clean, ok := normalizeGitHubContextPath(filename); ok && !shouldSkipContextPath(clean, false) {
				eligible++
			}
		}
		if eligible >= f.cfg.MaxFiles || len(entries) < githubContextPRFilesPageSize {
			break
		}
	}
	return paths, nil
}

// extractDiffSymlinkPaths scans unified diff headers for Git symlink mode
// 120000 or submodule mode 160000 so symlink entries are rejected even when
// the Git Trees API is unavailable.
func extractDiffSymlinkPaths(diff string) map[string]bool {
	out := make(map[string]bool)
	var currentPath string
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			_, newPath, ok := splitDiffGitPaths(line)
			if ok {
				currentPath = newPath
			} else {
				currentPath = ""
			}
			continue
		}
		if currentPath == "" {
			continue
		}
		if strings.HasPrefix(line, "new file mode 120000") ||
			strings.HasPrefix(line, "new mode 120000") ||
			strings.HasPrefix(line, "old mode 120000") ||
			strings.HasPrefix(line, "new file mode 160000") ||
			strings.HasPrefix(line, "new mode 160000") ||
			(strings.HasPrefix(line, "index ") && (strings.HasSuffix(strings.TrimSpace(line), " 120000") || strings.HasSuffix(strings.TrimSpace(line), " 160000"))) {
			out[currentPath] = true
		}
	}
	return out
}

// fetchTreeNonRegularPaths queries the Git Trees API at the pinned headSHA and
// returns every path whose mode is a symlink (120000), submodule (160000), or
// non-blob entry so fetchFileAtRef refuses to fetch dereferenced symlinks.
func (f *githubContextFetcher) fetchTreeNonRegularPaths(
	ctx context.Context,
	token, owner, repo, headSHA string,
) (map[string]bool, githubContextFetchStatus, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1",
		f.apiBase, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(headSHA))
	req, err := f.newRequest(ctx, endpoint, token)
	if err != nil {
		return nil, contextFetchSkipFile, nil
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, errGitHubContextRedirectBlocked) {
			return nil, contextFetchAbortAll, errGitHubContextRedirectBlocked
		}
		if ctx.Err() != nil {
			return nil, contextFetchAbortAll, ctx.Err()
		}
		return nil, contextFetchSkipFile, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || isGitHubContextRateLimited(resp.StatusCode, resp.Header) {
			return nil, contextFetchAbortAll, fmt.Errorf("git tree api returned status %d", resp.StatusCode)
		}
		return nil, contextFetchSkipFile, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, githubContextMaxTreeBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, contextFetchAbortAll, ctx.Err()
		}
		return nil, contextFetchSkipFile, nil
	}
	if int64(len(body)) > githubContextMaxTreeBytes {
		return nil, contextFetchSkipFile, nil
	}
	var parsed struct {
		Tree []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Type string `json:"type"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, contextFetchSkipFile, nil
	}
	nonRegular := make(map[string]bool)
	for _, entry := range parsed.Tree {
		if entry.Mode == "120000" || entry.Mode == "160000" || (entry.Type != "" && entry.Type != "blob") {
			if clean, ok := normalizeGitHubContextPath(entry.Path); ok {
				nonRegular[clean] = true
			}
		}
	}
	return nonRegular, contextFetchOK, nil
}

type githubContentsFileResponse struct {
	Type     string `json:"type"`
	Encoding string `json:"encoding"`
	Size     int    `json:"size"`
	Path     string `json:"path"`
	Target   string `json:"target"`
	Content  string `json:"content"`
}

func (f *githubContextFetcher) fetchFileAtRef(
	ctx context.Context,
	token, owner, repo, headSHA, cleanPath string,
	nonRegularPaths map[string]bool,
) (string, githubContextFetchStatus, error) {
	if !isValidContextRepoPath(cleanPath) {
		return "", contextFetchSkipFile, errors.New("invalid file path")
	}
	if nonRegularPaths[cleanPath] {
		return "", contextFetchSkipFile, errors.New("path is a symlink or non-regular git entry")
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s",
		f.apiBase, url.PathEscape(owner), url.PathEscape(repo), escapeRawPath(cleanPath), url.QueryEscape(headSHA))
	req, err := f.newRequest(ctx, endpoint, token)
	if err != nil {
		return "", contextFetchSkipFile, errors.New("failed to construct contents request")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, errGitHubContextRedirectBlocked) {
			return "", contextFetchAbortAll, errGitHubContextRedirectBlocked
		}
		if ctx.Err() != nil {
			return "", contextFetchAbortAll, ctx.Err()
		}
		return "", contextFetchSkipFile, errors.New("contents request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || isGitHubContextRateLimited(resp.StatusCode, resp.Header) {
			return "", contextFetchAbortAll, fmt.Errorf("contents api returned status %d", resp.StatusCode)
		}
		return "", contextFetchSkipFile, fmt.Errorf("contents api returned status %d", resp.StatusCode)
	}

	responseLimit := int64(f.cfg.MaxFileBytes)*2 + githubContextAPIResponseOverhead
	body, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", contextFetchAbortAll, ctx.Err()
		}
		return "", contextFetchSkipFile, errors.New("failed to read contents response")
	}
	if int64(len(body)) > responseLimit {
		return "", contextFetchSkipFile, errors.New("contents response exceeded size limit")
	}

	var parsed githubContentsFileResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", contextFetchSkipFile, errors.New("failed to decode contents response")
	}
	if parsed.Type != "file" || strings.TrimSpace(parsed.Target) != "" {
		return "", contextFetchSkipFile, errors.New("contents entry is not a regular file")
	}
	if respPath := strings.TrimSpace(parsed.Path); respPath != "" && respPath != cleanPath {
		return "", contextFetchSkipFile, errors.New("contents response path did not match requested path")
	}
	if parsed.Size < 0 || parsed.Size > f.cfg.MaxFileBytes {
		return "", contextFetchSkipFile, errors.New("contents file exceeds max_file_bytes")
	}
	if !strings.EqualFold(strings.TrimSpace(parsed.Encoding), "base64") {
		return "", contextFetchSkipFile, errors.New("unsupported contents encoding")
	}

	decoded, err := decodeGitHubBase64Content(parsed.Content, f.cfg.MaxFileBytes)
	if err != nil {
		return "", contextFetchSkipFile, err
	}
	if len(decoded) == 0 || bytes.IndexByte(decoded, 0) >= 0 || !utf8.Valid(decoded) {
		return "", contextFetchSkipFile, errors.New("contents file is empty or binary")
	}
	return string(decoded), contextFetchOK, nil
}

func decodeGitHubBase64Content(raw string, maxBytes int) ([]byte, error) {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, raw)
	if cleaned == "" {
		return nil, errors.New("empty base64 content")
	}
	if base64.StdEncoding.DecodedLen(len(cleaned)) > maxBytes+4 {
		return nil, errors.New("decoded content exceeds max_file_bytes")
	}
	decoded, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, errors.New("failed to decode base64 content")
		}
	}
	if len(decoded) > maxBytes {
		return nil, errors.New("decoded content exceeds max_file_bytes")
	}
	return decoded, nil
}

func (f *githubContextFetcher) listGoSiblingFiles(
	ctx context.Context,
	token, owner, repo, headSHA, dir string,
) ([]string, githubContextFetchStatus, error) {
	var endpoint string
	if dir == "." || dir == "" {
		endpoint = fmt.Sprintf("%s/repos/%s/%s/contents?ref=%s",
			f.apiBase, url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(headSHA))
	} else {
		cleanDir, ok := normalizeGitHubContextPath(dir)
		if !ok {
			return nil, contextFetchSkipFile, errors.New("invalid directory path")
		}
		endpoint = fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s",
			f.apiBase, url.PathEscape(owner), url.PathEscape(repo), escapeRawPath(cleanDir), url.QueryEscape(headSHA))
	}

	req, err := f.newRequest(ctx, endpoint, token)
	if err != nil {
		return nil, contextFetchSkipFile, errors.New("failed to construct directory listing request")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, errGitHubContextRedirectBlocked) {
			return nil, contextFetchAbortAll, errGitHubContextRedirectBlocked
		}
		if ctx.Err() != nil {
			return nil, contextFetchAbortAll, ctx.Err()
		}
		return nil, contextFetchSkipFile, errors.New("directory listing request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || isGitHubContextRateLimited(resp.StatusCode, resp.Header) {
			return nil, contextFetchAbortAll, fmt.Errorf("directory listing returned status %d", resp.StatusCode)
		}
		return nil, contextFetchSkipFile, fmt.Errorf("directory listing returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, githubContextMaxDirListingBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, contextFetchAbortAll, ctx.Err()
		}
		return nil, contextFetchSkipFile, errors.New("failed to read directory listing response")
	}
	if int64(len(body)) > githubContextMaxDirListingBytes {
		return nil, contextFetchSkipFile, errors.New("directory listing response exceeded size limit")
	}

	var entries []struct {
		Name string `json:"name"`
		Path string `json:"path"`
		Type string `json:"type"`
		Size int    `json:"size"`
	}
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, contextFetchSkipFile, errors.New("failed to decode directory listing response")
	}

	siblings := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Type != "file" || entry.Size <= 0 || entry.Size > f.cfg.MaxFileBytes {
			continue
		}
		cleanPath, ok := normalizeGitHubContextPath(entry.Path)
		if !ok {
			continue
		}
		// Ensure entry stays in the expected directory (never crosses directories).
		entryDir := path.Dir(cleanPath)
		expectedDir := dir
		if expectedDir == "" {
			expectedDir = "."
		}
		if entryDir != expectedDir {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(cleanPath), ".go") {
			continue
		}
		if shouldSkipContextPath(cleanPath, true) {
			continue
		}
		siblings = append(siblings, cleanPath)
	}
	sort.Strings(siblings)
	return siblings, contextFetchOK, nil
}

// normalizeGitHubContextPath strictly validates a repository-relative path,
// rejecting absolute paths, path traversal segments, backslashes, control
// characters, and empty segments.
func normalizeGitHubContextPath(raw string) (string, bool) {
	if raw == "" || hasControlRune(raw) || strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return "", false
	}
	if utf8.RuneCountInString(raw) > maxReviewContentPathChars {
		return "", false
	}
	parts := strings.Split(raw, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return raw, true
}

func isValidContextRepoPath(p string) bool {
	_, ok := normalizeGitHubContextPath(p)
	return ok
}

// resolveRelativeRepoPath safely resolves a relative import path (e.g.
// "./utils", "../shared/auth") against fromFile without ever allowing
// traversal outside the repository root.
func resolveRelativeRepoPath(fromFile, relImport string) (string, bool) {
	if relImport == "" || hasControlRune(relImport) || strings.Contains(relImport, "\\") ||
		strings.HasPrefix(relImport, "/") || strings.ContainsAny(relImport, "?#") {
		return "", false
	}
	var segments []string
	dir := path.Dir(fromFile)
	if dir != "." && dir != "" {
		segments = strings.Split(dir, "/")
	}
	for _, part := range strings.Split(relImport, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(segments) == 0 {
				return "", false
			}
			segments = segments[:len(segments)-1]
		default:
			segments = append(segments, part)
		}
	}
	if len(segments) == 0 {
		return "", false
	}
	resolved := strings.Join(segments, "/")
	return normalizeGitHubContextPath(resolved)
}

var contextSkippedDirs = map[string]bool{
	"vendor":           true,
	"node_modules":     true,
	"third_party":      true,
	"third-party":      true,
	"dist":             true,
	"build":            true,
	"out":              true,
	"target":           true,
	".git":             true,
	".next":            true,
	".nuxt":            true,
	".venv":            true,
	"venv":             true,
	"__pycache__":      true,
	".cache":           true,
	"coverage":         true,
	"bower_components": true,
	"pods":             true,
	".terraform":       true,
}

var contextBinaryExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".ico": true, ".bmp": true, ".pdf": true, ".zip": true, ".tar": true,
	".gz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
	".jar": true, ".war": true, ".exe": true, ".dll": true, ".so": true,
	".dylib": true, ".a": true, ".o": true, ".obj": true, ".wasm": true,
	".class": true, ".pyc": true, ".pyo": true, ".ttf": true, ".otf": true,
	".woff": true, ".woff2": true, ".eot": true, ".mp3": true, ".mp4": true,
	".wav": true, ".avi": true, ".mov": true, ".mkv": true, ".sqlite": true,
	".db": true, ".bin": true, ".dat": true, ".pack": true, ".idx": true,
	".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true,
	".pptx": true,
}

var contextExtraLockfiles = map[string]bool{
	"flake.lock":          true,
	"bun.lock":            true,
	"bun.lockb":           true,
	"mix.lock":            true,
	"podfile.lock":        true,
	"packages.lock.json":  true,
	"uv.lock":             true,
	"pdm.lock":            true,
	"shrinkwrap.json":     true,
	"npm-shrinkwrap.json": true,
}

func isSensitiveContextFilename(base string) bool {
	lower := strings.ToLower(base)
	if lower == ".env" || strings.HasPrefix(lower, ".env.") ||
		lower == ".npmrc" || lower == ".netrc" || lower == "credentials.json" ||
		lower == "id_rsa" || lower == "id_ed25519" || lower == "id_ecdsa" {
		return true
	}
	ext := path.Ext(lower)
	switch ext {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore":
		return true
	}
	return false
}

func isTestContextPath(p string) bool {
	lower := strings.ToLower(p)
	base := path.Base(lower)
	for _, seg := range strings.Split(lower, "/") {
		if seg == "__tests__" || seg == "testdata" {
			return true
		}
	}
	if strings.HasSuffix(base, "_test.go") ||
		strings.HasSuffix(base, "_test.py") ||
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") ||
		strings.HasSuffix(base, "_test.rs") {
		return true
	}
	for _, suffix := range []string{
		".test.ts", ".spec.ts", ".test.tsx", ".spec.tsx",
		".test.js", ".spec.js", ".test.jsx", ".spec.jsx",
		".test.mjs", ".spec.mjs", ".test.cjs", ".spec.cjs",
	} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}

func shouldSkipContextPath(cleanPath string, skipTests bool) bool {
	if !isValidContextRepoPath(cleanPath) {
		return true
	}
	if isLockfilePath(cleanPath) {
		return true
	}
	lower := strings.ToLower(cleanPath)
	base := path.Base(lower)
	if contextExtraLockfiles[base] || isSensitiveContextFilename(base) {
		return true
	}
	parts := strings.Split(lower, "/")
	for _, dir := range parts[:len(parts)-1] {
		if contextSkippedDirs[dir] {
			return true
		}
	}
	for _, suffix := range []string{".min.js", ".min.css", ".bundle.js", ".map", ".pb.go", ".generated.go"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	if contextBinaryExtensions[path.Ext(base)] {
		return true
	}
	if skipTests && isTestContextPath(cleanPath) {
		return true
	}
	return false
}

// Relative import / module extractors for Priority 2 context discovery.
var (
	tsJSImportPattern = regexp.MustCompile(`(?:(?:import|export)\s+(?:[^'"\n;]*?\s+from\s+)?|(?:require|import)\s*\(\s*)['"](\.\.?/[^'"\n]+)['"]`)
	pyFromRelPattern  = regexp.MustCompile(`^\s*from\s+(\.+)([A-Za-z_][A-Za-z0-9_.]*)?\s+import\s+(.+)$`)
	rustModPattern    = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_][A-Za-z0-9_]*)\s*;`)
	rustSuperPattern  = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?use\s+super::([A-Za-z_][A-Za-z0-9_]*)`)
	cssImportPattern  = regexp.MustCompile(`@import\s+(?:url\(\s*)?['"](\.\.?/[^'"\n)]+)['"]`)
)

func collectRelativeImportCandidateGroups(fullFiles []ReviewContentItem) [][]string {
	var groups [][]string
	seenGroupKey := make(map[string]bool)
	addGroup := func(candidates []string) {
		if len(candidates) == 0 {
			return
		}
		key := strings.Join(candidates, "\x00")
		if seenGroupKey[key] {
			return
		}
		seenGroupKey[key] = true
		groups = append(groups, candidates)
	}

	for _, item := range fullFiles {
		ext := strings.ToLower(path.Ext(item.Path))
		addedForFile := 0
		switch ext {
		case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
			for _, g := range extractTSJSImportGroups(item.Path, item.Content) {
				if addedForFile >= githubContextMaxRelatedPerFile {
					break
				}
				addGroup(g)
				addedForFile++
			}
		case ".py":
			for _, g := range extractPythonRelativeImportGroups(item.Path, item.Content) {
				if addedForFile >= githubContextMaxRelatedPerFile {
					break
				}
				addGroup(g)
				addedForFile++
			}
		case ".rs":
			for _, g := range extractRustLocalModuleGroups(item.Path, item.Content) {
				if addedForFile >= githubContextMaxRelatedPerFile {
					break
				}
				addGroup(g)
				addedForFile++
			}
		case ".css":
			for _, g := range extractCSSImportGroups(item.Path, item.Content) {
				if addedForFile >= githubContextMaxRelatedPerFile {
					break
				}
				addGroup(g)
				addedForFile++
			}
		}
	}
	return groups
}

func extractTSJSImportGroups(filePath, content string) [][]string {
	var groups [][]string
	isTS := strings.HasSuffix(strings.ToLower(filePath), ".ts") || strings.HasSuffix(strings.ToLower(filePath), ".tsx")
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		matches := tsJSImportPattern.FindAllStringSubmatch(line, -1)
		for _, m := range matches {
			spec := strings.TrimSpace(m[1])
			resolved, ok := resolveRelativeRepoPath(filePath, spec)
			if !ok {
				continue
			}
			ext := strings.ToLower(path.Ext(resolved))
			switch ext {
			case ".js", ".mjs", ".cjs":
				if isTS {
					// TypeScript NodeNext/ESM projects often import "./foo.js" for "./foo.ts".
					base := strings.TrimSuffix(resolved, path.Ext(resolved))
					groups = append(groups, []string{base + ".ts", base + ".tsx", resolved})
				} else {
					groups = append(groups, []string{resolved})
				}
			case ".ts", ".tsx", ".jsx", ".css", ".json":
				groups = append(groups, []string{resolved})
			default:
				if isTS {
					groups = append(groups, []string{
						resolved + ".ts",
						resolved + ".tsx",
						resolved + "/index.ts",
						resolved + "/index.tsx",
						resolved + ".js",
					})
				} else {
					groups = append(groups, []string{
						resolved + ".js",
						resolved + ".jsx",
						resolved + ".mjs",
						resolved + "/index.js",
						resolved + ".ts",
					})
				}
			}
		}
	}
	return groups
}

func extractPythonRelativeImportGroups(filePath, content string) [][]string {
	var groups [][]string
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		m := pyFromRelPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		dots := len(m[1])
		mod := strings.TrimSpace(m[2])
		imports := strings.TrimSpace(m[3])
		if idx := strings.IndexByte(imports, '#'); idx >= 0 {
			imports = strings.TrimSpace(imports[:idx])
		}

		// Leading dot count: "." means current package dir, ".." means parent, etc.
		var prefixParts []string
		for i := 1; i < dots; i++ {
			prefixParts = append(prefixParts, "..")
		}
		relBase := "."
		if len(prefixParts) > 0 {
			relBase = strings.Join(prefixParts, "/")
		}

		if mod != "" {
			modPath := strings.ReplaceAll(mod, ".", "/")
			rel := modPath
			if relBase != "." {
				rel = relBase + "/" + modPath
			}
			if resolved, ok := resolveRelativeRepoPath(filePath, rel); ok {
				groups = append(groups, []string{resolved + ".py", resolved + "/__init__.py"})
			}
			continue
		}

		// "from . import foo, bar" -> each imported symbol may be a sibling module.
		imports = strings.Trim(imports, "()")
		for _, part := range strings.Split(imports, ",") {
			sym := strings.TrimSpace(part)
			if fields := strings.Fields(sym); len(fields) > 0 {
				sym = fields[0]
			}
			if sym == "" || sym == "*" || !isValidSimpleIdentifier(sym) {
				continue
			}
			rel := sym
			if relBase != "." {
				rel = relBase + "/" + sym
			}
			if resolved, ok := resolveRelativeRepoPath(filePath, rel); ok {
				groups = append(groups, []string{resolved + ".py", resolved + "/__init__.py"})
			}
		}
	}
	return groups
}

func extractRustLocalModuleGroups(filePath, content string) [][]string {
	var groups [][]string
	base := path.Base(filePath)
	isModRoot := base == "lib.rs" || base == "main.rs" || base == "mod.rs"
	stem := strings.TrimSuffix(base, ".rs")

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if m := rustModPattern.FindStringSubmatch(line); m != nil {
			modName := m[1]
			var variants []string
			if isModRoot {
				if p, ok := resolveRelativeRepoPath(filePath, modName+".rs"); ok {
					variants = append(variants, p)
				}
				if p, ok := resolveRelativeRepoPath(filePath, modName+"/mod.rs"); ok {
					variants = append(variants, p)
				}
			} else {
				if p, ok := resolveRelativeRepoPath(filePath, stem+"/"+modName+".rs"); ok {
					variants = append(variants, p)
				}
				if p, ok := resolveRelativeRepoPath(filePath, modName+".rs"); ok {
					variants = append(variants, p)
				}
			}
			if len(variants) > 0 {
				groups = append(groups, variants)
			}
			continue
		}
		if m := rustSuperPattern.FindStringSubmatch(line); m != nil {
			sym := m[1]
			var variants []string
			if p, ok := resolveRelativeRepoPath(filePath, sym+".rs"); ok {
				variants = append(variants, p)
			}
			if p, ok := resolveRelativeRepoPath(filePath, "../"+sym+".rs"); ok {
				variants = append(variants, p)
			}
			if len(variants) > 0 {
				groups = append(groups, variants)
			}
		}
	}
	return groups
}

func extractCSSImportGroups(filePath, content string) [][]string {
	var groups [][]string
	for _, line := range strings.Split(content, "\n") {
		matches := cssImportPattern.FindAllStringSubmatch(line, -1)
		for _, m := range matches {
			spec := strings.TrimSpace(m[1])
			if resolved, ok := resolveRelativeRepoPath(filePath, spec); ok {
				groups = append(groups, []string{resolved})
			}
		}
	}
	return groups
}

func isValidSimpleIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9' && i > 0) || c == '_') {
			return false
		}
	}
	return true
}

func collectModifiedGoDirs(fullFiles []ReviewContentItem, modifiedPaths []string) []string {
	seen := make(map[string]bool)
	var dirs []string
	addPath := func(p string) {
		clean, ok := normalizeGitHubContextPath(p)
		if !ok || !strings.HasSuffix(strings.ToLower(clean), ".go") || shouldSkipContextPath(clean, false) {
			return
		}
		dir := path.Dir(clean)
		if seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	for _, item := range fullFiles {
		addPath(item.Path)
	}
	for _, p := range modifiedPaths {
		addPath(p)
	}
	return dirs
}

// Secret masking for fetched repository context files.
// Applies the same multiline/PEM credential masking used by worker.go
// (maskMultilineCredentials) plus single-line secret assignment and known
// token prefix redaction while preserving every line break.
var (
	contextBearerTokenPattern = regexp.MustCompile(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	contextKnownTokenPattern  = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:live-|test-|proj-)?[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,})\b`)
)

func maskGitHubContextContent(content string) string {
	if content == "" {
		return ""
	}
	masked := maskMultilineCredentials(content)
	masked = maskSingleLineSecretAssignments(masked)
	masked = contextBearerTokenPattern.ReplaceAllString(masked, "${1}[REDACTED]")
	masked = contextKnownTokenPattern.ReplaceAllString(masked, "[REDACTED]")
	return masked
}

func maskSingleLineSecretAssignments(content string) string {
	var b strings.Builder
	b.Grow(len(content))
	pos := 0
	for pos < len(content) {
		loc := sensitiveAssignmentPrefix.FindStringIndex(content[pos:])
		if loc == nil {
			b.WriteString(content[pos:])
			break
		}
		prefixStart := pos + loc[0]
		valueStart := pos + loc[1]
		b.WriteString(content[pos:valueStart])
		if valueStart >= len(content) {
			pos = valueStart
			break
		}
		rest := content[valueStart:]
		// Distinguish "==" comparison from ":=" short assignment.
		trimmedPrefix := strings.TrimRight(content[prefixStart:valueStart], " \t")
		if rest[0] == '=' {
			if strings.HasSuffix(trimmedPrefix, "=") {
				// Comparison operator ("==" / "==="), not an assignment.
				b.WriteByte('=')
				pos = valueStart + 1
				continue
			}
			if strings.HasSuffix(trimmedPrefix, ":") {
				// Go ":=" short assignment: consume "=" and following spaces/tabs.
				adv := 1
				for adv < len(rest) && (rest[adv] == ' ' || rest[adv] == '\t') {
					adv++
				}
				b.WriteString(rest[:adv])
				valueStart += adv
				if valueStart >= len(content) {
					pos = valueStart
					break
				}
				rest = content[valueStart:]
			}
		}
		if (rest[0] == '"' || rest[0] == '\'' || rest[0] == '`') &&
			!strings.HasPrefix(rest, `"""`) && !strings.HasPrefix(rest, "'''") {
			quote := rest[:1]
			innerStart := valueStart + 1
			lineEnd := strings.IndexAny(content[innerStart:], "\r\n")
			searchEnd := len(content)
			if lineEnd >= 0 {
				searchEnd = innerStart + lineEnd
			}
			end := indexUnescaped(content[:searchEnd], innerStart, quote)
			if end >= 0 {
				inner := content[innerStart:end]
				b.WriteString(quote)
				if inner != "" && inner != "[REDACTED]" {
					b.WriteString("[REDACTED]")
				} else {
					b.WriteString(inner)
				}
				b.WriteString(quote)
				pos = end + 1
				continue
			}
		}
		// Unquoted single-line scalar value (e.g. YAML "password: hunter2" or
		// INI/env "API_KEY=rawsecret"): mask up to whitespace/delimiter/comment.
		if rest[0] != '\r' && rest[0] != '\n' && rest[0] != '#' && !strings.HasPrefix(rest, "//") {
			// Handle "Authorization: <scheme> <credential>" by preserving scheme.
			if strings.Contains(strings.ToLower(content[prefixStart:valueStart]), "authorization") {
				if schemeEnd := matchAuthSchemePrefix(rest); schemeEnd > 0 {
					b.WriteString(rest[:schemeEnd])
					valueStart += schemeEnd
					rest = content[valueStart:]
				}
			}
			if strings.HasPrefix(rest, "[REDACTED]") {
				b.WriteString("[REDACTED]")
				pos = valueStart + len("[REDACTED]")
				continue
			}
			tokEnd := scanUnquotedScalarEnd(rest)
			if tokEnd > 0 {
				tok := rest[:tokEnd]
				if shouldMaskUnquotedScalar(tok) {
					b.WriteString("[REDACTED]")
					pos = valueStart + tokEnd
					continue
				}
				b.WriteString(tok)
				pos = valueStart + tokEnd
				continue
			}
		}
		pos = valueStart
	}
	return b.String()
}

func matchAuthSchemePrefix(s string) int {
	lower := strings.ToLower(s)
	for _, scheme := range []string{"bearer", "basic", "token", "digest", "negotiate", "oauth"} {
		if strings.HasPrefix(lower, scheme) && len(s) > len(scheme) && (s[len(scheme)] == ' ' || s[len(scheme)] == '\t') {
			i := len(scheme)
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			return i
		}
	}
	return 0
}

func scanUnquotedScalarEnd(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' ||
			c == ',' || c == ';' || c == ')' || c == ']' || c == '}' || c == '#' {
			return i
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			return i
		}
	}
	return len(s)
}

func shouldMaskUnquotedScalar(tok string) bool {
	if tok == "" || tok == "[REDACTED]" || strings.HasPrefix(tok, "$") || strings.Contains(tok, "(") {
		return false
	}
	switch strings.ToLower(tok) {
	case "true", "false", "null", "nil", "none", "undefined", "-", "[]", "{}",
		"string", "str", "number", "int", "int32", "int64", "uint", "uint32", "uint64",
		"float", "float32", "float64", "bool", "boolean", "any", "unknown", "never",
		"void", "object", "bytes", "[]byte", "error":
		return false
	}
	if isIdentifierPropertyChain(tok) {
		return false
	}
	return true
}

func isIdentifierPropertyChain(tok string) bool {
	if !strings.Contains(tok, ".") || strings.HasPrefix(tok, "eyJ") {
		return false
	}
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 || len(part) > 32 {
			return false
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
			isDigit := c >= '0' && c <= '9'
			if i == 0 && !isLetter {
				return false
			}
			if !isLetter && !isDigit {
				return false
			}
		}
	}
	return true
}

// sanitizeWebhookContextFiles validates, deduplicates, masks, and bounds a
// slice of ReviewContentItem so it always satisfies validateReviewContextFiles.
func sanitizeWebhookContextFiles(items []ReviewContentItem) []ReviewContentItem {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]ReviewContentItem, 0, min(len(items), maxReviewContextFiles))
	totalRunes := 0
	for _, item := range items {
		if len(out) >= maxReviewContextFiles {
			break
		}
		cleanPath, ok := normalizeGitHubContextPath(item.Path)
		if !ok || seen[cleanPath] {
			continue
		}
		masked := maskGitHubContextContent(item.Content)
		runes := utf8.RuneCountInString(masked)
		if runes > maxReviewContextFileChars {
			continue
		}
		if totalRunes+runes > maxReviewContextTotalChars {
			continue
		}
		seen[cleanPath] = true
		out = append(out, ReviewContentItem{Path: cleanPath, Content: masked})
		totalRunes += runes
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
