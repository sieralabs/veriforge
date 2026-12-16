package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	maxCodingBodyBytes            int64 = 2 << 20 // 2 MiB
	maxCodingMessageChars               = 8000
	maxCodingHistoryItems               = 20
	maxCodingHistoryItemChars           = 8000
	maxCodingHistoryTotalChars          = 40000
	maxCodingFiles                      = 50
	maxCodingFileChars                  = 100000
	maxCodingTotalChars                 = 400000
	maxCodingPathChars                  = 512
	maxCodingContextFiles               = 12
	maxCodingContextTotalChars          = 120000
	maxCodingReplyChars                 = 8000
	maxCodingPlanSteps                  = 8
	maxCodingPlanStepChars              = 500
	maxCodingOutputFiles                = 8
	maxCodingOutputFileChars            = 60000
	maxCodingOutputTotalChars           = 200000
	maxCodingAIResponseBytes      int64 = 1 << 20   // 1 MiB
	maxCodingSandboxResponseBytes int64 = 256 << 10 // 256 KiB
	maxCodingRetainedJobs               = 64
	codingJobRetentionTTL               = 15 * time.Minute
	codingAIHeadroom                    = 30 * time.Second
	codingJobQueueHeadroom              = 30 * time.Second
	maxCodingJobTimeout                 = 20 * time.Minute
	codingSandboxHTTPTimeout            = 60 * time.Second
	codingTurnConcurrency               = 2
	codingRunConcurrency                = 2
	codingJobPrefix                     = "code-"
)

var (
	codingJobIDPattern       = regexp.MustCompile(`^code-[0-9a-f]{32}$`)
	codingPathAllowedPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	codingTokenPattern       = regexp.MustCompile(`[a-z0-9]+`)
	codingSymbolDefPattern   = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:async\s+)?(?:func(?:\s*\([^)]*\))?\s+|def\s+|class\s+|function\s+|const\s+)([A-Za-z_][A-Za-z0-9_]*)`)
	codingDiscoveryStopwords = map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "this": true, "that": true,
		"from": true, "have": true, "into": true, "add": true, "fix": true, "make": true,
		"use": true, "using": true, "change": true, "update": true, "code": true, "file": true,
		"files": true, "please": true, "want": true, "need": true, "can": true, "could": true,
		"would": true, "should": true, "will": true, "not": true, "but": true, "are": true,
		"was": true, "were": true, "been": true, "has": true, "had": true, "does": true,
		"did": true, "let": true, "var": true, "return": true, "true": true, "false": true,
		"null": true, "none": true, "undefined": true, "def": true, "func": true, "class": true,
		"function": true, "export": true, "const": true, "import": true, "when": true, "where": true,
		"what": true, "which": true, "then": true, "than": true, "also": true, "just": true,
		"only": true, "some": true, "more": true, "here": true, "there": true, "about": true,
		"your": true, "our": true, "their": true, "each": true, "every": true, "all": true,
	}
	codingTestMentionTokens = map[string]bool{
		"test": true, "tests": true, "testing": true, "spec": true, "specs": true,
		"unittest": true, "pytest": true, "vitest": true, "jest": true,
	}
)

type codingFileInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (f *codingFileInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		Path    *string `json:"path"`
		Content *string `json:"content"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if raw.Path == nil || raw.Content == nil {
		return errors.New("file item must include path and content")
	}
	f.Path = *raw.Path
	f.Content = *raw.Content
	return nil
}

type codingHistoryInput struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (h *codingHistoryInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		Role    *string `json:"role"`
		Content *string `json:"content"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if raw.Role == nil || raw.Content == nil {
		return errors.New("history item must include role and content")
	}
	h.Role = *raw.Role
	h.Content = *raw.Content
	return nil
}

type codingTurnRequest struct {
	Message string               `json:"message"`
	Files   []codingFileInput    `json:"files"`
	History []codingHistoryInput `json:"history"`
}

type codingRunRequest struct {
	Language   string            `json:"language"`
	Entrypoint string            `json:"entrypoint"`
	Files      []codingFileInput `json:"files"`
}

type codingDiscoveredFile struct {
	Path   string  `json:"path"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

type codingProposedWrite struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Action  string `json:"action"`
}

type codingRunProposal struct {
	Language   string `json:"language"`
	Entrypoint string `json:"entrypoint"`
}

type codingTurnSubmitResponse struct {
	JobID     string         `json:"job_id"`
	Status    JobState       `json:"status"`
	RateLimit openRateStatus `json:"rate_limit"`
}

type codingTurnPendingResponse struct {
	JobID     string         `json:"job_id"`
	Status    JobState       `json:"status"`
	RateLimit openRateStatus `json:"rate_limit"`
}

type codingTurnCompletedResponse struct {
	JobID           string                 `json:"job_id"`
	Status          JobState               `json:"status"`
	Reply           string                 `json:"reply"`
	Plan            []string               `json:"plan"`
	DiscoveredFiles []codingDiscoveredFile `json:"discovered_files"`
	Files           []codingProposedWrite  `json:"files"`
	Run             *codingRunProposal     `json:"run"`
	Model           string                 `json:"model"`
	ModelStatus     string                 `json:"model_status"`
	RateLimit       openRateStatus         `json:"rate_limit"`
}

type codingTurnFailedResponse struct {
	JobID     string         `json:"job_id"`
	Status    JobState       `json:"status"`
	Error     ErrorDetail    `json:"error"`
	RateLimit openRateStatus `json:"rate_limit"`
}

