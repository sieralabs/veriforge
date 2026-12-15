package bugbank

import (
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DefaultMinSimilarity is the default cosine similarity floor for v1
// signed hashed n-gram 384-dim embeddings. Chunks below this threshold
// trigger zero injections.
const DefaultMinSimilarity = 0.25

// Config controls production bug-bank retrieval. Enabled defaults to false so
// retrieval is strictly opt-in behind a feature flag.
type Config struct {
	Enabled       bool
	ProductionDir string
	MinSimilarity float64
	MaxEntries    int
	MaxTokens     int
}

// ConfigFromEnv parses bug-bank retrieval settings from environment variables.
// Defaults are safe: Enabled=false, MinSimilarity=0.25, MaxEntries=5,
// MaxTokens=450.
func ConfigFromEnv(getenv func(string) string) Config {
	cfg := Config{
		Enabled:       parseBoolFlag(getenv("VERIFORGE_BUGBANK_ENABLED")),
		ProductionDir: ProductionDirFromEnv(getenv),
		MinSimilarity: DefaultMinSimilarity,
		MaxEntries:    MaxInjectedEntries,
		MaxTokens:     MaxInjectedTokens,
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_MIN_SIMILARITY")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed > 0 && parsed <= 1 {
			cfg.MinSimilarity = parsed
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_MAX_ENTRIES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= MaxInjectedEntries {
			cfg.MaxEntries = parsed
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_MAX_TOKENS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= MaxInjectedTokens {
			cfg.MaxTokens = parsed
		}
	}
	return cfg
}

func parseBoolFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// QueryItem is one file or diff excerpt submitted for review.
type QueryItem struct {
	Path    string
	Content string
}

// RetrievedEntry is one selected production bug-bank entry ready for prompt
// injection and review result tracing.
type RetrievedEntry struct {
	ID         string
	Class      string
	Language   string
	Similarity float64
	Tokens     int
	Hint       PromptHint
}

// RetrievalResult holds the bounded, deduplicated, compressed entries selected
// for a review call.
type RetrievalResult struct {
	Entries     []RetrievedEntry
	TotalTokens int
}

type indexedEntry struct {
	entry  Entry
	hint   PromptHint
	tokens int
	vector []float32
}

// Retriever performs language-filtered cosine similarity retrieval over
// production bug-bank entries. It is immutable after construction and safe for
// concurrent use across worker goroutines.
type Retriever struct {
	embedder      Embedder
	byLanguage    map[string][]indexedEntry
	totalEntries  int
	minSimilarity float64
	maxEntries    int
	maxTokens     int
}

// NewRetriever constructs an immutable Retriever from entries. Any invalid,
// non-production, or measurement/held-out entry is dropped even if passed
// programmatically.
func NewRetriever(embedder Embedder, entries []Entry, minSimilarity float64, maxEntries, maxTokens int) *Retriever {
	if embedder == nil {
		embedder = NewHashedNGramEmbedder()
	}
	if math.IsNaN(minSimilarity) || math.IsInf(minSimilarity, 0) || minSimilarity <= 0 || minSimilarity > 1 {
		minSimilarity = DefaultMinSimilarity
	}
	if maxEntries < 1 || maxEntries > MaxInjectedEntries {
		maxEntries = MaxInjectedEntries
	}
	if maxTokens < 1 || maxTokens > MaxInjectedTokens {
		maxTokens = MaxInjectedTokens
	}

	byLang := make(map[string][]indexedEntry)
	seenIDs := make(map[string]bool)
	total := 0

	for _, entry := range entries {
		// Defense-in-depth: validate every entry again so measurement/held-out
		// entries can never enter the retrieval index even when constructed in Go.
		if err := entry.Validate(); err != nil {
			continue
		}
		if seenIDs[entry.ID] {
			continue
		}
		seenIDs[entry.ID] = true

		vec := entry.Embedding
		if len(vec) != embedder.Dim() {
			vec = embedder.Embed(entry.EmbeddingText())
		} else {
			vec = normalizeVector(vec)
		}
		hint := entry.ToPromptHint()
		tokens := EstimateTokens(hint.FormatCompressed())
		if tokens > MaxEntryPromptTokens {
			continue
		}

		// Strip provenance from the in-memory retrieval copy as an extra
		// safeguard against accidental exposure.
		stored := entry
		stored.Provenance = nil
		stored.Embedding = nil

		byLang[stored.Language] = append(byLang[stored.Language], indexedEntry{
			entry:  stored,
			hint:   hint,
			tokens: tokens,
			vector: vec,
		})
		total++
	}

	return &Retriever{
		embedder:      embedder,
		byLanguage:    byLang,
		totalEntries:  total,
		minSimilarity: minSimilarity,
		maxEntries:    maxEntries,
		maxTokens:     maxTokens,
	}
}

// EntryCount returns the number of indexed production entries.
func (r *Retriever) EntryCount() int {
	if r == nil {
		return 0
	}
	return r.totalEntries
}

// EmbedderName returns the name of the active embedder.
func (r *Retriever) EmbedderName() string {
	if r == nil || r.embedder == nil {
		return ""
	}
	return r.embedder.Name()
}

// Retrieve runs pre-model retrieval over diff chunks/hunks:
//  1. Language filter first (strip chunk segment aliases before extension check).
//  2. Split each item into diff hunks or bounded code chunks and embed each.
//  3. Cosine similarity against language-matched production entries.
//  4. Threshold gate: below minSimilarity, inject NOTHING.
//  5. Dedupe by canonical bug class (highest similarity wins).
//  6. Cap at maxEntries (<= 5) and maxTokens (<= 450).
func (r *Retriever) Retrieve(items []QueryItem) RetrievalResult {
	if r == nil || r.totalEntries == 0 || len(items) == 0 {
		return RetrievalResult{}
	}

	type candidate struct {
		idx        indexedEntry
		similarity float64
	}
	bestByID := make(map[string]candidate)

	for _, item := range items {
		lang, ok := LanguageFromPath(item.Path)
		if !ok {
			continue
		}
		langEntries := r.byLanguage[lang]
		if len(langEntries) == 0 {
			continue
		}
		chunks := SplitContentChunks(item.Content)
		if len(chunks) == 0 {
			continue
		}
		chunkVecs := make([][]float32, 0, len(chunks))
		for _, chunk := range chunks {
			vec := r.embedder.Embed(chunk)
			if !isZeroVector(vec) {
				chunkVecs = append(chunkVecs, vec)
			}
		}
		if len(chunkVecs) == 0 {
			continue
		}
		for _, ie := range langEntries {
			maxSim := 0.0
			for _, cv := range chunkVecs {
				if sim := CosineSimilarity(cv, ie.vector); sim > maxSim {
					maxSim = sim
				}
			}
			if maxSim < r.minSimilarity {
				continue
			}
			prev, exists := bestByID[ie.entry.ID]
			if !exists || maxSim > prev.similarity {
				bestByID[ie.entry.ID] = candidate{idx: ie, similarity: maxSim}
			}
		}
	}

	if len(bestByID) == 0 {
		return RetrievalResult{}
	}

	ranked := make([]candidate, 0, len(bestByID))
	for _, c := range bestByID {
		ranked = append(ranked, c)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].similarity != ranked[j].similarity {
			return ranked[i].similarity > ranked[j].similarity
		}
		return ranked[i].idx.entry.ID < ranked[j].idx.entry.ID
	})

	selected := make([]RetrievedEntry, 0, r.maxEntries)
	seenClass := make(map[string]bool, r.maxEntries)
	totalTokens := 0

	for _, c := range ranked {
		if len(selected) >= r.maxEntries {
			break
		}
		classKey := strings.ToLower(strings.TrimSpace(c.idx.entry.Class))
		if seenClass[classKey] {
			continue
		}
		if totalTokens+c.idx.tokens > r.maxTokens {
			continue
		}
		seenClass[classKey] = true
		totalTokens += c.idx.tokens
		selected = append(selected, RetrievedEntry{
			ID:         c.idx.entry.ID,
			Class:      c.idx.hint.Class,
			Language:   c.idx.entry.Language,
			Similarity: roundSimilarity(c.similarity),
			Tokens:     c.idx.tokens,
			Hint:       c.idx.hint,
		})
	}

	return RetrievalResult{
		Entries:     selected,
		TotalTokens: totalTokens,
	}
}

