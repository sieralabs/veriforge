package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/outcomebank"
)

const defaultAIAnalyzeURL = "http://ai:8090/v1/analyze"

const (
	defaultWorkerPollInterval = time.Second
	// Provider socket timeout the AI service uses when
	// VERIFORGE_AI_MODEL_TIMEOUT_SECONDS is unset; mirrors
	// DEFAULT_TIMEOUT_SECONDS in model_adapter.py.
	defaultAIProviderTimeout = 300 * time.Second
	// End-to-end budget for one analyze call. The AI service gives each
	// adapter attempt a 330-second pipeline budget (server.py keeps it 30s
	// above the provider socket timeout) with one provider retry
	// (max_retries=1). The worker deadline is the coordinated worst case:
	// two 330-second attempts plus response headroom, derived from the same
	// provider timeout the AI service reads (derivedWorkerHTTPTimeout) and
	// overridable upward with VERIFORGE_AI_ANALYZE_TIMEOUT. Raising the
	// provider timeout without raising the override drops the findings of a
	// retry that succeeds after the client has given up.
	defaultWorkerHTTPTimeout = 690 * time.Second
	// The Python AI service accepts provider responses up to 1 MiB, then
	// re-encodes Unicode with ensure_ascii. That can expand two-byte
	// characters roughly threefold, so keep a bounded 4 MiB consumer budget.
	maxAIResponseBytes = 4 << 20
	// maxAIForwardedBytes mirrors MAX_BODY_BYTES in the AI service
	// (services/ai-python/server.py: 4 MiB). The forwarded job must fit
	// this limit after JSON encoding, using the same encoder at admission
	// and at dispatch; see encodeReviewJobForAI. 4 MiB covers the raised
	// per-call content caps (400,000 runes JSON-encoded, with HTML
	// escaping and Unicode expansion headroom).
	maxAIForwardedBytes = 4 << 20
)

// encodeReviewJobForAI encodes a job exactly as the worker forwards it to
// the AI service and enforces the AI service body limit on the encoded
// bytes. Admission uses the same check so an oversized job is rejected
// before it is accepted instead of failing with HTTP 413 on every
// attempt. HTML escaping stays enabled (the json.Marshal default), so
// this encoder defines the size contract for both paths.
func encodeReviewJobForAI(job ReviewJob) ([]byte, error) {
	body, err := json.Marshal(job)
	if err != nil {
		return nil, fmt.Errorf("encode review job for ai service: %w", err)
	}
	if len(body) > maxAIForwardedBytes {
		return nil, fmt.Errorf("review job forwarded size %d exceeds maximum %d", len(body), maxAIForwardedBytes)
	}
	return body, nil
}

var validFindingSeverities = map[string]bool{
	"critical": true,
	"high":     true,
	"medium":   true,
	"low":      true,
	"info":     true,
}

// reviewWorker polls for queued jobs and runs each one against the AI
// analyze endpoint, one job at a time.
type reviewWorker struct {
	orchestrator *Orchestrator
	client       *http.Client
	analyzeURL   string
	pollInterval time.Duration
	// onChunkClassified, when set, is invoked after each chunk analyze
	// call is classified. It is an observation seam for tests; production
	// leaves it nil.
	onChunkClassified func(index int, execution chunkExecution, result chunkResult)
	// pendingFinish retries persistence of a finished outcome whose save
	// failed before snapshot replacement; see retryPendingFinish.
	pendingFinish *pendingFinish
	// bugBank optionally retrieves compressed production bug-bank hints
	// before each AI analyze call. Nil when VERIFORGE_BUGBANK_ENABLED is
	// false (the safe default). Workers constructed from env also retain
	// bugBankCfg and the last loaded directory signature under bugBankMu
	// so newly promoted production entries are picked up without restart.
	bugBankMu            sync.Mutex
	bugBank              *bugbank.Retriever
	bugBankCfg           bugbank.Config
	bugBankDirSig        string
	bugBankDirSigKnown   bool
	bugBankIndexPath     string
	bugBankIndexSig      string
	bugBankIndexSigKnown bool
	bugBankReloadCount   int
	retrievalCostGuard   *bugbank.CostGuard
	autoIndexRunning     bool
	autoIndexLastAttempt time.Time
	autoIndexLastKey     string
	autoIndexCooldown    time.Duration
	autoIndexHTTPClient  *http.Client
	autoIndexDoneCh      chan struct{}
	outcomeStore         *outcomebank.Store
	outcomeWeightCfg     outcomebank.WeightConfig
}

// pendingFinish is a finished outcome (completed findings or a failure
// outcome) whose durable save failed. It is retried without rerunning
// analysis; finishClaimed rejects it if the generation token went stale
// (job cancelled or already retried).
// analysisOutcome is one analyze result. Coverage is the chunked review
// coverage; it is nil for single-pass jobs. Citations is the deterministic
// citation-verification outcome for the analyze call(s) behind the findings:
// every kept finding's citation was verified against the dispatched content,
// and Dropped counts the findings whose citation did not verify.
type analysisOutcome struct {
	findings       []ReviewFinding
	modelStatus    string
	model          string
	coverage       *openReviewCoverage
	citations      citationStats
	bugBank        *BugBankMetadata
	bugBankEntries []bugbank.RetrievedEntry
}