type codingRunResponse struct {
	ExitCode   *int           `json:"exit_code"`
	Stdout     string         `json:"stdout"`
	Stderr     string         `json:"stderr"`
	DurationMS int            `json:"duration_ms"`
	TimedOut   bool           `json:"timed_out"`
	Truncated  bool           `json:"truncated"`
	RateLimit  openRateStatus `json:"rate_limit"`
}

type codingTurnJob struct {
	id              string
	status          JobState
	createdAt       time.Time
	completedAt     time.Time
	reply           string
	plan            []string
	discoveredFiles []codingDiscoveredFile
	files           []codingProposedWrite
	run             *codingRunProposal
	model           string
	modelStatus     string
	errDetail       *ErrorDetail
}

type codingAIRequest struct {
	Message      string               `json:"message"`
	History      []codingHistoryInput `json:"history"`
	ContextFiles []codingFileInput    `json:"context_files"`
	AllPaths     []string             `json:"all_paths"`
}

type codingAIResponse struct {
	Reply       *string            `json:"reply"`
	Plan        []string           `json:"plan"`
	Files       []codingFileInput  `json:"files"`
	Run         *codingRunProposal `json:"run"`
	Model       *string            `json:"model"`
	ModelStatus *string            `json:"model_status"`
}

type sandboxRunnerResponse struct {
	ExitCode   *int   `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS int    `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
}

type codingAgentService struct {
	openReviews   *openReviewService
	aiCodeURL     string
	aiClient      *http.Client
	sandboxSocket string
	sandboxClient *http.Client
	turnSlots     chan struct{}
	runSlots      chan struct{}
	jobTimeout    time.Duration
	now           func() time.Time

	mu   sync.Mutex
	jobs map[string]*codingTurnJob
}

func aiCodeURLFromEnv() string {
	if explicit := strings.TrimSpace(os.Getenv("VERIFORGE_AI_CODE_URL")); explicit != "" {
		return explicit
	}
	base := strings.TrimRight(strings.TrimSpace(aiAnalyzeURLFromEnv()), "/")
	if strings.HasSuffix(base, "/v1/analyze") {
		return strings.TrimSuffix(base, "/v1/analyze") + "/v1/code"
	}
	return base + "/v1/code"
}

func newCodingHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("redirects are not allowed")
		},
	}
}

func newCodingSandboxClient(socketPath string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("redirects are not allowed")
		},
	}
}

// codingProviderTimeoutFromEnv parses a provider-timeout env value using the
// same ASCII-float grammar and clamp as worker.go's providerTimeoutFromEnv,
// explicitly rejecting NaN before converting to time.Duration.
func codingProviderTimeoutFromEnv(name string) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" || strings.ContainsAny(raw, "xX") {
		return 0
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(seconds > 0) || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return providerTimeoutFromEnv(name)
}

// derivedCodingTimeouts derives the HTTP client timeout and outer coding job
// context timeout from VERIFORGE_AI_MODEL_TIMEOUT_SECONDS,
// VERIFORGE_AI_FALLBACK_MODEL_NAME, and
// VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS so a primary timeout followed by
// a fallback attempt is not cut off mid-flight.
//
// Even when fallback env vars are unset, the default budgets primary + fallback
// (300s + 300s + headroom) so an AI container with a configured fallback is not
// prematurely aborted. When VERIFORGE_AI_FALLBACK_MODEL_NAME is set and
// VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS is valid, that explicit fallback
// timeout is used (otherwise the fallback inherits primary, mirroring
// build_fallback_adapter_from_env in model_adapter.py). Both timeouts are
// capped at maxCodingJobTimeout (20m).
func derivedCodingTimeouts() (aiHTTPTimeout, jobTimeout time.Duration) {
	primary := defaultAIProviderTimeout
	if d := codingProviderTimeoutFromEnv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS"); d > 0 {
		primary = d
	}
	fallback := primary
	if strings.TrimSpace(os.Getenv("VERIFORGE_AI_FALLBACK_MODEL_NAME")) != "" {
		if d := codingProviderTimeoutFromEnv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS"); d > 0 {
			fallback = d
		}
	}
	aiHTTPTimeout = primary + fallback + codingAIHeadroom
	if aiHTTPTimeout > maxCodingJobTimeout {
		aiHTTPTimeout = maxCodingJobTimeout
	}
	jobTimeout = aiHTTPTimeout + codingJobQueueHeadroom
	if jobTimeout > maxCodingJobTimeout {
		jobTimeout = maxCodingJobTimeout
	}
	return aiHTTPTimeout, jobTimeout
}

func newCodingAgentService(openReviews *openReviewService) *codingAgentService {
	socketPath := strings.TrimSpace(os.Getenv("VERIFORGE_CODING_SANDBOX_SOCKET"))
	var sandboxClient *http.Client
	if socketPath != "" {
		sandboxClient = newCodingSandboxClient(socketPath, codingSandboxHTTPTimeout)
	}
	aiHTTPTimeout, jobTimeout := derivedCodingTimeouts()
	return &codingAgentService{
		openReviews:   openReviews,
		aiCodeURL:     aiCodeURLFromEnv(),
		aiClient:      newCodingHTTPClient(aiHTTPTimeout),
		sandboxSocket: socketPath,
		sandboxClient: sandboxClient,
		turnSlots:     make(chan struct{}, codingTurnConcurrency),
		runSlots:      make(chan struct{}, codingRunConcurrency),
		jobTimeout:    jobTimeout,
		now:           func() time.Time { return time.Now().UTC() },
		jobs:          make(map[string]*codingTurnJob),
	}
}

