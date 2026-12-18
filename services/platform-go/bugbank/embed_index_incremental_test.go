package bugbank

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubBatchEmbedder struct {
	calls  atomic.Int32
	inputs [][]string
	dim    int
	err    error
}

func (s *stubBatchEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, int, error) {
	s.calls.Add(1)
	copied := append([]string(nil), texts...)
	s.inputs = append(s.inputs, copied)
	if s.err != nil {
		return nil, 0, s.err
	}
	dim := s.dim
	if dim <= 0 {
		dim = 4
	}
	out := make([][]float32, len(texts))
	tokens := 0
	for i, text := range texts {
		vec := make([]float32, dim)
		vec[0] = 1
		vec[1%dim] = float32(i+1) * 0.1
		out[i] = vec
		tokens += EstimateTokens(text)
	}
	return out, tokens, nil
}

func TestBuildEmbeddingIndexIncrementalReusesUnchangedAndEmbedsOnlyMissing(t *testing.T) {
	e1 := sampleProdEntry("pb-go-inc-01", "Go", "auth_bypass", "verify token signature check")
	e2 := sampleProdEntry("pb-go-inc-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	e3 := sampleProdEntry("pb-go-inc-03", "Go", "open_redirect", "http.Redirect unvalidated redirect_uri")

	initial, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 4, []Entry{e1, e2}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}

	// Modify e2 trigger so its content hash drifts, keep e1 unchanged, add e3.
	e2Modified := e2
	e2Modified.Trigger = "updated trigger text forcing re-embed"

	embedder := &stubBatchEmbedder{dim: 4}
	res, err := BuildEmbeddingIndexIncremental(
		context.Background(),
		DefaultZeroGEmbedModel,
		initial,
		[]Entry{e3, e1, e2Modified},
		embedder,
		2,
	)
	if err != nil {
		t.Fatalf("BuildEmbeddingIndexIncremental: %v", err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true when adding/modifying entries")
	}
	if res.Reused != 1 || res.Embedded != 2 || res.Index.Count() != 3 {
		t.Fatalf("unexpected counts: reused=%d embedded=%d total=%d", res.Reused, res.Embedded, res.Index.Count())
	}
	if embedder.calls.Load() != 1 {
		t.Fatalf("expected 1 batch call for 2 uncovered entries, got %d", embedder.calls.Load())
	}
	if res.Tokens <= 0 || res.ListCostUSD <= 0 {
		t.Fatalf("expected positive tokens and cost, got tokens=%d cost=%f", res.Tokens, res.ListCostUSD)
	}

	// Re-running with identical entries must be a zero-network no-op.
	noOpEmbedder := &stubBatchEmbedder{dim: 4}
	res2, err := BuildEmbeddingIndexIncremental(
		context.Background(),
		DefaultZeroGEmbedModel,
		res.Index,
		[]Entry{e1, e2Modified, e3},
		noOpEmbedder,
		64,
	)
	if err != nil {
		t.Fatalf("second BuildEmbeddingIndexIncremental: %v", err)
	}
	if res2.Changed {
		t.Fatal("expected Changed=false when index already matches 100%")
	}
	if res2.Reused != 3 || res2.Embedded != 0 || noOpEmbedder.calls.Load() != 0 {
		t.Fatalf("expected 3 reused / 0 embedded / 0 calls, got reused=%d embedded=%d calls=%d",
			res2.Reused, res2.Embedded, noOpEmbedder.calls.Load())
	}
}

func TestBuildEmbeddingIndexIncrementalRejectsHeldOutBeforeNetwork(t *testing.T) {
	prod := sampleProdEntry("pb-go-inc-prod", "Go", "auth_bypass", "missing auth check")
	heldOut := sampleProdEntry("vb-heldout-99", "Go", "heldout_class", "held out benchmark pattern")
	heldOut.Bank = "measurement"

	embedder := &stubBatchEmbedder{dim: 4}
	_, err := BuildEmbeddingIndexIncremental(
		context.Background(),
		DefaultZeroGEmbedModel,
		nil,
		[]Entry{prod, heldOut},
		embedder,
		64,
	)
	if err == nil || !strings.Contains(err.Error(), "measurement or held-out") {
		t.Fatalf("expected measurement/held-out rejection error, got %v", err)
	}
	if embedder.calls.Load() != 0 {
		t.Fatalf("expected zero embedding API calls when held-out entry present, got %d", embedder.calls.Load())
	}
}

func TestBuildEmbeddingIndexIncrementalDropsRemovedEntries(t *testing.T) {
	e1 := sampleProdEntry("pb-go-drop-01", "Go", "auth_bypass", "verify token signature check")
	e2 := sampleProdEntry("pb-go-drop-02", "Go", "sql_injection", "fmt.Sprintf raw query string")

	initial, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 4, []Entry{e1, e2}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex: %v", err)
	}

	embedder := &stubBatchEmbedder{dim: 4}
	res, err := BuildEmbeddingIndexIncremental(
		context.Background(),
		DefaultZeroGEmbedModel,
		initial,
		[]Entry{e1},
		embedder,
		64,
	)
	if err != nil {
		t.Fatalf("BuildEmbeddingIndexIncremental: %v", err)
	}
	if !res.Changed || res.Reused != 1 || res.Embedded != 0 || res.Index.Count() != 1 {
		t.Fatalf("expected Changed=true reused=1 embedded=0 total=1, got %+v count=%d", res, res.Index.Count())
	}
	if embedder.calls.Load() != 0 {
		t.Fatalf("expected 0 API calls when only dropping removed entries, got %d", embedder.calls.Load())
	}
}

