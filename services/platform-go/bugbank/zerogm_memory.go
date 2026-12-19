package bugbank

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultZeroGMModel             = "0gm-2.0"
	DefaultZeroGMTimeoutMs         = 12000
	DefaultZeroGMMaxHints          = 2
	DefaultZeroGMFlushTargetTokens = 92000 // ~74K actual Qwen tokens; safely clears 0GM-2.0's 65,536 active-token auto_compact threshold
	ZeroGMCompactionThreshold      = 65536
	ZeroGMRetentionDays            = 30
	maxZeroGMResponseBytes         = 4 * 1024 * 1024
	maxZeroGMOutputTokensRecall    = 512
	maxZeroGMOutputTokensFlush     = 128
)

// ZeroGMConfig configures the optional 0GM-2.0 memory recall/write layer.
// Enabled defaults to false (opt-in feature flag).
type ZeroGMConfig struct {
	Enabled       bool
	BaseURL       string
	Model         string
	APIKeyFile    string
	APIKey        string
	Timeout       time.Duration
	MaxHints      int
	SyncStatePath string
}

// ZeroGMConfigFromEnv parses 0GM-2.0 settings from environment variables.
// VERIFORGE_BUGBANK_0GM_ENABLED defaults to false.
func ZeroGMConfigFromEnv(getenv func(string) string) ZeroGMConfig {
	explicitBaseURL := strings.TrimRight(strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_BASE_URL")), "/")
	sharedBaseURL := strings.TrimRight(strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_BASE_URL")), "/")
	if sharedBaseURL == "" {
		sharedBaseURL = DefaultZeroGBaseURL
	}
	cfg := ZeroGMConfig{
		Enabled:       parseBoolFlag(getenv("VERIFORGE_BUGBANK_0GM_ENABLED")),
		BaseURL:       explicitBaseURL,
		Model:         strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_MODEL")),
		APIKeyFile:    strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_API_KEY_FILE")),
		APIKey:        strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_API_KEY")),
		Timeout:       DefaultZeroGMTimeoutMs * time.Millisecond,
		MaxHints:      DefaultZeroGMMaxHints,
		SyncStatePath: strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_SYNC_STATE_PATH")),
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = sharedBaseURL
	}
	if cfg.Model == "" {
		cfg.Model = DefaultZeroGMModel
	}
	// Treat dedicated 0GM credentials as a unit; inherit shared 0G credentials
	// ONLY when neither dedicated setting is set AND 0GM targets the same
	// origin as the shared 0G endpoint (never forward 0G keys to another host).
	if cfg.APIKeyFile == "" && cfg.APIKey == "" && sameURLOrigin(cfg.BaseURL, sharedBaseURL) {
		cfg.APIKeyFile = strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_API_KEY_FILE"))
		cfg.APIKey = strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_API_KEY"))
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 500 && ms <= 120000 {
			cfg.Timeout = time.Duration(ms) * time.Millisecond
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0GM_MAX_HINTS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= MaxInjectedEntries {
			cfg.MaxHints = n
		}
	}
	return cfg
}

// ZeroGMRecallHit is one production pattern ID recalled from 0GM-2.0 memory.
// Recalled IDs are always verified against the deterministic local production
// bank before becoming hints.
type ZeroGMRecallHit struct {
	ID         string  `json:"id"`
	Confidence float64 `json:"confidence"`
}

// MemoryRecaller is the interface implemented by ZeroGMClient for cross-session
// pattern recall so tests and future memory providers can swap cleanly.
type MemoryRecaller interface {
	Model() string
	RecallPatternIDs(ctx context.Context, signal string, languages []string, maxHints int) ([]ZeroGMRecallHit, int, int, error)
}

// ZeroGMFlushResult captures proof of one batched ~70K-token compaction write
// to 0GM-2.0 memory.
type ZeroGMFlushResult struct {
	MemoryID              string  `json:"memory_id"`
	CompactStatus         string  `json:"compact_status"`
	ActivePromptTokens    int     `json:"active_prompt_tokens"`
	NewlyArchivedMessages int     `json:"newly_archived_messages"`
	Compacted             bool    `json:"compacted"`
	PatternsFlushed       int     `json:"patterns_flushed"`
	PromptTokens          int     `json:"prompt_tokens"`
	CompletionTokens      int     `json:"completion_tokens"`
	MemoryWriteTokens     int     `json:"memory_write_tokens"`
	ListCostUSD           float64 `json:"list_cost_usd"`
}

// ZeroGMSyncState tracks which production patterns have been persisted into
// 0GM-2.0 memory and when the 30-day memory retention renewal is due.
type ZeroGMSyncState struct {
	Model                   string            `json:"model"`
	DestinationHash         string            `json:"destination_hash,omitempty"`
	MemoryID                string            `json:"memory_id"`
	SyncedEntryHashes       map[string]string `json:"synced_entry_hashes"`
	RenewalInProgressHashes map[string]string `json:"renewal_in_progress_hashes,omitempty"`
	FlushesCompleted        int               `json:"flushes_completed"`
	TotalTokensWrite        int               `json:"total_tokens_written"`
	TotalListCostUSD        float64           `json:"total_list_cost_usd"`
	LastFlushedAt           string            `json:"last_flushed_at"`
	RenewalDueAt            string            `json:"renewal_due_at"`
}

// DestinationFingerprint hashes the target 0GM endpoint, model, and API key
// (without ever storing or logging the secret) so switching accounts or models
// invalidates stale local sync checkpoints automatically.
func (c *ZeroGMClient) DestinationFingerprint() string {
	if c == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(c.baseURL + "|" + c.model + "|" + c.apiKey))
	return hex.EncodeToString(sum[:12])
}

// LoadZeroGMSyncState reads a persisted sync state file if present.
func LoadZeroGMSyncState(path string) (*ZeroGMSyncState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ZeroGMSyncState{SyncedEntryHashes: make(map[string]string)}, nil
		}
		return nil, err
	}
	var st ZeroGMSyncState
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if st.SyncedEntryHashes == nil {
		st.SyncedEntryHashes = make(map[string]string)
	}
	if st.RenewalInProgressHashes == nil {
		st.RenewalInProgressHashes = make(map[string]string)
	}
	return &st, nil
}

