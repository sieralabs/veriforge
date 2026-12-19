package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

// Missed-finding detection compares the Veriforge findings recorded for one
// pull request against the CodeRabbit comments recorded for the same pull
// request. Matching is deterministic: normalized file path, line proximity,
// and title/body token similarity. No model call is involved.
//
// Every item is classified as matched (both reviewers raised it),
// veriforge_only, or coderabbit_only. A coderabbit_only item is a missed
// candidate: it never enters the bug bank automatically. Each candidate
// carries an adjudication status (candidate, confirmed, or false_positive),
// and only a confirmed candidate can be exported to the bug bank through an
// explicit, authenticated export. The comparison is derived from the open
// review recording on every read, so re-reviewing the same pull request
// refreshes it; adjudications are keyed by the stable CodeRabbit comment
// identity and survive refreshes.
const (
	missedLineTolerance       = 5
	missedSimilarityThreshold = 0.20
	missedSummaryMaxChars     = 240
	maxMissedPRScanReads      = 2000
	maxMissedAdjudicationFile = 1 << 20
)

const (
	missedMatched        = "matched"
	missedVeriforgeOnly  = "veriforge_only"
	missedCodeRabbitOnly = "coderabbit_only"
)

const (
	missedStatusCandidate     = "candidate"
	missedStatusConfirmed     = "confirmed"
	missedStatusFalsePositive = "false_positive"
	missedSeverityUnknown     = "unknown"
	missedExportOrigin        = "missed-finding"
	missedStoreShards         = 16
)

type missedCounts struct {
	Matched        int `json:"matched"`
	VeriforgeOnly  int `json:"veriforge_only"`
	CodeRabbitOnly int `json:"coderabbit_only"`
}

type missedCodeRabbitRef struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	HTMLURL   string    `json:"html_url,omitempty"`
	CommitSHA string    `json:"commit_sha,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type missedItem struct {
	ID                string               `json:"id"`
	Classification    string               `json:"classification"`
	Status            string               `json:"status,omitempty"`
	Repository        string               `json:"repository"`
	PullRequest       *int                 `json:"pull_request,omitempty"`
	File              string               `json:"file"`
	Line              int                  `json:"line,omitempty"`
	Severity          string               `json:"severity"`
	Title             string               `json:"title"`
	Summary           string               `json:"summary,omitempty"`
	SameHead          bool                 `json:"same_head"`
	Similarity        float64              `json:"similarity"`
	VeriforgeFinding  *ReviewFinding       `json:"veriforge_finding,omitempty"`
	CodeRabbitComment *missedCodeRabbitRef `json:"coderabbit_comment,omitempty"`
	ExportedEntryID   string               `json:"exported_entry_id,omitempty"`
	ExportEligible    bool                 `json:"export_eligible"`
	ExportReason      string               `json:"export_reason,omitempty"`
	ProductionEntryID string               `json:"production_entry_id,omitempty"`
	ProductionReason  string               `json:"production_reason,omitempty"`
	AdjudicatedBy     string               `json:"adjudicated_by,omitempty"`
	AdjudicatedAt     *time.Time           `json:"adjudicated_at,omitempty"`
	AdjudicatedSeq    uint64               `json:"adjudicated_seq,omitempty"`
	// exportCompleted mirrors missedAdjudication.ExportCompleted for
	// visibility filtering; it is never serialized.
	exportCompleted bool
}

type missedComparison struct {
	JobID          string `json:"job_id"`
	Repository     string `json:"repository"`
	PullRequest    *int   `json:"pull_request,omitempty"`
	PullRequestURL string `json:"pull_request_url,omitempty"`
	CommitSHA      string `json:"commit_sha"`
	// RecordingRevision identifies the exact recording evidence the
	// comparison was derived from. Adjudication and export requests must
	// present the revision they displayed; a refresh that changed the
	// evidence under the same job invalidates the displayed snapshot.
	RecordingRevision string       `json:"recording_revision"`
	GeneratedAt       time.Time    `json:"generated_at"`
	ModelStatus       string       `json:"model_status,omitempty"`
	ComparatorStatus  string       `json:"comparator_status,omitempty"`
	Complete          bool         `json:"complete"`
	Counts            missedCounts `json:"counts"`
	Items             []missedItem `json:"items"`
}

// normalizeMissedPath canonicalizes a reviewer-reported path for comparison:
// surrounding space, backslashes, leading "./" and "/" segments, and
// redundant separators all collapse through path.Clean.
func normalizeMissedPath(value string) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
	if value == "" {
		return ""
	}
	cleaned := path.Clean("/" + value)
	return strings.TrimPrefix(cleaned, "/")
}

// missedFilesMatch reports whether a normalized finding path and comment
// path name the same file. Distinct repository-relative paths must match
// exactly, so src/auth.go never matches vendor/src/auth.go. A bare file
// name from either reviewer resolves against the other side's recorded
// paths and matches only when it identifies exactly one of them.
func missedFilesMatch(findingPaths, commentPaths, recordedPaths []string, aliasKeys map[string]bool, findingRaw, commentRaw, findingPath, commentPath string) bool {
	if findingPath == "" || commentPath == "" {
		return false
	}
	// Distinct recorded files can alias to one normalized key (for
	// example src\\main.go and src/main.go). Under an ambiguous key
	// only the exact raw spelling identifies a file; normalization
	// must not merge the two recorded files into one match.
	if aliasKeys[findingPath] || aliasKeys[commentPath] {
		return findingRaw == commentRaw
	}
	if findingPath == commentPath {
		if strings.Contains(findingPath, "/") {
			return true
		}
		// A bare name that exactly names a reviewed root file is a
		// confirmed root path and matches the exact root comment even
		// when a nested file shares the basename.
		for _, recorded := range recordedPaths {
			if recorded == findingPath {
				return true
			}
		}
		// Otherwise two bare names are equal strings but not necessarily
		// the same file: if a qualified recorded path ends with the same
		// bare name, the bare claim is ambiguous and must not match.
		qualified := make(map[string]bool)
		for _, candidate := range findingPaths {
			if strings.HasSuffix(candidate, "/"+findingPath) {
				qualified[candidate] = true
			}
		}
		for _, candidate := range commentPaths {
			if strings.HasSuffix(candidate, "/"+commentPath) {
				qualified[candidate] = true
			}
		}
		for _, candidate := range recordedPaths {
			if strings.HasSuffix(candidate, "/"+findingPath) {
				qualified[candidate] = true
			}
		}
		return len(qualified) == 0
	}
	// Only a bare finding path resolves against qualified comment paths.
	// Comment paths come from GitHub in repository-relative form, so a
	// bare comment path names the root file and never resolves by suffix.
	if !strings.Contains(findingPath, "/") && strings.Contains(commentPath, "/") {
		// A bare finding that exactly names a reviewed root file is a
		// root claim; resolve exact root paths first and never fall
		// back to a nested suffix match for it.
		for _, recorded := range recordedPaths {
			if recorded == findingPath {
				return false
			}
		}
		// Resolve against the reviewed paths first: when they identify
		// exactly one file, only a comment on that file matches, even
		// if comparator paths add further candidates. Several reviewed
		// matches stay ambiguous. Comparator paths are the fallback
		// only when the reviewed paths establish no location.
		reviewed := make(map[string]bool)
		for _, candidate := range recordedPaths {
			if strings.HasSuffix(candidate, "/"+findingPath) {
				reviewed[candidate] = true
			}
		}
		if len(reviewed) == 1 {
			for resolved := range reviewed {
				return commentPath == resolved
			}
		}
		if len(reviewed) > 1 {
			return false
		}
		if !strings.HasSuffix(commentPath, "/"+findingPath) {
			return false
		}
		candidates := make(map[string]bool)
		for _, candidate := range commentPaths {
			if candidate == findingPath || strings.HasSuffix(candidate, "/"+findingPath) {
				candidates[candidate] = true
			}
		}
		return len(candidates) == 1
	}
	return false
}

var (
	missedURLPattern     = regexp.MustCompile(`https?://\S+`)
	missedHTMLTagPattern = regexp.MustCompile(`<[^>]*>`)
	missedFencePattern   = regexp.MustCompile("(?s)```.*?```")
	missedInlinePattern  = regexp.MustCompile("`[^`\n]*`")
	missedTokenPattern   = regexp.MustCompile(`[a-z0-9]+`)
	// A line that is only a Markdown link (metadata badges such as
	// "[View blast radius](url)") carries no issue text; a bracketed
	// label followed by prose ("[Concurrency] Missing mutex ...")
	// is issue text and must survive.
	missedPureLinkPattern = regexp.MustCompile(`^\[[^\]]*\]\([^)]*\)$`)
)

var missedStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "this": true,
	"that": true, "from": true, "should": true, "would": true, "could": true,
	"into": true, "when": true, "then": true, "than": true, "not": true,
	"are": true, "was": true, "were": true, "has": true, "have": true,
	"had": true, "been": true, "missing": true,
}

// missedTokens extracts the comparable vocabulary of a finding title or a
// comparator comment body. Markup, URLs, and code spans are removed first so
// shared tooling boilerplate cannot manufacture a match.

// stripMissedHTMLComments removes HTML comments outside inline code
// spans, tracking comment state so backticks inside a comment cannot
// split it, while a visible code span that merely mentions the
// comment opener cannot delete the prose that follows it. An
// unterminated comment swallows the rest of the text.
// missedCodeSpanEnd returns the end of the code span whose opening
// backtick run starts at start, matching a closing run of the same
// length (CommonMark). Newlines inside the span disqualify it, matching
// the single-backtick inline rule. The second result is false when no
// closing run exists on the same line.
func missedCodeSpanEnd(text string, start int) (int, bool) {
	n := 0
	for start+n < len(text) && text[start+n] == '`' {
		n++
	}
	if n == 0 {
		return 0, false
	}
	for i := start + n; i < len(text); {
		if text[i] == '\n' {
			return 0, false
		}
		if text[i] != '`' {
			i++
			continue
		}
		run := 0
		for i+run < len(text) && text[i+run] == '`' {
			run++
		}
		if run == n {
			return i + run, true
		}
		i += run
	}
	return 0, false
}

// removeMissedCodeSpans blanks code spans (any backtick run length) so
// their contents contribute no tokens.
func removeMissedCodeSpans(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '`' {
			if end, ok := missedCodeSpanEnd(text, i); ok {
				out.WriteString(" ")
				i = end
				continue
			}
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

// missedTildeFenceAt finds the first tilde fence opening at a line start
// (at most three leading spaces) and returns its span through the
// closing line. The closing fence must use the same character with at
// least the opening run length and nothing else on its line. An
// unclosed fence extends to the end of the text. When firstLineStart
// is false the text begins mid-line (a span was just consumed), so
// the first physical line is skipped: tildes right after an inline
// code span are not a fence.
func missedTildeFenceAt(text string, firstLineStart bool) (int, int, bool) {
	lineStart := 0
	if !firstLineStart {
		nl := strings.IndexByte(text, '\n')
		if nl < 0 {
			return 0, 0, false
		}
		lineStart = nl + 1
	}
	for lineStart <= len(text) {
		j := lineStart
		spaces := 0
		for j < len(text) && text[j] == ' ' && spaces < 4 {
			j++
			spaces++
		}
		if spaces <= 3 && j < len(text) && text[j] == '~' {
			n := 0
			for j+n < len(text) && text[j+n] == '~' {
				n++
			}
			if n >= 3 {
				if end, ok := missedFenceClose(text, j, '~', n); ok {
					return j, end, true
				}
			}
		}
		nl := strings.IndexByte(text[lineStart:], '\n')
		if nl < 0 {
			break
		}
		lineStart += nl + 1
	}
	return 0, 0, false
}

func missedFenceClose(text string, runStart int, ch byte, n int) (int, bool) {
	nl := strings.IndexByte(text[runStart:], '\n')
	if nl < 0 {
		return len(text), true
	}
	pos := runStart + nl + 1
	for pos <= len(text) {
		lineEnd := strings.IndexByte(text[pos:], '\n')
		line := text[pos:]
		end := len(text)
		if lineEnd >= 0 {
			line = text[pos : pos+lineEnd]
			end = pos + lineEnd + 1
		}
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= 3 {
			run := 0
			for run < len(trimmed) && trimmed[run] == ch {
				run++
			}
			if run >= n && strings.TrimSpace(trimmed[run:]) == "" {
				return end, true
			}
		}
		if lineEnd < 0 {
			break
		}
		pos = end
	}
	return len(text), true
}

// removeMissedFences blanks fenced blocks (backtick or tilde) so
// their words contribute no tokens. Both styles are recognized in
// one line pass: once a fence opens, only a matching closer of the
// same character ends it, so a tilde line inside a backtick fence
// (or vice versa) cannot consume the prose after the real closer.
func removeMissedFences(text string) string {
	var out strings.Builder
	inFence := false
	var fenceCh byte
	fenceRun := 0
	for len(text) > 0 {
		line := text
		rest := ""
		if nl := strings.IndexByte(text, '\n'); nl >= 0 {
			line, rest = text[:nl+1], text[nl+1:]
		}
		content := strings.TrimSuffix(line, "\n")
		switch {
		case inFence:
			out.WriteByte(' ')
			if missedFenceCloseLine(content, fenceCh, fenceRun) {
				inFence = false
			}
		default:
			if ch, run, ok := missedFenceOpenLine(content); ok {
				inFence, fenceCh, fenceRun = true, ch, run
				out.WriteByte(' ')
			} else {
				out.WriteString(line)
			}
		}
		text = rest
	}
	return out.String()
}

// missedFenceOpenLine reports whether a line opens a code fence: at
// most three leading spaces, then a run of at least three backticks
// or tildes.
func missedFenceOpenLine(line string) (byte, int, bool) {
	spaces := 0
	for spaces < len(line) && line[spaces] == ' ' && spaces < 4 {
		spaces++
	}
	if spaces > 3 || spaces >= len(line) {
		return 0, 0, false
	}
	ch := line[spaces]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	run := 0
	for spaces+run < len(line) && line[spaces+run] == ch {
		run++
	}
	if run < 3 {
		return 0, 0, false
	}
	// A backtick in the info string means this is an inline code
	// span (for example ```example``` followed by prose), not a
	// fence opener: the inline-span handling owns it.
	if ch == '`' && strings.Contains(line[spaces+run:], "`") {
		return 0, 0, false
	}
	return ch, run, true
}

// missedFenceCloseLine reports whether a line closes a fence opened
// with the given character and run length: at most three leading
// spaces, a run of at least that length, and nothing else.
func missedFenceCloseLine(line string, ch byte, run int) bool {
	spaces := 0
	for spaces < len(line) && line[spaces] == ' ' && spaces < 4 {
		spaces++
	}
	if spaces > 3 {
		return false
	}
	n := 0
	for spaces+n < len(line) && line[spaces+n] == ch {
		n++
	}
	return n >= run && strings.TrimSpace(line[spaces+n:]) == ""
}

func stripMissedHTMLComments(text string) string {
	var stripped strings.Builder
	inComment := false
	// Whether the unconsumed text starts at a physical line start.
	// A tilde run right after an inline code span sits mid-line and
	// must not open a fence.
	atLineStart := true
	note := func(chunk string) {
		if chunk != "" {
			atLineStart = strings.HasSuffix(chunk, "\n")
		}
	}
	for len(text) > 0 {
		if inComment {
			end := strings.Index(text, "-->")
			if end < 0 {
				break
			}
			stripped.WriteString(" ")
			note(" ")
			text = text[end+len("-->"):]
			inComment = false
			continue
		}
		commentStart := strings.Index(text, "<!--")
		codeStart := strings.Index(text, "`")
		if fenceStart, fenceEnd, ok := missedTildeFenceAt(text, atLineStart); ok && (commentStart < 0 || fenceStart < commentStart) && (codeStart < 0 || fenceStart < codeStart) {
			note(text[:fenceEnd])
			stripped.WriteString(text[:fenceEnd])
			text = text[fenceEnd:]
			continue
		}
		switch {
		case commentStart < 0 && codeStart < 0:
			stripped.WriteString(text)
			text = ""
		case codeStart >= 0 && (commentStart < 0 || codeStart < commentStart):
			run := 0
			for codeStart+run < len(text) && text[codeStart+run] == '`' {
				run++
			}
			if run != 3 {
				if end, ok := missedCodeSpanEnd(text, codeStart); ok {
					note(text[:end])
					stripped.WriteString(text[:end])
					text = text[end:]
					continue
				}
			}
			if loc := missedFencePattern.FindStringIndex(text[codeStart:]); loc != nil && loc[0] == 0 {
				note(text[:codeStart+loc[1]])
				stripped.WriteString(text[:codeStart+loc[1]])
				text = text[codeStart+loc[1]:]
			} else if loc := missedInlinePattern.FindStringIndex(text[codeStart:]); loc != nil && loc[0] == 0 {
				note(text[:codeStart+loc[1]])
				stripped.WriteString(text[:codeStart+loc[1]])
				text = text[codeStart+loc[1]:]
			} else {
				// Unmatched backtick: ordinary text.
				note(text[:codeStart+1])
				stripped.WriteString(text[:codeStart+1])
				text = text[codeStart+1:]
			}
		default:
			note(text[:commentStart] + " ")
			stripped.WriteString(text[:commentStart])
			stripped.WriteString(" ")
			text = text[commentStart+len("<!--"):]
			inComment = true
		}
	}
	return stripped.String()
}

func missedTokens(text string) map[string]bool {
	text = stripMissedHTMLComments(text)
	// Drop generated badge and metadata lines (the CodeRabbit header
	// block) so boilerplate such as a Security category badge cannot
	// manufacture a token match.
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!--") || strings.Contains(trimmed, "<picture") || missedPureLinkPattern.MatchString(trimmed) {
			continue
		}
		kept = append(kept, line)
	}
	text = strings.Join(kept, "\n")
	text = removeMissedFences(text)
	// Inline spans first: a multi-backtick span may contain a literal
	// three-backtick run that the fence pattern would otherwise stop at.
	text = removeMissedCodeSpans(text)
	text = missedFencePattern.ReplaceAllString(text, " ")
	text = missedURLPattern.ReplaceAllString(text, " ")
	text = missedHTMLTagPattern.ReplaceAllString(text, " ")
	tokens := make(map[string]bool)
	for _, token := range missedTokenPattern.FindAllString(strings.ToLower(text), -1) {
		if len(token) < 3 || missedStopWords[token] {
			continue
		}
		tokens[token] = true
	}
	return tokens
}

