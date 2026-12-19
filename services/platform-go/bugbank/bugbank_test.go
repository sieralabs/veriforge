package bugbank

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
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

func TestCurationFieldsValidationAndHintRendering(t *testing.T) {
	legacy := testOnlyGoPathTraversalEntry()
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy entry without curation fields must stay valid: %v", err)
	}
	if strings.Contains(legacy.ToPromptHint().FormatCompressed(), "category:") {
		t.Fatalf("legacy hint must not render curation lines")
	}

	curated := legacy
	curated.Category = "security"
	curated.RootCause = "user-controlled path is joined without containment check"
	curated.FixExample = "clean path, then verify strings.HasPrefix(resolved, baseDir+separator)"
	if err := curated.Validate(); err != nil {
		t.Fatalf("curated entry Validate() unexpected error: %v", err)
	}
	formatted := curated.ToPromptHint().FormatCompressed()
	for _, want := range []string{"category: security", "root-cause: user-controlled", "fix: clean path"} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("curated hint missing %q:\n%s", want, formatted)
		}
	}
	if tokens := EstimateTokens(formatted); tokens > MaxEntryPromptTokens {
		t.Fatalf("curated hint tokens = %d > max %d", tokens, MaxEntryPromptTokens)
	}
	if !strings.Contains(curated.EmbeddingText(), "security") ||
		!strings.Contains(curated.EmbeddingText(), "containment check") {
		t.Fatalf("embedding text must include category and root cause")
	}

	partial := legacy
	partial.Category = "security"
	if err := partial.Validate(); err == nil {
		t.Fatalf("partial curation (category only) must be rejected")
	}
	freeText := curated
	freeText.Category = "performance"
	if err := freeText.Validate(); err == nil {
		t.Fatalf("free-text category outside taxonomy must be rejected")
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

func TestLoadProductionDirAcceptsUTF8BOM(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	valid := testOnlyGoPathTraversalEntry()
	raw, err := json.MarshalIndent(valid, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	bomPrefixed := append([]byte{0xEF, 0xBB, 0xBF}, raw...)
	if err := os.WriteFile(filepath.Join(prodDir, "pb-test-go-path-traversal-bom.json"), bomPrefixed, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, skips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	if len(skips) != 0 {
		t.Fatalf("expected 0 skips for BOM-prefixed valid entry, got %+v", skips)
	}
	if len(loaded) != 1 || loaded[0].ID != valid.ID {
		t.Fatalf("loaded = %+v, want [%s]", loaded, valid.ID)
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

	// 4. Cap at 5 entries AND <= 750 tokens max.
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

	// Enabled + valid custom bounds are accepted; out-of-range values fall back to defaults.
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

	// Out-of-range values for MAX_ENTRIES and MAX_TOKENS fall back to defaults
	// (5 and 750), not clamped to 1.
	for _, raw := range []string{"0", "-1", "6", "999"} {
		badEntriesCfg := ConfigFromEnv(func(k string) string {
			if k == "VERIFORGE_BUGBANK_MAX_ENTRIES" {
				return raw
			}
			return ""
		})
		if badEntriesCfg.MaxEntries != MaxInjectedEntries {
			t.Fatalf("VERIFORGE_BUGBANK_MAX_ENTRIES=%q: got MaxEntries=%d, want default %d", raw, badEntriesCfg.MaxEntries, MaxInjectedEntries)
		}
	}
	for _, raw := range []string{"0", "-1", "751", "999"} {
		badTokensCfg := ConfigFromEnv(func(k string) string {
			if k == "VERIFORGE_BUGBANK_MAX_TOKENS" {
				return raw
			}
			return ""
		})
		if badTokensCfg.MaxTokens != MaxInjectedTokens {
			t.Fatalf("VERIFORGE_BUGBANK_MAX_TOKENS=%q: got MaxTokens=%d, want default %d", raw, badTokensCfg.MaxTokens, MaxInjectedTokens)
		}
	}
}

func TestContainsMeasurementMarkerDigitBoundary(t *testing.T) {
	heldOutCases := []string{
		"#51",
		"#52",
		"#53",
		"veriforge#52",
		"#51-fix",
		"PR #53.",
		"pr-51",
		"pr#52",
		"pr 53",
		"pb-meas-pr51",
	}
	for _, marker := range heldOutCases {
		e := testOnlyGoPathTraversalEntry()
		e.ID = "pb-test-marker-check"
		e.Provenance = &Provenance{
			Source: "test-only-synthetic",
			Note:   marker,
		}
		if !e.IsMeasurementOrHeldOut() {
			t.Errorf("Note=%q: IsMeasurementOrHeldOut() = false, want true", marker)
		}
		if err := e.Validate(); err == nil {
			t.Errorf("Note=%q: Validate() = nil, want error", marker)
		}
	}

	// ID itself carrying held-out marker must also be rejected.
	idEntry := testOnlyGoPathTraversalEntry()
	idEntry.ID = "pb-meas-pr51"
	if !idEntry.IsMeasurementOrHeldOut() || idEntry.Validate() == nil {
		t.Fatalf("ID=%q should be rejected as held-out", idEntry.ID)
	}

	unrelatedCases := []struct {
		id   string
		note string
	}{
		{id: "pb-test-pr-510", note: "#510"},
		{id: "pb-test-pr-521", note: "#521"},
		{id: "pb-test-pr-539", note: "#539"},
		{id: "pb-test-pr-520", note: "pr-520"},
		{id: "pb-test-pr-510-hash", note: "pr#510"},
		{id: "pb-test-pr-530", note: "pr 530"},
		{id: "pb-test-veriforge-510", note: "veriforge#510"},
		{id: "pb-test-expr-51", note: "expr-51"},
	}
	for _, tc := range unrelatedCases {
		e := testOnlyGoPathTraversalEntry()
		e.ID = tc.id
		e.Provenance = &Provenance{
			Source: tc.note,
			Note:   "related to " + tc.note,
			Tags:   []string{tc.note},
		}
		if e.IsMeasurementOrHeldOut() {
			t.Errorf("id=%q note=%q: IsMeasurementOrHeldOut() = true, want false", tc.id, tc.note)
		}
		if err := e.Validate(); err != nil {
			t.Errorf("id=%q note=%q: Validate() unexpected error: %v", tc.id, tc.note, err)
		}
	}
}

func TestRetrieverRecomputesZeroCachedEmbedding(t *testing.T) {
	entry := testOnlyGoPathTraversalEntry()
	entry.Embedding = make([]float32, EmbeddingDim)

	if err := entry.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error for 384-dim zero embedding: %v", err)
	}

	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{entry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	if r.EntryCount() != 1 {
		t.Fatalf("EntryCount() = %d, want 1", r.EntryCount())
	}

	res := r.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`,
	}})
	if len(res.Entries) != 1 || res.Entries[0].ID != entry.ID {
		t.Fatalf("expected entry %q to match after recomputing zero embedding, got %+v", entry.ID, res.Entries)
	}
}

func TestRetrieverDedupeNormalizesClassWhitespaceAndCase(t *testing.T) {
	emb := NewHashedNGramEmbedder()

	dup1 := testOnlyGoPathTraversalEntry()
	dup1.ID = "pb-test-go-traversal-ws"
	dup1.Class = "path  \t traversal"

	dup2 := testOnlyGoPathTraversalEntry()
	dup2.ID = "pb-test-go-traversal-title"
	dup2.Class = "Path Traversal"
	dup2.Example = "filepath.Join(root, userInput)"

	distinct := testOnlyGoUncheckedErrEntry()
	distinct.ID = "pb-test-go-unchecked-err"
	distinct.Class = "unchecked-error"

	r := NewRetriever(emb, []Entry{dup1, dup2, distinct}, 0.10, MaxInjectedEntries, MaxInjectedTokens)
	res := r.Retrieve([]QueryItem{{
		Path: "pkg/serve.go",
		Content: `func handle(w http.ResponseWriter, r *http.Request, baseDir string) {
	target := filepath.Join(baseDir, r.URL.Query().Get("file"))
	data, _ := os.ReadFile(target)
	_ = json.Unmarshal(data, &cfg)
	_ = outFile.Close()
}`,
	}})

	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries (1 deduped path traversal + 1 unchecked-error), got %d: %+v", len(res.Entries), res.Entries)
	}
	seenTraversal := 0
	seenUnchecked := 0
	for _, got := range res.Entries {
		switch strings.ToLower(collapseWhitespace(got.Class)) {
		case "path traversal":
			seenTraversal++
		case "unchecked-error":
			seenUnchecked++
		default:
			t.Fatalf("unexpected class %q", got.Class)
		}
	}
	if seenTraversal != 1 || seenUnchecked != 1 {
		t.Fatalf("unexpected class counts: path traversal=%d unchecked-error=%d (%+v)", seenTraversal, seenUnchecked, res.Entries)
	}
}

func TestLongFileAndLongDiffTailCoverage(t *testing.T) {
	makeFillerGoFile := func(totalLines, vulnLine int) string {
		var b strings.Builder
		b.WriteString("package filler\n\n")
		lineNo := 3
		fnIdx := 0
		for lineNo <= totalLines {
			if vulnLine > 0 && lineNo >= vulnLine && lineNo < vulnLine+6 {
				b.WriteString("func serveRequestedArtifact(w http.ResponseWriter, r *http.Request, baseDir string) {\n")
				b.WriteString("\treqPath := r.URL.Query().Get(\"file\")\n")
				b.WriteString("\ttarget := filepath.Join(baseDir, reqPath)\n")
				b.WriteString("\tdata, err := os.ReadFile(target)\n")
				b.WriteString("\tif err == nil { _, _ = w.Write(data) }\n")
				b.WriteString("}\n")
				lineNo += 6
				vulnLine = -1
				continue
			}
			b.WriteString(fmt.Sprintf("func helperStep%d(x int) int {\n", fnIdx))
			b.WriteString("\tacc := x + 1\n")
			b.WriteString("\tfor i := 0; i < 3; i++ { acc += i }\n")
			b.WriteString("\treturn acc\n")
			b.WriteString("}\n")
			lineNo += 5
			fnIdx++
		}
		return b.String()
	}

	// Preserve exact 40-line / 10-overlap windowing up to 1930 lines.
	exactLines := make([]string, 1930)
	for i := range exactLines {
		exactLines[i] = fmt.Sprintf("var line%d = %d", i+1, i+1)
	}
	stdChunks := SplitContentChunks(strings.Join(exactLines, "\n"))
	if len(stdChunks) != maxChunksPerItem {
		t.Fatalf("1930-line file produced %d chunks, want %d", len(stdChunks), maxChunksPerItem)
	}
	if !strings.Contains(stdChunks[0], "var line1 = 1") || !strings.Contains(stdChunks[0], "var line40 = 40") {
		t.Fatalf("first chunk does not match 40-line window: %q", stdChunks[0])
	}
	if !strings.Contains(stdChunks[1], "var line31 = 31") {
		t.Fatalf("second chunk missing 10-line overlap at line 31: %q", stdChunks[1])
	}
	if !strings.Contains(stdChunks[len(stdChunks)-1], "var line1930 = 1930") {
		t.Fatalf("last chunk missing line 1930")
	}

	// Boundary 1931 lines must not panic and must include the final line.
	boundaryLines := append(exactLines, "// TAIL_BOUNDARY_SENTINEL")
	boundaryChunks := SplitContentChunks(strings.Join(boundaryLines, "\n"))
	if len(boundaryChunks) == 0 || len(boundaryChunks) > maxChunksPerItem {
		t.Fatalf("1931-line file chunk count = %d, want 1..%d", len(boundaryChunks), maxChunksPerItem)
	}
	if !strings.Contains(boundaryChunks[len(boundaryChunks)-1], "TAIL_BOUNDARY_SENTINEL") {
		t.Fatalf("1931-line file lost tail sentinel")
	}

	// >2100 lines (2500+ lines) with vulnerability past line 1930 (around line 2100).
	entry := testOnlyGoPathTraversalEntry()
	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{entry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)

	longFile2500 := makeFillerGoFile(2550, 2100)
	res2500 := r.Retrieve([]QueryItem{{Path: "pkg/long_service.go", Content: longFile2500}})
	if len(res2500.Entries) != 1 || res2500.Entries[0].ID != entry.ID {
		t.Fatalf("2550-line file with vuln at line 2100 got %+v, want [%s]", res2500.Entries, entry.ID)
	}

	// >7050 lines triggers maxAdaptiveWindowLines (120) and still hits tail.
	longFile7500 := makeFillerGoFile(7500, 7480)
	chunks7500 := SplitContentChunks(longFile7500)
	if len(chunks7500) != maxChunksPerItem {
		t.Fatalf("7500-line file produced %d chunks, want %d", len(chunks7500), maxChunksPerItem)
	}
	res7500 := r.Retrieve([]QueryItem{{Path: "pkg/huge_service.go", Content: longFile7500}})
	if len(res7500.Entries) != 1 || res7500.Entries[0].ID != entry.ID {
		t.Fatalf("7500-line file with vuln at tail got %+v, want [%s]", res7500.Entries, entry.ID)
	}

	// Long unified diff (>64 hunks) evenly distributes and keeps first and last hunk.
	var diffBuf strings.Builder
	diffBuf.WriteString("diff --git a/many.go b/many.go\n--- a/many.go\n+++ b/many.go\n")
	for i := 0; i < 80; i++ {
		startLine := i*20 + 1
		diffBuf.WriteString(fmt.Sprintf("@@ -%d,2 +%d,3 @@ func h%d() {\n", startLine, startLine, i))
		diffBuf.WriteString(" \tbase := 1\n")
		if i == 79 {
			diffBuf.WriteString("+\ttarget := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)\n")
		} else {
			diffBuf.WriteString(fmt.Sprintf("+\tv%d := base + %d\n", i, i))
		}
	}
	diffChunks := SplitContentChunks(diffBuf.String())
	if len(diffChunks) != maxChunksPerItem {
		t.Fatalf("80-hunk diff produced %d chunks, want %d", len(diffChunks), maxChunksPerItem)
	}
	if !strings.Contains(diffChunks[0], "func h0()") {
		t.Fatalf("first hunk missing from sampled diff chunks: %q", diffChunks[0])
	}
	if !strings.Contains(diffChunks[len(diffChunks)-1], "func h79()") {
		t.Fatalf("last hunk missing from sampled diff chunks: %q", diffChunks[len(diffChunks)-1])
	}
	resDiff := r.Retrieve([]QueryItem{{Path: "pkg/many.go", Content: diffBuf.String()}})
	if len(resDiff.Entries) != 1 || resDiff.Entries[0].ID != entry.ID {
		t.Fatalf("80-hunk diff tail vuln got %+v, want [%s]", resDiff.Entries, entry.ID)
	}
}

func TestSplitContentChunksEmbeddedPatchDoesNotHideSource(t *testing.T) {
	sourceWithEmbeddedPatch := `package handler

import (
	"net/http"
	"os"
	"path/filepath"
)

func serveArtifact(w http.ResponseWriter, r *http.Request, baseDir string) {
	target := filepath.Join(baseDir, r.URL.Query().Get("file"))
	data, err := os.ReadFile(target)
	if err != nil {
		http.Error(w, "missing", http.StatusNotFound)
		return
	}
	_, _ = w.Write(data)
}

const embeddedPatchFixture = ` + "`" + `diff --git a/safe.go b/safe.go
--- a/safe.go
+++ b/safe.go
@@ -1,2 +1,2 @@
-old := computeFibonacci(1)
+new := computeFibonacci(2)
` + "`" + `
`

	// ContentKindAuto must treat this as source code, NOT a unified diff.
	autoChunks := SplitContentChunks(sourceWithEmbeddedPatch)
	if len(autoChunks) == 0 {
		t.Fatal("SplitContentChunks returned no chunks")
	}
	if !strings.Contains(autoChunks[0], "serveArtifact") || !strings.Contains(autoChunks[0], "filepath.Join") {
		t.Fatalf("source code before embedded patch was discarded: %q", autoChunks[0])
	}

	// Explicit ContentKindSource also preserves the full source.
	srcChunks := SplitContentChunksWithKind(sourceWithEmbeddedPatch, ContentKindSource)
	if len(srcChunks) != len(autoChunks) || srcChunks[0] != autoChunks[0] {
		t.Fatalf("ContentKindSource chunks differ from ContentKindAuto for source with embedded patch")
	}

	entry := testOnlyGoPathTraversalEntry()
	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{entry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)

	for _, kind := range []ContentKind{ContentKindAuto, ContentKindSource} {
		res := r.Retrieve([]QueryItem{{
			Path:    "pkg/handler.go",
			Content: sourceWithEmbeddedPatch,
			Kind:    kind,
		}})
		if len(res.Entries) != 1 || res.Entries[0].ID != entry.ID {
			t.Fatalf("kind=%q: expected entry %q, got %+v", kind, entry.ID, res.Entries)
		}
	}

	// ContentKindSource forces line windows even when content starts with diff-like lines.
	diffLike := `diff --git a/serve.go b/serve.go
--- a/serve.go
+++ b/serve.go
@@ -10,4 +10,5 @@ func serve() {
-	oldRemovedCall := filepath.Join(baseDir, reqPath)
+	safe := computeFibonacci(n)
 	return safe
`
	forcedSource := SplitContentChunksWithKind(diffLike, ContentKindSource)
	if len(forcedSource) != 1 || !strings.Contains(forcedSource[0], "diff --git") || !strings.Contains(forcedSource[0], "oldRemovedCall") {
		t.Fatalf("ContentKindSource should preserve raw lines including diff headers and '-' lines: %+v", forcedSource)
	}

	// Real unified diffs under ContentKindAuto and ContentKindDiff skip deletions
	// and ignore non-hunk @@ lines, while preserving hunks whose body contains
	// deleted "-- " ("--- ") or added "++ " ("+++ ") lines.
	realDiff := `diff --git a/serve.go b/serve.go
index 1234567..89abcdef 100644
--- a/serve.go
+++ b/serve.go
@@ -10,4 +10,6 @@ func serve() {
-	oldRemovedCall := filepath.Join(baseDir, reqPath)
--- deleted comment
+	note := "@@ not a hunk header"
+++ added comment
+	safe := computeFibonacci(n)
 	return safe
`
	for _, kind := range []ContentKind{ContentKindAuto, ContentKindDiff} {
		diffChunks := SplitContentChunksWithKind(realDiff, kind)
		if len(diffChunks) != 1 {
			t.Fatalf("kind=%q: len(chunks) = %d, want 1", kind, len(diffChunks))
		}
		if strings.Contains(diffChunks[0], "oldRemovedCall") || strings.Contains(diffChunks[0], "deleted comment") {
			t.Fatalf("kind=%q: deleted line leaked into chunk: %q", kind, diffChunks[0])
		}
		if !strings.Contains(diffChunks[0], "computeFibonacci") || !strings.Contains(diffChunks[0], "@@ not a hunk header") || !strings.Contains(diffChunks[0], "++ added comment") {
			t.Fatalf("kind=%q: expected added lines in chunk: %q", kind, diffChunks[0])
		}
	}
}

func TestHashedNGramEmbedderBitExactDeterminism(t *testing.T) {
	emb := NewHashedNGramEmbedder()
	inputs := []string{
		"kxbav jcfuy qaentl kiye",
		"target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target) // alpha beta gamma delta",
	}
	for _, input := range inputs {
		baseline := emb.Embed(input)
		if isZeroVector(baseline) {
			t.Fatalf("input %q produced unexpected zero vector", input)
		}
		for iter := 0; iter < 200; iter++ {
			got := emb.Embed(input)
			if len(got) != len(baseline) {
				t.Fatalf("input %q iter %d: len=%d, want %d", input, iter, len(got), len(baseline))
			}
			for i := range baseline {
				if math.Float32bits(got[i]) != math.Float32bits(baseline[i]) {
					t.Fatalf("input %q iter %d index %d: non-deterministic bits 0x%08x (%v) != 0x%08x (%v)",
						input, iter, i, math.Float32bits(got[i]), got[i], math.Float32bits(baseline[i]), baseline[i])
				}
			}
		}
	}
}

func TestPromptWhitespaceControlSeparatorsRejectedAndCollapsed(t *testing.T) {
	blankValues := []string{
		"\x1c",
		"\x1d",
		"\x1e",
		"\x1f",
		" \x1c\t\x1f ",
	}
	setters := []struct {
		name string
		set  func(*Entry, string)
	}{
		{name: "class", set: func(e *Entry, v string) { e.Class = v }},
		{name: "trigger", set: func(e *Entry, v string) { e.Trigger = v }},
		{name: "guard_missing", set: func(e *Entry, v string) { e.GuardMissing = v }},
		{name: "example", set: func(e *Entry, v string) { e.Example = v }},
		{name: "trap", set: func(e *Entry, v string) { e.Trap = v }},
	}

	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var invalidEntries []Entry
	fileIdx := 0
	for _, setter := range setters {
		for _, val := range blankValues {
			e := testOnlyGoPathTraversalEntry()
			e.ID = fmt.Sprintf("pb-test-ws-%s-%d", strings.ReplaceAll(setter.name, "_", "-"), fileIdx)
			setter.set(&e, val)

			if err := e.Validate(); err == nil {
				t.Fatalf("field %s=%q: Validate() = nil, want error", setter.name, val)
			}

			b, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(prodDir, fmt.Sprintf("invalid-%02d.json", fileIdx)), b, 0o600); err != nil {
				t.Fatal(err)
			}
			invalidEntries = append(invalidEntries, e)
			fileIdx++
		}
	}

	loaded, skips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("LoadProductionDir loaded %d separator-only entries, want 0", len(loaded))
	}
	if len(skips) != len(invalidEntries) {
		t.Fatalf("LoadProductionDir skips = %d, want %d", len(skips), len(invalidEntries))
	}

	r := NewRetriever(NewHashedNGramEmbedder(), invalidEntries, 0.01, MaxInjectedEntries, MaxInjectedTokens)
	if r.EntryCount() != 0 {
		t.Fatalf("NewRetriever EntryCount() = %d, want 0 for separator-only entries", r.EntryCount())
	}

	// Embedded ASCII control separators (U+001C..U+001F) collapse to ASCII space in ToPromptHint().
	embedded := testOnlyGoPathTraversalEntry()
	embedded.Class = "foo\x1cbar"
	embedded.Trigger = "alpha\x1dbeta"
	embedded.GuardMissing = "gamma\x1edelta"
	embedded.Example = "eps\x1fzeta"
	embedded.Trap = "one\x1c\x1d\x1e\x1ftwo"
	if err := embedded.Validate(); err != nil {
		t.Fatalf("embedded separators entry Validate() unexpected error: %v", err)
	}
	hint := embedded.ToPromptHint()
	if hint.Class != "foo bar" ||
		hint.Trigger != "alpha beta" ||
		hint.GuardMissing != "gamma delta" ||
		hint.Example != "eps zeta" ||
		hint.Trap != "one two" {
		t.Fatalf("ToPromptHint() did not collapse embedded separators: %+v", hint)
	}
	formatted := hint.FormatCompressed()
	for _, sep := range []string{"\x1c", "\x1d", "\x1e", "\x1f"} {
		if strings.Contains(formatted, sep) {
			t.Fatalf("FormatCompressed() leaked raw separator %q: %q", sep, formatted)
		}
	}

	// Dedupe uses normalized hint class so embedded control separators match space-separated class.
	dupSep := testOnlyGoPathTraversalEntry()
	dupSep.ID = "pb-test-go-traversal-sep"
	dupSep.Class = "path\x1ctraversal"
	dupSpace := testOnlyGoPathTraversalEntry()
	dupSpace.ID = "pb-test-go-traversal-space"
	dupSpace.Class = "Path Traversal"
	dupSpace.Example = "filepath.Join(root, userInput)"

	rDedupe := NewRetriever(NewHashedNGramEmbedder(), []Entry{dupSep, dupSpace}, 0.10, MaxInjectedEntries, MaxInjectedTokens)
	resDedupe := rDedupe.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`,
	}})
	if len(resDedupe.Entries) != 1 {
		t.Fatalf("expected 1 deduplicated entry across control-separator and space classes, got %d: %+v", len(resDedupe.Entries), resDedupe.Entries)
	}
	if resDedupe.Entries[0].Class != "path traversal" && resDedupe.Entries[0].Class != "Path Traversal" {
		t.Fatalf("unexpected normalized class %q", resDedupe.Entries[0].Class)
	}
}

func TestLanguageFromPathStripsOnlyGeneratedChunkSuffix(t *testing.T) {
	cases := []struct {
		path     string
		wantLang string
		wantOK   bool
	}{
		{path: "src/#chunk-tools/main.go", wantLang: "Go", wantOK: true},
		{path: "src/#chunk0-seg0-L1-50/main.go", wantLang: "Go", wantOK: true},
		{path: "pkg/files.go#chunk0-seg0-L1-50", wantLang: "Go", wantOK: true},
		{path: "pkg/files.go-dup2#chunk0-seg0-L1-50", wantLang: "Go", wantOK: true},
		{path: "pkg/files.ts#chunk1-seg2-L10-90", wantLang: "TypeScript", wantOK: true},
	}
	for _, tc := range cases {
		lang, ok := LanguageFromPath(tc.path)
		if lang != tc.wantLang || ok != tc.wantOK {
			t.Errorf("LanguageFromPath(%q) = (%q, %v), want (%q, %v)", tc.path, lang, ok, tc.wantLang, tc.wantOK)
		}
	}

	goEntry := testOnlyGoPathTraversalEntry()
	tsEntry := testOnlyTSXSSSchemeEntry()
	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{goEntry, tsEntry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)

	goContent := `target := filepath.Join(baseDir, r.URL.Query().Get("file")); os.ReadFile(target)`
	for _, p := range []string{
		"src/#chunk-tools/main.go",
		"src/#chunk0-seg0-L1-50/main.go",
		"pkg/files.go#chunk0-seg0-L1-50",
		"pkg/files.go-dup2#chunk0-seg0-L1-50",
	} {
		res := r.Retrieve([]QueryItem{{Path: p, Content: goContent}})
		if len(res.Entries) != 1 || res.Entries[0].ID != goEntry.ID {
			t.Fatalf("Retrieve(%q) = %+v, want [%s]", p, res.Entries, goEntry.ID)
		}
	}

	tsContent := "const link = `<a href=\"${userUrl}\">open</a>`; window.location.assign(userUrl);"
	resTS := r.Retrieve([]QueryItem{{Path: "pkg/files.ts#chunk1-seg2-L10-90", Content: tsContent}})
	if len(resTS.Entries) != 1 || resTS.Entries[0].ID != tsEntry.ID {
		t.Fatalf("Retrieve(pkg/files.ts#chunk1-seg2-L10-90) = %+v, want [%s]", resTS.Entries, tsEntry.ID)
	}
}

func TestSplitUnifiedDiffLargeHunkWindowingAndCaps(t *testing.T) {
	// 1. Raw unified diff hunk with 70 ten-token comment lines followed by a Go
	// path-traversal pattern at the end (>512 tokens total before the pattern).
	var rawHunk strings.Builder
	rawHunk.WriteString("@@ -1,1 +1,77 @@ func serveArtifact(w http.ResponseWriter, r *http.Request, baseDir string) {\n")
	for i := 1; i <= 70; i++ {
		rawHunk.WriteString(fmt.Sprintf("+// comment%02d alpha beta gamma delta epsilon zeta eta theta iota\n", i))
	}
	rawHunk.WriteString("-\toldRemovedPathTraversal := filepath.Join(removedBase, removedReq)\n")
	rawHunk.WriteString("\\ No newline at end of file\n")
	rawHunk.WriteString("+\treqPath := r.URL.Query().Get(\"file\")\n")
	rawHunk.WriteString("+\ttarget := filepath.Join(baseDir, reqPath)\n")
	rawHunk.WriteString("+\tdata, err := os.ReadFile(target)\n")
	rawHunk.WriteString("+\tif err != nil { http.Error(w, \"missing\", 404); return }\n")
	rawHunk.WriteString("+\t_, _ = w.Write(data)\n")

	chunks := SplitContentChunks(rawHunk.String())
	if len(chunks) < 3 {
		t.Fatalf("large raw hunk produced %d chunks, want >= 3 bounded overlapping windows", len(chunks))
	}
	// Verify hunk header context is preserved at the start.
	if !strings.Contains(chunks[0], "func serveArtifact(") {
		t.Fatalf("first window missing hunk header context: %q", chunks[0])
	}
	// Verify overlapping windows (10-line overlap between window 0 and window 1)
	// and bounded window line counts (<= chunkWindowLines).
	if !strings.Contains(chunks[0], "comment35") || !strings.Contains(chunks[1], "comment35") {
		t.Fatalf("expected overlap around comment35 between first two windows")
	}
	for i, ch := range chunks {
		lineCount := len(strings.Split(ch, "\n"))
		if lineCount > chunkWindowLines {
			t.Fatalf("window %d has %d lines, exceeds chunkWindowLines (%d)", i, lineCount, chunkWindowLines)
		}
		if strings.Contains(ch, "oldRemovedPathTraversal") {
			t.Fatalf("deleted line leaked into large hunk window %d: %q", i, ch)
		}
		if strings.Contains(ch, "No newline at end of file") {
			t.Fatalf("no-newline marker leaked into large hunk window %d: %q", i, ch)
		}
	}
	if !strings.Contains(chunks[len(chunks)-1], "os.ReadFile(target)") {
		t.Fatalf("final window missing tail pattern: %q", chunks[len(chunks)-1])
	}

	entry := testOnlyGoPathTraversalEntry()
	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{entry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	res := r.Retrieve([]QueryItem{{
		Path:    "pkg/serve.go",
		Content: rawHunk.String(),
	}})
	if len(res.Entries) != 1 || res.Entries[0].ID != entry.ID {
		t.Fatalf("Retrieve on large raw hunk got %+v, want [%s]", res.Entries, entry.ID)
	}

	// 2. Deletion filtering inside a large hunk: a deleted path-traversal line
	// inside a large safe hunk must not match.
	var deletedOnlyLargeHunk strings.Builder
	deletedOnlyLargeHunk.WriteString("@@ -1,5 +1,70 @@ func safeCompute() {\n")
	for i := 1; i <= 65; i++ {
		deletedOnlyLargeHunk.WriteString(fmt.Sprintf("+\tsum += %d\n", i))
	}
	deletedOnlyLargeHunk.WriteString("-\ttarget := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)\n")
	deletedOnlyLargeHunk.WriteString("+\treturn sum\n")

	delChunks := SplitContentChunks(deletedOnlyLargeHunk.String())
	if len(delChunks) < 2 {
		t.Fatalf("large safe hunk produced %d chunks, want >= 2", len(delChunks))
	}
	for i, ch := range delChunks {
		if strings.Contains(ch, "filepath.Join") || strings.Contains(ch, "os.ReadFile") {
			t.Fatalf("deleted line leaked into window %d: %q", i, ch)
		}
	}
	resDel := r.Retrieve([]QueryItem{{
		Path:    "pkg/safe.go",
		Content: deletedOnlyLargeHunk.String(),
	}})
	if len(resDel.Entries) != 0 {
		t.Fatalf("deleted-only large hunk matched unexpectedly: %+v", resDel.Entries)
	}

	// 3. Multiple large hunks still obey <= maxChunksPerItem total chunks while
	// preserving first and last hunk coverage.
	var multiLarge strings.Builder
	multiLarge.WriteString("diff --git a/multi.go b/multi.go\n--- a/multi.go\n+++ b/multi.go\n")
	for h := 0; h < 20; h++ {
		start := h*200 + 1
		multiLarge.WriteString(fmt.Sprintf("@@ -%d,2 +%d,120 @@ func largeHunk%d() {\n", start, start, h))
		for l := 0; l < 118; l++ {
			multiLarge.WriteString(fmt.Sprintf("+\tv%d_%d := %d\n", h, l, l))
		}
		if h == 19 {
			multiLarge.WriteString("+\treqPath := r.URL.Query().Get(\"file\")\n")
			multiLarge.WriteString("+\ttarget := filepath.Join(baseDir, reqPath); os.ReadFile(target)\n")
		} else {
			multiLarge.WriteString("+\t_ = v0_0\n")
		}
	}
	multiChunks := SplitContentChunks(multiLarge.String())
	if len(multiChunks) != maxChunksPerItem {
		t.Fatalf("20 large hunks produced %d chunks, want %d", len(multiChunks), maxChunksPerItem)
	}
	if !strings.Contains(multiChunks[0], "func largeHunk0()") {
		t.Fatalf("first large hunk missing from sampled chunks: %q", multiChunks[0])
	}
	if !strings.Contains(multiChunks[len(multiChunks)-1], "os.ReadFile(target)") {
		t.Fatalf("last large hunk tail missing from sampled chunks: %q", multiChunks[len(multiChunks)-1])
	}
	for i, ch := range multiChunks {
		if lineCount := len(strings.Split(ch, "\n")); lineCount > chunkWindowLines {
			t.Fatalf("multi-hunk chunk %d has %d lines, exceeds chunkWindowLines (%d)", i, lineCount, chunkWindowLines)
		}
	}

	// 4. Very large single hunk (> maxStandardChunkLines) evenly samples up to
	// maxChunksPerItem bounded windows and covers both head and tail.
	var hugeHunk strings.Builder
	hugeHunk.WriteString("@@ -1,1 +1,2205 @@ func hugeSingleHunk() {\n")
	for l := 1; l <= 2200; l++ {
		hugeHunk.WriteString(fmt.Sprintf("+\tlineVar%d := %d\n", l, l))
	}
	hugeHunk.WriteString("+\treqPath := r.URL.Query().Get(\"file\")\n")
	hugeHunk.WriteString("+\ttarget := filepath.Join(baseDir, reqPath)\n")
	hugeHunk.WriteString("+\t_, _ = os.ReadFile(target)\n")

	hugeChunks := SplitContentChunks(hugeHunk.String())
	if len(hugeChunks) != maxChunksPerItem {
		t.Fatalf("huge single hunk produced %d chunks, want %d", len(hugeChunks), maxChunksPerItem)
	}
	if !strings.Contains(hugeChunks[0], "func hugeSingleHunk()") {
		t.Fatalf("huge hunk first window missing header: %q", hugeChunks[0])
	}
	if !strings.Contains(hugeChunks[len(hugeChunks)-1], "os.ReadFile(target)") {
		t.Fatalf("huge hunk last window missing tail pattern: %q", hugeChunks[len(hugeChunks)-1])
	}
	for i, ch := range hugeChunks {
		if lineCount := len(strings.Split(ch, "\n")); lineCount > chunkWindowLines {
			t.Fatalf("huge hunk window %d has %d lines, exceeds chunkWindowLines (%d)", i, lineCount, chunkWindowLines)
		}
	}
}

func TestLanguageFromPathMarkdownAndUnknown(t *testing.T) {
	cases := []struct {
		path     string
		wantLang string
		wantOK   bool
	}{
		{path: "docs/configuration.md", wantLang: "Markdown", wantOK: true},
		{path: "README.MD", wantLang: "Markdown", wantOK: true},
		{path: "docs/guide.markdown", wantLang: "Markdown", wantOK: true},
		{path: "docs/Guide.MARKDOWN", wantLang: "Markdown", wantOK: true},
		{path: "docs/configuration.md#chunk0-seg0-L1-50", wantLang: "Markdown", wantOK: true},
		{path: "docs/configuration.markdown-dup2#chunk1-seg0-L10-80", wantLang: "Markdown", wantOK: true},
		{path: "docs/#chunk-notes/setup.md", wantLang: "Markdown", wantOK: true},
		{path: "styles/app.css", wantLang: "CSS", wantOK: true},
		{path: "APP.CSS", wantLang: "CSS", wantOK: true},
		{path: "styles/Theme.Css", wantLang: "CSS", wantOK: true},
		{path: "styles/app.css#chunk0-seg0-L1-50", wantLang: "CSS", wantOK: true},
		{path: "styles/app.css-dup2#chunk1-seg0-L10-80", wantLang: "CSS", wantOK: true},
		{path: "styles/#chunk-tokens/app.css", wantLang: "CSS", wantOK: true},
		{path: "styles/app.scss", wantLang: "", wantOK: false},
		{path: "styles/app.less", wantLang: "", wantOK: false},
		{path: "styles/app.css.bak", wantLang: "", wantOK: false},
		{path: "docs/notes.txt", wantLang: "", wantOK: false},
		{path: "docker-compose.staging.yml", wantLang: "YAML", wantOK: true},
		{path: "compose.yaml", wantLang: "YAML", wantOK: true},
		{path: "sdk/js/encore402.mjs", wantLang: "JavaScript", wantOK: true},
		{path: "apps/demo/landing-motion.js", wantLang: "JavaScript", wantOK: true},
		{path: "web/Widget.jsx", wantLang: "JavaScript", wantOK: true},
		{path: "scripts/build.cjs", wantLang: "JavaScript", wantOK: true},
		{path: "src/app.ts", wantLang: "TypeScript", wantOK: true},
		{path: "src/App.tsx", wantLang: "TypeScript", wantOK: true},
		{path: "src/mod.mts", wantLang: "TypeScript", wantOK: true},
		{path: "src/mod.cts", wantLang: "TypeScript", wantOK: true},
		{path: "contracts/bug-bank-entry.schema.json", wantLang: "", wantOK: false},
		{path: "docs/noext", wantLang: "", wantOK: false},
	}
	for _, tc := range cases {
		lang, ok := LanguageFromPath(tc.path)
		if lang != tc.wantLang || ok != tc.wantOK {
			t.Errorf("LanguageFromPath(%q) = (%q, %v), want (%q, %v)", tc.path, lang, ok, tc.wantLang, tc.wantOK)
		}
	}
}

func TestEmbeddedSeedEntriesValidAndNoProvenanceInPrompt(t *testing.T) {
	seeds, err := SeedEntries()
	if err != nil {
		t.Fatalf("SeedEntries() failed: %v", err)
	}
	const wantTotalSeeds = 8142
	if len(seeds) != wantTotalSeeds {
		t.Fatalf("len(SeedEntries()) = %d, want %d", len(seeds), wantTotalSeeds)
	}

	wantCommentIDs := map[string]string{
		"pb-md-webhook-tenant-identity":    "4905682096",
		"pb-md-tls-proxy-external-network": "4905682101",
	}
	wantLines := map[string]string{
		"pb-md-webhook-tenant-identity":    "docs/configuration.md:32",
		"pb-md-tls-proxy-external-network": "docs/configuration.md:36",
	}
	wantLangCounts := map[string]int{
		"Markdown":   2,
		"JavaScript": 166,
		"TypeScript": 2333,
		"Python":     1563,
		"Go":         2615,
		"Rust":       1459,
		"TOML":       1,
		"YAML":       3,
	}
	gotLangCounts := make(map[string]int, len(wantLangCounts))
	curatedCount := 0
	seenIDs := make(map[string]bool, len(seeds))

	for _, entry := range seeds {
		if seenIDs[entry.ID] {
			t.Fatalf("duplicate seed ID %q", entry.ID)
		}
		seenIDs[entry.ID] = true
		gotLangCounts[entry.Language]++
		if entry.Category != "" {
			curatedCount++
			if !Categories[entry.Category] || entry.RootCause == "" || entry.FixExample == "" {
				t.Errorf("%s: curated entry must carry taxonomy category, root_cause, and fix_example", entry.ID)
			}
		}

		if entry.Version != EntryVersion {
			t.Errorf("%s: Version = %d, want %d", entry.ID, entry.Version, EntryVersion)
		}
		if entry.Bank != BankProduction {
			t.Errorf("%s: Bank = %q, want %q", entry.ID, entry.Bank, BankProduction)
		}
		if err := entry.Validate(); err != nil {
			t.Errorf("%s: Validate() failed: %v", entry.ID, err)
		}

		// Verify offline provenance on every embedded seed entry.
		if entry.Provenance == nil {
			t.Fatalf("%s: Provenance is nil", entry.ID)
		}
		if entry.Provenance.Source == "" {
			t.Errorf("%s: Provenance.Source is empty", entry.ID)
		}
		if entry.Provenance.Repository == "" {
			t.Errorf("%s: Provenance.Repository is empty", entry.ID)
		}
		if (entry.Provenance.PRNumber == nil || *entry.Provenance.PRNumber < 1) && entry.Provenance.CommitSHA == "" {
			t.Errorf("%s: Provenance needs PRNumber >= 1 or a CommitSHA, got PRNumber=%v CommitSHA=%q", entry.ID, entry.Provenance.PRNumber, entry.Provenance.CommitSHA)
		}
		if entry.Provenance.HeldOut {
			t.Errorf("%s: Provenance.HeldOut = true, want false", entry.ID)
		}
		if entry.Provenance.Note == "" {
			t.Errorf("%s: Provenance.Note is empty", entry.ID)
		}

		wantComment, isMarkdownSeed := wantCommentIDs[entry.ID]
		if isMarkdownSeed {
			if entry.Language != "Markdown" {
				t.Errorf("%s: Language = %q, want Markdown", entry.ID, entry.Language)
			}
			if entry.Provenance.Repository != "sieralabs/veriforge" {
				t.Errorf("%s: Provenance.Repository = %q, want sieralabs/veriforge", entry.ID, entry.Provenance.Repository)
			}
			if entry.Provenance.CommitSHA != "5fc5722344e3d8c58014dacfcc9c71b9d1aef7ee" {
				t.Errorf("%s: Provenance.CommitSHA = %q", entry.ID, entry.Provenance.CommitSHA)
			}
			if entry.Provenance.PRNumber == nil || *entry.Provenance.PRNumber != 58 {
				t.Errorf("%s: Provenance.PRNumber = %v, want 58", entry.ID, entry.Provenance.PRNumber)
			}
			if !strings.Contains(entry.Provenance.Note, wantComment) {
				t.Errorf("%s: Provenance.Note %q missing comment ID %s", entry.ID, entry.Provenance.Note, wantComment)
			}
			if !strings.Contains(entry.Provenance.Note, wantLines[entry.ID]) {
				t.Errorf("%s: Provenance.Note %q missing %s", entry.ID, entry.Provenance.Note, wantLines[entry.ID])
			}
		} else {
			if entry.Provenance.Source != "public-github-pr-review-comment" && entry.Provenance.Source != "veriforge-bug-report" {
				t.Errorf("%s: Provenance.Source = %q, want public-github-pr-review-comment or veriforge-bug-report", entry.ID, entry.Provenance.Source)
			}
			if entry.Provenance.AdjudicatedBy == "" {
				t.Errorf("%s: Provenance.AdjudicatedBy is empty", entry.ID)
			}
			if entry.Provenance.AdjudicatedAt == nil {
				t.Errorf("%s: Provenance.AdjudicatedAt is nil", entry.ID)
			}
			hasPublicTag := false
			hasLangTag := false
			wantLangTag := strings.ToLower(entry.Language)
			for _, tag := range entry.Provenance.Tags {
				if tag == "public-pr-review" || tag == "bug-report" {
					hasPublicTag = true
				}
				if tag == wantLangTag {
					hasLangTag = true
				}
			}
			if !hasPublicTag || !hasLangTag {
				t.Errorf("%s: Provenance.Tags = %v, want tags public-pr-review or bug-report and %q", entry.ID, entry.Provenance.Tags, wantLangTag)
			}
		}

		// Prompt hint and embedding text MUST NOT contain provenance, comment ID, PR marker, or entry ID.
		hint := entry.ToPromptHint()
		formatted := hint.FormatCompressed()
		tokens := EstimateTokens(formatted)
		t.Logf("seed %s (%s): estimated_tokens=%d\n%s", entry.ID, entry.Language, tokens, formatted)
		if tokens > MaxEntryPromptTokens {
			t.Errorf("%s: estimated tokens = %d > max %d", entry.ID, tokens, MaxEntryPromptTokens)
		}
		secrets := []string{
			entry.ID,
			entry.Provenance.Source,
			entry.Provenance.Repository,
			entry.Provenance.CommitSHA,
			entry.Provenance.AdjudicatedBy,
			"pr_number",
		}
		if isMarkdownSeed {
			secrets = append(secrets, wantComment, "docs/configuration.md", "PR #58")
		}
		for _, secret := range secrets {
			if secret == "" {
				continue
			}
			if strings.Contains(formatted, secret) {
				t.Errorf("%s: provenance marker %q leaked into FormatCompressed():\n%s", entry.ID, secret, formatted)
			}
			if strings.Contains(entry.EmbeddingText(), secret) {
				t.Errorf("%s: provenance marker %q leaked into EmbeddingText()", entry.ID, secret)
			}
		}
	}
	for id := range wantCommentIDs {
		if !seenIDs[id] {
			t.Fatalf("missing expected Markdown seed ID %q in seen seed IDs", id)
		}
	}
	if len(gotLangCounts) != len(wantLangCounts) {
		t.Fatalf("seed language counts = %v, want %v", gotLangCounts, wantLangCounts)
	}
	for lang, wantCount := range wantLangCounts {
		if gotLangCounts[lang] != wantCount {
			t.Errorf("seed language %q count = %d, want %d", lang, gotLangCounts[lang], wantCount)
		}
	}
	// Every embedded seed entry is curated after the legacy backfill pass.
	if curatedCount != 8142 {
		t.Errorf("curated seed count = %d, want 8142", curatedCount)
	}
}

func TestLoadSeedEntriesFromFSFailsLoudlyOnBrokenSeed(t *testing.T) {
	validJSON, err := embeddedSeedFS.ReadFile("seed/pb-md-webhook-tenant-identity.json")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		files fstest.MapFS
	}{
		{
			name: "malformed json",
			files: fstest.MapFS{
				"seed/broken.json": {Data: []byte(`{"version": 1,`)},
			},
		},
		{
			name: "unknown field",
			files: fstest.MapFS{
				"seed/unknown.json": {Data: []byte(`{"version":1,"id":"pb-md-x","bank":"production","language":"Markdown","class":"c","trigger":"t","guard_missing":"g","example":"e","trap":"x","extra":1}`)},
			},
		},
		{
			name: "held-out seed rejected",
			files: fstest.MapFS{
				"seed/heldout.json": {Data: []byte(`{"version":1,"id":"pb-md-held","bank":"production","language":"Markdown","class":"c","trigger":"t","guard_missing":"g","example":"e","trap":"x","provenance":{"held_out":true}}`)},
			},
		},
		{
			name: "duplicate id across seed files",
			files: fstest.MapFS{
				"seed/a.json": {Data: validJSON},
				"seed/b.json": {Data: validJSON},
			},
		},
		{
			name: "oversized seed",
			files: fstest.MapFS{
				"seed/oversized.json": {Data: bytes.Repeat([]byte(" "), maxEntryFileBytes+1)},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadSeedEntriesFromFS(tc.files, "seed"); err == nil {
				t.Fatalf("loadSeedEntriesFromFS(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestEmbeddedSeedMarkdownRetrievalMatchesAndRejectsWeakDiffs(t *testing.T) {
	seeds, err := SeedEntries()
	if err != nil {
		t.Fatalf("SeedEntries() failed: %v", err)
	}
	emb := NewHashedNGramEmbedder()
	retriever := NewRetriever(emb, seeds, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	if retriever.EntryCount() != len(seeds) {
		t.Fatalf("EntryCount() = %d, want %d", retriever.EntryCount(), len(seeds))
	}

	// 1. Realistic Markdown diff about webhook secret/allowlist/tenant docs missing identity requirement.
	webhookDocsDiff := `diff --git a/docs/configuration.md b/docs/configuration.md
--- a/docs/configuration.md
+++ b/docs/configuration.md
@@ -28,6 +28,11 @@
+Webhooks need both settings and ingress:
+add ` + "`VERIFORGE_GITHUB_WEBHOOK_SECRET`" + `,
+` + "`VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`" + `, and
+` + "`VERIFORGE_GITHUB_WEBHOOK_TENANT`" + ` to the platform environment in the
+Compose override (setting them in ` + "`staging.env`" + ` alone does not pass them
+into the container) and route ` + "`POST /v1/webhooks/github`" + ` to the webhook handler.
`
	resWebhook := retriever.Retrieve([]QueryItem{{
		Path:    "docs/configuration.md",
		Content: webhookDocsDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resWebhook.Entries) == 0 || resWebhook.Entries[0].ID != "pb-md-webhook-tenant-identity" {
		t.Fatalf("webhook Markdown diff got %+v, want top entry pb-md-webhook-tenant-identity", resWebhook.Entries)
	}
	if resWebhook.Entries[0].Similarity < DefaultMinSimilarity {
		t.Fatalf("webhook diff similarity = %.4f < %.2f", resWebhook.Entries[0].Similarity, DefaultMinSimilarity)
	}
	t.Logf("webhook Markdown diff top match: id=%s similarity=%.4f", resWebhook.Entries[0].ID, resWebhook.Entries[0].Similarity)

	// 2. Realistic Markdown diff about TLS reverse proxy on internal network publishing webhook port.
	proxyDocsDiff := `diff --git a/docs/deployment.md b/docs/deployment.md
--- a/docs/deployment.md
+++ b/docs/deployment.md
@@ -12,4 +12,9 @@
+Place a TLS reverse proxy on ` + "`platform_net`" + ` (an internal Docker network)
+so it reaches the platform container on port 8080, route webhook requests
+to it, and publish only the reverse proxy port on the host while the
+platform publishes no port and stays on internal networks.
`
	resProxy := retriever.Retrieve([]QueryItem{{
		Path:    "docs/deployment.md",
		Content: proxyDocsDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resProxy.Entries) == 0 || resProxy.Entries[0].ID != "pb-md-tls-proxy-external-network" {
		t.Fatalf("proxy Markdown diff got %+v, want top entry pb-md-tls-proxy-external-network", resProxy.Entries)
	}
	if resProxy.Entries[0].Similarity < DefaultMinSimilarity {
		t.Fatalf("proxy diff similarity = %.4f < %.2f", resProxy.Entries[0].Similarity, DefaultMinSimilarity)
	}
	t.Logf("proxy Markdown diff top match: id=%s similarity=%.4f", resProxy.Entries[0].ID, resProxy.Entries[0].Similarity)

	// 3. Weak/unrelated Markdown diffs (changelog/release notes) inject NOTHING.
	changelogDiff := `diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,3 +1,11 @@
+## v0.4.2 - 2026-12-16
+
+- Added dark mode contrast tweaks for navigation tabs and keyboard focus rings.
+- Updated dependency lockfiles and refreshed contributor guidelines.
+- Fixed pagination alignment on narrow mobile screens in the activity list.
`
	resChangelog := retriever.Retrieve([]QueryItem{{
		Path:    "CHANGELOG.md",
		Content: changelogDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resChangelog.Entries) != 0 {
		t.Fatalf("unrelated changelog Markdown diff unexpectedly injected entries: %+v", resChangelog.Entries)
	}
	// Log raw cosine similarities against Markdown seeds for reporting honesty.
	changelogChunks := SplitContentChunksWithKind(changelogDiff, ContentKindDiff)
	if len(changelogChunks) == 0 {
		t.Fatalf("SplitContentChunksWithKind returned 0 chunks for changelog diff")
	}
	changelogVec := emb.Embed(changelogChunks[0])
	for _, s := range seeds {
		if s.Language != "Markdown" {
			continue
		}
		sim := CosineSimilarity(changelogVec, emb.Embed(s.EmbeddingText()))
		t.Logf("weak changelog diff vs %s: similarity=%.4f", s.ID, sim)
		if sim >= DefaultMinSimilarity {
			t.Fatalf("weak changelog diff similarity %.4f >= %.2f for %s", sim, DefaultMinSimilarity, s.ID)
		}
	}
}

func TestMergeEntriesRejectsMeasurementHeldOutAndMarkdownHeldOut(t *testing.T) {
	seeds, err := SeedEntries()
	if err != nil {
		t.Fatalf("SeedEntries() failed: %v", err)
	}

	pr51, pr52, pr53 := 51, 52, 53
	makeBad := func(id, lang, bank, purpose string, prov *Provenance) Entry {
		return Entry{
			Version:      EntryVersion,
			ID:           id,
			Bank:         bank,
			Purpose:      purpose,
			Language:     lang,
			Class:        "forbidden-sentinel",
			Trigger:      "forbiddenSentinelTrigger pattern in docs or code",
			GuardMissing: "forbiddenSentinelGuard missing check",
			Example:      "forbiddenSentinelExample()",
			Trap:         "Skip safe paths",
			Provenance:   prov,
		}
	}

	cases := []struct {
		name  string
		entry Entry
	}{
		{name: "measurement bank", entry: makeBad("pb-bad-meas-bank", "Go", "measurement", "", nil)},
		{name: "held-out bank", entry: makeBad("pb-bad-heldout-bank", "Go", "held-out", "", nil)},
		{name: "eval purpose", entry: makeBad("pb-bad-eval-purpose", "Go", BankProduction, "eval-fixture-intentionally-buggy", nil)},
		{name: "vb prefix", entry: makeBad("vb-bad-prefix", "Go", BankProduction, "", nil)},
		{name: "provenance held_out true", entry: makeBad("pb-bad-heldout-flag", "Go", BankProduction, "", &Provenance{HeldOut: true})},
		{name: "provenance pr 51", entry: makeBad("pb-bad-pr51", "Go", BankProduction, "", &Provenance{PRNumber: &pr51})},
		{name: "provenance pr 52", entry: makeBad("pb-bad-pr52", "Go", BankProduction, "", &Provenance{PRNumber: &pr52})},
		{name: "provenance pr 53", entry: makeBad("pb-bad-pr53", "Go", BankProduction, "", &Provenance{PRNumber: &pr53})},
		{name: "markdown held-out flag", entry: makeBad("pb-md-bad-heldout", "Markdown", BankProduction, "", &Provenance{HeldOut: true})},
		{name: "markdown pr 52 note", entry: makeBad("pb-md-bad-pr52", "Markdown", BankProduction, "", &Provenance{Note: "held-out from PR #52"})},
		{name: "markdown measurement tag", entry: makeBad("pb-md-bad-meas", "Markdown", BankProduction, "", &Provenance{Tags: []string{"measurement"}})},
		{name: "css measurement bank", entry: makeBad("pb-css-bad-meas-bank", "CSS", "measurement", "", nil)},
		{name: "css held-out flag", entry: makeBad("pb-css-bad-heldout", "CSS", BankProduction, "", &Provenance{HeldOut: true})},
		{name: "css pr 51", entry: makeBad("pb-css-bad-pr51", "CSS", BankProduction, "", &Provenance{PRNumber: &pr51})},
		{name: "css pr 52 note", entry: makeBad("pb-css-bad-pr52", "CSS", BankProduction, "", &Provenance{Note: "held-out from PR #52"})},
		{name: "css measurement tag", entry: makeBad("pb-css-bad-meas", "CSS", BankProduction, "", &Provenance{Tags: []string{"measurement"}})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.entry.Validate(); err == nil {
				t.Fatalf("Validate() succeeded for %s, want error", tc.name)
			}
			merged := MergeEntries([]Entry{tc.entry}, seeds)
			if len(merged) != len(seeds) {
				t.Fatalf("MergeEntries kept forbidden entry %q: len=%d, want %d", tc.entry.ID, len(merged), len(seeds))
			}
			r := NewRetriever(NewHashedNGramEmbedder(), append([]Entry{tc.entry}, seeds...), 0.01, MaxInjectedEntries, MaxInjectedTokens)
			if r.EntryCount() != len(seeds) {
				t.Fatalf("NewRetriever indexed forbidden entry %q: count=%d, want %d", tc.entry.ID, r.EntryCount(), len(seeds))
			}
		})
	}
}

func TestMergeEntriesOnDiskWinsOnIDCollision(t *testing.T) {
	seeds, err := SeedEntries()
	if err != nil {
		t.Fatalf("SeedEntries() failed: %v", err)
	}

	override := Entry{
		Version:      EntryVersion,
		ID:           "pb-md-webhook-tenant-identity",
		Bank:         BankProduction,
		Language:     "Markdown",
		Class:        "custom-on-disk-webhook-override",
		Trigger:      "Custom override webhook setup docs mentioning secret allowlist tenant",
		GuardMissing: "Custom operator override guard for webhook tenant identity",
		Example:      "Custom override VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
		Trap:         "Skip when custom override requirement is already documented",
	}

	merged := MergeEntries([]Entry{override}, seeds)
	if len(merged) != len(seeds) {
		t.Fatalf("len(merged) = %d, want %d (deduplicated)", len(merged), len(seeds))
	}

	r := NewRetriever(NewHashedNGramEmbedder(), merged, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	if r.EntryCount() != len(seeds) {
		t.Fatalf("EntryCount() = %d, want %d", r.EntryCount(), len(seeds))
	}

	res := r.Retrieve([]QueryItem{{
		Path:    "docs/configuration.md",
		Content: "Custom override webhook setup docs: VERIFORGE_GITHUB_WEBHOOK_SECRET ALLOWED_REPOSITORIES WEBHOOK_TENANT",
	}})
	if len(res.Entries) != 1 {
		t.Fatalf("expected 1 match for overridden ID, got %+v", res.Entries)
	}
	if res.Entries[0].ID != override.ID || res.Entries[0].Class != override.Class {
		t.Fatalf("expected on-disk override class %q, got %+v", override.Class, res.Entries[0])
	}
}

func TestCSSProductionEntryValidationAndRetrieval(t *testing.T) {
	prNum := 92
	cssEntry := Entry{
		Version:      EntryVersion,
		ID:           "pb-css-focus-outline-suppressed",
		Bank:         BankProduction,
		Language:     "CSS",
		Class:        "css-focus-outline-suppressed",
		Trigger:      "Selector sets outline: none on :focus without :focus-visible outline or box-shadow",
		GuardMissing: "Keep visible :focus-visible outline, outline-offset, or box-shadow focus ring",
		Example:      ".nav-link:focus, button:focus { outline: none; }",
		Trap:         "Skip when :focus:not(:focus-visible) hides mouse rings while :focus-visible keeps outline",
		Provenance: &Provenance{
			Source:     "adjudicated-missed-finding-review",
			Repository: "veriforgeai/veriforge",
			PRNumber:   &prNum,
			Note:       "CSS keyboard focus ring regression",
			HeldOut:    false,
		},
	}
	if err := cssEntry.Validate(); err != nil {
		t.Fatalf("valid CSS entry failed Validate(): %v", err)
	}
	formatted := cssEntry.ToPromptHint().FormatCompressed()
	if tokens := EstimateTokens(formatted); tokens > MaxEntryPromptTokens {
		t.Fatalf("CSS entry tokens = %d > max %d", tokens, MaxEntryPromptTokens)
	}
	for _, secret := range []string{cssEntry.ID, cssEntry.Provenance.Source, cssEntry.Provenance.Repository, cssEntry.Provenance.Note} {
		if strings.Contains(formatted, secret) {
			t.Fatalf("provenance/id %q leaked into FormatCompressed(): %s", secret, formatted)
		}
		if strings.Contains(cssEntry.EmbeddingText(), secret) {
			t.Fatalf("provenance/id %q leaked into EmbeddingText()", secret)
		}
	}

	for _, badLang := range []string{"css", "Css", "SCSS"} {
		bad := cssEntry
		bad.Language = badLang
		if err := bad.Validate(); err == nil {
			t.Fatalf("Validate() succeeded for invalid CSS language casing %q, want error", badLang)
		}
	}

	goEntry := Entry{
		Version:      EntryVersion,
		ID:           "pb-go-path-traversal",
		Bank:         BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "filepath.Join with untrusted request path passed directly to os.ReadFile",
		GuardMissing: "Verify filepath.Rel containment under base directory before os.ReadFile",
		Example:      "data, err := os.ReadFile(filepath.Join(baseDir, reqPath))",
		Trap:         "Skip when path is already validated against baseDir with filepath.Rel",
	}

	emb := NewHashedNGramEmbedder()
	retriever := NewRetriever(emb, []Entry{cssEntry, goEntry}, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	if retriever.EntryCount() != 2 {
		t.Fatalf("EntryCount() = %d, want 2", retriever.EntryCount())
	}

	// 1. Realistic matching CSS diff clears DefaultMinSimilarity honestly.
	matchingCSSDiff := `diff --git a/apps/dashboard/src/styles/theme.css b/apps/dashboard/src/styles/theme.css
--- a/apps/dashboard/src/styles/theme.css
+++ b/apps/dashboard/src/styles/theme.css
@@ -18,4 +18,9 @@
+.nav-link:focus,
+button:focus {
+  outline: none;
+  border-color: transparent;
+}
`
	for _, path := range []string{
		"apps/dashboard/src/styles/theme.css",
		"apps/dashboard/src/styles/theme.css#chunk0-seg0-L1-50",
	} {
		res := retriever.Retrieve([]QueryItem{{
			Path:    path,
			Content: matchingCSSDiff,
			Kind:    ContentKindDiff,
		}})
		if len(res.Entries) != 1 || res.Entries[0].ID != cssEntry.ID {
			t.Fatalf("Retrieve(%q) = %+v, want [%s]", path, res.Entries, cssEntry.ID)
		}
		if res.Entries[0].Language != "CSS" {
			t.Fatalf("Retrieve(%q) language = %q, want CSS", path, res.Entries[0].Language)
		}
		if res.Entries[0].Similarity < DefaultMinSimilarity {
			t.Fatalf("Retrieve(%q) similarity = %.4f < %.2f", path, res.Entries[0].Similarity, DefaultMinSimilarity)
		}
		t.Logf("CSS match (%s): similarity=%.4f", path, res.Entries[0].Similarity)
	}

	// 2. Language isolation: verbatim CSS text in a .go diff must NOT inject the CSS hint,
	//    and Go text in a .css diff must NOT inject the Go hint.
	goWithCSSDiff := `diff --git a/pkg/ui/styles.go b/pkg/ui/styles.go
--- a/pkg/ui/styles.go
+++ b/pkg/ui/styles.go
@@ -1,3 +1,5 @@
+const rawCSS = ".nav-link:focus, button:focus { outline: none; }"
`
	resGoWithCSS := retriever.Retrieve([]QueryItem{{
		Path:    "pkg/ui/styles.go",
		Content: goWithCSSDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resGoWithCSS.Entries) != 0 {
		t.Fatalf("CSS hint leaked into Go diff: %+v", resGoWithCSS.Entries)
	}

	cssWithGoText := `diff --git a/apps/dashboard/src/styles/theme.css b/apps/dashboard/src/styles/theme.css
--- a/apps/dashboard/src/styles/theme.css
+++ b/apps/dashboard/src/styles/theme.css
@@ -1,3 +1,5 @@
+/* filepath.Join(baseDir, reqPath) os.ReadFile filepath.Rel */
`
	resCSSWithGo := retriever.Retrieve([]QueryItem{{
		Path:    "apps/dashboard/src/styles/theme.css",
		Content: cssWithGoText,
		Kind:    ContentKindDiff,
	}})
	if len(resCSSWithGo.Entries) != 0 {
		t.Fatalf("Go hint leaked into CSS diff: %+v", resCSSWithGo.Entries)
	}

	// 3. Weak/unrelated CSS layout diff injects nothing.
	unrelatedCSSDiff := `diff --git a/apps/dashboard/src/styles/layout.css b/apps/dashboard/src/styles/layout.css
--- a/apps/dashboard/src/styles/layout.css
+++ b/apps/dashboard/src/styles/layout.css
@@ -4,3 +4,11 @@
+.dashboard-grid {
+  display: grid;
+  grid-template-columns: repeat(3, 1fr);
+  gap: 1.5rem;
+  padding: 24px;
+  background-color: #0b0d12;
+  border-radius: 12px;
+}
`
	resUnrelated := retriever.Retrieve([]QueryItem{{
		Path:    "apps/dashboard/src/styles/layout.css",
		Content: unrelatedCSSDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resUnrelated.Entries) != 0 {
		t.Fatalf("unrelated CSS diff unexpectedly injected entries: %+v", resUnrelated.Entries)
	}
	unrelatedChunks := SplitContentChunksWithKind(unrelatedCSSDiff, ContentKindDiff)
	if len(unrelatedChunks) == 0 {
		t.Fatal("expected at least 1 chunk for unrelated CSS diff")
	}
	if sim := CosineSimilarity(emb.Embed(unrelatedChunks[0]), emb.Embed(cssEntry.EmbeddingText())); sim >= DefaultMinSimilarity {
		t.Fatalf("unrelated CSS diff raw similarity = %.4f >= %.2f", sim, DefaultMinSimilarity)
	}

	// 4. Unified diff that only deletes outline: none and adds unrelated spacing does not match deleted lines.
	deletionOnlyCSSDiff := `diff --git a/apps/dashboard/src/styles/theme.css b/apps/dashboard/src/styles/theme.css
--- a/apps/dashboard/src/styles/theme.css
+++ b/apps/dashboard/src/styles/theme.css
@@ -18,6 +18,5 @@
-.nav-link:focus,
-button:focus {
-  outline: none;
-}
+.card-shell {
+  padding: 16px;
+  margin-bottom: 12px;
+}
`
	resDeletion := retriever.Retrieve([]QueryItem{{
		Path:    "apps/dashboard/src/styles/theme.css",
		Content: deletionOnlyCSSDiff,
		Kind:    ContentKindDiff,
	}})
	if len(resDeletion.Entries) != 0 {
		t.Fatalf("deletion-only CSS diff unexpectedly injected entries: %+v", resDeletion.Entries)
	}
}

func TestRetrieverCSSMultiHintDistinctClassesAndSameClassDedupe(t *testing.T) {
	emb := NewHashedNGramEmbedder()
	entries := []Entry{
		{
			Version:      EntryVersion,
			ID:           "pb-css-focus-indicator",
			Bank:         BankProduction,
			Language:     "CSS",
			Class:        "focus-indicator-removed",
			Trigger:      ":focus-visible { outline: none; | Keep a focus indicator that card shadows cannot replace.",
			GuardMissing: "Check or guard flagged as absent: Keep a visible focus indicator.",
			Example:      "Flagged at apps/dashboard/src/styles/base.css:57: :focus-visible { outline: none;",
			Trap:         "Do not flag when a visible keyboard focus ring is preserved.",
		},
		{
			Version:      EntryVersion,
			ID:           "pb-css-hidden-override",
			Bank:         BankProduction,
			Language:     "CSS",
			Class:        "hidden-attribute-overridden",
			Trigger:      ".ghost-button { display: inline-flex; | Preserve the hidden attribute when setting display.",
			GuardMissing: "Check or guard flagged as absent: Add explicit [hidden] display: none rule.",
			Example:      "Flagged at apps/dashboard/src/styles/components.css:107: .ghost-button { display: inline-flex;",
			Trap:         "Do not flag when an explicit [hidden] rule overrides display.",
		},
		{
			Version:      EntryVersion,
			ID:           "pb-css-contrast-nav",
			Bank:         BankProduction,
			Language:     "CSS",
			Class:        "insufficient-contrast",
			Trigger:      ".vf-nav-group-label { color: var(--text-tertiary); | Increase contrast for navigation text.",
			GuardMissing: "Check or guard flagged as absent: Ensure 4.5:1 contrast for body text.",
			Example:      "Flagged at apps/dashboard/src/styles/shell.css:122: .vf-nav-group-label { color: var(--text-tertiary);",
			Trap:         "Do not flag when foreground and background colors meet WCAG AA contrast.",
		},
		{
			Version:      EntryVersion,
			ID:           "pb-css-contrast-tokens",
			Bank:         BankProduction,
			Language:     "CSS",
			Class:        "insufficient-contrast",
			Trigger:      "--vf-primary: var(--cta-bg); | Preserve contrast for legacy selected controls.",
			GuardMissing: "Check or guard flagged as absent: Preserve contrasting foreground on primary tokens.",
			Example:      "Flagged at apps/dashboard/src/styles/tokens.css:142: --vf-primary: var(--cta-bg);",
			Trap:         "Do not flag when selected controls maintain contrasting text colors.",
		},
	}

	retriever := NewRetriever(emb, entries, DefaultMinSimilarity, MaxInjectedEntries, MaxInjectedTokens)
	res := retriever.Retrieve([]QueryItem{
		{
			Path: "apps/dashboard/src/styles/base.css",
			Content: "diff --git a/apps/dashboard/src/styles/base.css b/apps/dashboard/src/styles/base.css\n" +
				"--- a/apps/dashboard/src/styles/base.css\n" +
				"+++ b/apps/dashboard/src/styles/base.css\n" +
				"@@ -50,0 +51,5 @@\n" +
				"+:focus-visible {\n" +
				"+  outline: none;\n" +
				"+  box-shadow: 0 0 0 2px var(--focus-ring);\n" +
				"+}\n",
			Kind: ContentKindDiff,
		},
		{
			Path: "apps/dashboard/src/styles/components.css",
			Content: "diff --git a/apps/dashboard/src/styles/components.css b/apps/dashboard/src/styles/components.css\n" +
				"--- a/apps/dashboard/src/styles/components.css\n" +
				"+++ b/apps/dashboard/src/styles/components.css\n" +
				"@@ -100,0 +101,6 @@\n" +
				"+.vf-btn,\n" +
				"+.ghost-button {\n" +
				"+  display: inline-flex;\n" +
				"+  align-items: center;\n" +
				"+}\n",
			Kind: ContentKindDiff,
		},
		{
			Path: "apps/dashboard/src/styles/shell.css",
			Content: "diff --git a/apps/dashboard/src/styles/shell.css b/apps/dashboard/src/styles/shell.css\n" +
				"--- a/apps/dashboard/src/styles/shell.css\n" +
				"+++ b/apps/dashboard/src/styles/shell.css\n" +
				"@@ -114,0 +115,6 @@\n" +
				"+.vf-nav-group-label {\n" +
				"+  font-size: 0.6875rem;\n" +
				"+  color: var(--text-tertiary);\n" +
				"+}\n",
			Kind: ContentKindDiff,
		},
		{
			Path: "apps/dashboard/src/styles/tokens.css",
			Content: "diff --git a/apps/dashboard/src/styles/tokens.css b/apps/dashboard/src/styles/tokens.css\n" +
				"--- a/apps/dashboard/src/styles/tokens.css\n" +
				"+++ b/apps/dashboard/src/styles/tokens.css\n" +
				"@@ -136,0 +137,4 @@\n" +
				"+  --vf-accent-border: var(--accent-border);\n" +
				"+  --vf-primary: var(--cta-bg);\n",
			Kind: ContentKindDiff,
		},
	})

	if len(res.Entries) != 3 {
		t.Fatalf("expected 3 deduplicated CSS hints across 3 distinct classes, got %d: %+v", len(res.Entries), res.Entries)
	}
	seen := make(map[string]int)
	for _, h := range res.Entries {
		seen[h.Hint.Class]++
	}
	for _, cls := range []string{"focus-indicator-removed", "hidden-attribute-overridden", "insufficient-contrast"} {
		if seen[cls] != 1 {
			t.Fatalf("class %q count = %d, want 1 (all classes=%v)", cls, seen[cls], seen)
		}
	}
}

func TestRetrieveSecurityCrossLanguageAndFindingHintCaps(t *testing.T) {
	emb := NewHashedNGramEmbedder()
	makeSec := func(id, cls, trigger string) Entry {
		return Entry{
			Version:      EntryVersion,
			ID:           id,
			Bank:         BankProduction,
			Language:     "Go",
			Category:     "security",
			Class:        cls,
			Trigger:      trigger,
			GuardMissing: "parameterized query or auth capability check",
			RootCause:    "untrusted user input reaches security-sensitive sink",
			Example:      trigger,
			FixExample:   "validate capability and parameterize query",
			Trap:         "do not flag prepared statements with strict capability checks",
		}
	}
	entries := []Entry{
		makeSec("pb-sec-sql-01", "sql-injection-concat", "wpdb query DELETE FROM table WHERE id = POST id"),
		makeSec("pb-sec-xss-02", "reflected-xss-echo", "echo GET message without esc_html output escaping"),
		makeSec("pb-sec-auth-03", "missing-capability-check", "wp_ajax handler update_option without current_user_can"),
		makeSec("pb-sec-cmd-04", "command-injection-shell", "shell_exec POST cmd without escapeshellarg"),
		makeSec("pb-sec-lfi-05", "path-traversal-include", "include GET file without realpath containment"),
		makeSec("pb-sec-deser-06", "unsafe-unserialize", "unserialize POST payload without allowed_classes false"),
		{
			Version:      EntryVersion,
			ID:           "vb-heldout-sql-99",
			Bank:         "measurement",
			Language:     "Go",
			Category:     "security",
			Class:        "heldout-sql",
			Trigger:      "wpdb query DELETE FROM table WHERE id = POST id",
			GuardMissing: "prepare",
			RootCause:    "held-out measurement entry",
			Example:      "wpdb query POST id",
			FixExample:   "prepare",
			Trap:         "never inject",
			Provenance:   &Provenance{HeldOut: true},
		},
	}

	retriever := NewRetriever(emb, entries, 0.15, MaxInjectedEntries, MaxInjectedTokens)

	// PHP file is not in LanguageFromPath, so cross-language security retrieval supplies hints.
	res := retriever.RetrieveSecurityCrossLanguage([]QueryItem{{
		Path:    "plugin.php",
		Content: "<?php $wpdb->query(\"DELETE FROM table WHERE id = \" . $_POST['id']); echo $_GET['message']; shell_exec($_POST['cmd']); include $_GET['file']; unserialize($_POST['payload']); update_option('k', $_POST['v']);",
		Kind:    ContentKindSource,
	}}, 10)
	if len(res.Entries) == 0 {
		t.Fatal("expected cross-language security hints for PHP bundle")
	}
	if len(res.Entries) > MaxInjectedEntries {
		t.Fatalf("expected at most %d hints, got %d", MaxInjectedEntries, len(res.Entries))
	}
	for _, e := range res.Entries {
		if strings.HasPrefix(e.ID, "vb-") {
			t.Fatalf("held-out/measurement entry leaked into security retrieval: %s", e.ID)
		}
	}

	// Per-finding matching respects hard cap of 5 and excludes held-out entries.
	matched := retriever.MatchHintsForFinding("plugin.php", "security", "wpdb query DELETE FROM table WHERE id = POST id", 10)
	if len(matched) == 0 {
		t.Fatal("expected finding hint match for SQLi snippet")
	}
	if len(matched) > MaxInjectedEntries {
		t.Fatalf("expected <= %d hints per finding, got %d", MaxInjectedEntries, len(matched))
	}
	if matched[0].ID != "pb-sec-sql-01" {
		t.Fatalf("expected top match pb-sec-sql-01, got %s", matched[0].ID)
	}
}