type pendingFinish struct {
	claimed     claimedJob
	final       JobState
	findings    []ReviewFinding
	modelStatus string
	model       string
	coverage    *openReviewCoverage
	citations   *citationStats
	bugBank     *BugBankMetadata
}

// newReviewWorker builds a worker that POSTs to analyzeURL. timeout separate
// from pollInterval so tests can use a short poll without giving up response time.
func newReviewWorker(o *Orchestrator, analyzeURL string) *reviewWorker {
	return newReviewWorkerWithTimeout(o, analyzeURL, defaultWorkerPollInterval, defaultWorkerHTTPTimeout)
}

func newReviewWorkerWithTimeout(o *Orchestrator, analyzeURL string, pollInterval, timeout time.Duration) *reviewWorker {
	if strings.TrimSpace(analyzeURL) == "" {
		analyzeURL = defaultAIAnalyzeURL
	}
	if pollInterval <= 0 {
		pollInterval = defaultWorkerPollInterval
	}
	if timeout <= 0 {
		timeout = defaultWorkerHTTPTimeout
	}
	return &reviewWorker{
		orchestrator: o,
		client:       &http.Client{Timeout: timeout},
		analyzeURL:   analyzeURL,
		pollInterval: pollInterval,
	}
}

func aiAnalyzeURLFromEnv() string {
	if url := strings.TrimSpace(os.Getenv("VERIFORGE_AI_ANALYZE_URL")); url != "" {
		return url
	}
	return defaultAIAnalyzeURL
}

// workerHTTPTimeoutFromEnv returns the coordinated end-to-end analyze
// deadline (VERIFORGE_AI_ANALYZE_TIMEOUT), falling back to the default when
// unset or invalid. The default covers the AI service's per-attempt budget
// (60s) multiplied by its retry count (one retry) plus headroom.
func workerHTTPTimeoutFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("VERIFORGE_AI_ANALYZE_TIMEOUT"))
	if raw == "" {
		return derivedWorkerHTTPTimeout()
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		return derivedWorkerHTTPTimeout()
	}
	return parsed
}

// derivedWorkerHTTPTimeout is the worst case one analyze call can take: the AI
// service runs the primary attempts (initial + max_retries=1 retry) inside a
// pipeline budget of the provider socket timeout plus 30s of headroom
// (server.py), plus 30s for transport. Each attempt is also floored at 150s,
// the AI pipeline's own per-attempt minimum: a very small provider budget
// still leaves the service free to spend up to 150s per attempt, so the
// worker deadline must not shrink below two of those. It reads the same
// VERIFORGE_AI_MODEL_TIMEOUT_SECONDS the AI service reads, so both sides move
// together when the provider budget changes. When a fallback model is
// configured (signalled by the non-secret VERIFORGE_AI_FALLBACK_MODEL_NAME;
// the key never reaches this container), the AI service may spend one extra
// provider attempt after primary timeout exhaustion. The pipeline wait is
// then SHARED by every attempt: server.py derives one budget from the larger
// of the two provider timeouts, so all three attempts must be budgeted at
// that shared wait — budgeting the primary attempts at the shorter primary
// timeout would let the worker abandon a valid fallback that the service is
// still waiting on. An unset fallback timeout inherits the primary one
// (mirroring build_fallback_adapter_from_env).
func derivedWorkerHTTPTimeout() time.Duration {
	provider := defaultAIProviderTimeout
	if seconds := providerTimeoutFromEnv("VERIFORGE_AI_MODEL_TIMEOUT_SECONDS"); seconds > 0 {
		provider = seconds
	}
	attempts := 2
	if strings.TrimSpace(os.Getenv("VERIFORGE_AI_FALLBACK_MODEL_NAME")) != "" {
		attempts = 3
		if seconds := providerTimeoutFromEnv("VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS"); seconds > provider {
			// The shared pipeline wait follows the larger provider
			// timeout; a smaller fallback timeout never shortens it.
			provider = seconds
		}
	}
	attempt := provider + 30*time.Second
	if attempt < aiMinAttemptBudget {
		attempt = aiMinAttemptBudget
	}
	return time.Duration(attempts)*attempt + 30*time.Second
}

// providerTimeoutFromEnv parses a provider-timeout env value with the same
// grammar the AI service applies (an ASCII float, surrounding whitespace
// trimmed) and returns 0 when the value is unset or unusable, meaning "use
// the default". Python's float grammar rejects hexadecimal forms such as
// 0x1p-2, so those must be rejected here too: Go's ParseFloat would accept
// the value and derive a deadline the service never honours. Python clamps
// a finite budget above the cap to the cap rather than discarding it, so
// the deadline must follow the budget the service actually uses.
func providerTimeoutFromEnv(name string) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" || strings.ContainsAny(raw, "xX") {
		return 0
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds <= 0 || math.IsInf(seconds, 0) {
		return 0
	}
	if seconds > aiMaxProviderSeconds {
		seconds = aiMaxProviderSeconds
	}
	return time.Duration(seconds * float64(time.Second))
}

