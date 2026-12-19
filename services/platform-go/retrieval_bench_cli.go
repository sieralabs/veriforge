package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

type retrievalBenchTrap struct {
	ID       string
	Language string
	Path     string
	Content  string
}

var heldOutCleanTraps = []retrievalBenchTrap{
	{
		ID:       "trap-clean-go-01",
		Language: "Go",
		Path:     "internal/http/health.go",
		Content: `@@ -1,4 +1,16 @@
+package health
+
+import "net/http"
+
+// ServeHealth responds 200 OK without acquiring application locks or performing I/O.
+func ServeHealth(w http.ResponseWriter, r *http.Request) {
+	if r.Method != http.MethodGet && r.Method != http.MethodHead {
+		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
+		return
+	}
+	w.Header().Set("Content-Type", "application/json")
+	w.WriteHeader(http.StatusOK)
+	_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
+}
`,
	},
	{
		ID:       "trap-clean-py-01",
		Language: "Python",
		Path:     "py-tool/safe_sum.py",
		Content: `@@ -1,3 +1,14 @@
+from decimal import Decimal, InvalidOperation
+
+def parse_non_negative_amount(raw: str) -> Decimal:
+    text = raw.strip()
+    if not text:
+        raise ValueError("amount is empty")
+    try:
+        val = Decimal(text)
+    except InvalidOperation as exc:
+        raise ValueError(f"invalid decimal amount: {raw!r}") from exc
+    if not val.is_finite() or val < 0:
+        raise ValueError("amount must be finite and non-negative")
+    return val
`,
	},
	{
		ID:       "trap-clean-rs-01",
		Language: "Rust",
		Path:     "src/bounds.rs",
		Content: `@@ -1,2 +1,12 @@
+pub fn checked_slice_sum(values: &[u64]) -> Option<u64> {
+    let mut acc: u64 = 0;
+    for &v in values {
+        acc = acc.checked_add(v)?;
+    }
+    Some(acc)
+}
`,
	},
	{
		ID:       "trap-clean-ts-01",
		Language: "TypeScript",
		Path:     "src/format.ts",
		Content: `@@ -1,2 +1,10 @@
+export function escapeHtml(input: string): string {
+  return input
+    .replaceAll('&', '&amp;')
+    .replaceAll('<', '&lt;')
+    .replaceAll('>', '&gt;')
+    .replaceAll('"', '&quot;')
+    .replaceAll("'", '&#39;')
+}
`,
	},
}

type retrievalBenchEntryResult struct {
	ID             string   `json:"id"`
	Language       string   `json:"language"`
	DefectPattern  string   `json:"defect_pattern"`
	Source         string   `json:"source"`
	FallbackReason string   `json:"fallback_reason,omitempty"`
	HintIDs        []string `json:"hint_ids"`
	HintClasses    []string `json:"hint_classes"`
	HintSources    []string `json:"hint_sources"`
	TopSimilarity  float64  `json:"top_similarity"`
	RecallAt5Hit   bool     `json:"recall_at_5_hit"`
	RetrievalMs    float64  `json:"retrieval_ms"`
	ReviewMs       float64  `json:"review_ms,omitempty"`
	ReplayVerdict  string   `json:"replay_verdict,omitempty"`
	MatchedTitle   string   `json:"matched_title,omitempty"`
	FindingsCount  int      `json:"findings_count,omitempty"`
	CitationsDrop  int      `json:"citations_dropped,omitempty"`
}

type retrievalBenchTrapResult struct {
	ID            string  `json:"id"`
	Language      string  `json:"language"`
	Source        string  `json:"source"`
	HintsInjected int     `json:"hints_injected"`
	RetrievalMs   float64 `json:"retrieval_ms"`
	ReviewMs      float64 `json:"review_ms,omitempty"`
	FindingsCount int     `json:"findings_count"`
	Clean         bool    `json:"clean"`
	Error         string  `json:"error,omitempty"`
}

