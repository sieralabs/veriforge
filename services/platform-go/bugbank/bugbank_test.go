package bugbank

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// All fixtures in this file are strictly TEST-ONLY synthetic entries used to
// verify loader, embedder, compression, isolation, and retrieval behavior.
// They are NOT production data.

func testOnlyGoPathTraversalEntry() Entry {
	pr := 101
	return Entry{
		Version:      EntryVersion,
		ID:           "pb-test-go-path-traversal",
		Bank:         BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "filepath.Join(baseDir, reqPath) passed to os.ReadFile/os.Open",
		GuardMissing: "filepath.Rel confinement check rejecting .. and absolute paths",
		Example:      "target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)",
		Trap:         "Skip when filepath.Rel or os.Root verifies containment",
		Provenance: &Provenance{
			Source:        "test-only-synthetic",
			Repository:    "example/sentinel-private-repo",
			CommitSHA:     "deadbeef1234567890",
			PRNumber:      &pr,
			EvalEntryID:   "test-only-ref",
			AdjudicatedBy: "sentinel-reviewer-handle",
			Note:          "test-only fixture provenance secret-sentinel-marker",
			HeldOut:       false,
			Tags:          []string{"test-only"},
		},
	}
}

func testOnlyGoUncheckedErrEntry() Entry {
	return Entry{
		Version:      EntryVersion,
		ID:           "pb-test-go-unchecked-error",
		Bank:         BankProduction,
		Language:     "Go",
		Class:        "unchecked-error",
		Trigger:      "Discarding error return from json.Unmarshal, file.Close on write, or tx.Commit",
		GuardMissing: "Explicit if err != nil propagation or rollback before continuing state mutation",
		Example:      "_ = json.Unmarshal(body, &cfg); _ = outFile.Close()",
		Trap:         "Do not flag deferred Close on read-only handles where read already verified integrity",
		Provenance: &Provenance{
			Source: "test-only-synthetic",
			Tags:   []string{"test-only"},
		},
	}
}

func testOnlyTSXSSSchemeEntry() Entry {
	return Entry{
		Version:      EntryVersion,
		ID:           "pb-test-ts-scheme-bypass",
		Bank:         BankProduction,
		Language:     "TypeScript",
		Class:        "scheme-bypass",
		Trigger:      "Rendering user-controlled URL into href or window.location without scheme allowlist",
		GuardMissing: "Parsed URL protocol allowlist permitting only https: and http: schemes",
		Example:      "const link = `<a href=\"${userUrl}\">open</a>`; window.location.assign(userUrl);",
		Trap:         "Do not flag when new URL(input).protocol is strictly checked against https/http",
		Provenance: &Provenance{
			Source: "test-only-synthetic",
			Tags:   []string{"test-only"},
		},
	}
}