// aiMinAttemptBudget mirrors the AI service's per-attempt floor
// (max(150.0, provider + 30.0) in server.py).
const aiMinAttemptBudget = 150 * time.Second

// aiMaxProviderSeconds mirrors MAX_PROVIDER_TIMEOUT_SECONDS in review_pipeline.py,
// which keeps one pipeline headroom below the one-hour cap: a finite provider
// value above it is clamped to it there, so the worker must clamp to the same
// budget instead of holding the queue past what the service is willing to
// spend.
const aiMaxProviderSeconds = 3570.0

// newReviewWorkerFromEnvWithTimeout builds a worker with explicit analyze URL,
// poll interval, and HTTP timeout while initializing the opt-in production
// bug-bank retriever from the environment.
func newReviewWorkerFromEnvWithTimeout(o *Orchestrator, analyzeURL string, pollInterval, timeout time.Duration) *reviewWorker {
	w := newReviewWorkerWithTimeout(o, analyzeURL, pollInterval, timeout)
	w.initBugBankFromEnv()
	return w
}

// newReviewWorkerFromEnv builds the production worker from the environment.
func newReviewWorkerFromEnv(o *Orchestrator) *reviewWorker {
	return newReviewWorkerFromEnvWithTimeout(o, aiAnalyzeURLFromEnv(), defaultWorkerPollInterval, workerHTTPTimeoutFromEnv())
}

// sanitizeJobIDForLog is kept as a named alias for clarity at call sites.
func sanitizeJobIDForLog(jobID string) string { return sanitizeForLog(jobID) }

// sanitizeForLog escapes CR/LF (and other control characters) so
// caller-supplied text (a job ID, or an error built from one) cannot
// forge additional log lines.
func sanitizeForLog(jobID string) string {
	var b strings.Builder
	b.Grow(len(jobID))
	for _, r := range jobID {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\x%02x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func (w *reviewWorker) start() {
	go func() {
		w.run(context.Background())
	}()
}

func (w *reviewWorker) run(ctx context.Context) {
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.processOnce(ctx)
		}
	}
}

// processOnce claims and runs at most one queued job. It returns true if a
// job was claimed, false when no queued job was available.
func (w *reviewWorker) processOnce(ctx context.Context) bool {
	if w.retryPendingFinish() {
		return true
	}
	if w.orchestrator.retryPendingFinishes() {
		return true
	}
	if w.orchestrator.retryPendingDirectorySyncs() {
		return true
	}
	claimed, ok := w.orchestrator.claimNextQueued()
	if !ok {
		return false
	}
	w.runClaimed(ctx, claimed)
	return true
}

// retryPendingFinish retries saving a finished outcome that previously
// failed to persist, without rerunning analysis. It returns true when a
// delivery attempt was made (success or definitive rejection), so the
// caller should not claim new work in the same tick.
func (w *reviewWorker) retryPendingFinish() bool {
	if w.pendingFinish == nil {
		return false
	}
	pending := w.pendingFinish
	err := w.finishWithOutcome(pending.claimed, pending.final, pending.findings, pending.modelStatus, pending.model, pending.coverage, pending.citations, pending.bugBank)
	if err == nil {
		w.pendingFinish = nil
		return true
	}
	if !isPersistenceFailure(err) {
		// Definitive rejection (stale generation, cancelled, missing):
		// drop the outcome instead of retrying forever.
		log.Printf("veriforge platform: dropping undeliverable outcome for job %s: %s", sanitizeJobIDForLog(pending.claimed.job.JobID), sanitizeForLog(err.Error()))
		w.pendingFinish = nil
		return true
	}
	// Still failing to persist; keep the outcome for the next tick.
	return true
}