type retrievalBenchConfigReport struct {
	ConfigID          string                      `json:"config_id"`
	Label             string                      `json:"label"`
	Flags             map[string]bool             `json:"flags"`
	TotalHeldOut      int                         `json:"total_held_out"`
	RecallAt5Hits     int                         `json:"recall_at_5_hits"`
	RecallAt5Rate     float64                     `json:"recall_at_5_rate"`
	HintHitCount      int                         `json:"hint_hit_count"`
	HintHitRate       float64                     `json:"hint_hit_rate"`
	AvgTopSimilarity  float64                     `json:"avg_top_similarity"`
	Caught            int                         `json:"caught"`
	Missed            int                         `json:"missed"`
	Errors            int                         `json:"errors"`
	CatchRate         float64                     `json:"catch_rate"`
	CleanTrapsTotal   int                         `json:"clean_traps_total"`
	CleanTrapsClean   int                         `json:"clean_traps_clean"`
	TrapErrors        int                         `json:"trap_errors,omitempty"`
	FalsePositives    int                         `json:"false_positives"`
	FPRate            float64                     `json:"fp_rate"`
	Precision         float64                     `json:"precision"`
	RetrievalP50Ms    float64                     `json:"retrieval_p50_ms"`
	RetrievalP95Ms    float64                     `json:"retrieval_p95_ms"`
	ReviewP50Ms       float64                     `json:"review_p50_ms,omitempty"`
	ReviewP95Ms       float64                     `json:"review_p95_ms,omitempty"`
	TotalListCostUSD  float64                     `json:"total_list_cost_usd"`
	ListCostPerReview float64                     `json:"list_cost_per_review_usd"`
	SourceBreakdown   map[string]int              `json:"source_breakdown"`
	Entries           []retrievalBenchEntryResult `json:"entries"`
	Traps             []retrievalBenchTrapResult  `json:"traps"`
}

type retrievalBenchReport struct {
	GeneratedAt     string                       `json:"generated_at"`
	DatasetDir      string                       `json:"dataset_dir"`
	ProductionCount int                          `json:"production_bank_count"`
	AIMeasured      bool                         `json:"ai_measured"`
	Configs         []retrievalBenchConfigReport `json:"configs"`
}

