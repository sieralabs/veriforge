package bugbank

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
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

const reservationLeaseDuration = 15 * time.Minute

type persistedReservation struct {
	Layer     string  `json:"layer,omitempty"`
	AmountUSD float64 `json:"amount_usd"`
	ExpiresAt string  `json:"expires_at"`
}

type costLedgerDisk struct {
	Month              string                          `json:"month"`
	SpentUSD           float64                         `json:"spent_usd"`
	ByLayerUSD         map[string]float64              `json:"by_layer_usd,omitempty"`
	ActiveReservations map[string]persistedReservation `json:"active_reservations,omitempty"`
	AlertEmitted       bool                            `json:"alert_emitted"`
	UpdatedAt          string                          `json:"updated_at"`
}

// CostGuard enforces a hard monthly list-price budget with an 80% warning
// alert, cross-process file-locked atomic reservations, durable ledger
// validation, and an automatic fail-open kill switch when the monthly cap is
// reached or durable accounting is unavailable.
type CostGuard struct {
	mu                 sync.Mutex
	budgetUSD          float64
	alertRatio         float64
	ledgerPath         string
	month              string
	spentUSD           float64
	reservedUSD        float64
	byLayerUSD         map[string]float64
	activeReservations map[string]persistedReservation
	pendingReleases    map[string]struct{}
	pendingByMonth     map[string]float64
	pendingByMonthLay  map[string]map[string]float64
	alertEmitted       bool
	durableUnavailable bool
	nowFn              func() time.Time
	onAlert            func(month string, spentUSD, budgetUSD float64)
}

// BudgetReservation represents an atomic pre-request budget hold that must be
// settled once with actual spend or released if the call is confirmed
// non-billable.
type BudgetReservation struct {
	id          string
	guard       *CostGuard
	layer       string
	month       string
	reservedUSD float64
	closed      bool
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
		budgetUSD:          cfg.MonthlyBudgetUSD,
		alertRatio:         cfg.AlertRatio,
		ledgerPath:         strings.TrimSpace(cfg.LedgerPath),
		month:              nowFn().UTC().Format("2006-01"),
		byLayerUSD:         make(map[string]float64),
		activeReservations: make(map[string]persistedReservation),
		pendingReleases:    make(map[string]struct{}),
		pendingByMonth:     make(map[string]float64),
		pendingByMonthLay:  make(map[string]map[string]float64),
		nowFn:              nowFn,
		onAlert:            onAlert,
	}
	g.loadLocked()
	g.probeWritableLocked()
	return g
}

func (g *CostGuard) rollMonthLocked() {
	cur := g.nowFn().UTC().Format("2006-01")
	if cur != g.month {
		g.month = cur
		g.spentUSD = 0
		g.reservedUSD = 0
		g.byLayerUSD = make(map[string]float64)
		g.activeReservations = make(map[string]persistedReservation)
		// Prune only months older than cur so charges recorded after rollover
		// during a transient lock failure are never discarded.
		for m := range g.pendingByMonth {
			if m < cur {
				delete(g.pendingByMonth, m)
				delete(g.pendingByMonthLay, m)
			}
		}
		g.alertEmitted = false
	}
}

func (g *CostGuard) addPendingLocked(month, layer string, amountUSD float64) {
	if amountUSD <= 0 || math.IsNaN(amountUSD) || math.IsInf(amountUSD, 0) {
		return
	}
	g.pendingByMonth[month] += amountUSD
	if layer != "" {
		if g.pendingByMonthLay[month] == nil {
			g.pendingByMonthLay[month] = make(map[string]float64)
		}
		g.pendingByMonthLay[month][layer] += amountUSD
	}
}

func (g *CostGuard) applyPendingReleasesLocked() {
	for id := range g.pendingReleases {
		delete(g.activeReservations, id)
	}
}

func (g *CostGuard) currentPendingUSDLocked() float64 {
	return g.pendingByMonth[g.month]
}