// missedSimilarity is the overlap coefficient of two token sets: the shared
// vocabulary over the smaller set. A short Veriforge title inside a long
// CodeRabbit body can therefore still score highly when it truly describes
// the same defect.
func missedSimilarity(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	small, large := a, b
	if len(b) < len(a) {
		small, large = b, a
	}
	shared := 0
	for token := range small {
		if large[token] {
			shared++
		}
	}
	return float64(shared) / float64(len(small))
}

func missedShortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:12]
}

func missedCodeRabbitItemID(comment openComparatorComment) string {
	if comment.ID > 0 {
		return fmt.Sprintf("coderabbit-%d", comment.ID)
	}
	return "coderabbit-" + missedShortHash(comment.Path, strconv.Itoa(comment.Line), comment.Body)
}

func missedVeriforgeItemID(finding ReviewFinding) string {
	return "veriforge-" + missedShortHash(finding.File, strconv.Itoa(finding.Line), finding.Title, finding.Evidence)
}

// missedSummary reduces a CodeRabbit comment body to a one-line summary for
// triage listings. Badge and markup lines (the generated marker, picture
// badges, and metadata-only lines) are skipped in favor of the first
// substantive line, tags are stripped, whitespace is collapsed, and the
// result is truncated on a rune boundary.
func missedSummary(body string) string {
	body = stripMissedHTMLComments(body)
	var fallback string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "<!--") || missedPureLinkPattern.MatchString(trimmed) || strings.Contains(trimmed, "<picture") {
			continue
		}
		text := missedHTMLTagPattern.ReplaceAllString(trimmed, " ")
		text = missedURLPattern.ReplaceAllString(text, " ")
		text = strings.TrimSpace(strings.Trim(text, "#>*` "))
		if text == "" {
			continue
		}
		text = strings.Join(strings.Fields(text), " ")
		if fallback == "" {
			fallback = text
		}
		if len(strings.Fields(text)) >= 4 {
			return truncateMissedSummary(text)
		}
	}
	return truncateMissedSummary(fallback)
}

func truncateMissedSummary(text string) string {
	if utf8RuneCount(text) > missedSummaryMaxChars {
		return string([]rune(text)[:missedSummaryMaxChars]) + "…"
	}
	return text
}

func utf8RuneCount(s string) int { return len([]rune(s)) }

type missedPair struct {
	findingIdx int
	commentIdx int
	similarity float64
	lineDelta  int
	sameHead   bool
}

// matchMissedFindings classifies findings against comments with a greedy
// one-to-one assignment over eligible pairs. Eligibility requires the same
// normalized file, line proximity within missedLineTolerance when both lines
// are known, and token similarity at or above the threshold. When either
// text carries no comparable tokens, only an exact file and line match is
// eligible. Comments anchored to the reviewed head are matched before
// stale-head comments so a superseded duplicate cannot claim a finding the
// current head already reported. Within each group pairs are consumed in
// descending similarity order (then nearest line, then input order), so the
// assignment is fully deterministic.
func missedAliasKeys(recordedRawPaths []string) map[string]bool {
	groups := make(map[string]map[string]bool)
	for _, raw := range recordedRawPaths {
		key := normalizeMissedPath(raw)
		if groups[key] == nil {
			groups[key] = make(map[string]bool)
		}
		groups[key][raw] = true
	}
	aliasKeys := make(map[string]bool)
	for key, spellings := range groups {
		if len(spellings) > 1 {
			aliasKeys[key] = true
		}
	}
	return aliasKeys
}

func matchMissedFindings(findings []ReviewFinding, comments []openComparatorComment, headSHA string, recordedPaths, recordedRawPaths []string) []missedPair {
	findingTokens := make([]map[string]bool, len(findings))
	for i, finding := range findings {
		findingTokens[i] = missedTokens(finding.Title + " " + finding.Evidence)
	}
	commentTokens := make([]map[string]bool, len(comments))
	for i, comment := range comments {
		commentTokens[i] = missedTokens(comment.Body)
	}
	findingPaths := make([]string, len(findings))
	for i, finding := range findings {
		findingPaths[i] = normalizeMissedPath(finding.File)
	}
	commentPaths := make([]string, len(comments))
	for i, comment := range comments {
		commentPaths[i] = normalizeMissedPath(comment.Path)
	}
	aliasSpellings := make([]string, 0, len(recordedRawPaths)+len(comments))
	aliasSpellings = append(aliasSpellings, recordedRawPaths...)
	for _, comment := range comments {
		aliasSpellings = append(aliasSpellings, comment.Path)
	}
	aliasKeys := missedAliasKeys(aliasSpellings)
	var pairs []missedPair
	for fi := range findings {
		findingPath := findingPaths[fi]
		for ci, comment := range comments {
			if !missedFilesMatch(findingPaths, commentPaths, recordedPaths, aliasKeys, findings[fi].File, comment.Path, findingPath, commentPaths[ci]) {
				continue
			}
			if findings[fi].lineUnmappable && comment.Line > 0 {
				continue
			}
			lineDelta := -1
			if findings[fi].Line > 0 && comment.Line > 0 {
				lineDelta = findings[fi].Line - comment.Line
				if lineDelta < 0 {
					lineDelta = -lineDelta
				}
				if lineDelta > missedLineTolerance {
					continue
				}
			}
			similarity := missedSimilarity(findingTokens[fi], commentTokens[ci])
			if len(findingTokens[fi]) == 0 || len(commentTokens[ci]) == 0 {
				if lineDelta != 0 {
					continue
				}
			} else if similarity < missedSimilarityThreshold {
				continue
			}
			pairs = append(pairs, missedPair{findingIdx: fi, commentIdx: ci, similarity: similarity, lineDelta: lineDelta, sameHead: headSHA != "" && comment.CommitSHA == headSHA})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].sameHead != pairs[j].sameHead {
			return pairs[i].sameHead
		}
		if pairs[i].similarity != pairs[j].similarity {
			return pairs[i].similarity > pairs[j].similarity
		}
		di, dj := pairs[i].lineDelta, pairs[j].lineDelta
		if di < 0 {
			di = 1 << 30
		}
		if dj < 0 {
			dj = 1 << 30
		}
		if di != dj {
			return di < dj
		}
		if pairs[i].findingIdx != pairs[j].findingIdx {
			return pairs[i].findingIdx < pairs[j].findingIdx
		}
		return pairs[i].commentIdx < pairs[j].commentIdx
	})
	usedFindings := make(map[int]bool)
	usedComments := make(map[int]bool)
	accepted := pairs[:0]
	for _, pair := range pairs {
		if usedFindings[pair.findingIdx] || usedComments[pair.commentIdx] {
			continue
		}
		usedFindings[pair.findingIdx] = true
		usedComments[pair.commentIdx] = true
		accepted = append(accepted, pair)
	}
	return accepted
}

func missedSeverity(value string) string {
	if strings.TrimSpace(value) == "" {
		return missedSeverityUnknown
	}
	return strings.ToLower(strings.TrimSpace(value))
}

// recordedFindingsForComparison returns the recording's findings in Git line
// coordinates, ready for matching. gitNumberedFindings converts
// model-numbered lines (Python splitlines numbering) to Git lines against
// the recorded excerpt. Chunked jobs are the exception: their findings were
// already remapped to original-file lines by the chunk aggregator before
// being stored, so converting them again would shift every line of a file
// that contains a Unicode line separator. A chunked recording is recognized
// by its stored coverage or, when archive trimming dropped the coverage,
// by its Chunked marker — either way the findings are already in Git
// coordinates. The chunk remapper's unmappable-line markers do not survive
// the recording's JSON round-trip (the flag is unexported and never
// serialized with the finding), so the recording carries the affected
// indexes and they are re-applied here.
func recordedFindingsForComparison(record openReviewRecording) []ReviewFinding {
	if record.Coverage != nil || record.Chunked {
		findings := cloneFindings(record.Findings)
		for _, index := range record.UnmappableFindings {
			if index >= 0 && index < len(findings) {
				findings[index].lineUnmappable = true
			}
		}
		return findings
	}
	return gitNumberedFindings(record.Findings, record.Contents)
}

// missedComparisonComplete reports whether both comparison inputs finished:
// the model review completed and the comparator fetch finished without a
// pending retry. A failed fetch with no comments and a skipped model review
// must not read as a clean comparison with zero missed findings.
// missedFindingsIntact reports whether the recording proves its saved
// findings survived any budget trim: an explicit findings-truncated
// marker fails, and recordings written before the markers existed (only
// the general budget warning) are unknown and also fail. New-writer
// recordings that trimmed only contents carry the intact marker.
func missedFindingsIntact(record openReviewRecording) bool {
	hasBudgetWarning := false
	hasIntactWarning := false
	for _, warning := range record.Warnings {
		switch warning {
		case openRecordingFindingsTruncatedWarning:
			return false
		case openRecordingBudgetWarning:
			hasBudgetWarning = true
		case openRecordingFindingsIntactWarning:
			hasIntactWarning = true
		}
	}
	if hasBudgetWarning && !hasIntactWarning {
		return false
	}
	return true
}

// openRecordingAdmissionTruncated reports whether the admitted input was
// truncated. Recordings written before the stored coverage was corrected
// keep Complete: true on a truncated input, so readers refuse them through
// this flag. A recording without the flag proves nothing either way: the
// older Truncated flag is also set by archive trimming, which says nothing
// about how much of the input was admitted.
func openRecordingAdmissionTruncated(record openReviewRecording) bool {
	return record.AdmissionTruncated != nil && *record.AdmissionTruncated
}

func missedComparisonComplete(record openReviewRecording) bool {
	if record.Status != StateCompleted || record.ModelStatus != "reviewed" || record.ComparatorFetch.Truncated || !comparatorCollectionFinished(record.ComparatorFetch) {
		return false
	}
	// Stored chunk coverage is the record of what the review actually
	// covered. A chunked job with failed or unreviewed chunks (or one whose
	// input was truncated) did not see the whole change, so the comparison
	// is partial no matter how complete the archived excerpts look. A
	// chunked job whose coverage was lost (archive trim, legacy writer)
	// cannot prove completeness either, so it stays partial as well.
	if (record.Coverage != nil && !record.Coverage.Complete) || openRecordingAdmissionTruncated(record) {
		return false
	}
	if record.Chunked && record.Coverage == nil {
		return false
	}
	// Recorded content paths drive root and basename resolution while
	// matching. A budget trim that dropped the contents (while keeping
	// findings intact) changed the matcher's inputs, so the comparison
	// is partial even though the findings list survived.
	if record.FilesReviewed > 0 && len(record.Contents) == 0 {
		return false
	}
	return missedFindingsIntact(record)
}

// missedPathCouldCover reports whether an ambiguous finding path could
// still describe the candidate's file: normalized equality under an
// alias ambiguity, or a bare finding name suffix-matching the candidate.
func missedPathCouldCover(findingPath, commentPath string, recordedPaths []string, findingRaw, commentRaw string, recordedRawPaths []string) bool {
	if findingRaw != commentRaw {
		for _, recorded := range recordedRawPaths {
			if recorded == findingRaw {
				// The finding's raw spelling names a different
				// recorded file exactly; it cannot cover this comment.
				return false
			}
		}
	}
	if findingPath == commentPath {
		return true
	}
	if !strings.Contains(findingPath, "/") {
		// Apply the same reviewed-first resolution as the matcher: a
		// bare finding naming a reviewed root file, or resolving to
		// exactly one reviewed file, cannot possibly cover a comment
		// on a different file.
		for _, recorded := range recordedPaths {
			if recorded == findingPath {
				return false
			}
		}
		resolved := make(map[string]bool)
		for _, recorded := range recordedPaths {
			if strings.HasSuffix(recorded, "/"+findingPath) {
				resolved[recorded] = true
			}
		}
		if len(resolved) == 1 {
			for candidate := range resolved {
				return commentPath == candidate
			}
		}
		if len(resolved) > 1 {
			return strings.HasSuffix(commentPath, "/"+findingPath)
		}
	}
	return !strings.Contains(findingPath, "/") && strings.HasSuffix(commentPath, "/"+findingPath)
}

// missedCoverage reports whether any recorded finding covers the
// candidate comment, and whether an ambiguous finding path could cover
// it. Eligibility is per candidate, not the one-to-one assignment: a
// duplicate comment loses its finding to the first comment yet is still
// covered by that finding. Basenames resolve against the full eligible
// comment set, exactly as the comparison did.
func missedCoverage(record openReviewRecording, raw openComparatorComment, itemID string) (covered, ambiguous bool) {
	return prepareMissedCoverage(record).coverage(raw, itemID)
}

// missedCoverageIndex holds the recording-wide inputs every candidate
// coverage check shares: converted findings, normalized paths, alias
// keys, and per-text token sets. Preparing them once per comparison
// keeps coverage linear in the number of comments instead of
// rescanning and retokenizing for every unmatched candidate.
type missedCoverageIndex struct {
	coveringFindings  []ReviewFinding
	findingPaths      []string
	findingTokens     []map[string]bool
	eligibleComments  []openComparatorComment
	commentPaths      []string
	commentTokens     []map[string]bool
	recordedPaths     []string
	recordedRawPaths  []string
	aliasKeys         map[string]bool
	eligibleIndexByID map[string]int
}

func prepareMissedCoverage(record openReviewRecording) missedCoverageIndex {
	index := missedCoverageIndex{eligibleIndexByID: map[string]int{}}
	index.coveringFindings = recordedFindingsForComparison(record)
	index.findingPaths = make([]string, len(index.coveringFindings))
	index.findingTokens = make([]map[string]bool, len(index.coveringFindings))
	for i, finding := range index.coveringFindings {
		index.findingPaths[i] = normalizeMissedPath(finding.File)
		index.findingTokens[i] = missedTokens(finding.Title + " " + finding.Evidence)
	}
	for _, candidate := range record.ComparatorComments {
		if strings.TrimSpace(candidate.Path) == "" || strings.EqualFold(candidate.Side, "LEFT") {
			continue
		}
		if _, seen := index.eligibleIndexByID[missedCodeRabbitItemID(candidate)]; !seen {
			index.eligibleIndexByID[missedCodeRabbitItemID(candidate)] = len(index.eligibleComments)
		}
		index.eligibleComments = append(index.eligibleComments, candidate)
	}
	index.commentPaths = make([]string, len(index.eligibleComments))
	index.commentTokens = make([]map[string]bool, len(index.eligibleComments))
	for i, candidate := range index.eligibleComments {
		index.commentPaths[i] = normalizeMissedPath(candidate.Path)
		index.commentTokens[i] = missedTokens(candidate.Body)
	}
	for _, content := range record.Contents {
		index.recordedPaths = append(index.recordedPaths, normalizeMissedPath(content.Path))
		index.recordedRawPaths = append(index.recordedRawPaths, content.Path)
	}
	aliasSpellings := make([]string, 0, len(index.recordedRawPaths)+len(index.eligibleComments))
	aliasSpellings = append(aliasSpellings, index.recordedRawPaths...)
	for _, candidate := range index.eligibleComments {
		aliasSpellings = append(aliasSpellings, candidate.Path)
	}
	index.aliasKeys = missedAliasKeys(aliasSpellings)
	return index
}

