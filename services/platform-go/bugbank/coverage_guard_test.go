package bugbank

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

type countingEmbedder struct {
	inner Embedder
	calls atomic.Int64
}

func (c *countingEmbedder) Name() string { return c.inner.Name() }
func (c *countingEmbedder) Dim() int     { return c.inner.Dim() }
func (c *countingEmbedder) Embed(text string) []float32 {
	c.calls.Add(1)
	return c.inner.Embed(text)
}

type captureQueryReranker struct {
	lastQuery string
	lastDocs  []RerankDocument
	calls     int
}

func (c *captureQueryReranker) Name() string { return "capture-mock-reranker" }
func (c *captureQueryReranker) Rerank(_ context.Context, query string, docs []RerankDocument, _ int) ([]RerankScore, error) {
	c.calls++
	c.lastQuery = query
	c.lastDocs = append([]RerankDocument(nil), docs...)
	scores := make([]RerankScore, len(docs))
	for i, d := range docs {
		scores[i] = RerankScore{ID: d.ID, Score: 0.9 - float64(i)*0.05}
	}
	return scores, nil
}

func TestZeroGCoverageFullIndexDoesZeroSupplementWork(t *testing.T) {
	var nilRetriever *Retriever
	if cov, tot := nilRetriever.ZeroGCoverage(); cov != 0 || tot != 0 {
		t.Fatalf("expected nil retriever coverage (0, 0), got (%d, %d)", cov, tot)
	}

	e1 := sampleProdEntry("pb-go-cov-full-01", "Go", "auth_bypass", "verify signature check bypass")
	e2 := sampleProdEntry("pb-go-cov-full-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	entries := []Entry{e1, e2}

	counter := &countingEmbedder{inner: NewHashedNGramEmbedder()}
	retriever := NewRetriever(counter, entries, 0.10, 5, MaxInjectedTokens)

	// Before attaching an index, coverage reports (0, N).
	if cov, tot := retriever.ZeroGCoverage(); cov != 0 || tot != 2 {
		t.Fatalf("expected coverage (0, 2) before SetZeroGEmbedding, got (%d, %d)", cov, tot)
	}

	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 3, entries, [][]float32{
		{1, 0, 0},
		{0.9, 0.4, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	stubEmbedder := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0, 0}}
	if !retriever.SetZeroGEmbedding(stubEmbedder, idx, 0.40, 10) {
		t.Fatal("expected SetZeroGEmbedding to succeed")
	}

	if cov, tot := retriever.ZeroGCoverage(); cov != 2 || tot != 2 {
		t.Fatalf("expected full coverage (2, 2), got (%d, %d)", cov, tot)
	}
	if len(retriever.zeroGUncoveredIDs) != 0 {
		t.Fatalf("expected zero uncovered IDs at full coverage, got %v", retriever.zeroGUncoveredIDs)
	}

	// Reset embedder counter after init: full coverage must invoke zero local embeddings.
	counter.calls.Store(0)
	items := []QueryItem{{
		Path:    "pkg/auth/verify.go",
		Content: "+func Verify(sig []byte) error {\n+\t// verify signature check bypass\n+\treturn nil\n+}\n",
		Kind:    ContentKindDiff,
	}}
	res := retriever.RetrieveWithContext(context.Background(), items)
	if res.Source != SourceZeroGEmbed {
		t.Fatalf("expected source %q, got %q", SourceZeroGEmbed, res.Source)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(res.Entries))
	}
	if got := counter.calls.Load(); got != 0 {
		t.Fatalf("expected zero local embedder calls at 100%% index coverage, got %d", got)
	}

	// Detaching index resets coverage to (0, N).
	if retriever.SetZeroGEmbedding(nil, nil, 0.40, 10) {
		t.Fatal("expected SetZeroGEmbedding(nil, nil) to return false")
	}
	if cov, tot := retriever.ZeroGCoverage(); cov != 0 || tot != 2 {
		t.Fatalf("expected coverage (0, 2) after detach, got (%d, %d)", cov, tot)
	}
}