func TestHashedNGramEmbedderProperties(t *testing.T) {
	emb := NewHashedNGramEmbedder()
	if emb.Dim() != EmbeddingDim || EmbeddingDim != 384 {
		t.Fatalf("Dim() = %d, want 384", emb.Dim())
	}
	if emb.Name() != "hashed-ngram-tf-384" {
		t.Fatalf("Name() = %q", emb.Name())
	}

	// Deterministic + L2-normalized.
	sample := "target := filepath.Join(baseDir, reqPath)\ndata, err := os.ReadFile(target)"
	v1 := emb.Embed(sample)
	v2 := emb.Embed(sample)
	if len(v1) != 384 {
		t.Fatalf("len(v1) = %d, want 384", len(v1))
	}
	var normSq float64
	for i := range v1 {
		if v1[i] != v2[i] {
			t.Fatalf("non-deterministic embedding at index %d: %v vs %v", i, v1[i], v2[i])
		}
		normSq += float64(v1[i]) * float64(v1[i])
	}
	if math.Abs(math.Sqrt(normSq)-1.0) > 1e-4 {
		t.Fatalf("L2 norm = %v, want ~1.0", math.Sqrt(normSq))
	}
	if sim := CosineSimilarity(v1, v2); math.Abs(sim-1.0) > 1e-4 {
		t.Fatalf("self cosine = %v, want 1.0", sim)
	}

	// Empty / punctuation-only input returns zero vector and cosine 0.
	empty := emb.Embed("   \n\t ;;; () {} ")
	if sim := CosineSimilarity(empty, v1); sim != 0 {
		t.Fatalf("empty cosine = %v, want 0", sim)
	}

	// Matching pattern scores clearly above threshold; unrelated code stays low.
	entryVec := emb.Embed(testOnlyGoPathTraversalEntry().EmbeddingText())
	matchingDiff := `func serveArtifact(w http.ResponseWriter, r *http.Request, baseDir string) {
	reqPath := r.URL.Query().Get("file")
	target := filepath.Join(baseDir, reqPath)
	data, err := os.ReadFile(target)
	if err != nil { http.Error(w, "missing", 404); return }
	_, _ = w.Write(data)
}`
	unrelatedDiff := `func computeFibonacci(n int) int {
	if n <= 1 { return n }
	a, b := 0, 1
	for i := 2; i <= n; i++ {
		a, b = b, a+b
	}
	return b
}`
	matchSim := CosineSimilarity(emb.Embed(matchingDiff), entryVec)
	unrelSim := CosineSimilarity(emb.Embed(unrelatedDiff), entryVec)
	if matchSim < DefaultMinSimilarity {
		t.Fatalf("matching diff cosine = %.4f, want >= %.2f", matchSim, DefaultMinSimilarity)
	}
	if unrelSim >= DefaultMinSimilarity {
		t.Fatalf("unrelated diff cosine = %.4f, want < %.2f", unrelSim, DefaultMinSimilarity)
	}
	if matchSim <= unrelSim+0.15 {
		t.Fatalf("insufficient separation: match=%.4f unrelated=%.4f", matchSim, unrelSim)
	}
}

func TestCompressedEntryFormatAndNoProvenanceInPrompt(t *testing.T) {
	entry := testOnlyGoPathTraversalEntry()
	if err := entry.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	hint := entry.ToPromptHint()
	formatted := hint.FormatCompressed()

	tokens := EstimateTokens(formatted)
	if tokens < 50 || tokens > 100 {
		t.Fatalf("compressed entry token estimate = %d, want ~60-90 (bounds 50..100):\n%s", tokens, formatted)
	}
	for _, want := range []string{"class:", "trigger:", "guard-missing:", "example:", "trap:"} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("formatted hint missing %q:\n%s", want, formatted)
		}
	}
	// Provenance MUST NEVER appear in prompt text or embedding text.
	for _, secret := range []string{
		"sentinel-private-repo",
		"deadbeef1234567890",
		"sentinel-reviewer-handle",
		"secret-sentinel-marker",
		"test-only-synthetic",
		entry.ID,
	} {
		if strings.Contains(formatted, secret) {
			t.Fatalf("provenance leaked into formatted prompt: %q found in:\n%s", secret, formatted)
		}
		if strings.Contains(entry.EmbeddingText(), secret) {
			t.Fatalf("provenance leaked into embedding text: %q", secret)
		}
	}
}