func isSecretLikeCodingPath(p string) bool {
	base := strings.ToLower(path.Base(p))
	if base == ".env" {
		return true
	}
	if strings.HasPrefix(base, ".env.") && base != ".env.example" {
		return true
	}
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".p12") {
		return true
	}
	if strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") || strings.HasPrefix(base, "credentials") {
		return true
	}
	if strings.Contains(base, "secret") {
		return true
	}
	return false
}

func validateCodingPath(p, field string) error {
	if p == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if utf8.RuneCountInString(p) > maxCodingPathChars {
		return fmt.Errorf("%s must be at most %d characters", field, maxCodingPathChars)
	}
	if strings.Contains(p, "\\") {
		return fmt.Errorf("%s must use forward slashes", field)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("%s must be a relative path", field)
	}
	if strings.HasSuffix(p, "/") {
		return fmt.Errorf("%s must not end with a slash", field)
	}
	if strings.HasPrefix(p, "./") {
		return fmt.Errorf("%s must not start with ./", field)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters", field)
		}
	}
	if !codingPathAllowedPattern.MatchString(p) {
		return fmt.Errorf("%s may contain only letters, digits, '.', '_', '-', and '/'", field)
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("%s must not contain empty, '.', or '..' segments", field)
		}
	}
	if isSecretLikeCodingPath(p) {
		return fmt.Errorf("%s rejected by secret-filename policy (.env/.pem/.key/.p12/id_rsa/id_ed25519/credentials/*secret*)", field)
	}
	return nil
}

func validCodingRunExtension(language, entrypoint string) bool {
	switch language {
	case "python":
		return strings.HasSuffix(entrypoint, ".py")
	case "node":
		return strings.HasSuffix(entrypoint, ".js") || strings.HasSuffix(entrypoint, ".mjs")
	default:
		return false
	}
}

func validateCodingFiles(files []codingFileInput, requireNonEmpty bool) (map[string]bool, error) {
	if requireNonEmpty && len(files) == 0 {
		return nil, errors.New("files must contain at least one file")
	}
	if len(files) > maxCodingFiles {
		return nil, fmt.Errorf("files must contain at most %d items", maxCodingFiles)
	}
	seen := make(map[string]bool, len(files))
	totalChars := 0
	for _, item := range files {
		if err := validateCodingPath(item.Path, "file path"); err != nil {
			return nil, err
		}
		if seen[item.Path] {
			return nil, fmt.Errorf("duplicate file path %q", item.Path)
		}
		seen[item.Path] = true
		if strings.ContainsRune(item.Content, '\x00') {
			return nil, errors.New("file content must not contain NUL bytes")
		}
		chars := utf8.RuneCountInString(item.Content)
		if chars > maxCodingFileChars {
			return nil, fmt.Errorf("file content exceeds %d characters", maxCodingFileChars)
		}
		totalChars += chars
		if totalChars > maxCodingTotalChars {
			return nil, fmt.Errorf("total file content exceeds %d characters", maxCodingTotalChars)
		}
	}
	return seen, nil
}

func decodeCodingTurnRequest(w http.ResponseWriter, r *http.Request) (codingTurnRequest, error) {
	var req codingTurnRequest
	if r.ContentLength > maxCodingBodyBytes {
		return req, &http.MaxBytesError{Limit: maxCodingBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxCodingBodyBytes))
	var wire struct {
		Message *string               `json:"message"`
		Files   *[]codingFileInput    `json:"files"`
		History *[]codingHistoryInput `json:"history"`
	}
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return req, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return req, err
	}
	if wire.Message == nil {
		return req, errors.New("message is required")
	}
	req.Message = *wire.Message
	if wire.Files != nil {
		if *wire.Files == nil {
			return req, errors.New("files must be an array")
		}
		req.Files = *wire.Files
	} else {
		req.Files = []codingFileInput{}
	}
	if wire.History != nil {
		if *wire.History == nil {
			return req, errors.New("history must be an array")
		}
		req.History = *wire.History
	} else {
		req.History = []codingHistoryInput{}
	}
	if err := validateCodingTurnRequest(req); err != nil {
		return req, err
	}
	return req, nil
}

func validateCodingTurnRequest(req codingTurnRequest) error {
	if strings.TrimSpace(req.Message) == "" {
		return errors.New("message must not be empty")
	}
	if strings.ContainsRune(req.Message, '\x00') {
		return errors.New("message must not contain NUL bytes")
	}
	if utf8.RuneCountInString(req.Message) > maxCodingMessageChars {
		return fmt.Errorf("message must be at most %d characters", maxCodingMessageChars)
	}
	if len(req.History) > maxCodingHistoryItems {
		return fmt.Errorf("history must contain at most %d items", maxCodingHistoryItems)
	}
	totalHistory := 0
	for _, item := range req.History {
		if item.Role != "user" && item.Role != "assistant" {
			return errors.New("history role must be 'user' or 'assistant'")
		}
		if strings.TrimSpace(item.Content) == "" {
			return errors.New("history content must not be empty")
		}
		if strings.ContainsRune(item.Content, '\x00') {
			return errors.New("history content must not contain NUL bytes")
		}
		chars := utf8.RuneCountInString(item.Content)
		if chars > maxCodingHistoryItemChars {
			return fmt.Errorf("history entry must be at most %d characters", maxCodingHistoryItemChars)
		}
		totalHistory += chars
		if totalHistory > maxCodingHistoryTotalChars {
			return fmt.Errorf("history total must be at most %d characters", maxCodingHistoryTotalChars)
		}
	}
	_, err := validateCodingFiles(req.Files, false)
	return err
}

