package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func writeSnapshot(t *testing.T, snap secBankSnapshot, key []byte) string {
	t.Helper()
	if len(key) > 0 {
		body, err := canonicalSnapshotBytes(snap)
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, key)
		mac.Write(body)
		snap.Signature = hex.EncodeToString(mac.Sum(nil))
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sec-bank.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func sampleSnapshot() secBankSnapshot {
	return secBankSnapshot{
		Version:   1,
		UpdatedAt: "2026-12-19T06:31:00Z",
		Security: bankAggregate{
			Bank:       "security",
			Total:      620,
			ByCategory: map[string]int{"injection": 76, "auth": 81, "other": 463},
			ByAuthor:   map[string]int{"human": 620},
			BySource:   map[string]int{"ghsa": 616, "review-comment": 4},
			Indexed:    620,
			IndexTotal: 620,
			Coverage:   "620/620",
			Waves:      []bankWaveStat{{Wave: 13, Curated: 48, TotalAfter: 620}},
			WaveCount:  13,
		},
	}
}

func TestLoadSecBankAggregateSigned(t *testing.T) {
	key := []byte("test-key")
	keyPath := filepath.Join(t.TempDir(), "hmac.key")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFORGE_SEC_BANK_STATS_PATH", writeSnapshot(t, sampleSnapshot(), key))
	t.Setenv("VERIFORGE_SEC_BANK_STATS_HMAC_KEY_FILE", keyPath)
	agg := loadSecBankAggregate()
	if !agg.Available || agg.Total != 620 || agg.WaveCount != 13 || agg.Coverage != "620/620" {
		t.Fatalf("unexpected aggregate: %+v", agg)
	}
}

func TestLoadSecBankAggregateRejectsBadSignature(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "hmac.key")
	if err := os.WriteFile(keyPath, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := sampleSnapshot()
	snap.Signature = "deadbeef"
	t.Setenv("VERIFORGE_SEC_BANK_STATS_PATH", writeSnapshot(t, snap, nil))
	t.Setenv("VERIFORGE_SEC_BANK_STATS_HMAC_KEY_FILE", keyPath)
	if agg := loadSecBankAggregate(); agg.Available {
		t.Fatalf("bad signature must be unavailable: %+v", agg)
	}
}

func TestLoadSecBankAggregateMissingFile(t *testing.T) {
	t.Setenv("VERIFORGE_SEC_BANK_STATS_PATH", filepath.Join(t.TempDir(), "nope.json"))
	t.Setenv("VERIFORGE_SEC_BANK_STATS_HMAC_KEY_FILE", "")
	if agg := loadSecBankAggregate(); agg.Available {
		t.Fatalf("missing snapshot must be unavailable: %+v", agg)
	}
}

func TestBankStatsHandlerAggregatesOnly(t *testing.T) {
	t.Setenv("VERIFORGE_SEC_BANK_STATS_PATH", writeSnapshot(t, sampleSnapshot(), nil))
	t.Setenv("VERIFORGE_SEC_BANK_STATS_HMAC_KEY_FILE", "")
	rec := httptest.NewRecorder()
	bankStatsHandler()(rec, httptest.NewRequest(http.MethodGet, "/v1/open/bank-stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body struct {
		BugBank      bankAggregate `json:"bug_bank"`
		SecurityBank bankAggregate `json:"security_bank"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.SecurityBank.Total != 620 || !body.SecurityBank.Available {
		t.Fatalf("security bank: %+v", body.SecurityBank)
	}
	if body.BugBank.Total <= 0 || !body.BugBank.Available {
		t.Fatalf("bug bank: %+v", body.BugBank)
	}
	if body.BugBank.UpdatedAt == "" {
		t.Fatalf("bug bank updated_at must be set from latest adjudicated provenance: %+v", body.BugBank)
	}
}