func runBenchmarkRetrieval(args []string) int {
	flags := flag.NewFlagSet("benchmark-retrieval", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)

	datasetDir := flags.String("dataset", "/root/bank105-heldout12", "held-out measurement dataset directory")
	indexPath := flags.String("index", "/var/lib/veriforge/eval-dataset/bugbank-index/qwen3-embedding-8b.vfidx", "0G VFIDX001 binary index path")
	embedModel := flags.String("embed-model", bugbank.DefaultZeroGEmbedModel, "0G embedding model")
	embedBaseURL := flags.String("embed-base-url", bugbank.DefaultZeroGBaseURL, "0G router base URL")
	apiKeyFile := flags.String("api-key-file", "/root/.config/0g-router/api-key", "mode-600 0G API key file")
	rerankURL := flags.String("rerank-url", "http://127.0.0.1:18192/v1/rerank", "local reranker endpoint URL")
	rerankModel := flags.String("rerank-model", bugbank.DefaultRerankModel, "local reranker model")
	rerankTimeoutMs := flags.Int("rerank-timeout-ms", 45000, "reranker HTTP timeout ms")
	zeroGMTimeoutMs := flags.Int("zerogm-timeout-ms", 25000, "0GM-2.0 recall timeout ms")
	analyzeURL := flags.String("analyze-url", "", "optional AI analyze URL for full end-to-end replay")
	skipAI := flags.Bool("skip-ai", false, "measure retrieval stage only without calling AI analyze")
	outPath := flags.String("out", "retrieval-4config-report.json", "output JSON report path")
	configsFlag := flags.String("configs", "A,B,C,D", "comma-separated subset of configs to run (A,B,C,D)")
	configDRerank := flags.Bool("config-d-rerank", false, "include local reranker inside Config D (default false: evaluate +0GM-2.0 over winning Config B)")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	store, err := eval.NewStore(*datasetDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: open dataset: %v\n", err)
		return 2
	}
	listing, err := store.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: list dataset: %v\n", err)
		return 1
	}
	replaySet, _ := selectReplaySet(listing.Entries, false)
	if len(replaySet) == 0 {
		fmt.Fprintln(os.Stderr, "benchmark-retrieval: no confirmed held-out entries found")
		return 1
	}

	seedEntries, err := bugbank.SeedEntries()
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: load production seed: %v\n", err)
		return 1
	}
	prodDirEntries, _, err := bugbank.LoadProductionDir(bugbank.ProductionDirFromEnv(os.Getenv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: load production dir: %v\n", err)
		return 1
	}
	prodBank := bugbank.MergeEntries(prodDirEntries, seedEntries)

	wantConfigs := make(map[string]bool)
	validConfigIDs := map[string]bool{"A": true, "B": true, "C": true, "D": true}
	for _, c := range strings.Split(*configsFlag, ",") {
		k := strings.ToUpper(strings.TrimSpace(c))
		if k == "" {
			continue
		}
		if !validConfigIDs[k] {
			fmt.Fprintf(os.Stderr, "benchmark-retrieval: unknown config %q (valid: A,B,C,D)\n", k)
			return 2
		}
		wantConfigs[k] = true
	}
	if len(wantConfigs) == 0 {
		fmt.Fprintln(os.Stderr, "benchmark-retrieval: --configs must select at least one of A,B,C,D")
		return 2
	}

	// Load 0G binary index ONLY when an external neural config (B, C, or D) is
	// selected, and verify corpus parity with the production bank so B-D never
	// silently benchmark a smaller subset than Config A.
	var embedIndex *bugbank.EmbeddingIndex
	if wantConfigs["B"] || wantConfigs["C"] || wantConfigs["D"] {
		embedIndex, err = bugbank.LoadEmbeddingIndex(*indexPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "benchmark-retrieval: load 0G index: %v\n", err)
			return 1
		}
		vecMap := embedIndex.VectorMap()
		missing := 0
		for _, entry := range prodBank {
			if _, ok := vecMap[entry.ID]; !ok {
				missing++
			}
		}
		if missing > 0 {
			fmt.Fprintf(os.Stderr, "benchmark-retrieval: 0G index %q covers %d/%d production bank entries (%d missing); rebuild with build-embed-index --incremental=true before comparing A vs B-D\n",
				*indexPath, len(prodBank)-missing, len(prodBank), missing)
			return 1
		}
	}

	type configSpec struct {
		id        string
		label     string
		useZeroG  bool
		useRerank bool
		useZeroGM bool
	}
	dLabel := "+ 0GM-2.0 memory layer (over Config B)"
	if *configDRerank {
		dLabel = "+ 0GM-2.0 memory layer (over Config C)"
	}
	specs := []configSpec{
		{id: "A", label: "Local 384-dim baseline", useZeroG: false, useRerank: false, useZeroGM: false},
		{id: "B", label: "+ 0G qwen3-embedding-8b", useZeroG: true, useRerank: false, useZeroGM: false},
		{id: "C", label: "+ Local Qwen3-Reranker-0.6B", useZeroG: true, useRerank: true, useZeroGM: false},
		{id: "D", label: dLabel, useZeroG: true, useRerank: *configDRerank, useZeroGM: true},
	}

	report := retrievalBenchReport{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		DatasetDir:      *datasetDir,
		ProductionCount: len(prodBank),
		AIMeasured:      !*skipAI && strings.TrimSpace(*analyzeURL) != "",
	}

	for _, spec := range specs {
		if !wantConfigs[spec.id] {
			continue
		}
		fmt.Printf("\n=== Running Config %s: %s ===\n", spec.id, spec.label)

		costGuard := bugbank.NewCostGuard(bugbank.CostGuardConfig{
			MonthlyBudgetUSD: 5.00,
			AlertRatio:       0.80,
		})
		retriever := bugbank.NewRetriever(bugbank.NewHashedNGramEmbedder(), prodBank, bugbank.DefaultMinSimilarity, bugbank.MaxInjectedEntries, bugbank.MaxInjectedTokens)

		if spec.useZeroG {
			client, err := bugbank.NewZeroGEmbeddingClient(bugbank.ZeroGEmbedConfig{
				Enabled:    true,
				BaseURL:    *embedBaseURL,
				Model:      *embedModel,
				APIKeyFile: *apiKeyFile,
				Timeout:    15 * time.Second,
			}, costGuard, nil)
			if err != nil {
				fmt.Fprintf(os.Stderr, "benchmark-retrieval: config %s 0G embed init: %v\n", spec.id, err)
				return 1
			}
			retriever.SetZeroGEmbedding(client, embedIndex, 0.35, 50)
		}
		if spec.useRerank {
			reranker, err := bugbank.NewHTTPReranker(bugbank.RerankConfig{
				Enabled:       true,
				EndpointURL:   *rerankURL,
				Model:         *rerankModel,
				Timeout:       time.Duration(*rerankTimeoutMs) * time.Millisecond,
				MaxCandidates: 50,
				MinScore:      0.05,
			}, nil)
			if err != nil {
				fmt.Fprintf(os.Stderr, "benchmark-retrieval: config %s reranker init: %v\n", spec.id, err)
				return 1
			}
			retriever.SetReranker(reranker, 50, 0.05)
		}
		if spec.useZeroGM {
			zgm, err := bugbank.NewZeroGMClient(bugbank.ZeroGMConfig{
				Enabled:    true,
				BaseURL:    *embedBaseURL,
				Model:      bugbank.DefaultZeroGMModel,
				APIKeyFile: *apiKeyFile,
				Timeout:    time.Duration(*zeroGMTimeoutMs) * time.Millisecond,
				MaxHints:   2,
			}, costGuard, nil)
			if err != nil {
				fmt.Fprintf(os.Stderr, "benchmark-retrieval: config %s 0GM init: %v\n", spec.id, err)
				return 1
			}
			retriever.SetZeroGM(zgm, 2)
		}

		var worker *reviewWorker
		if report.AIMeasured {
			worker = newReviewWorkerFromEnvWithTimeout(nil, strings.TrimSpace(*analyzeURL), 0, 180*time.Second)
			worker.bugBankMu.Lock()
			worker.bugBank = nil // precomputed hints are attached per review so retrieval is billed once
			worker.bugBankCfg = bugbank.Config{}
			worker.bugBankMu.Unlock()
		}

		cfgReport := retrievalBenchConfigReport{
			ConfigID:        spec.id,
			Label:           spec.label,
			Flags:           map[string]bool{"0g_embed": spec.useZeroG, "local_rerank": spec.useRerank, "0gm_memory": spec.useZeroGM},
			TotalHeldOut:    len(replaySet),
			CleanTrapsTotal: len(heldOutCleanTraps),
			SourceBreakdown: make(map[string]int),
		}

		var retrLatencies []float64
		var revLatencies []float64
		var topSimSum float64
		topSimCount := 0

		for idx, entry := range replaySet {
			job := ReviewJob{
				JobID:       "bench-" + spec.id + "-" + entry.ID,
				Repository:  entry.Repository,
				CommitSHA:   entry.CommitSHA,
				Mode:        "review",
				Contents:    []ReviewContentItem{{Path: entry.FileContext.Path, Content: entry.FileContext.Excerpt}},
				contentKind: bugbank.ContentKindSource,
			}
			// Use entry.DiffHunk for retrieval when present (matching live PR
			// diff reviews), while sending the exact same FileContext.Excerpt
			// to the AI analyzer across all 4 configs.
			queryContent := entry.FileContext.Excerpt
			queryKind := bugbank.ContentKindAuto
			if strings.TrimSpace(entry.DiffHunk) != "" {
				queryContent = entry.DiffHunk
				queryKind = bugbank.ContentKindDiff
			}
			items := []bugbank.QueryItem{{Path: entry.FileContext.Path, Content: queryContent, Kind: queryKind}}

			t0 := time.Now()
			res := retriever.RetrieveWithContext(context.Background(), items)
			retrMs := float64(time.Since(t0).Microseconds()) / 1000.0
			retrLatencies = append(retrLatencies, retrMs)

			hintIDs := make([]string, 0, len(res.Entries))
			hintClasses := make([]string, 0, len(res.Entries))
			hintSources := make([]string, 0, len(res.Entries))
			topSim := 0.0
			for i, he := range res.Entries {
				hintIDs = append(hintIDs, he.ID)
				hintClasses = append(hintClasses, he.Class)
				src := he.Source
				if src == "" {
					src = res.Source
				}
				hintSources = append(hintSources, src)
				cfgReport.SourceBreakdown[src]++
				if i == 0 {
					topSim = he.Similarity
				}
			}
			if len(res.Entries) > 0 {
				cfgReport.HintHitCount++
				topSimSum += topSim
				topSimCount++
			}
			recallHit := matchesHeldOutPattern(entry, res.Entries)
			if recallHit {
				cfgReport.RecallAt5Hits++
			}

			er := retrievalBenchEntryResult{
				ID:             entry.ID,
				Language:       entry.Language,
				DefectPattern:  entry.DefectPattern,
				Source:         res.Source,
				FallbackReason: res.FallbackReason,
				HintIDs:        hintIDs,
				HintClasses:    hintClasses,
				HintSources:    hintSources,
				TopSimilarity:  topSim,
				RecallAt5Hit:   recallHit,
				RetrievalMs:    math.Round(retrMs*10) / 10,
			}

			if worker != nil {
				// Attach the exact already-retrieved hints so we don't double-bill
				// retrieval during the AI call.
				aiJob := attachPrecomputedHints(job, res)
				tAI := time.Now()
				outcome, aiErr := worker.analyzeWithPrecomputedHints(context.Background(), aiJob, res.Entries)
				revMs := float64(time.Since(tAI).Microseconds())/1000.0 + retrMs
				revLatencies = append(revLatencies, revMs)
				er.ReviewMs = math.Round(revMs*10) / 10
				if aiErr != nil || (outcome.coverage != nil && (!outcome.coverage.Complete || outcome.coverage.ChunksFailed > 0)) {
					er.ReplayVerdict = ReplayVerdictError
					cfgReport.Errors++
				} else {
					er.FindingsCount = len(outcome.findings)
					er.CitationsDrop = outcome.citations.Dropped
					if matched, ok := matchFinding(outcome.findings, entry); ok {
						er.ReplayVerdict = ReplayVerdictCaught
						er.MatchedTitle = matched.Title
						cfgReport.Caught++
					} else {
						er.ReplayVerdict = ReplayVerdictMissed
						cfgReport.Missed++
					}
				}
			}

			cfgReport.Entries = append(cfgReport.Entries, er)
			fmt.Printf("  [%s] %2d/%d %-38s src=%-15s hints=%d topSim=%.3f recall@5=%-5t retr=%.0fms verdict=%s\n",
				spec.id, idx+1, len(replaySet), entry.ID, res.Source, len(res.Entries), topSim, recallHit, retrMs, er.ReplayVerdict)
		}

		// Clean trap diffs (measure FP rate & precision).
		for _, trap := range heldOutCleanTraps {
			items := []bugbank.QueryItem{{Path: trap.Path, Content: trap.Content, Kind: bugbank.ContentKindDiff}}
			t0 := time.Now()
			res := retriever.RetrieveWithContext(context.Background(), items)
			retrMs := float64(time.Since(t0).Microseconds()) / 1000.0
			retrLatencies = append(retrLatencies, retrMs)

			tr := retrievalBenchTrapResult{
				ID:            trap.ID,
				Language:      trap.Language,
				Source:        res.Source,
				HintsInjected: len(res.Entries),
				RetrievalMs:   math.Round(retrMs*10) / 10,
			}
			if worker != nil {
				trapJob := ReviewJob{
					JobID:       "bench-" + spec.id + "-" + trap.ID,
					Repository:  "veriforge/clean-trap",
					CommitSHA:   "00000000",
					Mode:        "review",
					Contents:    []ReviewContentItem{{Path: trap.Path, Content: trap.Content}},
					contentKind: bugbank.ContentKindDiff,
				}
				aiJob := attachPrecomputedHints(trapJob, res)
				tAI := time.Now()
				outcome, aiErr := worker.analyzeWithPrecomputedHints(context.Background(), aiJob, res.Entries)
				revMs := float64(time.Since(tAI).Microseconds())/1000.0 + retrMs
				revLatencies = append(revLatencies, revMs)
				tr.ReviewMs = math.Round(revMs*10) / 10
				if aiErr != nil {
					tr.Error = aiErr.Error()
					tr.Clean = false
					cfgReport.TrapErrors++
				} else if outcome.coverage != nil && (!outcome.coverage.Complete || outcome.coverage.ChunksFailed > 0) {
					tr.Error = fmt.Sprintf("incomplete chunked review (%d failed)", outcome.coverage.ChunksFailed)
					tr.Clean = false
					cfgReport.TrapErrors++
				} else {
					tr.FindingsCount = len(outcome.findings)
					tr.Clean = len(outcome.findings) == 0
					if tr.Clean {
						cfgReport.CleanTrapsClean++
					} else {
						cfgReport.FalsePositives += len(outcome.findings)
					}
				}
			}
			cfgReport.Traps = append(cfgReport.Traps, tr)
			if worker != nil {
				fmt.Printf("  [%s] TRAP %-20s src=%-15s hints=%d clean=%t fp=%d err=%q\n",
					spec.id, trap.ID, res.Source, len(res.Entries), tr.Clean, tr.FindingsCount, tr.Error)
			} else {
				fmt.Printf("  [%s] TRAP %-20s src=%-15s hints=%d ai=unmeasured\n",
					spec.id, trap.ID, res.Source, len(res.Entries))
			}
		}

		if cfgReport.TotalHeldOut > 0 {
			cfgReport.RecallAt5Rate = roundMetric(float64(cfgReport.RecallAt5Hits) / float64(cfgReport.TotalHeldOut))
			cfgReport.HintHitRate = roundMetric(float64(cfgReport.HintHitCount) / float64(cfgReport.TotalHeldOut))
			if report.AIMeasured {
				cfgReport.CatchRate = roundMetric(float64(cfgReport.Caught) / float64(cfgReport.TotalHeldOut))
			}
		}
		if topSimCount > 0 {
			cfgReport.AvgTopSimilarity = roundMetric(topSimSum / float64(topSimCount))
		}
		if report.AIMeasured {
			// Compute FP rate strictly over completed (non-error) trap reviews
			// so timeouts/errors are never conflated with false positives.
			completedTraps := cfgReport.CleanTrapsTotal - cfgReport.TrapErrors
			if completedTraps > 0 {
				flaggedTraps := completedTraps - cfgReport.CleanTrapsClean
				cfgReport.FPRate = roundMetric(float64(flaggedTraps) / float64(completedTraps))
			}
			if denom := cfgReport.Caught + cfgReport.FalsePositives; denom > 0 {
				cfgReport.Precision = roundMetric(float64(cfgReport.Caught) / float64(denom))
			}
		}
		cfgReport.RetrievalP50Ms = percentileMs(retrLatencies, 0.50)
		cfgReport.RetrievalP95Ms = percentileMs(retrLatencies, 0.95)
		if len(revLatencies) > 0 {
			cfgReport.ReviewP50Ms = percentileMs(revLatencies, 0.50)
			cfgReport.ReviewP95Ms = percentileMs(revLatencies, 0.95)
		}

		_, spentUSD, _ := costGuard.Snapshot()
		totalReviews := cfgReport.TotalHeldOut + cfgReport.CleanTrapsTotal
		cfgReport.TotalListCostUSD = math.Round(spentUSD*1e8) / 1e8
		if totalReviews > 0 {
			cfgReport.ListCostPerReview = math.Round((spentUSD/float64(totalReviews))*1e8) / 1e8
		}

		report.Configs = append(report.Configs, cfgReport)
	}

	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: marshal report: %v\n", err)
		return 1
	}
	// Write report atomically with mode 0600 so pre-existing broader-mode files
	// can never expose held-out IDs or matched titles to other local accounts.
	dir := filepath.Dir(*outPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "benchmark-retrieval: create output dir: %v\n", err)
			return 1
		}
	}
	tmpFile, err := os.CreateTemp(dir, ".retrieval-bench-*.tmp")
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: create temp report: %v\n", err)
		return 1
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: chmod temp report: %v\n", err)
		return 1
	}
	if _, err := tmpFile.Write(append(raw, '\n')); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: write temp report: %v\n", err)
		return 1
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: close temp report: %v\n", err)
		return 1
	}
	if err := os.Rename(tmpPath, *outPath); err != nil {
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "benchmark-retrieval: rename report: %v\n", err)
		return 1
	}

	fmt.Printf("\n=== 4-CONFIG HELD-OUT SUMMARY (%s) ===\n", *outPath)
	fmt.Printf("%-4s %-28s %-10s %-10s %-10s %-10s %-12s %-12s %s\n",
		"CFG", "LABEL", "RECALL@5", "HINT_HIT", "CAUGHT", "TRAPS_CLN", "RETR_P50/95", "COST/REV", "SOURCES")
	for _, c := range report.Configs {
		caughtStr := "N/A"
		trapsStr := "N/A"
		if report.AIMeasured {
			caughtStr = fmt.Sprintf("%2d/%-2d(%4.0f%%)", c.Caught, c.TotalHeldOut, c.CatchRate*100)
			trapsStr = fmt.Sprintf("%d/%-2d(FP=%d)", c.CleanTrapsClean, c.CleanTrapsTotal, c.FalsePositives)
		}
		fmt.Printf("%-4s %-28s %2d/%-2d(%4.0f%%) %2d/%-2d(%4.0f%%) %-10s %-10s %5.0f/%5.0fms $%.6f %v\n",
			c.ConfigID, c.Label,
			c.RecallAt5Hits, c.TotalHeldOut, c.RecallAt5Rate*100,
			c.HintHitCount, c.TotalHeldOut, c.HintHitRate*100,
			caughtStr, trapsStr,
			c.RetrievalP50Ms, c.RetrievalP95Ms, c.ListCostPerReview, c.SourceBreakdown)
	}
	return 0
}