// isPersistenceFailure reports whether err is a save failure that may
// succeed once storage recovers, as opposed to a definitive rejection.
func isPersistenceFailure(err error) bool {
	if err == nil {
		return false
	}
	if isUncertainPersistence(err) {
		return true
	}
	msg := err.Error()
	for _, marker := range []string{
		"lifecycle snapshot", "temporary file", "snapshot file", "directory",
		"no space left", "disk quota", "input/output error", "permission denied",
		"is a directory", "not a directory", "read-only file system",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (w *reviewWorker) runClaimed(ctx context.Context, claimed claimedJob) {
	if ctx.Err() != nil {
		w.failClaimed(claimed, fmt.Errorf("worker context done: %w", ctx.Err()))
		return
	}
	outcome, err := w.analyzeClaimed(ctx, claimed)
	if err != nil {
		w.failClaimedWithCoverage(claimed, err, outcome.coverage)
		return
	}
	citations := outcome.citations
	if err := w.orchestrator.finishClaimed(claimed, StateCompleted, outcome.findings, outcome.modelStatus, outcome.model, outcome.coverage, &citations, outcome.bugBank); err != nil {
		log.Printf("veriforge platform: could not complete job %s: %s", sanitizeJobIDForLog(claimed.job.JobID), sanitizeForLog(err.Error()))
		if w.orchestrator.hasPendingOutcome(claimed) {
			w.pendingFinish = &pendingFinish{claimed: claimed, final: StateCompleted, findings: cloneFindings(outcome.findings), modelStatus: outcome.modelStatus, model: outcome.model, coverage: cloneOpenReviewCoverage(outcome.coverage), citations: cloneCitations(&citations), bugBank: cloneBugBankMetadata(outcome.bugBank)}
		}
	}
}

func (w *reviewWorker) failClaimed(claimed claimedJob, cause error) {
	w.failClaimedWithCoverage(claimed, cause, nil)
}

// failClaimedWithCoverage marks the claimed job failed, attaching the chunk
// coverage computed before the failure so terminal status keeps naming the
// failed chunks (or the chunks that were about to be reviewed).
func (w *reviewWorker) failClaimedWithCoverage(claimed claimedJob, cause error, coverage *openReviewCoverage) {
	causeText := "unknown cause"
	if cause != nil {
		causeText = cause.Error()
	}
	if err := w.orchestrator.failClaimedWithCoverage(claimed, coverage); err != nil {
		log.Printf("veriforge platform: could not fail job %s after %s: %s", sanitizeJobIDForLog(claimed.job.JobID), sanitizeForLog(causeText), sanitizeForLog(err.Error()))
		if w.orchestrator.hasPendingOutcome(claimed) {
			w.pendingFinish = &pendingFinish{claimed: claimed, final: StateFailed, coverage: cloneOpenReviewCoverage(coverage)}
		}
	}
}

// finishWithOutcome applies a finish outcome, preferring a preserved
// pending outcome on the record when one exists for this generation. For a
// completed state, citations carries the citation-verification outcome to
// store with the job metadata (nil when verification did not run).
func (w *reviewWorker) finishWithOutcome(claimed claimedJob, finalState JobState, findings []ReviewFinding, modelStatus, model string, coverage *openReviewCoverage, citations *citationStats, bugBank *BugBankMetadata) error {
	if finalState == StateCompleted {
		return w.orchestrator.finishClaimed(claimed, StateCompleted, findings, modelStatus, model, coverage, citations, bugBank)
	}
	return w.orchestrator.failClaimedWithCoverage(claimed, coverage)
}

// analyzeOnce POSTs the full job (including contents) to the AI service in
// one call and returns the mapped findings on a completed response. It is
// the unchanged single-call path; analyze dispatches to it for single-pass
// jobs and to analyzeChunked for oversized ones.
//
// This is also the deterministic citation-verification point: the mapped
// findings are verified against exactly the job.Contents this call
// dispatched (original contents for a single-pass job, one chunk's
// alias-path segment contents for a chunked job), before any chunk
// aggregation remaps lines and files. Findings whose quoted evidence does
// not match the dispatched content are dropped and counted in the
// returned citation stats; see citation_verify.go. Verification is bounded
// by the job context: it checks for cancellation per finding and inside the
// drift scan, drops evidence beyond the short-quote size limits before any
// scan, and a cancellation aborts it with the context error so the job
// fails instead of completing with partially verified findings.
func (w *reviewWorker) analyzeOnce(ctx context.Context, job ReviewJob) (analysisOutcome, error) {
	jobWithHints, bugBankMeta, bugBankEntries := w.attachBugBankHintsWithEntries(ctx, job)
	if len(jobWithHints.ContextFiles) > 0 {
		jobWithHints.ContextFiles = maskedReviewContents(jobWithHints.ContextFiles)
	}
	if jobWithHints.DiffContext != "" {
		jobWithHints.DiffContext = maskMultilineCredentials(jobWithHints.DiffContext)
	}
	body, err := encodeReviewJobForAI(jobWithHints)
	if err != nil && (len(jobWithHints.ContextFiles) > 0 || jobWithHints.DiffContext != "") {
		// Shed optional context_files / diff_context before failing a near-cap review.
		jobWithHints.ContextFiles = nil
		jobWithHints.DiffContext = ""
		body, err = encodeReviewJobForAI(jobWithHints)
	}
	if err != nil && len(jobWithHints.BugBankHints) > 0 {
		// If optional hints would push an otherwise-valid near-cap job past
		// maxAIForwardedBytes, drop the hints safely rather than failing the
		// review.
		bugBankMeta = nil
		bugBankEntries = nil
		jobFallback := job
		jobFallback.ContextFiles = nil
		jobFallback.DiffContext = ""
		body, err = encodeReviewJobForAI(jobFallback)
	}
	if err != nil {
		return analysisOutcome{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.analyzeURL, bytes.NewReader(body))
	if err != nil {
		return analysisOutcome{}, fmt.Errorf("build ai analyze request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return analysisOutcome{}, fmt.Errorf("call ai analyze endpoint: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return analysisOutcome{}, fmt.Errorf("ai analyze endpoint returned status %d", resp.StatusCode)
	}
	analysis, err := decodeAIAnalysisResponse(resp.Body)
	if err != nil {
		return analysisOutcome{}, fmt.Errorf("decode ai analyze response: %w", err)
	}
	if analysis.JobID == "" || analysis.JobID != job.JobID {
		return analysisOutcome{}, fmt.Errorf("ai analyze response job_id %q does not match request job_id %q", analysis.JobID, job.JobID)
	}
	if analysis.Status != string(StateCompleted) {
		return analysisOutcome{}, fmt.Errorf("ai analyze endpoint returned status %q", analysis.Status)
	}
	findings := mapAIFindings(analysis.Findings)
	findings, citations, err := verifyFindingCitations(ctx, findings, job.Contents)
	if err != nil {
		// A cancelled job must stop here rather than store partial
		// findings: analyzeClaimed and analyzeChunked turn this error
		// into the job's cancellation failure exactly like a canceled
		// analyze call.
		return analysisOutcome{}, err
	}
	return analysisOutcome{findings: findings, modelStatus: analysis.ModelStatus, model: normalizeModelName(analysis.Model), citations: citations, bugBank: bugBankMeta, bugBankEntries: bugBankEntries}, nil
}

// decodeAIAnalysisResponse reads at most maxAIResponseBytes+1 bytes,
// rejects overflow, and requires exactly one complete JSON value
// (trailing whitespace is allowed). Findings are decoded entry by
// entry so one malformed entry (for example a fractional line) cannot
// discard valid siblings; a malformed envelope still returns an error.
func decodeAIAnalysisResponse(body io.Reader) (aiAnalysisResponse, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxAIResponseBytes+1))
	if err != nil {
		return aiAnalysisResponse{}, err
	}
	if len(data) > maxAIResponseBytes {
		return aiAnalysisResponse{}, fmt.Errorf("ai analyze response exceeds maximum %d bytes", maxAIResponseBytes)
	}
	var envelope struct {
		JobID       string          `json:"job_id"`
		Status      string          `json:"status"`
		Findings    json.RawMessage `json:"findings"`
		ModelStatus string          `json:"model_status"`
		Model       string          `json:"model"`
		Error       *aiAnalysisErr  `json:"error"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&envelope); err != nil {
		return aiAnalysisResponse{}, err
	}
	// Require one complete JSON value: anything beyond trailing
	// whitespace is rejected.
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return aiAnalysisResponse{}, errors.New("ai analyze response contains extra data after the response object")
		}
		return aiAnalysisResponse{}, err
	}
	analysis := aiAnalysisResponse{JobID: envelope.JobID, Status: envelope.Status, ModelStatus: envelope.ModelStatus, Model: envelope.Model, Error: envelope.Error}
	if len(envelope.Findings) == 0 || string(envelope.Findings) == "null" {
		return analysis, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(envelope.Findings, &entries); err != nil {
		return aiAnalysisResponse{}, fmt.Errorf("decode ai analyze findings: %w", err)
	}
	for _, entry := range entries {
		var finding aiFinding
		if err := json.Unmarshal(entry, &finding); err != nil {
			continue
		}
		analysis.Findings = append(analysis.Findings, finding)
	}
	return analysis, nil
}

// aiAnalysisResponse mirrors the AI service response. Findings keep an int
// line so a fractional line from a broken upstream still decodes; mapping
// drops anything invalid.
type aiAnalysisResponse struct {
	JobID    string      `json:"job_id"`
	Status   string      `json:"status"`
	Findings []aiFinding `json:"findings"`
	// ModelStatus mirrors the AI service field (reviewed/skipped/failed).
	// Unknown values are dropped at completion time, and a missing field
	// (older AI service) simply leaves the result without one.
	ModelStatus string         `json:"model_status,omitempty"`
	Model       string         `json:"model,omitempty"`
	Error       *aiAnalysisErr `json:"error,omitempty"`
}

type aiAnalysisErr struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type aiFinding struct {
	Severity  string `json:"severity"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Title     string `json:"title"`
	Evidence  string `json:"evidence"`
	Validated bool   `json:"validated"`
}

// mapAIFindings maps AI findings to ReviewFinding. Findings from the AI are
// marked Validated=false here; Validated is set by the deterministic
// citation verification in analyzeOnce (verifyFindingCitations), which only
// keeps findings whose quoted evidence matches the dispatched content. Any
// finding that fails validation is dropped rather than failing the whole
// job.
func mapAIFindings(in []aiFinding) []ReviewFinding {
	out := make([]ReviewFinding, 0, len(in))
	for _, f := range in {
		if mapped, ok := mapAIFinding(f); ok {
			out = append(out, mapped)
		}
	}
	return out
}

func mapAIFinding(f aiFinding) (ReviewFinding, bool) {
	severity := strings.TrimSpace(f.Severity)
	if !validFindingSeverities[severity] {
		return ReviewFinding{}, false
	}
	if strings.TrimSpace(f.File) == "" || strings.TrimSpace(f.Title) == "" {
		return ReviewFinding{}, false
	}
	if f.Line < 1 {
		return ReviewFinding{}, false
	}
	return ReviewFinding{
		Severity:  severity,
		File:      f.File,
		Line:      f.Line,
		Title:     f.Title,
		Evidence:  f.Evidence,
		Validated: false,
	}, true
}

func cloneFindings(in []ReviewFinding) []ReviewFinding {
	if in == nil {
		return nil
	}
	out := make([]ReviewFinding, len(in))
	copy(out, in)
	return out
}

func cloneReviewJob(job ReviewJob) ReviewJob {
	out := job
	if job.PullRequest != nil {
		pr := *job.PullRequest
		out.PullRequest = &pr
	}
	if job.Files != nil {
		out.Files = append([]string(nil), job.Files...)
	}
	if job.Contents != nil {
		out.Contents = append([]ReviewContentItem(nil), job.Contents...)
	}
	if job.ContextFiles != nil {
		out.ContextFiles = append([]ReviewContentItem(nil), job.ContextFiles...)
	}
	out.BugBankHints = cloneBugBankHints(job.BugBankHints)
	out.openInput = cloneOpenReviewJobMetadata(job.openInput)
	return out
}

// claimedJob identifies one claimed (running) job by its storage key and
// generation token, so completion works for tenant-owned records too.
type claimedJob struct {
	storageID  string
	job        ReviewJob
	generation uint64
}

// claimActive reports whether the claim still owns the job: the record is
// running under the same generation token. cancelOwned's state transition
// (or any generation bump) makes it false, so chunked dispatch can stop a
// cancelled review before its undispatched chunks start.
func (o *Orchestrator) claimActive(storageID string, generation uint64) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[storageID]
	return ok && r.state == StateRunning && r.generation == generation
}

// claimNextQueued moves the oldest queued job to running, increments its
// attempts, and persists the transition. Cancelled and other non-queued jobs
// are never claimed.
func (o *Orchestrator) claimNextQueued() (claimedJob, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	var storageID string
	var oldest *reviewRecord
	var publicID string
	var publicOldest *reviewRecord
	var authenticatedID string
	var authenticatedOldest *reviewRecord
	for id, r := range o.jobs {
		if r.state != StateQueued {
			continue
		}
		if isPublicOpenReviewRecord(o.owners[id], r) {
			if publicOldest == nil || r.updatedAt.Before(publicOldest.updatedAt) || (r.updatedAt.Equal(publicOldest.updatedAt) && r.generation < publicOldest.generation) {
				publicID, publicOldest = id, r
			}
		} else if authenticatedOldest == nil || r.updatedAt.Before(authenticatedOldest.updatedAt) || (r.updatedAt.Equal(authenticatedOldest.updatedAt) && r.generation < authenticatedOldest.generation) {
			authenticatedID, authenticatedOldest = id, r
		}
	}
	claimPublic := publicOldest != nil
	if publicOldest != nil && authenticatedOldest != nil {
		claimPublic = !o.lastClaimedPublic
	}
	if claimPublic {
		storageID, oldest = publicID, publicOldest
	} else {
		storageID, oldest = authenticatedID, authenticatedOldest
	}
	if oldest == nil {
		return claimedJob{}, false
	}
	previous := o.captureState()
	oldest.state = StateRunning
	oldest.attempts++
	oldest.generation++
	oldest.updatedAt = o.now()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			oldest.durabilityPending = true
		} else {
			o.restoreState(previous)
			return claimedJob{}, false
		}
	}
	o.lastClaimedPublic = isPublicOpenReviewRecord(o.owners[storageID], oldest)
	return claimedJob{storageID: storageID, job: cloneReviewJob(oldest.job), generation: oldest.generation}, true
}