func TestLoadProductionDirEmptyMissingAndIsolation(t *testing.T) {
	// Missing production directory is valid and returns empty safely.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "production")
	entries, skips, err := LoadProductionDir(missingDir)
	if err != nil {
		t.Fatalf("missing dir returned error: %v", err)
	}
	if len(entries) != 0 || len(skips) != 0 {
		t.Fatalf("missing dir got %d entries, %d skips; want 0, 0", len(entries), len(skips))
	}

	// Refuses forbidden measurement / held-out directory paths.
	for _, bad := range []string{"/tmp/measurement", "/tmp/held-out", "/tmp/held_out", "/tmp/eval-h2h"} {
		if _, _, err := LoadProductionDir(bad); err == nil {
			t.Fatalf("LoadProductionDir(%q) should have failed", bad)
		}
	}

	// Populate a production dir with 1 valid test-only production entry plus
	// multiple measurement / held-out / PR #51-#53 / symlink / eval-fixture files.
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeJSON := func(name string, v any) {
		t.Helper()
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(prodDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	valid := testOnlyGoPathTraversalEntry()
	writeJSON("pb-test-go-path-traversal.json", valid)

	// 1. Explicit measurement bank.
	measBank := testOnlyGoUncheckedErrEntry()
	measBank.ID = "pb-test-meas-bank"
	measBank.Bank = "measurement"
	writeJSON("meas-bank.json", measBank)

	// 2. Held-out flag in provenance.
	heldOut := testOnlyGoUncheckedErrEntry()
	heldOut.ID = "pb-test-heldout"
	heldOut.Provenance = &Provenance{HeldOut: true}
	writeJSON("heldout.json", heldOut)

	// 3. PRs #51, #52, #53 in provenance (even if bank="production").
	for _, prNum := range []int{51, 52, 53} {
		n := prNum
		prEntry := testOnlyGoUncheckedErrEntry()
		prEntry.ID = "pb-test-pr-entry"
		prEntry.Provenance = &Provenance{PRNumber: &n}
		writeJSON(filepath.Base("pr-"+string(rune('0'+prNum/10))+string(rune('0'+prNum%10))+".json"), prEntry)
	}

	// 4. Eval-dataset measurement fixture shape (vb-* ID + purpose marker).
	evalFixture := testOnlyGoUncheckedErrEntry()
	evalFixture.ID = "vb-eval-r1-pr1-foo"
	evalFixture.Purpose = "eval-fixture-intentionally-buggy"
	writeJSON("vb-eval-r1-pr1-foo.json", evalFixture)

	// 5. Symlink escaping production dir.
	outside := filepath.Join(t.TempDir(), "outside.json")
	b, _ := json.Marshal(testOnlyGoUncheckedErrEntry())
	_ = os.WriteFile(outside, b, 0o600)
	if err := os.Symlink(outside, filepath.Join(prodDir, "symlink-escape.json")); err != nil {
		t.Fatal(err)
	}

	loaded, loadSkips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	if len(loaded) != 1 || loaded[0].ID != valid.ID {
		t.Fatalf("loaded = %+v, want only [%s]", loaded, valid.ID)
	}
	if len(loadSkips) != 7 {
		t.Fatalf("expected 7 skipped non-production/invalid files, got %d: %+v", len(loadSkips), loadSkips)
	}
}

func TestRetrieverMeasurementAndHeldOutNeverRetrievedOrInjected(t *testing.T) {
	// CRITICAL INVARIANT: Even if measurement / held-out / PR #51-#53 entries
	// are constructed programmatically in memory and passed directly to
	// NewRetriever alongside a verbatim-matching diff, ZERO of them may ever
	// be indexed, retrieved, or injected.
	pr51, pr52, pr53 := 51, 52, 53
	verbatimCode := `func uniqueSentinelBugPattern(raw string) {
	token := strings.TrimPrefix(raw, "Bearer ")
	filepath.Join(rootDir, token)
}`

	makeHeldOut := func(id, bank, purpose string, prov *Provenance) Entry {
		return Entry{
			Version:      EntryVersion,
			ID:           id,
			Bank:         bank,
			Purpose:      purpose,
			Language:     "Go",
			Class:        "unique-sentinel-class",
			Trigger:      "uniqueSentinelBugPattern calling filepath.Join(rootDir, token)",
			GuardMissing: "filepath.Rel confinement check on uniqueSentinelBugPattern",
			Example:      "token := strings.TrimPrefix(raw, \"Bearer \"); filepath.Join(rootDir, token)",
			Trap:         "Do not flag when rootDir is already validated",
			Provenance:   prov,
		}
	}

	measurementEntries := []Entry{
		makeHeldOut("pb-meas-1", "measurement", "", nil),
		makeHeldOut("pb-meas-2", "held-out", "", nil),
		makeHeldOut("pb-meas-3", BankProduction, "eval-fixture-intentionally-buggy", nil),
		makeHeldOut("vb-meas-4", BankProduction, "", nil),
		makeHeldOut("pb-meas-5", BankProduction, "", &Provenance{HeldOut: true}),
		makeHeldOut("pb-meas-pr51", BankProduction, "", &Provenance{PRNumber: &pr51}),
		makeHeldOut("pb-meas-pr52", BankProduction, "", &Provenance{PRNumber: &pr52}),
		makeHeldOut("pb-meas-pr53", BankProduction, "", &Provenance{PRNumber: &pr53}),
		makeHeldOut("pb-meas-tag", BankProduction, "", &Provenance{Tags: []string{"pr#52", "held-out"}}),
		makeHeldOut("pb-meas-note", BankProduction, "", &Provenance{Note: "from measurement PR #53"}),
	}

	retriever := NewRetriever(NewHashedNGramEmbedder(), measurementEntries, 0.01, MaxInjectedEntries, MaxInjectedTokens)
	if retriever.EntryCount() != 0 {
		t.Fatalf("EntryCount() = %d, want 0 (measurement/held-out entries must never be indexed)", retriever.EntryCount())
	}
	res := retriever.Retrieve([]QueryItem{{Path: "pkg/handler.go", Content: verbatimCode}})
	if len(res.Entries) != 0 {
		t.Fatalf("retrieved %d measurement entries, want 0: %+v", len(res.Entries), res.Entries)
	}
}

func TestRetrieverLanguageFilterThresholdDedupeAndCaps(t *testing.T) {
	emb := NewHashedNGramEmbedder()

	// 1. Language filter first: TS entry must never match a Go file even if the
	// code contains the exact same strings.
	tsEntry := testOnlyTSXSSSchemeEntry()
	goEntry := testOnlyGoPathTraversalEntry()
	r := NewRetriever(emb, []Entry{tsEntry, goEntry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)

	// Go file containing TS-looking string should NOT retrieve tsEntry.
	resLang := r.Retrieve([]QueryItem{{
		Path:    "web/render.go",
		Content: `const link = "<a href=\"" + userUrl + "\">open</a>"; window.location.assign(userUrl)`,
	}})
	for _, got := range resLang.Entries {
		if got.Language != "Go" {
			t.Fatalf("cross-language leak: got %s entry %s for .go file", got.Language, got.ID)
		}
	}

	// Chunked segment alias path still resolves to Go.
	resAlias := r.Retrieve([]QueryItem{{
		Path:    "pkg/files.go#chunk1-seg0-L10-50",
		Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`,
	}})
	if len(resAlias.Entries) != 1 || resAlias.Entries[0].ID != goEntry.ID {
		t.Fatalf("alias retrieval got %+v, want [%s]", resAlias.Entries, goEntry.ID)
	}

	// 2. Threshold gate: unrelated diff injects NOTHING.
	resUnrelated := r.Retrieve([]QueryItem{{
		Path:    "math/fib.go",
		Content: "func fib(n int) int { if n < 2 { return n }; return fib(n-1) + fib(n-2) }",
	}})
	if len(resUnrelated.Entries) != 0 {
		t.Fatalf("unrelated diff injected entries: %+v", resUnrelated.Entries)
	}

	// 3. Dedupe by bug class (keep highest similarity).
	dup1 := testOnlyGoPathTraversalEntry()
	dup1.ID = "pb-test-go-traversal-a"
	dup1.Class = "path-traversal"
	dup2 := testOnlyGoPathTraversalEntry()
	dup2.ID = "pb-test-go-traversal-b"
	dup2.Class = "Path-Traversal" // case-insensitive same class
	dup2.Example = "filepath.Join(root, userInput)"

	rDedupe := NewRetriever(emb, []Entry{dup1, dup2}, 0.10, MaxInjectedEntries, MaxInjectedTokens)
	resDedupe := rDedupe.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`,
	}})
	if len(resDedupe.Entries) != 1 {
		t.Fatalf("expected 1 deduplicated entry for same class, got %d: %+v", len(resDedupe.Entries), resDedupe.Entries)
	}

	// 4. Cap at 5 entries AND <= 450 tokens max.
	var many []Entry
	classes := []string{"class-a", "class-b", "class-c", "class-d", "class-e", "class-f", "class-g"}
	for i, cls := range classes {
		many = append(many, Entry{
			Version:      EntryVersion,
			ID:           "pb-test-cap-" + string(rune('a'+i)),
			Bank:         BankProduction,
			Language:     "Go",
			Class:        cls,
			Trigger:      "sharedTriggerKeyword filepath.Join(baseDir, reqPath) with missing confinement guard in handler",
			GuardMissing: "filepath.Clean plus filepath.Rel boundary check rejecting traversal escapes",
			Example:      "target := filepath.Join(baseDir, reqPath); os.ReadFile(target)",
			Trap:         "Do not flag when os.Root or verified filepath.Rel confinement already guards the read",
		})
	}
	rCap := NewRetriever(emb, many, 0.10, MaxInjectedEntries, MaxInjectedTokens)
	resCap := rCap.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: "sharedTriggerKeyword target := filepath.Join(baseDir, reqPath); os.ReadFile(target)",
	}})
	if len(resCap.Entries) > MaxInjectedEntries {
		t.Fatalf("injected %d entries, exceeds max %d", len(resCap.Entries), MaxInjectedEntries)
	}
	if resCap.TotalTokens > MaxInjectedTokens {
		t.Fatalf("injected %d tokens, exceeds max %d", resCap.TotalTokens, MaxInjectedTokens)
	}
	if len(resCap.Entries) == 0 {
		t.Fatalf("expected at least 1 entry to be selected within caps")
	}

	// Token cap tighter than 5 entries stops before exceeding maxTokens.
	rTight := NewRetriever(emb, many, 0.10, MaxInjectedEntries, 150)
	resTight := rTight.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: "sharedTriggerKeyword target := filepath.Join(baseDir, reqPath); os.ReadFile(target)",
	}})
	if resTight.TotalTokens > 150 {
		t.Fatalf("tight token cap violated: %d > 150", resTight.TotalTokens)
	}
	if len(resTight.Entries) > 2 {
		t.Fatalf("expected <=2 entries under 150-token cap, got %d", len(resTight.Entries))
	}
}