func (g *CostGuard) pruneReservationsLocked() {
	now := g.nowFn().UTC()
	var sum float64
	for id, res := range g.activeReservations {
		exp, err := time.Parse(time.RFC3339, res.ExpiresAt)
		if err != nil || !now.Before(exp) || res.AmountUSD <= 0 || math.IsNaN(res.AmountUSD) || math.IsInf(res.AmountUSD, 0) {
			delete(g.activeReservations, id)
			continue
		}
		sum += res.AmountUSD
	}
	g.reservedUSD = sum
}

func newReservationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

// DurableUnavailable reports whether a configured ledger failed to load or
// persist, disabling paid admission until resolved.
func (g *CostGuard) DurableUnavailable() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.durableUnavailable
}

// Allow reports whether spending estimatedUSD fits inside the remaining
// monthly budget (accounting for in-flight reservations and ledger durability).
// For externally billable calls, prefer Reserve to hold budget atomically.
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
	if g.durableUnavailable || g.budgetUSD <= 0 {
		return false
	}
	return g.spentUSD+g.currentPendingUSDLocked()+g.reservedUSD+estimatedUSD <= g.budgetUSD
}

// Reserve atomically checks and reserves maxCostUSD before an externally
// billable request starts. Callers must call either Settle(actualUSD) or
// Release() on the returned reservation.
func (g *CostGuard) Reserve(layer string, maxCostUSD float64) (*BudgetReservation, bool) {
	return g.ReserveContext(context.Background(), layer, maxCostUSD)
}