func (index missedCoverageIndex) coverage(raw openComparatorComment, itemID string) (covered, ambiguous bool) {
	targetIndex, found := index.eligibleIndexByID[itemID]
	var target openComparatorComment
	var targetPath string
	var targetTokens map[string]bool
	if found {
		target = index.eligibleComments[targetIndex]
		targetPath = index.commentPaths[targetIndex]
		targetTokens = index.commentTokens[targetIndex]
	} else {
		target = raw
		targetPath = normalizeMissedPath(raw.Path)
		targetTokens = missedTokens(raw.Body)
	}
	aliasKeys := index.aliasKeys
	if !found {
		// Single-candidate fallback: only the recorded paths and the
		// target's own spelling participate, as before.
		aliasSpellings := append(append([]string{}, index.recordedRawPaths...), raw.Path)
		aliasKeys = missedAliasKeys(aliasSpellings)
	}
	for fi, finding := range index.coveringFindings {
		fileMatches := missedFilesMatch(index.findingPaths, index.effectiveCommentPaths(targetIndex, found, targetPath), index.recordedPaths, aliasKeys, finding.File, target.Path, index.findingPaths[fi], targetPath)
		if !fileMatches && !missedPathCouldCover(index.findingPaths[fi], targetPath, index.recordedPaths, finding.File, target.Path, index.recordedRawPaths) {
			continue
		}
		unmappableLocated := finding.lineUnmappable && target.Line > 0
		lineDelta := -1
		if finding.Line > 0 && target.Line > 0 {
			lineDelta = finding.Line - target.Line
			if lineDelta < 0 {
				lineDelta = -lineDelta
			}
			// Only a resolved file match may rule coverage out by line
			// distance: an ambiguous finding's line may be unconverted
			// (Python separators), so distance proves nothing there.
			if fileMatches && lineDelta > missedLineTolerance {
				continue
			}
		}
		findingTokens := index.findingTokens[fi]
		eligible := false
		if len(findingTokens) == 0 || len(targetTokens) == 0 {
			// An ambiguous finding's line may be unconverted, so a
			// line mismatch cannot rule it out as a possible cover.
			// An unmappable finding on a located comment is likewise
			// always a possible cover, tokenless or not: without
			// this it would be skipped before the ambiguity signal
			// below can mark it.
			eligible = lineDelta == 0 || !fileMatches || unmappableLocated
		} else {
			eligible = missedSimilarity(findingTokens, targetTokens) >= missedSimilarityThreshold
		}
		if !eligible {
			continue
		}
		if unmappableLocated {
			// An invalid finding line cannot prove the model reported
			// this located defect, but a token match means it
			// possibly did: possible coverage, never definite. This
			// holds for every located match that reaches the branch,
			// not only same-file ones, exactly as the normal path
			// below signals ambiguity for a possible file match.
			ambiguous = true
			continue
		}
		if fileMatches {
			covered = true
		} else {
			ambiguous = true
		}
	}
	return covered, ambiguous
}

// effectiveCommentPaths returns the eligible comment path set the
// file matcher resolves basenames against. When the target is not in
// the eligible set (single-candidate coverage calls), only the
// target's own path participates, mirroring the previous fallback.
func (index missedCoverageIndex) effectiveCommentPaths(targetIndex int, found bool, targetPath string) []string {
	if found {
		return index.commentPaths
	}
	return []string{targetPath}
}

// missedCommentBodyTruncated reports whether this comment's own body
// was shortened. Newer recordings carry the per-comment flag; older
// recordings only have the fetch-level flag, where a body saved at
// exactly the clamp length cannot be proven intact.
func missedCommentBodyTruncated(record openReviewRecording, comment openComparatorComment) bool {
	if comment.BodyTruncated != nil {
		return *comment.BodyTruncated
	}
	// Legacy recording without per-comment provenance: a body saved at
	// the clamp length under a truncated fetch cannot be proven intact.
	return record.ComparatorFetch.Truncated && len(comment.Body) > maxComparatorCommentChars-utf8.UTFMax
}

// missedExportBlockReason reports why a candidate cannot be exported
// from this recording, or "" when it can. It mirrors the buildExportEntry
// gates that are knowable from the recording alone.
func missedExportBlockReason(record openReviewRecording, comment openComparatorComment, itemID string) string {
	return missedExportBlockReasonIndexed(record, comment, itemID, nil)
}

func missedExportBlockReasonIndexed(record openReviewRecording, comment openComparatorComment, itemID string, index *missedCoverageIndex) string {
	return missedPromotionBlockReasonIndexed(record, comment, itemID, index, eval.LanguageFromPath, "Unsupported file type for export", false)
}

// missedProductionBlockReason reports why a confirmed candidate cannot be
// promoted into the production bug bank from this recording. It shares all
// recording evidence checks with eval export while using
// bugbank.LanguageFromPath (which also supports .mts/.cts TypeScript modules,
// Markdown, and CSS) and permitting different-head comments that carry
// non-empty diff_hunk evidence.
func missedProductionBlockReason(record openReviewRecording, comment openComparatorComment, itemID string) string {
	return missedPromotionBlockReasonIndexed(record, comment, itemID, nil, bugbank.LanguageFromPath, "Unsupported file type for production bug bank", true)
}

var missedCommitSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

func isValidMissedCommitSHA(sha string) bool {
	return missedCommitSHAPattern.MatchString(sha)
}

func hasUsableDiffHunk(hunk string) bool {
	trimmed := strings.TrimSpace(hunk)
	if trimmed == "" {
		return false
	}
	firstLine := trimmed
	if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
		firstLine = trimmed[:nl]
	}
	if !diffHunkStart.MatchString(firstLine) {
		return false
	}
	excerpt, _ := excerptFromDiffHunk(trimmed)
	return strings.TrimSpace(excerpt) != ""
}

func missedPromotionBlockReasonIndexed(
	record openReviewRecording,
	comment openComparatorComment,
	itemID string,
	index *missedCoverageIndex,
	langFromPath func(string) (string, bool),
	unsupportedLangReason string,
	allowDifferentHeadWithDiffHunk bool,
) string {
	if record.Status != StateCompleted || record.ModelStatus != "reviewed" {
		return "Model review did not complete"
	}
	if (record.Coverage != nil && !record.Coverage.Complete) || openRecordingAdmissionTruncated(record) {
		return "Chunk coverage was incomplete"
	}
	if record.Chunked && record.Coverage == nil {
		return "Chunked review has no stored coverage"
	}
	if !missedFindingsIntact(record) {
		return "Recorded findings are incomplete"
	}
	if missedCommentBodyTruncated(record, comment) {
		return "Comment body was truncated"
	}
	if comment.ID == 0 {
		return "Comment has no stable identity"
	}
	var covered, ambiguous bool
	if index != nil {
		covered, ambiguous = index.coverage(comment, itemID)
	} else {
		covered, ambiguous = missedCoverage(record, comment, itemID)
	}
	if covered {
		return "Already reported by the recorded review"
	}
	if ambiguous {
		return "A finding with an ambiguous path may cover this candidate"
	}
	if !isValidMissedCommitSHA(comment.CommitSHA) || !isValidMissedCommitSHA(record.CommitSHA) {
		return "Posted on a different head"
	}
	if !allowDifferentHeadWithDiffHunk && comment.CommitSHA != record.CommitSHA {
		return "Posted on a different head"
	}
	sameHead := strings.EqualFold(comment.CommitSHA, record.CommitSHA)
	if _, ok := langFromPath(comment.Path); !ok {
		return unsupportedLangReason
	}
	if sameHead {
		if _, _, err := missedExportExcerpt(record, comment); err != nil {
			return "Line was not in the reviewed excerpt"
		}
	} else if !hasUsableDiffHunk(comment.DiffHunk) {
		return "Posted on a different head without diff hunk evidence"
	}
	return ""
}

// missedRecordingRevision hashes the evidence an operator adjudicates: the
// recorded findings, reviewed contents, comparator comments, and the
// completeness markers that shape classification and export eligibility.
// Job and admission IDs and fetch timestamps are excluded deliberately: a
// re-review of the same head under a new job with identical evidence keeps
// PR-scoped decisions, while any refresh that changes the evidence — even
// under the same job — produces a different revision.
func missedRecordingRevision(record openReviewRecording) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			h.Write([]byte(part))
			h.Write([]byte{0})
		}
	}
	pr := ""
	if record.PullRequest != nil {
		pr = strconv.Itoa(*record.PullRequest)
	}
	write(record.Repository, pr, record.CommitSHA, string(record.Status), record.ModelStatus, record.Mode, strconv.FormatBool(record.Truncated), strconv.Itoa(record.FilesReviewed))
	for _, warning := range record.Warnings {
		write("warning", warning)
	}
	write("findings")
	if data, err := json.Marshal(record.Findings); err == nil {
		write(string(data))
	}
	write("contents")
	if data, err := json.Marshal(record.Contents); err == nil {
		write(string(data))
	}
	// Stored chunk coverage shapes classification and export eligibility
	// (an incomplete coverage forbids certification), so it is part of the
	// evidence a decision binds to. The section is emitted only when
	// coverage is present: a recording without coverage hashes exactly as
	// it did before this field existed, so its revision stays stable across
	// the upgrade. The unmappable-line indexes are emitted only when
	// non-empty, for the same reason: they change which findings may match
	// a located comment, so records that carry them hash differently.
	if record.Coverage != nil {
		write("coverage")
		if data, err := json.Marshal(*record.Coverage); err == nil {
			write(string(data))
		}
	}
	if len(record.UnmappableFindings) > 0 {
		write("unmappable-findings")
		for _, index := range record.UnmappableFindings {
			write(strconv.Itoa(index))
		}
	}
	write("comparator-fetch", record.ComparatorFetch.Status, strconv.FormatBool(record.ComparatorFetch.Truncated), strconv.FormatBool(record.ComparatorFetch.RetryPending))
	write("comparator-comments")
	comments := make([]openComparatorComment, len(record.ComparatorComments))
	for i, comment := range record.ComparatorComments {
		// Fetch timestamps are not evidence; the same comment recorded
		// by two jobs carries the same content under different fetch
		// times in test fixtures and must hash identically.
		comment.CreatedAt = time.Time{}
		comments[i] = comment
	}
	if data, err := json.Marshal(comments); err == nil {
		write(string(data))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// buildMissedComparison classifies one recording's findings and comments.
// LEFT-side comments anchor pre-image lines the reviewed source cannot map,
// so they are excluded; comments without a path cannot be located and are
// excluded as well. Adjudications are applied to coderabbit_only items.
func buildMissedComparison(record openReviewRecording, findings []ReviewFinding, adjudications map[string]missedAdjudication, generatedAt time.Time) missedComparison {
	comments := make([]openComparatorComment, 0, len(record.ComparatorComments))
	for _, comment := range record.ComparatorComments {
		if strings.TrimSpace(comment.Path) == "" || strings.EqualFold(comment.Side, "LEFT") {
			continue
		}
		comments = append(comments, comment)
	}
	recordedPaths := make([]string, 0, len(record.Contents))
	recordedRawPaths := make([]string, 0, len(record.Contents))
	for _, content := range record.Contents {
		recordedPaths = append(recordedPaths, normalizeMissedPath(content.Path))
		recordedRawPaths = append(recordedRawPaths, content.Path)
	}
	coverageIndex := prepareMissedCoverage(record)
	pairs := matchMissedFindings(findings, comments, record.CommitSHA, recordedPaths, recordedRawPaths)
	matchedFinding := make(map[int]missedPair)
	matchedComment := make(map[int]missedPair)
	for _, pair := range pairs {
		matchedFinding[pair.findingIdx] = pair
		matchedComment[pair.commentIdx] = pair
	}
	revision := missedRecordingRevision(record)
	comparison := missedComparison{
		JobID:             record.JobID,
		Repository:        record.Repository,
		PullRequest:       record.PullRequest,
		PullRequestURL:    record.PullRequestURL,
		CommitSHA:         record.CommitSHA,
		RecordingRevision: revision,
		GeneratedAt:       generatedAt,
		ModelStatus:       record.ModelStatus,
		ComparatorStatus:  record.ComparatorFetch.Status,
		Complete:          missedComparisonComplete(record),
		Items:             []missedItem{},
	}
	for ci, comment := range comments {
		summary := missedSummary(comment.Body)
		ref := missedCodeRabbitRef{ID: comment.ID, Author: comment.Author, HTMLURL: comment.HTMLURL, CommitSHA: comment.CommitSHA, CreatedAt: comment.CreatedAt}
		if pair, ok := matchedComment[ci]; ok {
			finding := findings[pair.findingIdx]
			findingCopy := finding
			comparison.Items = append(comparison.Items, missedItem{
				ID:                "matched-" + missedCodeRabbitItemID(comment),
				Classification:    missedMatched,
				Repository:        record.Repository,
				PullRequest:       record.PullRequest,
				File:              comment.Path,
				Line:              comment.Line,
				Severity:          missedSeverity(finding.Severity),
				Title:             finding.Title,
				Summary:           summary,
				SameHead:          comment.CommitSHA != "" && record.CommitSHA != "" && comment.CommitSHA == record.CommitSHA,
				Similarity:        math.Round(pair.similarity*1000) / 1000,
				VeriforgeFinding:  &findingCopy,
				CodeRabbitComment: &ref,
			})
			comparison.Counts.Matched++
			continue
		}
		item := missedItem{
			ID:                missedCodeRabbitItemID(comment),
			Classification:    missedCodeRabbitOnly,
			Status:            missedStatusCandidate,
			Repository:        record.Repository,
			PullRequest:       record.PullRequest,
			File:              comment.Path,
			Line:              comment.Line,
			Severity:          missedSeverityUnknown,
			Title:             summary,
			Summary:           summary,
			SameHead:          comment.CommitSHA != "" && record.CommitSHA != "" && comment.CommitSHA == record.CommitSHA,
			CodeRabbitComment: &ref,
		}
		// A decision binds to the recording evidence shown when it was
		// made. A refresh that changed that evidence under the same job
		// (or a decision stored before revisions existed) no longer
		// applies: the candidate returns to unadjudicated instead of
		// carrying a confirmation onto different evidence.
		if adjudication, ok := adjudications[missedAdjudicationKey(item.ID, revision)]; ok && adjudication.Revision == revision {
			item.Status = adjudication.Status
			item.ExportedEntryID = adjudication.ExportedEntryID
			item.exportCompleted = adjudication.ExportCompleted
			item.AdjudicatedBy = adjudication.UpdatedBy
			item.AdjudicatedSeq = adjudication.Seq
			if !adjudication.UpdatedAt.IsZero() {
				at := adjudication.UpdatedAt
				item.AdjudicatedAt = &at
			}
		}
		item.ExportReason = missedExportBlockReasonIndexed(record, comment, item.ID, &coverageIndex)
		item.ExportEligible = item.ExportReason == ""
		comparison.Items = append(comparison.Items, item)
		comparison.Counts.CodeRabbitOnly++
	}
	for fi, finding := range findings {
		if _, ok := matchedFinding[fi]; ok {
			continue
		}
		findingCopy := finding
		comparison.Items = append(comparison.Items, missedItem{
			ID:               missedVeriforgeItemID(finding),
			Classification:   missedVeriforgeOnly,
			Repository:       record.Repository,
			PullRequest:      record.PullRequest,
			File:             finding.File,
			Line:             finding.Line,
			Severity:         missedSeverity(finding.Severity),
			Title:            finding.Title,
			VeriforgeFinding: &findingCopy,
		})
		comparison.Counts.VeriforgeOnly++
	}
	sortMissedItems(comparison.Items)
	return comparison
}

func missedSeverityRank(severity string) int {
	switch strings.ToLower(severity) {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	case "info":
		return 4
	default:
		return 5
	}
}

func sortMissedItems(items []missedItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if missedSeverityRank(items[i].Severity) != missedSeverityRank(items[j].Severity) {
			return missedSeverityRank(items[i].Severity) < missedSeverityRank(items[j].Severity)
		}
		if items[i].File != items[j].File {
			return items[i].File < items[j].File
		}
		if items[i].Line != items[j].Line {
			return items[i].Line < items[j].Line
		}
		return items[i].ID < items[j].ID
	})
}