func TestSplitContentChunksUnifiedDiffSkipsDeletions(t *testing.T) {
	diff := `diff --git a/serve.go b/serve.go
--- a/serve.go
+++ b/serve.go
@@ -10,4 +10,5 @@ func serve() {
-	oldRemovedCall := filepath.Join(baseDir, reqPath)
+	safe := computeFibonacci(n)
 	return safe
`
	chunks := SplitContentChunks(diff)
	if len(chunks) != 1 {
		t.Fatalf("len(chunks) = %d, want 1", len(chunks))
	}
	if strings.Contains(chunks[0], "oldRemovedCall") {
		t.Fatalf("removed diff line should not be included in chunk: %q", chunks[0])
	}
	if !strings.Contains(chunks[0], "computeFibonacci") {
		t.Fatalf("added diff line missing from chunk: %q", chunks[0])
	}
}

func TestConfigFromEnvDefaultsSafe(t *testing.T) {
	cfg := ConfigFromEnv(func(string) string { return "" })
	if cfg.Enabled {
		t.Fatalf("Enabled defaulted to true; must default to false (safe)")
	}
	if cfg.MinSimilarity != DefaultMinSimilarity {
		t.Fatalf("MinSimilarity = %v, want %v", cfg.MinSimilarity, DefaultMinSimilarity)
	}
	if cfg.MaxEntries != MaxInjectedEntries {
		t.Fatalf("MaxEntries = %d, want %d", cfg.MaxEntries, MaxInjectedEntries)
	}
	if cfg.MaxTokens != MaxInjectedTokens {
		t.Fatalf("MaxTokens = %d, want %d", cfg.MaxTokens, MaxInjectedTokens)
	}
	if !strings.HasSuffix(filepath.ToSlash(cfg.ProductionDir), "/production") {
		t.Fatalf("ProductionDir = %q, want .../production", cfg.ProductionDir)
	}

	// Enabled + custom bounds clamped safely.
	env := map[string]string{
		"VERIFORGE_BUGBANK_ENABLED":        "true",
		"VERIFORGE_BUGBANK_PRODUCTION_DIR": "/custom/prod",
		"VERIFORGE_BUGBANK_MIN_SIMILARITY": "0.35",
		"VERIFORGE_BUGBANK_MAX_ENTRIES":    "3",
		"VERIFORGE_BUGBANK_MAX_TOKENS":     "300",
	}
	cfg2 := ConfigFromEnv(func(k string) string { return env[k] })
	if !cfg2.Enabled || cfg2.ProductionDir != "/custom/prod" || cfg2.MinSimilarity != 0.35 || cfg2.MaxEntries != 3 || cfg2.MaxTokens != 300 {
		t.Fatalf("unexpected custom config: %+v", cfg2)
	}
}
