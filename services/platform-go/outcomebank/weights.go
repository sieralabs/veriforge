package outcomebank

import (
	"math"
	"strconv"
	"strings"
)

const (
	// DefaultWeightMinSamples is the minimum number of non-ignored outcomes a
	// pattern must accumulate before its ranking multiplier departs from 1.0.
	DefaultWeightMinSamples = 5
	// DefaultWeightMaxDelta caps pattern score adjustments to +/-25% ([0.75, 1.25])
	// so outcomes gently re-rank candidates without hijacking similarity floors.
	DefaultWeightMaxDelta = 0.25
	// MinWeightMultiplier / MaxWeightMultiplier are hard absolute bounds.
	MinWeightMultiplier = 0.75
	MaxWeightMultiplier = 1.25
	// weightSmoothingPrior damps small-sample swings using a Laplace prior.
	weightSmoothingPrior = 5.0
)

// WeightConfig controls the learning-loop pattern weight adjustment applied
// during hint ranking. Enabled defaults to FALSE (OFF) until live outcome
// volumes clear minimum-sample thresholds and are measured safe on held-out
// benchmarks.
type WeightConfig struct {
	Enabled    bool
	MinSamples int
	MaxDelta   float64
}

// WeightConfigFromEnv reads learning-loop weight settings from the environment.
// Default is strictly safe: Enabled=false, MinSamples=5, MaxDelta=0.25.
func WeightConfigFromEnv(getenv func(string) string) WeightConfig {
	cfg := WeightConfig{
		Enabled:    false,
		MinSamples: DefaultWeightMinSamples,
		MaxDelta:   DefaultWeightMaxDelta,
	}
	if getenv == nil {
		return cfg
	}
	switch strings.ToLower(strings.TrimSpace(getenv("VERIFORGE_OUTCOME_WEIGHTS_ENABLED"))) {
	case "1", "true", "yes", "on":
		cfg.Enabled = true
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_OUTCOME_WEIGHT_MIN_SAMPLES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= 10000 {
			cfg.MinSamples = parsed
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_OUTCOME_WEIGHT_MAX_DELTA")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed > 0 && parsed <= DefaultWeightMaxDelta {
			cfg.MaxDelta = parsed
		}
	}
	return cfg
}

// PatternTally counts outcomes linked to one Bug/Security Patterns Bank ID.
type PatternTally struct {
	Accepted      int `json:"accepted"`
	Fixed         int `json:"fixed"`
	Rejected      int `json:"rejected"`
	FalsePositive int `json:"false_positive"`
	Ignored       int `json:"ignored"`
}

// DecidedCount returns the number of non-ignored outcomes in the tally.
func (t PatternTally) DecidedCount() int {
	return t.Accepted + t.Fixed + t.Rejected + t.FalsePositive
}

// Add increments the counter matching outcome.
func (t *PatternTally) Add(outcome Outcome) {
	switch outcome {
	case OutcomeAccepted:
		t.Accepted++
	case OutcomeFixed:
		t.Fixed++
	case OutcomeRejected:
		t.Rejected++
	case OutcomeFalsePositive:
		t.FalsePositive++
	case OutcomeIgnored:
		t.Ignored++
	}
}

// Merge adds all counts from other into t.
func (t *PatternTally) Merge(other PatternTally) {
	t.Accepted += other.Accepted
	t.Fixed += other.Fixed
	t.Rejected += other.Rejected
	t.FalsePositive += other.FalsePositive
	t.Ignored += other.Ignored
}

// ComputeMultiplier converts a pattern's outcome tally into a bounded ranking
// multiplier in [1-MaxDelta, 1+MaxDelta], strictly clamped inside
// [MinWeightMultiplier, MaxWeightMultiplier].
//
// Signal weights:
//   - fixed:          +1.2 (strongest confirmation: developer changed code)
//   - accepted:       +1.0 (developer confirmed finding)
//   - rejected:       -0.8 (developer declined finding)
//   - false_positive: -1.2 (strongest negative signal: wrong alert)
//   - ignored:         0.0 (neutral in v1; tracked in stats only)
//
// Patterns below cfg.MinSamples decided outcomes always return 1.0.
func ComputeMultiplier(t PatternTally, cfg WeightConfig) float64 {
	minSamples := cfg.MinSamples
	if minSamples < 1 {
		minSamples = DefaultWeightMinSamples
	}
	if t.DecidedCount() < minSamples {
		return 1.0
	}
	maxDelta := cfg.MaxDelta
	if math.IsNaN(maxDelta) || math.IsInf(maxDelta, 0) || maxDelta <= 0 || maxDelta > DefaultWeightMaxDelta {
		maxDelta = DefaultWeightMaxDelta
	}

	pos := float64(t.Accepted)*1.0 + float64(t.Fixed)*1.2
	neg := float64(t.Rejected)*0.8 + float64(t.FalsePositive)*1.2
	denom := pos + neg + weightSmoothingPrior
	if denom <= 0 {
		return 1.0
	}
	net := (pos - neg) / denom
	mult := 1.0 + maxDelta*net
	lower := math.Max(MinWeightMultiplier, 1.0-maxDelta)
	upper := math.Min(MaxWeightMultiplier, 1.0+maxDelta)
	if mult < lower {
		return lower
	}
	if mult > upper {
		return upper
	}
	return math.Round(mult*10000) / 10000
}

// ClampMultiplier enforces hard safe bounds on any multiplier value, failing
// open to 1.0 on NaN, Inf, or non-positive inputs.
func ClampMultiplier(mult float64) float64 {
	if math.IsNaN(mult) || math.IsInf(mult, 0) || mult <= 0 {
		return 1.0
	}
	if mult < MinWeightMultiplier {
		return MinWeightMultiplier
	}
	if mult > MaxWeightMultiplier {
		return MaxWeightMultiplier
	}
	return mult
}
