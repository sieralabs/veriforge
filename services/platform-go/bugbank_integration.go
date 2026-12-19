package main

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
	"github.com/sieralabs/veriforge/services/platform-go/outcomebank"
)

// BugBankHint is the compressed production bug-bank pattern forwarded to the
// AI service inside ReviewJob.BugBankHints. Provenance is structurally absent
// and never sent to the model.
type BugBankHint struct {
	Class        string `json:"class"`
	Category     string `json:"category,omitempty"`
	Trigger      string `json:"trigger"`
	GuardMissing string `json:"guard_missing"`
	RootCause    string `json:"root_cause,omitempty"`
	Example      string `json:"example"`
	FixExample   string `json:"fix_example,omitempty"`
	Trap         string `json:"trap"`
}

// BugBankInjectedEntry traces one production bug-bank entry injected into a
// review call. Offline provenance (repository, PR, commit, author) is never
// exposed here.
type BugBankInjectedEntry struct {
	ID         string  `json:"id"`
	Class      string  `json:"class"`
	Language   string  `json:"language"`
	Similarity float64 `json:"similarity"`
	Source     string  `json:"source,omitempty"`
}

// BugBankMetadata labels a review result when production bug-bank retrieval
// injected one or more compressed entries before the model call (bank-assisted
// tracing). It stays nil (and omitted from JSON) when retrieval is disabled or
// when no entry cleared the similarity floor.
type BugBankMetadata struct {
	Assisted bool                   `json:"assisted"`
	Entries  []BugBankInjectedEntry `json:"entries"`
}

func cloneBugBankMetadata(in *BugBankMetadata) *BugBankMetadata {
	if in == nil {
		return nil
	}
	out := &BugBankMetadata{
		Assisted: in.Assisted,
	}
	if in.Entries != nil {
		out.Entries = make([]BugBankInjectedEntry, len(in.Entries))
		copy(out.Entries, in.Entries)
	}
	return out
}

func cloneBugBankHints(in []BugBankHint) []BugBankHint {
	if in == nil {
		return nil
	}
	out := make([]BugBankHint, len(in))
	copy(out, in)
	return out
}

func validateBugBankEntry(entry BugBankInjectedEntry) error {
	if strings.TrimSpace(entry.ID) == "" || utf8.RuneCountInString(entry.ID) > 128 {
		return errors.New("bug_bank entry id is invalid")
	}
	if strings.TrimSpace(entry.Class) == "" || utf8.RuneCountInString(entry.Class) > bugbank.MaxClassChars {
		return errors.New("bug_bank entry class is invalid")
	}
	switch entry.Language {
	case "Go", "Rust", "TypeScript", "JavaScript", "Python", "Gno", "Markdown", "CSS", "TOML", "YAML":
	default:
		return errors.New("bug_bank entry language is invalid")
	}
	if math.IsNaN(entry.Similarity) || math.IsInf(entry.Similarity, 0) || entry.Similarity < 0 || entry.Similarity > 1 {
		return errors.New("bug_bank entry similarity is out of range")
	}
	if entry.Source != "" && utf8.RuneCountInString(entry.Source) > 64 {
		return errors.New("bug_bank entry source is invalid")
	}
	return nil
}

func validateBugBankMetadata(meta *BugBankMetadata) error {
	if meta == nil {
		return nil
	}
	if len(meta.Entries) > bugbank.MaxInjectedEntries {
		return errors.New("bug_bank metadata contains too many entries")
	}
	for _, entry := range meta.Entries {
		if err := validateBugBankEntry(entry); err != nil {
			return err
		}
	}
	return nil
}

