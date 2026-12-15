package main

import (
	"errors"
	"log"
	"math"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// BugBankHint is the compressed production bug-bank pattern forwarded to the
// AI service inside ReviewJob.BugBankHints. Provenance is structurally absent
// and never sent to the model.
type BugBankHint struct {
	Class        string `json:"class"`
	Trigger      string `json:"trigger"`
	GuardMissing string `json:"guard_missing"`
	Example      string `json:"example"`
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

func validateBugBankMetadata(meta *BugBankMetadata) error {
	if meta == nil {
		return nil
	}
	if len(meta.Entries) > bugbank.MaxInjectedEntries {
		return errors.New("bug_bank metadata contains too many entries")
	}
	for _, entry := range meta.Entries {
		if strings.TrimSpace(entry.ID) == "" || utf8.RuneCountInString(entry.ID) > 128 {
			return errors.New("bug_bank entry id is invalid")
		}
		if strings.TrimSpace(entry.Class) == "" || utf8.RuneCountInString(entry.Class) > bugbank.MaxClassChars {
			return errors.New("bug_bank entry class is invalid")
		}
		switch entry.Language {
		case "Go", "Rust", "TypeScript", "Python", "Gno":
		default:
			return errors.New("bug_bank entry language is invalid")
		}
		if math.IsNaN(entry.Similarity) || math.IsInf(entry.Similarity, 0) || entry.Similarity < 0 || entry.Similarity > 1 {
			return errors.New("bug_bank entry similarity is out of range")
		}
	}
	return nil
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

// newBugBankRetrieverFromEnv initializes the production bug-bank retriever when
// VERIFORGE_BUGBANK_ENABLED is true. When the flag is off (the default) or the
// production directory is empty/missing/unreadable, it returns nil safely so
// reviews proceed without injection.
func newBugBankRetrieverFromEnv() *bugbank.Retriever {
	cfg := bugbank.ConfigFromEnv(os.Getenv)
	if !cfg.Enabled {
		return nil
	}
	entries, skips, err := bugbank.LoadProductionDir(cfg.ProductionDir)
	if err != nil {
		log.Printf("veriforge platform: bug-bank retrieval disabled after load error (%s): %s", sanitizeForLog(cfg.ProductionDir), sanitizeForLog(err.Error()))
		return nil
	}
	if len(skips) > 0 {
		log.Printf("veriforge platform: bug-bank loader skipped %d non-production or invalid file(s) in %s", len(skips), sanitizeForLog(cfg.ProductionDir))
	}
	embedder := bugbank.NewHashedNGramEmbedder()
	retriever := bugbank.NewRetriever(embedder, entries, cfg.MinSimilarity, cfg.MaxEntries, cfg.MaxTokens)
	log.Printf("veriforge platform: bug-bank retrieval enabled (embedder=%s, entries=%d, min_similarity=%.2f, max_entries=%d, max_tokens=%d)",
		embedder.Name(), retriever.EntryCount(), cfg.MinSimilarity, cfg.MaxEntries, cfg.MaxTokens)
	return retriever
}

// attachBugBankHints runs pre-model retrieval over job.Contents when a
// production bug-bank retriever is configured on the worker. Below the
// similarity floor (or when disabled/empty), it leaves job unchanged and
// returns nil metadata.
func (w *reviewWorker) attachBugBankHints(job ReviewJob) (ReviewJob, *BugBankMetadata) {
	if w.bugBank == nil || w.bugBank.EntryCount() == 0 || len(job.Contents) == 0 {
		return job, nil
	}
	items := make([]bugbank.QueryItem, len(job.Contents))
	for i, item := range job.Contents {
		path := item.Path
		if i < len(job.contentOriginalPaths) && job.contentOriginalPaths[i] != "" {
			path = job.contentOriginalPaths[i]
		}
		items[i] = bugbank.QueryItem{Path: path, Content: item.Content, Kind: job.contentKind}
	}
	res := w.bugBank.Retrieve(items)
	if len(res.Entries) == 0 {
		return job, nil
	}
	hints := make([]BugBankHint, len(res.Entries))
	traced := make([]BugBankInjectedEntry, len(res.Entries))
	for i, entry := range res.Entries {
		hints[i] = BugBankHint{
			Class:        entry.Hint.Class,
			Trigger:      entry.Hint.Trigger,
			GuardMissing: entry.Hint.GuardMissing,
			Example:      entry.Hint.Example,
			Trap:         entry.Hint.Trap,
		}
		traced[i] = BugBankInjectedEntry{
			ID:         entry.ID,
			Class:      entry.Class,
			Language:   entry.Language,
			Similarity: entry.Similarity,
		}
	}
	job.BugBankHints = hints
	return job, &BugBankMetadata{
		Assisted: true,
		Entries:  traced,
	}
}
