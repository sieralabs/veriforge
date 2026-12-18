package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

func sampleAutoIndexEntry(id, lang, class, trigger string) bugbank.Entry {
	return bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           id,
		Bank:         bugbank.BankProduction,
		Language:     lang,
		Class:        class,
		Trigger:      trigger,
		GuardMissing: "missing guard for " + class,
		Example:      "if err != nil { return err }",
		Trap:         "ignore when explicitly handled",
	}
}

func newMockZeroGTLSServer(t *testing.T, handler func(inputs []string) (int, [][]float32)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/embeddings" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		status, vecs := handler(req.Input)
		if status != http.StatusOK {
			http.Error(w, "upstream error", status)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(vecs))
		for i, v := range vecs {
			data[i] = item{Index: i, Embedding: v}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data,
			"usage": map[string]int{
				"prompt_tokens": len(req.Input) * 20,
				"total_tokens":  len(req.Input) * 20,
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestAutoIndex_PartialCoverageEmbedsOnlyUncoveredAndHotSwaps(t *testing.T) {
	tmpDir := t.TempDir()
	indexPath := filepath.Join(tmpDir, "bugbank-index", "qwen3-embedding-8b.vfidx")
	ledgerPath := filepath.Join(tmpDir, "bugbank-index", "cost-ledger.json")
	keyPath := filepath.Join(tmpDir, "bugbank-index", ".0g-api-key")
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("test-0g-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	e1 := sampleAutoIndexEntry("pb-go-auto-01", "Go", "auth-bypass", "verify token signature check")
	e2 := sampleAutoIndexEntry("pb-go-auto-02", "Go", "sql-injection", "fmt.Sprintf raw query string")
	e3 := sampleAutoIndexEntry("pb-go-auto-03", "Go", "oauth-redirect-uri", "http.Redirect unvalidated redirect_uri callback")

	// Seed an initial stale index covering only 2 of 3 entries.
	staleIdx, err := bugbank.BuildEmbeddingIndex(bugbank.DefaultZeroGEmbedModel, 4, []bugbank.Entry{e1, e2}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex stale: %v", err)
	}
	if err := staleIdx.Save(indexPath); err != nil {
		t.Fatalf("Save stale index: %v", err)
	}

	var mu sync.Mutex
	var embeddedInputs []string
	srv, calls := newMockZeroGTLSServer(t, func(inputs []string) (int, [][]float32) {
		mu.Lock()
		embeddedInputs = append(embeddedInputs, inputs...)
		mu.Unlock()
		vecs := make([][]float32, len(inputs))
		for i := range inputs {
			vecs[i] = []float32{0, 0, 1, 0}
		}
		return http.StatusOK, vecs
	})

	costGuard := bugbank.NewCostGuard(bugbank.CostGuardConfig{
		MonthlyBudgetUSD: 5.0,
		AlertRatio:       0.8,
		LedgerPath:       ledgerPath,
	})
	zeroGCfg := bugbank.ZeroGEmbedConfig{
		Enabled:               true,
		BaseURL:               srv.URL + "/v1",
		Model:                 bugbank.DefaultZeroGEmbedModel,
		APIKeyFile:            keyPath,
		IndexPath:             indexPath,
		Timeout:               5 * time.Second,
		MinSimilarity:         0.45,
		TopK:                  10,
		AutoIndex:             true,
		AutoIndexTimeout:      15 * time.Second,
		AutoIndexBatchTimeout: 5 * time.Second,
	}
	client, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, costGuard, srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGEmbeddingClient: %v", err)
	}

	retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), []bugbank.Entry{e1, e2, e3}, 0.25, 5, bugbank.MaxInjectedTokens)
	if !retriever.SetZeroGEmbedding(client, staleIdx, zeroGCfg.MinSimilarity, zeroGCfg.TopK) {
		t.Fatal("SetZeroGEmbedding failed")
	}
	if cov, tot := retriever.ZeroGCoverage(); cov != 2 || tot != 3 {
		t.Fatalf("initial coverage = (%d, %d), want (2, 3)", cov, tot)
	}

	w := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "http://127.0.0.1:1")
	w.bugBank = retriever
	w.bugBankCfg = bugbank.Config{Enabled: true, ProductionDir: filepath.Join(tmpDir, "production")}
	w.bugBankDirSig = ""
	w.bugBankDirSigKnown = true
	w.bugBankIndexPath = indexPath
	w.retrievalCostGuard = costGuard
	w.autoIndexHTTPClient = srv.Client()

	getenv := func(k string) string {
		if k == "VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED" {
			return "true"
		}
		return ""
	}

	// Trigger concurrent single-flight auto-index and concurrent retrieval under -race.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		w.bugBankMu.Lock()
		w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, getenv)
		w.bugBankMu.Unlock()
	}()
	go func() {
		defer wg.Done()
		w.bugBankMu.Lock()
		w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, getenv)
		w.bugBankMu.Unlock()
	}()
	wg.Wait()
	w.waitForZeroGAutoIndex()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 embedding API call (single-flight), got %d", got)
	}
	mu.Lock()
	gotInputs := len(embeddedInputs)
	mu.Unlock()
	if gotInputs != 1 {
		t.Fatalf("expected only 1 uncovered entry embedded, got %d", gotInputs)
	}

	// Active retriever must now report full 3/3 coverage.
	w.bugBankMu.Lock()
	active := w.bugBank
	w.bugBankMu.Unlock()
	if cov, tot := active.ZeroGCoverage(); cov != 3 || tot != 3 {
		t.Fatalf("post-auto-index coverage = (%d, %d), want (3, 3)", cov, tot)
	}

	// Persisted .vfidx on disk must contain all 3 entries with mode 0600.
	reloaded, err := bugbank.LoadEmbeddingIndex(indexPath)
	if err != nil {
		t.Fatalf("LoadEmbeddingIndex after auto-index: %v", err)
	}
	if reloaded.Count() != 3 {
		t.Fatalf("persisted index count = %d, want 3", reloaded.Count())
	}
	stat, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("persisted index perm = %o, want 0600", stat.Mode().Perm())
	}

	// Newly indexed wave entry is now recalled via neural 0G recall (not local supplement).
	res := active.RetrieveWithContext(context.Background(), []bugbank.QueryItem{{
		Path:    "oauth.go",
		Content: "+func callback(w http.ResponseWriter, r *http.Request) {\n+\thttp.Redirect(w, r, r.URL.Query().Get(\"redirect_uri\"), http.StatusFound)\n+}\n",
		Kind:    bugbank.ContentKindDiff,
	}})
	if len(res.Entries) == 0 {
		t.Fatal("expected neural recall to return newly indexed entry")
	}
	foundE3Neural := false
	for _, e := range res.Entries {
		if e.ID == e3.ID && (e.Source == bugbank.SourceZeroGEmbed || e.Source == bugbank.SourceZeroGEmbedHybrid) {
			foundE3Neural = true
		}
	}
	if !foundE3Neural {
		t.Fatalf("expected %s via neural source, got entries=%+v", e3.ID, res.Entries)
	}
}

