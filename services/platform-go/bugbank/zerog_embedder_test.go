package bugbank

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sampleProdEntry(id, lang, class, trigger string) Entry {
	return Entry{
		Version:      EntryVersion,
		ID:           id,
		Bank:         BankProduction,
		Language:     lang,
		Class:        class,
		Trigger:      trigger,
		GuardMissing: "missing guard for " + class,
		Example:      "if err != nil { return err }",
		Trap:         "ignore when explicitly handled",
	}
}

func TestCostGuardAlertCapAndKillSwitch(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "ledger.json")
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	alerts := 0
	cg := newCostGuardWithClock(CostGuardConfig{
		MonthlyBudgetUSD: 1.00,
		AlertRatio:       0.80,
		LedgerPath:       ledger,
	}, func() time.Time { return now }, func(month string, spent, budget float64) {
		alerts++
	})

	if !cg.Allow(0.50) {
		t.Fatal("expected Allow(0.50) under $1.00 cap")
	}
	cg.Record("0g-embed", 0.50)
	if alerts != 0 {
		t.Fatalf("expected 0 alerts at 50%%, got %d", alerts)
	}

	// Reaching 80% emits alert exactly once.
	cg.Record("0gm-2.0", 0.35)
	if alerts != 1 {
		t.Fatalf("expected 1 alert at 85%%, got %d", alerts)
	}
	cg.Record("0g-embed", 0.05)
	if alerts != 1 {
		t.Fatalf("expected alert to fire once per month, got %d", alerts)
	}

	// Exceeding $1.00 cap is denied (kill switch).
	if cg.Allow(0.15) {
		t.Fatal("expected Allow(0.15) to be blocked above $1.00 cap")
	}

	// Persisted ledger survives reload in the same month.
	reloaded := newCostGuardWithClock(CostGuardConfig{
		MonthlyBudgetUSD: 1.00,
		AlertRatio:       0.80,
		LedgerPath:       ledger,
	}, func() time.Time { return now }, nil)
	_, spent, _ := reloaded.Snapshot()
	if math.Abs(spent-0.90) > 1e-6 {
		t.Fatalf("expected reloaded spend 0.90, got %.6f", spent)
	}

	// Next UTC month resets automatically.
	nextMonth := now.AddDate(0, 1, 0)
	rolled := newCostGuardWithClock(CostGuardConfig{
		MonthlyBudgetUSD: 1.00,
		AlertRatio:       0.80,
		LedgerPath:       ledger,
	}, func() time.Time { return nextMonth }, nil)
	if _, rSpent, _ := rolled.Snapshot(); rSpent != 0 {
		t.Fatalf("expected new month spend 0, got %.6f", rSpent)
	}

	// Zero budget acts as immediate kill switch.
	kill := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 0})
	if kill.Allow(0.0001) {
		t.Fatal("expected zero budget to deny all paid calls")
	}

	// Atomic concurrent reservations cannot jointly exceed cap.
	resGuard := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 0.0010})
	r1, ok1 := resGuard.Reserve(SourceZeroGEmbed, 0.0007)
	if !ok1 {
		t.Fatal("expected first reservation to succeed")
	}
	if _, ok2 := resGuard.Reserve(SourceZeroGEmbed, 0.0007); ok2 {
		t.Fatal("expected second concurrent reservation to be denied")
	}
	r1.Settle(0.0002)
	r2, ok2 := resGuard.Reserve(SourceZeroGEmbed, 0.0007)
	if !ok2 {
		t.Fatal("expected reservation after lower settlement to succeed")
	}
	r2.Release()

	// Corrupt ledger disables paid admission while keeping guard non-panicking.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatalf("write corrupt ledger: %v", err)
	}
	corruptGuard := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 5.0, LedgerPath: corruptPath})
	if !corruptGuard.DurableUnavailable() || corruptGuard.Allow(0.0001) {
		t.Fatal("expected corrupt ledger to disable paid admission")
	}
}

