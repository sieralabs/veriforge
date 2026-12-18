package bugbank

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestZeroGMPrivacyAndHeldOutIsolation(t *testing.T) {
	// 1. Held-out / measurement entries must NEVER be formatted or batched for 0GM.
	vb := sampleProdEntry("vb-09", "Go", "held_out", "held out trigger")
	if _, err := FormatCompressedPatternForZeroGM(vb); err == nil {
		t.Fatal("expected FormatCompressedPatternForZeroGM to reject vb-* entry")
	}
	provHeldOut := sampleProdEntry("pb-go-held-01", "Go", "held_out", "trigger")
	provHeldOut.Provenance = &Provenance{HeldOut: true}
	if _, err := BatchPatternsForZeroGMFlush([]Entry{provHeldOut}, 70000); err == nil {
		t.Fatal("expected BatchPatternsForZeroGMFlush to reject provenance held-out entry")
	}

	// 2. BuildZeroGMRecallSignal must NEVER contain customer identifiers, paths,
	//    secrets, or raw source lines.
	items := []QueryItem{{
		Path: "internal/acme_secret_billing/customer_wallet_v9.go",
		Content: strings.Join([]string{
			"package acme_secret_billing",
			"const CustomerPrivateToken = \"superSecretCustomerLiteral999\"",
			"func chargeCustomerAccount(mu *sync.Mutex, sig []byte) error {",
			"    mu.Lock()",
			"    if !verifyDigest(sig) { return ErrForbidden }",
			"    return nil",
			"}",
		}, "\n"),
		Kind: ContentKindSource,
	}}
	signal, langs := BuildZeroGMRecallSignal(items, []RetrievedEntry{
		{ID: "pb-go-auth-01", Hint: PromptHint{Class: "auth_bypass"}},
	})
	if len(langs) != 1 || langs[0] != "Go" {
		t.Fatalf("expected [Go], got %v", langs)
	}
	for _, forbidden := range []string{
		"acme_secret_billing",
		"customer_wallet_v9",
		"CustomerPrivateToken",
		"superSecretCustomerLiteral999",
		"chargeCustomerAccount",
		"ErrForbidden",
	} {
		if strings.Contains(signal, forbidden) {
			t.Errorf("0GM recall signal leaked customer code/identifier %q in:\n%s", forbidden, signal)
		}
	}
	for _, expected := range []string{"Go", "mutex", "verify", "digest", "auth_bypass"} {
		if !strings.Contains(signal, expected) {
			t.Errorf("expected structural concept %q in 0GM signal:\n%s", expected, signal)
		}
	}
}