// sanitizeStoredBugBankMetadata filters persisted bug_bank tracing metadata on
// lifecycle snapshot load for forward compatibility across binary rollbacks.
// Newer binaries may add bug-bank languages (or raise entry caps) and persist
// them in a lifecycle snapshot; if an operator rolls back to this binary,
// rejecting the whole snapshot would block startup and drop all restored jobs.
// Dropping entries that fail per-entry validation (including unknown
// languages), capping kept entries at bugbank.MaxInjectedEntries, and clearing
// the object when no valid entries remain preserves the job, its findings, and
// all other metadata while keeping validateBugBankMetadata strict for freshly
// produced metadata.
func sanitizeStoredBugBankMetadata(meta *BugBankMetadata) *BugBankMetadata {
	if meta == nil || !meta.Assisted || len(meta.Entries) == 0 {
		return nil
	}
	kept := make([]BugBankInjectedEntry, 0, min(len(meta.Entries), bugbank.MaxInjectedEntries))
	for _, entry := range meta.Entries {
		if validateBugBankEntry(entry) != nil {
			continue
		}
		kept = append(kept, entry)
		if len(kept) == bugbank.MaxInjectedEntries {
			break
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return &BugBankMetadata{
		Assisted: true,
		Entries:  kept,
	}
}

// mergeBugBankMetadata aggregates injected entries across succeeded chunks in a
// chunked review, deduplicating by entry ID (highest similarity wins), sorting
// deterministically, and capping at bugbank.MaxInjectedEntries.
func mergeBugBankMetadata(parts []*BugBankMetadata) *BugBankMetadata {
	bestByID := make(map[string]BugBankInjectedEntry)
	for _, part := range parts {
		if part == nil || !part.Assisted {
			continue
		}
		for _, entry := range part.Entries {
			prev, exists := bestByID[entry.ID]
			if !exists || entry.Similarity > prev.Similarity {
				bestByID[entry.ID] = entry
			}
		}
	}
	if len(bestByID) == 0 {
		return nil
	}
	merged := make([]BugBankInjectedEntry, 0, len(bestByID))
	for _, entry := range bestByID {
		merged = append(merged, entry)
	}
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Similarity != merged[j].Similarity {
			return merged[i].Similarity > merged[j].Similarity
		}
		return merged[i].ID < merged[j].ID
	})
	if len(merged) > bugbank.MaxInjectedEntries {
		merged = merged[:bugbank.MaxInjectedEntries]
	}
	return &BugBankMetadata{
		Assisted: true,
		Entries:  merged,
	}
}

// bugBankDirSignature computes a lightweight, deterministic signature over the
// *.json non-directory entries directly inside dir (sorted name, size, mtime,
// and mode type). A missing directory has an empty signature with nil error,
// matching LoadProductionDir's empty-bank semantics.
func bugBankDirSignature(dir string) (string, error) {
	trimmed := strings.TrimSpace(dir)
	cleaned := filepath.Clean(trimmed)
	if trimmed == "" || cleaned == "." {
		return "", errors.New("production bug-bank directory is empty")
	}
	dirEntries, err := os.ReadDir(cleaned)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sort.Slice(dirEntries, func(i, j int) bool {
		return dirEntries[i].Name() < dirEntries[j].Name()
	})
	var b strings.Builder
	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		info, infoErr := de.Info()
		if infoErr != nil {
			if errors.Is(infoErr, os.ErrNotExist) {
				continue
			}
			return "", infoErr
		}
		b.WriteString(name)
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatInt(info.Size(), 10))
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatUint(uint64(info.Mode().Type()), 16))
		b.WriteByte('\n')
	}
	return b.String(), nil
}

type bugBankLoadResult struct {
	retriever    *bugbank.Retriever
	embedderName string
	seedCount    int
	dirCount     int
}

func loadBugBankRetrieverFromDir(cfg bugbank.Config, loadSeed func() ([]bugbank.Entry, error)) (bugBankLoadResult, error) {
	dirEntries, skips, err := bugbank.LoadProductionDir(cfg.ProductionDir)
	if err != nil {
		return bugBankLoadResult{}, err
	}
	if len(skips) > 0 {
		log.Printf("veriforge platform: bug-bank loader skipped %d non-production or invalid file(s) in %s", len(skips), sanitizeForLog(cfg.ProductionDir))
	}
	var seedEntries []bugbank.Entry
	if loadSeed != nil {
		var seedErr error
		seedEntries, seedErr = loadSeed()
		if seedErr != nil {
			log.Printf("veriforge platform: bug-bank embedded seed failed to load (falling back to production dir entries only): %s", sanitizeForLog(seedErr.Error()))
			seedEntries = nil
			if len(dirEntries) == 0 {
				return bugBankLoadResult{}, nil
			}
		}
	}
	merged := bugbank.MergeEntries(dirEntries, seedEntries)
	embedder := bugbank.NewHashedNGramEmbedder()
	retriever := bugbank.NewRetriever(embedder, merged, cfg.MinSimilarity, cfg.MaxEntries, cfg.MaxTokens)
	return bugBankLoadResult{
		retriever:    retriever,
		embedderName: embedder.Name(),
		seedCount:    len(seedEntries),
		dirCount:     len(dirEntries),
	}, nil
}

