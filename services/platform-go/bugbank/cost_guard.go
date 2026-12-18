package bugbank

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Verified list prices (USD per 1,000,000 tokens) used by the cost guard.
// Budget calculations always use LIST prices rather than temporary discounts.
const (
	ListPriceEmbedQwen8BPer1M   = 0.01
	ListPriceEmbedQwen06BPer1M  = 0.005
	ListPriceZeroGMInputPer1M   = 2.00
	ListPriceZeroGMOutputPer1M  = 12.00
	ListPriceZeroGMMemoryPer1M  = 3.00
	DefaultMonthlyBudgetUSD     = 5.00
	DefaultBudgetAlertThreshold = 0.80
)

// CostGuardConfig controls monthly list-price spend limits across external
// retrieval layers (0G embeddings and 0GM-2.0 memory). A MonthlyBudgetUSD <= 0
// acts as a hard kill switch that blocks every paid call immediately.
type CostGuardConfig struct {
	MonthlyBudgetUSD float64
	AlertRatio       float64
	LedgerPath       string
}

// CostGuardConfigFromEnv parses cost guard configuration from environment
// variables with safe defaults ($5.00/month list cap, 80% alert threshold).
func CostGuardConfigFromEnv(getenv func(string) string) CostGuardConfig {
	cfg := CostGuardConfig{
		MonthlyBudgetUSD: DefaultMonthlyBudgetUSD,
		AlertRatio:       DefaultBudgetAlertThreshold,
		LedgerPath:       strings.TrimSpace(getenv("VERIFORGE_RETRIEVAL_COST_LEDGER_PATH")),
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_RETRIEVAL_MONTHLY_BUDGET_USD")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed >= 0 {
			cfg.MonthlyBudgetUSD = parsed
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_RETRIEVAL_ALERT_RATIO")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed > 0 && parsed <= 1 {
			cfg.AlertRatio = parsed
		}
	}
	return cfg
}

// EmbeddingListPricePer1M returns the verified list price per 1M tokens for
// a 0G embedding model (defaulting conservatively to the 8B tier).
func EmbeddingListPricePer1M(model string) float64 {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "qwen3-embedding-0.6b":
		return ListPriceEmbedQwen06BPer1M
	default:
		return ListPriceEmbedQwen8BPer1M
	}
}

// EstimateEmbeddingCostUSD calculates list-price USD cost for tokenCount tokens.
func EstimateEmbeddingCostUSD(model string, tokenCount int) float64 {
	if tokenCount <= 0 {
		return 0
	}
	return (float64(tokenCount) / 1_000_000.0) * EmbeddingListPricePer1M(model)
}

// EstimateZeroGMQueryCostUSD calculates list-price USD cost for one 0GM-2.0 call.
func EstimateZeroGMQueryCostUSD(inputTokens, outputTokens int) float64 {
	var total float64
	if inputTokens > 0 {
		total += (float64(inputTokens) / 1_000_000.0) * ListPriceZeroGMInputPer1M
	}
	if outputTokens > 0 {
		total += (float64(outputTokens) / 1_000_000.0) * ListPriceZeroGMOutputPer1M
	}
	return total
}

// EstimateZeroGMMemoryWriteCostUSD calculates list-price USD cost for a batched
// 0GM-2.0 memory compaction/renewal write.
func EstimateZeroGMMemoryWriteCostUSD(memoryTokens int) float64 {
	if memoryTokens <= 0 {
		return 0
	}
	return (float64(memoryTokens) / 1_000_000.0) * ListPriceZeroGMMemoryPer1M
}

type costLedgerDisk struct {
	Month        string             `json:"month"`
	SpentUSD     float64            `json:"spent_usd"`
	ByLayerUSD   map[string]float64 `json:"by_layer_usd,omitempty"`
	AlertEmitted bool               `json:"alert_emitted"`
	UpdatedAt    string             `json:"updated_at"`
}

// CostGuard enforces a hard monthly list-price budget with an 80% warning
// alert and automatic fail-open kill switch when the monthly cap is reached.
type CostGuard struct {
	mu           sync.Mutex
	budgetUSD    float64
	alertRatio   float64
	ledgerPath   string
	month        string
	spentUSD     float64
	byLayerUSD   map[string]float64
	alertEmitted bool
	nowFn        func() time.Time
	onAlert      func(month string, spentUSD, budgetUSD float64)
}

// NewCostGuard creates a thread-safe CostGuard and loads any persisted ledger
// for the current UTC month.
func NewCostGuard(cfg CostGuardConfig) *CostGuard {
	return newCostGuardWithClock(cfg, time.Now, nil)
}