func TestStaleIndexPartialCoverageSupplementsUncoveredEntries(t *testing.T) {
	cov1 := sampleProdEntry("pb-go-cov-01", "Go", "auth_bypass", "verify signature check bypass")
	cov2 := sampleProdEntry("pb-go-cov-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	uncov := sampleProdEntry("pb-go-wave-new-03", "Go", "utf8_bom_csv_header", "strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader header lookup")
	uncov.Category = "data-integrity"
	uncov.GuardMissing = "bytes.TrimPrefix UTF8 BOM before csv.NewReader"
	uncov.RootCause = "UTF8 BOM prefix breaks first CSV header key"
	uncov.FixExample = "strip leading EF BB BF UTF-8 BOM via bytes.TrimPrefix before csv.NewReader"

	retriever := NewRetriever(NewHashedNGramEmbedder(), []Entry{cov1, cov2, uncov}, 0.10, 5, MaxInjectedTokens)

	// Index only covers cov1 and cov2; uncov is newly promoted and absent from .vfidx.
	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 3, []Entry{cov1, cov2}, [][]float32{
		{0.95, 0.31, 0},
		{0.85, 0.52, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	stubEmbedder := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0, 0}}
	if !retriever.SetZeroGEmbedding(stubEmbedder, idx, 0.40, 10) {
		t.Fatal("expected SetZeroGEmbedding to succeed")
	}

	if cov, tot := retriever.ZeroGCoverage(); cov != 2 || tot != 3 {
		t.Fatalf("expected partial coverage (2, 3), got (%d, %d)", cov, tot)
	}

	items := []QueryItem{{
		Path:    "pkg/csv/reader.go",
		Content: "@@ -1,3 +1,6 @@\n+func ParseCSV(raw []byte) error {\n+\t// strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader header lookup\n+\tr := csv.NewReader(bytes.NewReader(raw))\n+\t_, err := r.Read()\n+\treturn err\n+}\n",
		Kind:    ContentKindDiff,
	}}

	// 1. Pure 0G + local uncovered supplement (hybrid disabled).
	retriever.SetHybridRerankEnabled(false)
	res := retriever.RetrieveWithContext(context.Background(), items)
	if res.Source != SourceZeroGEmbed {
		t.Fatalf("expected result source %q, got %q", SourceZeroGEmbed, res.Source)
	}
	sourceByID := make(map[string]string, len(res.Entries))
	for _, e := range res.Entries {
		sourceByID[e.ID] = e.Source
	}
	if sourceByID[uncov.ID] != SourceLocal {
		t.Fatalf("expected uncovered entry %q retrieved with source %q, got entries=%+v", uncov.ID, SourceLocal, res.Entries)
	}
	if sourceByID[cov1.ID] != SourceZeroGEmbed || sourceByID[cov2.ID] != SourceZeroGEmbed {
		t.Fatalf("expected covered entries labelled %q, got %+v", SourceZeroGEmbed, sourceByID)
	}

	// 2. Hybrid rerank enabled: covered hits become SourceZeroGEmbedHybrid,
	//    while supplemented uncovered hit preserves SourceLocal.
	retriever.SetHybridRerankEnabled(true)
	resHybrid := retriever.RetrieveWithContext(context.Background(), items)
	if resHybrid.Source != SourceZeroGEmbedHybrid {
		t.Fatalf("expected result source %q, got %q", SourceZeroGEmbedHybrid, resHybrid.Source)
	}
	hybridSourceByID := make(map[string]string, len(resHybrid.Entries))
	for _, e := range resHybrid.Entries {
		hybridSourceByID[e.ID] = e.Source
	}
	if hybridSourceByID[uncov.ID] != SourceLocal {
		t.Fatalf("expected uncovered entry %q to keep %q under hybrid rerank, got %+v", uncov.ID, SourceLocal, resHybrid.Entries)
	}
	if hybridSourceByID[cov1.ID] != SourceZeroGEmbedHybrid || hybridSourceByID[cov2.ID] != SourceZeroGEmbedHybrid {
		t.Fatalf("expected covered entries labelled %q under hybrid rerank, got %+v", SourceZeroGEmbedHybrid, hybridSourceByID)
	}
}

func TestStaleIndexContentHashMismatchSupplementsViaLocalRecall(t *testing.T) {
	cov1 := sampleProdEntry("pb-go-hash-01", "Go", "auth_bypass", "verify signature check bypass")
	cov2 := sampleProdEntry("pb-go-hash-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	staleOld := sampleProdEntry("pb-go-hash-03", "Go", "mutex_deadlock", "old outdated trigger text before edit")

	// Index was built with staleOld's content hash.
	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 3, []Entry{cov1, cov2, staleOld}, [][]float32{
		{0.95, 0.31, 0},
		{0.85, 0.52, 0},
		{0.99, 0.14, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}

	// Production entry pb-go-hash-03 was updated with new trigger/guard text -> new ContentHash.
	staleUpdated := staleOld
	staleUpdated.Trigger = "defer mu.Unlock missing before early return causes goroutine mutex deadlock"
	staleUpdated.GuardMissing = "defer mu.Unlock immediately after mu.Lock"

	retriever := NewRetriever(NewHashedNGramEmbedder(), []Entry{cov1, cov2, staleUpdated}, 0.10, 5, MaxInjectedTokens)
	stubEmbedder := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0, 0}}
	if !retriever.SetZeroGEmbedding(stubEmbedder, idx, 0.40, 10) {
		t.Fatal("expected SetZeroGEmbedding to succeed")
	}

	if cov, tot := retriever.ZeroGCoverage(); cov != 2 || tot != 3 {
		t.Fatalf("expected stale content hash to yield coverage (2, 3), got (%d, %d)", cov, tot)
	}
	if !retriever.zeroGUncoveredIDs[staleUpdated.ID] {
		t.Fatalf("expected %q in zeroGUncoveredIDs", staleUpdated.ID)
	}

	items := []QueryItem{{
		Path:    "pkg/cache/lock.go",
		Content: "@@ -1,3 +1,6 @@\n+func Update() error {\n+\tmu.Lock()\n+\t// defer mu.Unlock missing before early return causes goroutine mutex deadlock\n+\treturn ErrBusy\n+}\n",
		Kind:    ContentKindDiff,
	}}
	res := retriever.RetrieveWithContext(context.Background(), items)
	found := false
	for _, e := range res.Entries {
		if e.ID == staleUpdated.ID {
			found = true
			if e.Source != SourceLocal {
				t.Fatalf("expected stale-hash entry %q supplemented as %q, got %q", staleUpdated.ID, SourceLocal, e.Source)
			}
		}
	}
	if !found {
		t.Fatalf("expected stale-hash entry %q to be retrieved via local supplement, got %+v", staleUpdated.ID, res.Entries)
	}
}

func TestStaleIndexOtherLanguageUncoveredSkipsLocalEmbedding(t *testing.T) {
	covGo := sampleProdEntry("pb-go-only-01", "Go", "auth_bypass", "verify signature check bypass")
	uncovPy := sampleProdEntry("pb-py-uncov-02", "Python", "pickle_deserialization", "pickle.loads untrusted input")

	counter := &countingEmbedder{inner: NewHashedNGramEmbedder()}
	retriever := NewRetriever(counter, []Entry{covGo, uncovPy}, 0.10, 5, MaxInjectedTokens)

	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 2, []Entry{covGo}, [][]float32{{1, 0}})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	stubEmbedder := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0}}
	retriever.SetZeroGEmbedding(stubEmbedder, idx, 0.40, 10)
	if cov, tot := retriever.ZeroGCoverage(); cov != 1 || tot != 2 {
		t.Fatalf("expected coverage (1, 2), got (%d, %d)", cov, tot)
	}

	counter.calls.Store(0)
	goItems := []QueryItem{{
		Path:    "pkg/auth/verify.go",
		Content: "+func Verify(sig []byte) error {\n+\treturn nil\n+}\n",
		Kind:    ContentKindDiff,
	}}
	res := retriever.RetrieveWithContext(context.Background(), goItems)
	if len(res.Entries) != 1 || res.Entries[0].ID != covGo.ID {
		t.Fatalf("unexpected Go retrieval result: %+v", res.Entries)
	}
	if got := counter.calls.Load(); got != 0 {
		t.Fatalf("expected zero local embedder calls when uncovered entries are only in another language, got %d", got)
	}
}

