package bugbank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultZeroGBaseURL                 = "https://router-api.0g.ai/v1"
	DefaultZeroGEmbedModel              = "qwen3-embedding-8b"
	DefaultZeroGEmbedTimeoutMs          = 6000
	DefaultZeroGEmbedMinSim             = 0.45
	DefaultZeroGEmbedTopK               = 50
	DefaultZeroGAutoIndexTimeoutMs      = 300000
	DefaultZeroGAutoIndexBatchTimeoutMs = 30000
	maxZeroGEmbedResponseBytes          = 32 * 1024 * 1024
	DefaultZeroGEmbedBatchSize          = 64
	SourceLocal                         = "local"
	SourceZeroGEmbed                    = "0g-embed"
	SourceLocalRerank                   = "local+rerank"
	SourceZeroGEmbedRerank              = "0g-embed+rerank"
	SourceZeroGM                        = "0gm-2.0"
)

// ZeroGEmbedConfig configures the optional 0G neural embedding retrieval layer.
// Enabled defaults to false; when disabled or unconfigured, retrieval uses the
// deterministic local 384-dim embedder with zero network calls.
type ZeroGEmbedConfig struct {
	Enabled               bool
	BaseURL               string
	Model                 string
	APIKeyFile            string
	APIKey                string
	IndexPath             string
	Timeout               time.Duration
	MinSimilarity         float64
	TopK                  int
	AutoIndex             bool
	AutoIndexTimeout      time.Duration
	AutoIndexBatchTimeout time.Duration
}