func decodeCodingRunRequest(w http.ResponseWriter, r *http.Request) (codingRunRequest, error) {
	var req codingRunRequest
	if r.ContentLength > maxCodingBodyBytes {
		return req, &http.MaxBytesError{Limit: maxCodingBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxCodingBodyBytes))
	var wire struct {
		Language   *string            `json:"language"`
		Entrypoint *string            `json:"entrypoint"`
		Files      *[]codingFileInput `json:"files"`
	}
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return req, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return req, err
	}
	if wire.Language == nil || wire.Entrypoint == nil || wire.Files == nil || *wire.Files == nil {
		return req, errors.New("language, entrypoint, and files are required")
	}
	req.Language = *wire.Language
	req.Entrypoint = *wire.Entrypoint
	req.Files = *wire.Files
	if err := validateCodingRunRequest(req); err != nil {
		return req, err
	}
	return req, nil
}

func validateCodingRunRequest(req codingRunRequest) error {
	if req.Language != "python" && req.Language != "node" {
		return errors.New("language must be 'python' or 'node'")
	}
	if err := validateCodingPath(req.Entrypoint, "entrypoint"); err != nil {
		return err
	}
	if !validCodingRunExtension(req.Language, req.Entrypoint) {
		return errors.New("entrypoint extension does not match language")
	}
	seen, err := validateCodingFiles(req.Files, true)
	if err != nil {
		return err
	}
	if !seen[req.Entrypoint] {
		return errors.New("entrypoint must be present in files")
	}
	return nil
}

func extractDiscoveryQueryTokens(message string, history []codingHistoryInput) ([]string, bool) {
	combined := message
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			combined = message + " " + history[i].Content
			break
		}
	}
	rawTokens := codingTokenPattern.FindAllString(strings.ToLower(combined), -1)
	mentionsTest := false
	seen := make(map[string]bool)
	tokens := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		if codingTestMentionTokens[tok] {
			mentionsTest = true
		}
		if len(tok) < 3 || codingDiscoveryStopwords[tok] {
			continue
		}
		if !seen[tok] {
			seen[tok] = true
			tokens = append(tokens, tok)
		}
	}
	sort.Strings(tokens)
	return tokens, mentionsTest
}

func isEntrypointBasename(p string) bool {
	base := strings.ToLower(path.Base(p))
	return strings.HasPrefix(base, "main.") ||
		strings.HasPrefix(base, "index.") ||
		strings.HasPrefix(base, "app.")
}

func isTestFilePath(p string) bool {
	lower := strings.ToLower(p)
	base := path.Base(lower)
	if strings.HasPrefix(base, "test_") ||
		strings.Contains(base, "_test.") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") {
		return true
	}
	for _, seg := range strings.Split(lower, "/") {
		if seg == "test" || seg == "tests" || seg == "__tests__" {
			return true
		}
	}
	return false
}

func roundScore(score float64) float64 {
	return math.Round(score*100) / 100
}

func formatTokenSummary(tokens []string) string {
	if len(tokens) > 3 {
		tokens = tokens[:3]
	}
	return strings.Join(tokens, ", ")
}

type scoredCodingFile struct {
	file         codingFileInput
	score        float64
	reason       string
	isEntrypoint bool
	charCount    int
}