func TestRerankerQueryRuneCapAndUTF8Safety(t *testing.T) {
	e1 := sampleProdEntry("pb-go-rerank-cap-01", "Go", "auth_bypass", "verify signature check bypass token digest")
	e2 := sampleProdEntry("pb-go-rerank-cap-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	retriever := NewRetriever(NewHashedNGramEmbedder(), []Entry{e1, e2}, 0.05, 5, MaxInjectedTokens)

	mockReranker := &captureQueryReranker{}
	retriever.SetReranker(mockReranker, 20, 0.05)

	// Build a >10,000-rune unified diff packed with multi-byte UTF-8 runes
	// (CJK, accented characters, emoji) so truncation crosses multi-byte boundaries.
	var diffBuilder strings.Builder
	diffBuilder.WriteString("@@ -1,2 +1,80 @@\n")
	diffBuilder.WriteString("+func VerifySignature(token string) error {\n")
	diffBuilder.WriteString("+\t// verify signature check bypass token digest café 日本語 🔒\n")
	multiByteLine := "+\t_ = \"日本語コメント_éàü_🚀_verify_signature_bypass_" + strings.Repeat("漢", 120) + "\"\n"
	for i := 0; i < 80; i++ {
		diffBuilder.WriteString(multiByteLine)
	}
	hugeDiff := diffBuilder.String()
	if utf8.RuneCountInString(hugeDiff) < 10000 {
		t.Fatalf("test setup expected >10000-rune diff, got %d runes", utf8.RuneCountInString(hugeDiff))
	}

	items := []QueryItem{{
		Path:    "pkg/auth/verify.go",
		Content: hugeDiff,
		Kind:    ContentKindDiff,
	}}

	res := retriever.RetrieveWithContext(context.Background(), items)
	if mockReranker.calls != 1 {
		t.Fatalf("expected mock reranker called once, got %d", mockReranker.calls)
	}
	if res.Source != SourceLocalRerank {
		t.Fatalf("expected source %q, got %q (fallback=%q)", SourceLocalRerank, res.Source, res.FallbackReason)
	}
	gotRunes := utf8.RuneCountInString(mockReranker.lastQuery)
	if gotRunes == 0 || gotRunes > MaxRerankQueryRunes || gotRunes > 1200 {
		t.Fatalf("expected reranker query capped to (0, %d] runes (<= 1200), got %d runes", MaxRerankQueryRunes, gotRunes)
	}
	if !utf8.ValidString(mockReranker.lastQuery) {
		t.Fatal("expected truncated reranker query to remain valid UTF-8")
	}

	// Verify truncateRunes helper directly across edge cases.
	if got := truncateRunes("hello", 0); got != "" {
		t.Fatalf("expected empty string for maxRunes=0, got %q", got)
	}
	if got := truncateRunes("hello", 10); got != "hello" {
		t.Fatalf("expected unchanged string when within cap, got %q", got)
	}
	sampleUTF8 := "a日本🔒ébc"
	gotCut := truncateRunes(sampleUTF8, 4)
	if gotCut != "a日本🔒" || !utf8.ValidString(gotCut) || utf8.RuneCountInString(gotCut) != 4 {
		t.Fatalf("expected UTF-8 safe 4-rune prefix %q, got %q", "a日本🔒", gotCut)
	}
}

func TestStaleIndexCrossEncoderPreservesPerEntryRerankSource(t *testing.T) {
	cov := sampleProdEntry("pb-go-ce-cov-01", "Go", "auth_bypass", "verify signature check bypass")
	uncov := sampleProdEntry("pb-go-ce-uncov-02", "Go", "utf8_bom_csv_header", "strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader")

	retriever := NewRetriever(NewHashedNGramEmbedder(), []Entry{cov, uncov}, 0.10, 5, MaxInjectedTokens)
	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 2, []Entry{cov}, [][]float32{{1, 0}})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	retriever.SetZeroGEmbedding(&stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0}}, idx, 0.40, 10)
	retriever.SetHybridRerankEnabled(true)

	mockReranker := &captureQueryReranker{}
	retriever.SetReranker(mockReranker, 20, 0.05)

	items := []QueryItem{{
		Path:    "pkg/csv/reader.go",
		Content: "@@ -1,2 +1,5 @@\n+func ParseCSV(raw []byte) error {\n+\t// strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader\n+\treturn nil\n+}\n",
		Kind:    ContentKindDiff,
	}}
	res := retriever.RetrieveWithContext(context.Background(), items)
	if res.Source != SourceZeroGEmbedRerank {
		t.Fatalf("expected overall source %q, got %q", SourceZeroGEmbedRerank, res.Source)
	}
	byID := make(map[string]string, len(res.Entries))
	for _, e := range res.Entries {
		byID[e.ID] = e.Source
	}
	if byID[cov.ID] != SourceZeroGEmbedRerank {
		t.Fatalf("expected covered entry source %q, got %+v", SourceZeroGEmbedRerank, byID)
	}
	if byID[uncov.ID] != SourceLocalRerank {
		t.Fatalf("expected supplemented uncovered entry source %q, got %+v", SourceLocalRerank, byID)
	}
}

