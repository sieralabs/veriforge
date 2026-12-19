package outcomebank

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	storeSchemaVersion = 1

	DefaultRawRetentionDays         = 90
	DefaultAggregateRetentionMonths = 24
	DefaultMaxRawRecords            = 50000

	maxRawRetentionDays         = 365
	maxAggregateRetentionMonths = 120
	maxPatternTallies           = 50000
)

// StoreConfig configures durable storage and retention for the Outcome Bank.
type StoreConfig struct {
	Path                     string
	RawRetentionDays         int
	AggregateRetentionMonths int
	MaxRawRecords            int
	IncludeDogfoodSeed       bool
	Now                      func() time.Time
}

// StoreConfigFromEnv reads Outcome Bank persistence and retention settings from
// environment variables. When VERIFORGE_OUTCOME_BANK_PATH is unset but
// VERIFORGE_EVAL_DATASET_DIR is configured (as in staging/production Compose),
// the store defaults to <VERIFORGE_EVAL_DATASET_DIR>/outcome-bank/outcome-bank.json
// so outcome records survive container recreates without polluting root-level
// eval-dataset entry scans.
func StoreConfigFromEnv(getenv func(string) string) StoreConfig {
	cfg := StoreConfig{
		RawRetentionDays:         DefaultRawRetentionDays,
		AggregateRetentionMonths: DefaultAggregateRetentionMonths,
		MaxRawRecords:            DefaultMaxRawRecords,
		IncludeDogfoodSeed:       true,
	}
	if getenv == nil {
		return cfg
	}
	path := strings.TrimSpace(getenv("VERIFORGE_OUTCOME_BANK_PATH"))
	if path == "" {
		if dir := strings.TrimSpace(getenv("VERIFORGE_EVAL_DATASET_DIR")); dir != "" {
			path = filepath.Join(dir, "outcome-bank", "outcome-bank.json")
		}
	}
	cfg.Path = path

	if raw := strings.TrimSpace(getenv("VERIFORGE_OUTCOME_RAW_RETENTION_DAYS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= maxRawRetentionDays {
			cfg.RawRetentionDays = parsed
		}
	}
	if raw := strings.TrimSpace(getenv("VERIFORGE_OUTCOME_AGGREGATE_RETENTION_MONTHS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 && parsed <= maxAggregateRetentionMonths {
			cfg.AggregateRetentionMonths = parsed
		}
	}
	return cfg
}

// RetentionPolicy documents the active retention windows exposed in public stats.
type RetentionPolicy struct {
	RawRetentionDays         int `json:"raw_retention_days"`
	AggregateRetentionMonths int `json:"aggregate_retention_months"`
}

// MonthlyRollup stores counts-only aggregates for raw records that have aged
// past RawRetentionDays. Rollups are retained for AggregateRetentionMonths (24m).
// RolledUpKeys tracks short SHA-256 prefixes of deduplication keys folded into
// this bucket so resubmitting a previously rolled-up finding cannot double-count.
type MonthlyRollup struct {
	Month          string                  `json:"month"` // YYYY-MM (UTC)
	Total          int                     `json:"total"`
	ByOutcome      map[string]int          `json:"by_outcome"`
	ByCategory     map[string]int          `json:"by_category"`
	ByLanguage     map[string]int          `json:"by_language"`
	BySource       map[string]int          `json:"by_source"`
	PatternTallies map[string]PatternTally `json:"pattern_tallies,omitempty"`
	RolledUpKeys   []string                `json:"rolled_up_keys,omitempty"`
}

