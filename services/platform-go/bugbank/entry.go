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
	// Curated entries carry category/root_cause/fix_example on top of the
	// legacy five fields (~110-150 tokens each), so the injected budget is
	// 5 entries / 750 tokens. Legacy entries stay ~60-90 tokens.
	MaxInjectedTokens = 750

	// Per-field character bounds matching contracts/bug-bank-entry.schema.json
	// and contracts/review-job.schema.json (hard cap 175 tokens per entry).
	MaxClassChars        = 120
	MaxHintFieldChars    = 240
	MaxEntryPromptTokens = 175
	// LegacyMaxEntryPromptTokens caps uncurated entries (no category/
	// root_cause/fix_example) at the pre-curation compact budget.
	LegacyMaxEntryPromptTokens = 110
	// Deterministic post-citation severity calibration bounds.
	MaxElevateOnKeywords     = 24
	MaxElevateOnKeywordChars = 48
)

// ValidBaseSeverities is the fixed set of severity labels accepted for Entry.BaseSeverity.
var ValidBaseSeverities = map[string]bool{
	"critical": true,
	"high":     true,
	"medium":   true,
	"low":      true,
	"info":     true,
}

// Categories is the fixed curation taxonomy. Every curated entry carries
// exactly one of these labels; free-text categories are rejected so
// retrieval and statistics stay clean.
var Categories = map[string]bool{
	"concurrency":        true,
	"error-handling":     true,
	"security":           true,
	"resource-lifecycle": true,
	"api-contract":       true,
	"ui-state":           true,
	"data-integrity":     true,
}