// newBugBankRetrieverFromEnv initializes the production bug-bank retriever when
// VERIFORGE_BUGBANK_ENABLED is true. When the flag is off (the default) or
// loading the production directory returns an error, it returns nil safely so
// reviews proceed without injection. Otherwise it merges valid on-disk
// production entries with the embedded reviewed seed (on-disk entries win on ID
// collision so operators can override a seed). If the embedded seed fails to
// parse or validate, the error is logged without crashing the platform and
// initialization falls back to on-disk production entries only (returning nil
// when none are present).
func newBugBankRetrieverFromEnv() *bugbank.Retriever {
	return newBugBankRetriever(os.Getenv, bugbank.SeedEntries)
}

func newRetrievalCostGuardFromEnv(getenv func(string) string) *bugbank.CostGuard {
	costCfg := bugbank.CostGuardConfigFromEnv(getenv)
	if costCfg.LedgerPath == "" {
		if datasetDir := eval.DatasetDirFromEnv(getenv); datasetDir != "" {
			costCfg.LedgerPath = filepath.Join(datasetDir, "bugbank-index", "cost-ledger.json")
		}
	}
	return bugbank.NewCostGuard(costCfg)
}

// configureRetrievalExtensions attaches optional, flag-gated retrieval layers
// (default OFF) onto retriever, reusing the worker-scoped costGuard across
// production-bank reloads so in-flight reservations stay synchronized.
func configureRetrievalExtensions(retriever *bugbank.Retriever, getenv func(string) string, costGuard *bugbank.CostGuard) {
	_, _ = configureRetrievalExtensionsWithClient(retriever, getenv, costGuard, nil)
}

// configureRetrievalExtensionsWithClient attaches optional retrieval layers
// and returns the exact file signature of the opened 0G .vfidx descriptor (or
// "" when the file does not exist) along with whether that signature is known.
func configureRetrievalExtensionsWithClient(retriever *bugbank.Retriever, getenv func(string) string, costGuard *bugbank.CostGuard, httpClient *http.Client) (string, bool) {
	if retriever == nil || getenv == nil {
		return "", false
	}
	var loadedIndexSig string
	var loadedIndexSigKnown bool
	zeroGCfg := bugbank.ZeroGEmbedConfigFromEnv(getenv)
	if zeroGCfg.Enabled {
		datasetDir := eval.DatasetDirFromEnv(getenv)
		indexPath := bugbank.ResolveZeroGIndexPath(zeroGCfg, datasetDir)
		if indexPath == "" {
			log.Printf("veriforge platform: 0G embedding enabled but index path is empty; failing open to local retrieval")
		} else if index, stat, err := bugbank.LoadEmbeddingIndexWithStat(indexPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				loadedIndexSig = ""
				loadedIndexSigKnown = true
			}
			log.Printf("veriforge platform: 0G embedding index load failed (%s), failing open to local retrieval: %s",
				sanitizeForLog(indexPath), sanitizeForLog(err.Error()))
		} else {
			if costGuard == nil {
				costGuard = newRetrievalCostGuardFromEnv(getenv)
			}
			if client, err := bugbank.NewZeroGEmbeddingClient(zeroGCfg, costGuard, httpClient); err != nil {
				log.Printf("veriforge platform: 0G embedding client init failed, failing open to local retrieval: %s",
					sanitizeForLog(err.Error()))
			} else if retriever.SetZeroGEmbedding(client, index, zeroGCfg.MinSimilarity, zeroGCfg.TopK) {
				loadedIndexSig = bugBankFileInfoSignature(stat)
				loadedIndexSigKnown = true
				hybridEnabled := bugbank.HybridRerankEnabledFromEnv(getenv)
				retriever.SetHybridRerankEnabled(hybridEnabled)
				covered, total := retriever.ZeroGCoverage()
				log.Printf("veriforge platform: 0G embedding retrieval enabled (model=%s, dim=%d, indexed=%d, coverage=%d/%d, top_k=%d, min_similarity=%.2f, timeout=%s, hybrid_rerank=%t, monthly_cap=$%.2f)",
					sanitizeForLog(index.Model()), index.Dim(), index.Count(), covered, total, zeroGCfg.TopK, zeroGCfg.MinSimilarity, zeroGCfg.Timeout, hybridEnabled, costGuard.BudgetUSD())
			}
		}
	}

	rerankCfg := bugbank.RerankConfigFromEnv(getenv)
	if rerankCfg.Enabled {
		reranker, err := bugbank.NewHTTPReranker(rerankCfg, nil)
		if err != nil {
			log.Printf("veriforge platform: local reranker init failed, failing open to recall order: %s",
				sanitizeForLog(err.Error()))
		} else {
			retriever.SetReranker(reranker, rerankCfg.MaxCandidates, rerankCfg.MinScore)
			log.Printf("veriforge platform: cross-encoder reranker enabled (model=%s, max_candidates=%d, min_score=%.2f, timeout=%s)",
				sanitizeForLog(reranker.Name()), rerankCfg.MaxCandidates, rerankCfg.MinScore, rerankCfg.Timeout)
		}
	}

	zeroGMCfg := bugbank.ZeroGMConfigFromEnv(getenv)
	if zeroGMCfg.Enabled {
		if costGuard == nil {
			costGuard = newRetrievalCostGuardFromEnv(getenv)
		}
		zeroGMClient, err := bugbank.NewZeroGMClient(zeroGMCfg, costGuard, nil)
		if err != nil {
			log.Printf("veriforge platform: 0GM-2.0 memory client init failed, failing open: %s",
				sanitizeForLog(err.Error()))
		} else {
			retriever.SetZeroGM(zeroGMClient, zeroGMCfg.MaxHints)
			_, _, monthlyCap := costGuard.Snapshot()
			log.Printf("veriforge platform: 0GM-2.0 memory recall enabled (model=%s, max_hints=%d, timeout=%s, monthly_cap=$%.2f)",
				sanitizeForLog(zeroGMClient.Model()), zeroGMCfg.MaxHints, zeroGMCfg.Timeout, monthlyCap)
		}
	}
	return loadedIndexSig, loadedIndexSigKnown
}

