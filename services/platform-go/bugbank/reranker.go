package bugbank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultRerankURL           = "http://reranker:8092/v1/rerank"
	DefaultRerankModel         = "qwen3-reranker-0.6b"
	DefaultRerankTimeoutMs     = 30000
	DefaultRerankMaxCandidates = 50
	DefaultRerankMinScore      = 0.05
	MaxRerankQueryRunes        = 700 // ~175 tokens; keeps 50-doc CPU rerank fast and well within --ctx-size 2048
	MaxRerankDocRunes          = 240 // ~60 tokens per candidate pattern
	maxRerankResponseBytes     = 4 * 1024 * 1024
)

// RerankDocument is one candidate bug-bank pattern submitted to a cross-encoder
// reranker for scoring against a minimized diff query.
type RerankDocument struct {
	ID   string
	Text string
}

// RerankScore is one scored candidate returned by a Reranker.
type RerankScore struct {
	ID    string
	Score float64
}

// Reranker defines a pluggable cross-encoder reranking backend so a local
// GGUF llama.cpp server today and a hosted 0G rerank API tomorrow share the
// exact same integration boundary.
type Reranker interface {
	Name() string
	Rerank(ctx context.Context, query string, docs []RerankDocument, topN int) ([]RerankScore, error)
}

// RerankConfig configures the optional cross-encoder reranker stage.
// Enabled defaults to false (opt-in feature flag).
type RerankConfig struct {
	Enabled       bool
	EndpointURL   string
	Model         string
	APIKeyFile    string
	APIKey        string
	Timeout       time.Duration
	MaxCandidates int
	MinScore      float64
}

