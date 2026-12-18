package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

const (
	defaultAutoIndexRetryCooldown = 10 * time.Minute
	autoIndexFileLockWait         = 5 * time.Second
)

// bugBankFileInfoSignature formats a deterministic metadata signature (size,
// mtime, mode) from an already-opened or stat'd os.FileInfo.
func bugBankFileInfoSignature(info os.FileInfo) string {
	if info == nil {
		return ""
	}
	return strconv.FormatInt(info.Size(), 10) +
		"\x00" + strconv.FormatInt(info.ModTime().UnixNano(), 10) +
		"\x00" + strconv.FormatUint(uint64(info.Mode().Type()), 16)
}

// bugBankFileSignature returns a lightweight metadata signature (size, mtime,
// mode) for path so external .vfidx rebuilds are detected and hot-reloaded
// without restarting the platform container. A missing file has an empty
// signature with nil error.
func bugBankFileSignature(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", nil
	}
	info, err := os.Stat(trimmed)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return bugBankFileInfoSignature(info), nil
}

// reloadZeroGIndexLocked reloads the on-disk .vfidx index into an immutable
// clone of w.bugBank when the index file changes externally (for example after
// a manual `build-embed-index --incremental` run). Failures fail open and keep
// the previously active retriever intact. Returns the exact signature of the
// opened file descriptor and true only when the new index is successfully
// attached. Caller must hold w.bugBankMu.
func (w *reviewWorker) reloadZeroGIndexLocked(zeroGCfg bugbank.ZeroGEmbedConfig, indexPath string, getenv func(string) string) (string, bool) {
	if w.bugBank == nil || !zeroGCfg.Enabled || strings.TrimSpace(indexPath) == "" {
		return "", false
	}
	index, stat, err := bugbank.LoadEmbeddingIndexWithStat(indexPath)
	if err != nil {
		log.Printf("veriforge platform: 0G embedding index hot-reload failed (%s), keeping active retriever: %s",
			sanitizeForLog(indexPath), sanitizeForLog(err.Error()))
		return "", false
	}
	if w.retrievalCostGuard == nil {
		w.retrievalCostGuard = newRetrievalCostGuardFromEnv(getenv)
	}
	client, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, w.retrievalCostGuard, w.autoIndexHTTPClient)
	if err != nil {
		log.Printf("veriforge platform: 0G embedding client init failed on hot-reload, keeping active retriever: %s",
			sanitizeForLog(err.Error()))
		return "", false
	}
	updated := w.bugBank.Clone()
	if !updated.SetZeroGEmbedding(client, index, zeroGCfg.MinSimilarity, zeroGCfg.TopK) {
		return "", false
	}
	hybridEnabled := bugbank.HybridRerankEnabledFromEnv(getenv)
	updated.SetHybridRerankEnabled(hybridEnabled)
	w.bugBank = updated
	covered, total := updated.ZeroGCoverage()
	log.Printf("veriforge platform: 0G embedding index hot-reloaded (model=%s, dim=%d, indexed=%d, coverage=%d/%d, hybrid_rerank=%t)",
		sanitizeForLog(index.Model()), index.Dim(), index.Count(), covered, total, hybridEnabled)
	return bugBankFileInfoSignature(stat), true
}

