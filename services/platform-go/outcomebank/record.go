package outcomebank

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	RecordVersion = 1
	MaxPatternIDs = 10
)

// Outcome classifies the real-world disposition of a Veriforge review finding.
type Outcome string

const (
	OutcomeAccepted      Outcome = "accepted"
	OutcomeFixed         Outcome = "fixed"
	OutcomeRejected      Outcome = "rejected"
	OutcomeFalsePositive Outcome = "false_positive"
	OutcomeIgnored       Outcome = "ignored"
)

// Source records which channel submitted the outcome.
type Source string

const (
	SourceGitHubApp   Source = "github_app"
	SourceCLI         Source = "cli"
	SourceMCP         Source = "mcp"
	SourceDashboard   Source = "dashboard"
	SourceAPI         Source = "api"
	SourceBounty      Source = "bounty"
	SourceSeedDogfood Source = "seed_dogfood"
)

var (
	outcomeIDPattern = regexp.MustCompile(`^out-[0-9a-f]{24}$`)
	sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	patternIDPattern = regexp.MustCompile(`^(?:pb|sb)-[a-z0-9][a-z0-9-]{1,124}$`)
)

// ValidOutcomes is the closed set of allowed finding outcome values.
var ValidOutcomes = map[Outcome]bool{
	OutcomeAccepted:      true,
	OutcomeFixed:         true,
	OutcomeRejected:      true,
	OutcomeFalsePositive: true,
	OutcomeIgnored:       true,
}

// ValidSources is the closed set of allowed outcome sources.
var ValidSources = map[Source]bool{
	SourceGitHubApp:   true,
	SourceCLI:         true,
	SourceMCP:         true,
	SourceDashboard:   true,
	SourceAPI:         true,
	SourceBounty:      true,
	SourceSeedDogfood: true,
}

// ValidCategories mirrors the fixed Bug Patterns Bank curation taxonomy plus
// "uncategorized" for findings without an explicit category.
var ValidCategories = map[string]bool{
	"concurrency":        true,
	"error-handling":     true,
	"security":           true,
	"resource-lifecycle": true,
	"api-contract":       true,
	"ui-state":           true,
	"data-integrity":     true,
	"uncategorized":      true,
}

// ValidLanguages mirrors the supported Veriforge languages plus "Other".
var ValidLanguages = map[string]bool{
	"Go":         true,
	"Rust":       true,
	"TypeScript": true,
	"JavaScript": true,
	"Python":     true,
	"PHP":        true,
	"Gno":        true,
	"Markdown":   true,
	"CSS":        true,
	"TOML":       true,
	"YAML":       true,
	"Other":      true,
}

// OutcomeRecord is one metadata-only finding outcome stored in the Outcome Bank.
// Source code, file paths, diffs, finding text, and raw user/repo identifiers
// are intentionally excluded from this schema.
type OutcomeRecord struct {
	Version            int       `json:"version"`
	ID                 string    `json:"id"`
	FindingFingerprint string    `json:"finding_fingerprint"`
	Outcome            Outcome   `json:"outcome"`
	PatternIDs         []string  `json:"pattern_ids,omitempty"`
	Category           string    `json:"category"`
	Language           string    `json:"language"`
	ActorHash          string    `json:"actor_hash"`
	Timestamp          time.Time `json:"timestamp"`
	Source             Source    `json:"source"`
}

// GenerateID creates a random outcome record identifier (`out-<24-hex>`).
func GenerateID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "out-" + hex.EncodeToString(raw[:]), nil
}

// DeterministicID derives a stable `out-<24-hex>` identifier from a namespace
// and key (used for idempotent seed records).
func DeterministicID(namespace, key string) string {
	sum := sha256.Sum256([]byte("veriforge:outcome:id:" + namespace + ":" + key))
	return "out-" + hex.EncodeToString(sum[:12])
}

// HashFindingFingerprint computes a deterministic SHA-256 hex fingerprint from
// finding identity fields without persisting any source code or finding text.
func HashFindingFingerprint(jobID, file string, line int, title string) string {
	canonical := strings.TrimSpace(jobID) + "\x00" +
		strings.TrimSpace(file) + "\x00" +
		strconv.Itoa(line) + "\x00" +
		strings.TrimSpace(title)
	sum := sha256.Sum256([]byte("veriforge:finding:v1:" + canonical))
	return hex.EncodeToString(sum[:])
}

// HashActor computes a deterministic SHA-256 hex digest for a repository,
// installation, tenant, or user account identifier.
func HashActor(kind, raw string) string {
	canonical := strings.ToLower(strings.TrimSpace(kind)) + ":" + strings.ToLower(strings.TrimSpace(raw))
	sum := sha256.Sum256([]byte("veriforge:actor:v1:" + canonical))
	return hex.EncodeToString(sum[:])
}

