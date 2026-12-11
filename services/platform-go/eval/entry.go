// Package eval implements the bug-bank dataset entry format and the
// on-disk entry store. The dataset directory is durable host state: entry
// files are data, never code, and are read as fixtures for replay runs.
package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// EntryVersion is the dataset entry schema version. Bump it on breaking
// format changes; the store rejects entries from other major versions.
const EntryVersion = 1

// PurposeTag labels every entry file as intentionally-buggy eval fixture
// data. It is a fixed marker, not a description of the bug.
const PurposeTag = "eval-fixture-intentionally-buggy"

// Entry kinds. "false-negative" is a bug the current pipeline missed,
// "caught-reference" is a bug it caught (kept as a regression guard), and
// "seed-fixture" is an imported ground-truth bug with no prior pipeline
// run of its own.
const (
	KindFalseNegative   = "false-negative"
	KindCaughtReference = "caught-reference"
	KindSeedFixture     = "seed-fixture"
)

// Entry statuses. New entries start as "candidate" until the confirm step
// marks them "confirmed".
const (
	StatusCandidate = "candidate"
	StatusConfirmed = "confirmed"
)

// Entry is one bug-bank record, stored as one JSON file named after ID.
type Entry struct {
	Version           int               `json:"version"`
	ID                string            `json:"id"`
	Purpose           string            `json:"purpose"`
	Origin            string            `json:"origin"`
	Kind              string            `json:"kind"`
	Repository        string            `json:"repository"`
	CommitSHA         string            `json:"commit_sha"`
	PRNumber          *int              `json:"pr_number,omitempty"`
	Language          string            `json:"language"`
	DefectPattern     string            `json:"defect_pattern"`
	Status            string            `json:"status"`
	DiffHunk          string            `json:"diff_hunk"`
	FileContext       FileContext       `json:"file_context"`
	VeriforgeReport   VeriforgeReport   `json:"veriforge_report"`
	ComparatorFinding ComparatorFinding `json:"comparator_finding"`
	CreatedAt         time.Time         `json:"created_at"`
	ConfirmedAt       *time.Time        `json:"confirmed_at,omitempty"`
	ConfirmedBy       string            `json:"confirmed_by,omitempty"`
	// Note is an internal annotation (for example a weak-case warning on a
	// candidate). It never carries outside provenance.
	Note string `json:"note,omitempty"`
}

// FileContext locates the bug: the file path plus the source lines around
// the defect. The excerpt is the buggy version and is the replay input.
// StartLine is the 1-based file line the excerpt starts at; 0 (or 1) means
// the excerpt is numbered from the first line of the file. Seed fixtures are
// the exception: their excerpt is the pre-fix side of every hunk in DiffHunk,
// concatenated, so StartLine stays 0 and the replay derives the file lines
// from the hunks instead.
type FileContext struct {
	Path      string `json:"path"`
	Excerpt   string `json:"excerpt"`
	StartLine int    `json:"start_line,omitempty"`
}

// VeriforgeReport is the pipeline report for the head the comparator
// commented on. For imported seed fixtures no run exists; Reference then
// explains that and Findings stays empty.
type VeriforgeReport struct {
	Reference   string    `json:"reference"`
	JobID       string    `json:"job_id,omitempty"`
	Status      string    `json:"status,omitempty"`
	ModelStatus string    `json:"model_status,omitempty"`
	Findings    []Finding `json:"findings"`
}

// Finding mirrors the platform ReviewFinding shape for stored reports.
type Finding struct {
	Severity string `json:"severity,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// ComparatorFinding is the external reviewer comment that surfaced the bug.
type ComparatorFinding struct {
	Author string `json:"author"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Text   string `json:"text"`
}

var validLanguages = map[string]bool{
	"Go": true, "Rust": true, "TypeScript": true, "Python": true, "Gno": true,
}

// ValidDefectPatterns is the closed classification vocabulary. "other"
// collects defects that fit no named pattern yet; recurring entries there
// are the signal to define a new pattern.
var ValidDefectPatterns = map[string]bool{
	"path-traversal":    true,
	"bom-handling":      true,
	"non-ascii-regex":   true,
	"scheme-bypass":     true,
	"unchecked-error":   true,
	"off-by-one":        true,
	"unescaped-output":  true,
	"empty-input-crash": true,
	"csv-parse":         true,
	"markdown-parse":    true,
	"other":             true,
}