func discoverCodingContext(
	message string,
	history []codingHistoryInput,
	files []codingFileInput,
) ([]codingFileInput, []codingDiscoveredFile) {
	if len(files) == 0 {
		return []codingFileInput{}, []codingDiscoveredFile{}
	}
	queryTokens, mentionsTest := extractDiscoveryQueryTokens(message, history)
	querySet := make(map[string]bool, len(queryTokens))
	for _, tok := range queryTokens {
		querySet[tok] = true
	}

	scored := make([]scoredCodingFile, 0, len(files))
	anyTokenMatch := false

	for _, file := range files {
		score := 0.0
		pathTokens := codingTokenPattern.FindAllString(strings.ToLower(file.Path), -1)
		pathTokenSet := make(map[string]bool, len(pathTokens))
		for _, pt := range pathTokens {
			pathTokenSet[pt] = true
		}

		pathMatches := make([]string, 0)
		for _, qt := range queryTokens {
			if pathTokenSet[qt] {
				score += 10.0
				pathMatches = append(pathMatches, qt)
			} else if len(qt) >= 4 {
				for _, pt := range pathTokens {
					if strings.Contains(pt, qt) {
						score += 4.0
						pathMatches = append(pathMatches, qt)
						break
					}
				}
			}
		}

		symbolMatched := make(map[string]bool)
		for _, line := range strings.Split(file.Content, "\n") {
			match := codingSymbolDefPattern.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			identLower := strings.ToLower(match[1])
			if querySet[identLower] {
				symbolMatched[identLower] = true
			}
			for _, part := range codingTokenPattern.FindAllString(identLower, -1) {
				if querySet[part] {
					symbolMatched[part] = true
				}
			}
		}
		symbolMatches := make([]string, 0, len(symbolMatched))
		for tok := range symbolMatched {
			score += 6.0
			symbolMatches = append(symbolMatches, tok)
		}
		sort.Strings(symbolMatches)

		contentCounts := make(map[string]int)
		if len(querySet) > 0 {
			for _, ct := range codingTokenPattern.FindAllString(strings.ToLower(file.Content), -1) {
				if querySet[ct] && contentCounts[ct] < 5 {
					contentCounts[ct]++
				}
			}
		}
		mentionMatches := make([]string, 0, len(contentCounts))
		for tok, count := range contentCounts {
			score += float64(count)
			mentionMatches = append(mentionMatches, tok)
		}
		sort.Strings(mentionMatches)

		hasTokenHit := len(pathMatches) > 0 || len(symbolMatches) > 0 || len(mentionMatches) > 0
		entry := isEntrypointBasename(file.Path)
		if entry {
			score += 2.0
		}
		if isTestFilePath(file.Path) && !mentionsTest {
			score = score*0.5 - 1.0
		}

		reasonParts := make([]string, 0, 3)
		if len(pathMatches) > 0 {
			reasonParts = append(reasonParts, "path match: "+formatTokenSummary(pathMatches))
		}
		if len(symbolMatches) > 0 {
			reasonParts = append(reasonParts, "symbol: "+formatTokenSummary(symbolMatches))
		}
		if len(mentionMatches) > 0 {
			reasonParts = append(reasonParts, "mentions: "+formatTokenSummary(mentionMatches))
		}
		if len(reasonParts) == 0 && entry {
			reasonParts = append(reasonParts, "entrypoint")
		}
		reason := strings.Join(reasonParts, "; ")
		if reason == "" {
			reason = "fallback context"
		}

		rounded := roundScore(score)
		if hasTokenHit && rounded > 0 {
			anyTokenMatch = true
		}
		scored = append(scored, scoredCodingFile{
			file:         file,
			score:        rounded,
			reason:       reason,
			isEntrypoint: entry,
			charCount:    utf8.RuneCountInString(file.Content),
		})
	}

	if anyTokenMatch {
		sort.Slice(scored, func(i, j int) bool {
			if scored[i].score != scored[j].score {
				return scored[i].score > scored[j].score
			}
			return scored[i].file.Path < scored[j].file.Path
		})
	} else {
		sort.Slice(scored, func(i, j int) bool {
			if scored[i].isEntrypoint != scored[j].isEntrypoint {
				return scored[i].isEntrypoint
			}
			if scored[i].charCount != scored[j].charCount {
				return scored[i].charCount < scored[j].charCount
			}
			return scored[i].file.Path < scored[j].file.Path
		})
	}

	selectedFiles := make([]codingFileInput, 0, min(len(scored), maxCodingContextFiles))
	discovered := make([]codingDiscoveredFile, 0, min(len(scored), maxCodingContextFiles))
	totalChars := 0
	for _, item := range scored {
		if anyTokenMatch && item.score <= 0 {
			break
		}
		if len(selectedFiles) >= maxCodingContextFiles {
			break
		}
		if totalChars+item.charCount > maxCodingContextTotalChars {
			continue
		}
		totalChars += item.charCount
		selectedFiles = append(selectedFiles, item.file)
		reason := item.reason
		if !anyTokenMatch {
			if item.isEntrypoint {
				reason = "entrypoint"
			} else {
				reason = "fallback context"
			}
		}
		discovered = append(discovered, codingDiscoveredFile{
			Path:   item.file.Path,
			Score:  item.score,
			Reason: reason,
		})
	}
	return selectedFiles, discovered
}

func generateCodingJobID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return codingJobPrefix + hex.EncodeToString(buf[:]), nil
}

func isTerminalCodingState(state JobState) bool {
	return state == StateCompleted || state == StateFailed
}

func (s *codingAgentService) pruneLocked(now time.Time) {
	for id, job := range s.jobs {
		if isTerminalCodingState(job.status) && !job.completedAt.IsZero() && now.Sub(job.completedAt) >= codingJobRetentionTTL {
			delete(s.jobs, id)
		}
	}
}

func (s *codingAgentService) evictOldestTerminalLocked() bool {
	var oldestID string
	var oldestTime time.Time
	for id, job := range s.jobs {
		if !isTerminalCodingState(job.status) {
			continue
		}
		ts := job.completedAt
		if ts.IsZero() {
			ts = job.createdAt
		}
		if oldestID == "" || ts.Before(oldestTime) || (ts.Equal(oldestTime) && id < oldestID) {
			oldestID = id
			oldestTime = ts
		}
	}
	if oldestID == "" {
		return false
	}
	delete(s.jobs, oldestID)
	return true
}

func (s *codingAgentService) enqueueJob(job *codingTurnJob) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	for len(s.jobs) >= maxCodingRetainedJobs {
		if !s.evictOldestTerminalLocked() {
			return false
		}
	}
	s.jobs[job.id] = job
	return true
}

func (s *codingAgentService) setJobRunning(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.jobs[id]; ok {
		job.status = StateRunning
	}
}

func (s *codingAgentService) finishJobSuccess(
	id string,
	reply string,
	plan []string,
	discovered []codingDiscoveredFile,
	writes []codingProposedWrite,
	run *codingRunProposal,
	model string,
	modelStatus string,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.jobs[id]; ok {
		job.status = StateCompleted
		job.completedAt = s.now()
		job.reply = reply
		job.plan = plan
		job.discoveredFiles = discovered
		job.files = writes
		job.run = run
		job.model = model
		job.modelStatus = modelStatus
		job.errDetail = nil
	}
}