// ReserveContext atomically checks and reserves maxCostUSD while honoring ctx
// deadlines during cross-process ledger lock acquisition.
func (g *CostGuard) ReserveContext(ctx context.Context, layer string, maxCostUSD float64) (*BudgetReservation, bool) {
	if g == nil {
		return &BudgetReservation{}, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, false
	}
	if maxCostUSD < 0 || math.IsNaN(maxCostUSD) || math.IsInf(maxCostUSD, 0) {
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.durableUnavailable || g.budgetUSD <= 0 {
		return nil, false
	}
	if g.ledgerPath != "" {
		unlock, err := acquireLedgerFileLockWithContext(ctx, g.ledgerPath, ledgerLockWaitLimit)
		if err != nil {
			// Treat lock contention/cancellation as a transient rejection; do not
			// permanently disable paid retrieval until restart.
			log.Printf("veriforge retrieval cost-guard: ledger lock unavailable on reserve, rejecting call transiently: %v", err)
			return nil, false
		}
		defer unlock()
		g.rollMonthLocked()
		if !g.loadLocked() || g.durableUnavailable {
			return nil, false
		}
		g.applyPendingReleasesLocked()
	} else {
		g.rollMonthLocked()
	}
	g.pruneReservationsLocked()
	if g.spentUSD+g.currentPendingUSDLocked()+g.reservedUSD+maxCostUSD > g.budgetUSD {
		return nil, false
	}
	prevSpent := g.spentUSD
	prevByLayer := make(map[string]float64, len(g.byLayerUSD))
	for k, v := range g.byLayerUSD {
		prevByLayer[k] = v
	}
	if pending := g.pendingByMonth[g.month]; pending > 0 {
		// Persist buffered spend in the same locked write as queued reservation
		// removals so other processes never see a removed reservation without its charge.
		g.spentUSD += pending
		for k, v := range g.pendingByMonthLay[g.month] {
			g.byLayerUSD[k] += v
		}
	}
	resID := newReservationID()
	g.activeReservations[resID] = persistedReservation{
		Layer:     layer,
		AmountUSD: maxCostUSD,
		ExpiresAt: g.nowFn().UTC().Add(reservationLeaseDuration).Format(time.RFC3339),
	}
	g.pruneReservationsLocked()
	if g.ledgerPath != "" {
		if err := g.saveLocked(); err != nil {
			g.spentUSD = prevSpent
			g.byLayerUSD = prevByLayer
			delete(g.activeReservations, resID)
			g.pruneReservationsLocked()
			g.durableUnavailable = true
			log.Printf("veriforge retrieval cost-guard: ledger persist failed on reserve, disabling paid retrieval: %v", err)
			return nil, false
		}
		delete(g.pendingByMonth, g.month)
		delete(g.pendingByMonthLay, g.month)
		clear(g.pendingReleases)
	}
	return &BudgetReservation{
		id:          resID,
		guard:       g,
		layer:       layer,
		month:       g.month,
		reservedUSD: maxCostUSD,
	}, true
}

// Settle converts a pre-request reservation into actual settled spend exactly
// once, emits the 80% threshold alert if crossed, and persists the ledger.
func (r *BudgetReservation) Settle(actualUSD float64) {
	if r == nil || r.guard == nil {
		return
	}
	g := r.guard
	var shouldAlert bool
	var month string
	var spent, budget float64

	func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.closed {
			return
		}
		r.closed = true

		validActual := actualUSD > 0 && !math.IsNaN(actualUSD) && !math.IsInf(actualUSD, 0)
		if g.ledgerPath == "" {
			g.rollMonthLocked()
			delete(g.activeReservations, r.id)
			g.pruneReservationsLocked()
			if validActual {
				g.spentUSD += actualUSD
				if r.layer != "" {
					g.byLayerUSD[r.layer] += actualUSD
				}
				if !g.alertEmitted && g.budgetUSD > 0 && g.spentUSD >= g.budgetUSD*g.alertRatio {
					g.alertEmitted = true
					shouldAlert = true
					month, spent, budget = g.month, g.spentUSD, g.budgetUSD
				}
			}
			return
		}

		unlock, lockErr := acquireLedgerFileLockWithContext(context.Background(), g.ledgerPath, settleLockWaitLimit)
		if lockErr != nil {
			// Retain unpersisted delta tagged by current accounting month and
			// queue reservation ID for deletion on the next locked ledger write.
			curMonth := g.nowFn().UTC().Format("2006-01")
			g.pendingReleases[r.id] = struct{}{}
			delete(g.activeReservations, r.id)
			g.pruneReservationsLocked()
			if validActual {
				g.addPendingLocked(curMonth, r.layer, actualUSD)
			}
			log.Printf("veriforge retrieval cost-guard: ledger lock failed on settle, buffering delta for %s: %v", curMonth, lockErr)
			return
		}
		defer unlock()

		g.rollMonthLocked()
		if !g.loadLocked() {
			// Reload failed: retain delta in memory and never overwrite ledger.
			g.pendingReleases[r.id] = struct{}{}
			delete(g.activeReservations, r.id)
			g.pruneReservationsLocked()
			if validActual {
				g.addPendingLocked(g.month, r.layer, actualUSD)
			}
			return
		}
		g.applyPendingReleasesLocked()
		delete(g.activeReservations, r.id)
		g.pruneReservationsLocked()
		prevSpent := g.spentUSD
		prevAlert := g.alertEmitted
		prevByLayer := make(map[string]float64, len(g.byLayerUSD))
		for k, v := range g.byLayerUSD {
			prevByLayer[k] = v
		}
		pending := g.pendingByMonth[g.month]
		delta := pending
		if validActual {
			delta += actualUSD
		}
		if delta > 0 {
			g.spentUSD += delta
			for k, v := range g.pendingByMonthLay[g.month] {
				g.byLayerUSD[k] += v
			}
			if validActual && r.layer != "" {
				g.byLayerUSD[r.layer] += actualUSD
			}
		}
		if err := g.saveLocked(); err != nil {
			// Restore committed baseline so failed charges live ONLY in pendingByMonth
			// and can never be double-counted on the next successful save.
			g.spentUSD = prevSpent
			g.byLayerUSD = prevByLayer
			g.alertEmitted = prevAlert
			g.durableUnavailable = true
			if validActual {
				g.addPendingLocked(g.month, r.layer, actualUSD)
			}
			log.Printf("veriforge retrieval cost-guard: ledger persist failed on settle, disabling paid retrieval: %v", err)
			return
		}
		delete(g.pendingByMonth, g.month)
		delete(g.pendingByMonthLay, g.month)
		clear(g.pendingReleases)
		if !g.alertEmitted && g.budgetUSD > 0 && g.spentUSD >= g.budgetUSD*g.alertRatio {
			g.alertEmitted = true
			shouldAlert = true
			month, spent, budget = g.month, g.spentUSD, g.budgetUSD
			_ = g.saveLocked()
		}
	}()

	if shouldAlert && g.onAlert != nil {
		g.onAlert(month, spent, budget)
	}
}