// ZeroGEmbedConfigFromEnv parses 0G embedding settings from env.
// Feature flag VERIFORGE_BUGBANK_0G_EMBED_ENABLED defaults to false.
// VERIFORGE_BUGBANK_0G_AUTO_INDEX defaults to true when unset so any wave
// deploy with 0G enabled automatically runs incremental indexing in the
// background when the coverage guard detects uncovered production entries.
func ZeroGEmbedConfigFromEnv(getenv func(string) string) ZeroGEmbedConfig {
	cfg := ZeroGEmbedConfig{
		Enabled:               parseBoolFlag(getenv("VERIFORGE_BUGBANK_0G_EMBED_ENABLED")),
		BaseURL:               strings.TrimRight(strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_BASE_URL")), "/"),
		Model:                 strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_EMBED_MODEL")),
		APIKeyFile:            strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_API_KEY_FILE")),
		APIKey:                strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_API_KEY")),
		IndexPath:             strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_EMBED_INDEX_PATH")),
		Timeout:               DefaultZeroGEmbedTimeoutMs * time.Millisecond,
		MinSimilarity:         DefaultZeroGEmbedMinSim,
		TopK:                  DefaultZeroGEmbedTopK,
		AutoIndex:             true,
		AutoIndexTimeout:      DefaultZeroGAutoIndexTimeoutMs * time.Millisecond,
		AutoIndexBatchTimeout: DefaultZeroGAutoIndexBatchTimeoutMs * time.Millisecond,
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultZeroGBaseURL
	}
	if cfg.Model == "" {
		cfg.Model = DefaultZeroGEmbedModel
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_EMBED_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 200 && ms <= 60000 {
			cfg.Timeout = time.Duration(ms) * time.Millisecond
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_EMBED_MIN_SIMILARITY")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v > 0 && v <= 1 {
			cfg.MinSimilarity = v
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_EMBED_TOPK")); raw != "" {
		if k, err := strconv.Atoi(raw); err == nil && k >= 1 && k <= 200 {
			cfg.TopK = k
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_AUTO_INDEX")); raw != "" {
		cfg.AutoIndex = parseBoolFlag(raw)
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_AUTO_INDEX_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 5000 && ms <= 1800000 {
			cfg.AutoIndexTimeout = time.Duration(ms) * time.Millisecond
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_0G_AUTO_INDEX_BATCH_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 1000 && ms <= 180000 {
			cfg.AutoIndexBatchTimeout = time.Duration(ms) * time.Millisecond
		}
	}
	return cfg
}

// ResolveZeroGIndexPath returns the configured .vfidx path or derives the
// default path under <datasetDir>/bugbank-index/<safeModel>.vfidx.
func ResolveZeroGIndexPath(cfg ZeroGEmbedConfig, datasetDir string) string {
	if p := strings.TrimSpace(cfg.IndexPath); p != "" {
		return p
	}
	datasetDir = strings.TrimSpace(datasetDir)
	if datasetDir == "" {
		return ""
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultZeroGEmbedModel
	}
	safeModel := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(model)
	return filepath.Join(datasetDir, "bugbank-index", safeModel+".vfidx")
}

// ResolveAPIKey loads the API key from APIKeyFile (preferred mode-600 file on
// droplet) or falls back to APIKey. The returned key must never be logged.
func ResolveSecretFromFileOrEnv(keyFile, envValue string) (string, error) {
	if p := strings.TrimSpace(keyFile); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("read api key file: %w", err)
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return "", errors.New("api key file is empty")
		}
		return trimmed, nil
	}
	if trimmed := strings.TrimSpace(envValue); trimmed != "" {
		return trimmed, nil
	}
	return "", errors.New("api key is not configured")
}

// QueryEmbedder embeds a minimized query string into a unit vector under a
// hard context timeout.
type QueryEmbedder interface {
	Model() string
	EmbedQuery(ctx context.Context, text string) ([]float32, int, error)
}

// ZeroGEmbeddingClient calls an OpenAI-compatible /embeddings endpoint on the
// 0G router with strict timeouts, list-price cost guarding, and secret-safe
// error handling.
type ZeroGEmbeddingClient struct {
	baseURL    string
	model      string
	apiKey     string
	timeout    time.Duration
	httpClient *http.Client
	costGuard  *CostGuard
}

// NewZeroGEmbeddingClient creates a ZeroGEmbeddingClient. The API key is kept
// strictly private and never included in errors or logs.
func NewZeroGEmbeddingClient(cfg ZeroGEmbedConfig, costGuard *CostGuard, httpClient *http.Client) (*ZeroGEmbeddingClient, error) {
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
		return nil, errors.New("0G embedding base URL must be a valid https:// origin")
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultZeroGEmbedModel
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultZeroGEmbedTimeoutMs * time.Millisecond
	}
	var safeClient *http.Client
	if httpClient == nil {
		safeClient = &http.Client{Timeout: timeout + 2*time.Second}
	} else {
		copied := *httpClient
		safeClient = &copied
	}
	// Never follow HTTP redirects for credentialed POST embedding requests so
	// neither the Bearer key nor minimized code excerpts can be replayed to
	// another origin or downgraded to cleartext HTTP.
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &ZeroGEmbeddingClient{
		baseURL:    baseURL,
		model:      model,
		apiKey:     apiKey,
		timeout:    timeout,
		httpClient: safeClient,
		costGuard:  costGuard,
	}, nil
}

// Model implements QueryEmbedder.
func (c *ZeroGEmbeddingClient) Model() string {
	if c == nil {
		return ""
	}
	return c.model
}

type embedAPIRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedAPIResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// EmbedQuery embeds a single minimized query text and returns its normalized
// vector and token count.
func (c *ZeroGEmbeddingClient) EmbedQuery(ctx context.Context, text string) ([]float32, int, error) {
	if strings.TrimSpace(text) == "" {
		return nil, 0, errors.New("embedding query text is empty")
	}
	vecs, tokens, err := c.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, 0, err
	}
	if len(vecs) != 1 {
		return nil, 0, fmt.Errorf("expected 1 embedding vector, got %d", len(vecs))
	}
	return vecs[0], tokens, nil
}