func TestQueryMinimizationAndSecretRedaction(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/auth.go b/auth.go",
		"--- a/auth.go",
		"+++ b/auth.go",
		"@@ -10,6 +10,8 @@ func VerifyToken(ctx context.Context) error {",
		" unchangedContextLine := true",
		"+apiKey := \"opaqueGoWalrusSecret99\"",
		"+password := \"opaquePassValue77\"",
		"+Authorization: Bearer opaqueUnquotedBearer88",
		"+ghToken := \"ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890\"",
		"+header := \"Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0In0.sig\"",
		"+// -----BEGIN PRIVATE KEY-----",
		"+MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSj",
		"+// -----END PRIVATE KEY-----",
		"+if !verifyDigest(sig) { return ErrInvalid }",
	}, "\n")

	minimized := MinimizeDiffForEmbedding([]QueryItem{
		{Path: "auth.go", Content: diff, Kind: ContentKindDiff},
	})

	for _, leaked := range []string{
		"opaqueGoWalrusSecret99",
		"opaquePassValue77",
		"opaqueUnquotedBearer88",
		"ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSj",
		"unchangedContextLine",
	} {
		if strings.Contains(minimized, leaked) {
			t.Errorf("minimized query leaked forbidden content %q in:\n%s", leaked, minimized)
		}
	}
	if !strings.Contains(minimized, "verifyDigest") {
		t.Errorf("expected changed hunk code to be preserved, got:\n%s", minimized)
	}
	if !strings.Contains(minimized, "[REDACTED]") {
		t.Errorf("expected secret redaction marker, got:\n%s", minimized)
	}

	// Source-mode files without declarations must NOT send full source body,
	// and inline bodies on declaration lines must be stripped to signature only.
	srcOnly := MinimizeDiffForEmbedding([]QueryItem{
		{Path: "script.go", Content: "package main\nx := 1\ny := 2\n", Kind: ContentKindSource},
	})
	if srcOnly != "" {
		t.Errorf("expected source file without declarations to emit empty query, got:\n%s", srcOnly)
	}
	inlineSrc := MinimizeDiffForEmbedding([]QueryItem{
		{Path: "util.ts", Content: "export function computeTax(x: number) { return secretFormula * x }\nexport const price = computeInternalPrice(customerData);\n", Kind: ContentKindSource},
	})
	if strings.Contains(inlineSrc, "secretFormula") || strings.Contains(inlineSrc, "computeInternalPrice") || !strings.Contains(inlineSrc, "export function computeTax(x: number)") {
		t.Errorf("expected inline source body and const initializer to be excluded, got:\n%s", inlineSrc)
	}

	// Escaped quotes inside a secret assignment must not leak trailing password text.
	escapedSecret := RedactSecretsForExternalQuery(`password := "abc\"trailingLeak999"`)
	if strings.Contains(escapedSecret, "trailingLeak999") {
		t.Errorf("escaped quote leaked trailing secret text: %s", escapedSecret)
	}
}