// Release cancels a reservation without recording spend. Call only when the
// upstream call is known not to have been billed (e.g., local error before
// send or non-billable auth/client rejection).
func (r *BudgetReservation) Release() {
	if r == nil || r.guard == nil {
		return
	}
	g := r.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	if g.ledgerPath == "" {
		g.rollMonthLocked()
		delete(g.activeReservations, r.id)
		g.pruneReservationsLocked()
		return
	}
	unlock, lockErr := acquireLedgerFileLockWithContext(context.Background(), g.ledgerPath, ledgerLockWaitLimit)
	if lockErr != nil {
		g.pendingReleases[r.id] = struct{}{}
		delete(g.activeReservations, r.id)
		g.pruneReservationsLocked()
		return
	}
	defer unlock()
	g.rollMonthLocked()
	if !g.loadLocked() {
		g.pendingReleases[r.id] = struct{}{}
		delete(g.activeReservations, r.id)
		g.pruneReservationsLocked()
		return
	}
	g.applyPendingReleasesLocked()
	delete(g.activeReservations, r.id)
	g.pruneReservationsLocked()
	prevSpent := g.spentUSD
	prevByLayer := make(map[string]float64, len(g.byLayerUSD))
	for k, v := range g.byLayerUSD {
		prevByLayer[k] = v
	}
	if pending := g.pendingByMonth[g.month]; pending > 0 {
		// Flush buffered spend alongside queued reservation deletions.
		g.spentUSD += pending
		for k, v := range g.pendingByMonthLay[g.month] {
			g.byLayerUSD[k] += v
		}
	}
	if err := g.saveLocked(); err != nil {
		g.spentUSD = prevSpent
		g.byLayerUSD = prevByLayer
		g.pendingReleases[r.id] = struct{}{}
		return
	}
	delete(g.pendingByMonth, g.month)
	delete(g.pendingByMonthLay, g.month)
	clear(g.pendingReleases)
}

// FlushPending attempts to persist any buffered spend deltas or pending
// reservation releases to the durable ledger before a CLI command exits.
func (g *CostGuard) FlushPending(ctx context.Context) error {
	if g == nil || g.ledgerPath == "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pendingByMonth) == 0 && len(g.pendingReleases) == 0 {
		return nil
	}
	unlock, err := acquireLedgerFileLockWithContext(ctx, g.ledgerPath, settleLockWaitLimit)
	if err != nil {
		return fmt.Errorf("flush pending cost ledger lock: %w", err)
	}
	defer unlock()
	// Select the accounting month strictly AFTER acquiring the file lock so a
	// lock wait spanning UTC month rollover never overwrites the new month's ledger.
	g.rollMonthLocked()
	pendingUSD := g.pendingByMonth[g.month]
	if pendingUSD <= 0 && len(g.pendingReleases) == 0 {
		return nil
	}
	if !g.loadLocked() {
		return errors.New("flush pending cost ledger: durable ledger unreadable")
	}
	g.applyPendingReleasesLocked()
	g.pruneReservationsLocked()
	prevSpent := g.spentUSD
	prevByLayer := make(map[string]float64, len(g.byLayerUSD))
	for k, v := range g.byLayerUSD {
		prevByLayer[k] = v
	}
	g.spentUSD += pendingUSD
	for k, v := range g.pendingByMonthLay[g.month] {
		g.byLayerUSD[k] += v
	}
	if err := g.saveLocked(); err != nil {
		g.spentUSD = prevSpent
		g.byLayerUSD = prevByLayer
		g.durableUnavailable = true
		return fmt.Errorf("flush pending cost ledger save: %w", err)
	}
	delete(g.pendingByMonth, g.month)
	delete(g.pendingByMonthLay, g.month)
	clear(g.pendingReleases)
	return nil
}

