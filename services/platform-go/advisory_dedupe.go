package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultOSVQueryURL            = "https://api.osv.dev/v1/query"
	osvAdvisoryURLPrefix          = "https://osv.dev/vulnerability/"
	maxDedupeBodyBytes      int64 = 32 << 10 // 32 KiB metadata-only
	maxOSVResponseBytes     int64 = 2 << 20  // 2 MiB bounded read
	osvHTTPTimeout                = 15 * time.Second
	maxDedupeMatches              = 20
	maxDedupeKeywords             = 20
	defaultDedupeRateLimit        = 60
	defaultDedupeRateWindow       = time.Hour
)

var (
	dedupePackageRe = regexp.MustCompile(`^[A-Za-z0-9._/@:+-]{1,200}$`)
	dedupeVersionRe = regexp.MustCompile(`^[A-Za-z0-9._+:~-]{1,64}$`)
	dedupeCWERe     = regexp.MustCompile(`^CWE-[0-9]{1,5}$`)
	dedupeTokenRe   = regexp.MustCompile(`[a-z0-9]{3,}`)
	dedupeStopwords = map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "via": true, "from": true,
		"that": true, "this": true, "into": true, "when": true, "without": true,
		"allows": true, "allow": true, "could": true, "may": true, "can": true,
		"vulnerability": true, "issue": true, "bug": true, "error": true, "code": true,
		"function": true, "handler": true, "file": true, "line": true, "input": true,
		"user": true, "data": true, "request": true, "response": true, "version": true,
		"before": true, "after": true, "through": true, "plugin": true, "package": true,
	}
	// Mirrors the expanded OSV ecosystem support from PR #233 plus WordPress.
	supportedDedupeEcosystems = map[string]string{
		"npm":       "npm",
		"pypi":      "PyPI",
		"go":        "Go",
		"crates.io": "crates.io",
		"cargo":     "crates.io",
		"rust":      "crates.io",
		"maven":     "Maven",
		"packagist": "Packagist",
		"composer":  "Packagist",
		"php":       "Packagist",
		"nuget":     "NuGet",
		"rubygems":  "RubyGems",
		"wordpress": "WordPress",
	}
)

type advisoryDedupeRequest struct {
	Ecosystem       string   `json:"ecosystem"`
	Package         string   `json:"package"`
	Version         string   `json:"version,omitempty"`
	FindingTitle    string   `json:"finding_title"`
	FindingCategory string   `json:"finding_category,omitempty"`
	CWE             string   `json:"cwe,omitempty"`
	Keywords        []string `json:"keywords,omitempty"`
}

type advisoryDedupeMatch struct {
	ID             string   `json:"id"`
	Aliases        []string `json:"aliases"`
	Summary        string   `json:"summary"`
	AdvisoryURL    string   `json:"advisory_url"`
	CWEIDs         []string `json:"cwe_ids,omitempty"`
	MatchedSignals []string `json:"matched_signals"`
	Score          float64  `json:"score"`
}

type advisoryDedupeResult struct {
	ReadOnly        bool                  `json:"read_only"`
	Source          string                `json:"source"`
	Ecosystem       string                `json:"ecosystem"`
	Package         string                `json:"package"`
	Version         string                `json:"version,omitempty"`
	AdvisoriesFound int                   `json:"advisories_checked"`
	LikelyDuplicate bool                  `json:"likely_duplicate"`
	Confidence      string                `json:"confidence"`
	Matches         []advisoryDedupeMatch `json:"matches"`
	Note            string                `json:"note"`
	RateLimit       openRateStatus        `json:"rate_limit"`
	CheckedAt       string                `json:"checked_at"`
}

type osvQueryPayload struct {
	Version string          `json:"version,omitempty"`
	Package osvQueryPackage `json:"package"`
}

type osvQueryPackage struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
}

type osvQueryResponse struct {
	Vulns []osvVulnRecord `json:"vulns"`
}

