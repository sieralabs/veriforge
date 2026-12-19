package outcomebank

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed seed_dogfood.json
var embeddedDogfoodSeed []byte

type dogfoodSeedFile struct {
	Version int             `json:"version"`
	Records []OutcomeRecord `json:"records"`
}

// SeedRecords loads and validates the embedded honest dogfood outcome records
// derived from documented Veriforge self-review runs in RUNBOOK.md.
// Every record is metadata-only (SHA-256 fingerprints, zero source code).
func SeedRecords() ([]OutcomeRecord, error) {
	var file dogfoodSeedFile
	if err := json.Unmarshal(embeddedDogfoodSeed, &file); err != nil {
		return nil, fmt.Errorf("decode embedded outcome seed: %w", err)
	}
	if file.Version != RecordVersion {
		return nil, fmt.Errorf("unsupported embedded outcome seed version %d", file.Version)
	}
	seen := make(map[string]struct{}, len(file.Records))
	out := make([]OutcomeRecord, 0, len(file.Records))
	for i, rec := range file.Records {
		if err := rec.Validate(); err != nil {
			return nil, fmt.Errorf("invalid embedded outcome seed record %d: %w", i, err)
		}
		if rec.Source != SourceSeedDogfood {
			return nil, fmt.Errorf("embedded outcome seed record %d must have source %q", i, SourceSeedDogfood)
		}
		key := rec.DedupeKey()
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("duplicate embedded outcome seed key at record %d", i)
		}
		seen[key] = struct{}{}
		out = append(out, rec)
	}
	return out, nil
}
