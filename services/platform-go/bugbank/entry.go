package bugbank

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// EntryVersion is the current production bug-bank entry schema version.
const EntryVersion = 1

// BankProduction is the ONLY bank tier eligible for retrieval and prompt
// injection. Measurement, held-out, and eval entries are strictly forbidden.
const BankProduction = "production"

// Hard prompt-injection caps.
const (
	MaxInjectedEntries = 5
	MaxInjectedTokens  = 450

	// Per-field character bounds matching contracts/bug-bank-entry.schema.json
	// and contracts/review-job.schema.json. Together they keep compressed
	// entries around 60-90 tokens (hard cap 110 tokens per entry).
	MaxClassChars        = 120
	MaxHintFieldChars    = 240
	MaxEntryPromptTokens = 110
)

var (
	productionEntryIDPattern = regexp.MustCompile(`^pb-[a-z0-9-]+$`)
	validLanguages           = map[string]bool{
		"Go":         true,
		"Rust":       true,
		"TypeScript": true,
		"Python":     true,
		"Gno":        true,
		"Markdown":   true,
		"CSS":        true,
	}
	// heldOutPRNumbers lists held-out measurement PR numbers that must NEVER
	// be loaded into or retrieved from the production bug bank.
	heldOutPRNumbers = map[int]bool{
		51: true,
		52: true,
		53: true,
	}
	// heldOutPRMarkerPattern matches held-out PR #51-#53 markers with digit
	// boundaries so unrelated PR numbers like #510 or pr-520 are not rejected.
	heldOutPRMarkerPattern = regexp.MustCompile(`#(?:51|52|53)(?:$|[^0-9])|(?:^|[^a-z0-9])pr[-#\s]?(?:51|52|53)(?:$|[^0-9])`)
)

// Provenance stores offline auditing lineage for a production bug-bank entry.
// It is kept in seed/on-disk metadata only and MUST NEVER be serialized into
// model prompts or public review hints.
type Provenance struct {
	Source        string     `json:"source,omitempty"`
	Repository    string     `json:"repository,omitempty"`
	CommitSHA     string     `json:"commit_sha,omitempty"`
	PRNumber      *int       `json:"pr_number,omitempty"`
	EvalEntryID   string     `json:"eval_entry_id,omitempty"`
	AdjudicatedBy string     `json:"adjudicated_by,omitempty"`
	AdjudicatedAt *time.Time `json:"adjudicated_at,omitempty"`
	Note          string     `json:"note,omitempty"`
	HeldOut       bool       `json:"held_out,omitempty"`
	Tags          []string   `json:"tags,omitempty"`
}

// Entry is one production bug-bank entry stored as JSON in the production bank
// directory. It encodes a brutally compressed defect pattern (~60-90 tokens)
// plus offline-only provenance.
type Entry struct {
	Version      int         `json:"version"`
	ID           string      `json:"id"`
	Bank         string      `json:"bank"`
	Purpose      string      `json:"purpose,omitempty"`
	Language     string      `json:"language"`
	Class        string      `json:"class"`
	Trigger      string      `json:"trigger"`
	GuardMissing string      `json:"guard_missing"`
	Example      string      `json:"example"`
	Trap         string      `json:"trap"`
	Provenance   *Provenance `json:"provenance,omitempty"`
	// Embedding optionally caches a precomputed 384-dim L2-normalized vector.
	// When omitted, the retriever computes it deterministically via Embedder.
	Embedding []float32 `json:"embedding,omitempty"`
}

// PromptHint is the compressed representation forwarded to the reviewer model.
// Structurally, it omits ID, Bank, and Provenance so offline provenance can
// never leak into the LLM prompt.
type PromptHint struct {
	Class        string `json:"class"`
	Trigger      string `json:"trigger"`
	GuardMissing string `json:"guard_missing"`
	Example      string `json:"example"`
	Trap         string `json:"trap"`
}

// ToPromptHint strips provenance and metadata, returning only the compressed
// five-field pattern sent to the model.
func (e Entry) ToPromptHint() PromptHint {
	return PromptHint{
		Class:        collapseWhitespace(e.Class),
		Trigger:      collapseWhitespace(e.Trigger),
		GuardMissing: collapseWhitespace(e.GuardMissing),
		Example:      collapseWhitespace(e.Example),
		Trap:         collapseWhitespace(e.Trap),
	}
}

// FormatCompressed renders the hint in the brutal compressed prompt format.
func (h PromptHint) FormatCompressed() string {
	return fmt.Sprintf(
		"class: %s\ntrigger: %s\nguard-missing: %s\nexample: %s\ntrap: %s",
		collapseWhitespace(h.Class),
		collapseWhitespace(h.Trigger),
		collapseWhitespace(h.GuardMissing),
		collapseWhitespace(h.Example),
		collapseWhitespace(h.Trap),
	)
}