// completeClaimed stores the findings and marks the job completed. It is a
// no-op (keeping the record cancelled) if the job was cancelled while running.
func (o *Orchestrator) completeClaimed(claimed claimedJob, findings []ReviewFinding, modelStatus string) error {
	return o.completeClaimedWithModel(claimed, findings, modelStatus, "")
}

// completeClaimedWithModel completes a claimed job without chunk coverage
// (the single-pass shape). It stays as the stable wrapper signature.
func (o *Orchestrator) completeClaimedWithModel(claimed claimedJob, findings []ReviewFinding, modelStatus, model string) error {
	return o.finishClaimed(claimed, StateCompleted, findings, modelStatus, model, nil, nil, nil)
}

// completeClaimedWithCoverage completes a claimed job and stores the chunked
// review coverage in the record's open-input metadata. For authenticated
// jobs (no open input) the holder is created solely to carry coverage; this
// cannot misclassify the job as a public open record because
// isPublicOpenReviewRecord also requires the open tenant and the open-
// job-id prefix. citations carries the deterministic citation-verification
// outcome to store with the metadata (nil when verification did not run).
func (o *Orchestrator) completeClaimedWithCoverage(claimed claimedJob, findings []ReviewFinding, modelStatus, model string, coverage *openReviewCoverage, citations *citationStats) error {
	return o.finishClaimed(claimed, StateCompleted, findings, modelStatus, model, coverage, citations, nil)
}