func newBugBankRetriever(getenv func(string) string, loadSeed func() ([]bugbank.Entry, error)) *bugbank.Retriever {
	cfg := bugbank.ConfigFromEnv(getenv)
	if !cfg.Enabled {
		return nil
	}
	res, err := loadBugBankRetrieverFromDir(cfg, loadSeed)
	if err != nil {
		log.Printf("veriforge platform: bug-bank retrieval disabled after load error (%s): %s", sanitizeForLog(cfg.ProductionDir), sanitizeForLog(err.Error()))
		return nil
	}
	if res.retriever == nil {
		return nil
	}
	configureRetrievalExtensions(res.retriever, getenv, nil)
	log.Printf("veriforge platform: bug-bank retrieval enabled (embedder=%s, seed_entries=%d, dir_entries=%d, total_indexed=%d, min_similarity=%.2f, max_entries=%d, max_tokens=%d)",
		res.embedderName, res.seedCount, res.dirCount, res.retriever.EntryCount(), cfg.MinSimilarity, cfg.MaxEntries, cfg.MaxTokens)
	return res.retriever
}

// setOutcomeStore wires the shared Outcome Bank store onto the worker and
// attaches flag-gated pattern weights (default OFF, fail-open) onto any active
// retriever.
func (w *reviewWorker) setOutcomeStore(store *outcomebank.Store) {
	if w == nil {
		return
	}
	w.bugBankMu.Lock()
	defer w.bugBankMu.Unlock()
	w.outcomeStore = store
	w.outcomeWeightCfg = outcomebank.WeightConfigFromEnv(os.Getenv)
	if w.bugBank != nil {
		// Clone before mutating weights so any concurrent in-flight review
		// using the previous Retriever pointer remains race-free.
		cloned := w.bugBank.Clone()
		w.attachOutcomeWeightsLocked(cloned)
		w.bugBank = cloned
	}
}