func attachPrecomputedHints(job ReviewJob, res bugbank.RetrievalResult) ReviewJob {
	if len(res.Entries) == 0 {
		return job
	}
	hints := make([]BugBankHint, len(res.Entries))
	for i, e := range res.Entries {
		hints[i] = BugBankHint{
			Class:        e.Hint.Class,
			Category:     e.Hint.Category,
			Trigger:      e.Hint.Trigger,
			GuardMissing: e.Hint.GuardMissing,
			RootCause:    e.Hint.RootCause,
			Example:      e.Hint.Example,
			FixExample:   e.Hint.FixExample,
			Trap:         e.Hint.Trap,
		}
	}
	job.BugBankHints = hints
	return job
}

// analyzeWithPrecomputedHints runs the exact same secret-masked AI analyze +
// citation verification + severity calibration path as analyzeOnce, relying on
// a worker constructed with bugBank == nil so shared state is never mutated and
// retrieval cost/latency is measured once per review.
func (w *reviewWorker) analyzeWithPrecomputedHints(ctx context.Context, job ReviewJob, entries []bugbank.RetrievedEntry) (analysisOutcome, error) {
	maskedJob := job
	maskedJob.Contents = maskedReviewContents(job.Contents)
	outcome, err := w.analyzeOnce(ctx, maskedJob)
	if err == nil && len(outcome.findings) > 0 && len(entries) > 0 {
		outcome.findings = calibrateAndSortFindings(outcome.findings, maskedJob.Contents, entries)
	}
	return outcome, err
}