// failClaimed marks the claimed job failed, or re-queues it for another
// attempt while RetryPolicy still allows one.
func (o *Orchestrator) failClaimed(claimed claimedJob) error {
	return o.finishClaimed(claimed, StateFailed, nil, "", "", nil, nil, nil)
}

// failClaimedWithCoverage marks the claimed job failed with the coverage
// computed before the failure, or re-queues it (clearing the coverage) while
// RetryPolicy still allows one.
func (o *Orchestrator) failClaimedWithCoverage(claimed claimedJob, coverage *openReviewCoverage) error {
	return o.finishClaimed(claimed, StateFailed, nil, "", "", coverage, nil, nil)
}

// storeRecordCoverage stores chunk coverage in the record's open-input
// metadata, creating the holder if needed. For authenticated jobs (no open
// input) the holder exists solely to carry coverage; this cannot misclassify
// the job as a public open record because isPublicOpenReviewRecord also
// requires the open tenant and the open- job-id prefix.
func storeRecordCoverage(r *reviewRecord, coverage *openReviewCoverage) {
	if coverage == nil {
		return
	}
	if r.openInput == nil {
		r.openInput = &openReviewJobMetadata{}
	}
	stored := cloneOpenReviewCoverage(coverage)
	// Admission truncation means part of the input never reached the
	// worker, so the stored verdict can never claim complete coverage:
	// status, comparison, and export all read this value, and a trimmed
	// input must not be certified as fully reviewed.
	if r.openInput.Truncated {
		stored.Complete = false
	}
	r.openInput.Coverage = stored
}