func TestZeroGMClientRecallMergeAndFailOpen(t *testing.T) {
	e1 := sampleProdEntry("pb-go-auth-01", "Go", "auth_bypass", "verify signature check bypass")
	e2 := sampleProdEntry("pb-go-mutex-02", "Go", "blocking_mutex", "holding mutex lock during healthz io")
	entries := []Entry{e1, e2}

	var mode atomic.Value
	mode.Store("ok")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-0gm-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch mode.Load().(string) {
		case "redirect":
			http.Redirect(w, r, "https://evil.example.com/chat", http.StatusTemporaryRedirect)
			return
		case "error":
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
			return
		case "slow":
			time.Sleep(250 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		// Intentionally return one valid production ID (pb-go-mutex-02), one
		// forbidden held-out ID (vb-01), and one unknown ID (pb-nonexistent).
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"matches":[{"id":"vb-01","confidence":0.99},{"id":"pb-go-mutex-02","confidence":0.91},{"id":"pb-nonexistent","confidence":0.88}]}`,
				},
			}},
			"usage": map[string]any{"prompt_tokens": 8200, "completion_tokens": 48},
		})
	}))
	defer srv.Close()

	keyFile := filepath.Join(t.TempDir(), "0gm-key")
	if err := os.WriteFile(keyFile, []byte("test-0gm-key\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}

	// Non-HTTPS or embedded-credential URLs must be rejected.
	if _, err := NewZeroGMClient(ZeroGMConfig{BaseURL: "http://router-api.0g.ai/v1", APIKeyFile: keyFile}, nil, nil); err == nil {
		t.Fatal("expected cleartext http:// 0GM URL to be rejected")
	}
	if _, err := NewZeroGMClient(ZeroGMConfig{BaseURL: "https://user:pass@router-api.0g.ai/v1", APIKeyFile: keyFile}, nil, nil); err == nil {
		t.Fatal("expected embedded credentials in 0GM URL to be rejected")
	}

	cg := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 5.0})
	client, err := NewZeroGMClient(ZeroGMConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		Model:      DefaultZeroGMModel,
		APIKeyFile: keyFile,
		Timeout:    120 * time.Millisecond,
		MaxHints:   2,
	}, cg, srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGMClient failed: %v", err)
	}

	retriever := NewRetriever(NewHashedNGramEmbedder(), entries, 0.15, 5, 750)
	retriever.SetZeroGM(client, 2)

	query := []QueryItem{{
		Path:    "auth.go",
		Content: "@@ -1,3 +1,5 @@\n+func Verify(sig []byte) bool {\n+  // auth_bypass verify signature check bypass\n+  return true\n+}\n",
		Kind:    ContentKindDiff,
	}}

	// 1. Happy path merges validated production ID (pb-go-mutex-02) labelled "0gm-2.0"
	//    and drops vb-01 + pb-nonexistent.
	res := retriever.RetrieveWithContext(context.Background(), query)
	foundZeroGM := false
	for _, entry := range res.Entries {
		if entry.ID == "vb-01" || entry.ID == "pb-nonexistent" {
			t.Fatalf("forbidden/unknown ID %q leaked into retrieval results", entry.ID)
		}
		if entry.ID == "pb-go-mutex-02" && entry.Source == SourceZeroGM {
			foundZeroGM = true
		}
	}
	if !foundZeroGM {
		t.Fatalf("expected pb-go-mutex-02 labelled %q in merged results, got %+v", SourceZeroGM, res.Entries)
	}
	if _, spent, _ := cg.Snapshot(); spent <= 0 {
		t.Fatal("expected 0GM list-price spend to be recorded in cost guard")
	}

	// 2. 0GM timeout fails open cleanly; primary local hints stay intact.
	mode.Store("slow")
	resSlow := retriever.RetrieveWithContext(context.Background(), query)
	if len(resSlow.Entries) == 0 || !strings.Contains(resSlow.FallbackReason, "0gm") {
		t.Fatalf("expected fail-open with primary hints on 0GM timeout, got entries=%d fallback=%q", len(resSlow.Entries), resSlow.FallbackReason)
	}

	// 3. 0GM redirect fails open without following.
	mode.Store("redirect")
	resRedir := retriever.RetrieveWithContext(context.Background(), query)
	if len(resRedir.Entries) == 0 || !strings.Contains(resRedir.FallbackReason, "redirect") {
		t.Fatalf("expected redirect fail-open, got fallback=%q", resRedir.FallbackReason)
	}

	// 4. Zero-budget kill switch blocks 0GM cleanly and keeps primary hints.
	mode.Store("ok")
	killClient, err := NewZeroGMClient(ZeroGMConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		Model:      DefaultZeroGMModel,
		APIKeyFile: keyFile,
		Timeout:    time.Second,
	}, NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 0}), srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGMClient kill switch: %v", err)
	}
	retriever.SetZeroGM(killClient, 2)
	resKill := retriever.RetrieveWithContext(context.Background(), query)
	if len(resKill.Entries) == 0 || !strings.Contains(resKill.FallbackReason, "cost guard") {
		t.Fatalf("expected cost guard fail-open, got fallback=%q", resKill.FallbackReason)
	}
}

func TestZeroGMFlushBatchCompactionMetadata(t *testing.T) {
	e1 := sampleProdEntry("pb-go-01", "Go", "auth_bypass", "skip verify")
	e1.Category = "security"
	e1.RootCause = "signature check skipped when flag defaults true"
	e1.FixExample = "require explicit verification before returning true"
	e2 := sampleProdEntry("pb-go-02", "Go", "sql_injection", "raw sql query")
	e2.Category = "security"
	e2.RootCause = "user input interpolated directly into SQL string"
	e2.FixExample = "use parameterized placeholders $1"
	entries := []Entry{e1, e2}

	// Uncurated legacy entry lacking root_cause/fix_example must be rejected.
	uncurated := sampleProdEntry("pb-go-legacy-03", "Go", "legacy_bug", "trigger only")
	if _, err := FormatCompressedPatternForZeroGM(uncurated); err == nil {
		t.Fatal("expected uncurated entry without root_cause/fix_example to be rejected")
	}

	// Dedicated 0GM API key must not inherit 0G key file.
	cfg := ZeroGMConfigFromEnv(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_0GM_API_KEY":
			return "dedicated-key"
		case "VERIFORGE_BUGBANK_0G_API_KEY_FILE":
			return "/nonexistent/shared-key"
		default:
			return ""
		}
	})
	if cfg.APIKey != "dedicated-key" || cfg.APIKeyFile != "" {
		t.Fatalf("expected dedicated 0GM key without inherited key file, got key=%q file=%q", cfg.APIKey, cfg.APIKeyFile)
	}
	batches, err := BatchPatternsForZeroGMFlush(entries, 70000)
	if err != nil {
		t.Fatalf("BatchPatternsForZeroGMFlush failed: %v", err)
	}
	if len(batches) != 1 || len(batches[0].Entries) != 2 {
		t.Fatalf("unexpected batches: %+v", batches)
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"archived":true,"count":2}`}}},
			"usage":   map[string]any{"prompt_tokens": 70100, "completion_tokens": 18},
			"msa": map[string]any{
				"auto_compact": map[string]any{
					"memory_id":               "mem_test_123",
					"status":                  "compacted",
					"newly_archived_messages": 12,
				},
			},
		})
	}))
	defer srv.Close()

	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("test-key\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	cg := NewCostGuard(CostGuardConfig{MonthlyBudgetUSD: 5.0})
	client, err := NewZeroGMClient(ZeroGMConfig{
		Enabled:    true,
		BaseURL:    srv.URL,
		APIKeyFile: keyFile,
		Timeout:    time.Second,
	}, cg, srv.Client())
	if err != nil {
		t.Fatalf("NewZeroGMClient: %v", err)
	}

	res, err := client.FlushBatch(context.Background(), batches[0])
	if err != nil {
		t.Fatalf("FlushBatch failed: %v", err)
	}
	if res.MemoryID != "mem_test_123" || res.NewlyArchivedMessages != 12 || res.MemoryWriteTokens != 70100 {
		t.Fatalf("unexpected flush result: %+v", res)
	}
	if res.ListCostUSD <= 0 {
		t.Fatalf("expected positive list cost, got %f", res.ListCostUSD)
	}

	// Verify prose fallback extracts valid pb-* IDs (even when prose includes unrelated braces),
	// preserves explicit empty JSON envelopes, never rescues malformed matches JSON via prose,
	// and rejects vb-* / explicit-zero JSON.
	proseHits, err := parseZeroGMRecallJSON("Note {} archived match: `pb-csv-header-extended-after-file-created` and ignored `vb-01`.", 2)
	if err != nil || len(proseHits) != 1 || proseHits[0].ID != "pb-csv-header-extended-after-file-created" {
		t.Fatalf("unexpected prose recall hits: %+v err=%v", proseHits, err)
	}
	emptyHits, err := parseZeroGMRecallJSON(`{"matches":[]}`, 2)
	if err != nil || len(emptyHits) != 0 {
		t.Fatalf("expected explicit empty matches JSON to succeed with 0 hits, got %+v err=%v", emptyHits, err)
	}
	malformedHits, err := parseZeroGMRecallJSON(`{"matches":[{"id":"pb-zero-score","confidence":0},{"id":"pb-bad-conf","confidence":"high"},{"id":"pb-pos-score","confidence":0.4}]}`, 2)
	if err != nil || len(malformedHits) != 1 || malformedHits[0].ID != "pb-pos-score" {
		t.Fatalf("expected malformed/zero JSON matches to stay out of prose fallback, got %+v err=%v", malformedHits, err)
	}
	// Verify default HTTPS port normalization in SameURLOrigin.
	if !SameURLOrigin("https://compute-network-6.integratenetwork.work/v1", "https://compute-network-6.integratenetwork.work:443/v1") {
		t.Fatal("expected https default port 443 to match implicit https origin")
	}
	if SameURLOrigin("https://compute-network-6.integratenetwork.work/v1", "https://other.example.com/v1") {
		t.Fatal("expected distinct hostnames not to share origin")
	}
	// Verify fix-only edits change ZeroGMEntryHash.
	hBefore, err := ZeroGMEntryHash(e1)
	if err != nil {
		t.Fatalf("ZeroGMEntryHash before: %v", err)
	}
	e1Edited := e1
	e1Edited.FixExample = "check cryptographic digest before returning ok"
	hAfter, err := ZeroGMEntryHash(e1Edited)
	if err != nil || hBefore == hAfter {
		t.Fatalf("expected fix_example edit to change ZeroGMEntryHash, before=%q after=%q err=%v", hBefore, hAfter, err)
	}
}