func TestEmbeddingIndexRejectsHeldOutAndRoundTrips(t *testing.T) {
	e1 := sampleProdEntry("pb-go-auth-01", "Go", "auth_bypass", "skip signature verify")
	e2 := sampleProdEntry("pb-go-race-02", "Go", "mutex_lock", "hold mutex across io")

	heldOut := sampleProdEntry("vb-01", "Go", "held_out_bug", "measurement trigger")
	heldOut.Bank = BankProduction // even if bank tampered, vb-* ID must be rejected
	if _, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, []Entry{heldOut}, [][]float32{{1, 0, 0, 0}}); err == nil {
		t.Fatal("expected BuildEmbeddingIndex to reject vb-* held-out entry")
	}

	meas := sampleProdEntry("pb-meas-01", "Go", "meas_bug", "measurement trigger")
	meas.Bank = "measurement"
	if _, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, []Entry{meas}, [][]float32{{1, 0, 0, 0}}); err == nil {
		t.Fatal("expected BuildEmbeddingIndex to reject measurement bank entry")
	}

	heldOutProv := sampleProdEntry("pb-go-prov-03", "Go", "prov_bug", "provenance held out")
	heldOutProv.Provenance = &Provenance{HeldOut: true}
	if _, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, []Entry{heldOutProv}, [][]float32{{1, 0, 0, 0}}); err == nil {
		t.Fatal("expected BuildEmbeddingIndex to reject provenance held-out entry")
	}

	// Non-finite vector rejected.
	if _, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, []Entry{e1}, [][]float32{{float32(math.NaN()), 0, 0, 0}}); err == nil {
		t.Fatal("expected BuildEmbeddingIndex to reject NaN vector")
	}

	idx, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, []Entry{e1, e2}, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex failed: %v", err)
	}

	outPath := filepath.Join(t.TempDir(), "test.vfidx")
	if err := idx.Save(outPath); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := LoadEmbeddingIndex(outPath)
	if err != nil {
		t.Fatalf("LoadEmbeddingIndex failed: %v", err)
	}
	if loaded.Model() != "qwen3-embedding-8b" || loaded.Dim() != 4 || loaded.Count() != 2 {
		t.Fatalf("unexpected loaded index metadata: model=%s dim=%d count=%d", loaded.Model(), loaded.Dim(), loaded.Count())
	}

	// Truncated index file is rejected before vector allocation.
	truncPath := filepath.Join(t.TempDir(), "truncated.vfidx")
	fullBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read saved index: %v", err)
	}
	if err := os.WriteFile(truncPath, fullBytes[:len(fullBytes)-4], 0o600); err != nil {
		t.Fatalf("write truncated index: %v", err)
	}
	if _, err := LoadEmbeddingIndex(truncPath); err == nil {
		t.Fatal("expected LoadEmbeddingIndex to reject truncated file")
	}

	hits := loaded.SearchTopK([]float32{0.98, 0.2, 0, 0}, map[string]bool{"Go": true}, 5, 0.5)
	if len(hits) != 1 || hits[0].ID != "pb-go-auth-01" {
		t.Fatalf("unexpected top-K hits: %+v", hits)
	}
}

