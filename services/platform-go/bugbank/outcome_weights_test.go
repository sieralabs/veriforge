package bugbank

import (
	"math"
	"testing"
)

func testProdEntry(id, class, trigger, guard, example string) Entry {
	return Entry{
		Version:      EntryVersion,
		ID:           id,
		Bank:         BankProduction,
		Language:     "Go",
		Class:        class,
		Category:     "error-handling",
		Trigger:      trigger,
		GuardMissing: guard,
		RootCause:    "unchecked error or state mismatch in handler",
		Example:      example,
		FixExample:   "check error and return early",
		Trap:         "do not flag when error is checked immediately",
	}
}

func TestOutcomeWeightsFlagOffLeavesRankingUnchanged(t *testing.T) {
	e1 := testProdEntry("pb-go-outcome-a", "unchecked-file-close-alpha", "defer f.Close() without error check", "missing close err check", "defer f.Close()")
	e2 := testProdEntry("pb-go-outcome-b", "unchecked-file-close-beta", "defer f.Close() without error check on write", "missing close err check on write", "defer f.Close()")

	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{e1, e2}, 0.10, 5, MaxInjectedTokens)
	items := []QueryItem{{Path: "pkg/store.go", Content: "func save(f *os.File) { defer f.Close() }"}}
	baseline := r.Retrieve(items)
	if len(baseline.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(baseline.Entries))
	}

	called := false
	r.SetOutcomeWeights(false, func(string) float64 {
		called = true
		return 1.25
	})
	withFlagOff := r.Retrieve(items)
	if called {
		t.Fatalf("outcome weight provider must not be called when flag is OFF")
	}
	if len(withFlagOff.Entries) != len(baseline.Entries) || withFlagOff.Entries[0].ID != baseline.Entries[0].ID {
		t.Fatalf("flag OFF altered ranking: baseline=%+v got=%+v", baseline.Entries, withFlagOff.Entries)
	}
}

func TestOutcomeWeightsReordersWhenEnabledAndClampsAndFailsOpen(t *testing.T) {
	e1 := testProdEntry("pb-go-outcome-first", "unchecked-close-alpha", "defer f.Close() without error check", "missing close err check", "defer f.Close()")
	e2 := testProdEntry("pb-go-outcome-second", "unchecked-close-beta", "defer f.Close() without error check", "missing close err check", "defer f.Close()")

	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{e1, e2}, 0.10, 5, MaxInjectedTokens)
	items := []QueryItem{{Path: "pkg/store.go", Content: "func save(f *os.File) { defer f.Close() }"}}

	baseline := r.Retrieve(items)
	if len(baseline.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(baseline.Entries))
	}
	firstID := baseline.Entries[0].ID
	secondID := baseline.Entries[1].ID

	// Boost secondID, dampen firstID -> order should flip while preserving valid similarities.
	r.SetOutcomeWeights(true, func(id string) float64 {
		if id == secondID {
			return 1.25
		}
		if id == firstID {
			return 0.75
		}
		return 1.0
	})
	reordered := r.Retrieve(items)
	if len(reordered.Entries) != 2 || reordered.Entries[0].ID != secondID {
		t.Fatalf("expected %s to rank first with positive outcome weight, got %+v", secondID, reordered.Entries)
	}

	// Extreme values, NaN, Inf, and panics must clamp or fail open safely.
	r.SetOutcomeWeights(true, func(id string) float64 {
		switch id {
		case firstID:
			return 999.0 // clamps to 1.25
		case secondID:
			return -5.0 // fails open to 1.0
		default:
			return math.NaN()
		}
	})
	if w := r.outcomeWeightFor(firstID); w != maxOutcomeWeightMultiplier {
		t.Fatalf("expected clamp to %v, got %v", maxOutcomeWeightMultiplier, w)
	}
	if w := r.outcomeWeightFor(secondID); w != 1.0 {
		t.Fatalf("expected fail-open to 1.0 for negative weight, got %v", w)
	}
	if w := r.outcomeWeightFor("pb-other"); w != 1.0 {
		t.Fatalf("expected fail-open to 1.0 for NaN, got %v", w)
	}

	r.SetOutcomeWeights(true, func(string) float64 {
		panic("simulated weight store failure")
	})
	res := r.Retrieve(items)
	if len(res.Entries) != 2 {
		t.Fatalf("retriever must fail open on provider panic, got %d entries", len(res.Entries))
	}
}

func TestOutcomeWeightsNeverInjectHeldOutEntries(t *testing.T) {
	pr51 := 51
	heldOut := testProdEntry("pb-go-heldout-pr51", "heldout-class", "defer f.Close() without error check", "missing close err check", "defer f.Close()")
	heldOut.Provenance = &Provenance{PRNumber: &pr51, HeldOut: true}
	measurement := testProdEntry("pb-go-measurement", "measurement-class", "defer f.Close() without error check", "missing close err check", "defer f.Close()")
	measurement.Bank = "measurement"

	prod := testProdEntry("pb-go-valid-prod", "valid-prod-class", "defer f.Close() without error check", "missing close err check", "defer f.Close()")

	r := NewRetriever(NewHashedNGramEmbedder(), []Entry{heldOut, measurement, prod}, 0.10, 5, MaxInjectedTokens)
	r.SetOutcomeWeights(true, func(string) float64 { return 1.25 })

	res := r.Retrieve([]QueryItem{{Path: "pkg/store.go", Content: "func save(f *os.File) { defer f.Close() }"}})
	for _, e := range res.Entries {
		if e.ID == heldOut.ID || e.ID == measurement.ID {
			t.Fatalf("held-out/measurement entry %s leaked into retrieval with outcome weights enabled", e.ID)
		}
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != prod.ID {
		t.Fatalf("expected only production entry %s, got %+v", prod.ID, res.Entries)
	}
}

func TestApplyOutcomeWeightsSanitizesNaNSimilarityTieBreaker(t *testing.T) {
	r := &Retriever{}
	r.SetOutcomeWeights(true, func(string) float64 { return 1.1 })
	cands := []RetrievedEntry{
		{ID: "pb-a", Similarity: math.NaN()},
		{ID: "pb-b", Similarity: 0.0},
		{ID: "pb-c", Similarity: -0.5},
	}
	out := r.applyOutcomeWeights(cands)
	if len(out) != 3 || out[0].ID != "pb-a" || out[1].ID != "pb-b" || out[2].ID != "pb-c" {
		t.Fatalf("expected deterministic original order on sanitized zero scores, got %+v", out)
	}
}