// RerankConfigFromEnv parses reranker settings from environment variables.
// VERIFORGE_BUGBANK_RERANK_ENABLED defaults to false.
func RerankConfigFromEnv(getenv func(string) string) RerankConfig {
	cfg := RerankConfig{
		Enabled:       parseBoolFlag(getenv("VERIFORGE_BUGBANK_RERANK_ENABLED")),
		EndpointURL:   strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_URL")),
		Model:         strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_MODEL")),
		APIKeyFile:    strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_API_KEY_FILE")),
		APIKey:        strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_API_KEY")),
		Timeout:       DefaultRerankTimeoutMs * time.Millisecond,
		MaxCandidates: DefaultRerankMaxCandidates,
		MinScore:      DefaultRerankMinScore,
	}
	if cfg.EndpointURL == "" {
		cfg.EndpointURL = DefaultRerankURL
	}
	if cfg.Model == "" {
		cfg.Model = DefaultRerankModel
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 200 && ms <= 120000 {
			cfg.Timeout = time.Duration(ms) * time.Millisecond
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_MAX_CANDIDATES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 100 {
			cfg.MaxCandidates = n
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_RERANK_MIN_SCORE")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1 {
			cfg.MinScore = v
		}
	}
	return cfg
}

// HTTPReranker implements Reranker against any OpenAI/Cohere/llama.cpp
// compatible `/v1/rerank` HTTP endpoint. Local unauthenticated calls are
// restricted to loopback or single-label internal Compose service hosts;
// credentialed or external endpoints require verified HTTPS.
type HTTPReranker struct {
	endpointURL string
	model       string
	apiKey      string
	timeout     time.Duration
	httpClient  *http.Client
}

// NewHTTPReranker constructs an HTTPReranker with transport safety checks and
// redirect suppression.
func NewHTTPReranker(cfg RerankConfig, httpClient *http.Client) (*HTTPReranker, error) {
	rawURL := strings.TrimSpace(cfg.EndpointURL)
	if rawURL == "" {
		rawURL = DefaultRerankURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || strings.TrimSpace(parsed.Host) == "" {
		return nil, errors.New("reranker URL is invalid")
	}
	if parsed.User != nil {
		return nil, errors.New("reranker URL must not embed credentials in userinfo")
	}

	var apiKey string
	if strings.TrimSpace(cfg.APIKeyFile) != "" || strings.TrimSpace(cfg.APIKey) != "" {
		apiKey, err = ResolveSecretFromFileOrEnv(cfg.APIKeyFile, cfg.APIKey)
		if err != nil {
			return nil, fmt.Errorf("reranker api key: %w", err)
		}
	}

	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	switch scheme {
	case "https":
		// Verified HTTPS is valid for both local and remote endpoints.
	case "http":
		if apiKey != "" {
			return nil, errors.New("credentialed reranker endpoint must use https://")
		}
		if !isLocalOrInternalHost(host) {
			return nil, fmt.Errorf("unencrypted http:// reranker host %q is not local or internal", host)
		}
	default:
		return nil, fmt.Errorf("unsupported reranker URL scheme %q", parsed.Scheme)
	}

	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultRerankModel
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultRerankTimeoutMs * time.Millisecond
	}

	var safeClient *http.Client
	if httpClient == nil {
		safeClient = &http.Client{Timeout: timeout + 2*time.Second}
	} else {
		copied := *httpClient
		safeClient = &copied
	}
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &HTTPReranker{
		endpointURL: rawURL,
		model:       model,
		apiKey:      apiKey,
		timeout:     timeout,
		httpClient:  safeClient,
	}, nil
}

func isLocalOrInternalHost(host string) bool {
	if host == "" {
		return false
	}
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	// Single-label Compose service DNS names on internal platform_net (e.g.
	// "reranker"). Require a leading ASCII letter so numeric/hex IPv4 encodings
	// like 2130706433 or 0x7f000001 cannot slip through.
	if host[0] < 'a' || host[0] > 'z' {
		return false
	}
	for i := 1; i < len(host); i++ {
		c := host[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return host[len(host)-1] != '-'
}

// Name returns the reranker model identifier.
func (r *HTTPReranker) Name() string {
	if r == nil {
		return ""
	}
	return r.model
}

type rerankAPIRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n,omitempty"`
}

type rerankAPIResponse struct {
	Results []struct {
		Index          *int     `json:"index"`
		RelevanceScore *float64 `json:"relevance_score"`
	} `json:"results"`
}

// Rerank scores docs against query via POST to the configured `/v1/rerank`
// endpoint under a hard context deadline and returns scores sorted descending.
func (r *HTTPReranker) Rerank(ctx context.Context, query string, docs []RerankDocument, topN int) ([]RerankScore, error) {
	if r == nil {
		return nil, errors.New("reranker is nil")
	}
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("rerank query is empty")
	}
	if runes := []rune(query); len(runes) > MaxRerankQueryRunes {
		query = string(runes[:MaxRerankQueryRunes])
	}
	if len(docs) == 0 {
		return nil, nil
	}
	if topN <= 0 || topN > len(docs) {
		topN = len(docs)
	}

	docTexts := make([]string, len(docs))
	for i, d := range docs {
		docTexts[i] = d.Text
	}

	bodyBytes, err := json.Marshal(rerankAPIRequest{
		Model:     r.model,
		Query:     query,
		Documents: docTexts,
		TopN:      topN,
	})
	if err != nil {
		return nil, fmt.Errorf("encode rerank request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, r.endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build rerank request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiKey)
	}

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("rerank endpoint returned disallowed redirect HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("rerank endpoint returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRerankResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read rerank response: %w", err)
	}
	if len(raw) > maxRerankResponseBytes {
		return nil, errors.New("rerank response exceeded size limit")
	}

	var parsed rerankAPIResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode rerank response: %w", err)
	}
	if len(parsed.Results) == 0 {
		return nil, errors.New("rerank response returned zero results")
	}

	seen := make(map[int]bool, len(parsed.Results))
	type rawScored struct {
		idx   int
		score float64
	}
	rawScores := make([]rawScored, 0, len(parsed.Results))
	hasLogits := false
	for _, item := range parsed.Results {
		if item.Index == nil || item.RelevanceScore == nil {
			return nil, errors.New("rerank result missing required index or relevance_score")
		}
		idx := *item.Index
		sc := *item.RelevanceScore
		if idx < 0 || idx >= len(docs) {
			return nil, fmt.Errorf("rerank returned out-of-range index %d", idx)
		}
		if seen[idx] {
			return nil, fmt.Errorf("rerank returned duplicate index %d", idx)
		}
		if math.IsNaN(sc) || math.IsInf(sc, 0) {
			return nil, fmt.Errorf("rerank returned non-finite score for index %d", idx)
		}
		seen[idx] = true
		if sc < 0 || sc > 1 {
			hasLogits = true
		}
		rawScores = append(rawScores, rawScored{idx: idx, score: sc})
	}

	// Use one consistent score scale for the entire response batch: if any
	// score lies outside [0, 1], apply logistic sigmoid uniformly to every
	// score so relative ordering is strictly preserved.
	scores := make([]RerankScore, 0, len(rawScores))
	for _, item := range rawScores {
		norm := item.score
		if hasLogits {
			norm = 1.0 / (1.0 + math.Exp(-item.score))
		}
		scores = append(scores, RerankScore{
			ID:    docs[item.idx].ID,
			Score: roundSimilarity(norm),
		})
	}

	sort.Slice(scores, func(i, j int) bool {
		if scores[i].Score != scores[j].Score {
			return scores[i].Score > scores[j].Score
		}
		return scores[i].ID < scores[j].ID
	})
	if len(scores) > topN {
		scores = scores[:topN]
	}
	return scores, nil
}

// FormatRerankDocument builds a compact, deterministic representation of a
// production bug-bank candidate for cross-encoder scoring.
func FormatRerankDocument(e RetrievedEntry) string {
	var b strings.Builder
	b.WriteString(e.Hint.Class)
	if e.Language != "" {
		b.WriteString(" (")
		b.WriteString(e.Language)
		b.WriteString(")")
	}
	if e.Hint.Trigger != "" {
		b.WriteString(" | trigger: ")
		b.WriteString(e.Hint.Trigger)
	}
	if e.Hint.GuardMissing != "" {
		b.WriteString(" | missing: ")
		b.WriteString(e.Hint.GuardMissing)
	}
	if e.Hint.RootCause != "" {
		b.WriteString(" | cause: ")
		b.WriteString(e.Hint.RootCause)
	}
	out := collapseWhitespace(b.String())
	if runes := []rune(out); len(runes) > MaxRerankDocRunes {
		return string(runes[:MaxRerankDocRunes])
	}
	return out
}
