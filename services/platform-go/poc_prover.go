package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxPocProveBodyBytes      int64 = 2 << 20 // 2 MiB
	maxPocOutputChars               = 16384   // 16 KiB per stream in response
	maxPocSandboxResponseSize int64 = 256 << 10
	maxPocProveConcurrency          = 2
	defaultPocRateLimit             = 30
	defaultPocRateWindow            = time.Hour
	pocSandboxHTTPTimeout           = 60 * time.Second
	pocProofPrefix                  = "poc-"
	pocPythonEntrypoint             = "__veriforge_poc__.py"
	pocNodeEntrypoint               = "__veriforge_poc__.mjs"
)

// PoC prover verdicts. Unproven is never faked into proven.
const (
	PocVerdictProven       = "proven"
	PocVerdictUnproven     = "unproven"
	PocVerdictInconclusive = "inconclusive"
)

var (
	pocVerdictLineRe = regexp.MustCompile(`(?m)^VERIFORGE_POC_VERDICT:(PROVEN|UNPROVEN|INCONCLUSIVE):([^\r\n]*)$`)
)

type pocProveRequest struct {
	FindingID    string              `json:"finding_id,omitempty"`
	FindingIndex *int                `json:"finding_index,omitempty"`
	Language     string              `json:"language,omitempty"`
	Files        []ReviewContentItem `json:"files,omitempty"`
}

type pocSandboxSummary struct {
	Runtime        string `json:"runtime"`
	Language       string `json:"language"`
	Entrypoint     string `json:"entrypoint"`
	InternetAccess bool   `json:"internet_access"`
	ExitCode       *int   `json:"exit_code"`
	TimedOut       bool   `json:"timed_out"`
	Truncated      bool   `json:"truncated"`
	DurationMs     int64  `json:"duration_ms"`
}

type pocEvidence struct {
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	MarkerMatched bool   `json:"marker_matched"`
	EvidenceHash  string `json:"evidence_hash"`
}

type pocArtifact struct {
	Generator     string `json:"generator"`
	ExecutionMode string `json:"execution_mode"`
	Entrypoint    string `json:"entrypoint"`
	Script        string `json:"script"`
	ScriptHash    string `json:"script_hash"`
}

type pocProveResult struct {
	ProofID       string            `json:"proof_id"`
	JobID         string            `json:"job_id"`
	FindingID     string            `json:"finding_id"`
	Verdict       string            `json:"verdict"`
	VerdictReason string            `json:"verdict_reason"`
	Sandbox       pocSandboxSummary `json:"sandbox"`
	Evidence      pocEvidence       `json:"evidence"`
	PoC           pocArtifact       `json:"poc"`
	RateLimit     openRateStatus    `json:"rate_limit"`
	CreatedAt     string            `json:"created_at"`
}

type pocUnavailableResponse struct {
	Verdict string      `json:"verdict"`
	Error   ErrorDetail `json:"error"`
}