func TestAutoIndex_FailOpenOnAPIErrorCooldownAndBudgetCap(t *testing.T) {
	tmpDir := t.TempDir()
	indexPath := filepath.Join(tmpDir, "qwen3-embedding-8b.vfidx")

	e1 := sampleAutoIndexEntry("pb-go-fail-01", "Go", "auth-bypass", "verify token signature check")
	e2 := sampleAutoIndexEntry("pb-go-fail-02", "Go", "open-redirect", "http.Redirect unvalidated redirect_uri")

	staleIdx, err := bugbank.BuildEmbeddingIndex(bugbank.DefaultZeroGEmbedModel, 4, []bugbank.Entry{e1}, [][]float32{{1, 0, 0, 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := staleIdx.Save(indexPath); err != nil {
		t.Fatal(err)
	}

	var failMode atomic.Bool
	failMode.Store(true)
	srv, calls := newMockZeroGTLSServer(t, func(inputs []string) (int, [][]float32) {
		if failMode.Load() {
			return http.StatusInternalServerError, nil
		}
		vecs := make([][]float32, len(inputs))
		for i := range inputs {
			vecs[i] = []float32{0, 1, 0, 0}
		}
		return http.StatusOK, vecs
	})

	zeroGCfg := bugbank.ZeroGEmbedConfig{
		Enabled:               true,
		BaseURL:               srv.URL + "/v1",
		Model:                 bugbank.DefaultZeroGEmbedModel,
		APIKey:                "test-key",
		IndexPath:             indexPath,
		Timeout:               2 * time.Second,
		MinSimilarity:         0.45,
		TopK:                  10,
		AutoIndex:             true,
		AutoIndexTimeout:      10 * time.Second,
		AutoIndexBatchTimeout: 2 * time.Second,
	}
	cg := bugbank.NewCostGuard(bugbank.CostGuardConfig{MonthlyBudgetUSD: 5.0})
	client, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, cg, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), []bugbank.Entry{e1, e2}, 0.25, 5, bugbank.MaxInjectedTokens)
	retriever.SetZeroGEmbedding(client, staleIdx, zeroGCfg.MinSimilarity, zeroGCfg.TopK)

	w := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "http://127.0.0.1:1")
	w.bugBank = retriever
	w.bugBankCfg = bugbank.Config{Enabled: true, ProductionDir: filepath.Join(tmpDir, "production")}
	w.bugBankDirSig = ""
	w.bugBankDirSigKnown = true
	w.bugBankIndexPath = indexPath
	w.retrievalCostGuard = cg
	w.autoIndexHTTPClient = srv.Client()
	w.autoIndexCooldown = 80 * time.Millisecond

	emptyEnv := func(string) string { return "" }

	// 1. Failing upstream fails open and keeps 1/2 coverage intact.
	w.bugBankMu.Lock()
	w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, emptyEnv)
	w.bugBankMu.Unlock()
	w.waitForZeroGAutoIndex()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 failed call, got %d", calls.Load())
	}
	w.bugBankMu.Lock()
	cov, tot := w.bugBank.ZeroGCoverage()
	w.bugBankMu.Unlock()
	if cov != 1 || tot != 2 {
		t.Fatalf("expected preserved (1, 2) coverage after failure, got (%d, %d)", cov, tot)
	}

	// 2. Immediate re-trigger is suppressed by cooldown (0 extra calls).
	w.bugBankMu.Lock()
	w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, emptyEnv)
	w.bugBankMu.Unlock()
	if calls.Load() != 1 {
		t.Fatalf("expected cooldown to suppress immediate retry, got %d calls", calls.Load())
	}

	// 3. After cooldown + upstream recovery, retry succeeds and reaches 2/2.
	time.Sleep(100 * time.Millisecond)
	failMode.Store(false)
	w.bugBankMu.Lock()
	w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, emptyEnv)
	w.bugBankMu.Unlock()
	w.waitForZeroGAutoIndex()

	w.bugBankMu.Lock()
	cov, tot = w.bugBank.ZeroGCoverage()
	w.bugBankMu.Unlock()
	if cov != 2 || tot != 2 {
		t.Fatalf("expected (2, 2) coverage after recovery retry, got (%d, %d)", cov, tot)
	}

	// 4. Budget kill switch ($0 cap) blocks calls and fails open cleanly.
	zeroBudget := bugbank.NewCostGuard(bugbank.CostGuardConfig{MonthlyBudgetUSD: 0})
	w2 := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "http://127.0.0.1:1")
	r2 := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), []bugbank.Entry{e1, e2}, 0.25, 5, bugbank.MaxInjectedTokens)
	w2.bugBank = r2
	w2.bugBankCfg = bugbank.Config{Enabled: true, ProductionDir: filepath.Join(tmpDir, "production")}
	w2.bugBankIndexPath = filepath.Join(tmpDir, "budget-blocked.vfidx")
	w2.retrievalCostGuard = zeroBudget
	w2.autoIndexHTTPClient = srv.Client()

	beforeCalls := calls.Load()
	w2.bugBankMu.Lock()
	w2.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, w2.bugBankIndexPath, emptyEnv)
	w2.bugBankMu.Unlock()
	w2.waitForZeroGAutoIndex()

	if calls.Load() != beforeCalls {
		t.Fatalf("expected $0 budget cap to block outbound API calls, got %d new calls", calls.Load()-beforeCalls)
	}
}

