package bugbank

import (
	"context"
	"log"
	"math"
	"path/filepath"
	"regexp"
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
// MaxTokens=750.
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

// ContentKind specifies whether a QueryItem's content should be chunked as
// source code, as a unified diff, or auto-detected.
type ContentKind string

const (
	ContentKindAuto   ContentKind = ""
	ContentKindSource ContentKind = "source"
	ContentKindDiff   ContentKind = "diff"
)

// QueryItem is one file or diff excerpt submitted for review.
type QueryItem struct {
	Path    string
	Content string
	Kind    ContentKind
}

// RetrievedEntry is one selected production bug-bank entry ready for prompt
// injection and review result tracing.
type RetrievedEntry struct {
	ID           string
	Class        string
	Language     string
	Similarity   float64
	Tokens       int
	Hint         PromptHint
	BaseSeverity string
	ElevateOn    []string
	Source       string
}

// RetrievalResult holds the bounded, deduplicated, compressed entries selected
// for a review call.
type RetrievalResult struct {
	Entries        []RetrievedEntry
	TotalTokens    int
	Source         string
	FallbackReason string
}

type indexedEntry struct {
	entry       Entry
	hint        PromptHint
	tokens      int
	vector      []float32
	contentHash string
	codeTokens  []string
}

// Retriever performs language-filtered cosine similarity retrieval over
// production bug-bank entries. It is safe for concurrent use across worker
// goroutines once configured.
type Retriever struct {
	embedder        Embedder
	byLanguage      map[string][]indexedEntry
	byID            map[string]indexedEntry
	securityEntries []indexedEntry
	idf             map[string]float64
	totalEntries    int
	minSimilarity   float64
	maxEntries      int
	maxTokens       int

	// Optional neural embedding recall layer (flag-gated, fail-open to local).
	zeroGEmbedder        QueryEmbedder
	zeroGIndex           *EmbeddingIndex
	zeroGMinSim          float64
	zeroGTopK            int
	zeroGCoveredCount    int
	zeroGUncoveredIDs    map[string]bool
	zeroGUncoveredByLang map[string][]indexedEntry
	hybridRerankEnabled  bool

	// Optional cross-encoder reranker stage (flag-gated, fail-open to recall order).
	reranker            Reranker
	rerankMaxCandidates int
	rerankMinScore      float64

	// Optional 0GM-2.0 cross-session memory recall layer (flag-gated, fail-open).
	zeroGM         MemoryRecaller
	zeroGMMaxHints int

	// Optional Outcome Bank pattern weight adjustment (flag-gated, default OFF, fail-open).
	outcomeWeightsEnabled bool
	outcomeWeights        OutcomeWeightProvider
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
	byID := make(map[string]indexedEntry, len(entries))
	allIndexed := make([]indexedEntry, 0, len(entries))
	secIndexed := make([]indexedEntry, 0)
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

		var vec []float32
		if len(entry.Embedding) == embedder.Dim() {
			vec = normalizeVector(entry.Embedding)
		}
		if len(vec) != embedder.Dim() || isZeroVector(vec) {
			vec = embedder.Embed(entry.EmbeddingText())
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
		if len(entry.ElevateOn) > 0 {
			stored.ElevateOn = make([]string, len(entry.ElevateOn))
			for i, kw := range entry.ElevateOn {
				stored.ElevateOn[i] = strings.ToLower(collapseWhitespace(kw))
			}
		}

		ie := indexedEntry{
			entry:       stored,
			hint:        hint,
			tokens:      tokens,
			vector:      vec,
			contentHash: EntryContentHash(stored),
			codeTokens:  extractCodeSymbolTokens(hint.Class + " " + hint.Trigger + " " + hint.GuardMissing + " " + hint.RootCause),
		}
		byLang[stored.Language] = append(byLang[stored.Language], ie)
		byID[stored.ID] = ie
		allIndexed = append(allIndexed, ie)
		if stored.Category == "security" {
			secIndexed = append(secIndexed, ie)
		}
		total++
	}
	sort.Slice(secIndexed, func(i, j int) bool {
		return secIndexed[i].entry.ID < secIndexed[j].entry.ID
	})

	return &Retriever{
		embedder:        embedder,
		byLanguage:      byLang,
		byID:            byID,
		securityEntries: secIndexed,
		idf:             buildCorpusIDF(allIndexed),
		totalEntries:    total,
		minSimilarity:   minSimilarity,
		maxEntries:      maxEntries,
		maxTokens:       maxTokens,
	}
}

// Clone returns a shallow copy of r sharing the immutable local index
// structures (byLanguage, byID, idf, embedder) so optional retrieval
// extensions such as a freshly built 0G embedding index can be attached on the
// copy and swapped in atomically without mutating an active Retriever.
func (r *Retriever) Clone() *Retriever {
	if r == nil {
		return nil
	}
	copied := *r
	return &copied
}

// SetHybridRerankEnabled toggles zero-cost deterministic IDF-BM25 + RRF
// code-symbol fusion over 0G embedding recall candidates. Must be called
// during initialization before concurrent use.
func (r *Retriever) SetHybridRerankEnabled(enabled bool) {
	if r == nil {
		return
	}
	r.hybridRerankEnabled = enabled
}

// SetZeroGEmbedding attaches an optional pre-computed 0G embedding index and
// query embedder. Passing nil disables the neural layer and keeps local
// retrieval active. Any production entry missing from the index (or whose
// language or content hash drifted) is tracked so RecallCandidatesWithContext
// supplements it via local recall until the index is rebuilt. Must be called
// during initialization before concurrent use.
func (r *Retriever) SetZeroGEmbedding(client QueryEmbedder, index *EmbeddingIndex, minSimilarity float64, topK int) bool {
	if r == nil {
		return false
	}
	if client == nil || index == nil || index.Count() == 0 {
		r.zeroGEmbedder = nil
		r.zeroGIndex = nil
		r.zeroGCoveredCount = 0
		r.zeroGUncoveredIDs = nil
		r.zeroGUncoveredByLang = nil
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(client.Model()), strings.TrimSpace(index.Model())) {
		log.Printf("veriforge bugbank: refusing 0G embedding index model mismatch (client=%q index=%q); keeping local retrieval",
			client.Model(), index.Model())
		r.zeroGEmbedder = nil
		r.zeroGIndex = nil
		r.zeroGCoveredCount = 0
		r.zeroGUncoveredIDs = nil
		r.zeroGUncoveredByLang = nil
		return false
	}
	if minSimilarity <= 0 || minSimilarity > 1 || math.IsNaN(minSimilarity) {
		minSimilarity = DefaultZeroGEmbedMinSim
	}
	if topK < 1 || topK > 200 {
		topK = DefaultZeroGEmbedTopK
	}
	r.zeroGEmbedder = client
	r.zeroGIndex = index
	r.zeroGMinSim = minSimilarity
	r.zeroGTopK = topK

	indexMetaByID := make(map[string]EmbedIndexEntryMeta, len(index.entries))
	for _, meta := range index.entries {
		indexMetaByID[meta.ID] = meta
	}
	covered := 0
	var uncoveredIDs map[string]bool
	var uncoveredByLang map[string][]indexedEntry
	for lang, entries := range r.byLanguage {
		for _, ie := range entries {
			meta, ok := indexMetaByID[ie.entry.ID]
			if ok &&
				meta.Language == ie.entry.Language &&
				(meta.ContentHash == "" || ie.contentHash == "" || meta.ContentHash == ie.contentHash) {
				covered++
				continue
			}
			if uncoveredIDs == nil {
				uncoveredIDs = make(map[string]bool)
				uncoveredByLang = make(map[string][]indexedEntry)
			}
			uncoveredIDs[ie.entry.ID] = true
			uncoveredByLang[lang] = append(uncoveredByLang[lang], ie)
		}
	}
	r.zeroGCoveredCount = covered
	r.zeroGUncoveredIDs = uncoveredIDs
	r.zeroGUncoveredByLang = uncoveredByLang

	if len(uncoveredIDs) > 0 {
		log.Printf("veriforge bugbank: 0G embedding index covers %d/%d production entries (%d uncovered); supplementing uncovered entries via local recall until build-embed-index --incremental=true runs",
			covered, r.totalEntries, len(uncoveredIDs))
	}
	return true
}

// ZeroGCoverage reports how many validated production entries are covered by
// the currently attached 0G embedding index (matching language and content
// hash) out of the total production entries. Returns (0, total) when no 0G
// embedding index is attached.
func (r *Retriever) ZeroGCoverage() (covered, total int) {
	if r == nil {
		return 0, 0
	}
	if r.zeroGIndex == nil {
		return 0, r.totalEntries
	}
	return r.zeroGCoveredCount, r.totalEntries
}

// SetReranker attaches an optional cross-encoder reranker (local llama.cpp
// Qwen3-Reranker-0.6B or future hosted API behind the same Reranker interface).
// Passing nil disables reranking. Must be called during initialization before
// concurrent use.
func (r *Retriever) SetReranker(reranker Reranker, maxCandidates int, minScore float64) {
	if r == nil {
		return
	}
	if reranker == nil {
		r.reranker = nil
		r.rerankMaxCandidates = 0
		r.rerankMinScore = 0
		return
	}
	if maxCandidates < 1 || maxCandidates > 100 {
		maxCandidates = DefaultRerankMaxCandidates
	}
	if minScore < 0 || minScore > 1 || math.IsNaN(minScore) {
		minScore = DefaultRerankMinScore
	}
	r.reranker = reranker
	r.rerankMaxCandidates = maxCandidates
	r.rerankMinScore = minScore
}

// SetZeroGM attaches an optional 0GM-2.0 cross-session memory recaller.
// Passing nil disables 0GM recall. Must be called during initialization before
// concurrent use.
func (r *Retriever) SetZeroGM(client MemoryRecaller, maxHints int) {
	if r == nil {
		return
	}
	if client == nil {
		r.zeroGM = nil
		r.zeroGMMaxHints = 0
		return
	}
	if maxHints < 1 || maxHints > MaxInjectedEntries {
		maxHints = DefaultZeroGMMaxHints
	}
	r.zeroGM = client
	r.zeroGMMaxHints = maxHints
}

// EntryByID returns the validated production entry and prompt hint for id, or
// false if id is absent from the production bank.
func (r *Retriever) EntryByID(id string) (RetrievedEntry, bool) {
	if r == nil {
		return RetrievedEntry{}, false
	}
	ie, ok := r.byID[id]
	if !ok {
		return RetrievedEntry{}, false
	}
	return retrievedFromIndexed(ie, 0, ""), true
}

// ProductionEntries returns a copy of all validated production entries in
// deterministic ID order.
func (r *Retriever) ProductionEntries() []Entry {
	if r == nil || len(r.byID) == 0 {
		return nil
	}
	ids := make([]string, 0, len(r.byID))
	for id := range r.byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Entry, 0, len(ids))
	for _, id := range ids {
		e := r.byID[id].entry
		if len(e.ElevateOn) > 0 {
			e.ElevateOn = append([]string(nil), e.ElevateOn...)
		}
		out = append(out, e)
	}
	return out
}