func (w *reviewWorker) attachOutcomeWeightsLocked(retriever *bugbank.Retriever) {
	if retriever == nil {
		return
	}
	if w.outcomeStore == nil || !w.outcomeWeightCfg.Enabled {
		retriever.SetOutcomeWeights(false, nil)
		return
	}
	store := w.outcomeStore
	cfg := w.outcomeWeightCfg
	retriever.SetOutcomeWeights(true, func(patternID string) float64 {
		return store.PatternWeight(patternID, cfg)
	})
	log.Printf("veriforge platform: outcome-weighted hint ranking enabled (min_samples=%d, max_delta=%.2f)",
		cfg.MinSamples, cfg.MaxDelta)
}

// initBugBankFromEnv initializes the worker's opt-in production bug-bank
// retriever and records the resolved config and initial directory signature so
// subsequent reviews can detect newly promoted entries without a restart.
func (w *reviewWorker) initBugBankFromEnv() {
	cfg := bugbank.ConfigFromEnv(os.Getenv)
	w.bugBankMu.Lock()
	defer w.bugBankMu.Unlock()
	if !cfg.Enabled {
		w.bugBank = nil
		w.bugBankCfg = bugbank.Config{}
		w.bugBankDirSig = ""
		w.bugBankDirSigKnown = false
		w.bugBankIndexPath = ""
		w.bugBankIndexSig = ""
		w.bugBankIndexSigKnown = false
		return
	}
	w.bugBankCfg = cfg
	sig, sigErr := bugBankDirSignature(cfg.ProductionDir)
	res, err := loadBugBankRetrieverFromDir(cfg, bugbank.SeedEntries)
	if err != nil {
		log.Printf("veriforge platform: bug-bank retrieval disabled after load error (%s): %s", sanitizeForLog(cfg.ProductionDir), sanitizeForLog(err.Error()))
		w.bugBank = nil
		return
	}
	w.bugBank = res.retriever
	w.outcomeWeightCfg = outcomebank.WeightConfigFromEnv(os.Getenv)
	w.attachOutcomeWeightsLocked(w.bugBank)
	if w.retrievalCostGuard == nil {
		w.retrievalCostGuard = newRetrievalCostGuardFromEnv(os.Getenv)
	}
	zeroGCfg := bugbank.ZeroGEmbedConfigFromEnv(os.Getenv)
	indexPath := bugbank.ResolveZeroGIndexPath(zeroGCfg, eval.DatasetDirFromEnv(os.Getenv))
	loadedIdxSig, loadedIdxSigKnown := configureRetrievalExtensionsWithClient(res.retriever, os.Getenv, w.retrievalCostGuard, w.autoIndexHTTPClient)
	if sigErr == nil {
		w.bugBankDirSig = sig
		w.bugBankDirSigKnown = true
	}
	w.bugBankIndexPath = indexPath
	if zeroGCfg.Enabled && indexPath != "" {
		w.bugBankIndexSig = loadedIdxSig
		w.bugBankIndexSigKnown = loadedIdxSigKnown
	} else {
		w.bugBankIndexSig = ""
		w.bugBankIndexSigKnown = false
	}
	if res.retriever != nil {
		log.Printf("veriforge platform: bug-bank retrieval enabled (embedder=%s, seed_entries=%d, dir_entries=%d, total_indexed=%d, min_similarity=%.2f, max_entries=%d, max_tokens=%d)",
			res.embedderName, res.seedCount, res.dirCount, res.retriever.EntryCount(), cfg.MinSimilarity, cfg.MaxEntries, cfg.MaxTokens)
		w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, os.Getenv)
	}
}

