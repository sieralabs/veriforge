package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// Aggregate-only bank statistics for the public UI.
//
// The security bank lives in a private repository. Its pipeline publishes a
// counts-only snapshot (totals, category/provenance aggregates, wave counts,
// index coverage, timestamp) to a file on the platform dataset volume; the
// public service never accesses the private repo and never serves pattern
// contents, seeds, or anything extractable. The snapshot is HMAC-SHA256
// signed when a key file is configured; an unsigned or invalid snapshot is
// treated as unavailable rather than served.

type bankWaveStat struct {
	Wave       int `json:"wave"`
	Curated    int `json:"curated"`
	TotalAfter int `json:"total_after"`
}

type bankAggregate struct {
	Bank       string         `json:"bank"`
	Total      int            `json:"total"`
	Public     *int           `json:"public,omitempty"`
	ByCategory map[string]int `json:"by_category"`
	ByAuthor   map[string]int `json:"by_author_kind"`
	BySource   map[string]int `json:"by_source_type,omitempty"`
	Indexed    int            `json:"indexed"`
	IndexTotal int            `json:"index_total"`
	Coverage   string         `json:"coverage"`
	Waves      []bankWaveStat `json:"waves,omitempty"`
	WaveCount  int            `json:"wave_count"`
	UpdatedAt  string         `json:"updated_at,omitempty"`
	Available  bool           `json:"available"`
}

type secBankSnapshot struct {
	Version   int           `json:"version"`
	UpdatedAt string        `json:"updated_at"`
	Security  bankAggregate `json:"security"`
	Signature string        `json:"signature"`
}

func secBankStatsPath() string {
	if p := strings.TrimSpace(os.Getenv("VERIFORGE_SEC_BANK_STATS_PATH")); p != "" {
		return p
	}
	return "/var/lib/veriforge/eval-dataset/bank-stats/sec-bank.json"
}

func secBankStatsKey() []byte {
	p := strings.TrimSpace(os.Getenv("VERIFORGE_SEC_BANK_STATS_HMAC_KEY_FILE"))
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return []byte(strings.TrimSpace(string(b)))
}

// canonicalSnapshotBytes is the exact byte string the publisher signs: the
// snapshot JSON with the signature field emptied, keys in struct order.
func canonicalSnapshotBytes(s secBankSnapshot) ([]byte, error) {
	s.Signature = ""
	return json.Marshal(s)
}

func verifySnapshot(s secBankSnapshot, key []byte) bool {
	if len(key) == 0 {
		return s.Signature == ""
	}
	body, err := canonicalSnapshotBytes(s)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(s.Signature)))
}

func validAggregate(a bankAggregate) bool {
	if a.Total < 0 || a.Indexed < 0 || a.IndexTotal < 0 || a.WaveCount < 0 {
		return false
	}
	sum := 0
	for _, v := range a.ByCategory {
		if v < 0 {
			return false
		}
		sum += v
	}
	if len(a.ByCategory) > 0 && sum != a.Total {
		return false
	}
	for _, m := range []map[string]int{a.ByAuthor, a.BySource} {
		for _, v := range m {
			if v < 0 {
				return false
			}
		}
	}
	return true
}

func loadSecBankAggregate() bankAggregate {
	unavailable := bankAggregate{Bank: "security", ByCategory: map[string]int{}, ByAuthor: map[string]int{}, Available: false}
	raw, err := os.ReadFile(secBankStatsPath())
	if err != nil {
		return unavailable
	}
	var snap secBankSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Version != 1 {
		return unavailable
	}
	if !verifySnapshot(snap, secBankStatsKey()) {
		return unavailable
	}
	agg := snap.Security
	if !validAggregate(agg) {
		return unavailable
	}
	agg.Bank = "security"
	agg.Available = true
	agg.UpdatedAt = snap.UpdatedAt
	if agg.ByCategory == nil {
		agg.ByCategory = map[string]int{}
	}
	if agg.ByAuthor == nil {
		agg.ByAuthor = map[string]int{}
	}
	if agg.Coverage == "" && agg.IndexTotal > 0 {
		agg.Coverage = itoa(agg.Indexed) + "/" + itoa(agg.IndexTotal)
	}
	if agg.WaveCount == 0 {
		agg.WaveCount = len(agg.Waves)
	}
	sort.Slice(agg.Waves, func(i, j int) bool { return agg.Waves[i].Wave < agg.Waves[j].Wave })
	return agg
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func bugBankAggregate() bankAggregate {
	agg := bankAggregate{Bank: "bug", ByCategory: map[string]int{}, ByAuthor: map[string]int{}, BySource: map[string]int{}, Available: false}
	entries, err := bugbank.SeedEntries()
	if err != nil {
		return agg
	}
	agg.Total = len(entries)
	agg.Indexed = len(entries)
	agg.IndexTotal = len(entries)
	agg.Coverage = itoa(len(entries)) + "/" + itoa(len(entries))
	agg.Available = true
	var latestAdjudicated time.Time
	for _, e := range entries {
		if e.Provenance != nil && e.Provenance.AdjudicatedAt != nil && e.Provenance.AdjudicatedAt.After(latestAdjudicated) {
			latestAdjudicated = *e.Provenance.AdjudicatedAt
		}
		cat := e.Category
		if cat == "" {
			cat = "uncategorized"
		}
		agg.ByCategory[cat]++
		// The seed records provenance source, not comment author kind, so
		// human/bot is honestly reported as unknown rather than invented.
		agg.ByAuthor["unknown"]++
		if e.Provenance != nil && e.Provenance.Source != "" {
			agg.BySource[e.Provenance.Source]++
		}
	}
	if !latestAdjudicated.IsZero() {
		agg.UpdatedAt = latestAdjudicated.UTC().Format(time.RFC3339)
	}
	return agg
}

func bankStatsHandler() http.HandlerFunc {
	return bankStatsHandlerWithOutcomes(nil)
}

func bankStatsHandlerWithOutcomes(outcomes *outcomeBankService) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		resp := map[string]any{
			"bug_bank":      bugBankAggregate(),
			"security_bank": loadSecBankAggregate(),
			"generated_at":  time.Now().UTC().Format(time.RFC3339),
			"note":          "Aggregate counts only. Pattern contents are never published.",
		}
		if outcomes != nil {
			resp["outcome_bank"] = outcomes.aggregateStats()
		}
		writeJSON(w, http.StatusOK, resp)
	}
}