func retrievedFromIndexed(ie indexedEntry, similarity float64, source string) RetrievedEntry {
	var elevateOn []string
	if len(ie.entry.ElevateOn) > 0 {
		elevateOn = append([]string(nil), ie.entry.ElevateOn...)
	}
	return RetrievedEntry{
		ID:           ie.entry.ID,
		Class:        ie.hint.Class,
		Language:     ie.entry.Language,
		Similarity:   roundSimilarity(similarity),
		Tokens:       ie.tokens,
		Hint:         ie.hint,
		BaseSeverity: ie.entry.BaseSeverity,
		ElevateOn:    elevateOn,
		Source:       source,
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
		weighted   float64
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
		chunks := SplitContentChunksWithKind(item.Content, item.Kind)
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
	weightsActive := r.OutcomeWeightsEnabled()
	for _, c := range bestByID {
		c.weighted = c.similarity
		if weightsActive {
			c.weighted = c.similarity * r.outcomeWeightFor(c.idx.entry.ID)
		}
		ranked = append(ranked, c)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].weighted != ranked[j].weighted {
			return ranked[i].weighted > ranked[j].weighted
		}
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
		classKey := strings.ToLower(c.idx.hint.Class)
		if seenClass[classKey] {
			continue
		}
		if totalTokens+c.idx.tokens > r.maxTokens {
			continue
		}
		seenClass[classKey] = true
		totalTokens += c.idx.tokens
		selected = append(selected, retrievedFromIndexed(c.idx, c.similarity, SourceLocal))
	}

	return RetrievalResult{
		Entries:     selected,
		TotalTokens: totalTokens,
		Source:      SourceLocal,
	}
}