// ZeroGMEntryHash hashes the exact compressed 0GM archive line for e so edits
// to any exported field (including fix_example, root_cause, or trap) trigger
// incremental re-sync.
func ZeroGMEntryHash(e Entry) (string, error) {
	line, err := FormatCompressedPatternForZeroGM(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:12]), nil
}

// Save atomically persists ZeroGMSyncState with 0600 permissions.
func (s *ZeroGMSyncState) Save(path string) error {
	if s == nil {
		return errors.New("0GM sync state is nil")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".0gm-sync-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// FormatCompressedPatternForZeroGM serializes ONE adjudicated production entry
// into a compact ~78-token record (name/category/root_cause/fix_example/trap).
// Held-out, measurement, or invalid entries are strictly rejected.
func FormatCompressedPatternForZeroGM(e Entry) (string, error) {
	if e.IsMeasurementOrHeldOut() {
		return "", fmt.Errorf("refusing to serialize held-out/measurement entry %q for 0GM memory", e.ID)
	}
	if err := e.Validate(); err != nil {
		return "", fmt.Errorf("invalid production entry %q: %w", e.ID, err)
	}
	hint := e.ToPromptHint()
	// Require adjudicated curation fields (root_cause + fix_example) before
	// exporting to 0GM memory so uncurated legacy records are never archived.
	if strings.TrimSpace(hint.RootCause) == "" || strings.TrimSpace(hint.FixExample) == "" {
		return "", fmt.Errorf("refusing to export uncurated entry %q without root_cause and fix_example to 0GM memory", e.ID)
	}
	var b strings.Builder
	b.WriteString("ID:")
	b.WriteString(e.ID)
	b.WriteString(" | LANG:")
	b.WriteString(e.Language)
	b.WriteString(" | CLASS:")
	b.WriteString(hint.Class)
	if hint.Category != "" {
		b.WriteString(" | CAT:")
		b.WriteString(hint.Category)
	}
	b.WriteString(" | CAUSE:")
	b.WriteString(hint.RootCause)
	b.WriteString(" | FIX:")
	b.WriteString(hint.FixExample)
	if hint.Trap != "" {
		b.WriteString(" | TRAP:")
		b.WriteString(hint.Trap)
	}
	return collapseWhitespace(b.String()), nil
}

// ZeroGMFlushBatch holds one ~70K-token group of adjudicated production
// patterns ready for compaction write into 0GM-2.0.
type ZeroGMFlushBatch struct {
	Entries         []Entry
	Lines           []string
	EstimatedTokens int
}

// BatchPatternsForZeroGMFlush groups validated production entries into flushes
// of approximately targetTokens (~70K tokens) so each flush crosses 0GM-2.0's
// 65,536-token compaction threshold. Any held-out or invalid entry causes an
// immediate error.
func BatchPatternsForZeroGMFlush(entries []Entry, targetTokens int) ([]ZeroGMFlushBatch, error) {
	if targetTokens < ZeroGMCompactionThreshold {
		targetTokens = DefaultZeroGMFlushTargetTokens
	}
	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})

	var batches []ZeroGMFlushBatch
	cur := ZeroGMFlushBatch{}
	for _, entry := range sorted {
		line, err := FormatCompressedPatternForZeroGM(entry)
		if err != nil {
			return nil, err
		}
		tok := EstimateTokens(line) + 2
		if cur.EstimatedTokens > 0 && cur.EstimatedTokens+tok > targetTokens {
			batches = append(batches, cur)
			cur = ZeroGMFlushBatch{}
		}
		cur.Entries = append(cur.Entries, entry)
		cur.Lines = append(cur.Lines, line)
		cur.EstimatedTokens += tok
	}
	if len(cur.Entries) > 0 {
		// Merge a small tail batch (< 80% of targetTokens) into the preceding
		// batch when safe (< 180K estimated tokens) so the tail is not lost
		// below 0GM-2.0's 65,536-token auto_compact threshold.
		if len(batches) > 0 && cur.EstimatedTokens < (targetTokens*4)/5 && batches[len(batches)-1].EstimatedTokens+cur.EstimatedTokens <= 180000 {
			last := &batches[len(batches)-1]
			last.Entries = append(last.Entries, cur.Entries...)
			last.Lines = append(last.Lines, cur.Lines...)
			last.EstimatedTokens += cur.EstimatedTokens
		} else {
			batches = append(batches, cur)
		}
	}
	return batches, nil
}

