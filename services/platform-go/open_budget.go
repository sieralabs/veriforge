package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Global abuse budget for unauthenticated open reviews.
//
// The per-IP sliding-window limiter alone does not bound total model spend:
// an attacker rotating source IPs gets a fresh per-IP allowance per address.
// This budget caps anonymous open reviews globally (hourly and daily) and
// bounds anonymous in-flight concurrency globally and per IP, so IP rotation
// cannot burn unbounded LLM quota. Authenticated API-key requests and
// allowlisted operator addresses bypass this budget (authenticated requests
// keep their existing per-IP limit and monthly plan quota; the GitHub App
// path never enters this handler and keeps its own per-hour cap).
//
// Charges are reserved at admission, before input preparation, and refunded
// when a submission never becomes a review job (invalid body, preparation
// failure, duplicate of an in-flight job, queue rejection). A charge stands
// once a new job is admitted, even if that job later fails, because model
// work may already have been spent on it.
//
// When VERIFORGE_OPEN_BUDGET_STATE_PATH is set (staging Compose sets it
// inside the persistent dataset volume), charge timestamps are persisted
// atomically (write-temp, fsync, rename, fsync-dir, mode 0600) on every
// reserve/refund, so the hourly/daily caps survive container recreates.
// Without a state path the budget is process-local and a restart resets it;
// that mode is for local development only. In-flight concurrency is always
// process-local: after a restart, jobs resumed from durable lifecycle state
// are not counted until they finish, so concurrency can briefly undercount.
// A corrupt or unwritable state file fails closed for anonymous requests
// (503 open_budget_unavailable) rather than silently resetting the budget;
// authenticated and allowlisted traffic is unaffected.
//
// Proof-of-work / Turnstile-style challenges are deliberately not required:
// they would break the documented no-signup CLI/API/demo flow. The budget
// bounds total spend without any client change; a challenge token can be
// layered later as an admission alternative that raises a caller's share of
// the same global budget, never as a replacement for the global cap.
const (
	defaultOpenBudgetHourly            = 60
	defaultOpenBudgetDaily             = 300
	defaultOpenBudgetGlobalConcurrency = 8
	defaultOpenBudgetPerIPConcurrency  = 2
	maxOpenBudgetLimit                 = 1000000
	openBudgetConcurrencyRetryAfter    = 30 * time.Second
)

type openBudgetStatus struct {
	HourlyLimit     int
	HourlyRemaining int
	DailyLimit      int
	DailyRemaining  int
}

type openBudgetDenial struct {
	status     int
	code       string
	message    string
	retryAfter time.Duration
	budget     openBudgetStatus
}

type openBudgetReservation struct {
	id     uint64
	ip     string
	at     time.Time
	jobID  string
	shared bool // jobID was already in flight under another reservation
	done   bool
}

type openBudget struct {
	mu                sync.Mutex
	hourlyLimit       int
	dailyLimit        int
	globalConcurrency int
	perIPConcurrency  int
	path              string
	charges           []time.Time
	pending           map[uint64]string
	inFlight          map[string]string
	nextID            uint64
	now               func() time.Time
	loadErr           error
}

func openBudgetLimitFromEnv(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 || parsed > maxOpenBudgetLimit {
		return fallback
	}
	return parsed
}

func newOpenBudgetFromEnv() *openBudget {
	budget := &openBudget{
		hourlyLimit:       openBudgetLimitFromEnv("VERIFORGE_OPEN_BUDGET_HOURLY", defaultOpenBudgetHourly),
		dailyLimit:        openBudgetLimitFromEnv("VERIFORGE_OPEN_BUDGET_DAILY", defaultOpenBudgetDaily),
		globalConcurrency: openBudgetLimitFromEnv("VERIFORGE_OPEN_BUDGET_GLOBAL_CONCURRENCY", defaultOpenBudgetGlobalConcurrency),
		perIPConcurrency:  openBudgetLimitFromEnv("VERIFORGE_OPEN_BUDGET_PER_IP_CONCURRENCY", defaultOpenBudgetPerIPConcurrency),
		path:              strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_BUDGET_STATE_PATH")),
		pending:           make(map[uint64]string),
		inFlight:          make(map[string]string),
		now:               func() time.Time { return time.Now().UTC() },
	}
	if budget.path != "" {
		if err := budget.load(); err != nil {
			budget.loadErr = err
			log.Printf("veriforge platform: open budget state unavailable, anonymous open reviews fail closed: %s", sanitizeForLog(err.Error()))
		}
	}
	return budget
}