// LanguageFromPath maps a file path (including chunked segment aliases like
// "pkg/foo.go#chunk0-seg0-L1-50") to the canonical bug-bank language.
func LanguageFromPath(path string) (string, bool) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return "", false
	}
	if idx := strings.Index(cleaned, "#chunk"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(cleaned), ".")) {
	case "go":
		return "Go", true
	case "rs":
		return "Rust", true
	case "ts", "tsx", "mts", "cts":
		return "TypeScript", true
	case "py":
		return "Python", true
	case "gno":
		return "Gno", true
	default:
		return "", false
	}
}

const (
	chunkWindowLines  = 40
	chunkOverlapLines = 10
	maxChunksPerItem  = 64
)

// SplitContentChunks splits a review content item into diff hunks (when unified
// diff hunk headers are present) or bounded overlapping line chunks (for
// post-image file excerpts).
func SplitContentChunks(content string) []string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return nil
	}
	lines := strings.Split(normalized, "\n")

	// Detect unified diff hunks.
	hasHunks := false
	for _, line := range lines {
		if strings.HasPrefix(line, "@@ ") {
			hasHunks = true
			break
		}
	}
	if hasHunks {
		return splitUnifiedDiffHunks(lines)
	}
	return splitLineWindows(lines)
}

func splitUnifiedDiffHunks(lines []string) []string {
	var chunks []string
	var cur []string
	flush := func() {
		if len(cur) == 0 || len(chunks) >= maxChunksPerItem {
			cur = cur[:0]
			return
		}
		text := strings.TrimSpace(strings.Join(cur, "\n"))
		cur = cur[:0]
		if text != "" {
			chunks = append(chunks, text)
		}
	}

	inHunk := false
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			flush()
			inHunk = false
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			flush()
			inHunk = true
			// Include optional function header after closing "@@".
			if end := strings.Index(line[3:], "@@"); end >= 0 {
				headerCtx := strings.TrimSpace(line[3+end+2:])
				if headerCtx != "" {
					cur = append(cur, headerCtx)
				}
			}
			continue
		}
		if !inHunk {
			continue
		}
		// Keep added and context lines (strip leading diff marker); skip pure
		// deletion lines so removed old bugs do not trigger false hits.
		switch {
		case strings.HasPrefix(line, "+"):
			cur = append(cur, line[1:])
		case strings.HasPrefix(line, " "):
			cur = append(cur, line[1:])
		case strings.HasPrefix(line, "-"), strings.HasPrefix(line, "\\"):
			// Skip removed lines and no-newline markers.
		default:
			cur = append(cur, line)
		}
	}
	flush()
	return chunks
}

