// Package bugbank implements deterministic local 384-dimensional embedding
// retrieval over the production bug bank.
//
// Design:
//   - Embedding to choose, brutal compression to present: production entries
//     store compressed defect patterns (class / trigger / guard-missing /
//     example / trap, ~60-90 tokens each). Provenance is stored offline in
//     seed/on-disk metadata for auditing and is NEVER included in prompts or
//     retrieval hints.
//   - Strict isolation: ONLY entries explicitly marked bank="production" from
//     the embedded reviewed seed or the production bank directory are eligible. Measurement / held-out
//     entries (including PRs #51-#53 and eval-dataset fixtures) are rejected
//     both at load time and at retrieval time.
//   - Local zero-cost v1 embedder: HashedNGramEmbedder produces deterministic
//     L2-normalized 384-dim signed hashed n-gram TF vectors behind the
//     Embedder interface so a local neural embedding model can swap in later
//     without changing retrieval callers.
package bugbank

import (
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"unicode"
)

// EmbeddingDim is the fixed embedding vector dimensionality (384).
const EmbeddingDim = 384

// Embedder maps text (code chunks/hunks or compressed bug-bank entries) into a
// fixed-dimension L2-normalized float32 vector.
type Embedder interface {
	// Name returns a short identifier for this embedder implementation.
	Name() string
	// Dim returns the vector dimensionality (EmbeddingDim = 384).
	Dim() int
	// Embed returns a deterministic L2-normalized vector of length Dim().
	// Empty or tokenless input returns a zero vector of length Dim().
	Embed(text string) []float32
}

// HashedNGramEmbedder is the v1 deterministic local 384-dim embedder.
//
// Honest implementation note: this is NOT a neural embedding model. It builds
// a sublinear TF feature map from code-aware word/identifier unigrams, adjacent
// token bigrams, and bounded character 3/4-grams, projects features into 384
// dimensions via signed FNV-1a feature hashing (Weinberger hashing trick so
// unrelated texts have ~0 expected cosine similarity), and L2-normalizes the
// result.
type HashedNGramEmbedder struct{}

// NewHashedNGramEmbedder returns the default v1 deterministic local embedder.
func NewHashedNGramEmbedder() *HashedNGramEmbedder {
	return &HashedNGramEmbedder{}
}

// Name implements Embedder.
func (*HashedNGramEmbedder) Name() string {
	return "hashed-ngram-tf-384"
}

// Dim implements Embedder.
func (*HashedNGramEmbedder) Dim() int {
	return EmbeddingDim
}

const (
	maxEmbedInputBytes    = 32768
	maxTokensPerEmbed     = 512
	weightUnigram         = 1.0
	weightBigram          = 1.25
	weightCharNGram       = 0.45
	maxCharNGramTokenRune = 24
)

// Embed implements Embedder.
func (*HashedNGramEmbedder) Embed(text string) []float32 {
	vec := make([]float32, EmbeddingDim)
	if len(text) > maxEmbedInputBytes {
		text = text[:maxEmbedInputBytes]
	}
	tokens := tokenizeCode(text)
	if len(tokens) == 0 {
		return vec
	}
	if len(tokens) > maxTokensPerEmbed {
		tokens = tokens[:maxTokensPerEmbed]
	}

	type feat struct {
		count  int
		weight float64
	}
	counts := make(map[string]feat, len(tokens)*4)
	add := func(key string, weight float64) {
		f := counts[key]
		f.count++
		if weight > f.weight {
			f.weight = weight
		}
		counts[key] = f
	}

	for i, tok := range tokens {
		add("u:"+tok, weightUnigram)
		if i > 0 {
			add("b:"+tokens[i-1]+"+"+tok, weightBigram)
		}
		runes := []rune(tok)
		if len(runes) >= 3 && len(runes) <= maxCharNGramTokenRune {
			padded := make([]rune, 0, len(runes)+2)
			padded = append(padded, '^')
			padded = append(padded, runes...)
			padded = append(padded, '$')
			for j := 0; j+3 <= len(padded); j++ {
				add("c3:"+string(padded[j:j+3]), weightCharNGram)
			}
			for j := 0; j+4 <= len(padded); j++ {
				add("c4:"+string(padded[j:j+4]), weightCharNGram)
			}
		}
	}

	features := make([]string, 0, len(counts))
	for feature := range counts {
		features = append(features, feature)
	}
	sort.Strings(features)

	var accum [EmbeddingDim]float64
	for _, feature := range features {
		f := counts[feature]
		tf := 1.0 + math.Log(float64(f.count))
		bucket, sign := signedFeatureHash(feature)
		accum[bucket] += sign * tf * f.weight
	}

	var normSq float64
	for _, v := range accum {
		normSq += v * v
	}
	if normSq == 0 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return vec
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	for i, v := range accum {
		vec[i] = float32(v * invNorm)
	}
	return vec
}