// EmbeddingText returns the text embedded for cosine similarity matching.
// Provenance is deliberately excluded so retrieval matches on code defect
// semantics rather than repo/PR metadata.
func (e Entry) EmbeddingText() string {
	return strings.Join([]string{
		e.Class,
		e.Trigger,
		e.GuardMissing,
		e.Example,
		e.Trap,
	}, "\n")
}

// EstimateTokens estimates prompt token usage conservatively for budget
// enforcement (max ~450 tokens across up to 5 injected hints).
func EstimateTokens(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	runeCount := utf8.RuneCountInString(trimmed)
	charBased := (runeCount + 3) / 4
	words := len(strings.Fields(trimmed))
	wordBased := int(math.Ceil(float64(words) * 1.3))
	if wordBased > charBased {
		return wordBased
	}
	return charBased
}

// IsMeasurementOrHeldOut reports whether e carries any measurement, held-out,
// eval-fixture, or held-out PR (#51-#53) marker. Such entries are strictly
// forbidden from production retrieval and injection.
func (e Entry) IsMeasurementOrHeldOut() bool {
	bank := strings.ToLower(strings.TrimSpace(e.Bank))
	if bank != BankProduction {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.ID)), "vb-") {
		return true
	}
	if containsMeasurementMarker(e.ID) || containsMeasurementMarker(e.Purpose) {
		return true
	}
	if e.Provenance != nil {
		if e.Provenance.HeldOut {
			return true
		}
		if e.Provenance.PRNumber != nil && heldOutPRNumbers[*e.Provenance.PRNumber] {
			return true
		}
		if containsMeasurementMarker(e.Provenance.Source) ||
			containsMeasurementMarker(e.Provenance.Note) ||
			containsMeasurementMarker(e.Provenance.EvalEntryID) ||
			containsMeasurementMarker(e.Provenance.Repository) {
			return true
		}
		for _, tag := range e.Provenance.Tags {
			if containsMeasurementMarker(tag) {
				return true
			}
		}
	}
	return false
}

func containsMeasurementMarker(raw string) bool {
	if raw == "" {
		return false
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, marker := range []string{
		"measurement",
		"held-out",
		"held_out",
		"heldout",
		"eval-fixture-intentionally-buggy",
		"eval-h2h",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return heldOutPRMarkerPattern.MatchString(s)
}

// Validate checks schema compliance, compression bounds, and strict
// production-only / non-measurement isolation.
func (e Entry) Validate() error {
	if e.Version != EntryVersion {
		return fmt.Errorf("unsupported bug-bank entry version %d (want %d)", e.Version, EntryVersion)
	}
	if e.IsMeasurementOrHeldOut() {
		return errors.New("measurement or held-out entries are forbidden in the production bug bank")
	}
	if !productionEntryIDPattern.MatchString(e.ID) || len(e.ID) > 128 {
		return fmt.Errorf("invalid production entry id %q", e.ID)
	}
	if !validLanguages[e.Language] {
		return fmt.Errorf("unsupported language %q", e.Language)
	}
	if err := validateCompressedField("class", e.Class, MaxClassChars); err != nil {
		return err
	}
	if err := validateCompressedField("trigger", e.Trigger, MaxHintFieldChars); err != nil {
		return err
	}
	if err := validateCompressedField("guard_missing", e.GuardMissing, MaxHintFieldChars); err != nil {
		return err
	}
	if err := validateCompressedField("example", e.Example, MaxHintFieldChars); err != nil {
		return err
	}
	if err := validateCompressedField("trap", e.Trap, MaxHintFieldChars); err != nil {
		return err
	}
	if tokens := EstimateTokens(e.ToPromptHint().FormatCompressed()); tokens > MaxEntryPromptTokens {
		return fmt.Errorf("compressed entry %q uses %d estimated tokens (max %d)", e.ID, tokens, MaxEntryPromptTokens)
	}
	if len(e.Embedding) > 0 {
		if len(e.Embedding) != EmbeddingDim {
			return fmt.Errorf("entry %q embedding dim %d != %d", e.ID, len(e.Embedding), EmbeddingDim)
		}
		for _, v := range e.Embedding {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return fmt.Errorf("entry %q embedding contains non-finite value", e.ID)
			}
		}
	}
	return nil
}

func validateCompressedField(name, value string, maxChars int) error {
	cleaned := collapseWhitespace(value)
	if cleaned == "" {
		return fmt.Errorf("bug-bank entry %s is required", name)
	}
	if utf8.RuneCountInString(cleaned) > maxChars {
		return fmt.Errorf("bug-bank entry %s exceeds %d characters", name, maxChars)
	}
	return nil
}

func isPromptWhitespace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.FieldsFunc(s, isPromptWhitespace), " ")
}