// missedAdjudication is the durable operator decision for one missed
// candidate, keyed by the candidate item ID.
type missedAdjudication struct {
	ItemID          string    `json:"item_id"`
	Status          string    `json:"status"`
	UpdatedBy       string    `json:"updated_by"`
	UpdatedAt       time.Time `json:"updated_at"`
	ExportedEntryID string    `json:"exported_entry_id,omitempty"`
	// ExportCompleted records that the export finished its durability
	// barrier. Completed markers stay visible while their entry exists
	// even if a later directory sync fails; pending markers (persisted
	// before entry creation) stay hidden until verified durable.
	ExportCompleted bool `json:"export_completed,omitempty"`
	// Seq is a store-lock-assigned monotonic decision version for this
	// store key. Clients order acknowledgments by it, not by timestamps,
	// so a backward server clock cannot discard a newer decision.
	Seq uint64 `json:"seq,omitempty"`
	// Revision is the recording revision displayed when the decision was
	// made (see missedRecordingRevision). Decisions without one predate
	// revision binding and no longer apply.
	Revision string `json:"revision,omitempty"`
	// ExportSourceJobID is the recording job whose report started a
	// pending export. Retries rebuild the entry from that job's report
	// so the entry identity and payload stay paired.
	ExportSourceJobID string `json:"export_source_job_id,omitempty"`
}

type missedAdjudicationFile struct {
	Key   string                        `json:"key"`
	Items map[string]missedAdjudication `json:"items"`
}

var missedStoreKeyPattern = regexp.MustCompile(`^(open-[0-9a-f]{24}|pr-[0-9a-f]{12})(-shard-[0-9]{1,2}(-overflow-[0-9]{1,3}|-gen[0-9]{1,18}-chunk[0-9]{1,3}|-manifest)?)?$`)

// missedStoreKey scopes adjudications to a pull request rather than one
// recording job, so decisions survive a push that reviews a new head under
// a new job ID. Diff-only recordings without a pull request fall back to
// their job ID.
func missedStoreKey(repository string, pullRequest *int, jobID string) string {
	if pullRequest != nil && *pullRequest >= 1 && strings.TrimSpace(repository) != "" {
		return "pr-" + missedShortHash(repository, strconv.Itoa(*pullRequest))
	}
	return jobID
}

// missedStore persists adjudications as one JSON file per missed-store key in a
// dedicated directory beside the recordings. It never holds findings or
// comments, so a comparison refresh cannot resurrect a decided candidate.
type missedStore struct {
	dir      string
	clock    func() time.Time
	mu       sync.Mutex
	lockFile *os.File
	// pendingDirSyncs holds directories created by an earlier
	// initialization whose durability sync has not succeeded yet.
	// Writes keep retrying them and are not acknowledged until the
	// list drains; an initialized store leaves it empty and skips
	// ancestor syncs entirely.
	pendingDirSyncs []string
}

func missedDirFromEnv() string {
	if dir := strings.TrimSpace(os.Getenv("VERIFORGE_MISSED_FINDINGS_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(eval.DatasetDirFromEnv(os.Getenv), "missed-findings")
}

func newMissedStore(dir string) (*missedStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("missed findings directory is empty")
	}
	// The directory is created lazily on the first write so merely
	// constructing a handler (for example in unrelated tests) never touches
	// the production path. Resolve relative paths so journal plans always
	// record absolute directories a later process can discover.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve missed findings directory: %w", err)
	}
	return &missedStore{dir: canonicalMissedPath(abs), clock: func() time.Time { return time.Now().UTC() }}, nil
}

func newMissedStoreFromEnv() *missedStore {
	store, err := newMissedStore(missedDirFromEnv())
	if err != nil {
		log.Printf("veriforge platform: missed finding adjudication disabled: %s", sanitizeForLog(err.Error()))
		return nil
	}
	return store
}

func (s *missedStore) path(key string) (string, error) {
	if !missedStoreKeyPattern.MatchString(key) {
		return "", errors.New("invalid missed findings store key")
	}
	return filepath.Join(s.dir, key+".json"), nil
}

func missedShardKey(key string, shard int) string {
	return fmt.Sprintf("%s-shard-%d", key, shard)
}

func missedShardFor(itemID string) int {
	value, err := strconv.ParseUint(missedShortHash(itemID)[:2], 16, 8)
	if err != nil {
		return 0
	}
	return int(value % missedStoreShards)
}

func (s *missedStore) lockFileLocked() (*os.File, error) {
	if s.lockFile != nil {
		return s.lockFile, nil
	}
	if err := s.createDirLocked(); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(s.dir, "missed-store.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	s.lockFile = file
	return file, nil
}

func (s *missedStore) flockExclusive() (func(), error) {
	file, err := s.lockFileLocked()
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }, nil
}

func (s *missedStore) flockShared() (func(), error) {
	file, err := s.lockFileLocked()
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }, nil
}

type missedShardManifest struct {
	Key        string   `json:"key"`
	Generation int64    `json:"generation"`
	Files      []string `json:"files"`
}

func (s *missedStore) readShardManifest(shardKey string) (missedShardManifest, bool, error) {
	path, err := s.path(shardKey + "-manifest")
	if err != nil {
		return missedShardManifest{}, false, err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return missedShardManifest{}, false, nil
	}
	if err != nil {
		return missedShardManifest{}, false, err
	}
	var manifest missedShardManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return missedShardManifest{}, false, err
	}
	if manifest.Key != shardKey {
		return missedShardManifest{}, false, errors.New("missed findings shard manifest identity is invalid")
	}
	return manifest, true, nil
}

// loadLocked merges the legacy single file (when present) with the shard
// files, shard entries winning. Decisions are partitioned by candidate ID
// across missedStoreShards files so a long-lived PR keeps accepting new
// adjudications after any one file reaches its size bound.
func (s *missedStore) loadLocked(key string) (missedAdjudicationFile, error) {
	merged := map[string]missedAdjudication{}
	mergeFile := func(fileKey string) error {
		path, err := s.path(fileKey)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(body) > maxMissedAdjudicationFile {
			return errors.New("missed findings adjudication file exceeds maximum size")
		}
		var file missedAdjudicationFile
		if err := json.Unmarshal(body, &file); err != nil {
			return err
		}
		if file.Key != fileKey {
			return errors.New("missed findings adjudication identity is invalid")
		}
		for itemID, item := range file.Items {
			merged[itemID] = item
		}
		return nil
	}
	if err := mergeFile(key); err != nil {
		return missedAdjudicationFile{}, err
	}
	for shard := 0; shard < missedStoreShards; shard++ {
		shardKey := missedShardKey(key, shard)
		manifest, hasManifest, err := s.readShardManifest(shardKey)
		if err != nil {
			return missedAdjudicationFile{}, err
		}
		if hasManifest {
			// A manifest-listed file is part of the committed
			// generation: its absence is an error, never an
			// incomplete merge.
			for _, fileKey := range manifest.Files {
				filePath, err := s.path(fileKey)
				if err != nil {
					return missedAdjudicationFile{}, err
				}
				if _, err := os.Stat(filePath); err != nil {
					return missedAdjudicationFile{}, err
				}
				if err := mergeFile(fileKey); err != nil {
					return missedAdjudicationFile{}, err
				}
			}
			continue
		}
		if err := mergeFile(shardKey); err != nil {
			return missedAdjudicationFile{}, err
		}
		for overflow := 0; ; overflow++ {
			overflowKey := fmt.Sprintf("%s-overflow-%d", shardKey, overflow)
			overflowPath, err := s.path(overflowKey)
			if err != nil {
				return missedAdjudicationFile{}, err
			}
			if _, err := os.Stat(overflowPath); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					break
				}
				return missedAdjudicationFile{}, err
			}
			if err := mergeFile(overflowKey); err != nil {
				return missedAdjudicationFile{}, err
			}
		}
	}
	return missedAdjudicationFile{Key: key, Items: merged}, nil
}

// flockSharedRead takes the shared lock for a read without ever
// creating anything: a store directory or lock file that does not
// exist yet means no writer has initialized the store, so the read
// simply observes an empty store instead of initializing it.
func (s *missedStore) flockSharedRead() (func(), bool, error) {
	file, err := os.OpenFile(filepath.Join(s.dir, "missed-store.lock"), os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		file.Close()
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, true, nil
}

func (s *missedStore) load(key string) (map[string]missedAdjudication, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, acquired, err := s.flockSharedRead()
	if err != nil {
		return nil, err
	}
	if !acquired {
		return map[string]missedAdjudication{}, nil
	}
	defer unlock()
	file, err := s.loadLocked(key)
	if err != nil {
		return nil, err
	}
	return file.Items, nil
}

// syncMissedDir is a var so tests can inject sync failures and
// verify directory initialization stays retryable.
var syncMissedDir = func(parent string) error {
	// Open as a directory without following symlinks so a special
	// file named by a journal fails immediately instead of blocking.
	dir, err := os.OpenFile(parent, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// missedShardChunkGroups splits one shard's item IDs into groups whose
// marshaled files each fit the per-file cap, so a shard filling up
// spills into additional generation chunk files instead of rejecting
// further decisions. Groups are measured with the longest generation
// key so final bodies always fit.
func missedShardChunkGroups(measureKey string, shardItems map[string]missedAdjudication) ([][]string, error) {
	ids := make([]string, 0, len(shardItems))
	for id := range shardItems {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	groups := [][]string{ids}
	fitsGroup := func(group []string) bool {
		items := make(map[string]missedAdjudication, len(group))
		for _, id := range group {
			items[id] = shardItems[id]
		}
		body, err := json.MarshalIndent(missedAdjudicationFile{Key: measureKey, Items: items}, "", "  ")
		return err == nil && len(body) <= maxMissedAdjudicationFile
	}
	for {
		split := -1
		for i, group := range groups {
			if len(group) > 1 && !fitsGroup(group) {
				split = i
				break
			}
		}
		if split < 0 {
			break
		}
		group := groups[split]
		half := len(group) / 2
		grown := make([][]string, 0, len(groups)+1)
		grown = append(grown, groups[:split]...)
		grown = append(grown, group[:half], group[half:])
		grown = append(grown, groups[split+1:]...)
		groups = grown
	}
	return groups, nil
}

// publishShardLocked commits one shard as a new manifest generation.
// The boolean reports whether the generation is readable: failures
// before the manifest rename return an error, a failed directory sync
// after publication also returns an error (the prior generation stays
// in place and callers must not acknowledge yet), and cleanup failures
// after publication are logged and swallowed.
func (s *missedStore) publishShardLocked(key string, shard int, shardItems map[string]missedAdjudication) (bool, error) {
	shardKey := missedShardKey(key, shard)
	manifestKey := shardKey + "-manifest"
	previous, hasPrevious, err := s.readShardManifest(shardKey)
	if err != nil {
		return false, err
	}
	var previousFiles []string
	if hasPrevious {
		previousFiles = previous.Files
	} else {
		previousFiles = append(previousFiles, shardKey)
		for overflow := 0; ; overflow++ {
			overflowKey := fmt.Sprintf("%s-overflow-%d", shardKey, overflow)
			overflowPath, err := s.path(overflowKey)
			if err != nil {
				return false, err
			}
			if _, err := os.Stat(overflowPath); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					break
				}
				return false, err
			}
			previousFiles = append(previousFiles, overflowKey)
		}
	}
	generation := int64(1)
	if hasPrevious {
		generation = previous.Generation + 1
	}
	groups, err := missedShardChunkGroups(shardKey+"-gen999999999-chunk999", shardItems)
	if err != nil {
		return false, err
	}
	fileKeys := make([]string, 0, len(groups))
	for index := range groups {
		fileKeys = append(fileKeys, fmt.Sprintf("%s-gen%d-chunk%d", shardKey, generation, index))
	}
	writeBody := func(fileKey string, body []byte) error {
		target, err := s.path(fileKey)
		if err != nil {
			return err
		}
		if existing, err := os.ReadFile(target); err == nil && string(existing) == string(body) {
			return nil
		}
		return writeOpenRecordingBytesAtomic(target, body)
	}
	for index, group := range groups {
		items := make(map[string]missedAdjudication, len(group))
		for _, id := range group {
			items[id] = shardItems[id]
		}
		body, err := json.MarshalIndent(missedAdjudicationFile{Key: fileKeys[index], Items: items}, "", "  ")
		if err != nil {
			return false, err
		}
		if len(body) > maxMissedAdjudicationFile {
			return false, errors.New("missed findings adjudication file exceeds maximum size")
		}
		if err := writeBody(fileKeys[index], body); err != nil {
			return false, err
		}
	}
	manifestBody, err := json.MarshalIndent(missedShardManifest{Key: shardKey, Generation: generation, Files: fileKeys}, "", "  ")
	if err != nil {
		return false, err
	}
	if err := writeBody(manifestKey, manifestBody); err != nil {
		// The rename may have landed before a sync failed. If this
		// generation is now the readable manifest, retry the sync
		// below before treating the shard as durable.
		if current, exists, readErr := s.readShardManifest(shardKey); !(readErr == nil && exists && current.Generation == generation) {
			return false, err
		}
	}
	// The manifest rename is durable only after this sync. Until it
	// succeeds the previous generation stays in place and callers must
	// not acknowledge the decision; a retry re-syncs (or republishes)
	// before acknowledging.
	if err := syncMissedDir(s.dir); err != nil {
		return true, fmt.Errorf("sync missed findings directory: %w", err)
	}
	current := make(map[string]bool, len(fileKeys))
	for _, fileKey := range fileKeys {
		current[fileKey] = true
	}
	for _, fileKey := range previousFiles {
		if current[fileKey] {
			continue
		}
		target, err := s.path(fileKey)
		if err != nil {
			log.Printf("veriforge platform: could not clean previous missed shard generation: %s", sanitizeForLog(err.Error()))
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("veriforge platform: could not remove previous missed shard generation file: %s", sanitizeForLog(err.Error()))
		}
	}
	// A generation whose manifest sync failed kept its predecessor
	// chunks for rollback; the retry above only named the immediately
	// previous manifest, so sweep every chunk file of this shard that
	// the now-durable manifest does not reference.
	if entries, err := os.ReadDir(s.dir); err != nil {
		log.Printf("veriforge platform: could not list missed shard generations for cleanup: %s", sanitizeForLog(err.Error()))
	} else {
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasPrefix(name, shardKey+"-gen") || !strings.HasSuffix(name, ".json") {
				continue
			}
			if current[strings.TrimSuffix(name, ".json")] {
				continue
			}
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("veriforge platform: could not remove unreferenced missed shard generation file: %s", sanitizeForLog(err.Error()))
			}
		}
	}
	return true, nil
}

func (s *missedStore) prepareDirLocked() error {
	if err := s.createDirLocked(); err != nil {
		return err
	}
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return fmt.Errorf("protect missed findings directory: %w", err)
	}
	return nil
}

// validMissedInitJournal reports whether journal contents are a complete
// plan (non-empty, every line an absolute path). A partial copy from a
// failed write is invalid and must not suppress an intact ancestor plan.
// maxMissedInitJournalBytes bounds journal files; writers refuse
// plans that recovery could not read back.
const maxMissedInitJournalBytes = 1 << 20

// encodeMissedInitJournal renders a sync plan as a JSON string
// array. Each path is base64-prefixed so arbitrary filesystem bytes
// (newlines, invalid UTF-8) survive exactly; plain elements from
// earlier JSON journals decode as themselves.
func encodeMissedInitJournal(dirs []string) []byte {
	elems := make([]string, len(dirs))
	for i, dir := range dirs {
		elems[i] = "b64:" + base64.RawStdEncoding.EncodeToString([]byte(dir))
	}
	encoded, err := json.Marshal(elems)
	if err != nil {
		return nil
	}
	return append(encoded, '\n')
}

func decodeMissedInitJournalElems(elems []string) []string {
	dirs := make([]string, len(elems))
	for i, elem := range elems {
		if strings.HasPrefix(elem, "b64:") {
			if decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(elem, "b64:")); err == nil {
				dirs[i] = string(decoded)
				continue
			}
		}
		dirs[i] = elem
	}
	return dirs
}