func TestAutoIndex_DisabledFlagAndExternalHotReload(t *testing.T) {
	tmpDir := t.TempDir()
	prodDir := filepath.Join(tmpDir, "production")
	indexPath := filepath.Join(tmpDir, "qwen3-embedding-8b.vfidx")

	e1 := sampleAutoIndexEntry("pb-go-ext-01", "Go", "auth-bypass", "verify token signature check")
	e2 := sampleAutoIndexEntry("pb-go-ext-02", "Go", "open-redirect", "http.Redirect unvalidated redirect_uri")

	staleIdx, err := bugbank.BuildEmbeddingIndex(bugbank.DefaultZeroGEmbedModel, 4, []bugbank.Entry{e1}, [][]float32{{1, 0, 0, 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := staleIdx.Save(indexPath); err != nil {
		t.Fatal(err)
	}

	srv, calls := newMockZeroGTLSServer(t, func(inputs []string) (int, [][]float32) {
		vecs := make([][]float32, len(inputs))
		for i := range inputs {
			vecs[i] = []float32{0, 1, 0, 0}
		}
		return http.StatusOK, vecs
	})

	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)
	t.Setenv("VERIFORGE_BUGBANK_0G_EMBED_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_0G_BASE_URL", srv.URL+"/v1")
	t.Setenv("VERIFORGE_BUGBANK_0G_API_KEY", "test-key")
	t.Setenv("VERIFORGE_BUGBANK_0G_EMBED_INDEX_PATH", indexPath)
	t.Setenv("VERIFORGE_BUGBANK_0G_AUTO_INDEX", "false")

	zeroGCfg := bugbank.ZeroGEmbedConfigFromEnv(os.Getenv)
	if zeroGCfg.AutoIndex {
		t.Fatal("expected AutoIndex=false from env")
	}

	cg := bugbank.NewCostGuard(bugbank.CostGuardConfig{MonthlyBudgetUSD: 5.0})
	client, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, cg, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	r := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), []bugbank.Entry{e1, e2}, 0.25, 5, bugbank.MaxInjectedTokens)
	r.SetZeroGEmbedding(client, staleIdx, zeroGCfg.MinSimilarity, zeroGCfg.TopK)

	idxSig, err := bugBankFileSignature(indexPath)
	if err != nil {
		t.Fatal(err)
	}

	w := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "http://127.0.0.1:1")
	w.bugBank = r
	w.bugBankCfg = bugbank.Config{Enabled: true, ProductionDir: prodDir}
	w.bugBankDirSig = ""
	w.bugBankDirSigKnown = true
	w.bugBankIndexPath = indexPath
	w.bugBankIndexSig = idxSig
	w.bugBankIndexSigKnown = true
	w.retrievalCostGuard = cg
	w.autoIndexHTTPClient = srv.Client()

	// AutoIndex=false must make zero API calls on currentBugBankRetriever.
	cur := w.currentBugBankRetriever()
	if calls.Load() != 0 {
		t.Fatalf("expected 0 API calls when VERIFORGE_BUGBANK_0G_AUTO_INDEX=false, got %d", calls.Load())
	}
	if cov, tot := cur.ZeroGCoverage(); cov != 1 || tot != 2 {
		t.Fatalf("coverage = (%d, %d), want (1, 2)", cov, tot)
	}

	// Simulate an external `build-embed-index --incremental` saving a full 2/2 index.
	time.Sleep(15 * time.Millisecond)
	fullIdx, err := bugbank.BuildEmbeddingIndex(bugbank.DefaultZeroGEmbedModel, 4, []bugbank.Entry{e1, e2}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fullIdx.Save(indexPath); err != nil {
		t.Fatal(err)
	}

	// currentBugBankRetriever must hot-reload the new .vfidx without restart.
	reloaded := w.currentBugBankRetriever()
	if cov, tot := reloaded.ZeroGCoverage(); cov != 2 || tot != 2 {
		t.Fatalf("coverage after external .vfidx hot-reload = (%d, %d), want (2, 2)", cov, tot)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 API calls during external hot-reload, got %d", calls.Load())
	}
}