// RetrieveSecurityCrossLanguage retrieves up to maxEntries (hard-capped at
// MaxInjectedEntries = 5) production security-category patterns across all
// languages using the local deterministic embedder. This lets full-codebase
// security audits over languages without dedicated language-partitioned seeds
// (such as WordPress/PHP plugins) still benefit from production security
// pattern hints without touching held-out or measurement banks.
func (r *Retriever) RetrieveSecurityCrossLanguage(items []QueryItem, maxEntries int) RetrievalResult {
	if r == nil || len(r.securityEntries) == 0 || len(items) == 0 {
		return RetrievalResult{}
	}
	limit := r.maxEntries
	if maxEntries > 0 && maxEntries < limit {
		limit = maxEntries
	}
	if limit > MaxInjectedEntries {
		limit = MaxInjectedEntries
	}
	if limit < 1 {
		return RetrievalResult{}
	}

	type candidate struct {
		idx        indexedEntry
		similarity float64
		weighted   float64
	}
	bestByID := make(map[string]candidate)

	for _, item := range items {
		chunks := SplitContentChunksWithKind(item.Content, item.Kind)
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
		for _, ie := range r.securityEntries {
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
	weightsActive := r.OutcomeWeightsEnabled()
	for _, c := range bestByID {
		c.weighted = c.similarity
		if weightsActive {
			c.weighted = c.similarity * r.outcomeWeightFor(c.idx.entry.ID)
		}
		ranked = append(ranked, c)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].weighted != ranked[j].weighted {
			return ranked[i].weighted > ranked[j].weighted
		}
		if ranked[i].similarity != ranked[j].similarity {
			return ranked[i].similarity > ranked[j].similarity
		}
		return ranked[i].idx.entry.ID < ranked[j].idx.entry.ID
	})

	selected := make([]RetrievedEntry, 0, limit)
	seenClass := make(map[string]bool, limit)
	totalTokens := 0
	for _, c := range ranked {
		if len(selected) >= limit {
			break
		}
		classKey := strings.ToLower(c.idx.hint.Class)
		if seenClass[classKey] {
			continue
		}
		if totalTokens+c.idx.tokens > r.maxTokens {
			continue
		}
		seenClass[classKey] = true
		totalTokens += c.idx.tokens
		selected = append(selected, retrievedFromIndexed(c.idx, c.similarity, SourceLocal))
	}
	return RetrievalResult{
		Entries:     selected,
		TotalTokens: totalTokens,
		Source:      SourceLocal,
	}
}

// MatchHintsForFinding matches up to maxHints (hard-capped at
// MaxInjectedEntries = 5) production bug/security pattern entries against a
// single finding's file path, title, category, and evidence snippet. Language-
// matched entries are searched first when the file extension maps to a seeded
// language, supplemented by cross-language security-category entries so every
// audited ecosystem (including PHP/WordPress) gets relevant hint IDs.
func (r *Retriever) MatchHintsForFinding(filePath, category, queryText string, maxHints int) []RetrievedEntry {
	if r == nil || r.totalEntries == 0 || strings.TrimSpace(queryText) == "" {
		return nil
	}
	limit := MaxInjectedEntries
	if maxHints > 0 && maxHints < limit {
		limit = maxHints
	}
	vec := r.embedder.Embed(queryText)
	if isZeroVector(vec) {
		return nil
	}
	floor := r.minSimilarity * 0.6
	if floor < 0.12 {
		floor = 0.12
	}

	type candidate struct {
		idx        indexedEntry
		similarity float64
		weighted   float64
	}
	bestByID := make(map[string]candidate)
	scan := func(pool []indexedEntry, boost float64) {
		for _, ie := range pool {
			sim := CosineSimilarity(vec, ie.vector)
			if sim < floor {
				continue
			}
			score := sim * boost
			prev, exists := bestByID[ie.entry.ID]
			if !exists || score > prev.weighted {
				bestByID[ie.entry.ID] = candidate{idx: ie, similarity: sim, weighted: score}
			}
		}
	}

	if lang, ok := LanguageFromPath(filePath); ok {
		if langPool := r.byLanguage[lang]; len(langPool) > 0 {
			scan(langPool, 1.05)
		}
	}
	if category == "security" || len(bestByID) < limit {
		scan(r.securityEntries, 1.0)
	}
	if len(bestByID) == 0 {
		return nil
	}

	ranked := make([]candidate, 0, len(bestByID))
	weightsActive := r.OutcomeWeightsEnabled()
	for _, c := range bestByID {
		if weightsActive {
			c.weighted *= r.outcomeWeightFor(c.idx.entry.ID)
		}
		ranked = append(ranked, c)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].weighted != ranked[j].weighted {
			return ranked[i].weighted > ranked[j].weighted
		}
		if ranked[i].similarity != ranked[j].similarity {
			return ranked[i].similarity > ranked[j].similarity
		}
		return ranked[i].idx.entry.ID < ranked[j].idx.entry.ID
	})

	selected := make([]RetrievedEntry, 0, limit)
	seenClass := make(map[string]bool, limit)
	for _, c := range ranked {
		if len(selected) >= limit {
			break
		}
		classKey := strings.ToLower(c.idx.hint.Class)
		if seenClass[classKey] {
			continue
		}
		seenClass[classKey] = true
		selected = append(selected, retrievedFromIndexed(c.idx, c.similarity, SourceLocal))
	}
	return selected
}