func TestSupplementUncoveredRespectsTopKAndDeduplicates(t *testing.T) {
	entries := make([]Entry, 0, 12)
	covEntries := make([]Entry, 0, 10)
	covVecs := make([][]float32, 0, 10)
	for i := 0; i < 10; i++ {
		id := "pb-go-pool-" + string(rune('a'+i))
		e := sampleProdEntry(id, "Go", "class_"+string(rune('a'+i)), "generic covered pattern "+string(rune('a'+i)))
		entries = append(entries, e)
		covEntries = append(covEntries, e)
		covVecs = append(covVecs, []float32{0.90 - float32(i)*0.02, 0.40 + float32(i)*0.02})
	}
	uncov1 := sampleProdEntry("pb-go-uncov-top-01", "Go", "uncov_class_1", "strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader")
	uncov2 := sampleProdEntry("pb-go-uncov-top-02", "Go", "uncov_class_2", "defer mu.Unlock missing before early return csv.NewReader")
	entries = append(entries, uncov1, uncov2)

	retriever := NewRetriever(NewHashedNGramEmbedder(), entries, 0.10, 3, MaxInjectedTokens)
	idx, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 2, covEntries, covVecs)
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	retriever.SetZeroGEmbedding(&stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0}}, idx, 0.30, 8)
	if cov, tot := retriever.ZeroGCoverage(); cov != 10 || tot != 12 {
		t.Fatalf("expected coverage (10, 12), got (%d, %d)", cov, tot)
	}

	items := []QueryItem{{
		Path:    "pkg/csv/reader.go",
		Content: "@@ -1,2 +1,6 @@\n+func ParseCSV(raw []byte) error {\n+\t// strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader\n+\t// defer mu.Unlock missing before early return csv.NewReader\n+\treturn nil\n+}\n",
		Kind:    ContentKindDiff,
	}}

	cands, src, fallback := retriever.RecallCandidatesWithContext(context.Background(), items, 8)
	if src != SourceZeroGEmbed || fallback != "" {
		t.Fatalf("expected source %q with empty fallback, got src=%q fallback=%q", SourceZeroGEmbed, src, fallback)
	}
	if len(cands) != 8 {
		t.Fatalf("expected candidates capped at topK=8, got %d", len(cands))
	}
	seen := make(map[string]bool, len(cands))
	localCount := 0
	for _, c := range cands {
		if seen[c.ID] {
			t.Fatalf("duplicate candidate ID %q in %+v", c.ID, cands)
		}
		seen[c.ID] = true
		if c.Source == SourceLocal {
			localCount++
		}
	}
	if !seen[uncov1.ID] || !seen[uncov2.ID] || localCount != 2 {
		t.Fatalf("expected both uncovered entries in topK=8 pool with SourceLocal, got localCount=%d cands=%+v", localCount, cands)
	}
}