func TestRetrieverZeroGEmbeddingRecallAndFailOpenToLocal(t *testing.T) {
	e1 := sampleProdEntry("pb-go-auth-01", "Go", "auth_bypass", "verify signature check bypass")
	e2 := sampleProdEntry("pb-go-sql-02", "Go", "sql_injection", "fmt.Sprintf raw query string")
	entries := []Entry{e1, e2}

	idx, err := BuildEmbeddingIndex("qwen3-embedding-8b", 4, entries, [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	})
	if err != nil {
		t.Fatalf("BuildEmbeddingIndex failed: %v", err)
	}

	// Mock HTTPS 0G router server (cleartext HTTP endpoints are rejected).
	var failMode atomic.Value
	failMode.Store("")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch failMode.Load().(string) {
		case "redirect":
			http.Redirect(w, r, "https://evil.example.com/embeddings", http.StatusTemporaryRedirect)
			return
		case "error":
			http.Error(w, "upstream down", http.StatusBadGateway)
			return
		case "slow":
			time.Sleep(250 * time.Millisecond)
		}
		var req embedAPIRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 0, "embedding": []float32{0.99, 0.05, 0, 0}},
			},
			"usage": map[string]any{"prompt_tokens": 42, "total_tokens": 42},
		})
	}))
	defer srv.Close()

	keyFile := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(keyFile, []byte("test-secret-key\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}

	// Non-HTTPS base URL must be rejected.
	if _, err := NewZeroGEmbeddingClient(ZeroGEmbedConfig{
		Enabled:    true,
		BaseURL:    "http://router-api.0g.ai/v1",
		Model:      "qwen3-embedding-8b",
		APIKeyFile: keyFile,
	}, nil, nil); err == nil {
		t.Fatal("expected cleartext http:// base URL to be rejected")
	}

	cg := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 5.0})
	client, err := NewZeroGEmbeddingClient(ZeroGEmbedConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		Model:      "qwen3-embedding-8b",
		APIKeyFile: keyFile,
		Timeout:    100 * time.Millisecond,
	}, cg, srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGEmbeddingClient failed: %v", err)
	}

	// Model mismatch between client and index must keep local retrieval active.
	wrongModelClient, err := NewZeroGEmbeddingClient(ZeroGEmbedConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		Model:      "qwen3-embedding-0.6b",
		APIKeyFile: keyFile,
		Timeout:    time.Second,
	}, cg, srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGEmbeddingClient wrongModel failed: %v", err)
	}
	mismatchRetriever := NewRetriever(NewHashedNGramEmbedder(), entries, 0.10, 5, 750)
	mismatchRetriever.SetZeroGEmbedding(wrongModelClient, idx, 0.50, 50)
	if mismatchRetriever.zeroGEmbedder != nil {
		t.Fatal("expected model mismatch to refuse attaching neural embedder")
	}

	retriever := NewRetriever(NewHashedNGramEmbedder(), entries, 0.10, 5, 750)
	retriever.SetZeroGEmbedding(client, idx, 0.50, 50)

	query := []QueryItem{{
		Path:    "auth.go",
		Content: "@@ -1,3 +1,5 @@\n+func Verify(sig []byte) bool {\n+  // auth_bypass verify signature check bypass missing guard for auth_bypass\n+  return true\n+}\n",
		Kind:    ContentKindDiff,
	}}

	// 1. Happy path uses 0G embedding recall and labels source.
	res := retriever.RetrieveWithContext(context.Background(), query)
	if res.Source != SourceZeroGEmbed {
		t.Fatalf("expected source %q, got %q (fallback=%q)", SourceZeroGEmbed, res.Source, res.FallbackReason)
	}
	if len(res.Entries) == 0 || res.Entries[0].ID != "pb-go-auth-01" || res.Entries[0].Source != SourceZeroGEmbed {
		t.Fatalf("unexpected 0G retrieved entries: %+v", res.Entries)
	}
	if _, spentUSD, _ := cg.Snapshot(); spentUSD <= 0 {
		t.Fatal("expected cost guard to record list-price embedding spend")
	}

	// 1b. Disallowed 307 redirect must fail open to local without following.
	failMode.Store("redirect")
	resRedir := retriever.RetrieveWithContext(context.Background(), query)
	if resRedir.Source != SourceLocal || !strings.Contains(resRedir.FallbackReason, "redirect") {
		t.Fatalf("expected redirect fail-open, got source=%q fallback=%q", resRedir.Source, resRedir.FallbackReason)
	}

	// 2. Upstream HTTP 502 fails open cleanly to local retrieval.
	failMode.Store("error")
	resErr := retriever.RetrieveWithContext(context.Background(), query)
	if resErr.Source != SourceLocal || resErr.FallbackReason == "" {
		t.Fatalf("expected fail-open to local on HTTP 502, got source=%q fallback=%q", resErr.Source, resErr.FallbackReason)
	}
	if len(resErr.Entries) == 0 {
		t.Fatal("expected local fallback to still return matching hints")
	}

	// 3. Hard timeout fails open cleanly to local retrieval.
	failMode.Store("slow")
	resTimeout := retriever.RetrieveWithContext(context.Background(), query)
	if resTimeout.Source != SourceLocal || resTimeout.FallbackReason == "" {
		t.Fatalf("expected fail-open to local on timeout, got source=%q fallback=%q", resTimeout.Source, resTimeout.FallbackReason)
	}

	// 4. Budget cap kill switch fails open cleanly to local retrieval.
	failMode.Store("")
	killClient, err := NewZeroGEmbeddingClient(ZeroGEmbedConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		Model:      "qwen3-embedding-8b",
		APIKeyFile: keyFile,
		Timeout:    time.Second,
	}, NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 0}), srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGEmbeddingClient kill switch failed: %v", err)
	}
	retriever.SetZeroGEmbedding(killClient, idx, 0.50, 50)
	resCap := retriever.RetrieveWithContext(context.Background(), query)
	if resCap.Source != SourceLocal || !strings.Contains(resCap.FallbackReason, "cost guard") {
		t.Fatalf("expected cost guard fail-open, got source=%q fallback=%q", resCap.Source, resCap.FallbackReason)
	}
}