// currentBugBankRetriever returns the active production bug-bank retriever,
// refreshing it from disk when the worker was constructed from env with
// retrieval enabled and the production directory signature changed. Direct
// test-constructed workers (no env config) and disabled workers return
// w.bugBank as-is without touching the filesystem. On refresh error, the
// previously loaded retriever is preserved.
func (w *reviewWorker) currentBugBankRetriever() *bugbank.Retriever {
	w.bugBankMu.Lock()
	defer w.bugBankMu.Unlock()
	if !w.bugBankCfg.Enabled || strings.TrimSpace(w.bugBankCfg.ProductionDir) == "" {
		return w.bugBank
	}
	sig, sigErr := bugBankDirSignature(w.bugBankCfg.ProductionDir)
	if sigErr != nil {
		log.Printf("veriforge platform: bug-bank refresh signature error, keeping previous retriever (%s): %s", sanitizeForLog(w.bugBankCfg.ProductionDir), sanitizeForLog(sigErr.Error()))
		return w.bugBank
	}
	zeroGCfg := bugbank.ZeroGEmbedConfigFromEnv(os.Getenv)
	indexPath := ""
	if zeroGCfg.Enabled {
		indexPath = bugbank.ResolveZeroGIndexPath(zeroGCfg, eval.DatasetDirFromEnv(os.Getenv))
	}
	if w.bugBankDirSigKnown && sig == w.bugBankDirSig {
		if zeroGCfg.Enabled && indexPath != "" && w.bugBank != nil {
			if idxSig, idxErr := bugBankFileSignature(indexPath); idxErr == nil {
				if indexPath != w.bugBankIndexPath || !w.bugBankIndexSigKnown || idxSig != w.bugBankIndexSig {
					if idxSig == "" {
						w.bugBankIndexPath = indexPath
						w.bugBankIndexSig = ""
						w.bugBankIndexSigKnown = true
					} else if loadedSig, ok := w.reloadZeroGIndexLocked(zeroGCfg, indexPath, os.Getenv); ok {
						w.bugBankIndexPath = indexPath
						w.bugBankIndexSig = loadedSig
						w.bugBankIndexSigKnown = true
					}
				}
			}
			w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, os.Getenv)
		}
		return w.bugBank
	}
	res, err := loadBugBankRetrieverFromDir(w.bugBankCfg, bugbank.SeedEntries)
	if err != nil {
		log.Printf("veriforge platform: bug-bank refresh failed, keeping previous retriever (%s): %s", sanitizeForLog(w.bugBankCfg.ProductionDir), sanitizeForLog(err.Error()))
		return w.bugBank
	}
	w.bugBank = res.retriever
	w.outcomeWeightCfg = outcomebank.WeightConfigFromEnv(os.Getenv)
	w.attachOutcomeWeightsLocked(w.bugBank)
	if w.retrievalCostGuard == nil {
		w.retrievalCostGuard = newRetrievalCostGuardFromEnv(os.Getenv)
	}
	loadedIdxSig, loadedIdxSigKnown := configureRetrievalExtensionsWithClient(res.retriever, os.Getenv, w.retrievalCostGuard, w.autoIndexHTTPClient)
	w.bugBankDirSig = sig
	w.bugBankDirSigKnown = true
	w.bugBankIndexPath = indexPath
	if zeroGCfg.Enabled && indexPath != "" {
		w.bugBankIndexSig = loadedIdxSig
		w.bugBankIndexSigKnown = loadedIdxSigKnown
	} else {
		w.bugBankIndexSig = ""
		w.bugBankIndexSigKnown = false
	}
	w.bugBankReloadCount++
	if res.retriever != nil {
		log.Printf("veriforge platform: bug-bank retriever refreshed (embedder=%s, seed_entries=%d, dir_entries=%d, total_indexed=%d, min_similarity=%.2f, max_entries=%d, max_tokens=%d)",
			res.embedderName, res.seedCount, res.dirCount, res.retriever.EntryCount(), w.bugBankCfg.MinSimilarity, w.bugBankCfg.MaxEntries, w.bugBankCfg.MaxTokens)
		w.maybeTriggerZeroGAutoIndexLocked(zeroGCfg, indexPath, os.Getenv)
	}
	return w.bugBank
}

// attachBugBankHints runs pre-model retrieval over job.Contents when a
// production bug-bank retriever is configured on the worker. Below the
// similarity floor (or when disabled/empty), it leaves job unchanged and
// returns nil metadata.
func (w *reviewWorker) attachBugBankHints(job ReviewJob) (ReviewJob, *BugBankMetadata) {
	enriched, meta, _ := w.attachBugBankHintsWithEntries(context.Background(), job)
	return enriched, meta
}