// signedFeatureHash maps a feature string deterministically to a bucket in
// [0, EmbeddingDim) and a sign (+1 or -1) using 64-bit FNV-1a.
func signedFeatureHash(feature string) (int, float64) {
	h := fnv.New64a()
	_, _ = h.Write([]byte(feature))
	sum := h.Sum64()
	bucket := int(sum % EmbeddingDim)
	// Use an independent high bit mixed with a second fold for the sign so
	// bucket and sign do not correlate.
	signBit := ((sum >> 32) ^ (sum >> 48) ^ (sum >> 63)) & 1
	if signBit == 0 {
		return bucket, 1.0
	}
	return bucket, -1.0
}

// tokenizeCode splits code and natural-language defect descriptions into
// lowercase tokens, breaking camelCase, PascalCase, snake_case, and
// punctuation while preserving meaningful code operators/tokens (e.g. "../").
func tokenizeCode(text string) []string {
	var tokens []string
	var cur []rune

	flush := func() {
		if len(cur) == 0 {
			return
		}
		tok := strings.ToLower(string(cur))
		cur = cur[:0]
		if len(tok) >= 2 && !isStopToken(tok) {
			tokens = append(tokens, tok)
		}
	}

	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		// Preserve "../" and "..\" path-traversal markers as explicit tokens.
		if r == '.' && i+2 < len(runes) && runes[i+1] == '.' && (runes[i+2] == '/' || runes[i+2] == '\\') {
			flush()
			tokens = append(tokens, "dotdot-sep")
			i += 2
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if len(cur) > 0 {
				prev := cur[len(cur)-1]
				// Split camelCase: lower/digit -> Upper
				if (unicode.IsLower(prev) || unicode.IsDigit(prev)) && unicode.IsUpper(r) {
					flush()
				} else if unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
					// Split acronym boundary: HTTPServer -> HTTP + Server
					flush()
				}
			}
			cur = append(cur, r)
			continue
		}
		flush()
	}
	flush()
	return tokens
}

// isStopToken filters ultra-common glue words that add noise without
// distinguishing defect classes.
func isStopToken(tok string) bool {
	switch tok {
	case "the", "and", "for", "with", "that", "this", "from", "into", "when", "then",
		"are", "was", "were", "not", "but", "can", "may", "has", "have", "its",
		"use", "used", "using", "only", "also", "any", "all", "one", "two":
		return true
	}
	return false
}

// CosineSimilarity computes the cosine similarity between two EmbeddingDim
// vectors. Returns 0 for mismatched lengths, zero vectors, or non-finite values.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) != EmbeddingDim || len(b) != EmbeddingDim {
		return 0
	}
	var dot, normA, normB float64
	for i := 0; i < EmbeddingDim; i++ {
		va := float64(a[i])
		vb := float64(b[i])
		dot += va * vb
		normA += va * va
		normB += vb * vb
	}
	if normA <= 0 || normB <= 0 || math.IsNaN(dot) || math.IsInf(dot, 0) {
		return 0
	}
	sim := dot / math.Sqrt(normA*normB)
	if math.IsNaN(sim) || math.IsInf(sim, 0) {
		return 0
	}
	if sim > 1 {
		return 1
	}
	if sim < -1 {
		return -1
	}
	return sim
}