// missedJournalLines decodes journal contents. New journals are a
// JSON string array, so a directory name containing a newline stays
// one record; legacy newline-separated journals are still read,
// splitting on the terminating newline only so a trailing space in
// a directory name survives.
func missedJournalLines(data []byte) []string {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "[") {
		var elems []string
		if err := json.Unmarshal([]byte(trimmed), &elems); err == nil {
			return decodeMissedInitJournalElems(elems)
		}
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// readMissedJournalFile reads a journal without ever blocking on a
// special file: the open is nonblocking and does not follow
// symlinks, the descriptor must refer to a regular file, and the
// read is bounded.
func readMissedJournalFile(p string) ([]byte, error) {
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("missed init journal %s is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxMissedInitJournalBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxMissedInitJournalBytes {
		return nil, fmt.Errorf("missed init journal %s exceeds size limit", p)
	}
	return data, nil
}

// canonicalMissedPath resolves symlinks in the longest existing
// prefix of path and reattaches the not-yet-existing remainder
// lexically, so paths below a not-yet-created directory still
// canonicalize through their existing ancestors.
func canonicalMissedPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	suffix := ""
	for cur := abs; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			if suffix == "" {
				return resolved
			}
			return filepath.Join(resolved, suffix)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		suffix = filepath.Join(filepath.Base(cur), suffix)
		cur = parent
	}
}