// RecallCandidatesWithContext recalls up to topK deduplicated production
// candidates using the optional 0G neural embedding index when enabled,
// failing open to the deterministic local 384-dim embedder on any error,
// timeout, budget block, or empty result.
func (r *Retriever) RecallCandidatesWithContext(ctx context.Context, items []QueryItem, topK int) ([]RetrievedEntry, string, string) {
	if r == nil || r.totalEntries == 0 || len(items) == 0 {
		return nil, SourceLocal, ""
	}
	if topK <= 0 {
		topK = r.maxEntries
	}
	if topK > 200 {
		topK = 200
	}

	if r.zeroGEmbedder != nil && r.zeroGIndex != nil {
		candidates, fallbackReason := r.recallZeroGCandidates(ctx, items, topK)
		if len(candidates) > 0 {
			if len(r.zeroGUncoveredIDs) > 0 {
				candidates = r.supplementUncoveredLocalCandidates(items, candidates, topK)
			}
			return candidates, SourceZeroGEmbed, ""
		}
		// Fail-open to local retrieval whenever 0G fails, times out, or returns zero hits.
		local := r.recallLocalCandidates(items, topK)
		return local, SourceLocal, fallbackReason
	}

	return r.recallLocalCandidates(items, topK), SourceLocal, ""
}

// RetrieveWithContext runs the context-aware retrieval path (optional 0G
// embedding recall + optional local cross-encoder reranking, each with hard
// timeouts and automatic fail-open) and enforces the hard maxEntries /
// maxTokens prompt injection budget.
func (r *Retriever) RetrieveWithContext(ctx context.Context, items []QueryItem) RetrievalResult {
	if r == nil || r.totalEntries == 0 || len(items) == 0 {
		return RetrievalResult{}
	}
	if (r.zeroGEmbedder == nil || r.zeroGIndex == nil) && r.reranker == nil && r.zeroGM == nil {
		return r.Retrieve(items)
	}
	topK := r.zeroGTopK
	if r.reranker != nil && r.rerankMaxCandidates > topK {
		topK = r.rerankMaxCandidates
	}
	if topK < r.maxEntries {
		topK = r.maxEntries
	}
	candidates, source, fallbackReason := r.RecallCandidatesWithContext(ctx, items, topK)
	if fallbackReason != "" {
		log.Printf("veriforge bugbank: 0G embedding fallback to local retrieval (%q)", sanitizeReasonForLog(fallbackReason))
	}
	if r.hybridRerankEnabled && source == SourceZeroGEmbed && len(candidates) > 1 {
		var localSupplementIDs map[string]bool
		if len(r.zeroGUncoveredIDs) > 0 {
			for _, c := range candidates {
				if c.Source == SourceLocal {
					if localSupplementIDs == nil {
						localSupplementIDs = make(map[string]bool)
					}
					localSupplementIDs[c.ID] = true
				}
			}
		}
		reranked := r.hybridRerankCandidates(items, candidates)
		if len(reranked) > 0 && reranked[0].Source == SourceZeroGEmbedHybrid {
			if len(localSupplementIDs) > 0 {
				for i := range reranked {
					if localSupplementIDs[reranked[i].ID] {
						reranked[i].Source = SourceLocal
					}
				}
			}
			candidates = reranked
			source = SourceZeroGEmbedHybrid
		}
	}
	upstreamCandidates := candidates
	upstreamSource := source
	if r.reranker != nil && len(candidates) > 0 {
		reranked, rerankSource, rerankFallback := r.rerankCandidates(ctx, items, candidates, source)
		if rerankFallback != "" {
			log.Printf("veriforge bugbank: reranker fallback to %s order (%q)", source, sanitizeReasonForLog(rerankFallback))
			if fallbackReason != "" {
				fallbackReason = fallbackReason + "; " + rerankFallback
			} else {
				fallbackReason = rerankFallback
			}
		} else if len(reranked) > 0 {
			reranked = r.applyOutcomeWeights(reranked)
			bounded := r.SelectBounded(reranked, rerankSource, fallbackReason)
			if len(bounded.Entries) > 0 {
				if r.zeroGM != nil {
					return r.mergeZeroGMHints(ctx, items, reranked, bounded)
				}
				return bounded
			}
			// Reranked entries exceeded prompt budget; keep upstream recall order.
			msg := "reranked candidates exceeded prompt token budget"
			if fallbackReason != "" {
				fallbackReason = fallbackReason + "; " + msg
			} else {
				fallbackReason = msg
			}
		}
	}
	var res RetrievalResult
	if upstreamSource == SourceLocal {
		res = r.Retrieve(items)
		res.FallbackReason = fallbackReason
	} else {
		// Respect the configured neural recall pool size on rerank fallback
		// instead of letting the expanded top-50 reranker pool spill into SelectBounded.
		neuralLimit := r.zeroGTopK
		if neuralLimit < r.maxEntries {
			neuralLimit = r.maxEntries
		}
		fallbackPool := upstreamCandidates
		if len(fallbackPool) > neuralLimit {
			fallbackPool = fallbackPool[:neuralLimit]
		}
		if upstreamSource != SourceZeroGEmbedHybrid {
			fallbackPool = r.applyOutcomeWeights(fallbackPool)
		}
		res = r.SelectBounded(fallbackPool, upstreamSource, fallbackReason)
		if len(res.Entries) == 0 {
			res = r.Retrieve(items)
			msg := "retrieval candidates exceeded prompt token budget"
			if fallbackReason != "" {
				res.FallbackReason = fallbackReason + "; " + msg
			} else {
				res.FallbackReason = msg
			}
		}
	}
	if r.zeroGM != nil {
		res = r.mergeZeroGMHints(ctx, items, upstreamCandidates, res)
	}
	return res
}