type openBudgetStateFile struct {
	Version int     `json:"version"`
	Charges []int64 `json:"charges_unix_nano"`
}

func (b *openBudget) load() error {
	info, err := os.Lstat(b.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("open budget state path is not a regular file")
	}
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return err
	}
	var state openBudgetStateFile
	if err := json.Unmarshal(raw, &state); err != nil {
		return fmt.Errorf("open budget state is corrupt: %w", err)
	}
	if state.Version != 1 {
		return fmt.Errorf("open budget state version %d is unsupported", state.Version)
	}
	now := b.now()
	for _, nano := range state.Charges {
		at := time.Unix(0, nano).UTC()
		if at.After(now.Add(-24*time.Hour)) && !at.After(now.Add(time.Hour)) {
			b.charges = append(b.charges, at)
		}
	}
	sort.Slice(b.charges, func(i, j int) bool { return b.charges[i].Before(b.charges[j]) })
	return nil
}

// persistLocked atomically rewrites the state file. Caller holds b.mu.
func (b *openBudget) persistLocked() error {
	if b.path == "" {
		return nil
	}
	dir := filepath.Dir(b.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(b.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("open budget state path is a symlink")
	}
	state := openBudgetStateFile{Version: 1, Charges: make([]int64, 0, len(b.charges))}
	for _, at := range b.charges {
		state.Charges = append(state.Charges, at.UnixNano())
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".open-budget-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, b.path); err != nil {
		return err
	}
	dirHandle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer dirHandle.Close()
	return dirHandle.Sync()
}

func (b *openBudget) pruneLocked(now time.Time) {
	cutoff := now.Add(-24 * time.Hour)
	kept := b.charges[:0]
	for _, at := range b.charges {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	b.charges = kept
}

func (b *openBudget) statusLocked(now time.Time) openBudgetStatus {
	hourlyUsed := 0
	for _, at := range b.charges {
		if at.After(now.Add(-time.Hour)) {
			hourlyUsed++
		}
	}
	status := openBudgetStatus{HourlyLimit: b.hourlyLimit, DailyLimit: b.dailyLimit}
	if b.hourlyLimit > 0 {
		status.HourlyRemaining = max(b.hourlyLimit-hourlyUsed, 0)
	}
	if b.dailyLimit > 0 {
		status.DailyRemaining = max(b.dailyLimit-len(b.charges), 0)
	}
	return status
}

func (b *openBudget) concurrencyLocked(ip string) (global, perIP int) {
	for _, owner := range b.pending {
		global++
		if owner == ip {
			perIP++
		}
	}
	for _, owner := range b.inFlight {
		global++
		if owner == ip {
			perIP++
		}
	}
	return global, perIP
}

// reserve charges one anonymous review against the global budget and holds
// one concurrency slot until release or job finish.
func (b *openBudget) reserve(ip string) (*openBudgetReservation, *openBudgetDenial) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(now)
	status := b.statusLocked(now)
	if b.loadErr != nil {
		return nil, &openBudgetDenial{status: http.StatusServiceUnavailable, code: "open_budget_unavailable", message: "anonymous open review budget state is unavailable; sign in or use an API key, or retry later", retryAfter: time.Minute, budget: status}
	}
	global, perIP := b.concurrencyLocked(ip)
	if b.perIPConcurrency > 0 && perIP >= b.perIPConcurrency {
		return nil, &openBudgetDenial{status: http.StatusTooManyRequests, code: "open_concurrency_limit", message: "too many anonymous open reviews are already in flight from this IP; wait for one to finish or sign in with an API key", retryAfter: openBudgetConcurrencyRetryAfter, budget: status}
	}
	if b.globalConcurrency > 0 && global >= b.globalConcurrency {
		return nil, &openBudgetDenial{status: http.StatusTooManyRequests, code: "open_concurrency_limit", message: "too many anonymous open reviews are already in flight; retry shortly or sign in with an API key", retryAfter: openBudgetConcurrencyRetryAfter, budget: status}
	}
	if b.hourlyLimit > 0 {
		var oldestHourly time.Time
		hourlyUsed := 0
		for _, at := range b.charges {
			if at.After(now.Add(-time.Hour)) {
				if hourlyUsed == 0 {
					oldestHourly = at
				}
				hourlyUsed++
			}
		}
		if hourlyUsed >= b.hourlyLimit {
			retryAfter := oldestHourly.Add(time.Hour).Sub(now)
			if retryAfter < time.Second {
				retryAfter = time.Second
			}
			return nil, &openBudgetDenial{status: http.StatusTooManyRequests, code: "open_budget_exhausted_hourly", message: "the global hourly budget for anonymous open reviews is exhausted; retry after the window resets or sign in with an API key", retryAfter: retryAfter, budget: status}
		}
	}
	if b.dailyLimit > 0 && len(b.charges) >= b.dailyLimit {
		retryAfter := b.charges[0].Add(24 * time.Hour).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return nil, &openBudgetDenial{status: http.StatusTooManyRequests, code: "open_budget_exhausted_daily", message: "the global daily budget for anonymous open reviews is exhausted; retry after the window resets or sign in with an API key", retryAfter: retryAfter, budget: status}
	}
	b.nextID++
	reservation := &openBudgetReservation{id: b.nextID, ip: ip, at: now}
	b.charges = append(b.charges, now)
	b.pending[reservation.id] = ip
	if err := b.persistLocked(); err != nil {
		b.charges = b.charges[:len(b.charges)-1]
		delete(b.pending, reservation.id)
		log.Printf("veriforge platform: could not persist open budget charge, failing closed: %s", sanitizeForLog(err.Error()))
		return nil, &openBudgetDenial{status: http.StatusServiceUnavailable, code: "open_budget_unavailable", message: "anonymous open review budget state is unavailable; sign in or use an API key, or retry later", retryAfter: time.Minute, budget: status}
	}
	return reservation, nil
}

func (b *openBudget) status() openBudgetStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(now)
	return b.statusLocked(now)
}

