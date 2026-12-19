package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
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

// lazyBatchEmbedder defers API key / client construction until at least one
// uncovered entry actually needs embedding, so a 100%-reused incremental run
// succeeds without touching credentials or the network.
type lazyBatchEmbedder struct {
	initFn func() (bugbank.BatchEmbedder, error)
	client bugbank.BatchEmbedder
}

func (l *lazyBatchEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, int, error) {
	if l.client == nil {
		c, err := l.initFn()
		if err != nil {
			return nil, 0, err
		}
		l.client = c
	}
	return l.client.EmbedBatch(ctx, texts)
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
	outFile := bugbank.ResolveZeroGIndexPath(bugbank.ZeroGEmbedConfig{
		Model:     resolvedModel,
		IndexPath: *outputPath,
	}, datasetDir)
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

	ctx := context.Background()
	unlock, lockErr := bugbank.AcquireFileLock(ctx, outFile, 30*time.Second)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "build-embed-index: acquire index lock: %v\n", lockErr)
		return 1
	}
	defer unlock()

	var existing *bugbank.EmbeddingIndex
	if *incremental {
		if loaded, loadErr := bugbank.LoadEmbeddingIndex(outFile); loadErr == nil && loaded.Model() == resolvedModel {
			existing = loaded
		}
	}

	var costGuard *bugbank.CostGuard
	embedder := &lazyBatchEmbedder{
		initFn: func() (bugbank.BatchEmbedder, error) {
			resolvedLedger := strings.TrimSpace(*ledgerPath)
			if resolvedLedger == "" && datasetDir != "" {
				resolvedLedger = filepath.Join(datasetDir, "bugbank-index", "cost-ledger.json")
			}
			costGuard = bugbank.NewCostGuard(bugbank.CostGuardConfig{
				MonthlyBudgetUSD: *budgetUSD,
				AlertRatio:       defaultCost.AlertRatio,
				LedgerPath:       resolvedLedger,
			})
			return bugbank.NewZeroGEmbeddingClient(bugbank.ZeroGEmbedConfig{
				Enabled:    true,
				BaseURL:    *baseURL,
				Model:      resolvedModel,
				APIKeyFile: strings.TrimSpace(*apiKeyFile),
				APIKey:     os.Getenv("VERIFORGE_BUGBANK_0G_API_KEY"),
				Timeout:    time.Duration(*timeoutMs) * time.Millisecond,
			}, costGuard, nil)
		},
	}

	started := time.Now()
	res, err := bugbank.BuildEmbeddingIndexIncremental(ctx, resolvedModel, existing, merged, embedder, *batchSize)
	if costGuard != nil {
		flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if flushErr := costGuard.FlushPending(flushCtx); flushErr != nil {
			fmt.Fprintf(os.Stderr, "build-embed-index: warning: cost ledger flush failed: %v\n", flushErr)
		}
		flushCancel()
	}
	if err != nil {
		if res != nil && res.Partial && res.Index != nil {
			if saveErr := res.Index.Save(outFile); saveErr != nil {
				fmt.Fprintf(os.Stderr, "build-embed-index: warning: partial checkpoint save failed: %v\n", saveErr)
			} else {
				fmt.Fprintf(os.Stderr, "build-embed-index: checkpointed partial progress (reused=%d embedded=%d indexed=%d) before error\n",
					res.Reused, res.Embedded, res.Index.Count())
			}
		}
		fmt.Fprintf(os.Stderr, "build-embed-index: %v\n", err)
		return 1
	}

	needsSave := res.Changed || !*incremental
	if !needsSave {
		if stat, statErr := os.Stat(outFile); statErr != nil || stat.Mode().Perm() != 0o600 {
			needsSave = true
		}
	}
	if needsSave {
		if err := res.Index.Save(outFile); err != nil {
			fmt.Fprintf(os.Stderr, "build-embed-index: save index: %v\n", err)
			return 1
		}
	}

	summary := buildEmbedIndexSummary{
		Model:        resolvedModel,
		Dim:          res.Index.Dim(),
		TotalEntries: res.Index.Count(),
		Reused:       res.Reused,
		Embedded:     res.Embedded,
		Tokens:       res.Tokens,
		ListCostUSD:  res.ListCostUSD,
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
