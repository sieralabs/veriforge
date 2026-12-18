package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

type buildEmbedIndexSummary struct {
	Model        string  `json:"model"`
	Dim          int     `json:"dim"`
	TotalEntries int     `json:"total_entries"`
	Reused       int     `json:"reused"`
	Embedded     int     `json:"embedded"`
	Tokens       int     `json:"tokens"`
	ListCostUSD  float64 `json:"list_cost_usd"`
	ElapsedMs    int64   `json:"elapsed_ms"`
	OutputPath   string  `json:"output_path"`
}

// runBuildEmbedIndex implements `build-embed-index`: embeds the curated
// production bug bank (embedded seed + optional on-disk production dir) once
// into a packed VFIDX001 binary index using the 0G embedding API. Measurement
// and held-out entries are strictly rejected.
func runBuildEmbedIndex(args []string) int {
	flags := flag.NewFlagSet("build-embed-index", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)

	defaultCfg := bugbank.ZeroGEmbedConfigFromEnv(os.Getenv)
	defaultCost := bugbank.CostGuardConfigFromEnv(os.Getenv)
	datasetDir := eval.DatasetDirFromEnv(os.Getenv)

	prodDir := flags.String("production-dir", bugbank.ProductionDirFromEnv(os.Getenv), "production bug-bank directory (merged with embedded seed)")
	outputPath := flags.String("output", defaultCfg.IndexPath, "output .vfidx file path")
	model := flags.String("model", defaultCfg.Model, "0G embedding model id")
	baseURL := flags.String("base-url", defaultCfg.BaseURL, "0G router OpenAI-compatible base URL")
	apiKeyFile := flags.String("api-key-file", defaultCfg.APIKeyFile, "mode-600 API key file path")
	batchSize := flags.Int("batch-size", bugbank.DefaultZeroGEmbedBatchSize, "number of curated patterns per embedding API request")
	timeoutMs := flags.Int("timeout-ms", 30000, "per-batch HTTP timeout in milliseconds")
	incremental := flags.Bool("incremental", true, "reuse unchanged entry vectors from existing --output index when model matches")
	budgetUSD := flags.Float64("budget-usd", defaultCost.MonthlyBudgetUSD, "monthly list-price budget cap in USD")
	ledgerPath := flags.String("ledger", defaultCost.LedgerPath, "optional monthly cost ledger JSON path")
	jsonOut := flags.Bool("json", false, "emit machine-readable JSON summary to stdout")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	resolvedModel := strings.TrimSpace(*model)
	if resolvedModel == "" {
		resolvedModel = bugbank.DefaultZeroGEmbedModel
	}
	outFile := strings.TrimSpace(*outputPath)
	if outFile == "" && datasetDir != "" {
		safeModel := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(resolvedModel)
		outFile = filepath.Join(datasetDir, "bugbank-index", safeModel+".vfidx")
	}
	if outFile == "" {
		fmt.Fprintln(os.Stderr, "build-embed-index: --output is required")
		return 2
	}
	if *batchSize < 1 || *batchSize > 256 {
		fmt.Fprintln(os.Stderr, "build-embed-index: --batch-size must be between 1 and 256")
		return 2
	}
	if *timeoutMs < 1000 || *timeoutMs > 180000 {
		fmt.Fprintln(os.Stderr, "build-embed-index: --timeout-ms must be between 1000 and 180000")
		return 2
	}

	dirEntries, skips, err := bugbank.LoadProductionDir(*prodDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-embed-index: load production dir: %v\n", err)
		return 1
	}
	if len(skips) > 0 {
		fmt.Fprintf(os.Stderr, "build-embed-index: skipped %d non-production/invalid file(s)\n", len(skips))
	}
	seedEntries, err := bugbank.SeedEntries()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-embed-index: load embedded seed: %v\n", err)
		return 1
	}
	merged := bugbank.MergeEntries(dirEntries, seedEntries)
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].ID < merged[j].ID
	})

	// Strict production-only & held-out isolation check before any network call.
	validEntries := make([]bugbank.Entry, 0, len(merged))
	for _, entry := range merged {
		if entry.IsMeasurementOrHeldOut() {
			fmt.Fprintf(os.Stderr, "build-embed-index: refusing measurement/held-out entry %q\n", entry.ID)
			return 1
		}
		if err := entry.Validate(); err != nil {
			fmt.Fprintf(os.Stderr, "build-embed-index: invalid production entry %q: %v\n", entry.ID, err)
			return 1
		}
		validEntries = append(validEntries, entry)
	}
	if len(validEntries) == 0 {
		fmt.Fprintln(os.Stderr, "build-embed-index: no production entries to embed")
		return 1
	}

	var cached map[string]struct {
		ContentHash string
		Vector      []float32
	}
	var cachedDim int
	if *incremental {
		if existing, loadErr := bugbank.LoadEmbeddingIndex(outFile); loadErr == nil && existing.Model() == resolvedModel {
			cached = existing.VectorMap()
			cachedDim = existing.Dim()
		}
	}

	vectors := make([][]float32, len(validEntries))
	var toEmbedIdx []int
	var toEmbedTexts []string
	reused := 0

	for i, entry := range validEntries {
		if cached != nil {
			if prev, ok := cached[entry.ID]; ok && prev.ContentHash == bugbank.EntryContentHash(entry) && len(prev.Vector) == cachedDim {
				vectors[i] = prev.Vector
				reused++
				continue
			}
		}
		toEmbedIdx = append(toEmbedIdx, i)
		toEmbedTexts = append(toEmbedTexts, entry.EmbeddingText())
	}

	started := time.Now()
	totalTokens := 0
	dim := cachedDim

	if len(toEmbedIdx) > 0 {
		resolvedKeyFile := strings.TrimSpace(*apiKeyFile)
		resolvedKeyEnv := os.Getenv("VERIFORGE_BUGBANK_0G_API_KEY")
		resolvedLedger := strings.TrimSpace(*ledgerPath)
		if resolvedLedger == "" && datasetDir != "" {
			resolvedLedger = filepath.Join(datasetDir, "bugbank-index", "cost-ledger.json")
		}
		costGuard := bugbank.NewCostGuard(bugbank.CostGuardConfig{
			MonthlyBudgetUSD: *budgetUSD,
			AlertRatio:       defaultCost.AlertRatio,
			LedgerPath:       resolvedLedger,
		})
		client, err := bugbank.NewZeroGEmbeddingClient(bugbank.ZeroGEmbedConfig{
			Enabled:    true,
			BaseURL:    *baseURL,
			Model:      resolvedModel,
			APIKeyFile: resolvedKeyFile,
			APIKey:     resolvedKeyEnv,
			Timeout:    time.Duration(*timeoutMs) * time.Millisecond,
		}, costGuard, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build-embed-index: init 0G client: %v\n", err)
			return 1
		}

		ctx := context.Background()
		for start := 0; start < len(toEmbedIdx); start += *batchSize {
			end := start + *batchSize
			if end > len(toEmbedIdx) {
				end = len(toEmbedIdx)
			}
			batchVecs, tokens, batchErr := client.EmbedBatch(ctx, toEmbedTexts[start:end])
			if batchErr != nil {
				fmt.Fprintf(os.Stderr, "build-embed-index: batch %d..%d failed: %v\n", start, end, batchErr)
				return 1
			}
			totalTokens += tokens
			for offset, vec := range batchVecs {
				if dim == 0 {
					dim = len(vec)
				}
				if len(vec) != dim {
					fmt.Fprintf(os.Stderr, "build-embed-index: inconsistent embedding dim %d != %d\n", len(vec), dim)
					return 1
				}
				vectors[toEmbedIdx[start+offset]] = vec
			}
		}
	}

	index, err := bugbank.BuildEmbeddingIndex(resolvedModel, dim, validEntries, vectors)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-embed-index: build index: %v\n", err)
		return 1
	}
	if err := index.Save(outFile); err != nil {
		fmt.Fprintf(os.Stderr, "build-embed-index: save index: %v\n", err)
		return 1
	}

	summary := buildEmbedIndexSummary{
		Model:        resolvedModel,
		Dim:          dim,
		TotalEntries: index.Count(),
		Reused:       reused,
		Embedded:     len(toEmbedIdx),
		Tokens:       totalTokens,
		ListCostUSD:  bugbank.EstimateEmbeddingCostUSD(resolvedModel, totalTokens),
		ElapsedMs:    time.Since(started).Milliseconds(),
		OutputPath:   outFile,
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil {
			fmt.Fprintf(os.Stderr, "build-embed-index: encode summary json: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Printf("build-embed-index: model=%s dim=%d total=%d reused=%d embedded=%d tokens=%d list_cost=$%.6f elapsed=%dms output=%s\n",
		summary.Model, summary.Dim, summary.TotalEntries, summary.Reused, summary.Embedded, summary.Tokens, summary.ListCostUSD, summary.ElapsedMs, summary.OutputPath)
	return 0
}