func splitLineWindows(lines []string) []string {
	if len(lines) <= chunkWindowLines {
		text := strings.TrimSpace(strings.Join(lines, "\n"))
		if text == "" {
			return nil
		}
		return []string{text}
	}
	step := chunkWindowLines - chunkOverlapLines
	if step < 1 {
		step = chunkWindowLines
	}
	var chunks []string
	for start := 0; start < len(lines) && len(chunks) < maxChunksPerItem; start += step {
		end := start + chunkWindowLines
		if end > len(lines) {
			end = len(lines)
		}
		text := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
		if text != "" {
			chunks = append(chunks, text)
		}
		if end == len(lines) {
			break
		}
	}
	return chunks
}

func normalizeVector(in []float32) []float32 {
	out := make([]float32, len(in))
	var normSq float64
	for _, v := range in {
		fv := float64(v)
		normSq += fv * fv
	}
	if normSq <= 0 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return out
	}
	inv := 1.0 / math.Sqrt(normSq)
	for i, v := range in {
		out[i] = float32(float64(v) * inv)
	}
	return out
}

func isZeroVector(v []float32) bool {
	for _, x := range v {
		if x != 0 {
			return false
		}
	}
	return true
}

func roundSimilarity(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return math.Round(v*10000) / 10000
}