type osvVulnRecord struct {
	ID               string         `json:"id"`
	Summary          string         `json:"summary"`
	Details          string         `json:"details"`
	Aliases          []string       `json:"aliases"`
	DatabaseSpecific map[string]any `json:"database_specific"`
}

type advisoryDedupeService struct {
	audits      *auditService
	osvQueryURL string
	httpClient  *http.Client
	limiter     *ipRateLimiter
	allowlist   *ipAllowlist
	now         func() time.Time
}

func newAdvisoryDedupeService(audits *auditService) *advisoryDedupeService {
	queryURL := defaultOSVQueryURL
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_OSV_QUERY_URL")); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && (parsed.Scheme == "https" || (parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost"))) {
			queryURL = raw
		}
	}
	limit := defaultDedupeRateLimit
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_DEDUPE_RATE_LIMIT")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= 10000 {
			limit = parsed
		}
	}
	return &advisoryDedupeService{
		audits:      audits,
		osvQueryURL: queryURL,
		httpClient: &http.Client{
			Timeout: osvHTTPTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("redirects are not allowed on OSV queries")
			},
		},
		limiter:   newIPRateLimiter(limit, defaultDedupeRateWindow),
		allowlist: openRateAllowlistFromEnv(),
		now:       func() time.Time { return time.Now().UTC() },
	}
}

func decodeAdvisoryDedupeRequest(w http.ResponseWriter, r *http.Request) (advisoryDedupeRequest, string, error) {
	var req advisoryDedupeRequest
	if r.ContentLength > maxDedupeBodyBytes {
		return req, "", &http.MaxBytesError{Limit: maxDedupeBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxDedupeBodyBytes))
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, "", err
	}
	if err := rejectTrailingJSON(dec.Buffered(), body); err != nil {
		return req, "", err
	}
	ecoKey := strings.ToLower(strings.TrimSpace(req.Ecosystem))
	canonicalEco, ok := supportedDedupeEcosystems[ecoKey]
	if !ok {
		return req, "", errors.New("ecosystem must be one of npm, PyPI, Go, crates.io, Maven, Packagist, NuGet, RubyGems, or WordPress")
	}
	req.Package = strings.TrimSpace(req.Package)
	if !dedupePackageRe.MatchString(req.Package) || strings.Contains(req.Package, "..") {
		return req, "", errors.New("package must be a valid package or plugin identifier")
	}
	req.Version = strings.TrimSpace(req.Version)
	if req.Version != "" && !dedupeVersionRe.MatchString(req.Version) {
		return req, "", errors.New("version contains disallowed characters")
	}
	req.FindingTitle = strings.TrimSpace(req.FindingTitle)
	if req.FindingTitle == "" || utf8.RuneCountInString(req.FindingTitle) > 300 {
		return req, "", errors.New("finding_title must be between 1 and 300 characters")
	}
	req.CWE = strings.ToUpper(strings.TrimSpace(req.CWE))
	if req.CWE != "" && !dedupeCWERe.MatchString(req.CWE) {
		return req, "", errors.New("cwe must match CWE-<digits>")
	}
	if len(req.Keywords) > maxDedupeKeywords {
		return req, "", fmt.Errorf("keywords must contain at most %d items", maxDedupeKeywords)
	}
	cleanedKW := make([]string, 0, len(req.Keywords))
	for _, kw := range req.Keywords {
		trimmed := strings.TrimSpace(kw)
		if trimmed == "" {
			continue
		}
		if utf8.RuneCountInString(trimmed) > 64 {
			return req, "", errors.New("keyword exceeds maximum length of 64 characters")
		}
		cleanedKW = append(cleanedKW, trimmed)
	}
	req.Keywords = cleanedKW
	return req, canonicalEco, nil
}

func (s *advisoryDedupeService) checkRateLimit(w http.ResponseWriter, r *http.Request, rateKey string) (openRateStatus, bool) {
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
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "advisory dedupe rate limit exceeded")
		return status, false
	}
	return status, true
}