func (r *Retriever) mergeZeroGMHints(
	ctx context.Context,
	items []QueryItem,
	upstreamCandidates []RetrievedEntry,
	base RetrievalResult,
) RetrievalResult {
	signal, langs := BuildZeroGMRecallSignal(items, upstreamCandidates)
	if signal == "" {
		return base
	}
	hits, _, _, err := r.zeroGM.RecallPatternIDs(ctx, signal, langs, r.zeroGMMaxHints)
	if err != nil {
		reason := "0gm recall failed: " + err.Error()
		log.Printf("veriforge bugbank: 0GM-2.0 fallback to %s (%q)", base.Source, sanitizeReasonForLog(reason))
		if base.FallbackReason != "" {
			base.FallbackReason += "; " + reason
		} else {
			base.FallbackReason = reason
		}
		return base
	}
	if len(hits) == 0 {
		return base
	}

	langSet := make(map[string]bool, len(langs))
	for _, l := range langs {
		langSet[l] = true
	}
	seenID := make(map[string]bool, len(base.Entries))
	seenClass := make(map[string]bool, len(base.Entries))
	for _, e := range base.Entries {
		seenID[e.ID] = true
		seenClass[strings.ToLower(e.Hint.Class)] = true
	}

	novel := make([]RetrievedEntry, 0, len(hits))
	for _, hit := range hits {
		if seenID[hit.ID] {
			continue
		}
		ie, ok := r.byID[hit.ID]
		if !ok {
			continue
		}
		if len(langSet) > 0 && !langSet[ie.entry.Language] {
			continue
		}
		classKey := strings.ToLower(ie.hint.Class)
		if seenClass[classKey] {
			continue
		}
		seenID[hit.ID] = true
		novel = append(novel, retrievedFromIndexed(ie, hit.Confidence, SourceZeroGM))
	}
	if len(novel) == 0 {
		return base
	}

	merged := append([]RetrievedEntry(nil), base.Entries...)
	primaryLen := len(base.Entries)
	totalTokens := base.TotalTokens
	added := 0
	var replacements []RetrievedEntry
	for _, cand := range novel {
		if added >= r.zeroGMMaxHints {
			break
		}
		classKey := strings.ToLower(cand.Hint.Class)
		if seenClass[classKey] {
			continue
		}
		if len(merged) < r.maxEntries {
			if totalTokens+cand.Tokens <= r.maxTokens {
				merged = append(merged, cand)
				totalTokens += cand.Tokens
				seenClass[classKey] = true
				added++
			}
			continue
		}
		// When all maxEntries slots are filled, replace ONLY trailing entries
		// from the original primary span (never newly appended memory hits)
		// while preserving strongest-first order.
		maxReplace := min(r.zeroGMMaxHints-added+len(replacements), max(0, primaryLen-2))
		if len(replacements) >= maxReplace {
			break
		}
		replaceIdx := primaryLen - 1 - len(replacements)
		if replaceIdx < 0 {
			break
		}
		candidateTokens := totalTokens - merged[replaceIdx].Tokens + cand.Tokens
		if candidateTokens <= r.maxTokens {
			replacements = append(replacements, cand)
			totalTokens = candidateTokens
			seenClass[classKey] = true
			added++
		}
	}
	if len(replacements) > 0 {
		startIdx := primaryLen - len(replacements)
		// Preserve any memory hits that were appended after primaryLen by
		// writing replacements into the tail of the primary span.
		copy(merged[startIdx:primaryLen], replacements)
	}
	if added == 0 {
		return base
	}
	src := base.Source
	if src == "" {
		src = SourceZeroGM
	} else if !strings.Contains(src, SourceZeroGM) {
		src = src + "+" + SourceZeroGM
	}
	return RetrievalResult{
		Entries:        merged,
		TotalTokens:    totalTokens,
		Source:         src,
		FallbackReason: base.FallbackReason,
	}
}