// missedPathOnStoreChain reports whether dir is storeDir itself or
// one of its ancestors: the directories whose sync this store's own
// writes depend on. Both paths are canonicalized first so a symlink
// alias of the same directory still matches the chain.
func missedPathOnStoreChain(dir, storeDir string) bool {
	dir = canonicalMissedPath(dir)
	storeDir = canonicalMissedPath(storeDir)
	if dir == storeDir {
		return true
	}
	rel, err := filepath.Rel(dir, storeDir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validMissedInitJournal(data []byte) bool {
	// A journal that opens as JSON must parse as JSON: falling back
	// to legacy line splitting would let a truncated plan pass (and
	// suppress an intact ancestor copy) with fragment paths.
	if strings.HasPrefix(strings.TrimSpace(string(data)), "[") {
		var elems []string
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &elems); err != nil || len(elems) == 0 {
			return false
		}
		for _, dir := range decodeMissedInitJournalElems(elems) {
			if dir == "" || !filepath.IsAbs(dir) {
				return false
			}
		}
		return true
	}
	lines := missedJournalLines(data)
	if len(lines) == 0 {
		return false
	}
	for _, dir := range lines {
		if dir == "" || !filepath.IsAbs(dir) {
			return false
		}
	}
	return true
}

// writeMissedInitJournal publishes a journal atomically (temp file,
// fsync, rename, directory sync) so readers only ever see complete plans.
func writeMissedInitJournal(path string, dirs []string) error {
	// Refuse a plan recovery could not read back, before any
	// directory is created for it.
	encoded := encodeMissedInitJournal(dirs)
	if encoded == nil || len(encoded) > maxMissedInitJournalBytes {
		return fmt.Errorf("record pending missed findings directory syncs: plan exceeds recoverable size")
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".init-journal-*")
	if err != nil {
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(encoded); err != nil {
		tmp.Close()
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	if err := syncMissedDir(dir); err != nil {
		return fmt.Errorf("record pending missed findings directory syncs: %w", err)
	}
	return nil
}

// createDirLocked creates the store directory and syncs the
// directories this call actually created (plus any left pending by a
// failed earlier initialization), so a steady-state store never
// reopens pre-existing ancestors on every write. A failed sync is
// kept retryable in pendingDirSyncs and returned as an error, so no
// decision is acknowledged before the directory entries that hold it
// are durable; an already initialized (pre-created) store has no
// pending work and writes proceed without ancestor syncs.
func (s *missedStore) createDirLocked() error {
	var created []string
	anchor := s.dir
	for dir := s.dir; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			anchor = dir
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("create missed findings directory: %w", err)
		}
		created = append(created, dir)
		if parent := filepath.Dir(dir); parent == dir {
			anchor = dir
			break
		}
	}
	// Journal the initialization plan in the anchor (the highest
	// existing ancestor) BEFORE creating any directory links, shared
	// across handles and restarts: a second handle must not treat a
	// visible directory whose ancestor syncs are still pending as
	// initialized and acknowledge on the leaf sync alone, and a failed
	// journal write leaves no created links to lose track of.
	journalName := ".veriforge-missed-init-" + missedShortHash(s.dir) + ".pending"
	journalPath := filepath.Join(anchor, journalName)
	leafJournalPath := filepath.Join(s.dir, journalName)
	legacyPendingPath := filepath.Join(s.dir, ".dir-init-pending")
	todo := append([]string{}, s.pendingDirSyncs...)
	queued := make(map[string]bool, len(todo))
	for _, dir := range todo {
		queued[dir] = true
	}
	// Discover a journal left by a concurrent or crashed writer: leaf
	// copies first, then ancestors upward (the creating writer's anchor
	// is an ancestor once the store directory exists).
	foundJournalPath := ""
	var journalReadErr error
	ownJournalQueued := false
	noteJournalRead := func(err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && journalReadErr == nil {
			journalReadErr = err
		}
	}
	queueJournal := func(data []byte, foreign bool) {
		if !foreign {
			ownJournalQueued = true
		}
		for _, dir := range missedJournalLines(data) {
			if dir == "" {
				continue
			}
			if !filepath.IsAbs(dir) {
				if abs, err := filepath.Abs(dir); err == nil {
					dir = abs
				}
			}
			// A foreign store's journal may still be waiting on a
			// sync this store does not need. Import only the targets
			// on this store's own ancestor chain; the full plan is
			// still recovered from this store's own journal.
			if foreign && !missedPathOnStoreChain(dir, s.dir) {
				continue
			}
			if !queued[dir] {
				todo = append(todo, dir)
				queued[dir] = true
			}
		}
	}
	for _, candidate := range []string{leafJournalPath, legacyPendingPath} {
		data, readErr := readMissedJournalFile(candidate)
		noteJournalRead(readErr)
		if readErr == nil && validMissedInitJournal(data) {
			foundJournalPath = candidate
			queueJournal(data, false)
			break
		}
	}
	if foundJournalPath == "" {
		for dir := filepath.Dir(s.dir); ; dir = filepath.Dir(dir) {
			candidate := filepath.Join(dir, journalName)
			data, readErr := readMissedJournalFile(candidate)
			noteJournalRead(readErr)
			if readErr == nil && validMissedInitJournal(data) {
				foundJournalPath = candidate
				queueJournal(data, false)
				break
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	// Sweep ancestors for other stores' journals (the eval dataset
	// store defaults above this directory and may have created a shared
	// ancestor whose sync is still pending): syncing their listed
	// parents here coordinates the two initializers without either
	// store claiming the other's marker.
	for dir := s.dir; ; dir = filepath.Dir(dir) {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasPrefix(name, ".veriforge-") || !strings.HasSuffix(name, ".pending") || name == journalName {
					continue
				}
				// Foreign read errors are ignored (see createDirLocked
				// own-journal handling): only own journal failures
				// are fatal.
				data, readErr := readMissedJournalFile(filepath.Join(dir, name))
				if readErr == nil && validMissedInitJournal(data) {
					queueJournal(data, true)
				}
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	// No intact OWN journal copy and no in-memory pending plan
	// supplied this store's recoverable syncs (a foreign journal
	// may carry only part of the plan): an unreadable journal must
	// fail here instead of letting this write acknowledge while
	// recorded parent syncs may still be pending.
	if journalReadErr != nil && !ownJournalQueued && len(s.pendingDirSyncs) == 0 {
		return fmt.Errorf("read missed findings init journal: %w", journalReadErr)
	}
	for _, dir := range created {
		if !queued[dir] {
			todo = append(todo, dir)
			queued[dir] = true
		}
	}
	if len(created) > 0 {
		if topParent := filepath.Dir(created[len(created)-1]); !queued[topParent] {
			todo = append(todo, topParent)
		}
	}
	if len(todo) > 0 {
		if err := writeMissedInitJournal(journalPath, todo); err != nil {
			s.pendingDirSyncs = append([]string{}, todo...)
			return err
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create missed findings directory: %w", err)
	}
	if len(todo) > 0 {
		// Leaf copy so later handles anchored at the existing store
		// directory discover the plan; the anchor journal remains as
		// well and a failure here leaves it to resume from.
		if err := writeMissedInitJournal(leafJournalPath, todo); err != nil {
			s.pendingDirSyncs = append([]string{}, todo...)
			return err
		}
	}
	for i, dir := range todo {
		if err := syncMissedDir(dir); err != nil {
			// A missing directory on this store's own chain is a
			// required parent whose sync cannot be skipped: keep
			// the pending plan and fail so the next writer retries.
			// Only off-chain targets may be tolerated as gone.
			if errors.Is(err, os.ErrNotExist) && !missedPathOnStoreChain(dir, s.dir) {
				continue
			}
			s.pendingDirSyncs = append([]string{}, todo[i:]...)
			return fmt.Errorf("sync created missed findings directory: %w", err)
		}
	}
	s.pendingDirSyncs = nil
	if len(todo) > 0 {
		for _, path := range []string{foundJournalPath, journalPath, leafJournalPath, legacyPendingPath} {
			if path == "" {
				continue
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("clear pending missed findings directory syncs: %w", err)
			}
		}
		if err := syncMissedDir(anchor); err != nil {
			return fmt.Errorf("clear pending missed findings directory syncs: %w", err)
		}
		if err := syncMissedDir(s.dir); err != nil {
			return fmt.Errorf("clear pending missed findings directory syncs: %w", err)
		}
	}
	markerPath := filepath.Join(s.dir, ".dir-initialized")
	if _, err := os.Stat(markerPath); err != nil {
		marker, err := os.OpenFile(markerPath, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("create missed findings initialization marker: %w", err)
		}
		if err := marker.Close(); err != nil {
			return fmt.Errorf("create missed findings initialization marker: %w", err)
		}
		if err := syncMissedDir(s.dir); err != nil {
			return fmt.Errorf("create missed findings initialization marker: %w", err)
		}
	}
	return nil
}

func partitionMissedShards(items map[string]missedAdjudication) []map[string]missedAdjudication {
	shards := make([]map[string]missedAdjudication, missedStoreShards)
	for i := range shards {
		shards[i] = map[string]missedAdjudication{}
	}
	for itemID, item := range items {
		shard := missedShardFor(itemID)
		shards[shard][itemID] = item
	}
	return shards
}

func (s *missedStore) saveLocked(key string, items map[string]missedAdjudication) error {
	if err := s.prepareDirLocked(); err != nil {
		return err
	}
	shards := partitionMissedShards(items)
	for shard, shardItems := range shards {
		if _, err := s.publishShardLocked(key, shard, shardItems); err != nil {
			return err
		}
	}
	if err := syncMissedDir(s.dir); err != nil {
		return fmt.Errorf("sync missed findings directory: %w", err)
	}
	if legacyPath, err := s.path(key); err == nil {
		_ = os.Remove(legacyPath)
	}
	return nil
}

func (s *missedStore) update(key string, mutate func(map[string]missedAdjudication)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.flockExclusive()
	if err != nil {
		return err
	}
	defer unlock()
	file, err := s.loadLocked(key)
	if err != nil {
		return err
	}
	if err := s.prepareDirLocked(); err != nil {
		return err
	}
	before := make(map[string]missedAdjudication, len(file.Items))
	for id, item := range file.Items {
		before[id] = item
	}
	mutate(file.Items)
	// Publish only the shards the mutation changed. A migration runs
	// inside the changed shard's publish (its previous implicit or
	// legacy files are cleaned up there), so a pre-commit failure
	// leaves the previous decisions readable and a post-commit
	// failure is logged by publishShardLocked instead of failing a
	// decision that is already stored.
	if err := s.publishChangedShardsLocked(key, before, file.Items); err != nil {
		return err
	}
	// Always finish with a directory sync: a retry whose manifest
	// rename already landed finds no changed shards, but the failed
	// sync from the first attempt must still be retried before the
	// decision is acknowledged.
	if err := syncMissedDir(s.dir); err != nil {
		return fmt.Errorf("sync missed findings directory: %w", err)
	}
	return nil
}

// publishChangedShardsLocked publishes only the shards whose contents
// differ between before and after.
func (s *missedStore) publishChangedShardsLocked(key string, before, after map[string]missedAdjudication) error {
	beforeShards := partitionMissedShards(before)
	afterShards := partitionMissedShards(after)
	for shard := range afterShards {
		if reflect.DeepEqual(beforeShards[shard], afterShards[shard]) {
			continue
		}
		if _, err := s.publishShardLocked(key, shard, afterShards[shard]); err != nil {
			return err
		}
	}
	return nil
}

// saveChangedLocked publishes only changed shards and syncs the store
// directory, for callers already holding the store lock with a
// before-snapshot of the items map.
func (s *missedStore) saveChangedLocked(key string, before, after map[string]missedAdjudication) error {
	if err := s.publishChangedShardsLocked(key, before, after); err != nil {
		return err
	}
	if err := syncMissedDir(s.dir); err != nil {
		return fmt.Errorf("sync missed findings directory: %w", err)
	}
	return nil
}

func (s *missedStore) withLock(key string, fn func(map[string]missedAdjudication) error) error {
	_, err := s.withLockPersist(key, func(items map[string]missedAdjudication) (bool, error) {
		return true, fn(items)
	})
	return err
}

// withLockPersist runs fn under the store locks and saves afterwards
// only when fn reports that it still needs to persist. Export paths
// that already persisted their marker before creating the dataset
// entry use this to avoid a second save failing an exported decision.
func (s *missedStore) withLockPersist(key string, fn func(map[string]missedAdjudication) (bool, error)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.flockExclusive()
	if err != nil {
		return false, err
	}
	defer unlock()
	file, err := s.loadLocked(key)
	if err != nil {
		return false, err
	}
	before := copyMissedAdjudications(file.Items)
	persist, err := fn(file.Items)
	if err != nil {
		return false, err
	}
	if !persist {
		return false, nil
	}
	if err := s.saveChangedLocked(key, before, file.Items); err != nil {
		return false, err
	}
	return true, nil
}

func copyMissedAdjudications(items map[string]missedAdjudication) map[string]missedAdjudication {
	copied := make(map[string]missedAdjudication, len(items))
	for key, item := range items {
		copied[key] = item
	}
	return copied
}

func (s *missedStore) Confirm() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func validMissedStatus(status string) bool {
	switch status {
	case missedStatusCandidate, missedStatusConfirmed, missedStatusFalsePositive:
		return true
	default:
		return false
	}
}

var (
	errMissedNotConfirmed     = errors.New("missed candidate is not confirmed")
	errMissedCapacity         = errors.New("eval dataset is at capacity")
	errMissedStoreUnavailable = errors.New("eval dataset store is unavailable")
	// errMissedExportConflict marks an existing bug-bank entry whose
	// payload differs from the evidence approved for export while the
	// entry is already confirmed. The stored entry is left unchanged.
	errMissedExportConflict = errors.New("existing bug-bank entry holds different evidence for this comment")
	// errMissedStaleRevision marks a mutation whose displayed recording
	// revision no longer matches the recording at commit time.
	errMissedStaleRevision = errors.New("recording revision changed")
)

// missedAdjudicationKey scopes a decision to its evidence revision within
// the PR/item slot. Decisions for different evidence coexist without
// overwriting each other; jobs with identical evidence share a revision
// and therefore a decision.
func missedAdjudicationKey(itemID, revision string) string {
	if revision == "" {
		return itemID
	}
	return itemID + "@" + revision
}

type missedService struct {
	recorder          *openReviewRecorder
	store             *missedStore
	evalStore         *eval.Store
	authorizer        *Authorizer
	maxEntries        int
	clock             func() time.Time
	productionBankDir string
	// writeMu, when set, is the eval recorder's write lock. Holding it during
	// export capacity checks and entry creation keeps the dataset cap
	// enforceable across the webhook and export writers.
	writeMu *sync.Mutex
}

func newMissedService(recorder *openReviewRecorder, authorizer *Authorizer, evalStore *eval.Store, writeMu *sync.Mutex) *missedService {
	return &missedService{
		recorder:          recorder,
		store:             newMissedStoreFromEnv(),
		evalStore:         evalStore,
		authorizer:        authorizer,
		maxEntries:        datasetMaxEntriesFromEnv(os.Getenv),
		clock:             func() time.Time { return time.Now().UTC() },
		productionBankDir: bugbank.ProductionDirFromEnv(os.Getenv),
		writeMu:           writeMu,
	}
}

func missedWriteMu(recorder *evalRecorder) *sync.Mutex {
	if recorder == nil {
		return nil
	}
	return &recorder.recordMu
}

func missedEvalStore(recorder *evalRecorder) *eval.Store {
	if recorder != nil && recorder.store != nil {
		return recorder.store
	}
	store, err := eval.NewStore(eval.DatasetDirFromEnv(os.Getenv))
	if err != nil {
		return nil
	}
	return store
}

// comparisonForJob derives the current comparison for one recording. The
// recording is the only input besides adjudications, so a refresh of the
// recording (a re-review of the same pull request) is reflected on the next
// read without any separate rebuild step.
func (s *missedService) comparisonForJob(jobID string) (missedComparison, openReviewRecording, bool, error) {
	if s == nil || s.recorder == nil || s.store == nil {
		return missedComparison{}, openReviewRecording{}, false, errors.New("missed findings are unavailable")
	}
	record, exists, err := s.recorder.snapshot(jobID)
	if err != nil || !exists {
		return missedComparison{}, openReviewRecording{}, exists, err
	}
	comparison, err := s.comparisonFromRecord(record)
	return comparison, record, true, err
}

// exportDurable reports whether the dataset directory sync (the
// durability barrier a successful export completes) currently succeeds.
func (s *missedService) exportDurable() bool {
	if s.evalStore == nil {
		return true
	}
	return s.evalStore.Confirm() == nil
}

// visibleExportedEntryID returns the marker only when its entry existed
// before a successful dataset durability sync. An entry file that became
// visible through a link whose directory sync failed is not a completed
// export: its badge stays hidden and the marker remains in the store for
// the export retry that finishes the sync. Callers check existence
// before syncing so an entry linked after the sync cannot become
// visible through that read.
func (s *missedService) visibleExportedEntryID(entryID string, durable, exists, completed, confirmed bool) string {
	if entryID == "" || s.evalStore == nil {
		return entryID
	}
	// Every marker, pending or completed, stays hidden until the
	// entry is verified: it must hold the approved payload in
	// confirmed form (callers compute confirmed via
	// exportedEntryVerified, so an interrupted promotion's candidate
	// and any foreign payload stay unbadged and retryable), and the
	// dataset directory sync must currently succeed, so a promotion
	// whose own sync failed is not presented as durable.
	if !durable || !exists || !confirmed {
		return ""
	}
	return entryID
}

// exportedEntryVerified reports whether the stored entry at entryID
// is confirmed and its payload evidence equals the entry built from
// the approved recording evidence for this item.
func (s *missedService) exportedEntryVerified(record openReviewRecording, item missedItem, entryID string) bool {
	stored, err := s.evalStore.Get(entryID)
	if err != nil || stored.Status != eval.StatusConfirmed {
		return false
	}
	approved, err := s.buildExportEntry(record, item, "")
	if err != nil {
		return false
	}
	return missedEntryEvidenceEqual(stored, approved)
}

// comparisonFromRecord derives the comparison for an already loaded
// recording, loading only its adjudications.
func (s *missedService) comparisonFromRecord(record openReviewRecording) (missedComparison, error) {
	adjudications, err := s.store.load(missedStoreKey(record.Repository, record.PullRequest, record.JobID))
	if err != nil {
		return missedComparison{}, err
	}
	findings := recordedFindingsForComparison(record)
	comparison := buildMissedComparison(record, findings, adjudications, s.clock().UTC())
	// The adjudication marker is persisted before its entry is created so
	// a crashed attempt can recover the same identity. Until that entry
	// exists, do not present the candidate as exported: an absent entry
	// behind a visible badge would disable the retry path in the
	// dashboard. The marker itself stays in the store for recovery.
	if s.evalStore != nil {
		existing := make(map[string]bool)
		confirmed := make(map[string]bool)
		needsSync := false
		for _, item := range comparison.Items {
			if item.ExportedEntryID != "" {
				needsSync = true
				if s.evalStore.Exists(item.ExportedEntryID) {
					existing[item.ExportedEntryID] = true
					if s.exportedEntryVerified(record, item, item.ExportedEntryID) {
						confirmed[item.ExportedEntryID] = true
					}
				}
			}
		}
		durable := !needsSync || s.exportDurable()
		for i := range comparison.Items {
			marker := comparison.Items[i].ExportedEntryID
			comparison.Items[i].ExportedEntryID = s.visibleExportedEntryID(marker, durable, existing[marker], comparison.Items[i].exportCompleted, confirmed[marker])
		}
	}
	return comparison, nil
}

// jobForPullRequest resolves the newest recording for a repository pull
// request. Candidates are visited in file modification time order and
// selected by submission time, so a late comparator rewrite cannot make an
// older review win. Because a recording is first written at submission and
// only rewritten later, every recording's submission time is no later than
// its modification time; once the scan passes modification times older
// than the best submission found, no unscanned recording can beat it. The
// scan is bounded to maxMissedPRScanReads recording reads, and the third
// result reports whether that bound stopped the search early. A directory
// access failure is returned as an error so callers can report the
// directory as unavailable instead of not found.
func (s *missedService) jobForPullRequest(repository string, pullRequest int) (string, bool, bool, error) {
	if s == nil || s.recorder == nil {
		return "", false, false, errors.New("missed findings are unavailable")
	}
	entries, err := os.ReadDir(s.recorder.dir)
	if err != nil {
		return "", false, false, err
	}
	type candidate struct {
		jobID   string
		modTime time.Time
	}
	candidates := make([]candidate, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !openRecordingFilePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", false, false, err
		}
		candidates = append(candidates, candidate{jobID: strings.TrimSuffix(entry.Name(), ".json"), modTime: info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].jobID < candidates[j].jobID
	})
	bestJobID := ""
	var bestSubmitted, bestUpdated time.Time
	scanned := 0
	incomplete := false
	var readErr error
	for _, item := range candidates {
		// One second of slack covers filesystem timestamp granularity
		// rounding a modification time just below its submission time.
		if bestJobID != "" && item.modTime.Before(bestSubmitted.Add(-time.Second)) {
			break
		}
		if scanned >= maxMissedPRScanReads {
			incomplete = true
			break
		}
		scanned++
		record, exists, snapshotErr := s.recorder.snapshot(item.jobID)
		if snapshotErr != nil {
			// An unreadable candidate could be the newest review for
			// this PR; report the search incomplete instead of silently
			// serving an older job or a false not-found. Entries that
			// simply disappeared during the scan still skip. A candidate
			// whose probed scope is provably another repository/PR
			// cannot be the requested recording, so its unreadability
			// must not block this PR's lookup.
			if repo, pr, probeErr := s.recorder.probeScope(item.jobID); probeErr == nil && ((repo != "" && repo != repository) || (pr != nil && *pr != pullRequest)) {
				continue
			}
			incomplete = true
			readErr = snapshotErr
			continue
		}
		if !exists {
			continue
		}
		if record.Repository != repository || record.PullRequest == nil || *record.PullRequest != pullRequest {
			continue
		}
		if bestJobID == "" || record.SubmittedAt.After(bestSubmitted) ||
			(record.SubmittedAt.Equal(bestSubmitted) && (record.UpdatedAt.After(bestUpdated) ||
				(record.UpdatedAt.Equal(bestUpdated) && item.jobID < bestJobID))) {
			bestJobID = item.jobID
			bestSubmitted = record.SubmittedAt
			bestUpdated = record.UpdatedAt
		}
	}
	if readErr != nil {
		return "", false, false, readErr
	}
	if incomplete {
		return "", false, true, nil
	}
	if bestJobID != "" {
		return bestJobID, true, false, nil
	}
	return "", false, false, nil
}

func findMissedItem(comparison missedComparison, itemID string) (missedItem, bool) {
	for _, item := range comparison.Items {
		if item.ID == itemID {
			return item, true
		}
	}
	return missedItem{}, false
}

func (s *missedService) authenticateTenant(r *http.Request) (Principal, string, bool) {
	tenant := strings.TrimSpace(r.Header.Get("X-Veriforge-Tenant"))
	if s == nil || s.authorizer == nil || tenant == "" {
		return Principal{}, "", false
	}
	principal, ok := s.authorizer.Authenticate(r)
	if !ok || principal.TenantID != tenant {
		return Principal{}, "", false
	}
	return principal, tenant, true
}

type missedActionRequest struct {
	JobID string `json:"job_id"`
	// RecordingRevision is the comparison revision displayed to the
	// operator (missedComparison.RecordingRevision). Mutations bind to
	// it so a refresh between display and adjudication cannot silently
	// apply the decision to different evidence.
	RecordingRevision string `json:"recording_revision"`
	Status            string `json:"status"`
}

func decodeMissedAction(w http.ResponseWriter, r *http.Request) (missedActionRequest, bool) {
	var req missedActionRequest
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_missed_request", "missed finding request is invalid")
		return req, false
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_missed_request", "missed finding request is invalid")
		return req, false
	}
	if !openRecordingJobPattern.MatchString(strings.TrimSpace(req.JobID)) {
		writeError(w, http.StatusBadRequest, "invalid_missed_request", "job_id is required")
		return req, false
	}
	req.JobID = strings.TrimSpace(req.JobID)
	req.Status = strings.TrimSpace(req.Status)
	req.RecordingRevision = strings.TrimSpace(req.RecordingRevision)
	if req.RecordingRevision == "" {
		writeError(w, http.StatusBadRequest, "invalid_missed_request", "recording_revision is required")
		return req, false
	}
	return req, true
}

func (s *missedService) loadAuthorized(w http.ResponseWriter, r *http.Request, operation, jobID string) (missedComparison, openReviewRecording, Principal, bool) {
	// Authenticate before any recording lookup so unauthenticated callers
	// cannot force recording reads or probe which job IDs exist.
	principal, _, ok := s.authenticateTenant(r)
	if !ok {
		writeDenied(w)
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	if s == nil || s.recorder == nil || s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	record, exists, err := s.recorder.snapshot(jobID)
	if err != nil {
		log.Printf("veriforge platform: could not load missed comparison for %s: %s", sanitizeJobIDForLog(jobID), sanitizeForLog(err.Error()))
		// An unreadable recording must not distinguish cross-scope job
		// IDs from missing ones: return the missing response unless the
		// probed repository establishes the caller is in scope for the
		// read error.
		repo, probeErr := s.recorder.probeRepository(jobID)
		if probeErr != nil || repo == "" || principal.Repository != repo || principal.TenantID != openReviewTenant {
			writeError(w, http.StatusNotFound, "recording_not_found", "recording not found")
			return missedComparison{}, openReviewRecording{}, Principal{}, false
		}
		writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	if !exists {
		writeError(w, http.StatusNotFound, "recording_not_found", "recording not found")
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	if !s.authorizer.Authorize(principal, operation, openReviewTenant, record.Repository) {
		// A caller bound to another repository or tenant gets the same
		// response as a missing recording, so cross-scope job IDs stay
		// hidden. Role denial on the caller's own scope remains a 403.
		if principal.Repository != record.Repository || principal.TenantID != openReviewTenant {
			writeError(w, http.StatusNotFound, "recording_not_found", "recording not found")
			return missedComparison{}, openReviewRecording{}, Principal{}, false
		}
		writeDenied(w)
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	comparison, err := s.comparisonFromRecord(record)
	if err != nil {
		log.Printf("veriforge platform: could not load missed comparison for %s: %s", sanitizeJobIDForLog(jobID), sanitizeForLog(err.Error()))
		writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
		return missedComparison{}, openReviewRecording{}, Principal{}, false
	}
	return comparison, record, principal, true
}

// setMissedNoStore marks authenticated missed-finding responses uncacheable
// so a shared browser cannot reuse one identity's response for another.
func setMissedNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

func (s *missedService) resolveAuthorizedComparison(w http.ResponseWriter, r *http.Request) (missedComparison, bool) {
	setMissedNoStore(w)
	if s == nil || s.recorder == nil || s.store == nil || s.authorizer == nil {
		writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
		return missedComparison{}, false
	}
	jobID := strings.TrimSpace(r.URL.Query().Get("job_id"))
	if jobID == "" {
		repository := strings.TrimSpace(r.URL.Query().Get("repository"))
		prText := strings.TrimSpace(r.URL.Query().Get("pull_request"))
		prNumber, err := strconv.Atoi(prText)
		if repository == "" || err != nil || prNumber < 1 {
			writeError(w, http.StatusBadRequest, "invalid_missed_request", "job_id or repository and pull_request are required")
			return missedComparison{}, false
		}
		// Authenticate before scanning recordings so unauthenticated
		// lookups cannot force repeated recording reads.
		principal, _, authed := s.authenticateTenant(r)
		if !authed || !s.authorizer.Authorize(principal, "review_read", openReviewTenant, repository) {
			writeDenied(w)
			return missedComparison{}, false
		}
		resolved, ok, limited, lookupErr := s.jobForPullRequest(repository, prNumber)
		if lookupErr != nil {
			log.Printf("veriforge platform: could not scan missed recordings for %s: %s", sanitizeForLog(repository), sanitizeForLog(lookupErr.Error()))
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
			return missedComparison{}, false
		}
		if !ok {
			if limited {
				writeError(w, http.StatusConflict, "missed_search_limited", "pull request recording search exceeded its read bound; retry with job_id")
				return missedComparison{}, false
			}
			writeError(w, http.StatusNotFound, "recording_not_found", "recording not found")
			return missedComparison{}, false
		}
		jobID = resolved
	}
	if !openRecordingJobPattern.MatchString(jobID) {
		writeError(w, http.StatusBadRequest, "invalid_missed_request", "job_id is invalid")
		return missedComparison{}, false
	}
	comparison, _, _, ok := s.loadAuthorized(w, r, "review_read", jobID)
	if !ok {
		return missedComparison{}, false
	}
	return comparison, true
}

func (s *missedService) listHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		comparison, ok := s.resolveAuthorizedComparison(w, r)
		if !ok {
			return
		}
		setMissedNoStore(w)
		writeJSON(w, http.StatusOK, comparison)
	}
}

func (s *missedService) adjudicateHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.store == nil || s.authorizer == nil {
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
			return
		}
		req, ok := decodeMissedAction(w, r)
		if !ok {
			return
		}
		if !validMissedStatus(req.Status) {
			writeError(w, http.StatusBadRequest, "invalid_missed_request", "status must be candidate, confirmed, or false_positive")
			return
		}
		itemID := r.PathValue("item_id")
		comparison, record, principal, ok := s.loadAuthorized(w, r, "missed_adjudicate", req.JobID)
		if !ok {
			return
		}
		// Revision before item lookup: a refresh can rename the item
		// (coderabbit-301 becomes matched-coderabbit-301), and the
		// operator must learn the evidence is stale, not that the item
		// vanished. Unknown items on the current revision still 404.
		revision := missedRecordingRevision(record)
		if req.RecordingRevision != revision {
			writeError(w, http.StatusConflict, "missed_stale_revision", "the recording changed since it was displayed; refresh before adjudicating")
			return
		}
		item, found := findMissedItem(comparison, itemID)
		if !found {
			writeError(w, http.StatusNotFound, "missed_item_not_found", "missed finding item not found")
			return
		}
		if item.Classification != missedCodeRabbitOnly {
			writeError(w, http.StatusConflict, "missed_not_adjudicable", "only coderabbit_only candidates carry an adjudication status")
			return
		}
		updated := missedAdjudication{ItemID: item.ID, Status: req.Status, UpdatedBy: principal.ID, UpdatedAt: s.clock().UTC(), Revision: revision}
		storeKey := missedStoreKey(record.Repository, record.PullRequest, record.JobID)
		decisionKey := missedAdjudicationKey(item.ID, revision)
		// Fence the commit against a recording rewrite: hold the recorder
		// lock from the revision recheck through the decision save, so a
		// refresh cannot land between validation and commit. Lock order
		// is store lock, then recorder lock (matching export).
		_, err := s.store.withLockPersist(storeKey, func(items map[string]missedAdjudication) (bool, error) {
			before := copyMissedAdjudications(items)
			if s.recorder != nil {
				s.recorder.writeMu.Lock()
				defer s.recorder.writeMu.Unlock()
				currentRecord, exists, readErr := s.recorder.readLocked(record.JobID)
				if readErr != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(readErr.Error()))
				}
				if !exists || missedRecordingRevision(currentRecord) != revision {
					return false, errMissedStaleRevision
				}
			}
			// Pending export markers carry over only within the same
			// evidence revision: a marker tied to older evidence must
			// not deadlock new evidence behind a missing or changed
			// source job. Decisions for other revisions keep their own
			// keys and are neither overwritten nor consulted here.
			if previous, exists := items[decisionKey]; exists {
				updated.ExportedEntryID = previous.ExportedEntryID
				updated.ExportSourceJobID = previous.ExportSourceJobID
				updated.ExportCompleted = previous.ExportCompleted
			}
			// Sample the timestamp at commit time so concurrent
			// adjudications cannot invert timestamp vs commit order,
			// and assign the next decision version under the same lock.
			updated.UpdatedAt = s.clock().UTC()
			var maxSeq uint64
			for _, decision := range items {
				if decision.Seq > maxSeq {
					maxSeq = decision.Seq
				}
			}
			updated.Seq = maxSeq + 1
			items[decisionKey] = updated
			if err := s.store.saveChangedLocked(storeKey, before, items); err != nil {
				return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
			}
			// Withdrawing confirmation strands any export-staged
			// candidate at the marker ID: remove it under this lock
			// so its dataset slot is freed instead of blocking
			// unrelated evidence at capacity. A later re-confirm
			// and export recreates the entry. The same reclaim
			// applies to staged candidates left behind by obsolete
			// revisions of this item, whose markers no longer carry
			// over to the current decision.
			if s.evalStore != nil {
				if req.Status != missedStatusConfirmed && updated.ExportedEntryID != "" {
					if _, err := s.evalStore.DeleteCandidate(updated.ExportedEntryID, missedExportOrigin); err != nil {
						return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
					}
				}
				for key, decision := range items {
					if key == decisionKey || !strings.HasPrefix(key, item.ID+"@") || decision.ExportedEntryID == "" {
						continue
					}
					if _, err := s.evalStore.DeleteCandidate(decision.ExportedEntryID, missedExportOrigin); err != nil {
						return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
					}
				}
			}
			return false, nil
		})
		if errors.Is(err, errMissedStaleRevision) {
			writeError(w, http.StatusConflict, "missed_stale_revision", "the recording changed since it was displayed; refresh before adjudicating")
			return
		}
		if err != nil {
			log.Printf("veriforge platform: could not save missed adjudication for %s: %s", sanitizeJobIDForLog(req.JobID), sanitizeForLog(err.Error()))
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
			return
		}
		item.Status = req.Status
		item.AdjudicatedBy = principal.ID
		item.AdjudicatedAt = &updated.UpdatedAt
		item.AdjudicatedSeq = updated.Seq
		durable := true
		exists := false
		confirmed := false
		if updated.ExportedEntryID != "" && s.evalStore != nil {
			// Verify before syncing, exactly like the comparison
			// endpoint: a sync taken while the entry is still a
			// candidate must not lend durability to a promotion
			// that lands (and fails its own sync) afterwards.
			exists = s.evalStore.Exists(updated.ExportedEntryID)
			if exists {
				confirmed = s.exportedEntryVerified(record, item, updated.ExportedEntryID)
			}
			durable = s.exportDurable()
		}
		item.ExportedEntryID = s.visibleExportedEntryID(updated.ExportedEntryID, durable, exists, updated.ExportCompleted, confirmed)
		if req.Status == missedStatusConfirmed {
			item.ProductionEntryID, item.ProductionReason = s.promoteConfirmedItem(record, item, principal.ID, updated.UpdatedAt)
		}
		// Withdrawing confirmation (candidate/false_positive) intentionally
		// does not delete any previously promoted production bug-bank entry:
		// production bank entries represent adjudicated defect-pattern knowledge.
		setMissedNoStore(w)
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *missedService) exportHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.store == nil || s.authorizer == nil || s.evalStore == nil {
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
			return
		}
		req, ok := decodeMissedAction(w, r)
		if !ok {
			return
		}
		itemID := r.PathValue("item_id")
		comparison, record, principal, ok := s.loadAuthorized(w, r, "missed_adjudicate", req.JobID)
		if !ok {
			return
		}
		if req.RecordingRevision != missedRecordingRevision(record) {
			writeError(w, http.StatusConflict, "missed_stale_revision", "the recording changed since it was displayed; refresh before exporting")
			return
		}
		item, found := findMissedItem(comparison, itemID)
		if !found {
			writeError(w, http.StatusNotFound, "missed_item_not_found", "missed finding item not found")
			return
		}
		if item.Classification != missedCodeRabbitOnly {
			writeError(w, http.StatusConflict, "missed_not_exportable", "only coderabbit_only candidates can be exported to the bug bank")
			return
		}
		if item.Status != missedStatusConfirmed {
			writeError(w, http.StatusConflict, "missed_not_confirmed", "only confirmed missed candidates can be exported to the bug bank")
			return
		}
		storeKey := missedStoreKey(record.Repository, record.PullRequest, record.JobID)
		persistedMarker, persistedSourceJob := "", ""
		if persistedItems, loadErr := s.store.load(storeKey); loadErr == nil {
			if persisted, ok := persistedItems[missedAdjudicationKey(item.ID, missedRecordingRevision(record))]; ok {
				persistedMarker = persisted.ExportedEntryID
				persistedSourceJob = persisted.ExportSourceJobID
			}
		}
		// A pending export marker names the recording job whose report
		// started the export. Rebuild the entry from that job's report so
		// the marker identity and the payload stay paired; never attach
		// the marker ID to another job's evidence. The source evidence
		// must still be the evidence the operator confirmed.
		entryRecord := record
		pendingSourceUnusable := false
		// Prefer the marker's source report when it is still available
		// with the confirmed evidence, so the entry identity and payload
		// stay paired. The source recording is required only for a
		// pending export whose entry does not exist yet and must be
		// rebuilt from the source report; a completed export (its entry
		// is already in the dataset) is verified against the stored
		// payload below, even if the source recording was evicted.
		if persistedMarker != "" && persistedSourceJob != "" {
			// A completed export is verified against its stored payload
			// below; only a pending marker needs the source recording
			// readable to rebuild the entry.
			entryExists := s.evalStore.Exists(persistedMarker)
			sourceRecord, exists, snapshotErr := s.recorder.snapshot(persistedSourceJob)
			if snapshotErr != nil {
				// An unreadable source is unusable, not fatal: with no
				// entry the locked recovery below abandons the pending
				// identity after rechecking, and with an entry the
				// stored payload is verified instead.
				log.Printf("veriforge platform: export source recording %s unreadable: %s", sanitizeJobIDForLog(persistedSourceJob), sanitizeForLog(snapshotErr.Error()))
			}
			_, commentPresent := missedRawComment(sourceRecord, item.ID)
			sourceUsable := snapshotErr == nil && exists && commentPresent && missedRecordingRevision(sourceRecord) == missedRecordingRevision(record)
			switch {
			case sourceUsable:
				entryRecord = sourceRecord
			case !entryExists:
				// Pending marker with an unusable source and no entry:
				// the locked path abandons the stuck identity (after
				// re-confirming no entry exists for it) and exports
				// under the current evidence instead.
				pendingSourceUnusable = true
			}
		}
		if item.CodeRabbitComment == nil {
			writeError(w, http.StatusConflict, "missed_not_exportable", "missed candidate has no comparator comment to export")
			return
		}
		entry, err := s.buildExportEntry(entryRecord, item, principal.ID)
		if err != nil {
			writeError(w, http.StatusConflict, "missed_not_exportable", err.Error())
			return
		}
		entryRevision := missedRecordingRevision(entryRecord)
		// A pending marker whose entry does not exist yet must belong to
		// the evidence being exported. Pairing it with a different
		// report would certify this report under another attempt's
		// identity. That decision is rechecked under the store lock
		// against the current marker below, not from this snapshot.
		outcome := "exported"
		status := http.StatusCreated
		responseEntryID := entry.ID
		// Already-exported recovery (including promotion of a candidate
		// entry a webhook write created at the marker ID) goes through
		// the locked path below, where the current decision and
		// recording revision are rechecked before acknowledging.
		rawComment, _ := missedRawComment(record, item.ID)
		// Resolve any legacy entry before taking the store locks: the scan
		// cost grows with historical admissions and must not hold the
		// shared dataset writer lock. Confirming the found entry still
		// happens under the lock, and a missed race falls back to the
		// existing-entry handling on write.
		legacyID, legacyFound := "", false
		// Also resolve legacy entries when the snapshot marker's entry
		// is missing: a surviving admission-scoped entry must be
		// reused before the locked path abandons the marker.
		if persistedMarker == "" || !s.evalStore.Exists(persistedMarker) {
			var legacyErr error
			legacyID, legacyFound, legacyErr = s.findLegacyExportEntryID(record, rawComment)
			if legacyErr != nil {
				log.Printf("veriforge platform: could not look up legacy export entry for %s: %s", sanitizeForLog(item.ID), sanitizeForLog(legacyErr.Error()))
				writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "missed findings are unavailable")
				return
			}
		}
		_, err = s.store.withLockPersist(storeKey, func(items map[string]missedAdjudication) (bool, error) {
			before := copyMissedAdjudications(items)
			decisionKey := missedAdjudicationKey(item.ID, entryRevision)
			current, exists := items[decisionKey]
			if !exists || current.Status != missedStatusConfirmed || current.Revision != entryRevision {
				return false, errMissedNotConfirmed
			}
			markerID := current.ExportedEntryID
			if pendingSourceUnusable && markerID != "" && !s.evalStore.Exists(markerID) {
				// Abandon the stuck pending identity only if the
				// marker read under this lock is still stuck: its
				// source recording must be rechecked here, because
				// the snapshot flag may describe an earlier marker
				// that a concurrent request already replaced with a
				// valid reservation. A source whose revision still
				// matches the confirmed decision keeps the
				// reservation. The export then proceeds under the
				// current evidence identity and the default branch
				// replaces the marker.
				sourceUsable := false
				if s.recorder != nil && current.ExportSourceJobID != "" {
					sourceRecord, sourceExists, sourceErr := s.recorder.snapshot(current.ExportSourceJobID)
					if sourceErr == nil && sourceExists && missedRecordingRevision(sourceRecord) == current.Revision {
						_, sourceUsable = missedRawComment(sourceRecord, item.ID)
					}
				}
				if !sourceUsable {
					markerID = ""
				}
			}
			// Targeted duplicate check under the lock (no full dataset
			// scan): a concurrent export from another job with
			// different evidence may have created the entry after the
			// pre-lock lookup. Candidates are this request's own entry
			// ID, the pending marker, and every entry ID or source job
			// recorded by prior decisions for this comment in this
			// store; each check is a single stat.
			foundExistingID := ""
			if s.evalStore.Exists(entry.ID) {
				foundExistingID = entry.ID
			} else {
				candidates := map[string]bool{}
				if markerID != "" {
					candidates[markerID] = true
				}
				for key, decision := range items {
					if key != item.ID && !strings.HasPrefix(key, item.ID+"@") {
						continue
					}
					if decision.ExportedEntryID != "" {
						candidates[decision.ExportedEntryID] = true
					}
					if decision.ExportSourceJobID != "" {
						candidates[eval.EntryID(record.Repository, rawComment.CommitSHA+"\x00"+decision.ExportSourceJobID, rawComment.Path, rawComment.Line, rawComment.ID, rawComment.Author)] = true
					}
				}
				ordered := []string{}
				if markerID != "" {
					ordered = append(ordered, markerID)
				}
				rest := make([]string, 0, len(candidates))
				for id := range candidates {
					if id != markerID {
						rest = append(rest, id)
					}
				}
				sort.Strings(rest)
				ordered = append(ordered, rest...)
				for _, id := range ordered {
					if s.evalStore.Exists(id) {
						foundExistingID = id
						break
					}
				}
			}
			// Fence against a recording rewrite: hold the recorder lock
			// from the revision recheck through entry creation so a
			// refresh cannot land between validation and commit. Lock
			// order is store lock, then recorder lock (matching
			// adjudication).
			if s.recorder != nil {
				s.recorder.writeMu.Lock()
				defer s.recorder.writeMu.Unlock()
				currentRecord, currentExists, readErr := s.recorder.readLocked(record.JobID)
				if readErr != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(readErr.Error()))
				}
				if !currentExists || missedRecordingRevision(currentRecord) != req.RecordingRevision {
					return false, errMissedStaleRevision
				}
			}
			// A pending marker created after preparation (by a
			// concurrent export under another job) names its own
			// source report. Rebuild the entry from that source
			// instead of substituting only the marker ID onto the
			// prepared report.
			if markerID != "" && current.ExportSourceJobID != "" && current.ExportSourceJobID != entryRecord.JobID && !s.evalStore.Exists(markerID) && s.recorder != nil {
				sourceRecord, sourceExists, sourceErr := s.recorder.readLocked(current.ExportSourceJobID)
				if sourceErr != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(sourceErr.Error()))
				}
				if !sourceExists || missedRecordingRevision(sourceRecord) != entryRevision {
					return false, errMissedExportConflict
				}
				if _, ok := missedRawComment(sourceRecord, item.ID); !ok {
					return false, errMissedExportConflict
				}
				rebuilt, buildErr := s.buildExportEntry(sourceRecord, item, principal.ID)
				if buildErr != nil {
					return false, errMissedExportConflict
				}
				entry = rebuilt
				entryRecord = sourceRecord
			}
			if markerID != "" && foundExistingID == "" && !s.evalStore.Exists(markerID) && entry.ID != markerID {
				// The current marker (re-read under the lock) names a
				// missing entry that is not this evidence's canonical
				// identity. A completed marker, or one whose source is
				// the job this entry was rebuilt from (legacy-shaped:
				// a current-code reservation always carries its
				// source job's canonical ID), is abandoned and the
				// export proceeds under the canonical identity. A
				// pending reservation from another attempt is a
				// conflict instead of a silent takeover.
				if legacyFound && legacyID != "" && s.evalStore.Exists(legacyID) {
					// A surviving admission-scoped legacy entry is
					// reused instead of clearing the marker and
					// writing a canonical duplicate (or failing on
					// capacity over an entry that needs no slot).
					foundExistingID = legacyID
				} else if current.ExportCompleted || (current.ExportSourceJobID != "" && entryRecord.JobID == current.ExportSourceJobID) {
					markerID = ""
				} else if !legacyFound || !s.evalStore.Exists(legacyID) {
					return false, errMissedExportConflict
				}
			}
			if foundExistingID != "" {
				if err := s.store.Confirm(); err != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
				}
				// Acknowledging an existing entry must not certify a
				// stored payload different from the approved evidence:
				// adopt only an equal payload, or a still-candidate
				// payload replaced by the approved evidence.
				if err := s.adoptExistingEntry(foundExistingID, entry, principal.ID); err != nil {
					return false, err
				}
				alreadyCompleted := current.ExportCompleted && current.ExportedEntryID == foundExistingID
				current.ExportedEntryID = foundExistingID
				current.ExportSourceJobID = entry.VeriforgeReport.JobID
				current.ExportCompleted = true
				items[decisionKey] = current
				responseEntryID = foundExistingID
				outcome = "already_exported"
				status = http.StatusOK
				// Persist completion before promoting a candidate
				// entry. Skip the save when the marker was already
				// complete: a retry of a durable export must not
				// fail on shard allocation for a state that did not
				// change (its promotion may still be pending).
				if !alreadyCompleted {
					if err := s.store.saveChangedLocked(storeKey, before, items); err != nil {
						return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
					}
				}
				if err := s.promoteExportEntry(foundExistingID, principal.ID); err != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
				}
				return false, nil
			}
			if markerID != "" {
				// The marker was persisted by an attempt that stopped before
				// creating its entry. Make the recovered marker durable
				// before creating the entry under its identity, so a
				// crash after the entry write cannot lose the marker.
				if err := s.store.Confirm(); err != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
				}
				entry.ID = markerID
				responseEntryID = markerID
			}
			if s.writeMu != nil {
				s.writeMu.Lock()
				defer s.writeMu.Unlock()
			}
			createEntry := func() error {
				if s.maxEntries > 0 {
					count, countErr := s.evalStore.Count()
					if countErr != nil {
						return fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(countErr.Error()))
					}
					if count >= s.maxEntries {
						return errMissedCapacity
					}
				}
				// Write candidates first: default replay excludes
				// them, so an export interrupted before its
				// completion marker is durable cannot publish
				// evidence. Promotion runs after completion below.
				candidate := entry
				candidate.Status = eval.StatusCandidate
				candidate.ConfirmedAt = nil
				candidate.ConfirmedBy = ""
				putErr := s.evalStore.Put(candidate)
				if putErr != nil && strings.Contains(putErr.Error(), "already exists") {
					putErr = s.adoptExistingEntry(entry.ID, entry, principal.ID)
					outcome = "already_exported"
					status = http.StatusOK
				}
				return putErr
			}
			var putErr error
			switch {
			case legacyFound && s.evalStore.Exists(legacyID) && (markerID == "" || !s.evalStore.Exists(markerID)):
				// Adopt the pre-existing entry instead of creating a
				// duplicate under the pending marker identity.
				putErr = s.adoptExistingEntry(legacyID, entry, principal.ID)
				responseEntryID = legacyID
				outcome = "already_exported"
				status = http.StatusOK
			case markerID != "":
				putErr = createEntry()
			case s.evalStore.Exists(entry.ID):
				putErr = s.adoptExistingEntry(entry.ID, entry, principal.ID)
				outcome = "already_exported"
				status = http.StatusOK
			default:
				// Persist the marker before creating the entry. If the
				// process stops after the entry write, a retry under any
				// recording job recovers this identity instead of writing
				// a second entry. Preserve the adjudicator and decision
				// time; export only adds the entry marker and the source
				// job whose report the entry is built from. Check
				// capacity before saving the marker so a full dataset
				// cannot strand a pending marker without an entry
				// (the write lock is already held here).
				if s.maxEntries > 0 {
					count, countErr := s.evalStore.Count()
					if countErr != nil {
						return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(countErr.Error()))
					}
					if count >= s.maxEntries {
						return false, errMissedCapacity
					}
				}
				current.ExportedEntryID = entry.ID
				current.ExportSourceJobID = entry.VeriforgeReport.JobID
				current.ExportCompleted = false
				items[decisionKey] = current
				if err := s.store.saveChangedLocked(storeKey, before, items); err != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
				}
				if err := s.store.Confirm(); err != nil {
					return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
				}
				putErr = createEntry()
			}
			if putErr != nil {
				if errors.Is(putErr, errMissedCapacity) {
					return false, putErr
				}
				if errors.Is(putErr, errMissedExportConflict) {
					return false, putErr
				}
				return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(putErr.Error()))
			}
			current.ExportedEntryID = responseEntryID
			current.ExportSourceJobID = entry.VeriforgeReport.JobID
			current.ExportCompleted = true
			items[decisionKey] = current
			// Persist completion now that the entry is durable. Paths
			// that pre-saved the pending marker skip the outer save, so
			// without this the completion flag would never reach the
			// store; a failure keeps the pending marker and a retry
			// recovers the same entry.
			if err := s.store.saveChangedLocked(storeKey, before, items); err != nil {
				return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
			}
			// Completion is durable now, so the candidate entry can
			// be promoted for replay. A failure here leaves the
			// entry a candidate behind a completed marker; the
			// retry reaches promotion through the existing-entry
			// path above.
			if err := s.promoteExportEntry(responseEntryID, principal.ID); err != nil {
				return false, fmt.Errorf("%w: %s", errMissedStoreUnavailable, sanitizeForLog(err.Error()))
			}
			return false, nil
		})
		if errors.Is(err, errMissedStaleRevision) {
			writeError(w, http.StatusConflict, "missed_stale_revision", "the recording changed since it was displayed; refresh before exporting")
			return
		}
		if errors.Is(err, errMissedNotConfirmed) {
			writeError(w, http.StatusConflict, "missed_not_confirmed", "only confirmed missed candidates can be exported to the bug bank")
			return
		}
		if errors.Is(err, errMissedExportConflict) {
			writeError(w, http.StatusConflict, "missed_export_conflict", errMissedExportConflict.Error())
			return
		}
		if errors.Is(err, errMissedCapacity) {
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "eval dataset is at capacity")
			return
		}
		if err != nil {
			log.Printf("veriforge platform: could not export missed candidate %s: %s", sanitizeForLog(item.ID), sanitizeForLog(err.Error()))
			writeError(w, http.StatusServiceUnavailable, "missed_unavailable", "eval dataset store is unavailable")
			return
		}
		setMissedNoStore(w)
		writeJSON(w, status, map[string]string{"item_id": item.ID, "entry_id": responseEntryID, "status": outcome})
	}
}