func (s *codingAgentService) finishJobFailure(id, code, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.jobs[id]; ok {
		job.status = StateFailed
		job.completedAt = s.now()
		job.reply = ""
		job.plan = nil
		job.discoveredFiles = nil
		job.files = nil
		job.run = nil
		job.model = ""
		job.modelStatus = ""
		job.errDetail = &ErrorDetail{Code: code, Message: message}
	}
}

func (s *codingAgentService) snapshotJob(id string) (*codingTurnJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	job, ok := s.jobs[id]
	if !ok {
		return nil, false
	}
	copied := *job
	if job.plan != nil {
		copied.plan = append([]string(nil), job.plan...)
	}
	if job.discoveredFiles != nil {
		copied.discoveredFiles = append([]codingDiscoveredFile(nil), job.discoveredFiles...)
	}
	if job.files != nil {
		copied.files = append([]codingProposedWrite(nil), job.files...)
	}
	if job.run != nil {
		runCopy := *job.run
		copied.run = &runCopy
	}
	if job.errDetail != nil {
		errCopy := *job.errDetail
		copied.errDetail = &errCopy
	}
	return &copied, true
}

func (s *codingAgentService) executeTurnJob(jobID string, req codingTurnRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), s.jobTimeout)
	defer cancel()

	select {
	case s.turnSlots <- struct{}{}:
		defer func() { <-s.turnSlots }()
	case <-ctx.Done():
		s.finishJobFailure(jobID, "coding_timeout", "coding turn timed out while waiting in queue")
		return
	}

	s.setJobRunning(jobID)

	contextFiles, discovered := discoverCodingContext(req.Message, req.History, req.Files)
	allPaths := make([]string, 0, len(req.Files))
	originalPaths := make(map[string]bool, len(req.Files))
	for _, f := range req.Files {
		allPaths = append(allPaths, f.Path)
		originalPaths[f.Path] = true
	}

	aiReq := codingAIRequest{
		Message:      req.Message,
		History:      req.History,
		ContextFiles: contextFiles,
		AllPaths:     allPaths,
	}
	resp, errCode, errMsg := s.callAICode(ctx, aiReq)
	if errCode != "" {
		s.finishJobFailure(jobID, errCode, errMsg)
		return
	}

	reply, plan, writes, runProp, modelName, modelStatus, err := validateCodingAIResponse(resp, originalPaths)
	if err != nil {
		log.Printf("veriforge platform: coding job %s rejected invalid model output: %s", sanitizeForLog(jobID), sanitizeForLog(err.Error()))
		s.finishJobFailure(jobID, "invalid_model_output", "coding model returned an invalid response")
		return
	}

	s.finishJobSuccess(jobID, reply, plan, discovered, writes, runProp, modelName, modelStatus)
}

func extractAIErrorCode(body []byte) string {
	var flat struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &flat); err == nil && flat.Error != "" {
		return flat.Error
	}
	var nested struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &nested); err == nil && nested.Error.Code != "" {
		return nested.Error.Code
	}
	return ""
}

func (s *codingAgentService) callAICode(ctx context.Context, payload codingAIRequest) (codingAIResponse, string, string) {
	var out codingAIResponse
	encoded, err := json.Marshal(payload)
	if err != nil {
		return out, "internal_error", "could not encode coding request"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.aiCodeURL, bytes.NewReader(encoded))
	if err != nil {
		return out, "model_unavailable", "AI service coding URL is invalid"
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := s.aiClient.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return out, "model_timeout", "coding model request timed out"
		}
		return out, "model_unavailable", "AI service could not be reached"
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCodingAIResponseBytes+1))
	if err != nil {
		return out, "model_error", "failed to read AI service response"
	}
	if int64(len(raw)) > maxCodingAIResponseBytes {
		return out, "invalid_model_output", "AI service response exceeded maximum size"
	}

	if resp.StatusCode != http.StatusOK {
		upstreamCode := extractAIErrorCode(raw)
		switch resp.StatusCode {
		case http.StatusServiceUnavailable:
			return out, "model_unavailable", "no coding model is configured or the AI service is unavailable"
		case http.StatusGatewayTimeout:
			return out, "model_timeout", "coding model request timed out"
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			return out, "invalid_coding_request", "AI service rejected the coding request"
		default:
			if upstreamCode == "invalid_model_output" {
				return out, "invalid_model_output", "coding model returned an invalid response"
			}
			if upstreamCode == "model_timeout" {
				return out, "model_timeout", "coding model request timed out"
			}
			if upstreamCode == "model_unavailable" {
				return out, "model_unavailable", "no coding model is configured"
			}
			return out, "model_error", "coding model request failed"
		}
	}

	reader := bytes.NewReader(raw)
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, "invalid_model_output", "AI service returned invalid JSON"
	}
	if err := rejectTrailingJSON(dec.Buffered(), reader); err != nil {
		return out, "invalid_model_output", "AI service returned trailing JSON"
	}
	return out, "", ""
}