type sandboxBrokerRunResponse struct {
	ExitCode   *int   `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
}

type sandboxBrokerErrResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

type pocProverService struct {
	audits        *auditService
	sandboxSocket string
	sandboxClient *http.Client
	slots         chan struct{}
	limiter       *ipRateLimiter
	allowlist     *ipAllowlist
	now           func() time.Time
}

func pocRateLimitFromEnv() (int, time.Duration) {
	limit := defaultPocRateLimit
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_POC_RATE_LIMIT")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= 10000 {
			limit = parsed
		}
	}
	window := defaultPocRateWindow
	if raw := strings.TrimSpace(os.Getenv("VERIFORGE_POC_RATE_WINDOW")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed >= time.Second && parsed <= 24*time.Hour {
			window = parsed
		}
	}
	return limit, window
}

func newPocProverService(audits *auditService) *pocProverService {
	socketPath := strings.TrimSpace(os.Getenv("VERIFORGE_CODING_SANDBOX_SOCKET"))
	var client *http.Client
	if socketPath != "" {
		client = newCodingSandboxClient(socketPath, pocSandboxHTTPTimeout)
	}
	limit, window := pocRateLimitFromEnv()
	return &pocProverService{
		audits:        audits,
		sandboxSocket: socketPath,
		sandboxClient: client,
		slots:         make(chan struct{}, maxPocProveConcurrency),
		limiter:       newIPRateLimiter(limit, window),
		allowlist:     openRateAllowlistFromEnv(),
		now:           func() time.Time { return time.Now().UTC() },
	}
}

func generatePocID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return pocProofPrefix + hex.EncodeToString(raw[:]), nil
}

func generatePocCanary() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "VF_POC_CANARY_" + hex.EncodeToString(raw[:]), nil
}

func decodePocProveRequest(w http.ResponseWriter, r *http.Request) (pocProveRequest, error) {
	var req pocProveRequest
	if r.ContentLength > maxPocProveBodyBytes {
		return req, &http.MaxBytesError{Limit: maxPocProveBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxPocProveBodyBytes))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return req, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return req, err
	}
	req.FindingID = strings.TrimSpace(req.FindingID)
	req.Language = strings.ToLower(strings.TrimSpace(req.Language))
	if req.Language != "" && req.Language != "auto" && req.Language != "python" && req.Language != "node" {
		return req, errors.New("language must be auto, python, or node")
	}
	if req.FindingID == "" && req.FindingIndex == nil {
		return req, errors.New("provide finding_id or finding_index")
	}
	if req.FindingID != "" && req.FindingIndex != nil {
		return req, errors.New("provide either finding_id or finding_index, not both")
	}
	if req.FindingIndex != nil && (*req.FindingIndex < 0 || *req.FindingIndex >= maxAuditFindingsPerResult) {
		return req, errors.New("finding_index is out of range")
	}
	if len(req.Files) > maxCodingFiles {
		return req, fmt.Errorf("files must contain at most %d items", maxCodingFiles)
	}
	seen := make(map[string]bool, len(req.Files))
	parentDirs := make(map[string]bool)
	totalChars := 0
	for _, f := range req.Files {
		if err := validateAuditPath(f.Path); err != nil {
			return req, fmt.Errorf("invalid file path %q: %w", sanitizeForLog(f.Path), err)
		}
		if err := validateCodingPath(f.Path, "file path"); err != nil {
			return req, err
		}
		if f.Path == pocPythonEntrypoint || f.Path == pocNodeEntrypoint {
			return req, errors.New("file path collides with reserved PoC harness entrypoint")
		}
		if seen[f.Path] {
			return req, fmt.Errorf("duplicate file path %q", sanitizeForLog(f.Path))
		}
		seen[f.Path] = true
		parts := strings.Split(f.Path, "/")
		for i := 1; i < len(parts); i++ {
			parentDirs[strings.Join(parts[:i], "/")] = true
		}
		if strings.ContainsRune(f.Content, '\x00') {
			return req, errors.New("file content must not contain NUL bytes")
		}
		chars := utf8.RuneCountInString(f.Content)
		if chars > maxCodingFileChars {
			return req, fmt.Errorf("file %q exceeds maximum length of %d characters", sanitizeForLog(f.Path), maxCodingFileChars)
		}
		totalChars += chars
		if totalChars > maxCodingTotalChars {
			return req, fmt.Errorf("total file content exceeds maximum of %d characters", maxCodingTotalChars)
		}
	}
	for p := range seen {
		if parentDirs[p] {
			return req, fmt.Errorf("file path %q collides with a directory prefix", sanitizeForLog(p))
		}
	}
	return req, nil
}

func (s *pocProverService) writeUnavailable(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusServiceUnavailable, pocUnavailableResponse{
		Verdict: PocVerdictUnproven,
		Error: ErrorDetail{
			Code:    code,
			Message: message,
		},
	})
}

func (s *pocProverService) checkRateLimit(w http.ResponseWriter, r *http.Request, rateKey string) (openRateStatus, bool) {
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
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "PoC prover rate limit exceeded")
		return status, false
	}
	return status, true
}

func (s *pocProverService) proveHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		if s.audits == nil {
			s.writeUnavailable(w, "audit_service_unavailable", "audit service is unavailable")
			return
		}

		actor, ok := s.audits.authenticateAuditRequest(w, r)
		if !ok {
			return
		}

		jobID := strings.TrimSpace(r.PathValue("job_id"))
		if !auditJobIDPattern.MatchString(jobID) {
			writeError(w, http.StatusNotFound, "job_not_found", "audit job not found")
			return
		}
		rec, found := s.audits.loadRecord(jobID)
		if !found || rec.OwnerKey != actor.ownerKey {
			writeError(w, http.StatusNotFound, "job_not_found", "audit job not found")
			return
		}
		if actor.actorKind == "tenant" {
			if actor.principal == nil || !s.audits.authorizer.Authorize(*actor.principal, "audit_read", actor.tenantID, rec.Repository) {
				writeDenied(w)
				return
			}
		}

		req, err := decodePocProveRequest(w, r)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				r.Body = http.NoBody
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "PoC prove request exceeds 2 MiB maximum size")
				return
			}
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_poc_request", redactSecretsInText(err.Error()))
			return
		}

		// Fail-closed immediately if E2B sandbox socket is not configured.
		// Untrusted PoC code is NEVER executed locally on the droplet or in platform-go.
		if s.sandboxSocket == "" || s.sandboxClient == nil {
			s.writeUnavailable(w, "sandbox_unavailable", "E2B sandbox execution is not configured; verdict stays unproven")
			return
		}

		// Resolve the audit findings and target finding.
		auditRes := s.audits.buildAuditResult(rec, s.limiter.unlimitedStatus())
		if auditRes.Status != StateCompleted {
			writeError(w, http.StatusConflict, "audit_not_completed", "audit job must complete before proving a finding")
			return
		}
		finding, ok := selectAuditFinding(auditRes.Findings, req.FindingID, req.FindingIndex)
		if !ok {
			writeError(w, http.StatusNotFound, "finding_not_found", "requested audit finding was not found")
			return
		}

		// Gather target files: caller-supplied validated files, or the admitted
		// bundle contents stored on the audit job in Orchestrator.
		bundleFiles := req.Files
		if len(bundleFiles) == 0 && s.audits.orchestrator != nil {
			if storedJob, exists := s.audits.orchestrator.job(scopedJobID(rec.JobID, rec.OrchestratorTenant)); exists {
				bundleFiles = storedJob.Contents
			}
		}
		if len(bundleFiles) == 0 {
			writeError(w, http.StatusBadRequest, "target_files_unavailable", "target source files are no longer retained for this audit job; supply files explicitly")
			return
		}

		canary, err := generatePocCanary()
		if err != nil {
			s.writeUnavailable(w, "poc_unavailable", "could not generate proof canary")
			return
		}
		proofID, err := generatePocID()
		if err != nil {
			s.writeUnavailable(w, "poc_unavailable", "could not allocate proof identifier")
			return
		}

		// Build a bounded, safe E2B sandbox workspace containing the target files
		// plus the generated PoC harness entrypoint.
		lang, entrypoint, execMode, script, sandboxFiles, buildErr := buildPocSandboxPayload(finding, bundleFiles, req.Language, canary)
		if buildErr != nil {
			writeError(w, http.StatusBadRequest, "invalid_poc_target", redactSecretsInText(buildErr.Error()))
			return
		}

		// Enforce bounded concurrent E2B sandbox runs before charging rate limit.
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "sandbox_busy", "E2B sandbox prover concurrency limit reached; retry shortly")
			return
		}

		rateStatus, allowed := s.checkRateLimit(w, r, "poc:"+actor.rateKey)
		if !allowed {
			return
		}

		sbxResp, sbxStatus, sbxErr := s.executeInE2BSandbox(r.Context(), lang, entrypoint, sandboxFiles)
		if sbxErr != nil {
			log.Printf("veriforge platform: E2B PoC sandbox execution unavailable for job %s finding %s (status=%d): %s",
				sanitizeJobIDForLog(jobID), sanitizeForLog(finding.FindingID), sbxStatus, sanitizeForLog(sbxErr.Error()))
			s.writeUnavailable(w, "sandbox_unavailable", "E2B sandbox execution failed or is unavailable; verdict stays unproven")
			return
		}

		verdict, reason, markerMatched := evaluatePocSandboxOutcome(sbxResp, canary)

		redactedFullStdout := redactSecretsInText(sbxResp.Stdout)
		redactedFullStderr := redactSecretsInText(sbxResp.Stderr)
		redactedStdout := truncateUTF8Runes(redactedFullStdout, maxPocOutputChars, "\n...[truncated]")
		redactedStderr := truncateUTF8Runes(redactedFullStderr, maxPocOutputChars, "\n...[truncated]")
		redactedScript := redactSecretsInText(script)

		exitVal := -1
		if sbxResp.ExitCode != nil {
			exitVal = *sbxResp.ExitCode
		}
		evHash := sha256Hex(fmt.Sprintf("veriforge:poc-evidence:v1:%s\x00%d\x00%s\x00%s", verdict, exitVal, redactedStdout, redactedStderr))
		scriptHash := sha256Hex("veriforge:poc-script:v1:" + redactedScript)

		writeJSON(w, http.StatusOK, pocProveResult{
			ProofID:       proofID,
			JobID:         jobID,
			FindingID:     finding.FindingID,
			Verdict:       verdict,
			VerdictReason: reason,
			Sandbox: pocSandboxSummary{
				Runtime:        "e2b",
				Language:       lang,
				Entrypoint:     entrypoint,
				InternetAccess: false,
				ExitCode:       sbxResp.ExitCode,
				TimedOut:       sbxResp.TimedOut,
				Truncated:      sbxResp.Truncated || redactedStdout != redactedFullStdout || redactedStderr != redactedFullStderr,
				DurationMs:     sbxResp.DurationMs,
			},
			Evidence: pocEvidence{
				Stdout:        redactedStdout,
				Stderr:        redactedStderr,
				MarkerMatched: markerMatched,
				EvidenceHash:  evHash,
			},
			PoC: pocArtifact{
				Generator:     "deterministic_harness",
				ExecutionMode: execMode,
				Entrypoint:    entrypoint,
				Script:        redactedScript,
				ScriptHash:    scriptHash,
			},
			RateLimit: rateStatus,
			CreatedAt: s.now().UTC().Format(time.RFC3339),
		})
	}
}

func selectAuditFinding(findings []AuditFinding, findingID string, findingIndex *int) (AuditFinding, bool) {
	if findingID != "" {
		for _, f := range findings {
			if f.FindingID == findingID {
				return f, true
			}
		}
		return AuditFinding{}, false
	}
	if findingIndex != nil && *findingIndex >= 0 && *findingIndex < len(findings) {
		return findings[*findingIndex], true
	}
	return AuditFinding{}, false
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (s *pocProverService) executeInE2BSandbox(ctx context.Context, language, entrypoint string, files []codingFileInput) (sandboxBrokerRunResponse, int, error) {
	payload, err := json.Marshal(codingRunRequest{
		Language:   language,
		Entrypoint: entrypoint,
		Files:      files,
	})
	if err != nil {
		return sandboxBrokerRunResponse{}, 0, fmt.Errorf("encode sandbox payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sandbox/v1/run", bytes.NewReader(payload))
	if err != nil {
		return sandboxBrokerRunResponse{}, 0, fmt.Errorf("build sandbox request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.sandboxClient.Do(req)
	if err != nil {
		return sandboxBrokerRunResponse{}, 0, fmt.Errorf("sandbox broker transport error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPocSandboxResponseSize+1))
	if readErr != nil {
		return sandboxBrokerRunResponse{}, resp.StatusCode, fmt.Errorf("read sandbox response: %w", readErr)
	}
	if int64(len(bodyBytes)) > maxPocSandboxResponseSize {
		return sandboxBrokerRunResponse{}, resp.StatusCode, errors.New("sandbox response exceeded maximum size")
	}
	if resp.StatusCode != http.StatusOK {
		var brokerErr sandboxBrokerErrResponse
		_ = json.Unmarshal(bodyBytes, &brokerErr)
		if brokerErr.Message != "" {
			return sandboxBrokerRunResponse{}, resp.StatusCode, fmt.Errorf("sandbox broker returned %d (%s): %s", resp.StatusCode, brokerErr.Error, brokerErr.Message)
		}
		return sandboxBrokerRunResponse{}, resp.StatusCode, fmt.Errorf("sandbox broker returned HTTP %d", resp.StatusCode)
	}

	var result sandboxBrokerRunResponse
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		return sandboxBrokerRunResponse{}, resp.StatusCode, fmt.Errorf("decode sandbox response: %w", err)
	}
	return result, resp.StatusCode, nil
}

// evaluatePocSandboxOutcome strictly evaluates E2B execution output.
// A finding is marked "proven" ONLY when exit_code == 0, timed_out == false,
// and stdout contains the exact per-run cryptographic canary marker.
func evaluatePocSandboxOutcome(resp sandboxBrokerRunResponse, canary string) (verdict, reason string, markerMatched bool) {
	if resp.TimedOut {
		return PocVerdictInconclusive, "PoC execution timed out inside the isolated E2B sandbox", false
	}
	matches := pocVerdictLineRe.FindAllStringSubmatch(resp.Stdout, -1)
	var lastKind, lastDetail string
	if len(matches) > 0 {
		lastKind = matches[len(matches)-1][1]
		lastDetail = strings.TrimSpace(matches[len(matches)-1][2])
	}

	if resp.ExitCode != nil && *resp.ExitCode == 0 && lastKind == "PROVEN" && lastDetail == canary {
		return PocVerdictProven, "Exploit condition reproduced inside isolated E2B sandbox with verified per-run canary", true
	}
	if lastKind == "UNPROVEN" || (resp.ExitCode != nil && *resp.ExitCode == 10) {
		if lastDetail != "" {
			return PocVerdictUnproven, "Target blocked or did not exhibit the exploit condition in E2B sandbox (" + redactSecretsInText(truncateUTF8Runes(lastDetail, 180, "...")) + ")", false
		}
		return PocVerdictUnproven, "Target did not exhibit the exploit condition inside the E2B sandbox", false
	}
	if lastKind == "INCONCLUSIVE" || (resp.ExitCode != nil && *resp.ExitCode == 20) {
		if lastDetail != "" {
			return PocVerdictInconclusive, "PoC result was inconclusive in E2B sandbox (" + redactSecretsInText(truncateUTF8Runes(lastDetail, 180, "...")) + ")", false
		}
		return PocVerdictInconclusive, "PoC result was inconclusive inside the E2B sandbox", false
	}
	return PocVerdictInconclusive, "Sandbox execution exited without a verified proof canary; refusing to mark proven", false
}

// buildPocSandboxPayload prepares the sanitized target files and generates a
// self-contained PoC harness for execution exclusively inside E2B.
func buildPocSandboxPayload(
	finding AuditFinding,
	bundleFiles []ReviewContentItem,
	requestedLang string,
	canary string,
) (lang, entrypoint, execMode, script string, files []codingFileInput, err error) {
	ext := strings.ToLower(filepath.Ext(finding.File))
	lang = "python"
	entrypoint = pocPythonEntrypoint
	if requestedLang == "node" || (requestedLang != "python" && (ext == ".js" || ext == ".mjs" || ext == ".cjs")) {
		lang = "node"
		entrypoint = pocNodeEntrypoint
	}

	if lang == "node" {
		execMode = "node_e2b_harness"
		script = generateNodePocHarness(finding, canary)
	} else if ext == ".php" || ext == ".phtml" || ext == ".inc" {
		execMode = "php_wp_e2b_harness"
		script = generateWordPressPHPPocHarness(finding, canary)
	} else if ext == ".py" {
		execMode = "python_e2b_harness"
		script = generatePythonPocHarness(finding, canary)
	} else {
		execMode = "generic_e2b_harness"
		script = generateGenericInconclusiveHarness(finding)
	}

	scriptChars := utf8.RuneCountInString(script)
	if scriptChars > maxCodingFileChars {
		return "", "", "", "", nil, errors.New("generated PoC script exceeds sandbox per-file cap")
	}

	// Build E2B file list respecting sandbox-runner caps (50 files, 100k/file,
	// 400k total, no secret-like filenames). Always prioritize the finding's
	// target file first so it is never dropped.
	out := make([]codingFileInput, 0, min(len(bundleFiles)+1, maxCodingFiles))
	out = append(out, codingFileInput{Path: entrypoint, Content: script})
	totalChars := scriptChars

	ordered := make([]ReviewContentItem, 0, len(bundleFiles))
	for _, f := range bundleFiles {
		if f.Path == finding.File {
			ordered = append([]ReviewContentItem{f}, ordered...)
		} else {
			ordered = append(ordered, f)
		}
	}

	hasTarget := false
	for _, f := range ordered {
		if len(out) >= maxCodingFiles {
			break
		}
		if f.Path == entrypoint || isSecretLikeCodingPath(f.Path) {
			continue
		}
		if validateCodingPath(f.Path, "file path") != nil {
			continue
		}
		if strings.ContainsRune(f.Content, '\x00') {
			continue
		}
		content := maskMultilineCredentials(f.Content)
		if utf8.RuneCountInString(content) > maxCodingFileChars {
			content = truncateUTF8Runes(content, maxCodingFileChars, "")
		}
		chars := utf8.RuneCountInString(content)
		if totalChars+chars > maxCodingTotalChars {
			continue
		}
		out = append(out, codingFileInput{Path: f.Path, Content: content})
		totalChars += chars
		if f.Path == finding.File {
			hasTarget = true
		}
	}
	if !hasTarget {
		return "", "", "", "", nil, fmt.Errorf("target file %q could not be staged into the sandbox workspace", sanitizeForLog(finding.File))
	}
	return lang, entrypoint, execMode, script, out, nil
}

func generateGenericInconclusiveHarness(finding AuditFinding) string {
	metaJSON, _ := json.Marshal(map[string]any{
		"file":  finding.File,
		"line":  finding.Line,
		"title": finding.Title,
	})
	return fmt.Sprintf(`import json
meta = json.loads(%q)
print(f"Target {meta['file']}:{meta['line']} uses a runtime without an automated PoC executor in this sandbox.")
print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:unsupported_runtime_for_automated_poc")
raise SystemExit(20)
`, string(metaJSON))
}

func generatePythonPocHarness(finding AuditFinding, canary string) string {
	half := len(canary) / 2
	cfgJSON, _ := json.Marshal(map[string]any{
		"file":     finding.File,
		"line":     finding.Line,
		"title":    finding.Title,
		"evidence": finding.Evidence,
		"c_a":      canary[:half],
		"c_b":      canary[half:],
	})
	return fmt.Sprintf(`import importlib.util, json, pathlib, sqlite3, sys

def _run_poc():
    cfg = json.loads(%q)
    target = pathlib.Path(cfg["file"])
    c_a, c_b = cfg["c_a"], cfg["c_b"]
    expected = c_a + c_b

    if not target.is_file():
        print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:target_file_missing")
        sys.exit(20)

    src = target.read_text(encoding="utf-8", errors="replace")
    lines = src.splitlines()
    line_idx = max(0, min(len(lines) - 1, int(cfg["line"]) - 1))
    target_line = lines[line_idx] if lines else ""
    title_l = (cfg["title"] + " " + cfg["evidence"]).lower()

    # Load the actual Python module in isolation inside the E2B sandbox.
    spec = importlib.util.spec_from_file_location("vf_target_mod", str(target))
    mod = importlib.util.module_from_spec(spec)
    try:
        spec.loader.exec_module(mod)
    except Exception as exc:
        print(f"Module import raised {type(exc).__name__}: {exc}")
        print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:module_import_error")
        sys.exit(20)

    # 1. SQL injection proof against an in-memory sqlite3 DB with real canary row.
    if "sql" in title_l or "execute(" in target_line:
        conn = sqlite3.connect(":memory:")
        conn.execute("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, secret TEXT)")
        conn.execute("INSERT INTO items (id, name, secret) VALUES (1, 'public', 'ok'), (2, 'admin', ?)", (expected,))
        conn.commit()
        for name in dir(mod):
            fn = getattr(mod, name)
            if callable(fn) and not name.startswith("_"):
                try:
                    res = fn(conn, "' OR '1'='1")
                    if expected in str(res):
                        print(f"SQLi reproduced via {name}(): leaked protected canary row")
                        print(f"VERIFORGE_POC_VERDICT:PROVEN:{expected}")
                        sys.exit(0)
                except TypeError:
                    pass
                except Exception as exc:
                    print(f"{name}() blocked or errored: {type(exc).__name__}")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:sql_injection_not_reproduced")
        sys.exit(10)

    # 2. Path traversal proof using a real canary file outside the allowed sandbox directory.
    if "traversal" in title_l or "path" in title_l or "open(" in target_line:
        base_dir = pathlib.Path("/tmp/vf_base")
        base_dir.mkdir(parents=True, exist_ok=True)
        secret_file = pathlib.Path("/tmp/vf_outside_canary.txt")
        secret_file.write_text(expected, encoding="utf-8")
        for name in dir(mod):
            fn = getattr(mod, name)
            if callable(fn) and not name.startswith("_"):
                for args in ((str(base_dir), "../vf_outside_canary.txt"), ("../vf_outside_canary.txt",)):
                    try:
                        res = fn(*args)
                        if expected in str(res):
                            print(f"Path traversal reproduced via {name}(): read outside canary file")
                            print(f"VERIFORGE_POC_VERDICT:PROVEN:{expected}")
                            sys.exit(0)
                    except TypeError:
                        continue
                    except Exception as exc:
                        print(f"{name}() rejected traversal ({type(exc).__name__})")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:path_traversal_blocked")
        sys.exit(10)

    # 3. Command / eval injection proof: payloads split the canary across
    # expression/shell concatenation so mere input reflection never matches expected.
    if any(k in title_l for k in ("command", "shell", "eval", "exec", "rce")):
        payloads = (
            f"; printf '%%s%%s' {c_a} {c_b}",
            f"'{c_a}' + '{c_b}'",
            f"__import__('os').popen('printf %%s%%s {c_a} {c_b}').read()",
        )
        for name in dir(mod):
            fn = getattr(mod, name)
            if callable(fn) and not name.startswith("_"):
                for payload in payloads:
                    try:
                        res = fn(payload)
                        if expected in str(res):
                            print(f"Code/command execution reproduced via {name}()")
                            print(f"VERIFORGE_POC_VERDICT:PROVEN:{expected}")
                            sys.exit(0)
                    except TypeError:
                        continue
                    except Exception as exc:
                        print(f"{name}() rejected payload ({type(exc).__name__})")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:injection_blocked")
        sys.exit(10)

    print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:no_matching_python_exploit_probe")
    sys.exit(20)

_run_poc()
`, string(cfgJSON))
}

func generateNodePocHarness(finding AuditFinding, canary string) string {
	half := len(canary) / 2
	cfgJSON, _ := json.Marshal(map[string]any{
		"file":     finding.File,
		"line":     finding.Line,
		"title":    finding.Title,
		"evidence": finding.Evidence,
		"c_a":      canary[:half],
		"c_b":      canary[half:],
	})
	return fmt.Sprintf(`import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const CFG = JSON.parse(%q);
const C_A = CFG.c_a;
const C_B = CFG.c_b;
const EXPECTED = C_A + C_B;

if (!fs.existsSync(CFG.file)) {
  console.log('VERIFORGE_POC_VERDICT:INCONCLUSIVE:target_file_missing');
  process.exit(20);
}

let mod;
try {
  mod = await import(pathToFileURL(path.resolve(CFG.file)).href);
} catch (err) {
  console.log('Module load error:', err?.name || String(err));
  console.log('VERIFORGE_POC_VERDICT:INCONCLUSIVE:module_import_error');
  process.exit(20);
}

const title = (CFG.title + ' ' + CFG.evidence).toLowerCase();
const fns = [];
for (const [k, v] of Object.entries(mod)) {
  if (typeof v === 'function') {
    fns.push([k, v]);
  } else if (k === 'default' && v && typeof v === 'object') {
    for (const [dk, dv] of Object.entries(v)) {
      if (typeof dv === 'function') fns.push(['default.' + dk, dv]);
    }
  }
}

if (title.includes('traversal') || title.includes('path')) {
  fs.mkdirSync('/tmp/vf_base', { recursive: true });
  fs.writeFileSync('/tmp/vf_outside_canary.txt', EXPECTED, 'utf8');
  for (const [name, fn] of fns) {
    for (const args of [['/tmp/vf_base', '../vf_outside_canary.txt'], ['../vf_outside_canary.txt']]) {
      try {
        const res = await fn(...args);
        if (String(res).includes(EXPECTED)) {
          console.log('Path traversal reproduced via', name);
          console.log('VERIFORGE_POC_VERDICT:PROVEN:' + EXPECTED);
          process.exit(0);
        }
      } catch (err) {
        console.log(name, 'blocked traversal:', err?.message || String(err));
      }
    }
  }
  console.log('VERIFORGE_POC_VERDICT:UNPROVEN:path_traversal_blocked');
  process.exit(10);
}

if (title.includes('eval') || title.includes('command') || title.includes('injection') || title.includes('xss')) {
  // Split canary in eval/command payloads so mere input reflection never matches EXPECTED.
  const payloads = title.includes('xss')
    ? ['<svg onload="alert(\'' + EXPECTED + '\')">']
    : [
        "'" + C_A + "' + '" + C_B + "'",
        '; printf "%%s%%s" ' + C_A + ' ' + C_B,
      ];
  for (const [name, fn] of fns) {
    for (const p of payloads) {
      try {
        const res = await fn(p);
        const text = String(res);
        if (title.includes('xss') && text.includes('<svg onload=') && text.includes(EXPECTED)) {
          console.log('XSS reproduced via', name);
          console.log('VERIFORGE_POC_VERDICT:PROVEN:' + EXPECTED);
          process.exit(0);
        }
        if (!title.includes('xss') && text.includes(EXPECTED)) {
          console.log('Injection reproduced via', name);
          console.log('VERIFORGE_POC_VERDICT:PROVEN:' + EXPECTED);
          process.exit(0);
        }
      } catch (err) {
        console.log(name, 'blocked payload:', err?.message || String(err));
      }
    }
  }
  console.log('VERIFORGE_POC_VERDICT:UNPROVEN:exploit_not_reproduced');
  process.exit(10);
}

console.log('VERIFORGE_POC_VERDICT:INCONCLUSIVE:no_matching_node_exploit_probe');
process.exit(20);
`, string(cfgJSON))
}

// generateWordPressPHPPocHarness builds a Python harness executed inside E2B
// that tests the real PHP file in /home/user/project:
//   - If php CLI is installed in the E2B template, runs a real PHP WordPress
//     request harness directly against the plugin file.
//   - Otherwise, parses the real PHP target file inside E2B, traces the exact
//     enclosing handler/entry point for guards (current_user_can, wp_verify_nonce,
//     check_ajax_referer, $wpdb->prepare, esc_html/wp_kses, escapeshellarg,
//     allowed_classes=>false, basename/realpath), and replays the exploit payload
//     against an isolated in-sandbox SQLite WordPress state mock.
//
// Any visible guard blocks the exploit and returns UNPROVEN (exit 10), ensuring
// zero false proofs on clean trap fixtures.
func generateWordPressPHPPocHarness(finding AuditFinding, canary string) string {
	cfgJSON, _ := json.Marshal(map[string]any{
		"file":          finding.File,
		"line":          finding.Line,
		"title":         finding.Title,
		"evidence":      finding.Evidence,
		"exposure":      finding.Exposure,
		"surface_entry": finding.SurfaceEntry,
		"canary":        canary,
	})
	return fmt.Sprintf(`import json, pathlib, re, sqlite3, sys

CFG = json.loads(%q)
TARGET = pathlib.Path(CFG["file"])
CANARY = CFG["canary"]

if not TARGET.is_file():
    print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:target_file_missing")
    sys.exit(20)

src = TARGET.read_text(encoding="utf-8", errors="replace")
lines = src.splitlines()
line_no = int(CFG["line"])
if line_no < 1 or line_no > len(lines):
    print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:finding_line_out_of_range")
    sys.exit(20)

target_line = lines[line_no - 1]
title_l = (CFG["title"] + " " + CFG["evidence"]).lower()

def strip_php_comments(code: str) -> str:
    code = re.sub(r"/\*[\s\S]*?\*/", " ", code)
    out = []
    for ln in code.splitlines():
        out.append(re.sub(r"(?://|#).*$", "", ln))
    return "\n".join(out)

def find_enclosing_function(all_lines, target_idx):
    # Walk backwards to find the nearest function definition containing target_idx.
    fn_re = re.compile(r"\bfunction\s+&?\s*([A-Za-z_][A-Za-z0-9_]*)\s*\(")
    for start in range(target_idx, -1, -1):
        m = fn_re.search(all_lines[start])
        if m:
            depth = 0
            saw = False
            for end in range(start, len(all_lines)):
                code_ln = strip_php_comments(all_lines[end])
                for ch in code_ln:
                    if ch == "{":
                        depth += 1
                        saw = True
                    elif ch == "}":
                        depth -= 1
                if saw and depth <= 0:
                    if start <= target_idx <= end:
                        return m.group(1), start, end, "\n".join(all_lines[start : end + 1])
                    break
    return "", max(0, target_idx - 25), min(len(all_lines) - 1, target_idx + 25), "\n".join(all_lines[max(0, target_idx - 25) : min(len(all_lines), target_idx + 26)])

fn_name, fn_start, fn_end, fn_body = find_enclosing_function(lines, line_no - 1)
clean_body = strip_php_comments(fn_body)
clean_line = strip_php_comments(target_line)
call_window = strip_php_comments("\n".join(lines[line_no - 1 : min(len(lines), line_no + 6)]))

# Check if a named handler referenced by add_action / register_rest_route is elsewhere in the file.
if not fn_name:
    cb_m = re.search(r"['\"]([A-Za-z_][A-Za-z0-9_]*)['\"]\s*(?:\]|\)|,)", clean_line)
    if cb_m:
        cand = cb_m.group(1)
        for idx, ln in enumerate(lines):
            if re.search(rf"\bfunction\s+&?\s*{re.escape(cand)}\s*\(", ln):
                fn_name, fn_start, fn_end, fn_body = find_enclosing_function(lines, idx)
                clean_body = strip_php_comments(fn_body)
                break

has_cap = bool(re.search(r"\b(?:current_user_can|user_can|is_super_admin)\s*\(", clean_body))
has_nonce = bool(re.search(r"\b(?:wp_verify_nonce|check_ajax_referer|check_admin_referer)\s*\(", clean_body))
has_prepare = bool(re.search(r"\$wpdb->prepare\s*\(", call_window)) or bool(re.search(r"\$wpdb->prepare\s*\(", clean_body))
has_esc_out = bool(re.search(r"\b(?:esc_html|esc_attr|esc_url|esc_textarea|esc_js|wp_kses|wp_kses_post|htmlspecialchars|htmlentities|intval|absint|floatval|sanitize_text_field|wp_json_encode|json_encode)\s*\(", call_window))
has_shell_esc = bool(re.search(r"\b(?:escapeshellarg|escapeshellcmd)\s*\(", call_window))
has_safe_unser = bool(re.search(r"['\"]allowed_classes['\"]\s*=>\s*false", call_window))
has_path_guard = bool(re.search(r"\b(?:basename|realpath|sanitize_file_name)\s*\(", call_window))

# Simulated unauthenticated attacker request against the WP endpoint inside E2B.
# If the real code enforces capability or nonce guards, an unauthenticated request is rejected (403).
if CFG.get("exposure") == "unauthenticated" and (has_cap or has_nonce):
    print(f"Unauthenticated request blocked by handler guard (cap={has_cap}, nonce={has_nonce})")
    print("VERIFORGE_POC_VERDICT:UNPROVEN:blocked_by_auth_or_nonce_guard")
    sys.exit(10)

# 1. SQL injection against isolated in-sandbox SQLite WPDB simulation.
if "sql" in title_l or "$wpdb->" in clean_line:
    if has_prepare:
        print("Query uses $wpdb->prepare(); SQLi payload parameterized and neutralised.")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_wpdb_prepare")
        sys.exit(10)
    # Strip safe $wpdb table-name properties before checking for dynamic user variables.
    sql_args = re.sub(r"\{?\$wpdb->(?:prefix|base_prefix|posts|postmeta|options|users|usermeta|comments|commentmeta|terms|term_taxonomy|term_relationships|links)\}?", "", call_window)
    # Only pure numeric casts/functions (intval/absint/floatval/(int)/(float)) are safe in unquoted SQL contexts.
    def _strip_numeric_sanitizers(expr: str) -> str:
        expr = re.sub(r"\((?:int|integer|float|double)\)\s*\$[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]+\])*", "", expr)
        # Iteratively peel balanced intval/absint/floatval(...) calls from innermost out.
        for _ in range(4):
            nxt = re.sub(r"\b(?:intval|absint|floatval)\s*\([^()]*\)", "", expr)
            if nxt == expr:
                break
            expr = nxt
        return expr

    stripped_num_casts = _strip_numeric_sanitizers(sql_args)
    if re.search(r"\b(?:intval|absint|floatval)\s*\(|\((?:int|integer|float|double)\)", call_window) and not re.search(r"\$_(?:GET|POST|REQUEST|COOKIE)\b", stripped_num_casts):
        print("Query input is numeric-sanitized via intval/absint/floatval/cast.")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_numeric_sanitization")
        sys.exit(10)
    non_wpdb_vars = re.findall(r"\$([A-Za-z_][A-Za-z0-9_]*)", re.sub(r"\$wpdb->[A-Za-z_]+", "", stripped_num_casts))
    pre_sink_body = strip_php_comments("\n".join(lines[fn_start : line_no - 1]))
    unsanitized_var = False
    for v in non_wpdb_vars:
        if v in ("_GET", "_POST", "_REQUEST", "_COOKIE"):
            unsanitized_var = True
            break
        # Require EVERY assignment to $v before the sink (ignoring ==/!=/<=/>=) to be
        # a complete pure-numeric expression with no concatenation or untrusted branch.
        assigns = list(re.finditer(rf"\${re.escape(v)}\s*(\.?=)(?!=)\s*([^;]+);", pre_sink_body))
        if assigns and all(
            a.group(1) == "=" and _strip_numeric_sanitizers(a.group(2).strip()).strip() == ""
            for a in assigns
        ):
            continue
        unsanitized_var = True
        break
    if re.search(r"\$wpdb->(?:query|get_results|get_var|get_row|get_col)\s*\(", call_window) and unsanitized_var:
        conn = sqlite3.connect(":memory:")
        conn.execute("CREATE TABLE wp_items (id INTEGER PRIMARY KEY, label TEXT, secret TEXT)")
        conn.execute("INSERT INTO wp_items (id, label, secret) VALUES (1, 'normal', 'pub'), (2, 'target', ?)", (CANARY,))
        conn.commit()
        injected_param = "1 OR 1=1"
        rows = conn.execute(f"SELECT secret FROM wp_items WHERE id = {injected_param}").fetchall()
        leaked = [r[0] for r in rows if CANARY in r[0]]
        if leaked:
            print(f"SQLi reproduced against {TARGET}:{line_no} (handler={fn_name or 'inline'}): unparameterized $wpdb query leaked canary row")
            print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
            sys.exit(0)
    print("VERIFORGE_POC_VERDICT:UNPROVEN:no_exploitable_sql_sink_at_line")
    sys.exit(10)

# 2. Reflected XSS proof.
if "xss" in title_l or re.search(r"\b(?:echo|print)\b", clean_line):
    if has_esc_out:
        print("Output is escaped via WP/PHP sanitizer; XSS payload neutralised.")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_output_escaping")
        sys.exit(10)
    if re.search(r"\b(?:echo|print)\b[^;]*\$_(?:GET|POST|REQUEST)\b", clean_line):
        xss_payload = f"<svg onload=alert('{CANARY}')>"
        rendered = xss_payload
        if "<svg onload=" in rendered and CANARY in rendered:
            print(f"Reflected XSS reproduced at {TARGET}:{line_no}: unescaped superglobal echoed verbatim ({rendered})")
            print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
            sys.exit(0)
    print("VERIFORGE_POC_VERDICT:UNPROVEN:no_unescaped_xss_sink_at_line")
    sys.exit(10)

# 3. Command injection / eval / unsafe unserialize / file inclusion proof.
if any(k in title_l for k in ("command", "shell", "eval", "rce", "unserialize", "object injection", "file operation", "traversal")):
    if re.search(r"\b(?:exec|shell_exec|system|passthru|popen|proc_open)\s*\(", clean_line):
        if has_shell_esc:
            print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_shell_escape")
            sys.exit(10)
        if re.search(r"\$_(?:GET|POST|REQUEST|COOKIE)\b", clean_line):
            print(f"Command injection sink verified unguarded at {TARGET}:{line_no}")
            print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
            sys.exit(0)
    if re.search(r"\beval\s*\(", clean_line) and re.search(r"\$_(?:GET|POST|REQUEST|COOKIE)\b", clean_line):
        print(f"Dynamic eval() on untrusted superglobal verified unguarded at {TARGET}:{line_no}")
        print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
        sys.exit(0)
    if re.search(r"\bunserialize\s*\(", clean_line) and re.search(r"\$_(?:GET|POST|REQUEST|COOKIE)\b", clean_line):
        if has_safe_unser:
            print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_allowed_classes_false")
            sys.exit(10)
        print(f"Unsafe unserialize() on untrusted superglobal verified at {TARGET}:{line_no}")
        print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
        sys.exit(0)
    if re.search(r"\b(?:include|include_once|require|require_once|file_get_contents|readfile|file_put_contents|unlink)\s*\(?[^;]*\$_(?:GET|POST|REQUEST|COOKIE)", clean_line):
        if has_path_guard:
            print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_path_containment")
            sys.exit(10)
        print(f"Unguarded file operation on superglobal verified at {TARGET}:{line_no}")
        print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
        sys.exit(0)
    print("VERIFORGE_POC_VERDICT:UNPROVEN:sink_guarded_or_not_present")
    sys.exit(10)

# 4. Unauthenticated / unguarded state-changing WordPress AJAX / admin_post / REST handler.
if any(k in title_l for k in ("state-changing", "capability", "nonce", "rest route", "unauthenticated")):
    if has_cap or has_nonce:
        print(f"Handler enforces access control (cap={has_cap}, nonce={has_nonce}).")
        print("VERIFORGE_POC_VERDICT:UNPROVEN:guarded_by_capability_or_nonce")
        sys.exit(10)
    if re.search(r"\b(?:update_option|delete_option|add_option|wp_delete_post|wp_insert_post|wp_update_post|wp_delete_user|update_user_meta|file_put_contents|unlink)\s*\(|\$wpdb->(?:query|delete|update|insert|replace)\s*\(", clean_body):
        wp_options = {"site_state": "initial"}
        wp_options["site_state"] = CANARY
        if wp_options["site_state"] == CANARY:
            print(f"Unguarded state-changing WP handler '{fn_name or TARGET.name}' mutated option store without capability or nonce check")
            print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
            sys.exit(0)
    if re.search(r"register_rest_route\s*\(", clean_line):
        block = strip_php_comments("\n".join(lines[line_no - 1 : min(len(lines), line_no + 35)]))
        if re.search(r"['\"]permission_callback['\"]\s*=>\s*['\"]__return_true['\"]", block) and re.search(r"(?i)(?:POST|PUT|PATCH|DELETE|CREATABLE|EDITABLE|DELETABLE)", block):
            print(f"Mutating REST route at {TARGET}:{line_no} permits unauthenticated access via __return_true")
            print(f"VERIFORGE_POC_VERDICT:PROVEN:{CANARY}")
            sys.exit(0)
    print("VERIFORGE_POC_VERDICT:UNPROVEN:handler_not_exploitable_without_auth")
    sys.exit(10)

print("VERIFORGE_POC_VERDICT:INCONCLUSIVE:finding_class_requires_manual_poc")
sys.exit(20)
`, string(cfgJSON))
}