// maybeTriggerZeroGAutoIndexLocked checks the 0G coverage guard and, when
// enabled and uncovered production entries exist, launches a single-flight
// fail-open background incremental indexing job. Caller must hold w.bugBankMu.
func (w *reviewWorker) maybeTriggerZeroGAutoIndexLocked(zeroGCfg bugbank.ZeroGEmbedConfig, indexPath string, getenv func(string) string) {
	if w.bugBank == nil || !zeroGCfg.Enabled || !zeroGCfg.AutoIndex {
		return
	}
	indexPath = strings.TrimSpace(indexPath)
	if indexPath == "" {
		return
	}
	covered, total := w.bugBank.ZeroGCoverage()
	if total == 0 || covered >= total {
		return
	}
	if w.autoIndexRunning {
		return
	}

	attemptKey := fmt.Sprintf("%s|%s|%d|%d|%s", zeroGCfg.Model, indexPath, covered, total, w.bugBankDirSig)
	cooldown := w.autoIndexCooldown
	if cooldown <= 0 {
		cooldown = defaultAutoIndexRetryCooldown
	}
	if w.autoIndexLastKey == attemptKey && !w.autoIndexLastAttempt.IsZero() && time.Since(w.autoIndexLastAttempt) < cooldown {
		return
	}
	if _, err := bugbank.ResolveSecretFromFileOrEnv(zeroGCfg.APIKeyFile, zeroGCfg.APIKey); err != nil {
		w.autoIndexLastKey = attemptKey
		w.autoIndexLastAttempt = time.Now()
		log.Printf("veriforge platform: 0G embedding auto-index skipped (missing API key), failing open with coverage=%d/%d: %s",
			covered, total, sanitizeForLog(err.Error()))
		return
	}

	entries := w.bugBank.ProductionEntries()
	if len(entries) == 0 {
		return
	}
	if w.retrievalCostGuard == nil {
		w.retrievalCostGuard = newRetrievalCostGuardFromEnv(getenv)
	}

	w.autoIndexRunning = true
	w.autoIndexLastKey = attemptKey
	w.autoIndexLastAttempt = time.Now()
	done := make(chan struct{})
	w.autoIndexDoneCh = done

	expectedDirSig := w.bugBankDirSig
	costGuard := w.retrievalCostGuard
	httpClient := w.autoIndexHTTPClient
	hybridEnabled := bugbank.HybridRerankEnabledFromEnv(getenv)

	log.Printf("veriforge platform: 0G embedding auto-index triggered (model=%s, coverage=%d/%d, uncovered=%d, output=%s)",
		sanitizeForLog(zeroGCfg.Model), covered, total, total-covered, sanitizeForLog(indexPath))

	go w.runZeroGAutoIndex(zeroGCfg, indexPath, entries, expectedDirSig, costGuard, httpClient, hybridEnabled, done)
}