func (s *advisoryDedupeService) queryOSV(ctx context.Context, ecosystem, pkg, version string) ([]osvVulnRecord, error) {
	qVersion := version
	if ecosystem == "Go" {
		qVersion = strings.TrimPrefix(qVersion, "v")
	}
	payload, err := json.Marshal(osvQueryPayload{
		Version: qVersion,
		Package: osvQueryPackage{
			Name:      pkg,
			Ecosystem: ecosystem,
		},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.osvQueryURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "veriforge-dedupe/1.0")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOSVResponseBytes+1))
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(bodyBytes)) > maxOSVResponseBytes {
		return nil, errors.New("OSV response exceeded maximum size")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OSV API returned HTTP %d", resp.StatusCode)
	}
	var parsed osvQueryResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, err
	}
	return parsed.Vulns, nil
}

func extractOSVCWEs(rec osvVulnRecord) []string {
	if rec.DatabaseSpecific == nil {
		return nil
	}
	raw, ok := rec.DatabaseSpecific["cwe_ids"]
	if !ok {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		str, ok := it.(string)
		if !ok {
			continue
		}
		norm := strings.ToUpper(strings.TrimSpace(str))
		if dedupeCWERe.MatchString(norm) && !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return out
}

func tokenizeForDedupe(text string) map[string]bool {
	tokens := dedupeTokenRe.FindAllString(strings.ToLower(text), -1)
	set := make(map[string]bool, len(tokens))
	for _, tok := range tokens {
		if !dedupeStopwords[tok] {
			set[tok] = true
		}
	}
	return set
}

func scoreAdvisoryMatch(req advisoryDedupeRequest, rec osvVulnRecord) (advisoryDedupeMatch, bool) {
	queryParts := []string{req.FindingTitle}
	queryParts = append(queryParts, req.Keywords...)
	queryTokens := tokenizeForDedupe(strings.Join(queryParts, " "))

	advText := strings.TrimSpace(rec.Summary + " " + truncateUTF8Runes(rec.Details, 1200, ""))
	advTokens := tokenizeForDedupe(advText)
	cweIDs := extractOSVCWEs(rec)

	var signals []string
	score := 0.0

	// 1. Version-scoped OSV hit already implies the package/version has a known advisory.
	if req.Version != "" {
		score += 0.25
		signals = append(signals, "affected_version_match")
	}

	// 2. Exact CWE match is a strong duplicate signal.
	if req.CWE != "" {
		for _, c := range cweIDs {
			if c == req.CWE {
				score += 0.45
				signals = append(signals, "cwe_match:"+c)
				break
			}
		}
	}

	// 3. Token overlap between finding title/keywords and advisory summary/details.
	var shared []string
	for tok := range queryTokens {
		if advTokens[tok] {
			shared = append(shared, tok)
		}
	}
	sort.Strings(shared)
	if len(shared) > 0 && len(queryTokens) > 0 {
		ratio := float64(len(shared)) / float64(len(queryTokens))
		tokenBoost := math.Min(0.55, ratio*0.65)
		score += tokenBoost
		limit := len(shared)
		if limit > 5 {
			limit = 5
		}
		signals = append(signals, "keyword_overlap:"+strings.Join(shared[:limit], ","))
	}

	if score > 1.0 {
		score = 1.0
	}
	score = math.Round(score*100) / 100
	if score < 0.25 || len(signals) == 0 {
		return advisoryDedupeMatch{}, false
	}

	aliases := make([]string, 0, len(rec.Aliases))
	for _, a := range rec.Aliases {
		trimmed := strings.TrimSpace(a)
		if trimmed != "" {
			aliases = append(aliases, trimmed)
		}
	}
	summary := truncateUTF8Runes(redactSecretsInText(strings.TrimSpace(rec.Summary)), 240, "...")
	if summary == "" {
		summary = truncateUTF8Runes(redactSecretsInText(strings.TrimSpace(rec.Details)), 240, "...")
	}
	return advisoryDedupeMatch{
		ID:             rec.ID,
		Aliases:        aliases,
		Summary:        summary,
		AdvisoryURL:    osvAdvisoryURLPrefix + url.PathEscape(rec.ID),
		CWEIDs:         cweIDs,
		MatchedSignals: signals,
		Score:          score,
	}, true
}

func (s *advisoryDedupeService) dedupeHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.audits == nil {
			writeError(w, http.StatusServiceUnavailable, "dedupe_unavailable", "advisory dedupe service is unavailable")
			return
		}
		actor, ok := s.audits.authenticateAuditRequest(w, r)
		if !ok {
			return
		}
		req, canonicalEco, err := decodeAdvisoryDedupeRequest(w, r)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				r.Body = http.NoBody
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "dedupe request exceeds 32 KiB limit")
				return
			}
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_dedupe_request", redactSecretsInText(err.Error()))
			return
		}

		rateStatus, allowed := s.checkRateLimit(w, r, "dedupe:"+actor.rateKey)
		if !allowed {
			return
		}

		// Build OSV queries. For WordPress plugins, check Packagist under
		// wpackagist-plugin/<slug> and the direct slug (if vendor/pkg supplied).
		type osvTarget struct{ eco, pkg string }
		var targets []osvTarget
		if canonicalEco == "WordPress" {
			if strings.Contains(req.Package, "/") {
				targets = append(targets, osvTarget{eco: "Packagist", pkg: req.Package})
			} else {
				targets = append(targets, osvTarget{eco: "Packagist", pkg: "wpackagist-plugin/" + req.Package})
			}
		} else {
			targets = append(targets, osvTarget{eco: canonicalEco, pkg: req.Package})
		}

		seenVuln := make(map[string]bool)
		var allVulns []osvVulnRecord
		for _, target := range targets {
			vulns, qerr := s.queryOSV(r.Context(), target.eco, target.pkg, req.Version)
			if qerr != nil {
				log.Printf("veriforge platform: OSV advisory dedupe query failed (%s/%s): %s",
					sanitizeForLog(target.eco), sanitizeForLog(target.pkg), sanitizeForLog(qerr.Error()))
				writeError(w, http.StatusServiceUnavailable, "osv_unavailable", "OSV.dev advisory lookup failed; cannot rule out duplicates")
				return
			}
			for _, v := range vulns {
				if v.ID == "" || seenVuln[v.ID] {
					continue
				}
				seenVuln[v.ID] = true
				allVulns = append(allVulns, v)
			}
		}

		matches := make([]advisoryDedupeMatch, 0)
		for _, v := range allVulns {
			if m, matched := scoreAdvisoryMatch(req, v); matched {
				matches = append(matches, m)
			}
		}
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].Score != matches[j].Score {
				return matches[i].Score > matches[j].Score
			}
			return matches[i].ID < matches[j].ID
		})
		if len(matches) > maxDedupeMatches {
			matches = matches[:maxDedupeMatches]
		}

		confidence := "none"
		likelyDup := false
		if len(matches) > 0 {
			top := matches[0].Score
			switch {
			case top >= 0.70:
				confidence = "high"
				likelyDup = true
			case top >= 0.45:
				confidence = "medium"
				likelyDup = true
			default:
				confidence = "low"
			}
		}

		writeJSON(w, http.StatusOK, advisoryDedupeResult{
			ReadOnly:        true,
			Source:          "osv.dev",
			Ecosystem:       canonicalEco,
			Package:         req.Package,
			Version:         req.Version,
			AdvisoriesFound: len(allVulns),
			LikelyDuplicate: likelyDup,
			Confidence:      confidence,
			Matches:         matches,
			Note:            "Read-only public advisory check via OSV.dev. Absence of matches does not guarantee novelty; check vendor security advisories and program-specific disclosure logs before submitting.",
			RateLimit:       rateStatus,
			CheckedAt:       s.now().UTC().Format(time.RFC3339),
		})
	}
}