// AggregateStats is the public, aggregate-only view of the Outcome Bank.
// No source code, finding fingerprints, repositories, or user identifiers are
// ever included.
type AggregateStats struct {
	Bank             string          `json:"bank"`
	Available        bool            `json:"available"`
	Total            int             `json:"total"`
	DecidedTotal     int             `json:"decided_total"`
	AcceptanceRate   float64         `json:"acceptance_rate"`
	ByOutcome        map[string]int  `json:"by_outcome"`
	ByCategory       map[string]int  `json:"by_category"`
	ByLanguage       map[string]int  `json:"by_language"`
	BySource         map[string]int  `json:"by_source"`
	WeightedPatterns int             `json:"weighted_patterns"`
	WeightsEnabled   bool            `json:"weights_enabled"`
	RetentionPolicy  RetentionPolicy `json:"retention_policy"`
	UpdatedAt        string          `json:"updated_at,omitempty"`
}

type persistedStore struct {
	SchemaVersion  int                       `json:"schema_version"`
	DogfoodSeeded  bool                      `json:"dogfood_seeded"`
	UpdatedAt      time.Time                 `json:"updated_at,omitempty"`
	Records        []OutcomeRecord           `json:"records"`
	MonthlyRollups map[string]*MonthlyRollup `json:"monthly_rollups,omitempty"`
}

// Store manages durable Outcome Bank records, retention rollups, public
// aggregate statistics, and O(1) pattern weight lookups. Safe for concurrent use.
type Store struct {
	mu                       sync.RWMutex
	path                     string
	rawRetentionDays         int
	aggregateRetentionMonths int
	maxRawRecords            int
	now                      func() time.Time

	dogfoodSeeded  bool
	updatedAt      time.Time
	records        []OutcomeRecord
	byDedupeKey    map[string]int
	rolledUpKeySet map[string]struct{}
	monthlyRollups map[string]*MonthlyRollup
	patternTallies map[string]PatternTally
}