func sanitizeReasonForLog(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func (r *Retriever) rerankCandidates(
	ctx context.Context,
	items []QueryItem,
	candidates []RetrievedEntry,
	upstreamSource string,
) ([]RetrievedEntry, string, string) {
	query := strings.TrimSpace(truncateRunes(MinimizeDiffForEmbedding(items), MaxRerankQueryRunes))
	if query == "" {
		return nil, upstreamSource, "rerank skipped: empty minimized query"
	}
	pool := candidates
	if r.rerankMaxCandidates > 0 && len(pool) > r.rerankMaxCandidates {
		pool = pool[:r.rerankMaxCandidates]
	}
	docs := make([]RerankDocument, len(pool))
	byID := make(map[string]RetrievedEntry, len(pool))
	for i, cand := range pool {
		docs[i] = RerankDocument{
			ID:   cand.ID,
			Text: FormatRerankDocument(cand),
		}
		byID[cand.ID] = cand
	}

	scores, err := r.reranker.Rerank(ctx, query, docs, len(docs))
	if err != nil {
		return nil, upstreamSource, err.Error()
	}

	rerankSource := SourceLocalRerank
	if upstreamSource == SourceZeroGEmbed || upstreamSource == SourceZeroGEmbedHybrid {
		rerankSource = SourceZeroGEmbedRerank
	}

	out := make([]RetrievedEntry, 0, len(scores))
	for _, sc := range scores {
		if math.IsNaN(sc.Score) || math.IsInf(sc.Score, 0) || sc.Score < r.rerankMinScore {
			continue
		}
		cand, ok := byID[sc.ID]
		if !ok {
			continue
		}
		cand.Similarity = roundSimilarity(sc.Score)
		if cand.Source == SourceLocal {
			cand.Source = SourceLocalRerank
		} else {
			cand.Source = rerankSource
		}
		out = append(out, cand)
	}
	if len(out) == 0 {
		return nil, upstreamSource, "rerank produced zero candidates above min score"
	}
	return out, rerankSource, ""
}

// truncateRunes returns s capped to at most maxRunes Unicode code points
// without splitting multi-byte UTF-8 sequences.
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// SelectBounded applies class deduplication and the hard maxEntries / maxTokens
// prompt injection caps to an ordered candidate list.
func (r *Retriever) SelectBounded(candidates []RetrievedEntry, source, fallbackReason string) RetrievalResult {
	if r == nil || len(candidates) == 0 {
		return RetrievalResult{Source: source, FallbackReason: fallbackReason}
	}
	selected := make([]RetrievedEntry, 0, r.maxEntries)
	seenClass := make(map[string]bool, r.maxEntries)
	totalTokens := 0
	for _, cand := range candidates {
		if len(selected) >= r.maxEntries {
			break
		}
		classKey := strings.ToLower(cand.Hint.Class)
		if seenClass[classKey] {
			continue
		}
		if totalTokens+cand.Tokens > r.maxTokens {
			continue
		}
		seenClass[classKey] = true
		totalTokens += cand.Tokens
		if cand.Source == "" {
			cand.Source = source
		}
		selected = append(selected, cand)
	}
	return RetrievalResult{
		Entries:        selected,
		TotalTokens:    totalTokens,
		Source:         source,
		FallbackReason: fallbackReason,
	}
}

func (r *Retriever) recallZeroGCandidates(ctx context.Context, items []QueryItem, topK int) ([]RetrievedEntry, string) {
	langs := make(map[string]bool)
	for _, item := range items {
		if lang, ok := LanguageFromPath(item.Path); ok {
			langs[lang] = true
		}
	}
	if len(langs) == 0 {
		return nil, "no supported languages in query"
	}
	minimized := MinimizeDiffForEmbedding(items)
	if minimized == "" {
		return nil, "empty minimized query"
	}
	qVec, _, err := r.zeroGEmbedder.EmbedQuery(ctx, minimized)
	if err != nil {
		return nil, err.Error()
	}
	if len(qVec) != r.zeroGIndex.Dim() {
		return nil, "query embedding dimension mismatch with index"
	}
	// Over-fetch from the index so stale hashes, absent IDs, or class dupes
	// do not starve eligible neural hits before the topK cut.
	fetchK := max(topK*4, topK+64)
	if idxCount := r.zeroGIndex.Count(); fetchK > idxCount {
		fetchK = idxCount
	}
	hits := r.zeroGIndex.SearchTopK(qVec, langs, fetchK, r.zeroGMinSim)
	if len(hits) == 0 {
		return nil, "no index hits above floor"
	}
	out := make([]RetrievedEntry, 0, min(len(hits), topK))
	seenClass := make(map[string]bool, min(len(hits), topK))
	for _, hit := range hits {
		if len(out) >= topK {
			break
		}
		ie, ok := r.byID[hit.ID]
		if !ok {
			continue
		}
		if hit.Language != "" && ie.entry.Language != hit.Language {
			continue
		}
		if hit.ContentHash != "" && ie.contentHash != "" && hit.ContentHash != ie.contentHash {
			continue
		}
		classKey := strings.ToLower(ie.hint.Class)
		if seenClass[classKey] {
			continue
		}
		seenClass[classKey] = true
		out = append(out, retrievedFromIndexed(ie, hit.Similarity, SourceZeroGEmbed))
	}
	if len(out) == 0 {
		return nil, "no matching production entries in index"
	}
	return out, ""
}

func (r *Retriever) supplementUncoveredLocalCandidates(items []QueryItem, neuralCandidates []RetrievedEntry, topK int) []RetrievedEntry {
	if len(r.zeroGUncoveredByLang) == 0 || topK <= 0 {
		return neuralCandidates
	}
	supplementLimit := r.maxEntries
	if supplementLimit <= 0 {
		supplementLimit = MaxInjectedEntries
	}
	if topK < supplementLimit {
		supplementLimit = topK
	}
	localHits := r.recallLocalCandidatesFromMap(items, r.zeroGUncoveredByLang, supplementLimit)
	if len(localHits) == 0 {
		return neuralCandidates
	}

	base := make([]RetrievedEntry, len(neuralCandidates))
	copy(base, neuralCandidates)
	seenID := make(map[string]bool, len(base))
	classIdx := make(map[string]int, len(base))
	for i, c := range base {
		seenID[c.ID] = true
		classKey := strings.ToLower(c.Hint.Class)
		if _, exists := classIdx[classKey]; !exists {
			classIdx[classKey] = i
		}
	}

	replaced := false
	distinctLocal := make([]RetrievedEntry, 0, len(localHits))
	for _, c := range localHits {
		if seenID[c.ID] {
			continue
		}
		seenID[c.ID] = true
		classKey := strings.ToLower(c.Hint.Class)
		if idx, exists := classIdx[classKey]; exists {
			if c.Similarity > base[idx].Similarity || (c.Similarity == base[idx].Similarity && c.ID < base[idx].ID) {
				base[idx] = c
				replaced = true
			}
			continue
		}
		distinctLocal = append(distinctLocal, c)
	}
	if !replaced && len(distinctLocal) == 0 {
		return neuralCandidates
	}

	if replaced {
		sort.Slice(base, func(i, j int) bool {
			if base[i].Similarity != base[j].Similarity {
				return base[i].Similarity > base[j].Similarity
			}
			return base[i].ID < base[j].ID
		})
	}

	if len(base)+len(distinctLocal) > topK {
		keepNeural := topK - len(distinctLocal)
		if keepNeural < r.maxEntries {
			keepNeural = r.maxEntries
		}
		if keepNeural < len(base) {
			base = base[:keepNeural]
		}
	}

	merged := make([]RetrievedEntry, 0, len(base)+len(distinctLocal))
	merged = append(merged, base...)
	merged = append(merged, distinctLocal...)
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Similarity != merged[j].Similarity {
			return merged[i].Similarity > merged[j].Similarity
		}
		return merged[i].ID < merged[j].ID
	})
	if len(merged) > topK {
		merged = merged[:topK]
	}
	return merged
}

