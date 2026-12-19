package outcomebank

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSeedRecordsValidAndMetadataOnly(t *testing.T) {
	seeds, err := SeedRecords()
	if err != nil {
		t.Fatalf("SeedRecords failed: %v", err)
	}
	if len(seeds) != 45 {
		t.Fatalf("expected 45 verifiable dogfood seed records, got %d", len(seeds))
	}
	for _, rec := range seeds {
		if err := rec.Validate(); err != nil {
			t.Fatalf("seed %s invalid: %v", rec.ID, err)
		}
		if rec.Source != SourceSeedDogfood {
			t.Fatalf("seed %s source=%q, want seed_dogfood", rec.ID, rec.Source)
		}
	}
}

func TestRecordValidationRejectsBadFields(t *testing.T) {
	base := OutcomeRecord{
		Version:            RecordVersion,
		ID:                 DeterministicID("test", "1"),
		FindingFingerprint: HashFindingFingerprint("open-1", "a.go", 10, "bug"),
		Outcome:            OutcomeAccepted,
		PatternIDs:         []string{"pb-go-nil-deref"},
		Category:           "error-handling",
		Language:           "Go",
		ActorHash:          HashActor("user", "usr_1"),
		Timestamp:          time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
		Source:             SourceAPI,
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("base record should be valid: %v", err)
	}

	badCases := []struct {
		name   string
		mutate func(*OutcomeRecord)
	}{
		{"bad_version", func(r *OutcomeRecord) { r.Version = 2 }},
		{"bad_id", func(r *OutcomeRecord) { r.ID = "bad-id" }},
		{"non_hex_fp", func(r *OutcomeRecord) { r.FindingFingerprint = "not-a-sha256" }},
		{"uppercase_fp", func(r *OutcomeRecord) { r.FindingFingerprint = strings.ToUpper(r.FindingFingerprint) }},
		{"bad_outcome", func(r *OutcomeRecord) { r.Outcome = "maybe" }},
		{"bad_category", func(r *OutcomeRecord) { r.Category = "arbitrary-code" }},
		{"bad_language", func(r *OutcomeRecord) { r.Language = "Ruby" }},
		{"non_hex_actor", func(r *OutcomeRecord) { r.ActorHash = "owner/repo" }},
		{"zero_time", func(r *OutcomeRecord) { r.Timestamp = time.Time{} }},
		{"bad_source", func(r *OutcomeRecord) { r.Source = "unknown" }},
		{"bad_pattern_id", func(r *OutcomeRecord) { r.PatternIDs = []string{"../etc/passwd"} }},
		{"dup_pattern_id", func(r *OutcomeRecord) { r.PatternIDs = []string{"pb-a-1", "pb-a-1"} }},
		{"too_many_patterns", func(r *OutcomeRecord) {
			r.PatternIDs = []string{
				"pb-p-01", "pb-p-02", "pb-p-03", "pb-p-04", "pb-p-05",
				"pb-p-06", "pb-p-07", "pb-p-08", "pb-p-09", "pb-p-10", "pb-p-11",
			}
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := base
			rec.PatternIDs = append([]string(nil), base.PatternIDs...)
			tc.mutate(&rec)
			if err := rec.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestStorePersistenceAcrossRestartAndPermissions(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "outcome-bank.json")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	store, err := OpenStore(StoreConfig{
		Path:               storePath,
		IncludeDogfoodSeed: true,
		Now:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("OpenStore initial: %v", err)
	}

	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat store file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("expected 0600 file permissions, got %04o", mode)
	}

	before := store.AggregateStats(WeightConfig{})
	if before.Total != 45 || before.BySource[string(SourceSeedDogfood)] != 45 {
		t.Fatalf("unexpected initial seeded stats: %+v", before)
	}

	fp := HashFindingFingerprint("open-live-1", "auth.go", 42, "Missing check")
	actor := HashActor("user", "usr_0123456789abcdef")
	rec, updated, err := store.Record(OutcomeRecord{
		FindingFingerprint: fp,
		Outcome:            OutcomeAccepted,
		PatternIDs:         []string{"pb-go-auth-check"},
		Category:           "security",
		Language:           "Go",
		ActorHash:          actor,
		Source:             SourceAPI,
	})
	if err != nil {
		t.Fatalf("Record failed: %v", err)
	}
	if updated {
		t.Fatalf("expected initial insert, got updated=true")
	}

	// Upsert same finding + actor should update in place, not increment total.
	rec2, updated2, err := store.Record(OutcomeRecord{
		FindingFingerprint: fp,
		Outcome:            OutcomeFixed,
		PatternIDs:         []string{"pb-go-auth-check"},
		Category:           "security",
		Language:           "Go",
		ActorHash:          actor,
		Source:             SourceAPI,
	})
	if err != nil {
		t.Fatalf("Record upsert failed: %v", err)
	}
	if !updated2 || rec2.ID != rec.ID {
		t.Fatalf("expected in-place update preserving ID %s, got updated=%v id=%s", rec.ID, updated2, rec2.ID)
	}

	// Reopen store from disk (simulating container restart).
	reopened, err := OpenStore(StoreConfig{
		Path:               storePath,
		IncludeDogfoodSeed: true,
		Now:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("OpenStore reopen: %v", err)
	}
	after := reopened.AggregateStats(WeightConfig{})
	if after.Total != 46 {
		t.Fatalf("expected total 46 after restart (45 seed + 1 live), got %d", after.Total)
	}
	if after.ByOutcome[string(OutcomeFixed)] != before.ByOutcome[string(OutcomeFixed)]+1 {
		t.Fatalf("expected fixed count to increment by 1, before=%d after=%d",
			before.ByOutcome[string(OutcomeFixed)], after.ByOutcome[string(OutcomeFixed)])
	}
	if after.ByOutcome[string(OutcomeAccepted)] != before.ByOutcome[string(OutcomeAccepted)] {
		t.Fatalf("expected accepted count unchanged after upsert to fixed")
	}
}

func TestStoreRejectsSymlinkPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"schema_version":1,"records":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "outcome-bank.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(StoreConfig{Path: link}); err == nil {
		t.Fatalf("expected OpenStore to reject symlink path")
	}
}

func TestStoreRetentionRollupAndExpiry(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "outcome-bank.json")
	current := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	store, err := OpenStore(StoreConfig{
		Path:                     storePath,
		RawRetentionDays:         90,
		AggregateRetentionMonths: 24,
		IncludeDogfoodSeed:       false,
		Now:                      func() time.Time { return current },
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// 1) Recent record (within 90 days) -> stays raw.
	if _, _, err := store.Record(OutcomeRecord{
		FindingFingerprint: HashFindingFingerprint("j1", "a.go", 1, "recent"),
		Outcome:            OutcomeFixed,
		PatternIDs:         []string{"pb-go-p1"},
		Category:           "concurrency",
		Language:           "Go",
		ActorHash:          HashActor("user", "u1"),
		Timestamp:          current.AddDate(0, 0, -10),
		Source:             SourceCLI,
	}); err != nil {
		t.Fatal(err)
	}

	// 2) Aged record (120 days old, within 24 months) -> pruned from raw, rolled into monthly aggregate.
	if _, _, err := store.Record(OutcomeRecord{
		FindingFingerprint: HashFindingFingerprint("j2", "b.go", 2, "aged"),
		Outcome:            OutcomeFalsePositive,
		PatternIDs:         []string{"pb-go-p1"},
		Category:           "security",
		Language:           "Go",
		ActorHash:          HashActor("user", "u2"),
		Timestamp:          current.AddDate(0, 0, -120),
		Source:             SourceDashboard,
	}); err != nil {
		t.Fatal(err)
	}

	// 3) Expired record (26 months old) -> pruned from raw AND dropped from 24-month rollups.
	if _, _, err := store.Record(OutcomeRecord{
		FindingFingerprint: HashFindingFingerprint("j3", "c.go", 3, "expired"),
		Outcome:            OutcomeAccepted,
		Category:           "api-contract",
		Language:           "Go",
		ActorHash:          HashActor("user", "u3"),
		Timestamp:          current.AddDate(0, -26, 0),
		Source:             SourceAPI,
	}); err != nil {
		t.Fatal(err)
	}

	if got := store.RawRecordCount(); got != 1 {
		t.Fatalf("expected 1 raw record after retention rollup, got %d", got)
	}
	stats := store.AggregateStats(WeightConfig{})
	if stats.Total != 2 {
		t.Fatalf("expected 2 total outcomes (1 raw + 1 rolled up, 1 expired), got %d", stats.Total)
	}
	if stats.ByOutcome[string(OutcomeFixed)] != 1 || stats.ByOutcome[string(OutcomeFalsePositive)] != 1 {
		t.Fatalf("unexpected outcome breakdown: %+v", stats.ByOutcome)
	}
	if stats.AcceptanceRate != 0.5 {
		t.Fatalf("expected acceptance_rate 0.5, got %v", stats.AcceptanceRate)
	}

	// Resubmitting the already rolled-up outcome must NOT double-count.
	_, updated, err := store.Record(OutcomeRecord{
		FindingFingerprint: HashFindingFingerprint("j2", "b.go", 2, "aged"),
		Outcome:            OutcomeFalsePositive,
		Category:           "security",
		Language:           "Go",
		ActorHash:          HashActor("user", "u2"),
		Timestamp:          current,
		Source:             SourceDashboard,
	})
	if err != nil {
		t.Fatalf("resubmit rolled-up outcome: %v", err)
	}
	if !updated {
		t.Fatalf("expected resubmission of rolled-up outcome to report updated=true")
	}
	statsAfterDup := store.AggregateStats(WeightConfig{})
	if statsAfterDup.Total != 2 {
		t.Fatalf("rolled-up outcome resubmission must not double-count; got total=%d", statsAfterDup.Total)
	}

	// Reopening after loosening permissions to 0644 must tighten file back to 0600
	// and preserve rolled-up dedupe protection.
	if err := os.Chmod(storePath, 0o644); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(StoreConfig{
		Path:                     storePath,
		RawRetentionDays:         90,
		AggregateRetentionMonths: 24,
		IncludeDogfoodSeed:       false,
		Now:                      func() time.Time { return current },
	})
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("expected pre-existing file tightened to 0600 on open, got %04o", mode)
	}
	if _, updatedReopen, err := reopened.Record(OutcomeRecord{
		FindingFingerprint: HashFindingFingerprint("j2", "b.go", 2, "aged"),
		Outcome:            OutcomeFixed,
		Category:           "security",
		Language:           "Go",
		ActorHash:          HashActor("user", "u2"),
		Timestamp:          current,
		Source:             SourceDashboard,
	}); err != nil || !updatedReopen {
		t.Fatalf("expected rolled-up dedupe across restart, updated=%v err=%v", updatedReopen, err)
	}
	if got := reopened.AggregateStats(WeightConfig{}).Total; got != 2 {
		t.Fatalf("expected total 2 after restart dedupe, got %d", got)
	}
}

func TestAggregateAcceptanceRateExcludesIgnored(t *testing.T) {
	store, err := OpenStore(StoreConfig{IncludeDogfoodSeed: false})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := []Outcome{OutcomeAccepted, OutcomeFixed, OutcomeFixed, OutcomeRejected, OutcomeIgnored, OutcomeIgnored}
	for i, o := range outcomes {
		_, _, err := store.Record(OutcomeRecord{
			FindingFingerprint: HashFindingFingerprint("j", "f.ts", i, "t"),
			Outcome:            o,
			Category:           "ui-state",
			Language:           "TypeScript",
			ActorHash:          HashActor("user", "u"),
			Source:             SourceDashboard,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	stats := store.AggregateStats(WeightConfig{})
	if stats.Total != 6 {
		t.Fatalf("expected total 6, got %d", stats.Total)
	}
	if stats.DecidedTotal != 4 {
		t.Fatalf("expected decided_total 4 (excluding 2 ignored), got %d", stats.DecidedTotal)
	}
	// 3 positive (1 accepted + 2 fixed) / 4 decided = 0.75
	if stats.AcceptanceRate != 0.75 {
		t.Fatalf("expected acceptance_rate 0.75, got %v", stats.AcceptanceRate)
	}
}

func TestWeightClampMinSamplesAndFlagOff(t *testing.T) {
	cfgDefault := WeightConfigFromEnv(func(string) string { return "" })
	if cfgDefault.Enabled {
		t.Fatalf("VERIFORGE_OUTCOME_WEIGHTS_ENABLED must default to false")
	}

	store, err := OpenStore(StoreConfig{IncludeDogfoodSeed: false})
	if err != nil {
		t.Fatal(err)
	}

	// Below min_samples (4 fixed outcomes): must stay neutral 1.0 even when enabled.
	for i := 0; i < 4; i++ {
		_, _, err := store.Record(OutcomeRecord{
			FindingFingerprint: HashFindingFingerprint("job-small", "a.go", i, "t"),
			Outcome:            OutcomeFixed,
			PatternIDs:         []string{"pb-go-small"},
			Category:           "error-handling",
			Language:           "Go",
			ActorHash:          HashActor("user", "u"),
			Source:             SourceAPI,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	cfgOn := WeightConfig{Enabled: true, MinSamples: 5, MaxDelta: 0.25}
	if w := store.PatternWeight("pb-go-small", cfgOn); w != 1.0 {
		t.Fatalf("expected 1.0 below min_samples, got %v", w)
	}

	// 100 fixed outcomes -> boosted, strictly clamped <= 1.25.
	for i := 0; i < 100; i++ {
		_, _, err := store.Record(OutcomeRecord{
			FindingFingerprint: HashFindingFingerprint("job-pos", "a.go", i, "t"),
			Outcome:            OutcomeFixed,
			PatternIDs:         []string{"pb-go-good"},
			Category:           "concurrency",
			Language:           "Go",
			ActorHash:          HashActor("user", "u"),
			Source:             SourceAPI,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 100 false_positive outcomes -> penalized, strictly clamped >= 0.75.
	for i := 0; i < 100; i++ {
		_, _, err := store.Record(OutcomeRecord{
			FindingFingerprint: HashFindingFingerprint("job-neg", "a.go", i, "t"),
			Outcome:            OutcomeFalsePositive,
			PatternIDs:         []string{"pb-go-noisy"},
			Category:           "concurrency",
			Language:           "Go",
			ActorHash:          HashActor("user", "u"),
			Source:             SourceAPI,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 20 ignored outcomes -> stays neutral 1.0.
	for i := 0; i < 20; i++ {
		_, _, err := store.Record(OutcomeRecord{
			FindingFingerprint: HashFindingFingerprint("job-ign", "a.go", i, "t"),
			Outcome:            OutcomeIgnored,
			PatternIDs:         []string{"pb-go-ignored"},
			Category:           "concurrency",
			Language:           "Go",
			ActorHash:          HashActor("user", "u"),
			Source:             SourceAPI,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Flag OFF -> always 1.0 regardless of tallies.
	if w := store.PatternWeight("pb-go-good", cfgDefault); w != 1.0 {
		t.Fatalf("flag OFF must return 1.0, got %v", w)
	}
	if w := store.PatternWeight("pb-go-noisy", cfgDefault); w != 1.0 {
		t.Fatalf("flag OFF must return 1.0, got %v", w)
	}

	// Flag ON -> good boosted in (1.0, 1.25], noisy penalized in [0.75, 1.0), ignored == 1.0.
	goodW := store.PatternWeight("pb-go-good", cfgOn)
	noisyW := store.PatternWeight("pb-go-noisy", cfgOn)
	ignoredW := store.PatternWeight("pb-go-ignored", cfgOn)
	if goodW <= 1.0 || goodW > MaxWeightMultiplier {
		t.Fatalf("good weight out of (1.0, 1.25]: %v", goodW)
	}
	if noisyW >= 1.0 || noisyW < MinWeightMultiplier {
		t.Fatalf("noisy weight out of [0.75, 1.0): %v", noisyW)
	}
	if ignoredW != 1.0 {
		t.Fatalf("ignored weight must be neutral 1.0, got %v", ignoredW)
	}
}

func TestStoreConfigFromEnvUsesDedicatedSubdirectory(t *testing.T) {
	cfg := StoreConfigFromEnv(func(k string) string {
		if k == "VERIFORGE_EVAL_DATASET_DIR" {
			return "/var/lib/veriforge/eval-dataset"
		}
		return ""
	})
	want := filepath.Join("/var/lib/veriforge/eval-dataset", "outcome-bank", "outcome-bank.json")
	if cfg.Path != want {
		t.Fatalf("expected dedicated subdirectory path %q, got %q", want, cfg.Path)
	}
}