// Validate checks one entry against the entry contract. It is the Go
// equivalent of contracts/eval-dataset-entry.schema.json; the store refuses
// to write or replay entries that fail it.
func (e Entry) Validate() error {
	if e.Version != EntryVersion {
		return fmt.Errorf("entry version must be %d", EntryVersion)
	}
	if e.Purpose != PurposeTag {
		return errors.New("entry purpose marker is missing or wrong")
	}
	if strings.TrimSpace(e.ID) == "" {
		return errors.New("entry id is required")
	}
	if strings.TrimSpace(e.Origin) == "" {
		return errors.New("entry origin is required")
	}
	switch e.Kind {
	case KindFalseNegative, KindCaughtReference, KindSeedFixture:
	default:
		return fmt.Errorf("entry kind must be one of %s, %s, %s", KindFalseNegative, KindCaughtReference, KindSeedFixture)
	}
	if strings.TrimSpace(e.Repository) == "" {
		return errors.New("entry repository is required")
	}
	if len(e.CommitSHA) < 7 {
		return errors.New("entry commit_sha must be at least 7 characters")
	}
	if !validLanguages[e.Language] {
		return errors.New("entry language must be one of Go, Rust, TypeScript, Python, Gno")
	}
	if !ValidDefectPatterns[e.DefectPattern] {
		return fmt.Errorf("entry defect_pattern %q is not a known pattern", e.DefectPattern)
	}
	if e.Status != StatusCandidate && e.Status != StatusConfirmed {
		return errors.New("entry status must be candidate or confirmed")
	}
	if e.Status == StatusConfirmed && (e.ConfirmedAt == nil || strings.TrimSpace(e.ConfirmedBy) == "") {
		return errors.New("confirmed entries require confirmed_at and confirmed_by")
	}
	if strings.TrimSpace(e.VeriforgeReport.Reference) == "" {
		return errors.New("veriforge_report reference is required")
	}
	if e.VeriforgeReport.Findings == nil {
		return errors.New("veriforge_report findings array is required")
	}
	if strings.TrimSpace(e.ComparatorFinding.Text) == "" {
		return errors.New("comparator_finding text is required")
	}
	if e.CreatedAt.IsZero() {
		return errors.New("entry created_at is required")
	}
	return nil
}

// EntryID derives a stable entry id from the recording identity inputs, so
// a redelivered webhook comment maps to the same file instead of a duplicate.
func EntryID(repository, commitSHA, path string, line int, commentID int64, author string) string {
	sum := sha256.Sum256([]byte(repository + "\x00" + commitSHA + "\x00" + path + "\x00" +
		fmt.Sprint(line) + "\x00" + fmt.Sprint(commentID) + "\x00" + author))
	return "vb-" + hex.EncodeToString(sum[:8])
}

// LanguageFromPath maps a file path to the dataset language vocabulary. It
// returns false for files outside the supported languages; comments on such
// files are not code defects and are not recorded.
func LanguageFromPath(path string) (string, bool) {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")) {
	case "go":
		return "Go", true
	case "rs":
		return "Rust", true
	case "ts", "tsx":
		return "TypeScript", true
	case "py":
		return "Python", true
	case "gno":
		return "Gno", true
	}
	return "", false
}

// InferDefectPattern classifies a comparator finding by keyword rules over
// its text. Explicit classifications elsewhere always win; this is the
// fallback when only the comment text is available.
func InferDefectPattern(text string) string {
	t := strings.ToLower(text)
	switch {
	case containsAny(t, "path traversal", "directory traversal", "traversal", "outside the intended", "outside the directory", "../"):
		return "path-traversal"
	case containsAny(t, "bom", "byte order mark", "utf-8-sig", "feff"):
		return "bom-handling"
	case containsAny(t, "non-ascii", "non ascii", "unicode letters", "multibyte", "bytes instead of", "runes"):
		return "non-ascii-regex"
	case containsAny(t, "javascript:", "scheme", "protocol-relative", "data:"):
		return "scheme-bypass"
	case containsAny(t, "unchecked", "ignored error", "error is ignored", "not checked"):
		return "unchecked-error"
	case containsAny(t, "off-by-one", "off by one", "final word", "last word", "one too", "boundary"):
		return "off-by-one"
	case containsAny(t, "xss", "escape", "injection", "sanitize"):
		return "unescaped-output"
	case containsAny(t, "empty input", "crashes", "crash on empty", "null match", "empty string"):
		return "empty-input-crash"
	case containsAny(t, "csv"):
		return "csv-parse"
	case containsAny(t, "markdown", "emphasis", "fenced", "code span"):
		return "markdown-parse"
	}
	return "other"
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// DefaultDatasetDir is the durable host path for the dataset. It is mounted
// into the platform container so webhook-recorded entries survive restarts.
const DefaultDatasetDir = "/var/lib/veriforge/eval-dataset"

// DatasetDirFromEnv resolves the dataset directory, honouring
// VERIFORGE_EVAL_DATASET_DIR.
func DatasetDirFromEnv(getenv func(string) string) string {
	if dir := strings.TrimSpace(getenv("VERIFORGE_EVAL_DATASET_DIR")); dir != "" {
		return dir
	}
	return DefaultDatasetDir
}