func newCostGuardWithClock(
	cfg CostGuardConfig,
	nowFn func() time.Time,
	onAlert func(month string, spentUSD, budgetUSD float64),
) *CostGuard {
	if nowFn == nil {
		nowFn = time.Now
	}
	if cfg.AlertRatio <= 0 || cfg.AlertRatio > 1 || math.IsNaN(cfg.AlertRatio) {
		cfg.AlertRatio = DefaultBudgetAlertThreshold
	}
	if cfg.MonthlyBudgetUSD < 0 || math.IsNaN(cfg.MonthlyBudgetUSD) || math.IsInf(cfg.MonthlyBudgetUSD, 0) {
		cfg.MonthlyBudgetUSD = 0
	}
	if onAlert == nil {
		onAlert = func(month string, spentUSD, budgetUSD float64) {
			log.Printf("veriforge retrieval cost-guard ALERT: month=%s spent=$%.4f reached >=%.0f%% of monthly cap $%.2f",
				month, spentUSD, cfg.AlertRatio*100, budgetUSD)
		}
	}
	g := &CostGuard{
		budgetUSD:  cfg.MonthlyBudgetUSD,
		alertRatio: cfg.AlertRatio,
		ledgerPath: strings.TrimSpace(cfg.LedgerPath),
		month:      nowFn().UTC().Format("2006-01"),
		byLayerUSD: make(map[string]float64),
		nowFn:      nowFn,
		onAlert:    onAlert,
	}
	g.loadLocked()
	return g
}

func (g *CostGuard) rollMonthLocked() {
	cur := g.nowFn().UTC().Format("2006-01")
	if cur != g.month {
		g.month = cur
		g.spentUSD = 0
		g.byLayerUSD = make(map[string]float64)
		g.alertEmitted = false
	}
}

// Allow reports whether spending estimatedUSD fits inside the remaining
// monthly budget. When false, callers must fail-open to local retrieval.
func (g *CostGuard) Allow(estimatedUSD float64) bool {
	if g == nil {
		return true
	}
	if estimatedUSD < 0 || math.IsNaN(estimatedUSD) || math.IsInf(estimatedUSD, 0) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollMonthLocked()
	if g.budgetUSD <= 0 {
		return false
	}
	return g.spentUSD+estimatedUSD <= g.budgetUSD
}

// Record records actual (or estimated) list-price spend for layer, emits the
// 80% threshold alert once per month, and atomically persists the ledger when
// LedgerPath is configured.
func (g *CostGuard) Record(layer string, costUSD float64) {
	if g == nil || costUSD <= 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		return
	}
	g.mu.Lock()
	g.rollMonthLocked()
	g.spentUSD += costUSD
	if layer != "" {
		g.byLayerUSD[layer] += costUSD
	}
	shouldAlert := false
	if !g.alertEmitted && g.budgetUSD > 0 && g.spentUSD >= g.budgetUSD*g.alertRatio {
		g.alertEmitted = true
		shouldAlert = true
	}
	month := g.month
	spent := g.spentUSD
	budget := g.budgetUSD
	g.saveLocked()
	g.mu.Unlock()

	if shouldAlert && g.onAlert != nil {
		g.onAlert(month, spent, budget)
	}
}

// Snapshot returns the current UTC month, accumulated list spend, and cap.
func (g *CostGuard) Snapshot() (month string, spentUSD, budgetUSD float64) {
	if g == nil {
		return "", 0, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollMonthLocked()
	return g.month, g.spentUSD, g.budgetUSD
}

func (g *CostGuard) loadLocked() {
	if g.ledgerPath == "" {
		return
	}
	raw, err := os.ReadFile(g.ledgerPath)
	if err != nil {
		return
	}
	var disk costLedgerDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Month != g.month {
		return
	}
	if disk.SpentUSD >= 0 && !math.IsNaN(disk.SpentUSD) && !math.IsInf(disk.SpentUSD, 0) {
		g.spentUSD = disk.SpentUSD
		g.alertEmitted = disk.AlertEmitted
		for k, v := range disk.ByLayerUSD {
			if v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				g.byLayerUSD[k] = v
			}
		}
	}
}

func (g *CostGuard) saveLocked() {
	if g.ledgerPath == "" {
		return
	}
	dir := filepath.Dir(g.ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	payload := costLedgerDisk{
		Month:        g.month,
		SpentUSD:     math.Round(g.spentUSD*1e8) / 1e8,
		ByLayerUSD:   g.byLayerUSD,
		AlertEmitted: g.alertEmitted,
		UpdatedAt:    g.nowFn().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".retrieval-cost-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, g.ledgerPath); err != nil {
		_ = os.Remove(tmpName)
	}
}

// FormatCostUSD formats small USD amounts cleanly for logs and reports.
func FormatCostUSD(usd float64) string {
	return fmt.Sprintf("$%.6f", usd)
}