// EmbedBatch embeds a batch of texts in one API request, enforcing the monthly
// list-price cost guard before sending and recording actual usage afterwards.
func (c *ZeroGEmbeddingClient) EmbedBatch(ctx context.Context, texts []string) ([][]float32, int, error) {
	if c == nil {
		return nil, 0, errors.New("0G embedding client is nil")
	}
	if len(texts) == 0 {
		return nil, 0, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	// Conservative billable upper bound: BPE tokenizers emit at most ~1 token
	// per UTF-8 byte plus modest framing overhead, preventing budget overruns
	// when a provider reports higher token counts than a heuristic estimate.
	estTokens := 0
	upperBoundTokens := 0
	for _, t := range texts {
		est := EstimateTokens(t)
		estTokens += est
		ub := len(t) + 16
		if est*3 > ub {
			ub = est * 3
		}
		upperBoundTokens += ub
	}
	upperBoundCost := EstimateEmbeddingCostUSD(c.model, upperBoundTokens)
	var reservation *BudgetReservation
	if c.costGuard != nil {
		type reserveOutcome struct {
			res *BudgetReservation
			ok  bool
		}
		ch := make(chan reserveOutcome, 1)
		go func() {
			r, ok := c.costGuard.Reserve(SourceZeroGEmbed, upperBoundCost)
			ch <- reserveOutcome{res: r, ok: ok}
		}()
		select {
		case out := <-ch:
			if !out.ok {
				return nil, 0, errors.New("0G embedding blocked by monthly cost guard cap")
			}
			reservation = out.res
		case <-reqCtx.Done():
			go func() {
				if out := <-ch; out.ok {
					out.res.Release()
				}
			}()
			return nil, 0, fmt.Errorf("0G embedding budget admission timed out: %w", reqCtx.Err())
		}
	}

	settleBounded := func(costUSD float64) {
		if reservation == nil {
			return
		}
		done := make(chan struct{})
		go func() {
			reservation.Settle(costUSD)
			close(done)
		}()
		select {
		case <-done:
		case <-reqCtx.Done():
			// Keep reservation charged in background goroutine until ledger
			// settlement finishes so caller deadline is strictly enforced.
		}
	}
	releaseBounded := func() {
		if reservation == nil {
			return
		}
		done := make(chan struct{})
		go func() {
			reservation.Release()
			close(done)
		}()
		select {
		case <-done:
		case <-reqCtx.Done():
		}
	}

	bodyBytes, err := json.Marshal(embedAPIRequest{
		Model: c.model,
		Input: texts,
	})
	if err != nil {
		releaseBounded()
		return nil, 0, fmt.Errorf("encode embedding request: %w", err)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/embeddings", bytes.NewReader(bodyBytes))
	if err != nil {
		releaseBounded()
		return nil, 0, fmt.Errorf("build embedding request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// On ambiguous transport/timeout errors the upstream may have processed
		// the request, so settle the conservative estimate instead of dropping
		// accounting.
		settleBounded(EstimateEmbeddingCostUSD(c.model, estTokens))
		return nil, 0, fmt.Errorf("0G embedding request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		releaseBounded()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, 0, fmt.Errorf("0G embedding endpoint returned disallowed redirect HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized ||
			resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusTooManyRequests {
			releaseBounded()
		} else {
			settleBounded(EstimateEmbeddingCostUSD(c.model, estTokens))
		}
		return nil, 0, fmt.Errorf("0G embedding endpoint returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxZeroGEmbedResponseBytes+1))
	if err != nil {
		settleBounded(EstimateEmbeddingCostUSD(c.model, estTokens))
		return nil, 0, fmt.Errorf("read 0G embedding response: %w", err)
	}
	if len(raw) > maxZeroGEmbedResponseBytes {
		settleBounded(EstimateEmbeddingCostUSD(c.model, estTokens))
		return nil, 0, errors.New("0G embedding response exceeded size limit")
	}

	var parsed embedAPIResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		settleBounded(EstimateEmbeddingCostUSD(c.model, estTokens))
		return nil, 0, fmt.Errorf("decode 0G embedding response: %w", err)
	}
	// Read provider-reported usage immediately after decode so even invalid
	// vector responses settle at exact billed usage.
	usedTokens := parsed.Usage.PromptTokens
	if usedTokens <= 0 {
		usedTokens = parsed.Usage.TotalTokens
	}
	if usedTokens <= 0 {
		usedTokens = estTokens
	}
	reportedCost := EstimateEmbeddingCostUSD(c.model, usedTokens)

	if len(parsed.Data) != len(texts) {
		settleBounded(reportedCost)
		return nil, 0, fmt.Errorf("0G embedding returned %d vectors for %d inputs", len(parsed.Data), len(texts))
	}

	ordered := make([][]float32, len(texts))
	for _, item := range parsed.Data {
		if item.Index < 0 || item.Index >= len(texts) {
			settleBounded(reportedCost)
			return nil, 0, fmt.Errorf("0G embedding returned out-of-range index %d", item.Index)
		}
		if ordered[item.Index] != nil {
			settleBounded(reportedCost)
			return nil, 0, fmt.Errorf("0G embedding returned duplicate index %d", item.Index)
		}
		normed, err := validateAndNormalizeVector(item.Embedding)
		if err != nil {
			settleBounded(reportedCost)
			return nil, 0, fmt.Errorf("0G embedding vector %d invalid: %w", item.Index, err)
		}
		ordered[item.Index] = normed
	}

	dim := len(ordered[0])
	for i, v := range ordered {
		if len(v) != dim {
			settleBounded(reportedCost)
			return nil, 0, fmt.Errorf("0G embedding vector %d dim %d != %d", i, len(v), dim)
		}
	}

	settleBounded(reportedCost)
	return ordered, usedTokens, nil
}