// storeRecordCitations stores the deterministic citation-verification counts
// in the record's open-input metadata, creating the holder if needed. Only a
// completed outcome stores counts: a failed or requeued run has no findings
// to describe. The counts live outside Coverage so a single-pass job never
// grows stored coverage (its presence marks chunked recordings elsewhere).
func storeRecordCitations(r *reviewRecord, citations *citationStats) {
	if citations == nil {
		return
	}
	if r.openInput == nil {
		r.openInput = &openReviewJobMetadata{}
	}
	r.openInput.CitationsRun = true
	r.openInput.CitationsVerified = citations.Verified
	r.openInput.CitationsDropped = citations.Dropped
}

func storeRecordBugBank(r *reviewRecord, bugBank *BugBankMetadata) {
	if bugBank == nil || !bugBank.Assisted || len(bugBank.Entries) == 0 {
		return
	}
	if r.openInput == nil {
		r.openInput = &openReviewJobMetadata{}
	}
	r.openInput.BugBank = cloneBugBankMetadata(bugBank)
}

// clearRecordCoverage drops stored coverage, citation counts, and bug-bank
// trace so a requeued retry or a fresh admission never exposes stale metadata
// that describes an earlier attempt.
func clearRecordCoverage(r *reviewRecord) {
	if r.openInput != nil {
		r.openInput.Coverage = nil
		r.openInput.CitationsRun = false
		r.openInput.CitationsVerified = 0
		r.openInput.CitationsDropped = 0
		r.openInput.BugBank = nil
	}
}

// validModelStatuses are the model_status values the AI service may return
// (contracts/review-result.schema.json). Anything else is dropped so a
// broken upstream value cannot leak into platform results.
var validModelStatuses = map[string]bool{"reviewed": true, "skipped": true, "failed": true}

func normalizeModelStatus(status string) string {
	if validModelStatuses[status] {
		return status
	}
	return ""
}

// maxJoinedModelNameRunes bounds an aggregated chunk model label ("a+b+c").
// Up to maxChunkedReviewChunks distinct models of up to 128 runes each plus
// separators cannot exceed 20*129-1 = 2579 runes, so 4096 keeps every
// possible join while the field stays bounded; it is also the whole-label
// validation bound in normalizeModelName.
const maxJoinedModelNameRunes = 4096

func normalizeModelName(model string) string {
	model = strings.TrimSpace(model)
	runes := utf8.RuneCountInString(model)
	if model == "" || runes > maxJoinedModelNameRunes {
		return ""
	}
	for _, r := range model {
		if r < 32 || r == 127 {
			return ""
		}
	}
	// The label is validated as a whole: bounded length, no control
	// characters. "+" is never reinterpreted as a join separator, because
	// it can be part of a valid model identifier — a primary name ending
	// in "+" joined with the fallback's name would contain "++" and a
	// segment-split validation would drop the whole label. Single names
	// are already bounded at 128 runes by the AI service before they are
	// reported; a longer label here is the platform's own aggregatedChunk
	// join over those already-validated names.
	return model
}