// OpenStore initializes an Outcome Bank store from cfg. If cfg.Path exists,
// its records and rollups are loaded; otherwise an empty store is created and
// optionally seeded with embedded dogfood history.
func OpenStore(cfg StoreConfig) (*Store, error) {
	rawDays := cfg.RawRetentionDays
	if rawDays < 1 || rawDays > maxRawRetentionDays {
		rawDays = DefaultRawRetentionDays
	}
	aggMonths := cfg.AggregateRetentionMonths
	if aggMonths < 1 || aggMonths > maxAggregateRetentionMonths {
		aggMonths = DefaultAggregateRetentionMonths
	}
	maxRaw := cfg.MaxRawRecords
	if maxRaw < 1 {
		maxRaw = DefaultMaxRawRecords
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	s := &Store{
		path:                     strings.TrimSpace(cfg.Path),
		rawRetentionDays:         rawDays,
		aggregateRetentionMonths: aggMonths,
		maxRawRecords:            maxRaw,
		now:                      nowFn,
		byDedupeKey:              make(map[string]int),
		rolledUpKeySet:           make(map[string]struct{}),
		monthlyRollups:           make(map[string]*MonthlyRollup),
		patternTallies:           make(map[string]PatternTally),
	}

	fileExisted := false
	if s.path != "" {
		existed, err := s.loadLocked()
		if err != nil {
			return nil, err
		}
		fileExisted = existed
	}

	dirty := false
	if cfg.IncludeDogfoodSeed && !s.dogfoodSeeded {
		seeds, err := SeedRecords()
		if err != nil {
			return nil, err
		}
		for _, rec := range seeds {
			key := rec.DedupeKey()
			if _, exists := s.byDedupeKey[key]; exists {
				continue
			}
			s.byDedupeKey[key] = len(s.records)
			s.records = append(s.records, cloneRecord(rec))
			if rec.Timestamp.After(s.updatedAt) {
				s.updatedAt = rec.Timestamp.UTC()
			}
		}
		s.dogfoodSeeded = true
		dirty = true
	}

	if s.applyRetentionLocked(s.now()) {
		dirty = true
	}
	s.rebuildDerivedLocked()

	if s.path != "" && (dirty || !fileExisted) {
		if err := s.persistLocked(); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// Record validates and durably persists an OutcomeRecord. Submitting a second
// outcome for the same (finding_fingerprint, actor_hash) updates the existing
// record in place so aggregate counts are not inflated by retries or edits.
// Returns the stored record, whether an existing record was updated, and any error.
func (s *Store) Record(rec OutcomeRecord) (OutcomeRecord, bool, error) {
	if s == nil {
		return OutcomeRecord{}, false, errors.New("outcome bank store is unavailable")
	}
	if rec.Version == 0 {
		rec.Version = RecordVersion
	}
	if rec.Timestamp.IsZero() {
		rec.Timestamp = s.now().UTC()
	} else {
		rec.Timestamp = rec.Timestamp.UTC()
	}
	if rec.ID == "" {
		id, err := GenerateID()
		if err != nil {
			return OutcomeRecord{}, false, fmt.Errorf("generate outcome id: %w", err)
		}
		rec.ID = id
	}
	if err := rec.Validate(); err != nil {
		return OutcomeRecord{}, false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	prevRecords := cloneRecords(s.records)
	prevRollups := cloneMonthlyRollups(s.monthlyRollups)
	prevUpdated := s.updatedAt

	key := rec.DedupeKey()
	keyHash := hashDedupeKey(key)
	// If this finding+actor was already folded into a retained monthly rollup,
	// treat resubmission as an idempotent duplicate so aggregate counts never
	// double-count across retention boundaries.
	if _, rolled := s.rolledUpKeySet[keyHash]; rolled {
		return cloneRecord(rec), true, nil
	}

	updated := false
	stored := cloneRecord(rec)
	if idx, exists := s.byDedupeKey[key]; exists {
		stored.ID = s.records[idx].ID
		s.records[idx] = stored
		updated = true
	} else {
		s.records = append(s.records, stored)
	}
	if stored.Timestamp.After(s.updatedAt) {
		s.updatedAt = stored.Timestamp
	} else if s.updatedAt.IsZero() {
		s.updatedAt = s.now().UTC()
	}

	s.applyRetentionLocked(s.now())
	s.rebuildDerivedLocked()

	if s.path != "" {
		if err := s.persistLocked(); err != nil {
			s.records = prevRecords
			s.monthlyRollups = prevRollups
			s.updatedAt = prevUpdated
			s.rebuildDerivedLocked()
			return OutcomeRecord{}, false, err
		}
	}
	return cloneRecord(stored), updated, nil
}

// RawRecordCount returns the number of currently retained raw outcome records.
func (s *Store) RawRecordCount() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.records)
}

// AggregateStats computes public counts-only statistics over all retained raw
// records plus rolled-up monthly aggregates within the 24-month window.
func (s *Store) AggregateStats(weightCfg WeightConfig) AggregateStats {
	agg := AggregateStats{
		Bank:      "outcome",
		Available: false,
		ByOutcome: map[string]int{
			string(OutcomeAccepted):      0,
			string(OutcomeFixed):         0,
			string(OutcomeRejected):      0,
			string(OutcomeFalsePositive): 0,
			string(OutcomeIgnored):       0,
		},
		ByCategory:     map[string]int{},
		ByLanguage:     map[string]int{},
		BySource:       map[string]int{},
		WeightsEnabled: weightCfg.Enabled,
		RetentionPolicy: RetentionPolicy{
			RawRetentionDays:         DefaultRawRetentionDays,
			AggregateRetentionMonths: DefaultAggregateRetentionMonths,
		},
	}
	if s == nil {
		return agg
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	agg.Available = true
	agg.RetentionPolicy = RetentionPolicy{
		RawRetentionDays:         s.rawRetentionDays,
		AggregateRetentionMonths: s.aggregateRetentionMonths,
	}

	minMonth := cutoffMonthKey(s.now(), s.aggregateRetentionMonths)
	for month, rollup := range s.monthlyRollups {
		if month < minMonth || rollup == nil {
			continue
		}
		agg.Total += rollup.Total
		for k, v := range rollup.ByOutcome {
			agg.ByOutcome[k] += v
		}
		for k, v := range rollup.ByCategory {
			if v > 0 {
				agg.ByCategory[k] += v
			}
		}
		for k, v := range rollup.ByLanguage {
			if v > 0 {
				agg.ByLanguage[k] += v
			}
		}
		for k, v := range rollup.BySource {
			if v > 0 {
				agg.BySource[k] += v
			}
		}
	}

	for _, rec := range s.records {
		agg.Total++
		agg.ByOutcome[string(rec.Outcome)]++
		agg.ByCategory[rec.Category]++
		agg.ByLanguage[rec.Language]++
		agg.BySource[string(rec.Source)]++
	}

	positive := agg.ByOutcome[string(OutcomeAccepted)] + agg.ByOutcome[string(OutcomeFixed)]
	negative := agg.ByOutcome[string(OutcomeRejected)] + agg.ByOutcome[string(OutcomeFalsePositive)]
	agg.DecidedTotal = positive + negative
	if agg.DecidedTotal > 0 {
		agg.AcceptanceRate = math.Round((float64(positive)/float64(agg.DecidedTotal))*10000) / 10000
	}

	minSamples := weightCfg.MinSamples
	if minSamples < 1 {
		minSamples = DefaultWeightMinSamples
	}
	for _, tally := range s.patternTallies {
		if tally.DecidedCount() >= minSamples {
			agg.WeightedPatterns++
		}
	}

	if !s.updatedAt.IsZero() {
		agg.UpdatedAt = s.updatedAt.UTC().Format(time.RFC3339)
	}
	return agg
}

// PatternWeight returns the clamped outcome ranking multiplier for patternID.
// When cfg.Enabled is false, the store is nil, or the pattern has fewer than
// cfg.MinSamples decided outcomes, it returns 1.0 (neutral).
func (s *Store) PatternWeight(patternID string, cfg WeightConfig) float64 {
	if s == nil || !cfg.Enabled || patternID == "" {
		return 1.0
	}
	s.mu.RLock()
	tally, ok := s.patternTallies[strings.ToLower(strings.TrimSpace(patternID))]
	s.mu.RUnlock()
	if !ok {
		return 1.0
	}
	return ComputeMultiplier(tally, cfg)
}

// PatternWeightsSnapshot returns a copy of all non-neutral pattern multipliers
// under cfg. Useful for tests and diagnostics.
func (s *Store) PatternWeightsSnapshot(cfg WeightConfig) map[string]float64 {
	out := make(map[string]float64)
	if s == nil || !cfg.Enabled {
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, tally := range s.patternTallies {
		if mult := ComputeMultiplier(tally, cfg); mult != 1.0 {
			out[id] = mult
		}
	}
	return out
}

func (s *Store) applyRetentionLocked(now time.Time) bool {
	changed := false
	rawCutoff := now.UTC().Add(-time.Duration(s.rawRetentionDays) * 24 * time.Hour)

	kept := make([]OutcomeRecord, 0, len(s.records))
	for _, rec := range s.records {
		if rec.Timestamp.Before(rawCutoff) {
			s.foldIntoRollupLocked(rec)
			changed = true
			continue
		}
		kept = append(kept, rec)
	}
	if len(kept) > s.maxRawRecords {
		sort.SliceStable(kept, func(i, j int) bool {
			return kept[i].Timestamp.Before(kept[j].Timestamp)
		})
		overflow := len(kept) - s.maxRawRecords
		for i := 0; i < overflow; i++ {
			s.foldIntoRollupLocked(kept[i])
		}
		kept = kept[overflow:]
		changed = true
	}
	s.records = kept

	minMonth := cutoffMonthKey(now.UTC(), s.aggregateRetentionMonths)
	for month := range s.monthlyRollups {
		if month < minMonth {
			delete(s.monthlyRollups, month)
			changed = true
		}
	}
	return changed
}

func (s *Store) foldIntoRollupLocked(rec OutcomeRecord) {
	month := rec.Timestamp.UTC().Format("2006-01")
	rollup, ok := s.monthlyRollups[month]
	if !ok || rollup == nil {
		rollup = &MonthlyRollup{
			Month:          month,
			ByOutcome:      map[string]int{},
			ByCategory:     map[string]int{},
			ByLanguage:     map[string]int{},
			BySource:       map[string]int{},
			PatternTallies: map[string]PatternTally{},
		}
		s.monthlyRollups[month] = rollup
	}
	rollup.Total++
	rollup.ByOutcome[string(rec.Outcome)]++
	rollup.ByCategory[rec.Category]++
	rollup.ByLanguage[rec.Language]++
	rollup.BySource[string(rec.Source)]++
	for _, pid := range rec.PatternIDs {
		if len(rollup.PatternTallies) >= maxPatternTallies {
			if _, exists := rollup.PatternTallies[pid]; !exists {
				continue
			}
		}
		tally := rollup.PatternTallies[pid]
		tally.Add(rec.Outcome)
		rollup.PatternTallies[pid] = tally
	}
	keyHash := hashDedupeKey(rec.DedupeKey())
	if _, exists := s.rolledUpKeySet[keyHash]; !exists && len(rollup.RolledUpKeys) < s.maxRawRecords {
		rollup.RolledUpKeys = append(rollup.RolledUpKeys, keyHash)
		s.rolledUpKeySet[keyHash] = struct{}{}
	}
}

func hashDedupeKey(key string) string {
	sum := sha256.Sum256([]byte("veriforge:dedupe:v1:" + key))
	return hex.EncodeToString(sum[:16])
}

func (s *Store) rebuildDerivedLocked() {
	s.byDedupeKey = make(map[string]int, len(s.records))
	s.rolledUpKeySet = make(map[string]struct{})
	s.patternTallies = make(map[string]PatternTally)

	minMonth := cutoffMonthKey(s.now().UTC(), s.aggregateRetentionMonths)
	for month, rollup := range s.monthlyRollups {
		if month < minMonth || rollup == nil {
			continue
		}
		for _, kh := range rollup.RolledUpKeys {
			if kh != "" {
				s.rolledUpKeySet[kh] = struct{}{}
			}
		}
		for pid, tally := range rollup.PatternTallies {
			cur := s.patternTallies[pid]
			cur.Merge(tally)
			s.patternTallies[pid] = cur
		}
	}

	for i, rec := range s.records {
		s.byDedupeKey[rec.DedupeKey()] = i
		for _, pid := range rec.PatternIDs {
			cur := s.patternTallies[pid]
			cur.Add(rec.Outcome)
			s.patternTallies[pid] = cur
		}
	}
}

func cutoffMonthKey(now time.Time, retentionMonths int) string {
	if retentionMonths < 1 {
		retentionMonths = DefaultAggregateRetentionMonths
	}
	// Keep retentionMonths inclusive of the current UTC month.
	firstOfMonth := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	cutoff := firstOfMonth.AddDate(0, -(retentionMonths - 1), 0)
	return cutoff.Format("2006-01")
}

func (s *Store) loadLocked() (bool, error) {
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat outcome bank store: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("outcome bank store path must not be a symlink")
	}
	if info.IsDir() {
		return false, errors.New("outcome bank store path must be a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(s.path, 0o600); err != nil {
			return false, fmt.Errorf("tighten outcome bank store permissions to 0600: %w", err)
		}
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, fmt.Errorf("read outcome bank store: %w", err)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var disk persistedStore
	if err := json.Unmarshal(data, &disk); err != nil {
		return false, fmt.Errorf("decode outcome bank store: %w", err)
	}
	if disk.SchemaVersion != storeSchemaVersion {
		return false, fmt.Errorf("unsupported outcome bank schema version %d", disk.SchemaVersion)
	}

	s.dogfoodSeeded = disk.DogfoodSeeded
	s.updatedAt = disk.UpdatedAt.UTC()
	s.records = make([]OutcomeRecord, 0, len(disk.Records))
	s.byDedupeKey = make(map[string]int, len(disk.Records))
	for _, rec := range disk.Records {
		if err := rec.Validate(); err != nil {
			continue
		}
		key := rec.DedupeKey()
		if idx, dup := s.byDedupeKey[key]; dup {
			s.records[idx] = cloneRecord(rec)
			continue
		}
		s.byDedupeKey[key] = len(s.records)
		s.records = append(s.records, cloneRecord(rec))
	}

	s.monthlyRollups = make(map[string]*MonthlyRollup, len(disk.MonthlyRollups))
	for month, rollup := range disk.MonthlyRollups {
		if rollup == nil || !validMonthKey(month) || rollup.Total < 0 {
			continue
		}
		cp := cloneMonthlyRollup(rollup)
		cp.Month = month
		s.monthlyRollups[month] = cp
	}
	return true, nil
}

func validMonthKey(month string) bool {
	if len(month) != 7 || month[4] != '-' {
		return false
	}
	_, err := time.Parse("2006-01", month)
	return err == nil
}

func (s *Store) persistLocked() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("outcome bank store path must not be a symlink")
		}
		if info.IsDir() {
			return errors.New("outcome bank store path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat outcome bank store: %w", err)
	}

	disk := persistedStore{
		SchemaVersion:  storeSchemaVersion,
		DogfoodSeeded:  s.dogfoodSeeded,
		UpdatedAt:      s.updatedAt.UTC(),
		Records:        s.records,
		MonthlyRollups: s.monthlyRollups,
	}
	if disk.Records == nil {
		disk.Records = []OutcomeRecord{}
	}
	payload, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("encode outcome bank store: %w", err)
	}
	payload = append(payload, '\n')
	return writeFileAtomic0600(s.path, payload)
}

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create outcome bank dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".outcome-bank-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp outcome bank file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp outcome bank file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp outcome bank file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp outcome bank file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp outcome bank file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename outcome bank file: %w", err)
	}
	cleanup = false
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open outcome bank dir for sync: %w", err)
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return fmt.Errorf("sync outcome bank dir: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close outcome bank dir: %w", closeErr)
	}
	return nil
}

