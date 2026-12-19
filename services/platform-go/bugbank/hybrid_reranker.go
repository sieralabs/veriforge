package bugbank

import (
	"math"
	"sort"
	"strings"
)

// SourceZeroGEmbedHybrid labels retrieval results recalled via 0G neural
// embeddings and reranked deterministically via in-process IDF-BM25 + RRF
// code-symbol fusion (<1ms, zero external API cost).
const SourceZeroGEmbedHybrid = "0g-embed+hybrid"

const (
	hybridRRFEmbedWeight   = 0.65
	hybridRRFEmbedK        = 12.0
	hybridRRFLexWeight     = 0.35
	hybridRRFLexK          = 18.0
	hybridCosineTieBreaker = 0.02
)

// HybridRerankEnabledFromEnv returns whether the zero-cost deterministic
// IDF-BM25 + RRF hybrid reranker is enabled over 0G embedding candidates.
// Defaults to true; set VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED=false|0|no|off
// to disable.
func HybridRerankEnabledFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		return true
	}
	raw := strings.ToLower(strings.TrimSpace(getenv("VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED")))
	switch raw {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// extractCodeSymbolTokens splits source/diff/pattern text into deduplicated
// lowercase domain & identifier tokens (splitting camelCase and snake_case,
// dropping generic code/English stopwords so rare API/bug tokens dominate IDF).
func extractCodeSymbolTokens(s string) []string {
	if s == "" {
		return nil
	}
	seen := make(map[string]struct{}, 32)
	out := make([]string, 0, 32)
	var cur []byte
	flush := func() {
		if len(cur) >= 3 {
			w := strings.ToLower(string(cur))
			if !isHybridStopword(w) {
				if _, dup := seen[w]; !dup {
					seen[w] = struct{}{}
					out = append(out, w)
				}
			}
		}
		cur = cur[:0]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if isLower || isUpper || isDigit {
			// Split camelCase boundaries (lower/digit -> Upper) and acronym-to-word
			// transitions (e.g. HTTPServer -> http, server; UTF8Bom -> utf8, bom).
			if isUpper && len(cur) > 0 {
				prev := cur[len(cur)-1]
				prevLowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
				nextLower := i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z'
				prevUpper := prev >= 'A' && prev <= 'Z'
				if prevLowerOrDigit || (prevUpper && nextLower) {
					flush()
				}
			}
			cur = append(cur, c)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func isHybridStopword(w string) bool {
	switch w {
	case "the", "and", "for", "with", "that", "this", "from", "return", "func",
		"const", "var", "let", "def", "pub", "err", "nil", "true", "false",
		"string", "int", "bool", "error", "import", "package", "struct", "type",
		"else", "case", "switch", "when", "into", "only", "not", "are", "use",
		"can", "may", "does", "without", "before", "after", "value", "values",
		"data", "code", "file", "line", "call", "check", "input", "output", "state":
		return true
	default:
		return false
	}
}

func buildCorpusIDF(entries []indexedEntry) map[string]float64 {
	if len(entries) == 0 {
		return nil
	}
	df := make(map[string]int, 4096)
	for _, ie := range entries {
		for _, tok := range ie.codeTokens {
			df[tok]++
		}
	}
	n := float64(len(entries))
	idf := make(map[string]float64, len(df))
	for tok, count := range df {
		idf[tok] = math.Log((n+1.0)/(float64(count)+1.0)) + 1.0
	}
	return idf
}

// hybridRerankCandidates reorders neural embedding recall candidates by fusing
// their semantic cosine rank with an IDF-weighted code-symbol overlap rank via
// Reciprocal Rank Fusion (RRF). It preserves each candidate's original cosine
// Similarity value so telemetry and min-similarity diagnostics remain accurate.
func (r *Retriever) hybridRerankCandidates(items []QueryItem, candidates []RetrievedEntry) []RetrievedEntry {
	if r == nil || len(candidates) <= 1 || len(items) == 0 {
		return candidates
	}
	// Extract query code-symbol tokens across submitted paths and contents.
	diffTokens := make(map[string]struct{}, 64)
	for _, item := range items {
		for _, tok := range extractCodeSymbolTokens(item.Path) {
			diffTokens[tok] = struct{}{}
		}
		for _, tok := range extractCodeSymbolTokens(item.Content) {
			diffTokens[tok] = struct{}{}
		}
	}
	if len(diffTokens) == 0 {
		return candidates
	}

	lexScores := make([]float64, len(candidates))
	hasAnyLexMatch := false
	for i, cand := range candidates {
		var patTokens []string
		if ie, ok := r.byID[cand.ID]; ok && len(ie.codeTokens) > 0 {
			patTokens = ie.codeTokens
		} else {
			patTokens = extractCodeSymbolTokens(cand.Hint.Class + " " + cand.Hint.Trigger + " " + cand.Hint.GuardMissing + " " + cand.Hint.RootCause)
		}
		var sum, norm float64
		for _, tok := range patTokens {
			w := r.idf[tok]
			if w <= 0 {
				w = 1.0
			}
			norm += w
			if _, hit := diffTokens[tok]; hit {
				sum += w
			}
		}
		if norm > 0 && sum > 0 {
			lexScores[i] = sum / math.Sqrt(norm)
			hasAnyLexMatch = true
		}
	}
	if !hasAnyLexMatch {
		return candidates
	}

	lexOrder := make([]int, len(candidates))
	for i := range lexOrder {
		lexOrder[i] = i
	}
	sort.Slice(lexOrder, func(a, b int) bool {
		if lexScores[lexOrder[a]] != lexScores[lexOrder[b]] {
			return lexScores[lexOrder[a]] > lexScores[lexOrder[b]]
		}
		return lexOrder[a] < lexOrder[b]
	})
	lexRank := make([]int, len(candidates))
	for rank, idx := range lexOrder {
		lexRank[idx] = rank
	}

	type scoredCandidate struct {
		entry RetrievedEntry
		rrf   float64
		orig  int
	}
	scored := make([]scoredCandidate, len(candidates))
	for embedRank, cand := range candidates {
		rrfEmbed := 1.0 / (hybridRRFEmbedK + float64(embedRank))
		rrfLex := 0.0
		if lexScores[embedRank] > 0 {
			rrfLex = 1.0 / (hybridRRFLexK + float64(lexRank[embedRank]))
		}
		sim := cand.Similarity
		if math.IsNaN(sim) || math.IsInf(sim, 0) || sim < 0 {
			sim = 0
		} else if sim > 1 {
			sim = 1
		}
		score := hybridRRFEmbedWeight*rrfEmbed + hybridRRFLexWeight*rrfLex + hybridCosineTieBreaker*sim
		if r.OutcomeWeightsEnabled() {
			score *= r.outcomeWeightFor(cand.ID)
		}
		scored[embedRank] = scoredCandidate{
			entry: cand,
			rrf:   score,
			orig:  embedRank,
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].rrf != scored[j].rrf {
			return scored[i].rrf > scored[j].rrf
		}
		return scored[i].orig < scored[j].orig
	})

	out := make([]RetrievedEntry, len(scored))
	for i, s := range scored {
		entry := s.entry
		entry.Source = SourceZeroGEmbedHybrid
		out[i] = entry
	}
	return out
}