func (r *Retriever) recallLocalCandidates(items []QueryItem, topK int) []RetrievedEntry {
	return r.recallLocalCandidatesFromMap(items, r.byLanguage, topK)
}

func (r *Retriever) recallLocalCandidatesFromMap(items []QueryItem, byLang map[string][]indexedEntry, topK int) []RetrievedEntry {
	if len(byLang) == 0 || topK <= 0 {
		return nil
	}
	type candidate struct {
		idx        indexedEntry
		similarity float64
		weighted   float64
	}
	bestByID := make(map[string]candidate)
	for _, item := range items {
		lang, ok := LanguageFromPath(item.Path)
		if !ok {
			continue
		}
		langEntries := byLang[lang]
		if len(langEntries) == 0 {
			continue
		}
		chunks := SplitContentChunksWithKind(item.Content, item.Kind)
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
		return nil
	}
	ranked := make([]candidate, 0, len(bestByID))
	weightsActive := r.OutcomeWeightsEnabled()
	for _, c := range bestByID {
		c.weighted = c.similarity
		if weightsActive {
			c.weighted = c.similarity * r.outcomeWeightFor(c.idx.entry.ID)
		}
		ranked = append(ranked, c)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].weighted != ranked[j].weighted {
			return ranked[i].weighted > ranked[j].weighted
		}
		if ranked[i].similarity != ranked[j].similarity {
			return ranked[i].similarity > ranked[j].similarity
		}
		return ranked[i].idx.entry.ID < ranked[j].idx.entry.ID
	})
	out := make([]RetrievedEntry, 0, min(len(ranked), topK))
	seenClass := make(map[string]bool, topK)
	for _, c := range ranked {
		if len(out) >= topK {
			break
		}
		classKey := strings.ToLower(c.idx.hint.Class)
		if seenClass[classKey] {
			continue
		}
		seenClass[classKey] = true
		out = append(out, retrievedFromIndexed(c.idx, c.similarity, SourceLocal))
	}
	return out
}

// LanguageFromPath maps a file path (including chunked segment aliases like
// "pkg/foo.go#chunk0-seg0-L1-50") to the canonical bug-bank language.
func LanguageFromPath(path string) (string, bool) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return "", false
	}
	if loc := chunkSegmentSuffixPattern.FindStringIndex(cleaned); loc != nil {
		cleaned = cleaned[:loc[0]]
	}
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(cleaned), ".")) {
	case "go":
		return "Go", true
	case "rs":
		return "Rust", true
	case "ts", "tsx", "mts", "cts":
		return "TypeScript", true
	case "js", "jsx", "mjs", "cjs":
		return "JavaScript", true
	case "py":
		return "Python", true
	case "gno":
		return "Gno", true
	case "md", "markdown":
		return "Markdown", true
	case "css":
		return "CSS", true
	case "toml":
		return "TOML", true
	case "yaml", "yml":
		return "YAML", true
	default:
		return "", false
	}
}

const (
	chunkWindowLines       = 40
	chunkOverlapLines      = 10
	maxChunksPerItem       = 64
	maxAdaptiveWindowLines = 120
	maxStandardChunkLines  = (maxChunksPerItem-1)*(chunkWindowLines-chunkOverlapLines) + chunkWindowLines
)

