package bugbank

import (
	"math"
	"sort"
)

const (
	minOutcomeWeightMultiplier = 0.75
	maxOutcomeWeightMultiplier = 1.25
)

// OutcomeWeightProvider returns a bounded ranking multiplier for a production
// pattern ID (1.0 = neutral, >1.0 = boost, <1.0 = dampen). Callers must clamp
// values to [0.75, 1.25]; the retriever clamps again as defense-in-depth and
// fails open to 1.0 on panics or non-finite values.
type OutcomeWeightProvider func(patternID string) float64

// SetOutcomeWeights configures the optional, flag-gated outcome-weighted
// ranking layer on r. When enabled is false or provider is nil, retrieval
// behaves identically to unweighted ranking. Must be called during
// initialization before concurrent use.
func (r *Retriever) SetOutcomeWeights(enabled bool, provider OutcomeWeightProvider) {
	if r == nil {
		return
	}
	if !enabled || provider == nil {
		r.outcomeWeightsEnabled = false
		r.outcomeWeights = nil
		return
	}
	r.outcomeWeightsEnabled = true
	r.outcomeWeights = provider
}

// OutcomeWeightsEnabled reports whether outcome-weighted ranking is active on r.
func (r *Retriever) OutcomeWeightsEnabled() bool {
	return r != nil && r.outcomeWeightsEnabled && r.outcomeWeights != nil
}

// outcomeWeightFor safely queries the configured OutcomeWeightProvider for
// patternID, clamping the returned multiplier into [0.75, 1.25] and failing
// open to 1.0 on any invalid value or panic.
func (r *Retriever) outcomeWeightFor(patternID string) (mult float64) {
	if r == nil || !r.outcomeWeightsEnabled || r.outcomeWeights == nil || patternID == "" {
		return 1.0
	}
	defer func() {
		if recover() != nil {
			mult = 1.0
		}
	}()
	raw := r.outcomeWeights(patternID)
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw <= 0 {
		return 1.0
	}
	if raw < minOutcomeWeightMultiplier {
		return minOutcomeWeightMultiplier
	}
	if raw > maxOutcomeWeightMultiplier {
		return maxOutcomeWeightMultiplier
	}
	return raw
}

// applyOutcomeWeights reorders already-floor-filtered candidates using each
// pattern's bounded outcome multiplier while preserving the original
// Similarity field for diagnostics and floor invariants.
func (r *Retriever) applyOutcomeWeights(candidates []RetrievedEntry) []RetrievedEntry {
	if !r.OutcomeWeightsEnabled() || len(candidates) <= 1 {
		return candidates
	}
	type weighted struct {
		entry RetrievedEntry
		sim   float64
		score float64
		orig  int
	}
	items := make([]weighted, len(candidates))
	changed := false
	for i, c := range candidates {
		w := r.outcomeWeightFor(c.ID)
		if w != 1.0 {
			changed = true
		}
		sim := c.Similarity
		if math.IsNaN(sim) || math.IsInf(sim, 0) || sim < 0 {
			sim = 0
		}
		items[i] = weighted{
			entry: c,
			sim:   sim,
			score: sim * w,
			orig:  i,
		}
	}
	if !changed {
		return candidates
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		if items[i].sim != items[j].sim {
			return items[i].sim > items[j].sim
		}
		return items[i].orig < items[j].orig
	})
	out := make([]RetrievedEntry, len(items))
	for i, it := range items {
		out[i] = it.entry
	}
	return out
}
