package bugbank

import (
	"context"
	"math"
	"testing"
)

func TestHybridRerankEnabledFromEnv(t *testing.T) {
	if !HybridRerankEnabledFromEnv(func(string) string { return "" }) {
		t.Fatal("expected hybrid rerank enabled by default")
	}
	if !HybridRerankEnabledFromEnv(nil) {
		t.Fatal("expected nil getenv to default hybrid rerank to true")
	}
	for _, off := range []string{"false", "0", "no", "off", " FALSE "} {
		if HybridRerankEnabledFromEnv(func(string) string { return off }) {
			t.Fatalf("expected %q to disable hybrid rerank", off)
		}
	}
	for _, on := range []string{"true", "1", "yes", "on"} {
		if !HybridRerankEnabledFromEnv(func(string) string { return on }) {
			t.Fatalf("expected %q to keep hybrid rerank enabled", on)
		}
	}
}

func TestExtractCodeSymbolTokensCamelAndSnake(t *testing.T) {
	toks := extractCodeSymbolTokens("func StripUTF8Bom(filepath_join string) { json.Unmarshal(buf) }")
	have := make(map[string]bool, len(toks))
	for _, tok := range toks {
		have[tok] = true
	}
	for _, want := range []string{"strip", "utf8", "bom", "filepath", "join", "json", "unmarshal", "buf"} {
		if !have[want] {
			t.Fatalf("expected token %q in %v", want, toks)
		}
	}
	for _, stop := range []string{"func", "string"} {
		if have[stop] {
			t.Fatalf("expected stopword %q filtered from %v", stop, toks)
		}
	}
}

func TestHybridRerankPromotesExactCodeSymbolMatchAndPreservesCosine(t *testing.T) {
	generic1 := sampleProdEntry("pb-go-generic-01", "Go", "generic_parse_bug", "parser handles text field without validation")
	generic1.Category = "security"
	generic1.RootCause = "generic parser accepts malformed payload"
	generic1.FixExample = "validate payload fields before parsing"
	generic2 := sampleProdEntry("pb-go-generic-02", "Go", "generic_header_bug", "parser reads header line without check")
	generic2.Category = "security"
	generic2.RootCause = "generic header parser fails on empty row"
	generic2.FixExample = "reject empty header rows before indexing"
	exact := sampleProdEntry("pb-go-utf8-bom-03", "Go", "utf8_bom_not_stripped", "CSV reader fails when UTF-8 BOM prefix precedes header")
	exact.Category = "security"
	exact.GuardMissing = "bytes.TrimPrefix with UTF8 BOM sequence before csv.NewReader"
	exact.RootCause = "leading UTF-8 BOM corrupts first header key lookup"
	exact.FixExample = "strip leading EF BB BF UTF-8 BOM via bytes.TrimPrefix before csv.NewReader"

	retriever := NewRetriever(NewHashedNGramEmbedder(), []Entry{generic1, generic2, exact}, 0.1, 2, MaxInjectedTokens)
	retriever.SetHybridRerankEnabled(true)

	// Build a stub 0G index + embedder where exact ranks #3 by cosine (0.55) behind generic1 (0.58) and generic2 (0.57).
	idx, err := BuildEmbeddingIndex(
		DefaultZeroGEmbedModel,
		3,
		[]Entry{generic1, generic2, exact},
		[][]float32{
			{0.58, 0.81, 0},
			{0.57, 0.82, 0},
			{0.55, 0.83, 0},
		},
	)
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}
	stubEmbedder := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0, 0}}
	retriever.SetZeroGEmbedding(stubEmbedder, idx, 0.35, 10)

	items := []QueryItem{{
		Path:    "pkg/csv/reader.go",
		Content: "+func ParseCSV(raw []byte) error {\n+\t// UTF8 BOM bytes.TrimPrefix before csv.NewReader\n+\tr := csv.NewReader(bytes.NewReader(raw))\n+\t_, err := r.Read()\n+\treturn err\n+}\n",
		Kind:    ContentKindDiff,
	}}

	res := retriever.RetrieveWithContext(context.Background(), items)
	if res.Source != SourceZeroGEmbedHybrid {
		t.Fatalf("expected source %q, got %q", SourceZeroGEmbedHybrid, res.Source)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 bounded entries, got %d", len(res.Entries))
	}
	if res.Entries[0].ID != exact.ID && res.Entries[1].ID != exact.ID {
		t.Fatalf("expected exact UTF8 BOM pattern %q promoted into top-2, got %+v", exact.ID, res.Entries)
	}
	for _, e := range res.Entries {
		if e.ID == exact.ID && math.Abs(e.Similarity-0.55) > 0.01 {
			t.Fatalf("expected original cosine similarity ~0.55 preserved, got %.4f", e.Similarity)
		}
		if e.Source != SourceZeroGEmbedHybrid {
			t.Fatalf("expected entry source %q, got %q", SourceZeroGEmbedHybrid, e.Source)
		}
	}

	// Disabling hybrid rerank restores pure 0G embedding order and SourceZeroGEmbed.
	retriever.SetHybridRerankEnabled(false)
	resOff := retriever.RetrieveWithContext(context.Background(), items)
	if resOff.Source != SourceZeroGEmbed {
		t.Fatalf("expected source %q when hybrid disabled, got %q", SourceZeroGEmbed, resOff.Source)
	}
	if len(resOff.Entries) != 2 || resOff.Entries[0].ID != generic1.ID || resOff.Entries[1].ID != generic2.ID {
		t.Fatalf("expected pure 0G order [generic1, generic2] when hybrid disabled, got %+v", resOff.Entries)
	}
}

type stubQueryEmbedder struct {
	model string
	vec   []float32
}

func (s *stubQueryEmbedder) Model() string { return s.model }
func (s *stubQueryEmbedder) EmbedQuery(_ context.Context, _ string) ([]float32, int, error) {
	return s.vec, 10, nil
}
