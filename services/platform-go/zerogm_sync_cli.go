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

type syncZeroGMSummary struct {
	Model            string                      `json:"model"`
	TotalProduction  int                         `json:"total_production"`
	AlreadySynced    int                         `json:"already_synced"`
	PendingEntries   int                         `json:"pending_entries"`
	BatchesPlanned   int                         `json:"batches_planned"`
	FlushesExecuted  int                         `json:"flushes_executed"`
	DryRun           bool                        `json:"dry_run"`
	MemoryID         string                      `json:"memory_id,omitempty"`
	RenewalDueAt     string                      `json:"renewal_due_at,omitempty"`
	TotalListCostUSD float64                     `json:"total_list_cost_usd"`
	Flushes          []bugbank.ZeroGMFlushResult `json:"flushes,omitempty"`
	StatePath        string                      `json:"state_path"`
}

// runSyncZeroGMMemory implements `sync-0gm-memory`: writes adjudicated
// compressed production Bug Bank patterns (~78 tokens each) to 0GM-2.0 in
// ~70K-token flushes past the 65,536-token compaction threshold. Held-out
// entries and customer code are strictly excluded.
func runSyncZeroGMMemory(args []string) int {
	flags := flag.NewFlagSet("sync-0gm-memory", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)

	defaultCfg := bugbank.ZeroGMConfigFromEnv(os.Getenv)
	defaultCost := bugbank.CostGuardConfigFromEnv(os.Getenv)
	datasetDir := eval.DatasetDirFromEnv(os.Getenv)

	prodDir := flags.String("production-dir", bugbank.ProductionDirFromEnv(os.Getenv), "production bug-bank directory (merged with embedded seed)")
	statePath := flags.String("state", defaultCfg.SyncStatePath, "path to 0GM sync state JSON file")
	model := flags.String("model", defaultCfg.Model, "0GM memory model id")
	baseURL := flags.String("base-url", defaultCfg.BaseURL, "0G router OpenAI-compatible base URL")
	apiKeyFile := flags.String("api-key-file", defaultCfg.APIKeyFile, "mode-600 API key file path")
	targetTokens := flags.Int("target-tokens", bugbank.DefaultZeroGMFlushTargetTokens, "target tokens per compaction flush (>=65536)")
	timeoutMs := flags.Int("timeout-ms", 120000, "per-flush HTTP timeout in milliseconds")
	forceRenew := flags.Bool("force-renew", false, "re-flush all production entries (e.g., for 30-day memory renewal)")
	dryRun := flags.Bool("dry-run", false, "validate entries and plan ~70K-token batches without making network calls")
	budgetUSD := flags.Float64("budget-usd", defaultCost.MonthlyBudgetUSD, "monthly list-price budget cap in USD")
	ledgerPath := flags.String("ledger", defaultCost.LedgerPath, "optional monthly cost ledger JSON path")
	jsonOut := flags.Bool("json", false, "emit machine-readable JSON summary to stdout")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	explicitFlags := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		explicitFlags[f.Name] = true
	})

	outState := strings.TrimSpace(*statePath)
	if outState == "" && datasetDir != "" {
		outState = filepath.Join(datasetDir, "bugbank-index", "0gm-sync-state.json")
	}
	if outState == "" {
		fmt.Fprintln(os.Stderr, "sync-0gm-memory: --state is required")
		return 2
	}
	if *targetTokens < bugbank.ZeroGMCompactionThreshold {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: --target-tokens must be >= %d to trigger 0GM compaction\n", bugbank.ZeroGMCompactionThreshold)
		return 2
	}
	// Keep flush HTTP timeout strictly below CostGuard's 15-minute reservation lease.
	if *timeoutMs < 500 || *timeoutMs > 600000 {
		fmt.Fprintln(os.Stderr, "sync-0gm-memory: --timeout-ms must be between 500 and 600000")
		return 2
	}

	if !*dryRun {
		unlockSync, lockErr := bugbank.AcquireFileLock(context.Background(), outState, 5*time.Second)
		if lockErr != nil {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: another sync holds checkpoint lock for %q: %v\n", outState, lockErr)
			return 1
		}
		defer unlockSync()
	}

	dirEntries, skips, err := bugbank.LoadProductionDir(*prodDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: load production dir: %v\n", err)
		return 1
	}
	if len(skips) > 0 {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: skipped %d non-production/invalid file(s)\n", len(skips))
	}
	seedEntries, err := bugbank.SeedEntries()
	if err != nil {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: load embedded seed: %v\n", err)
		return 1
	}
	merged := bugbank.MergeEntries(dirEntries, seedEntries)
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].ID < merged[j].ID
	})

	state, err := bugbank.LoadZeroGMSyncState(outState)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: load sync state: %v\n", err)
		return 1
	}

	// Re-resolve 0GM config against the FINAL --base-url / --api-key-file flags
	// so shared 0G credentials are NEVER forwarded to a different --base-url,
	// while honoring an explicitly passed --api-key-file even when its path
	// matches the inherited default.
	finalBaseURL := strings.TrimRight(strings.TrimSpace(*baseURL), "/")
	finalModel := strings.TrimSpace(*model)
	explicitKeyFile := strings.TrimSpace(*apiKeyFile)
	hasExplicitKeyFile := explicitFlags["api-key-file"] && explicitKeyFile != ""
	resolvedCfg := bugbank.ZeroGMConfigFromEnv(func(k string) string {
		switch k {
		case "VERIFORGE_BUGBANK_0GM_BASE_URL":
			return finalBaseURL
		case "VERIFORGE_BUGBANK_0GM_MODEL":
			return finalModel
		case "VERIFORGE_BUGBANK_0GM_API_KEY_FILE":
			if hasExplicitKeyFile {
				return explicitKeyFile
			}
			return os.Getenv(k)
		default:
			return os.Getenv(k)
		}
	})
	if hasExplicitKeyFile {
		resolvedCfg.APIKeyFile = explicitKeyFile
		resolvedCfg.APIKey = ""
	}

	// Offline destination check (applies to --dry-run too): invalidate stale
	// checkpoints whenever the selected model changed.
	if state.Model != "" && resolvedCfg.Model != "" && state.Model != resolvedCfg.Model {
		state.SyncedEntryHashes = make(map[string]string)
		state.RenewalInProgressHashes = make(map[string]string)
		state.MemoryID = ""
		state.RenewalDueAt = ""
	}

	// Build client early when live so destination/account changes invalidate
	// stale checkpoints before skipping any entries.
	resolvedLedger := strings.TrimSpace(*ledgerPath)
	if resolvedLedger == "" && datasetDir != "" {
		resolvedLedger = filepath.Join(datasetDir, "bugbank-index", "cost-ledger.json")
	}
	var client *bugbank.ZeroGMClient
	var costGuard *bugbank.CostGuard
	if !*dryRun {
		costGuard = bugbank.NewCostGuard(bugbank.CostGuardConfig{
			MonthlyBudgetUSD: *budgetUSD,
			AlertRatio:       defaultCost.AlertRatio,
			LedgerPath:       resolvedLedger,
		})
		client, err = bugbank.NewZeroGMClient(bugbank.ZeroGMConfig{
			Enabled:    true,
			BaseURL:    resolvedCfg.BaseURL,
			Model:      resolvedCfg.Model,
			APIKeyFile: resolvedCfg.APIKeyFile,
			APIKey:     resolvedCfg.APIKey,
			Timeout:    time.Duration(*timeoutMs) * time.Millisecond,
		}, costGuard, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: init 0GM client: %v\n", err)
			return 1
		}
		fp := client.DestinationFingerprint()
		if state.DestinationHash != "" && state.DestinationHash != fp {
			state.SyncedEntryHashes = make(map[string]string)
			state.RenewalInProgressHashes = make(map[string]string)
			state.MemoryID = ""
			state.RenewalDueAt = ""
		}
		state.DestinationHash = fp
	}

	// Automatically re-sync all patterns once the 30-day remote retention expires.
	expired := false
	nowUTC := time.Now().UTC()
	if state.RenewalDueAt != "" {
		if due, parseErr := time.Parse(time.RFC3339, state.RenewalDueAt); parseErr == nil && !nowUTC.Before(due) {
			expired = true
		}
	}
	renewing := *forceRenew || expired
	// Validate any saved RenewalInProgressHashes against LastFlushedAt so stale
	// partial progress older than the 30-day remote retention is discarded and
	// re-uploaded rather than restarting retention with zero remote writes.
	if renewing && len(state.RenewalInProgressHashes) > 0 {
		lastFlushed, parseErr := time.Parse(time.RFC3339, state.LastFlushedAt)
		if parseErr != nil || !nowUTC.Before(lastFlushed.AddDate(0, 0, bugbank.ZeroGMRetentionDays)) {
			state.RenewalInProgressHashes = make(map[string]string)
		}
	}

	var pending []bugbank.Entry
	alreadySynced := 0
	for _, entry := range merged {
		if entry.IsMeasurementOrHeldOut() {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: refusing held-out/measurement entry %q\n", entry.ID)
			return 1
		}
		h, hashErr := bugbank.ZeroGMEntryHash(entry)
		if hashErr != nil {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: invalid production entry %q: %v\n", entry.ID, hashErr)
			return 1
		}
		if renewing {
			// Resume an interrupted renewal from the last confirmed batch without
			// re-paying for already-renewed entries while keeping RenewalDueAt overdue.
			if state.RenewalInProgressHashes[entry.ID] == h {
				alreadySynced++
				continue
			}
		} else if state.SyncedEntryHashes[entry.ID] == h {
			alreadySynced++
			continue
		}
		pending = append(pending, entry)
	}

	batches, err := bugbank.BatchPatternsForZeroGMFlush(pending, *targetTokens)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: batch patterns: %v\n", err)
		return 1
	}

	summary := syncZeroGMSummary{
		Model:           strings.TrimSpace(*model),
		TotalProduction: len(merged),
		AlreadySynced:   alreadySynced,
		PendingEntries:  len(pending),
		BatchesPlanned:  len(batches),
		DryRun:          *dryRun,
		MemoryID:        state.MemoryID,
		RenewalDueAt:    state.RenewalDueAt,
		StatePath:       outState,
	}

	uncompacted := 0
	if !*dryRun {
		// Refuse to bill a standalone batch below 0GM-2.0's 65,536-token
		// compaction threshold before making any network call.
		if len(batches) == 1 && batches[0].EstimatedTokens < bugbank.ZeroGMCompactionThreshold {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: single pending batch (%d est. tokens) is below 0GM-2.0 compaction threshold (%d); refusing to bill uncompactable flush (re-run with --force-renew to compact full bank)\n",
				batches[0].EstimatedTokens, bugbank.ZeroGMCompactionThreshold)
			return 1
		}
		ctx := context.Background()
		for i, batch := range batches {
			res, flushErr := client.FlushBatch(ctx, batch)
			if flushErr != nil {
				_ = costGuard.FlushPending(ctx)
				fmt.Fprintf(os.Stderr, "sync-0gm-memory: flush %d/%d failed: %v\n", i+1, len(batches), flushErr)
				return 1
			}
			summary.Flushes = append(summary.Flushes, res)
			summary.FlushesExecuted++
			summary.TotalListCostUSD += res.ListCostUSD
			if res.MemoryID != "" {
				state.MemoryID = res.MemoryID
				summary.MemoryID = res.MemoryID
			}
			// Mark entries as persisted ONLY when 0GM-2.0 confirmed full auto_compact
			// archival. Keep RenewalDueAt unchanged until ALL planned batches
			// complete so an interrupted renewal stays overdue on retry.
			if res.Compacted {
				for _, e := range batch.Entries {
					h, hErr := bugbank.ZeroGMEntryHash(e)
					if hErr != nil {
						fmt.Fprintf(os.Stderr, "sync-0gm-memory: hash entry %q: %v\n", e.ID, hErr)
						return 1
					}
					if renewing {
						state.RenewalInProgressHashes[e.ID] = h
					} else {
						state.SyncedEntryHashes[e.ID] = h
					}
				}
				now := time.Now().UTC()
				state.Model = client.Model()
				state.FlushesCompleted++
				state.TotalTokensWrite += res.MemoryWriteTokens
				state.TotalListCostUSD += res.ListCostUSD
				state.LastFlushedAt = now.Format(time.RFC3339)
				if err := state.Save(outState); err != nil {
					_ = costGuard.FlushPending(ctx)
					fmt.Fprintf(os.Stderr, "sync-0gm-memory: save sync state: %v\n", err)
					return 1
				}
			} else {
				uncompacted++
			}
		}
		// Ensure all billed charges reach the durable ledger before exiting.
		if flushErr := costGuard.FlushPending(ctx); flushErr != nil {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: warning: failed to flush pending cost ledger: %v\n", flushErr)
			return 1
		}
		// Finalize renewal when all batches succeeded — including retry runs
		// where every entry was already recorded in RenewalInProgressHashes
		// (len(batches) == 0) after an earlier final-save error.
		if uncompacted == 0 && (len(batches) > 0 || (renewing && len(state.RenewalInProgressHashes) > 0)) {
			if renewing {
				state.SyncedEntryHashes = state.RenewalInProgressHashes
				state.RenewalInProgressHashes = make(map[string]string)
			}
			// Anchor renewal due date to LastFlushedAt on zero-batch retries so
			// finalization never extends remote retention past the last confirmed flush.
			anchor := time.Now().UTC()
			if len(batches) == 0 {
				if lastFlushed, parseErr := time.Parse(time.RFC3339, state.LastFlushedAt); parseErr == nil {
					anchor = lastFlushed
				}
			}
			state.RenewalDueAt = anchor.AddDate(0, 0, bugbank.ZeroGMRetentionDays).Format(time.RFC3339)
			summary.RenewalDueAt = state.RenewalDueAt
			if err := state.Save(outState); err != nil {
				fmt.Fprintf(os.Stderr, "sync-0gm-memory: save final renewal state: %v\n", err)
				return 1
			}
		}
	}

	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: encode summary json: %v\n", err)
			return 1
		}
		if uncompacted > 0 {
			fmt.Fprintf(os.Stderr, "sync-0gm-memory: %d batch(es) did not trigger 0GM compaction (<65,536 tokens); re-run with --force-renew to compact full bank\n", uncompacted)
			return 1
		}
		return 0
	}
	fmt.Printf("sync-0gm-memory: model=%s total=%d synced=%d pending=%d batches=%d executed=%d dry_run=%t list_cost=$%.6f memory_id=%s\n",
		summary.Model, summary.TotalProduction, summary.AlreadySynced, summary.PendingEntries,
		summary.BatchesPlanned, summary.FlushesExecuted, summary.DryRun, summary.TotalListCostUSD, summary.MemoryID)
	if uncompacted > 0 {
		fmt.Fprintf(os.Stderr, "sync-0gm-memory: %d batch(es) did not trigger 0GM compaction (<65,536 tokens); re-run with --force-renew to compact full bank\n", uncompacted)
		return 1
	}
	return 0
}