// Record records actual (or estimated) list-price spend for layer, emits the
// 80% threshold alert once per month, and atomically persists the ledger when
// LedgerPath is configured.
func (g *CostGuard) Record(layer string, costUSD float64) {
	if g == nil || costUSD <= 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		return
	}
	var shouldAlert bool
	var month string
	var spent, budget float64

	func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.ledgerPath == "" {
			g.rollMonthLocked()
			g.spentUSD += costUSD
			if layer != "" {
				g.byLayerUSD[layer] += costUSD
			}
			if !g.alertEmitted && g.budgetUSD > 0 && g.spentUSD >= g.budgetUSD*g.alertRatio {
				g.alertEmitted = true
				shouldAlert = true
				month, spent, budget = g.month, g.spentUSD, g.budgetUSD
			}
			return
		}
		unlock, lockErr := acquireLedgerFileLock(g.ledgerPath)
		if lockErr != nil {
			curMonth := g.nowFn().UTC().Format("2006-01")
			g.addPendingLocked(curMonth, layer, costUSD)
			log.Printf("veriforge retrieval cost-guard: ledger lock failed on record, buffering delta for %s: %v", curMonth, lockErr)
			return
		}
		defer unlock()
		g.rollMonthLocked()
		if !g.loadLocked() {
			g.addPendingLocked(g.month, layer, costUSD)
			return
		}
		g.applyPendingReleasesLocked()
		g.pruneReservationsLocked()
		prevSpent := g.spentUSD
		prevAlert := g.alertEmitted
		prevByLayer := make(map[string]float64, len(g.byLayerUSD))
		for k, v := range g.byLayerUSD {
			prevByLayer[k] = v
		}
		g.spentUSD += g.pendingByMonth[g.month] + costUSD
		for k, v := range g.pendingByMonthLay[g.month] {
			g.byLayerUSD[k] += v
		}
		if layer != "" {
			g.byLayerUSD[layer] += costUSD
		}
		if err := g.saveLocked(); err != nil {
			g.spentUSD = prevSpent
			g.byLayerUSD = prevByLayer
			g.alertEmitted = prevAlert
			g.durableUnavailable = true
			g.addPendingLocked(g.month, layer, costUSD)
			log.Printf("veriforge retrieval cost-guard: ledger persist failed on record, disabling paid retrieval: %v", err)
			return
		}
		delete(g.pendingByMonth, g.month)
		delete(g.pendingByMonthLay, g.month)
		clear(g.pendingReleases)
		if !g.alertEmitted && g.budgetUSD > 0 && g.spentUSD >= g.budgetUSD*g.alertRatio {
			g.alertEmitted = true
			shouldAlert = true
			month, spent, budget = g.month, g.spentUSD, g.budgetUSD
			_ = g.saveLocked()
		}
	}()

	if shouldAlert && g.onAlert != nil {
		g.onAlert(month, spent, budget)
	}
}

// BudgetUSD returns the immutable monthly list-price cap without acquiring the
// ledger mutex, safe for startup/reload logging while other locks are held.
func (g *CostGuard) BudgetUSD() float64 {
	if g == nil {
		return 0
	}
	return g.budgetUSD
}