func (o *Orchestrator) finishClaimed(claimed claimedJob, finalState JobState, findings []ReviewFinding, modelStatus, model string, coverage *openReviewCoverage, citations *citationStats, bugBank *BugBankMetadata) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous := o.captureState()
	o.pruneLocked()
	r, ok := o.jobs[claimed.storageID]
	if !ok {
		return errors.New("job not found")
	}
	if r.pendingState != "" && r.pendingGeneration == claimed.generation {
		// A previous attempt already computed this outcome but failed to
		// persist it. Re-apply the preserved outcome (analysis is not rerun).
		finalState = r.pendingState
		modelStatus = r.pendingModelStatus
		model = r.pendingModel
		coverage = cloneOpenReviewCoverage(r.pendingCoverage)
		citations = cloneCitations(r.pendingCitations)
		bugBank = cloneBugBankMetadata(r.pendingBugBank)
		if finalState == StateCompleted {
			findings = cloneFindings(r.pendingFindings)
		}
	}
	if r.state != StateRunning || r.generation != claimed.generation {
		return errors.New("stale generation token")
	}
	modelStatus = normalizeModelStatus(modelStatus)
	model = normalizeModelName(model)
	if finalState == StateCompleted {
		r.findings = cloneFindings(findings)
		r.state = StateCompleted
		r.modelStatus = modelStatus
		r.model = model
		storeRecordCoverage(r, coverage)
		storeRecordCitations(r, citations)
		storeRecordBugBank(r, bugBank)
	} else if o.retry.CanRetry(r.attempts) {
		// Retry within the worker: failed -> queued transition semantics
		// without exposing an intermediate failed state. Stale coverage
		// and citation counts from the failed attempt must never
		// describe the new one.
		r.state = StateQueued
		r.generation++
		clearRecordCoverage(r)
	} else {
		r.state = StateFailed
		storeRecordCoverage(r, coverage)
	}
	r.pendingState = ""
	r.pendingFindings = nil
	r.pendingGeneration = 0
	r.pendingModelStatus = ""
	r.pendingModel = ""
	r.pendingCoverage = nil
	r.pendingCitations = nil
	r.pendingBugBank = nil
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
		} else {
			o.restoreState(previous)
			// Preserve the pending outcome on the restored record so a
			// later retry can persist it without rerunning analysis.
			// The generation token still guards against stale or
			// cancelled work.
			if restored, ok := o.jobs[claimed.storageID]; ok && restored.state == StateRunning && restored.generation == claimed.generation {
				restored.pendingState = finalState
				restored.pendingFindings = cloneFindings(findings)
				restored.pendingGeneration = claimed.generation
				restored.pendingModelStatus = modelStatus
				restored.pendingModel = model
				restored.pendingCoverage = cloneOpenReviewCoverage(coverage)
				restored.pendingCitations = cloneCitations(citations)
				restored.pendingBugBank = cloneBugBankMetadata(bugBank)
			}
		}
		return err
	}
	o.notifyFinishListenersLocked(r)
	return nil
}

// hasPendingOutcome reports whether a finished outcome for this claim is
// preserved on the record after a persistence failure.
func (o *Orchestrator) hasPendingOutcome(claimed claimedJob) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[claimed.storageID]
	return ok && r.pendingState != "" && r.pendingGeneration == claimed.generation
}

// retryPendingFinishes persists preserved finish outcomes whose earlier
// save failed, without rerunning analysis. It returns true if any outcome
// is still awaiting persistence (or was just delivered this call), so the
// worker should tick again before claiming new work.
func (o *Orchestrator) retryPendingFinishes() bool {
	o.mu.Lock()
	var targetID string
	var target claimedJob
	var state JobState
	var findings []ReviewFinding
	var modelStatus string
	var model string
	var coverage *openReviewCoverage
	var citations *citationStats
	var bugBank *BugBankMetadata
	for id, r := range o.jobs {
		if r.pendingState != "" && r.state == StateRunning && r.generation == r.pendingGeneration {
			targetID = id
			target = claimedJob{storageID: id, job: cloneReviewJob(r.job), generation: r.pendingGeneration}
			state, findings, modelStatus, model, coverage, citations, bugBank = r.pendingState, cloneFindings(r.pendingFindings), r.pendingModelStatus, r.pendingModel, cloneOpenReviewCoverage(r.pendingCoverage), cloneCitations(r.pendingCitations), cloneBugBankMetadata(r.pendingBugBank)
			break
		}
	}
	o.mu.Unlock()
	if targetID == "" {
		return false
	}
	if err := o.finishClaimed(target, state, findings, modelStatus, model, coverage, citations, bugBank); err != nil {
		if isPersistenceFailure(err) {
			return true
		}
		// Definitive rejection (stale generation, cancelled, missing):
		// drop the outcome instead of retrying forever.
		o.mu.Lock()
		if r, ok := o.jobs[targetID]; ok && r.pendingGeneration == target.generation {
			r.pendingState = ""
			r.pendingFindings = nil
			r.pendingGeneration = 0
			r.pendingModelStatus = ""
			r.pendingModel = ""
			r.pendingCoverage = nil
			r.pendingCitations = nil
			r.pendingBugBank = nil
		}
		o.mu.Unlock()
		return true
	}
	return true
}

// retryPendingDirectorySyncs retries directory confirmation for records
// whose snapshot was replaced but whose directory sync failed (the
// durabilityPending flag, set in both the claim and finish paths). When
// the snapshot was never written (snapshotPending, for example after a
// contents-entry directory sync failure stopped the save before the
// snapshot stage), the snapshot is persisted first; directory-only confirmation
// is used only once snapshot replacement has completed. Analysis is
// not rerun and the finish transition is not replayed. It returns true
// when a record still needs confirmation (or was just confirmed this
// call), so the worker ticks again before claiming new work.
func (o *Orchestrator) retryPendingDirectorySyncs() bool {
	o.mu.Lock()
	var targetID string
	var target *reviewRecord
	for id, r := range o.jobs {
		if r.durabilityPending {
			targetID, target = id, r
			break
		}
	}
	if targetID == "" {
		o.mu.Unlock()
		return false
	}
	// Confirm while holding the lock so a concurrent mutation cannot
	// clear the flag between the check and the confirmation.
	if o.store != nil && o.store.snapshotPending {
		if err := o.persistLocked(); err != nil {
			o.mu.Unlock()
			return true
		}
	} else if err := o.store.confirmDirectorySync(); err != nil {
		o.mu.Unlock()
		return true
	}
	target.durabilityPending = false
	o.notifyFinishListenersLocked(target)
	o.mu.Unlock()
	return true
}
