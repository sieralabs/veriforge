package bugbank

import (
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
		classKey := strings.ToLower(c.idx.hint.Class)
		if seenClass[classKey] {
			continue
		}
		if totalTokens+c.idx.tokens > r.maxTokens {
			continue
		}
		seenClass[classKey] = true
		totalTokens += c.idx.tokens
		var elevateOn []string
		if len(c.idx.entry.ElevateOn) > 0 {
			elevateOn = append([]string(nil), c.idx.entry.ElevateOn...)
		}
		selected = append(selected, RetrievedEntry{
			ID:           c.idx.entry.ID,
			Class:        c.idx.hint.Class,
			Language:     c.idx.entry.Language,
			Similarity:   roundSimilarity(c.similarity),
			Tokens:       c.idx.tokens,
			Hint:         c.idx.hint,
			BaseSeverity: c.idx.entry.BaseSeverity,
			ElevateOn:    elevateOn,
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