func missedRawComment(record openReviewRecording, itemID string) (openComparatorComment, bool) {
	for _, candidate := range record.ComparatorComments {
		if missedCodeRabbitItemID(candidate) == itemID {
			return candidate, true
		}
	}
	return openComparatorComment{}, false
}

// findLegacyExportEntryID resolves a bug-bank entry written under the former
// admission-scoped identity for this comment. Such entries predate the
// admission-free export identity, so export must confirm and return the
// legacy entry instead of creating a duplicate.
func (s *missedService) findLegacyExportEntryID(record openReviewRecording, raw openComparatorComment) (string, bool, error) {
	if s.evalStore == nil || raw.ID == 0 {
		return "", false, nil
	}
	event := githubCommentEvent{Repository: record.Repository, HeadSHA: raw.CommitSHA, Path: raw.Path, Line: raw.Line, CommentID: raw.ID, Author: raw.Author}
	// Same-job fast path: a legacy entry for this recording was written
	// under this recording's own admission ID (sequential or derived,
	// both stored on the record), so one exact recompute suffices.
	report := headReport{jobID: record.JobID, admissionID: record.AdmissionID}
	if id := legacyOpenReviewEntryID(event, report, raw.CommitSHA); s.evalStore.Exists(id) {
		return id, true, nil
	}
	// Cross-job fallback bounded by the retained entries: a legacy entry
	// written under an earlier recording job of the same PR and head
	// encodes that job's ID, which this record does not know. Text and
	// location alone never prove comment identity (distinct GitHub
	// comments can share both), so an entry found by provenance fields
	// is adopted only when its own ID recomputes exactly for this
	// comment ID under the source job named in its stored report (via
	// the source recording's admission) or the missed-finding export
	// identity. Lookup cost follows the retained entries, not the
	// lifetime admission count.
	listed, err := s.evalStore.List()
	if err != nil {
		// A dataset directory that does not exist yet is an empty
		// legacy search, not a failure: the first export must be able
		// to create the directory through Put.
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	for _, entry := range listed.Entries {
		if entry.Repository != record.Repository || entry.CommitSHA != raw.CommitSHA || entry.Kind != eval.KindFalseNegative {
			continue
		}
		if entry.Origin != "open-review" && entry.Origin != missedExportOrigin {
			continue
		}
		comparator := entry.ComparatorFinding
		if comparator.Author != raw.Author || comparator.File != raw.Path || comparator.Line != raw.Line {
			continue
		}
		sourceJob := entry.VeriforgeReport.JobID
		if sourceJob == "" {
			sourceJob = entry.VeriforgeReport.Reference
		}
		if sourceJob == "" {
			continue
		}
		if (entry.Origin == "open-review" || entry.Origin == missedExportOrigin) && eval.EntryID(record.Repository, raw.CommitSHA+"\x00"+sourceJob, raw.Path, raw.Line, raw.ID, raw.Author) == entry.ID {
			return entry.ID, true, nil
		}
		if s.recorder == nil {
			continue
		}
		sourceRecord, exists, snapshotErr := s.recorder.snapshot(sourceJob)
		if snapshotErr != nil {
			return "", false, snapshotErr
		}
		if !exists {
			continue
		}
		sourceEvent := githubCommentEvent{Repository: record.Repository, HeadSHA: raw.CommitSHA, Path: raw.Path, Line: raw.Line, CommentID: raw.ID, Author: raw.Author}
		sourceReport := headReport{jobID: sourceJob, admissionID: sourceRecord.AdmissionID}
		if legacyOpenReviewEntryID(sourceEvent, sourceReport, raw.CommitSHA) == entry.ID {
			return entry.ID, true, nil
		}
	}
	// No further adoption: without the source recording a derived
	// admission ID cannot be recomputed, and text alone never proves
	// comment identity. A duplicate is preferable to confirming or
	// acknowledging another comment's entry.
	return "", false, nil
}

// missedEntryEvidenceEqual reports whether two entries carry the same
// replay evidence: report findings and statuses, excerpt, comparator
// text, and the provenance fields replay trusts. Identity, origin,
// status, confirmation metadata, and the report's job reference are
// adoption concerns, not evidence, and are excluded: the same findings
// recorded under another job's report are the same evidence, and replay
// reads the stored findings either way.
func missedEntryEvidenceEqual(a, b eval.Entry) bool {
	if a.Repository != b.Repository || a.CommitSHA != b.CommitSHA || a.Kind != b.Kind || a.Language != b.Language || a.DefectPattern != b.DefectPattern || a.DiffHunk != b.DiffHunk {
		return false
	}
	if (a.PRNumber == nil) != (b.PRNumber == nil) {
		return false
	}
	if a.PRNumber != nil && *a.PRNumber != *b.PRNumber {
		return false
	}
	if a.FileContext != b.FileContext || a.ComparatorFinding != b.ComparatorFinding {
		return false
	}
	ra, rb := a.VeriforgeReport, b.VeriforgeReport
	if ra.Status != rb.Status || ra.ModelStatus != rb.ModelStatus {
		return false
	}
	if len(ra.Findings) != len(rb.Findings) {
		return false
	}
	for i := range ra.Findings {
		if ra.Findings[i] != rb.Findings[i] {
			return false
		}
	}
	return true
}

// adoptExistingEntry acknowledges an export against a pre-existing entry
// only when the stored payload is the evidence just approved. An equal
// payload is confirmed in place. A still-candidate entry holding
// different evidence is rewritten with the approved payload (keeping its
// identity, origin, and creation-time) and then confirmed, so replay
// reads what the operator approved. An already-confirmed entry holding
// different evidence is left unchanged and reported as a conflict. The
// decision is made on a locked re-read (Store.UpdateFunc) so a
// concurrent CLI confirmation of the old payload can neither be
// discarded nor resurrect it afterwards.
// adoptExistingEntry reconciles a stored payload with the approved
// evidence under the store lock: an equal payload is left as is, and
// a still-candidate payload is replaced with the approved evidence
// in candidate form. Promotion to confirmed happens only after the
// export completion marker is durable (promoteExportEntry), so an
// interrupted export never publishes replay-ready evidence.
func (s *missedService) adoptExistingEntry(entryID string, approved eval.Entry, confirmedBy string) error {
	_, err := s.evalStore.UpdateFunc(entryID, func(existing eval.Entry) (eval.Entry, bool, error) {
		if !missedEntryEvidenceEqual(existing, approved) {
			if existing.Status != eval.StatusCandidate {
				return existing, false, errMissedExportConflict
			}
			updated := approved
			updated.ID = existing.ID
			updated.Origin = existing.Origin
			updated.CreatedAt = existing.CreatedAt
			updated.Note = existing.Note
			updated.Status = eval.StatusCandidate
			updated.ConfirmedAt = nil
			updated.ConfirmedBy = ""
			return updated, true, nil
		}
		return existing, false, nil
	})
	return err
}

// promoteExportEntry confirms a candidate entry after the export
// completion marker is durable. A retry of an export whose promotion
// failed reaches this through the existing-entry path.
func (s *missedService) promoteExportEntry(entryID, confirmedBy string) error {
	_, err := s.evalStore.UpdateFunc(entryID, func(existing eval.Entry) (eval.Entry, bool, error) {
		if existing.Status == eval.StatusConfirmed {
			return existing, false, nil
		}
		now := s.clock().UTC()
		existing.Status = eval.StatusConfirmed
		existing.ConfirmedAt = &now
		existing.ConfirmedBy = confirmedBy
		return existing, true, nil
	})
	return err
}
func (s *missedService) buildExportEntry(record openReviewRecording, item missedItem, confirmedBy string) (eval.Entry, error) {
	comment := item.CodeRabbitComment
	var raw openComparatorComment
	for _, candidate := range record.ComparatorComments {
		if missedCodeRabbitItemID(candidate) == item.ID {
			raw = candidate
			break
		}
	}
	if raw.ID == 0 && comment.ID == 0 {
		return eval.Entry{}, errors.New("missed candidate comment has no stable identity")
	}
	// A false-negative export certifies that a completed review of the same
	// head and location produced no finding. Stale-head comments stay
	// visible for triage but cannot be certified against another head's
	// report or source.
	if record.Status != StateCompleted || record.ModelStatus != "reviewed" {
		return eval.Entry{}, errors.New("missed candidate recording was not a completed model review")
	}
	// A false-negative export certifies that the review saw and cleared the
	// exact line. Stored chunk coverage records what the review actually
	// covered: an incomplete coverage (failed or unreviewed chunks, or a
	// truncated input) means the archived excerpt alone proves nothing, and
	// a chunked review whose coverage was lost cannot prove it either, so
	// the candidate is not certifiable.
	if (record.Coverage != nil && !record.Coverage.Complete) || openRecordingAdmissionTruncated(record) {
		return eval.Entry{}, errors.New("missed candidate review did not cover the whole input (chunk coverage incomplete)")
	}
	if record.Chunked && record.Coverage == nil {
		return eval.Entry{}, errors.New("missed candidate review is chunked but has no stored coverage")
	}
	if !missedFindingsIntact(record) {
		return eval.Entry{}, errors.New("missed candidate recording findings were truncated")
	}
	if raw.CommitSHA == "" || record.CommitSHA == "" || raw.CommitSHA != record.CommitSHA {
		return eval.Entry{}, errors.New("missed candidate was posted on a different head than the reviewed recording")
	}
	// A duplicate comment can lose the one-to-one assignment to an earlier
	// comment for the same defect and surface as a candidate even though
	// the review reported it. Such a candidate stays visible for triage
	// but cannot certify a false negative. An ambiguous finding path
	// that could cover the candidate also blocks certification, because
	// the entry would assert that no recorded finding covers it.
	if missedCommentBodyTruncated(record, raw) {
		return eval.Entry{}, errors.New("missed candidate comment body was truncated")
	}
	covered, ambiguous := missedCoverage(record, raw, item.ID)
	if covered {
		return eval.Entry{}, errors.New("missed candidate is already covered by the recorded review")
	}
	if ambiguous {
		return eval.Entry{}, errors.New("missed candidate may be covered by a finding with an ambiguous path")
	}
	language, ok := eval.LanguageFromPath(raw.Path)
	if !ok {
		return eval.Entry{}, errors.New("missed candidate does not map to a supported language")
	}
	headSHA := raw.CommitSHA
	if len(headSHA) < 7 {
		return eval.Entry{}, errors.New("missed candidate head sha is required")
	}
	excerpt, startLine, excerptErr := missedExportExcerpt(record, raw)
	if excerptErr != nil {
		return eval.Entry{}, excerptErr
	}
	findings := make([]eval.Finding, 0, len(record.Findings))
	for _, finding := range record.Findings {
		findings = append(findings, eval.Finding{Severity: finding.Severity, File: finding.File, Line: finding.Line, Title: finding.Title, Evidence: finding.Evidence})
	}
	now := s.clock().UTC()
	entry := eval.Entry{
		Version:       eval.EntryVersion,
		ID:            eval.EntryID(record.Repository, headSHA+"\x00"+record.JobID, raw.Path, raw.Line, raw.ID, raw.Author),
		Purpose:       eval.PurposeTag,
		Origin:        missedExportOrigin,
		Kind:          eval.KindFalseNegative,
		Repository:    record.Repository,
		CommitSHA:     headSHA,
		Language:      language,
		DefectPattern: eval.InferDefectPattern(raw.Body),
		Status:        eval.StatusConfirmed,
		DiffHunk:      raw.DiffHunk,
		FileContext:   eval.FileContext{Path: raw.Path, Excerpt: excerpt, StartLine: startLine},
		VeriforgeReport: eval.VeriforgeReport{
			Reference:   record.JobID,
			JobID:       record.JobID,
			Status:      string(record.Status),
			ModelStatus: record.ModelStatus,
			Findings:    findings,
		},
		ComparatorFinding: eval.ComparatorFinding{Author: raw.Author, File: raw.Path, Line: raw.Line, Text: raw.Body},
		CreatedAt:         now,
		ConfirmedAt:       &now,
		ConfirmedBy:       confirmedBy,
	}
	if record.PullRequest != nil {
		entry.PRNumber = record.PullRequest
	}
	return entry, nil
}

// missedExportExcerpt returns replay source that provably contains the
// commented line from the recorded review input. A same-head diff hunk
// proves the line exists in the diff, not that the model saw it, so hunk
// text alone never qualifies a false-negative export.
func missedExportExcerpt(record openReviewRecording, comment openComparatorComment) (string, int, error) {
	for _, item := range record.Contents {
		if item.Path != comment.Path {
			continue
		}
		if !reviewedLineCovered(item.Content, comment.Line) {
			return "", 0, errors.New("missed candidate line is outside the reviewed excerpt")
		}
		excerpt, startLine := excerptFromContent(item.Content, comment.Line)
		return excerpt, startLine, nil
	}
	return "", 0, errors.New("missed candidate line is outside the reviewed excerpt")
}