func (w *reviewWorker) runZeroGAutoIndex(
	zeroGCfg bugbank.ZeroGEmbedConfig,
	indexPath string,
	entries []bugbank.Entry,
	expectedDirSig string,
	costGuard *bugbank.CostGuard,
	httpClient *http.Client,
	hybridEnabled bool,
	done chan struct{},
) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("veriforge platform: 0G embedding auto-index recovered from panic (failing open): %s", sanitizeForLog(fmt.Sprint(r)))
		}
		w.bugBankMu.Lock()
		w.autoIndexRunning = false
		w.bugBankMu.Unlock()
		close(done)
	}()

	isStale := func() bool {
		w.bugBankMu.Lock()
		defer w.bugBankMu.Unlock()
		return w.bugBank == nil || !w.bugBankCfg.Enabled || w.bugBankDirSig != expectedDirSig || w.bugBankIndexPath != indexPath
	}

	started := time.Now()
	timeout := zeroGCfg.AutoIndexTimeout
	if timeout <= 0 {
		timeout = bugbank.DefaultZeroGAutoIndexTimeoutMs * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	unlock, lockErr := bugbank.AcquireFileLock(ctx, indexPath, autoIndexFileLockWait)
	if lockErr != nil {
		log.Printf("veriforge platform: 0G embedding auto-index skipped (index lock busy/unavailable, failing open): %s",
			sanitizeForLog(lockErr.Error()))
		return
	}
	defer unlock()

	if isStale() {
		log.Printf("veriforge platform: 0G embedding auto-index skipped (bank snapshot superseded before build)")
		return
	}

	var existing *bugbank.EmbeddingIndex
	var existingSig string
	if loaded, stat, loadErr := bugbank.LoadEmbeddingIndexWithStat(indexPath); loadErr == nil && loaded.Model() == zeroGCfg.Model {
		existing = loaded
		existingSig = bugBankFileInfoSignature(stat)
	}

	batchCfg := zeroGCfg
	if batchCfg.AutoIndexBatchTimeout > 0 {
		batchCfg.Timeout = batchCfg.AutoIndexBatchTimeout
	} else {
		batchCfg.Timeout = bugbank.DefaultZeroGAutoIndexBatchTimeoutMs * time.Millisecond
	}
	embedder := &lazyBatchEmbedder{
		initFn: func() (bugbank.BatchEmbedder, error) {
			return bugbank.NewZeroGEmbeddingClient(batchCfg, costGuard, httpClient)
		},
	}

	res, err := bugbank.BuildEmbeddingIndexIncremental(ctx, zeroGCfg.Model, existing, entries, embedder, bugbank.DefaultZeroGEmbedBatchSize)
	if costGuard != nil {
		flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if flushErr := costGuard.FlushPending(flushCtx); flushErr != nil {
			log.Printf("veriforge platform: 0G embedding auto-index cost ledger flush failed: %s", sanitizeForLog(flushErr.Error()))
		}
		flushCancel()
	}
	if err != nil {
		// Retain completed paid batches on disk when the job failed mid-way
		// (e.g. monthly budget cap or transient upstream error on a later
		// batch) while keeping full-coverage activation separate and honoring
		// job deadlines and snapshot freshness.
		if ctx.Err() == nil && res != nil && res.Partial && res.Index != nil && !isStale() &&
			(existing == nil || res.Index.Count() >= existing.Count()) {
			if saveErr := res.Index.Save(indexPath); saveErr != nil {
				log.Printf("veriforge platform: 0G embedding auto-index partial checkpoint save failed (%s): %s",
					sanitizeForLog(indexPath), sanitizeForLog(saveErr.Error()))
			} else {
				log.Printf("veriforge platform: 0G embedding auto-index checkpointed partial progress (reused=%d, embedded=%d, indexed=%d) before error",
					res.Reused, res.Embedded, res.Index.Count())
			}
		}
		log.Printf("veriforge platform: 0G embedding auto-index failed (failing open to coverage guard + local recall): %s",
			sanitizeForLog(err.Error()))
		return
	}

	if ctx.Err() != nil {
		log.Printf("veriforge platform: 0G embedding auto-index deadline exceeded before save (failing open): %s",
			sanitizeForLog(ctx.Err().Error()))
		return
	}
	if isStale() {
		log.Printf("veriforge platform: 0G embedding auto-index skipped save (bank snapshot superseded)")
		return
	}

	activeIndex := res.Index
	activeSig := existingSig
	activeSigKnown := existing != nil && existingSig != ""
	// Never overwrite a newer superset .vfidx on disk (e.g. published by a
	// cooperating CLI for a newer bank generation) when every entry in this
	// worker's snapshot is already covered with zero new embeddings.
	preserveSuperset := res.Embedded == 0 && existing != nil && existing.Count() > res.Index.Count()
	if preserveSuperset {
		activeIndex = existing
	} else if res.Changed {
		if ctx.Err() != nil {
			log.Printf("veriforge platform: 0G embedding auto-index deadline exceeded before save (failing open): %s",
				sanitizeForLog(ctx.Err().Error()))
			return
		}
		if err := res.Index.Save(indexPath); err != nil {
			log.Printf("veriforge platform: 0G embedding auto-index save failed (%s), failing open: %s",
				sanitizeForLog(indexPath), sanitizeForLog(err.Error()))
			return
		}
		if sig, sigErr := bugBankFileSignature(indexPath); sigErr == nil {
			activeSig = sig
			activeSigKnown = true
		}
	}
	if !preserveSuperset {
		existing = nil
	}

	if ctx.Err() != nil {
		log.Printf("veriforge platform: 0G embedding auto-index deadline exceeded before activation (failing open): %s",
			sanitizeForLog(ctx.Err().Error()))
		return
	}

	queryClient, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, costGuard, httpClient)
	if err != nil {
		log.Printf("veriforge platform: 0G embedding auto-index saved index but query client init failed (failing open): %s",
			sanitizeForLog(err.Error()))
		return
	}

	w.bugBankMu.Lock()
	defer w.bugBankMu.Unlock()
	if ctx.Err() != nil {
		log.Printf("veriforge platform: 0G embedding auto-index deadline exceeded before activation (failing open): %s",
			sanitizeForLog(ctx.Err().Error()))
		return
	}
	if w.bugBank == nil || !w.bugBankCfg.Enabled || w.bugBankDirSig != expectedDirSig || w.bugBankIndexPath != indexPath {
		return
	}
	updated := w.bugBank.Clone()
	if !updated.SetZeroGEmbedding(queryClient, activeIndex, zeroGCfg.MinSimilarity, zeroGCfg.TopK) {
		return
	}
	updated.SetHybridRerankEnabled(hybridEnabled)
	w.bugBank = updated
	if activeSigKnown {
		w.bugBankIndexSig = activeSig
		w.bugBankIndexSigKnown = true
	}
	covered, total := updated.ZeroGCoverage()
	log.Printf("veriforge platform: 0G embedding auto-index completed (model=%s, dim=%d, total=%d, reused=%d, embedded=%d, tokens=%d, list_cost=$%.6f, coverage=%d/%d, elapsed=%dms)",
		sanitizeForLog(activeIndex.Model()), activeIndex.Dim(), activeIndex.Count(), res.Reused, res.Embedded, res.Tokens, res.ListCostUSD, covered, total, time.Since(started).Milliseconds())
}

// waitForZeroGAutoIndex blocks until any currently active background
// auto-index goroutine finishes. Used by tests to drain goroutines cleanly
// before TempDir cleanup.
func (w *reviewWorker) waitForZeroGAutoIndex() {
	w.bugBankMu.Lock()
	done := w.autoIndexDoneCh
	w.bugBankMu.Unlock()
	if done != nil {
		<-done
	}
}