// NormalizeLanguage maps common lowercase or alias spellings into the
// canonical ValidLanguages vocabulary. Returns "Other" when empty; returns
// ("", false) when an unrecognized non-empty language is provided.
func NormalizeLanguage(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "Other", true
	}
	if ValidLanguages[trimmed] {
		return trimmed, true
	}
	switch strings.ToLower(trimmed) {
	case "go", "golang":
		return "Go", true
	case "rust", "rs":
		return "Rust", true
	case "typescript", "ts", "tsx":
		return "TypeScript", true
	case "javascript", "js", "jsx":
		return "JavaScript", true
	case "python", "py":
		return "Python", true
	case "php", "wordpress", "wp":
		return "PHP", true
	case "gno":
		return "Gno", true
	case "markdown", "md":
		return "Markdown", true
	case "css":
		return "CSS", true
	case "toml":
		return "TOML", true
	case "yaml", "yml":
		return "YAML", true
	case "other":
		return "Other", true
	default:
		return "", false
	}
}

// NormalizeCategory maps a category input to the closed taxonomy, defaulting
// empty values to "uncategorized".
func NormalizeCategory(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "uncategorized", true
	}
	if ValidCategories[trimmed] {
		return trimmed, true
	}
	return "", false
}

// NormalizeOutcome validates and canonicalizes an outcome enum value.
func NormalizeOutcome(raw string) (Outcome, bool) {
	o := Outcome(strings.ToLower(strings.TrimSpace(raw)))
	if !ValidOutcomes[o] {
		return "", false
	}
	return o, true
}

// NormalizeBountyOutcome maps a bug-bounty program disposition onto the
// canonical Outcome Bank schema without distorting acceptance metrics:
//   - "resolved"       -> OutcomeFixed (confirmed valid and remediated)
//   - "duplicate"      -> OutcomeIgnored (valid finding, already reported; neutral)
//   - "rejected"       -> OutcomeRejected (program declined report)
//   - "false_positive" -> OutcomeFalsePositive (invalid report)
func NormalizeBountyOutcome(raw string) (Outcome, string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "resolved":
		return OutcomeFixed, "resolved", true
	case "duplicate":
		return OutcomeIgnored, "duplicate", true
	case "rejected":
		return OutcomeRejected, "rejected", true
	case "false_positive":
		return OutcomeFalsePositive, "false_positive", true
	default:
		return "", "", false
	}
}

// NormalizeSource validates and canonicalizes a source enum value.
func NormalizeSource(raw string) (Source, bool) {
	s := Source(strings.ToLower(strings.TrimSpace(raw)))
	if !ValidSources[s] {
		return "", false
	}
	return s, true
}

// NormalizePatternIDs validates, deduplicates, and sorts pattern IDs.
func NormalizePatternIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		trimmed := strings.ToLower(strings.TrimSpace(id))
		if trimmed == "" {
			continue
		}
		if !patternIDPattern.MatchString(trimmed) {
			return nil, fmt.Errorf("invalid pattern_id %q", trimmed)
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
		if len(out) > MaxPatternIDs {
			return nil, fmt.Errorf("pattern_ids exceeds maximum of %d entries", MaxPatternIDs)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	sort.Strings(out)
	return out, nil
}

// Validate checks every invariant of an OutcomeRecord.
func (r OutcomeRecord) Validate() error {
	if r.Version != RecordVersion {
		return fmt.Errorf("unsupported outcome record version %d", r.Version)
	}
	if !outcomeIDPattern.MatchString(r.ID) {
		return errors.New("outcome id must match out-<24-hex>")
	}
	if !sha256HexPattern.MatchString(r.FindingFingerprint) {
		return errors.New("finding_fingerprint must be a 64-character lowercase SHA-256 hex digest")
	}
	if !ValidOutcomes[r.Outcome] {
		return fmt.Errorf("invalid outcome %q", r.Outcome)
	}
	if !ValidCategories[r.Category] {
		return fmt.Errorf("invalid category %q", r.Category)
	}
	if !ValidLanguages[r.Language] {
		return fmt.Errorf("invalid language %q", r.Language)
	}
	if !sha256HexPattern.MatchString(r.ActorHash) {
		return errors.New("actor_hash must be a 64-character lowercase SHA-256 hex digest")
	}
	if r.Timestamp.IsZero() {
		return errors.New("timestamp is required")
	}
	if !ValidSources[r.Source] {
		return fmt.Errorf("invalid source %q", r.Source)
	}
	if len(r.PatternIDs) > MaxPatternIDs {
		return fmt.Errorf("pattern_ids exceeds maximum of %d entries", MaxPatternIDs)
	}
	seen := make(map[string]struct{}, len(r.PatternIDs))
	for _, id := range r.PatternIDs {
		if !patternIDPattern.MatchString(id) {
			return fmt.Errorf("invalid pattern_id %q", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("duplicate pattern_id %q", id)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// DedupeKey uniquely identifies an actor's outcome for a finding so repeated
// submissions update rather than inflate aggregate totals.
func (r OutcomeRecord) DedupeKey() string {
	return r.FindingFingerprint + ":" + r.ActorHash
}

// IsSHA256Hex reports whether s is a valid 64-character lowercase hex digest.
func IsSHA256Hex(s string) bool {
	return sha256HexPattern.MatchString(s)
}