// attachBugBankHintsWithEntries is attachBugBankHints plus the full in-memory
// retrieved entries (including optional base_severity and elevate_on metadata)
// used by the deterministic post-citation severity calibrator.
func (w *reviewWorker) attachBugBankHintsWithEntries(ctx context.Context, job ReviewJob) (ReviewJob, *BugBankMetadata, []bugbank.RetrievedEntry) {
	if len(job.Contents) == 0 {
		return job, nil, nil
	}
	retriever := w.currentBugBankRetriever()
	if retriever == nil || retriever.EntryCount() == 0 {
		return job, nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Reserve the majority of the review context deadline for AI analysis:
	// cap pre-model retrieval to at most 25% of remaining parent budget when
	// the parent context has a deadline.
	retrievalCtx := ctx
	var cancelRetrieval context.CancelFunc
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 {
			budget := rem / 4
			if budget < 200*time.Millisecond {
				budget = rem / 2
			}
			retrievalCtx, cancelRetrieval = context.WithTimeout(ctx, budget)
			defer cancelRetrieval()
		}
	}
	items := make([]bugbank.QueryItem, len(job.Contents))
	for i, item := range job.Contents {
		path := item.Path
		if i < len(job.contentOriginalPaths) && job.contentOriginalPaths[i] != "" {
			path = job.contentOriginalPaths[i]
		}
		items[i] = bugbank.QueryItem{Path: path, Content: item.Content, Kind: job.contentKind}
	}
	res := retriever.RetrieveWithContext(retrievalCtx, items)
	if res.FallbackReason != "" {
		log.Printf("veriforge platform: bug-bank retrieval fallback=%s effective_source=%s entries=%d",
			sanitizeForLog(res.FallbackReason), sanitizeForLog(res.Source), len(res.Entries))
	}
	if job.Mode == "security" && len(res.Entries) < bugbank.MaxInjectedEntries {
		secRes := retriever.RetrieveSecurityCrossLanguage(items, bugbank.MaxInjectedEntries-len(res.Entries))
		if len(secRes.Entries) > 0 {
			seenID := make(map[string]bool, len(res.Entries))
			seenClass := make(map[string]bool, len(res.Entries))
			for _, e := range res.Entries {
				seenID[e.ID] = true
				seenClass[strings.ToLower(e.Class)] = true
			}
			for _, e := range secRes.Entries {
				if len(res.Entries) >= bugbank.MaxInjectedEntries {
					break
				}
				if seenID[e.ID] || seenClass[strings.ToLower(e.Class)] {
					continue
				}
				if res.TotalTokens+e.Tokens > bugbank.MaxInjectedTokens {
					continue
				}
				seenID[e.ID] = true
				seenClass[strings.ToLower(e.Class)] = true
				res.Entries = append(res.Entries, e)
				res.TotalTokens += e.Tokens
			}
			if res.Source == "" {
				res.Source = secRes.Source
			}
		}
	}
	if len(res.Entries) == 0 {
		return job, nil, nil
	}
	hints := make([]BugBankHint, len(res.Entries))
	traced := make([]BugBankInjectedEntry, len(res.Entries))
	sourceCounts := make(map[string]int, 3)
	for i, entry := range res.Entries {
		src := entry.Source
		if src == "" {
			src = res.Source
		}
		if src != "" {
			sourceCounts[src]++
		}
		hints[i] = BugBankHint{
			Class:        entry.Hint.Class,
			Category:     entry.Hint.Category,
			Trigger:      entry.Hint.Trigger,
			GuardMissing: entry.Hint.GuardMissing,
			RootCause:    entry.Hint.RootCause,
			Example:      entry.Hint.Example,
			FixExample:   entry.Hint.FixExample,
			Trap:         entry.Hint.Trap,
		}
		traced[i] = BugBankInjectedEntry{
			ID:         entry.ID,
			Class:      entry.Class,
			Language:   entry.Language,
			Similarity: entry.Similarity,
			Source:     src,
		}
	}
	if len(sourceCounts) > 0 {
		srcParts := make([]string, 0, len(sourceCounts))
		for k, v := range sourceCounts {
			srcParts = append(srcParts, k+"="+strconv.Itoa(v))
		}
		sort.Strings(srcParts)
		log.Printf("veriforge platform: bug-bank hints attached source=%s breakdown=%s entries=%d tokens=%d",
			sanitizeForLog(res.Source), strings.Join(srcParts, ","), len(res.Entries), res.TotalTokens)
	}
	job.BugBankHints = hints
	return job, &BugBankMetadata{
		Assisted: true,
		Entries:  traced,
	}, res.Entries
}