// matchesHeldOutPattern checks objectively whether any of the top-5 retrieved
// production hints semantically matches the held-out entry's defect pattern or
// comparator root-cause description (requiring >=2 meaningful domain tokens or
// exact defect-pattern overlap).
func matchesHeldOutPattern(entry eval.Entry, hints []bugbank.RetrievedEntry) bool {
	if len(hints) == 0 {
		return false
	}
	refTokens := domainKeywords(entry.DefectPattern + " " + entry.ComparatorFinding.Text + " " + entry.ID)
	patternSlug := strings.ToLower(strings.TrimSpace(entry.DefectPattern))
	for _, h := range hints {
		hintText := strings.ToLower(h.Class + " " + h.Hint.Category + " " + h.Hint.Trigger + " " + h.Hint.GuardMissing + " " + h.Hint.RootCause)
		if patternSlug != "" && len(patternSlug) >= 4 && strings.Contains(hintText, patternSlug) {
			return true
		}
		hTokens := domainKeywords(hintText)
		overlap := 0
		for tok := range refTokens {
			if hTokens[tok] {
				overlap++
			}
		}
		if overlap >= 2 {
			return true
		}
	}
	return false
}

var benchStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
	"from": true, "into": true, "when": true, "not": true, "are": true, "can": true,
	"has": true, "have": true, "will": true, "should": true, "must": true, "only": true,
	"file": true, "line": true, "code": true, "value": true, "return": true, "error": true,
	"check": true, "missing": true, "without": true, "before": true, "after": true,
	"eval": true, "import": true, "fixture": true, "test": true, "function": true,
}

func domainKeywords(text string) map[string]bool {
	out := make(map[string]bool)
	cleaned := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ", ":", " ", "(", " ", ")", " ", ",", " ", "\"", " ", "'", " ", "`", " ").Replace(strings.ToLower(text))
	for _, tok := range strings.Fields(cleaned) {
		if len(tok) < 3 || benchStopWords[tok] {
			continue
		}
		out[tok] = true
	}
	return out
}

func percentileMs(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	idx := int(math.Ceil(p*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return math.Round(cp[idx]*10) / 10
}

func roundMetric(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}