func TestZeroGAutoIndexConfigFromEnv(t *testing.T) {
	emptyEnv := func(string) string { return "" }
	cfg := ZeroGEmbedConfigFromEnv(emptyEnv)
	if !cfg.AutoIndex {
		t.Fatal("expected AutoIndex default true")
	}
	if cfg.AutoIndexTimeout != DefaultZeroGAutoIndexTimeoutMs*time.Millisecond {
		t.Fatalf("unexpected default AutoIndexTimeout: %s", cfg.AutoIndexTimeout)
	}
	if cfg.AutoIndexBatchTimeout != DefaultZeroGAutoIndexBatchTimeoutMs*time.Millisecond {
		t.Fatalf("unexpected default AutoIndexBatchTimeout: %s", cfg.AutoIndexBatchTimeout)
	}

	customEnv := map[string]string{
		"VERIFORGE_BUGBANK_0G_EMBED_ENABLED":               "true",
		"VERIFORGE_BUGBANK_0G_AUTO_INDEX":                  "false",
		"VERIFORGE_BUGBANK_0G_AUTO_INDEX_TIMEOUT_MS":       "120000",
		"VERIFORGE_BUGBANK_0G_AUTO_INDEX_BATCH_TIMEOUT_MS": "45000",
	}
	cfg2 := ZeroGEmbedConfigFromEnv(func(k string) string { return customEnv[k] })
	if cfg2.AutoIndex {
		t.Fatal("expected AutoIndex=false when explicitly disabled")
	}
	if cfg2.AutoIndexTimeout != 120*time.Second {
		t.Fatalf("expected 120s timeout, got %s", cfg2.AutoIndexTimeout)
	}
	if cfg2.AutoIndexBatchTimeout != 45*time.Second {
		t.Fatalf("expected 45s batch timeout, got %s", cfg2.AutoIndexBatchTimeout)
	}

	derived := ResolveZeroGIndexPath(ZeroGEmbedConfig{Model: "org/qwen3-embedding-8b"}, "/data/eval")
	want := filepath.Join("/data/eval", "bugbank-index", "org_qwen3-embedding-8b.vfidx")
	if derived != want {
		t.Fatalf("ResolveZeroGIndexPath = %q, want %q", derived, want)
	}
}

func TestRetrieverCloneSharesLocalIndexWithoutMutatingOriginal(t *testing.T) {
	e1 := sampleProdEntry("pb-go-clone-01", "Go", "auth_bypass", "verify token signature check")
	e2 := sampleProdEntry("pb-go-clone-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{e1, e2}, 0.10, 5, MaxInjectedTokens)

	idx1, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 3, []Entry{e1}, [][]float32{{1, 0, 0}})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex idx1: %v", err)
	}
	idx2, err := BuildEmbeddingIndex(DefaultZeroGEmbedModel, 3, []Entry{e1, e2}, [][]float32{{1, 0, 0}, {0, 1, 0}})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex idx2: %v", err)
	}
	stub := &stubQueryEmbedder{model: DefaultZeroGEmbedModel, vec: []float32{1, 0, 0}}
	r.SetZeroGEmbedding(stub, idx1, 0.40, 10)

	cloned := r.Clone()
	cloned.SetZeroGEmbedding(stub, idx2, 0.40, 10)

	if cov, tot := r.ZeroGCoverage(); cov != 1 || tot != 2 {
		t.Fatalf("original retriever mutated: coverage=(%d,%d), want (1,2)", cov, tot)
	}
	if cov, tot := cloned.ZeroGCoverage(); cov != 2 || tot != 2 {
		t.Fatalf("cloned retriever coverage=(%d,%d), want (2,2)", cov, tot)
	}
}