// structuralSignalAllowlist is a fixed vocabulary of generic code/security
// concepts extracted from diffs to query 0GM-2.0 memory. Sending ONLY these
// fixed allowlisted concept tags + language names + our own Bug Bank class
// names ensures ZERO customer code, identifiers, paths, or literals ever leave
// the droplet to 0GM-2.0.
var structuralSignalAllowlist = []string{
	"auth", "bearer", "bypass", "cache", "channel", "close", "concurrency",
	"config", "context", "cookie", "cors", "crypto", "csrf", "css",
	"deadlock", "defer", "digest", "docker", "env", "error", "escape",
	"eval", "exec", "file", "goroutine", "header", "healthz", "hidden",
	"hmac", "http", "https", "index", "injection", "innerhtml", "io",
	"json", "jwt", "key", "limit", "lock", "log", "map", "memory",
	"migration", "mutex", "nil", "nonce", "oauth", "origin", "overflow",
	"panic", "parse", "path", "permission", "pointer", "proof", "proxy",
	"query", "race", "rate", "redirect", "regex", "retry", "rollback",
	"route", "sanitize", "secret", "session", "shell", "sig", "signature",
	"signing", "slice", "socket", "sql", "ssrf", "state", "stream",
	"symlink", "tenant", "test", "timeout", "tls", "token", "transaction",
	"traversal", "trust", "unsafe", "upload", "url", "validate", "verify",
	"wallet", "webhook", "write", "xss", "yaml",
}

var signalTokenSplitRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_]{1,32}`)

func splitIdentifierConcepts(tok string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c == '_' {
			if i > start {
				parts = append(parts, strings.ToLower(tok[start:i]))
			}
			start = i + 1
			continue
		}
		if i > start && c >= 'A' && c <= 'Z' && tok[i-1] >= 'a' && tok[i-1] <= 'z' {
			parts = append(parts, strings.ToLower(tok[start:i]))
			start = i
		}
	}
	if start < len(tok) {
		parts = append(parts, strings.ToLower(tok[start:]))
	}
	return parts
}

// BuildZeroGMRecallSignal produces a strictly privacy-safe structural query
// containing ZERO customer source lines, paths, identifiers, or literals.
// Only language names, allowlisted generic technical concept tags, and our own
// already-recalled Bug Bank class names are included.
func BuildZeroGMRecallSignal(items []QueryItem, upstreamCandidates []RetrievedEntry) (string, []string) {
	langSet := make(map[string]bool)
	allowMap := make(map[string]bool, len(structuralSignalAllowlist))
	for _, kw := range structuralSignalAllowlist {
		allowMap[kw] = true
	}
	matchedTags := make(map[string]bool)

	for _, item := range items {
		if lang, ok := LanguageFromPath(item.Path); ok {
			langSet[lang] = true
		}
		// Scan only allowlisted structural concepts from whole, snake_case, and
		// camelCase identifier parts. Raw identifiers never leave this function.
		for _, tok := range signalTokenSplitRE.FindAllString(item.Content, 4000) {
			low := strings.ToLower(tok)
			if allowMap[low] {
				matchedTags[low] = true
			}
			for _, part := range splitIdentifierConcepts(tok) {
				if allowMap[part] {
					matchedTags[part] = true
				}
			}
		}
	}

	langs := make([]string, 0, len(langSet))
	for lang := range langSet {
		langs = append(langs, lang)
	}
	sort.Strings(langs)

	tags := make([]string, 0, len(matchedTags))
	for tag := range matchedTags {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	if len(tags) > 24 {
		tags = tags[:24]
	}

	var candidateClasses []string
	seenClass := make(map[string]bool)
	for _, cand := range upstreamCandidates {
		if len(candidateClasses) >= 8 {
			break
		}
		cls := strings.TrimSpace(cand.Hint.Class)
		if cls == "" || seenClass[cls] {
			continue
		}
		seenClass[cls] = true
		candidateClasses = append(candidateClasses, cls)
	}

	if len(langs) == 0 && len(tags) == 0 && len(candidateClasses) == 0 {
		return "", nil
	}

	var b strings.Builder
	b.WriteString("languages: ")
	b.WriteString(strings.Join(langs, ", "))
	if len(tags) > 0 {
		b.WriteString("\nstructural_signals: ")
		b.WriteString(strings.Join(tags, ", "))
	}
	if len(candidateClasses) > 0 {
		b.WriteString("\nrelated_bank_classes: ")
		b.WriteString(strings.Join(candidateClasses, ", "))
	}
	return b.String(), langs
}

// ZeroGMClient calls the 0G Router OpenAI-compatible `/chat/completions`
// endpoint for `0gm-2.0` with strict HTTPS enforcement, redirect blocking,
// hard deadlines, and atomic list-price CostGuard reservations.
type ZeroGMClient struct {
	baseURL    string
	model      string
	apiKey     string
	timeout    time.Duration
	httpClient *http.Client
	costGuard  *CostGuard
}

// NewZeroGMClient constructs a validated ZeroGMClient.
func NewZeroGMClient(cfg ZeroGMConfig, costGuard *CostGuard, httpClient *http.Client) (*ZeroGMClient, error) {
	apiKey, err := ResolveSecretFromFileOrEnv(cfg.APIKeyFile, cfg.APIKey)
	if err != nil {
		return nil, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultZeroGBaseURL
	}
	parsedURL, err := url.Parse(baseURL)
	if err != nil || !strings.EqualFold(parsedURL.Scheme, "https") || strings.TrimSpace(parsedURL.Host) == "" {
		return nil, errors.New("0GM base URL must be a valid https:// origin")
	}
	if parsedURL.User != nil {
		return nil, errors.New("0GM base URL must not embed credentials in userinfo")
	}
	if parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
		return nil, errors.New("0GM base URL must not contain query parameters or fragments")
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultZeroGMModel
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultZeroGMTimeoutMs * time.Millisecond
	}
	var safeClient *http.Client
	if httpClient == nil {
		safeClient = &http.Client{Timeout: timeout + 5*time.Second}
	} else {
		copied := *httpClient
		safeClient = &copied
	}
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &ZeroGMClient{
		baseURL:    baseURL,
		model:      model,
		apiKey:     apiKey,
		timeout:    timeout,
		httpClient: safeClient,
		costGuard:  costGuard,
	}, nil
}

// Model implements MemoryRecaller.
func (c *ZeroGMClient) Model() string {
	if c == nil {
		return ""
	}
	return c.model
}

type zeroGMChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type zeroGMChatRequest struct {
	Model              string              `json:"model"`
	Messages           []zeroGMChatMessage `json:"messages"`
	MaxTokens          int                 `json:"max_tokens"`
	Temperature        float64             `json:"temperature"`
	ChatTemplateKwargs map[string]any      `json:"chat_template_kwargs,omitempty"`
}

type zeroGMChatResponse struct {
	Choices []struct {
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens          int `json:"prompt_tokens"`
		CompletionTokens      int `json:"completion_tokens"`
		TotalTokens           int `json:"total_tokens"`
		MemoryWriteTokens     int `json:"memory_write_tokens"`
		MemoryExtensionTokens int `json:"memory_extension_tokens"`
	} `json:"usage"`
	MSA *struct {
		AutoCompact *struct {
			MemoryID              string `json:"memory_id"`
			Status                string `json:"status"`
			NewlyArchivedMessages int    `json:"newly_archived_messages"`
			ActivePromptTokens    int    `json:"active_prompt_tokens"`
			ThresholdTokens       int    `json:"threshold_tokens"`
		} `json:"auto_compact"`
	} `json:"msa"`
}

// RecallPatternIDs queries 0GM-2.0 cross-session memory using ONLY the
// privacy-safe structural signal (zero customer code) and returns up to
// maxHints candidate production pattern IDs (`pb-*`) with confidence in [0,1].
func (c *ZeroGMClient) RecallPatternIDs(
	ctx context.Context,
	signal string,
	languages []string,
	maxHints int,
) ([]ZeroGMRecallHit, int, int, error) {
	if c == nil {
		return nil, 0, 0, errors.New("0GM client is nil")
	}
	if strings.TrimSpace(signal) == "" {
		return nil, 0, 0, errors.New("0GM recall signal is empty")
	}
	if maxHints < 1 || maxHints > MaxInjectedEntries {
		maxHints = DefaultZeroGMMaxHints
	}

	sysPrompt := "You recall Veriforge curated production bug-bank pattern IDs from memory. " +
		"Return STRICT JSON only: {\"matches\":[{\"id\":\"pb-...\",\"confidence\":0.0}]}. " +
		"Return at most " + strconv.Itoa(maxHints) + " exact pb-* IDs that match the languages and structural signals. " +
		"If nothing in memory matches strongly, return {\"matches\":[]}."
	userPrompt := "Recall the most relevant Veriforge production bug-bank pattern IDs for:\n" + signal

	// Conservative upper bound for list-price admission: memory-backed recall
	// prompts can reach ~47K input tokens once 4,000+ patterns are compacted,
	// plus max output and prorated memory renewal ($3/1M).
	estInputTokens := max(EstimateTokens(sysPrompt)+EstimateTokens(userPrompt)+48000, 48000)
	estRenewalTokens := 48000
	upperCost := EstimateZeroGMQueryCostUSD(estInputTokens, maxZeroGMOutputTokensRecall) +
		EstimateZeroGMMemoryWriteCostUSD(estRenewalTokens)

	if err := ctx.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("0GM recall canceled before dispatch: %w", err)
	}
	var reservation *BudgetReservation
	if c.costGuard != nil {
		var ok bool
		reservation, ok = c.costGuard.ReserveContext(ctx, SourceZeroGM, upperCost)
		if !ok {
			if err := ctx.Err(); err != nil {
				return nil, 0, 0, fmt.Errorf("0GM recall canceled during budget admission: %w", err)
			}
			return nil, 0, 0, errors.New("0GM recall blocked by monthly cost guard cap")
		}
	}

	parsed, statusCode, err := c.postChat(ctx, zeroGMChatRequest{
		Model: c.model,
		Messages: []zeroGMChatMessage{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: userPrompt},
		},
		MaxTokens:          maxZeroGMOutputTokensRecall,
		Temperature:        0,
		ChatTemplateKwargs: map[string]any{"enable_thinking": false},
	})
	if err != nil {
		if isNonBillableHTTPStatus(statusCode) {
			reservation.Release()
		} else {
			reservation.Settle(EstimateZeroGMQueryCostUSD(EstimateTokens(userPrompt)+8000, 64) +
				EstimateZeroGMMemoryWriteCostUSD(8000))
		}
		return nil, 0, 0, err
	}

	inTok := parsed.Usage.PromptTokens
	outTok := parsed.Usage.CompletionTokens
	if inTok <= 0 {
		inTok = EstimateTokens(sysPrompt) + EstimateTokens(userPrompt) + 8000
	}
	if outTok <= 0 {
		outTok = 64
	}
	renewalTok := max(parsed.Usage.MemoryExtensionTokens, 0)
	if renewalTok <= 0 && parsed.MSA != nil && parsed.MSA.AutoCompact != nil && parsed.MSA.AutoCompact.MemoryID != "" {
		// Fall back conservatively when provider omits memory_extension_tokens.
		renewalTok = inTok
	}
	reservation.Settle(EstimateZeroGMQueryCostUSD(inTok, outTok) + EstimateZeroGMMemoryWriteCostUSD(renewalTok))

	if len(parsed.Choices) == 0 {
		return nil, inTok, outTok, errors.New("0GM recall returned zero choices")
	}
	text := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if text == "" {
		return nil, inTok, outTok, errors.New("0GM recall returned empty content")
	}

	// Parse slightly more candidates than maxHints so unknown IDs dropped
	// during local r.byID verification do not crowd out valid archived IDs.
	hits, err := parseZeroGMRecallJSON(text, max(maxHints*3, maxHints))
	if err != nil {
		return nil, inTok, outTok, err
	}
	return hits, inTok, outTok, nil
}

// FlushBatch writes ONE ~70K-token batch of adjudicated production patterns to
// 0GM-2.0 so automatic compaction (`threshold_tokens = 65,536`) persists them
// into account memory. To trigger compaction cleanly, lines are split into
// ~10K-token user turns with compact assistant acknowledgements and one final
// compaction confirmation turn.
func (c *ZeroGMClient) FlushBatch(ctx context.Context, batch ZeroGMFlushBatch) (ZeroGMFlushResult, error) {
	if c == nil {
		return ZeroGMFlushResult{}, errors.New("0GM client is nil")
	}
	if len(batch.Entries) == 0 {
		return ZeroGMFlushResult{}, errors.New("0GM flush batch has no entries")
	}
	if len(batch.Lines) != 0 && len(batch.Lines) != len(batch.Entries) {
		return ZeroGMFlushResult{}, errors.New("0GM flush batch entries/lines length mismatch")
	}
	// Defense-in-depth: re-verify zero held-out entries and canonically render
	// every pattern line from validated Entries before any network call.
	canonicalLines := make([]string, 0, len(batch.Entries))
	recomputedTokens := 0
	for _, e := range batch.Entries {
		line, err := FormatCompressedPatternForZeroGM(e)
		if err != nil {
			return ZeroGMFlushResult{}, fmt.Errorf("refusing to flush entry %q to 0GM: %w", e.ID, err)
		}
		canonicalLines = append(canonicalLines, line)
		recomputedTokens += EstimateTokens(line) + 2
	}

	// Build multi-turn messages so total prompt crosses the 65,536-token
	// compaction threshold cleanly while staying well under 262K context.
	messages := []zeroGMChatMessage{
		{
			Role:    "system",
			Content: "Archive every Veriforge curated production bug-bank pattern verbatim for future cross-session recall by ID and bug class. Reply with compact JSON {\"archived\":true}.",
		},
	}
	const chunkTargetTokens = 10000
	var chunkBuf []string
	chunkTok := 0
	partNum := 1
	flushChunk := func() {
		if len(chunkBuf) == 0 {
			return
		}
		messages = append(messages, zeroGMChatMessage{
			Role:    "user",
			Content: fmt.Sprintf("VERIFORGE_BUGBANK_ARCHIVE_PART_%d:\n%s", partNum, strings.Join(chunkBuf, "\n")),
		})
		messages = append(messages, zeroGMChatMessage{
			Role:    "assistant",
			Content: fmt.Sprintf(`{"archived_part":%d,"count":%d}`, partNum, len(chunkBuf)),
		})
		partNum++
		chunkBuf = nil
		chunkTok = 0
	}
	for _, line := range canonicalLines {
		t := EstimateTokens(line) + 2
		if chunkTok > 0 && chunkTok+t > chunkTargetTokens {
			flushChunk()
		}
		chunkBuf = append(chunkBuf, line)
		chunkTok += t
	}
	flushChunk()
	archiveTurns := (partNum - 1) * 2
	// Final user message asks 0GM-2.0 to confirm archival of all preceding parts.
	messages = append(messages, zeroGMChatMessage{
		Role:    "user",
		Content: fmt.Sprintf("Confirm archival of all %d Veriforge production bug-bank patterns in JSON: {\"archived\":true,\"count\":%d}.", len(canonicalLines), len(canonicalLines)),
	})

	estInput := max(recomputedTokens, batch.EstimatedTokens) + 2000
	upperCost := EstimateZeroGMQueryCostUSD(estInput, maxZeroGMOutputTokensFlush) + EstimateZeroGMMemoryWriteCostUSD(estInput)
	if err := ctx.Err(); err != nil {
		return ZeroGMFlushResult{}, fmt.Errorf("0GM batch flush canceled before dispatch: %w", err)
	}
	var reservation *BudgetReservation
	if c.costGuard != nil {
		var ok bool
		reservation, ok = c.costGuard.ReserveContext(ctx, SourceZeroGM, upperCost)
		if !ok {
			if err := ctx.Err(); err != nil {
				return ZeroGMFlushResult{}, fmt.Errorf("0GM batch flush canceled during budget admission: %w", err)
			}
			return ZeroGMFlushResult{}, errors.New("0GM batch flush blocked by monthly cost guard cap")
		}
	}

	parsed, statusCode, err := c.postChat(ctx, zeroGMChatRequest{
		Model:              c.model,
		Messages:           messages,
		MaxTokens:          maxZeroGMOutputTokensFlush,
		Temperature:        0,
		ChatTemplateKwargs: map[string]any{"enable_thinking": false},
	})
	if err != nil {
		if isNonBillableHTTPStatus(statusCode) {
			reservation.Release()
		} else {
			reservation.Settle(upperCost)
		}
		return ZeroGMFlushResult{}, err
	}

	canonicalEstimate := max(recomputedTokens, batch.EstimatedTokens)
	inTok := parsed.Usage.PromptTokens
	if inTok <= 0 {
		inTok = canonicalEstimate
	}
	outTok := parsed.Usage.CompletionTokens
	if outTok <= 0 {
		outTok = 32
	}
	memWriteTok := max(parsed.Usage.MemoryWriteTokens, 0)
	memID := ""
	compactStatus := ""
	activePromptTok := 0
	newlyArchived := 0
	if parsed.MSA != nil && parsed.MSA.AutoCompact != nil {
		memID = parsed.MSA.AutoCompact.MemoryID
		compactStatus = parsed.MSA.AutoCompact.Status
		activePromptTok = parsed.MSA.AutoCompact.ActivePromptTokens
		newlyArchived = parsed.MSA.AutoCompact.NewlyArchivedMessages
		if newlyArchived > 0 && memWriteTok <= 0 {
			// Fall back to estimated write tokens ONLY when the provider omits
			// usage.memory_write_tokens on a compacted response.
			memWriteTok = max(inTok, canonicalEstimate)
		}
	}
	renewalTok := max(parsed.Usage.MemoryExtensionTokens, 0)
	actualCost := EstimateZeroGMQueryCostUSD(inTok, outTok) + EstimateZeroGMMemoryWriteCostUSD(memWriteTok+renewalTok)
	reservation.Settle(actualCost)

	// Require all archived pattern turns to be compacted before checkpointing
	// the entire batch as persisted (never mark partial compaction complete).
	fullCompaction := newlyArchived >= archiveTurns && archiveTurns > 0
	return ZeroGMFlushResult{
		MemoryID:              memID,
		CompactStatus:         compactStatus,
		ActivePromptTokens:    activePromptTok,
		NewlyArchivedMessages: newlyArchived,
		Compacted:             fullCompaction,
		PatternsFlushed:       len(batch.Entries),
		PromptTokens:          inTok,
		CompletionTokens:      outTok,
		MemoryWriteTokens:     memWriteTok,
		ListCostUSD:           actualCost,
	}, nil
}

func (c *ZeroGMClient) postChat(ctx context.Context, payload zeroGMChatRequest) (*zeroGMChatResponse, int, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("encode 0GM request: %w", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, 0, fmt.Errorf("parse 0GM base URL: %w", err)
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("build 0GM request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("0GM request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, fmt.Errorf("0GM endpoint returned disallowed redirect HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, fmt.Errorf("0GM endpoint returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxZeroGMResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read 0GM response: %w", err)
	}
	if len(raw) > maxZeroGMResponseBytes {
		return nil, resp.StatusCode, errors.New("0GM response exceeded size limit")
	}
	var parsed zeroGMChatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode 0GM response: %w", err)
	}
	return &parsed, resp.StatusCode, nil
}

// SameURLOrigin compares scheme, hostname, and effective default port (80/443)
// so shared credentials are never forwarded across distinct origins while
// accepting explicit default ports such as https://host:443.
func SameURLOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	schemeA := strings.ToLower(ua.Scheme)
	schemeB := strings.ToLower(ub.Scheme)
	if schemeA == "" || schemeA != schemeB {
		return false
	}
	hostA := strings.ToLower(ua.Hostname())
	hostB := strings.ToLower(ub.Hostname())
	if hostA == "" || hostA != hostB {
		return false
	}
	return effectivePort(schemeA, ua.Port()) == effectivePort(schemeB, ub.Port())
}

func sameURLOrigin(a, b string) bool {
	return SameURLOrigin(a, b)
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func isNonBillableHTTPStatus(code int) bool {
	if code >= 300 && code < 400 {
		return true
	}
	switch code {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

var zeroGMProsePatternIDRE = regexp.MustCompile(`\bpb-[a-z0-9][a-z0-9-]{2,120}\b`)

func parseZeroGMRecallJSON(content string, maxHints int) ([]ZeroGMRecallHit, error) {
	trimmed := strings.TrimSpace(content)
	// Strip optional markdown code fences.
	if strings.HasPrefix(trimmed, "```") {
		if idx := strings.Index(trimmed, "\n"); idx >= 0 {
			trimmed = trimmed[idx+1:]
		}
		if end := strings.LastIndex(trimmed, "```"); end >= 0 {
			trimmed = trimmed[:end]
		}
		trimmed = strings.TrimSpace(trimmed)
	}
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		var rawEnvelope map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed[start:end+1]), &rawEnvelope); err == nil {
			if rawMatches, hasMatches := rawEnvelope["matches"]; hasMatches {
				// Explicit matches envelope: decode each element independently
				// and NEVER fall through to prose regex (so explicit zero
				// confidence or malformed items cannot be resurrected).
				var rawItems []json.RawMessage
				if err := json.Unmarshal(rawMatches, &rawItems); err != nil {
					return nil, fmt.Errorf("parse 0GM recall matches array: %w", err)
				}
				seen := make(map[string]bool, len(rawItems))
				out := make([]ZeroGMRecallHit, 0, min(len(rawItems), maxHints))
				for _, item := range rawItems {
					var m struct {
						ID         string   `json:"id"`
						Confidence *float64 `json:"confidence"`
					}
					if err := json.Unmarshal(item, &m); err != nil {
						continue
					}
					id := strings.TrimSpace(m.ID)
					if id == "" || seen[id] {
						continue
					}
					if !productionEntryIDPattern.MatchString(id) || containsMeasurementMarker(id) || strings.HasPrefix(strings.ToLower(id), "vb-") {
						continue
					}
					conf := 0.5
					if m.Confidence != nil {
						conf = *m.Confidence
						if math.IsNaN(conf) || math.IsInf(conf, 0) || conf <= 0 {
							continue
						}
					}
					if conf > 1 {
						conf = 1
					}
					seen[id] = true
					out = append(out, ZeroGMRecallHit{
						ID:         id,
						Confidence: roundSimilarity(conf),
					})
				}
				sort.Slice(out, func(i, j int) bool {
					if out[i].Confidence != out[j].Confidence {
						return out[i].Confidence > out[j].Confidence
					}
					return out[i].ID < out[j].ID
				})
				if len(out) > maxHints {
					out = out[:maxHints]
				}
				return out, nil
			}
		} else if strings.Contains(trimmed[start:end+1], `"matches"`) {
			// Malformed JSON envelope that attempted a "matches" payload must
			// fail cleanly rather than resurrecting rejected IDs via prose regex.
			return nil, errors.New("0GM recall returned malformed matches JSON")
		}
	}
	if strings.Contains(trimmed, `"matches"`) {
		// Guard truncated JSON envelopes (e.g., missing closing brace) from
		// leaking rejected/partial matches into the prose regex fallback.
		return nil, errors.New("0GM recall returned truncated matches JSON")
	}

	// Fallback when 0GM-2.0 answers in prose citing exact archived pb-* IDs
	// (every returned ID is still strictly verified against local r.byID).
	matches := zeroGMProsePatternIDRE.FindAllString(trimmed, -1)
	if len(matches) == 0 {
		return nil, errors.New("0GM recall response contained neither valid JSON nor pb-* pattern IDs")
	}
	seen := make(map[string]bool, len(matches))
	out := make([]ZeroGMRecallHit, 0, min(len(matches), maxHints))
	for _, id := range matches {
		if seen[id] || !productionEntryIDPattern.MatchString(id) || containsMeasurementMarker(id) {
			continue
		}
		seen[id] = true
		out = append(out, ZeroGMRecallHit{ID: id, Confidence: 0.65})
		if len(out) >= maxHints {
			break
		}
	}
	return out, nil
}