func TestAutoIndex_SupersetDiskIndexPreservedWithoutOverwrite(t *testing.T) {
	tmpDir := t.TempDir()
	indexPath := filepath.Join(tmpDir, "qwen3-embedding-8b.vfidx")

	e1 := sampleAutoIndexEntry("pb-go-sup-01", "Go", "auth-bypass", "verify token signature check")
	e2 := sampleAutoIndexEntry("pb-go-sup-02", "Go", "sql-injection", "fmt.Sprintf raw query string")
	e3 := sampleAutoIndexEntry("pb-go-sup-03", "Go", "open-redirect", "http.Redirect unvalidated redirect_uri")

	// Worker knows only [e1, e2] initially with no index loaded, while a
	// cooperating CLI has already written a newer superset index [e1, e2, e3].
	supersetIdx, err := bugbank.BuildEmbeddingIndex(bugbank.DefaultZeroGEmbedModel, 4, []bugbank.Entry{e1, e2, e3}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := supersetIdx.Save(indexPath); err != nil {
		t.Fatal(err)
	}

	srv, calls := newMockZeroGTLSServer(t, func(inputs []string) (int, [][]float32) {
		vecs := make([][]float32, len(inputs))
		for i := range inputs {
			vecs[i] = []float32{0, 0, 0, 1}
		}
		return http.StatusOK, vecs
	})

	zeroGCfg := bugbank.ZeroGEmbedConfig{
		Enabled:               true,
		BaseURL:               srv.URL + "/v1",
		Model:                 bugbank.DefaultZeroGEmbedModel,
		APIKey:                "test-key",
		IndexPath:             indexPath,
		Timeout:               5 * time.Second,
		MinSimilarity:         0.45,
		TopK:                  10,
		AutoIndex:             true,
		AutoIndexTimeout:      15 * time.Second,
		AutoIndexBatchTimeout: 5 * time.Second,
	}

	w := newReviewWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), "http://127.0.0.1:1")
	w.bugBank = bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), []bugbank.Entry{e1, e2}, 0.25, 5, bugbank.MaxInjectedTokens)
	w.bugBankCfg = bugbank.Config{Enabled: true, ProductionDir: filepath.Join(tmpDir, "production")}
	w.bugBankDirSig = ""
	w.bugBankDirSigKnown = true
	w.bugBankIndexPath = indexPath
	w.retrievalCostGuard = bugbank.NewCostGuard(bugbank.CostGuardConfig{MonthlyBudgetUSD: 5.0})
	w.autoIndexHTTPClient = srv.Client()

	w.bugBankMu.Lock()
	w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, func(string) string { return "" })
	w.bugBankMu.Unlock()
	w.waitForZeroGAutoIndex()

	if calls.Load() != 0 {
		t.Fatalf("expected 0 API calls when disk superset already covers snapshot, got %d", calls.Load())
	}
	w.bugBankMu.Lock()
	cov, tot := w.bugBank.ZeroGCoverage()
	w.bugBankMu.Unlock()
	if cov != 2 || tot != 2 {
		t.Fatalf("expected worker coverage (2, 2), got (%d, %d)", cov, tot)
	}
	diskIdx, err := bugbank.LoadEmbeddingIndex(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if diskIdx.Count() != 3 {
		t.Fatalf("expected superset index on disk to preserve all 3 entries, got %d", diskIdx.Count())
	}
}