func cloneRecord(in OutcomeRecord) OutcomeRecord {
	out := in
	if len(in.PatternIDs) > 0 {
		out.PatternIDs = append([]string(nil), in.PatternIDs...)
	}
	return out
}

func cloneRecords(in []OutcomeRecord) []OutcomeRecord {
	out := make([]OutcomeRecord, len(in))
	for i, rec := range in {
		out[i] = cloneRecord(rec)
	}
	return out
}

func cloneMonthlyRollup(in *MonthlyRollup) *MonthlyRollup {
	if in == nil {
		return nil
	}
	out := &MonthlyRollup{
		Month:          in.Month,
		Total:          in.Total,
		ByOutcome:      make(map[string]int, len(in.ByOutcome)),
		ByCategory:     make(map[string]int, len(in.ByCategory)),
		ByLanguage:     make(map[string]int, len(in.ByLanguage)),
		BySource:       make(map[string]int, len(in.BySource)),
		PatternTallies: make(map[string]PatternTally, len(in.PatternTallies)),
	}
	for k, v := range in.ByOutcome {
		out.ByOutcome[k] = v
	}
	for k, v := range in.ByCategory {
		out.ByCategory[k] = v
	}
	for k, v := range in.ByLanguage {
		out.ByLanguage[k] = v
	}
	for k, v := range in.BySource {
		out.BySource[k] = v
	}
	for k, v := range in.PatternTallies {
		out.PatternTallies[k] = v
	}
	if len(in.RolledUpKeys) > 0 {
		out.RolledUpKeys = append([]string(nil), in.RolledUpKeys...)
	}
	return out
}

func cloneMonthlyRollups(in map[string]*MonthlyRollup) map[string]*MonthlyRollup {
	out := make(map[string]*MonthlyRollup, len(in))
	for k, v := range in {
		out[k] = cloneMonthlyRollup(v)
	}
	return out
}