var (
	chunkSegmentSuffixPattern    = regexp.MustCompile(`(?:-dup\d+)?#chunk\d+-seg\d+-L\d+-\d+$`)
	unifiedDiffHunkHeaderPattern = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+\d+(?:,\d+)? @@`)
	diffMetadataPrefixes         = []string{
		"diff --git ",
		"index ",
		"Index: ",
		"new file mode ",
		"deleted file mode ",
		"old mode ",
		"new mode ",
		"similarity index ",
		"dissimilarity index ",
		"rename from ",
		"rename to ",
		"copy from ",
		"copy to ",
		"Binary files ",
		"GIT binary patch",
	}
)

// SplitContentChunks splits a review content item into diff hunks (when unified
// diff hunk headers are present) or bounded overlapping line chunks (for
// post-image file excerpts).
func SplitContentChunks(content string) []string {
	return SplitContentChunksWithKind(content, ContentKindAuto)
}

// SplitContentChunksWithKind splits a review content item according to kind:
// ContentKindSource always uses bounded line windows, ContentKindDiff always
// parses unified diff hunks, and ContentKindAuto uses strict unified diff
// detection so embedded patch literals inside source files do not hide source.
func SplitContentChunksWithKind(content string, kind ContentKind) []string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return nil
	}
	lines := strings.Split(normalized, "\n")

	switch kind {
	case ContentKindSource:
		return splitLineWindows(lines)
	case ContentKindDiff:
		return splitUnifiedDiffHunks(lines)
	default:
		if isUnifiedDiff(lines) {
			return splitUnifiedDiffHunks(lines)
		}
		return splitLineWindows(lines)
	}
}

func isDiffHeaderAt(lines []string, idx int, inHunk bool) bool {
	line := lines[idx]
	for _, prefix := range diffMetadataPrefixes {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	if !inHunk {
		return strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "===")
	}
	// Inside a hunk, "--- comment" can be a deleted "-- comment" line; only
	// treat it as a new file header when immediately paired with "+++ ".
	return strings.HasPrefix(line, "--- ") && idx+1 < len(lines) && strings.HasPrefix(lines[idx+1], "+++ ")
}

func isUnifiedDiff(lines []string) bool {
	inHunk := false
	hasHunk := false
	hasHunkBodyLine := false

	for i, line := range lines {
		if line == "" {
			continue
		}
		if isDiffHeaderAt(lines, i, inHunk) {
			inHunk = false
			continue
		}
		if unifiedDiffHunkHeaderPattern.MatchString(line) {
			inHunk = true
			hasHunk = true
			continue
		}
		if !inHunk {
			return false
		}
		switch line[0] {
		case '+', '-', ' ', '\\':
			hasHunkBodyLine = true
		default:
			return false
		}
	}
	return hasHunk && hasHunkBodyLine
}

func splitUnifiedDiffHunks(lines []string) []string {
	var chunks []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		chunks = append(chunks, splitHunkLineWindows(cur)...)
		cur = cur[:0]
	}

	inHunk := false
	for i, line := range lines {
		if isDiffHeaderAt(lines, i, inHunk) {
			flush()
			inHunk = false
			continue
		}
		if loc := unifiedDiffHunkHeaderPattern.FindStringIndex(line); loc != nil {
			flush()
			inHunk = true
			// Include optional function header after closing "@@".
			if headerCtx := strings.TrimSpace(line[loc[1]:]); headerCtx != "" {
				cur = append(cur, headerCtx)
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
	if len(chunks) <= maxChunksPerItem {
		return chunks
	}
	// Evenly sample across all hunk windows (including first and last) so long
	// diffs do not lose tail hunks.
	sampled := make([]string, maxChunksPerItem)
	for i := 0; i < maxChunksPerItem; i++ {
		idx := i * (len(chunks) - 1) / (maxChunksPerItem - 1)
		sampled[i] = chunks[idx]
	}
	return sampled
}

func splitHunkLineWindows(lines []string) []string {
	if len(lines) <= chunkWindowLines {
		text := strings.TrimSpace(strings.Join(lines, "\n"))
		if text == "" {
			return nil
		}
		return []string{text}
	}
	if len(lines) <= maxStandardChunkLines {
		return sliceLineWindows(lines, chunkWindowLines, chunkWindowLines-chunkOverlapLines)
	}

	span := len(lines) - chunkWindowLines
	chunks := make([]string, 0, maxChunksPerItem)
	for i := 0; i < maxChunksPerItem; i++ {
		start := i * span / (maxChunksPerItem - 1)
		end := start + chunkWindowLines
		if end > len(lines) {
			end = len(lines)
		}
		if text := strings.TrimSpace(strings.Join(lines[start:end], "\n")); text != "" {
			chunks = append(chunks, text)
		}
	}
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
	if len(lines) <= maxStandardChunkLines {
		return sliceLineWindows(lines, chunkWindowLines, chunkWindowLines-chunkOverlapLines)
	}

	step := (len(lines) - chunkOverlapLines + maxChunksPerItem - 1) / maxChunksPerItem
	window := step + chunkOverlapLines
	if window <= maxAdaptiveWindowLines {
		return sliceLineWindows(lines, window, step)
	}

	span := len(lines) - maxAdaptiveWindowLines
	chunks := make([]string, 0, maxChunksPerItem)
	for i := 0; i < maxChunksPerItem; i++ {
		start := i * span / (maxChunksPerItem - 1)
		end := start + maxAdaptiveWindowLines
		if end > len(lines) {
			end = len(lines)
		}
		if text := strings.TrimSpace(strings.Join(lines[start:end], "\n")); text != "" {
			chunks = append(chunks, text)
		}
	}
	return chunks
}

func sliceLineWindows(lines []string, window, step int) []string {
	if step < 1 {
		step = window
	}
	chunks := make([]string, 0, maxChunksPerItem)
	for start := 0; start < len(lines) && len(chunks) < maxChunksPerItem; start += step {
		end := start + window
		if end > len(lines) {
			end = len(lines)
		}
		if text := strings.TrimSpace(strings.Join(lines[start:end], "\n")); text != "" {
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