func validateCodingAIResponse(
	resp codingAIResponse,
	originalPaths map[string]bool,
) (string, []string, []codingProposedWrite, *codingRunProposal, string, string, error) {
	if resp.Reply == nil {
		return "", nil, nil, nil, "", "", errors.New("missing reply")
	}
	reply := strings.TrimSpace(*resp.Reply)
	if reply == "" || strings.ContainsRune(*resp.Reply, '\x00') || utf8.RuneCountInString(*resp.Reply) > maxCodingReplyChars {
		return "", nil, nil, nil, "", "", errors.New("invalid reply")
	}
	if len(resp.Plan) < 1 || len(resp.Plan) > maxCodingPlanSteps {
		return "", nil, nil, nil, "", "", errors.New("plan must contain 1 to 8 steps")
	}
	plan := make([]string, 0, len(resp.Plan))
	for _, step := range resp.Plan {
		trimmed := strings.TrimSpace(step)
		if trimmed == "" || strings.ContainsRune(step, '\x00') || utf8.RuneCountInString(step) > maxCodingPlanStepChars {
			return "", nil, nil, nil, "", "", errors.New("invalid plan step")
		}
		plan = append(plan, trimmed)
	}
	if len(resp.Files) > maxCodingOutputFiles {
		return "", nil, nil, nil, "", "", errors.New("too many proposed files")
	}
	writes := make([]codingProposedWrite, 0, len(resp.Files))
	seen := make(map[string]bool, len(resp.Files))
	totalChars := 0
	for _, item := range resp.Files {
		if err := validateCodingPath(item.Path, "proposed file path"); err != nil {
			return "", nil, nil, nil, "", "", err
		}
		if seen[item.Path] {
			return "", nil, nil, nil, "", "", errors.New("duplicate proposed file path")
		}
		seen[item.Path] = true
		if strings.ContainsRune(item.Content, '\x00') {
			return "", nil, nil, nil, "", "", errors.New("proposed file contains NUL bytes")
		}
		if strings.Contains(item.Content, "[REDACTED]") {
			return "", nil, nil, nil, "", "", errors.New("proposed file contains [REDACTED] marker")
		}
		chars := utf8.RuneCountInString(item.Content)
		if chars > maxCodingOutputFileChars {
			return "", nil, nil, nil, "", "", errors.New("proposed file exceeds character cap")
		}
		totalChars += chars
		if totalChars > maxCodingOutputTotalChars {
			return "", nil, nil, nil, "", "", errors.New("proposed files exceed total character cap")
		}
		action := "create"
		if originalPaths[item.Path] {
			action = "update"
		}
		writes = append(writes, codingProposedWrite{
			Path:    item.Path,
			Content: item.Content,
			Action:  action,
		})
	}

	var runProp *codingRunProposal
	if resp.Run != nil {
		if resp.Run.Language != "python" && resp.Run.Language != "node" {
			return "", nil, nil, nil, "", "", errors.New("invalid run language")
		}
		if err := validateCodingPath(resp.Run.Entrypoint, "run entrypoint"); err != nil {
			return "", nil, nil, nil, "", "", err
		}
		if !originalPaths[resp.Run.Entrypoint] && !seen[resp.Run.Entrypoint] {
			return "", nil, nil, nil, "", "", errors.New("run entrypoint not present after writes")
		}
		if !validCodingRunExtension(resp.Run.Language, resp.Run.Entrypoint) {
			return "", nil, nil, nil, "", "", errors.New("run entrypoint extension mismatch")
		}
		copyRun := *resp.Run
		runProp = &copyRun
	}

	modelName := ""
	if resp.Model != nil {
		modelName = strings.TrimSpace(*resp.Model)
	}
	modelStatus := "completed"
	if resp.ModelStatus != nil && strings.TrimSpace(*resp.ModelStatus) != "" {
		modelStatus = strings.TrimSpace(*resp.ModelStatus)
	}
	return reply, plan, writes, runProp, modelName, modelStatus, nil
}

func (s *codingAgentService) submitTurnHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		untrusted := hasUntrustedForwardedHeaders(r, trustForwarded)
		allowed, rate, retryAfter, charge := s.openReviews.admissionRate(ip, loopbackProxy, untrusted)
		setRateHeaders(w, rate)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "open coding rate limit exceeded for this IP")
			return
		}

		req, err := decodeCodingTurnRequest(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "coding turn body exceeds the 2 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_coding_turn", err.Error())
			return
		}

		jobID, err := generateCodingJobID()
		if err != nil {
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			writeError(w, http.StatusInternalServerError, "coding_unavailable", "could not allocate coding turn id")
			return
		}

		job := &codingTurnJob{
			id:        jobID,
			status:    StateQueued,
			createdAt: s.now(),
		}
		if !s.enqueueJob(job) {
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			writeError(w, http.StatusServiceUnavailable, "coding_capacity_exceeded", "coding queue is full; retry shortly")
			return
		}

		go s.executeTurnJob(jobID, req)

		w.Header().Set("Location", "/v1/open/coding/turns/"+jobID)
		writeJSON(w, http.StatusAccepted, codingTurnSubmitResponse{
			JobID:     jobID,
			Status:    StateQueued,
			RateLimit: rate,
		})
	}
}