// attachJob binds the reservation's concurrency slot to an admitted job ID
// before submission, so the finish listener can release it exactly once.
func (b *openBudget) attachJob(reservation *openBudgetReservation, jobID string) {
	if reservation == nil || jobID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if reservation.done {
		return
	}
	delete(b.pending, reservation.id)
	reservation.jobID = jobID
	if _, exists := b.inFlight[jobID]; exists {
		reservation.shared = true
		return
	}
	b.inFlight[jobID] = reservation.ip
}

// release drops the concurrency slot. With refund=true the budget charge is
// also returned (the submission never became a new review job).
func (b *openBudget) release(reservation *openBudgetReservation, refund bool) {
	if reservation == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if reservation.done {
		return
	}
	reservation.done = true
	delete(b.pending, reservation.id)
	if reservation.jobID != "" && !reservation.shared {
		delete(b.inFlight, reservation.jobID)
	}
	if !refund {
		return
	}
	for index := len(b.charges) - 1; index >= 0; index-- {
		if b.charges[index].Equal(reservation.at) {
			b.charges = append(b.charges[:index], b.charges[index+1:]...)
			break
		}
	}
	if err := b.persistLocked(); err != nil {
		// The in-memory refund stands; a stale persisted charge only makes
		// the budget stricter after a restart, never looser.
		log.Printf("veriforge platform: could not persist open budget refund: %s", sanitizeForLog(err.Error()))
	}
}

// finish releases the in-flight slot for a terminal job.
func (b *openBudget) finish(jobID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.inFlight, jobID)
}

func setOpenBudgetHeaders(w http.ResponseWriter, status openBudgetStatus) {
	if status.HourlyLimit > 0 {
		w.Header().Set("X-Veriforge-Open-Budget-Hourly-Limit", strconv.Itoa(status.HourlyLimit))
		w.Header().Set("X-Veriforge-Open-Budget-Hourly-Remaining", strconv.Itoa(status.HourlyRemaining))
	}
	if status.DailyLimit > 0 {
		w.Header().Set("X-Veriforge-Open-Budget-Daily-Limit", strconv.Itoa(status.DailyLimit))
		w.Header().Set("X-Veriforge-Open-Budget-Daily-Remaining", strconv.Itoa(status.DailyRemaining))
	}
}