var (
	productionEntryIDPattern = regexp.MustCompile(`^pb-[a-z0-9-]+$`)
	validLanguages           = map[string]bool{
		"Go":         true,
		"Rust":       true,
		"TypeScript": true,
		"JavaScript": true,
		"Python":     true,
		"Gno":        true,
		"Markdown":   true,
		"CSS":        true,
		"TOML":       true,
		"YAML":       true,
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
// directory. It encodes a brutally compressed defect pattern (~60-90 tokens
// legacy, ~110-150 curated)
// plus offline-only provenance.
type Entry struct {
	Version  int    `json:"version"`
	ID       string `json:"id"`
	Bank     string `json:"bank"`
	Purpose  string `json:"purpose,omitempty"`
	Language string `json:"language"`
	Class    string `json:"class"`
	// Curation fields (wave-3+): category is one fixed-taxonomy label,
	// root_cause is the mechanism-complete reason, fix_example is the
	// correct generalized patch shape. All three are present together or
	// all absent (uncurated legacy entries); partial curation is
	// rejected by Validate.
	Category     string `json:"category,omitempty"`
	Trigger      string `json:"trigger"`
	GuardMissing string `json:"guard_missing"`
	RootCause    string `json:"root_cause,omitempty"`
	Example      string `json:"example"`
	FixExample   string `json:"fix_example,omitempty"`
	Trap         string `json:"trap"`
	// Optional deterministic post-citation calibration metadata (never sent
	// to the reviewer model prompt; evaluated in <1ms on the platform side).
	BaseSeverity string      `json:"base_severity,omitempty"`
	ElevateOn    []string    `json:"elevate_on,omitempty"`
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
	Category     string `json:"category,omitempty"`
	Trigger      string `json:"trigger"`
	GuardMissing string `json:"guard_missing"`
	RootCause    string `json:"root_cause,omitempty"`
	Example      string `json:"example"`
	FixExample   string `json:"fix_example,omitempty"`
	Trap         string `json:"trap"`
}

// ToPromptHint strips provenance and metadata, returning only the compressed
// compressed pattern sent to the model.
func (e Entry) ToPromptHint() PromptHint {
	return PromptHint{
		Class:        collapseWhitespace(e.Class),
		Category:     collapseWhitespace(e.Category),
		Trigger:      collapseWhitespace(e.Trigger),
		GuardMissing: collapseWhitespace(e.GuardMissing),
		RootCause:    collapseWhitespace(e.RootCause),
		Example:      collapseWhitespace(e.Example),
		FixExample:   collapseWhitespace(e.FixExample),
		Trap:         collapseWhitespace(e.Trap),
	}
}

// FormatCompressed renders the hint in the brutal compressed prompt format.
func (h PromptHint) FormatCompressed() string {
	lines := []string{"class: " + collapseWhitespace(h.Class)}
	if category := collapseWhitespace(h.Category); category != "" {
		lines = append(lines, "category: "+category)
	}
	lines = append(lines,
		"trigger: "+collapseWhitespace(h.Trigger),
		"guard-missing: "+collapseWhitespace(h.GuardMissing),
	)
	if rootCause := collapseWhitespace(h.RootCause); rootCause != "" {
		lines = append(lines, "root-cause: "+rootCause)
	}
	lines = append(lines, "example: "+collapseWhitespace(h.Example))
	if fixExample := collapseWhitespace(h.FixExample); fixExample != "" {
		lines = append(lines, "fix: "+fixExample)
	}
	lines = append(lines, "trap: "+collapseWhitespace(h.Trap))
	return strings.Join(lines, "\n")
}

// EmbeddingText returns the text embedded for cosine similarity matching.
// Provenance is deliberately excluded so retrieval matches on code defect
// semantics rather than repo/PR metadata.
func (e Entry) EmbeddingText() string {
	parts := []string{e.Class}
	if e.Category != "" {
		parts = append(parts, e.Category)
	}
	parts = append(parts, e.Trigger, e.GuardMissing)
	if e.RootCause != "" {
		parts = append(parts, e.RootCause)
	}
	parts = append(parts, e.Example, e.Trap)
	return strings.Join(parts, "\n")
}

// EstimateTokens estimates prompt token usage conservatively for budget
// enforcement (max ~750 tokens across up to 5 injected hints).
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
	if err := e.validateCuration(); err != nil {
		return err
	}
	if err := e.validateCalibration(); err != nil {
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

// validateCuration enforces the curation gate: category, root_cause, and
// fix_example are either all present (curated entry) or all absent (legacy
// uncurated entry). Partial curation and free-text categories are
// rejected.
func (e Entry) validateCuration() error {
	category := collapseWhitespace(e.Category)
	rootCause := collapseWhitespace(e.RootCause)
	fixExample := collapseWhitespace(e.FixExample)
	present := 0
	for _, value := range []string{category, rootCause, fixExample} {
		if value != "" {
			present++
		}
	}
	if present == 0 {
		return nil
	}
	if present != 3 {
		return errors.New("bug-bank entry curation fields category, root_cause, and fix_example must be present together")
	}
	if !Categories[category] {
		return fmt.Errorf("bug-bank entry category %q is not in the fixed taxonomy", category)
	}
	if err := validateCompressedField("root_cause", e.RootCause, MaxHintFieldChars); err != nil {
		return err
	}
	return validateCompressedField("fix_example", e.FixExample, MaxHintFieldChars)
}

func (e Entry) validateCalibration() error {
	if e.BaseSeverity != "" && !ValidBaseSeverities[e.BaseSeverity] {
		return fmt.Errorf("bug-bank entry base_severity %q is invalid", e.BaseSeverity)
	}
	if len(e.ElevateOn) > MaxElevateOnKeywords {
		return fmt.Errorf("bug-bank entry elevate_on has %d keywords (max %d)", len(e.ElevateOn), MaxElevateOnKeywords)
	}
	for i, raw := range e.ElevateOn {
		cleaned := collapseWhitespace(raw)
		if cleaned == "" {
			return fmt.Errorf("bug-bank entry elevate_on[%d] is empty", i)
		}
		if utf8.RuneCountInString(cleaned) > MaxElevateOnKeywordChars {
			return fmt.Errorf("bug-bank entry elevate_on[%d] exceeds %d characters", i, MaxElevateOnKeywordChars)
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