func (s *codingAgentService) getTurnHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		jobID := r.PathValue("job_id")
		if !codingJobIDPattern.MatchString(jobID) {
			writeError(w, http.StatusNotFound, "job_not_found", "coding job not found")
			return
		}
		job, ok := s.snapshotJob(jobID)
		if !ok {
			writeError(w, http.StatusNotFound, "job_not_found", "coding job not found")
			return
		}

		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		rate := s.openReviews.statusRate(ip, loopbackProxy, hasUntrustedForwardedHeaders(r, trustForwarded))
		setRateHeaders(w, rate)

		switch job.status {
		case StateCompleted:
			writes := job.files
			if writes == nil {
				writes = []codingProposedWrite{}
			}
			discovered := job.discoveredFiles
			if discovered == nil {
				discovered = []codingDiscoveredFile{}
			}
			plan := job.plan
			if plan == nil {
				plan = []string{}
			}
			writeJSON(w, http.StatusOK, codingTurnCompletedResponse{
				JobID:           job.id,
				Status:          StateCompleted,
				Reply:           job.reply,
				Plan:            plan,
				DiscoveredFiles: discovered,
				Files:           writes,
				Run:             job.run,
				Model:           job.model,
				ModelStatus:     job.modelStatus,
				RateLimit:       rate,
			})
		case StateFailed:
			errDetail := ErrorDetail{Code: "coding_failed", Message: "coding turn failed"}
			if job.errDetail != nil {
				errDetail = *job.errDetail
			}
			writeJSON(w, http.StatusOK, codingTurnFailedResponse{
				JobID:     job.id,
				Status:    StateFailed,
				Error:     errDetail,
				RateLimit: rate,
			})
		default:
			writeJSON(w, http.StatusOK, codingTurnPendingResponse{
				JobID:     job.id,
				Status:    job.status,
				RateLimit: rate,
			})
		}
	}
}

func (s *codingAgentService) runHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		untrusted := hasUntrustedForwardedHeaders(r, trustForwarded)
		allowed, rate, retryAfter, charge := s.openReviews.admissionRate(ip, loopbackProxy, untrusted)
		setRateHeaders(w, rate)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "open coding rate limit exceeded for this IP")
			return
		}

		req, err := decodeCodingRunRequest(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "sandbox run body exceeds the 2 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_coding_run", err.Error())
			return
		}

		if s.sandboxSocket == "" || s.sandboxClient == nil {
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			writeError(w, http.StatusServiceUnavailable, "sandbox_unavailable", "E2B sandbox execution is not configured")
			return
		}

		select {
		case s.runSlots <- struct{}{}:
			defer func() { <-s.runSlots }()
		default:
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			writeError(w, http.StatusServiceUnavailable, "sandbox_busy", "E2B sandbox broker is busy; retry shortly")
			return
		}

		result, statusCode, errCode, errMsg, refundable := s.callSandbox(r.Context(), req)
		if errCode != "" {
			if refundable {
				s.openReviews.limiter.refund(ip, charge)
				setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			}
			writeError(w, statusCode, errCode, errMsg)
			return
		}

		writeJSON(w, http.StatusOK, codingRunResponse{
			ExitCode:   result.ExitCode,
			Stdout:     result.Stdout,
			Stderr:     result.Stderr,
			DurationMS: result.DurationMS,
			TimedOut:   result.TimedOut,
			Truncated:  result.Truncated,
			RateLimit:  rate,
		})
	}
}

func isSandboxDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func (s *codingAgentService) callSandbox(ctx context.Context, req codingRunRequest) (sandboxRunnerResponse, int, string, string, bool) {
	var out sandboxRunnerResponse
	encoded, err := json.Marshal(req)
	if err != nil {
		return out, http.StatusInternalServerError, "sandbox_error", "could not encode sandbox request", false
	}
	var dispatched atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteHeaders: func() {
			dispatched.Store(true)
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			dispatched.Store(true)
		},
	}
	httpReq, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(ctx, trace),
		http.MethodPost,
		"http://sandbox/v1/run",
		bytes.NewReader(encoded),
	)
	if err != nil {
		return out, http.StatusServiceUnavailable, "sandbox_unavailable", "could not construct sandbox request", true
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := s.sandboxClient.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return out, http.StatusRequestTimeout, "sandbox_cancelled", "sandbox run was cancelled", false
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return out, http.StatusGatewayTimeout, "sandbox_timeout", "E2B sandbox request timed out", false
		}
		if !dispatched.Load() && isSandboxDialError(err) {
			return out, http.StatusServiceUnavailable, "sandbox_unavailable", "E2B sandbox broker is unavailable", true
		}
		return out, http.StatusBadGateway, "sandbox_error", "E2B sandbox broker request failed", false
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCodingSandboxResponseBytes+1))
	if err != nil {
		return out, http.StatusBadGateway, "sandbox_error", "failed to read E2B sandbox response", false
	}
	if int64(len(raw)) > maxCodingSandboxResponseBytes {
		return out, http.StatusBadGateway, "sandbox_error", "E2B sandbox response exceeded size limit", false
	}

	if resp.StatusCode == http.StatusServiceUnavailable {
		switch extractAIErrorCode(raw) {
		case "sandbox_unavailable":
			return out, http.StatusServiceUnavailable, "sandbox_unavailable", "E2B sandbox execution is not configured", true
		case "sandbox_runtime_unavailable":
			return out, http.StatusServiceUnavailable, "sandbox_runtime_unavailable", "requested language runtime is unavailable in the E2B sandbox", true
		default:
			return out, http.StatusServiceUnavailable, "sandbox_busy", "E2B sandbox broker is busy; retry shortly", true
		}
	}
	if resp.StatusCode == http.StatusBadRequest {
		return out, http.StatusBadRequest, "invalid_coding_run", "E2B sandbox broker rejected the request", false
	}
	if resp.StatusCode != http.StatusOK {
		return out, http.StatusBadGateway, "sandbox_error", "E2B sandbox execution failed", false
	}

	reader := bytes.NewReader(raw)
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, http.StatusBadGateway, "sandbox_error", "E2B sandbox broker returned invalid JSON", false
	}
	if err := rejectTrailingJSON(dec.Buffered(), reader); err != nil {
		return out, http.StatusBadGateway, "sandbox_error", "E2B sandbox broker returned malformed JSON", false
	}
	return out, http.StatusOK, "", "", false
}