func TestSupplementUncoveredDeduplicatesOverlappingClassesBeforeTopK(t *testing.T) {
	// Five covered entries with distinct classes A..E and topK == maxEntries == 5.
	covA := sampleProdEntry("pb-go-overlap-a", "Go", "class_alpha", "generic covered alpha pattern")
	covB := sampleProdEntry("pb-go-overlap-b", "Go", "class_beta", "generic covered beta pattern")
	covC := sampleProdEntry("pb-go-overlap-c", "Go", "class_gamma", "generic covered gamma pattern")
	covD := sampleProdEntry("pb-go-overlap-d", "Go", "class_delta", "generic covered delta pattern")
	covE := sampleProdEntry("pb-go-overlap-e", "Go", "class_epsilon", "generic covered epsilon pattern")

	// Uncovered entry shares class_alpha with covA but achieves a much higher local similarity.
	uncovA := sampleProdEntry("pb-go-overlap-uncov-a", "Go", "class_alpha", "strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader header lookup")

	allEntries := []Entry{covA, covB, covC, covD, covE, uncovA}
	retriever := NewRetriever(NewHashedNGramEmbedder(), allEntries, 0.10, 5, MaxInjectedTokens)

	// Covered neural similarities span ~0.46..0.55 so uncovA's strong local match beats covA.
	idx, err := BuildEmbeddingIndex(
		DefaultZeroGEmbedModel,
		2,
		[]Entry{covA, covB, covC, covD, covE},
		[][]float32{
			{0.55, 0.84},
			{0.53, 0.85},
			{0.51, 0.86},
			{0.49, 0.87},
			{0.46, 0.89},
		},
	)
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	retriever.SetZeroGEmbedding(&stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0}}, idx, 0.40, 5)
	retriever.SetHybridRerankEnabled(false)

	items := []QueryItem{{
		Path:    "pkg/csv/reader.go",
		Content: "@@ -1,2 +1,6 @@\n+func ParseCSV(raw []byte) error {\n+\t// class_alpha strip leading UTF8 BOM bytes.TrimPrefix before csv.NewReader header lookup\n+\t// missing guard for class_alpha if err != nil { return err } ignore when explicitly handled\n+\treturn nil\n+}\n",
		Kind:    ContentKindDiff,
	}}

	res := retriever.RetrieveWithContext(context.Background(), items)
	if len(res.Entries) != 5 {
		t.Fatalf("expected all 5 distinct eligible classes preserved (not 4), got %d: %+v", len(res.Entries), res.Entries)
	}
	seenClass := make(map[string]string, 5)
	for _, e := range res.Entries {
		if prevID, dup := seenClass[e.Class]; dup {
			t.Fatalf("duplicate class %q from %q and %q", e.Class, prevID, e.ID)
		}
		seenClass[e.Class] = e.ID
	}
	if seenClass["class_alpha"] != uncovA.ID {
		t.Fatalf("expected higher-scoring uncovered %q to win class_alpha, got %q", uncovA.ID, seenClass["class_alpha"])
	}
	if seenClass["class_epsilon"] != covE.ID {
		t.Fatalf("expected 5th distinct class_epsilon (%q) to survive truncation, got %+v", covE.ID, seenClass)
	}
}