// Snapshot returns the current UTC month, accumulated list spend, and cap.
func (g *CostGuard) Snapshot() (month string, spentUSD, budgetUSD float64) {
	if g == nil {
		return "", 0, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollMonthLocked()
	return g.month, g.spentUSD + g.currentPendingUSDLocked(), g.budgetUSD
}

func (g *CostGuard) loadLocked() bool {
	if g.ledgerPath == "" {
		return true
	}
	raw, err := os.ReadFile(g.ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Reset baseline to zero for a clean/missing ledger so prior
			// uncommitted in-memory values can never double-count.
			g.spentUSD = 0
			g.reservedUSD = 0
			g.byLayerUSD = make(map[string]float64)
			g.activeReservations = make(map[string]persistedReservation)
			g.alertEmitted = false
			return true
		}
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: cannot read ledger %q, disabling paid retrieval: %v", g.ledgerPath, err)
		return false
	}
	var disk costLedgerDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: corrupt ledger %q, disabling paid retrieval: %v", g.ledgerPath, err)
		return false
	}
	if strings.TrimSpace(disk.Month) == "" {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: ledger %q missing month field, disabling paid retrieval", g.ledgerPath)
		return false
	}
	if disk.Month != g.month {
		// Previous-month ledger on disk starts a clean zero baseline for g.month.
		g.spentUSD = 0
		g.reservedUSD = 0
		g.byLayerUSD = make(map[string]float64)
		g.activeReservations = make(map[string]persistedReservation)
		g.alertEmitted = false
		return true
	}
	if disk.SpentUSD < 0 || math.IsNaN(disk.SpentUSD) || math.IsInf(disk.SpentUSD, 0) {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: ledger %q has invalid spent_usd=%v, disabling paid retrieval", g.ledgerPath, disk.SpentUSD)
		return false
	}
	for k, v := range disk.ByLayerUSD {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			g.durableUnavailable = true
			log.Printf("veriforge retrieval cost-guard: ledger %q has invalid layer spend for %q, disabling paid retrieval", g.ledgerPath, k)
			return false
		}
	}
	g.spentUSD = disk.SpentUSD
	g.alertEmitted = disk.AlertEmitted
	g.byLayerUSD = make(map[string]float64, len(disk.ByLayerUSD))
	for k, v := range disk.ByLayerUSD {
		g.byLayerUSD[k] = v
	}
	g.activeReservations = make(map[string]persistedReservation, len(disk.ActiveReservations))
	for id, res := range disk.ActiveReservations {
		g.activeReservations[id] = res
	}
	g.pruneReservationsLocked()
	return true
}

func (g *CostGuard) probeWritableLocked() {
	if g.ledgerPath == "" || g.durableUnavailable {
		return
	}
	if !ledgerLockSupported {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: cross-process ledger locking unsupported on this platform, disabling paid retrieval for ledger %q", g.ledgerPath)
		return
	}
	dir := filepath.Dir(g.ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: ledger dir %q unwritable, disabling paid retrieval: %v", dir, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".retrieval-cost-probe-*.tmp")
	if err != nil {
		g.durableUnavailable = true
		log.Printf("veriforge retrieval cost-guard: ledger dir %q not writable, disabling paid retrieval: %v", dir, err)
		return
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpName)
}

func (g *CostGuard) saveLocked() error {
	if g.ledgerPath == "" {
		return nil
	}
	dir := filepath.Dir(g.ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload := costLedgerDisk{
		Month:              g.month,
		SpentUSD:           math.Round(g.spentUSD*1e8) / 1e8,
		ByLayerUSD:         g.byLayerUSD,
		ActiveReservations: g.activeReservations,
		AlertEmitted:       g.alertEmitted,
		UpdatedAt:          g.nowFn().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".retrieval-cost-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, g.ledgerPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// FormatCostUSD formats small USD amounts cleanly for logs and reports.
func FormatCostUSD(usd float64) string {
	return fmt.Sprintf("$%.6f", usd)
}
