package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Deterministic citation verification.
//
// Every review finding must cite exact code from the reviewed content: the
// platform machine-checks the finding's quoted evidence against the actual
// lines of the content that was dispatched to the AI service before the
// finding is stored or displayed. A finding whose citation cannot be
// verified is dropped, and the drop is counted (citationStats) so coverage
// and the response warnings can report it honestly instead of hiding it.
//
// Verification runs in analyzeOnce against exactly the job.Contents of that
// analyze call: the original contents for a single-pass job, or the alias
// path segment contents for one chunk of a chunked job. It therefore runs
// before chunk aggregation remaps lines and files, and the verified flag and
// the corrected line survive aggregation (findings are carried as whole
// struct copies; dedupe keys use File/Line/Title and are unaffected).
//
// Line numbers are the model's prompt numbers: Python str.splitlines
// semantics (see pythonSplitLineMap and _numbered in model_adapter.py), so
// the source lines here are split with the same rules.

// citationStats counts the outcome of citation verification for one analyze
// call (or one chunk of one). Verified counts findings kept with a verified
// citation; Dropped counts findings removed because their evidence could not
// be verified. The values are aggregated per job and persisted in the
// open-review job metadata.
type citationStats struct {
	Verified int `json:"verified"`
	Dropped  int `json:"dropped"`
}

// cloneCitations copies a citation-stats pointer so a pending finish outcome
// keeps its own copy, mirroring cloneOpenReviewCoverage.
func cloneCitations(in *citationStats) *citationStats {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

const (
	// minEvidenceRunes is the smallest quoted excerpt that can verify a
	// finding on its own: a citation shorter than this is too weak to
	// identify a line unless it is an exact copy of a source line (see
	// minFullLineRunes). A lone "}" or "return" must not pass as the only
	// evidence of a finding.
	minEvidenceRunes = 8
	// minFullLineRunes is the shortest source line whose exact full-line
	// quotation still counts as a strong citation when the evidence is
	// shorter than minEvidenceRunes. A full-line quote of a real code
	// line (for example `return err`) identifies the line exactly; a
	// full-line quote of a brace-only line does not.
	minFullLineRunes = 3
	// minIdentifyingSegmentRunes is the smallest literal (non-marker)
	// run of text in redacted evidence that can identify a line: a
	// shorter run matches too much of any line to count as evidence.
	// Redacted evidence must therefore keep at least one literal segment
	// of this many runes (see redactedSegmentsMatch) — markers and the
	// whitespace between them identify nothing.
	minIdentifyingSegmentRunes = 3
	// citationDriftWindow is how far from the claimed line a citation may
	// drift and still be corrected: the model sometimes points one or two
	// lines away from the quoted code.
	citationDriftWindow = 5
	// citationEvidenceSlack bounds the reverse-containment direction of
	// lineMatchQuality: normalized evidence that contains the whole
	// source line may exceed that line by at most this many runes, enough
	// for trailing punctuation, a short trailing comment, or minor inline
	// context. Evidence longer than the line plus this slack is padded
	// fabrication — a long invented quote that merely embeds the real
	// line — and must not verify. The source-contains-evidence (fragment
	// quote) direction stays unbounded: a fragment is exactly text that
	// appears in the source, so a short quote of a long line cannot carry
	// invented content.
	citationEvidenceSlack = 40
	// maxEvidenceLines is the largest number of lines quoted evidence may
	// span and still be scanned for a match: the review prompt contracts
	// for a "short quoted code excerpt" with "a single line preferred"
	// (services/ai-python/model_adapter.py), so a quote of more than this
	// many lines is padded fabrication rather than a citation. Evidence
	// beyond the bound is unverifiable and dropped without any source
	// scan: a whole-file drift search would otherwise compare an unbound
	// multi-line quote against every position of every file.
	maxEvidenceLines = 20
	// maxEvidenceRunes is the total rune budget for the same short-quote
	// contract: quoted evidence longer than this is unverifiable and
	// dropped before matching, bounding the per-line comparison cost of
	// the drift scan no matter how long the quote's lines are.
	maxEvidenceRunes = 4000
	// redactedMarker is the token the AI service's redaction substitutes
	// for secrets (and maskMultilineCredentials substitutes for multiline
	// secrets before the chunk split). The model only ever sees
	// redacted content, so its evidence can contain this marker where the
	// source still holds the real value; each marker in quoted evidence
	// is treated as a wildcard during verification. No secret value is
	// ever copied into a finding: verification only reads the source,
	// and the finding keeps the model's own (redacted) text.
	redactedMarker = "[REDACTED]"
)

// redactedSegmentPattern splits evidence on [REDACTED...] markers. The AI
// service's marker is exactly "[REDACTED]", but the pattern tolerates a
// bracketed reason suffix (for example "[REDACTED: api key]") so a marker
// variant cannot make an honest citation unverifiable.
var redactedSegmentPattern = regexp.MustCompile(`\[REDACTED[^\]]*\]`)

// redactionAssignmentOpenerPattern is the secret-bearing key trigger of
// the AI service redactor, anchored at the end of a line: the
// separator is the line's last code rune (an opening quote may follow, for
// a value that wraps after the quote). The redactor's separator-to-value
// gap is `\s*` and spans line breaks, so a line that ends this way has its
// value — and the marker that replaces it — on a following line (see
// lineBeginsRedactedValue).
var redactionAssignmentOpenerPattern = regexp.MustCompile(`(?i)["']?\b(?:auth[_-]?token|authorization|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key|[a-z0-9_]+(?:_token|_secret|_password|_passwd|_key)|[a-zA-Z0-9_]*?(?:[Aa]pi[Kk]ey|[Aa]ccess[Kk]ey|[Pp]rivate[Kk]ey|Token|Secret|Password|Passwd|Key))\b["']?\s*[:=]\s*["']?\s*$`)

// redactionSensitiveLine reports whether the redaction pipeline would mask
// part of this raw source line: a secret-bearing assignment or a bearer
// credential. The model only ever sees redacted content, so a
// [REDACTED...] marker in quoted evidence stands for masked text only on
// a line like this.
func redactionSensitiveLine(line string) bool {
	// The comprehensive redactor is the authority: it masks
	// secret-bearing assignments, bearer values, known token formats,
	// URL passwords, and secret-shaped plain literals, while
	// preserving placeholder and environment-lookup traps. A trap
	// line is therefore not redactable, so a [REDACTED] wildcard in
	// evidence cannot certify a citation to a safe line.
	return redactSecretsInText(line) != line
}

// citationSource holds the pre-normalized source lines of one content item,
// in the model's prompt numbering (Python splitlines order). maskedLines is
// the same content after maskMultilineCredentials: evidence quoting a line
// that the worker itself masked may quote either the raw or the masked text.
type citationSource struct {
	lines       []string
	maskedLines []string
	// redactableCache memoizes lineRedactable per line index; the drift
	// scan would otherwise re-run the redactor on the same lines for
	// every finding. Shared across copies of the struct value.
	redactableCache map[int]bool
}

// pythonSplitLines splits content into lines with Python's
// str.splitlines(keepends=False) semantics — the same break set
// pythonSplitLineMap documents — plus the trailing empty line _numbered
// appends when the content ends with a separator, so line N here is exactly
// the line the model saw as "N: ..." in the prompt.
func pythonSplitLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := []string{}
	start := 0
	for i := 0; i < len(content); {
		r, size := utf8.DecodeRuneInString(content[i:])
		var breakLen int
		switch r {
		case '\n':
			breakLen = size
		case '\r':
			breakLen = size
			if i+1 < len(content) && content[i+1] == '\n' {
				breakLen = size + 1
			}
		case '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			breakLen = size
		default:
			i += size
			continue
		}
		lines = append(lines, content[start:i])
		i += breakLen
		start = i
	}
	return append(lines, content[start:])
}

// normalizeCitationText normalizes one line (or one evidence fragment) for
// comparison: leading and trailing whitespace removed, internal whitespace
// runs collapsed to single spaces. Indentation and spacing differences
// between the model's quote and the source therefore never break a match.
func normalizeCitationText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// lineNumberPrefix matches the "123: " prefix the numbered prompt puts on
// every line, so evidence copied with the prefix still verifies.
var lineNumberPrefix = regexp.MustCompile(`^[0-9]{1,7}: `)

// prepareEvidenceLines normalizes raw model evidence into the lines to
// match: markdown wrappers that enclose the whole evidence are stripped
// (including the info string of a fenced block, which sits on the opening
// delimiter line), each line loses a leading prompt line-number prefix, and
// every line is whitespace-normalized. Leading and trailing blank lines
// carry no quotable code and are dropped, but interior blank lines are
// kept: a multi-line quote that contains a blank line must line up with
// the blank source line at the same position (see matchCitationAt), or
// every line after it would be matched against the wrong source line.
// verifyCitationLine also tries preparePrefixedEvidenceLines, the same
// normalization without the prefix stripping, first.
func prepareEvidenceLines(evidence string) []string {
	return prepareEvidenceLinesStrippingLineNumbers(evidence, true)
}

// preparePrefixedEvidenceLines is prepareEvidenceLines with each line's
// leading "123: " prompt prefix left in place: a real code line can begin
// with the same shape (for example a Go map literal "404: nil,"), and
// stripping the prefix would gut an exact quote of it.
func preparePrefixedEvidenceLines(evidence string) []string {
	return prepareEvidenceLinesStrippingLineNumbers(evidence, false)
}

func prepareEvidenceLinesStrippingLineNumbers(evidence string, stripLineNumbers bool) []string {
	trimmed := strings.TrimSpace(evidence)
	if trimmed == "" {
		return nil
	}
	// A fenced block (```...```) or inline backticks around the whole
	// evidence are markdown wrapping, not quoted code. Only whole-evidence
	// wrappers are stripped: backticks inside a quote stay verbatim. A
	// fence of three or more backticks loses its whole opening run, and
	// it counts as a wrapper only when the closing run is at least as
	// long as the opening one (the CommonMark closing-fence rule), so a
	// four-backtick fence around a quote is stripped completely instead
	// of leaving orphaned backticks behind as bogus evidence lines.
	openRun := backtickRun(trimmed)
	closeRun := backtickRunAtEnd(trimmed)
	if len(openRun) >= 3 && len(closeRun) >= len(openRun) && len(trimmed) > len(openRun)+len(closeRun) {
		trimmed = strings.TrimSpace(stripFenceInfoLine(trimmed[len(openRun) : len(trimmed)-len(closeRun)]))
	} else if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "`") && strings.HasSuffix(trimmed, "`") {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if trimmed == "" {
		return nil
	}
	out := []string{}
	for _, line := range pythonSplitLines(trimmed) {
		if stripLineNumbers {
			line = lineNumberPrefix.ReplaceAllString(line, "")
		}
		out = append(out, normalizeCitationText(line))
	}
	for len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// backtickRun returns the backticks that open s.
func backtickRun(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, "`"))]
}

// backtickRunAtEnd returns the backticks that close s.
func backtickRunAtEnd(s string) string {
	return s[len(strings.TrimRight(s, "`")):]
}

// fenceLanguagePattern matches the info string of a fenced code block: a
// short language tag such as "go", "python", "c++" or "objective-c" —
// letters, digits and tag punctuation, no whitespace.
var fenceLanguagePattern = regexp.MustCompile(`^[A-Za-z0-9_+#.-]{1,20}$`)

// stripFenceInfoLine drops the info string of a fenced block whose
// ```-fences were already removed: in "```go\n<code>\n```" the tag sits on
// the opening delimiter line, is markdown metadata rather than quoted
// code, and left in place would become the first evidence line and break
// the match. The info string is recognized only on that opening delimiter
// line, parsed before the body is trimmed: an untagged fence whose first
// body line happens to look like a language tag (for example a bare
// "continue") is quoted code and stays.
func stripFenceInfoLine(body string) string {
	newline := strings.IndexByte(body, '\n')
	if newline < 0 {
		return body
	}
	if fenceLanguagePattern.MatchString(strings.TrimSpace(body[:newline])) {
		return body[newline+1:]
	}
	return body
}

// Match-quality tiers for one evidence line against one source line,
// weakest first. The ordering matters (see verifyCitationInSource): a
// citationMatchVerbatim match — the quote is the whole source line, or a
// redacted quote whose anchored wildcards cover it — outranks a
// citationMatchExact match, a verbatim fragment the source line contains;
// that in turn outranks a citationMatchContainment match, where the quote
// merely embeds the whole source line inside longer evidence.
const (
	// citationMatchNone is no match at all.
	citationMatchNone = iota
	// citationMatchContainment is reverse containment: the quote contains
	// the whole source line plus at most citationEvidenceSlack runes of
	// context. It identifies the line only weakly, so it never displaces
	// an exact-quality match elsewhere.
	citationMatchContainment
	// citationMatchExact is a verbatim fragment: the source line contains
	// the evidence as-is. It identifies real quoted text, but a fragment
	// left after stripping a prompt line number (see
	// prepareEvidenceLines) can fit several adjacent lines, so it never
	// displaces a citationMatchVerbatim match elsewhere.
	citationMatchExact
	// citationMatchVerbatim is a full-line quotation: the evidence is the
	// entire source line, or a redacted quote whose anchored [REDACTED...]
	// wildcards cover it (see wildcardFullLine). It identifies the line as
	// precisely as a quote can.
	citationMatchVerbatim
)

// lineMatchQuality ranks how one normalized source line matches one
// normalized evidence line, ignoring [REDACTED...] wildcards (those need
// the redactability of the line, see citationSource.evidenceLineQuality).
// An empty source line matches nothing: blank lines carry no quotable
// code. The reverse-containment direction keeps its bounds: the line must
// reach minEvidenceRunes (a tiny line such as "}" is contained in any
// quote that mentions a brace) and the evidence may exceed the line by at
// most citationEvidenceSlack (longer is padded fabrication).
func lineMatchQuality(line, evidence string) int {
	if line == "" || evidence == "" {
		return citationMatchNone
	}
	if line == evidence {
		return citationMatchVerbatim
	}
	if strings.Contains(line, evidence) {
		return citationMatchExact
	}
	if utf8.RuneCountInString(line) >= minEvidenceRunes &&
		strings.Contains(evidence, line) && utf8.RuneCountInString(evidence) <= utf8.RuneCountInString(line)+citationEvidenceSlack {
		return citationMatchContainment
	}
	return citationMatchNone
}

// literalEvidenceSegments splits evidence on [REDACTED...] markers and
// returns the literal text between them, trimmed: a whitespace-only segment
// carries no identifying text and is dropped.
func literalEvidenceSegments(evidence string) []string {
	segments := []string{}
	for _, segment := range redactedSegmentPattern.Split(evidence, -1) {
		if segment = strings.TrimSpace(segment); segment != "" {
			segments = append(segments, segment)
		}
	}
	return segments
}

// literalEvidenceRunes counts the quoted runes that are not part of a
// [REDACTED...] marker. Markers match arbitrary source text, so they are no
// evidence of their own: marker padding alone must not bring the evidence
// up to minEvidenceRunes (see matchCitationAt).
func literalEvidenceRunes(evidence string) int {
	total := 0
	for _, segment := range literalEvidenceSegments(evidence) {
		total += utf8.RuneCountInString(segment)
	}
	return total
}

// redactedSegmentsMatch treats every [REDACTED...] marker in the evidence as
// a wildcard: the literal segments between the markers must appear in the
// source in order. Whitespace-only segments carry no identifying text and
// are ignored, and at least one literal segment must reach
// minIdentifyingSegmentRunes: evidence whose every literal run is shorter —
// for example markers separated by spaces, where the spaces match any line
// containing one — identifies no code. A line that really was masked to
// "[REDACTED]" is matched through the masked source variant instead (see
// citationSource), which only lines that were actually masked contain.
//
// The same padding bound as the contains-source direction applies: the
// literal segments must appear disjointly and in order in the source, so an
// evidence much longer than the source line pads only with markers —
// wildcards that match arbitrary context around the quoted line. Such
// oversized evidence is rejected with the same citationEvidenceSlack slack.
// A quote that legitimately replaces short secrets with (longer) markers is
// still verified through the masked source variant, where marker and
// redacted text are the same length.
func redactedSegmentsMatch(source, evidence string) bool {
	if !redactedSegmentPattern.MatchString(evidence) {
		return false
	}
	if utf8.RuneCountInString(evidence) > utf8.RuneCountInString(source)+citationEvidenceSlack {
		return false
	}
	identified := false
	pos := 0
	for i, segment := range literalEvidenceSegments(evidence) {
		if utf8.RuneCountInString(segment) >= minIdentifyingSegmentRunes {
			identified = true
		}
		index := strings.Index(source[pos:], segment)
		if index < 0 {
			return false
		}
		// A marker between segments (or before the first) must cover
		// actual masked text, not stand in for nothing.
		if i > 0 && index == 0 {
			return false
		}
		pos += index + len(segment)
	}
	return identified
}

// redactedFullLineMatch reports whether redacted evidence covers the whole
// source line: its literal segments appear disjointly and in order, a
// literal at the start of the evidence is anchored to the start of the
// line, the final literal is anchored to the end of the line as a suffix
// (reserved before the other literals are searched, so a delimiter inside
// the masked value — for example a semicolon in a quoted secret — cannot be
// mistaken for the line-ending one), and the [REDACTED...] markers in
// between (and over the unanchored ends) stand for the masked text. Such a
// quote is the whole line with only its secrets replaced, so it identifies
// the line as exactly as a full-line quotation and counts as one for
// strength (see matchCitationAt) even when its literal runs alone fall
// short of minEvidenceRunes. Evidence with no literal segment — marker-only
// or whitespace-segment quotes — identifies nothing and never covers a line.
func redactedFullLineMatch(source, evidence string) bool {
	if !redactedSegmentPattern.MatchString(evidence) {
		return false
	}
	// The same padding bound as redactedSegmentsMatch: evidence much
	// longer than the line pads with wildcard markers that match
	// arbitrary text, so it cannot count as covering the line.
	if utf8.RuneCountInString(evidence) > utf8.RuneCountInString(source)+citationEvidenceSlack {
		return false
	}
	segments := literalEvidenceSegments(evidence)
	if len(segments) == 0 {
		return false
	}
	spans := redactedSegmentPattern.FindAllStringIndex(evidence, -1)
	startsWithMarker := spans[0][0] == 0
	endsWithMarker := spans[len(spans)-1][1] == len(evidence)
	// The final literal must sit at the end of the source line. Reserving
	// it as a suffix first also keeps the earlier literals out of that
	// trailing text while they are searched.
	searchSource := source
	searchSegments := segments
	if !endsWithMarker {
		last := segments[len(segments)-1]
		if !strings.HasSuffix(source, last) {
			return false
		}
		searchSource = source[:len(source)-len(last)]
		searchSegments = segments[:len(segments)-1]
	}
	pos := 0
	for i, segment := range searchSegments {
		index := strings.Index(searchSource[pos:], segment)
		if index < 0 {
			return false
		}
		if (i > 0 || startsWithMarker) && index == 0 {
			return false
		}
		pos += index + len(segment)
	}
	if endsWithMarker && pos >= len(searchSource) {
		return false
	}
	if !startsWithMarker && !strings.HasPrefix(searchSource, segments[0]) {
		return false
	}
	return true
}

// evidenceLineQuality ranks how one evidence line matches source line i of
// a citation source, in either the raw or the masked variant: the best
// literal match the two variants offer (see lineMatchQuality), or — only
// when no literal match exists and the line is one the redaction pipeline
// would actually mask (lineRedactable) — the [REDACTED...] wildcard match.
// A wildcard that covers the whole line through anchored markers
// (wildcardFullLine) ranks as verbatim, because it identifies the line as
// precisely as a full-line quotation; any other wildcard match ranks as
// containment: the markers stand in for text, but the literals were not
// found verbatim.
func (s citationSource) evidenceLineQuality(i int, evidence string) int {
	if i < 0 || i >= len(s.lines) || evidence == "" {
		return citationMatchNone
	}
	best := lineMatchQuality(s.lines[i], evidence)
	if i < len(s.maskedLines) {
		if quality := lineMatchQuality(s.maskedLines[i], evidence); quality > best {
			best = quality
		}
	}
	if best != citationMatchNone || !s.lineRedactable(i) {
		return best
	}
	if s.wildcardFullLine(i, evidence) {
		return citationMatchVerbatim
	}
	if redactedSegmentsMatch(s.lines[i], evidence) {
		return citationMatchContainment
	}
	if i < len(s.maskedLines) && redactedSegmentsMatch(s.maskedLines[i], evidence) {
		return citationMatchContainment
	}
	return citationMatchNone
}

// evidenceLineMatches reports whether one evidence line matches source line
// i of a citation source, in either the raw or the masked variant.
func (s citationSource) evidenceLineMatches(i int, evidence string) bool {
	return s.evidenceLineQuality(i, evidence) != citationMatchNone
}

// lineRedactable reports whether the redaction pipeline would mask part of
// source line i: the worker itself masked the line (its multiline-credential
// variant differs from the raw line), the raw line already carries a
// [REDACTED...] marker, the line's literal context is secret-bearing
// (redactionSensitiveLine), or the line begins the value of a secret-bearing
// assignment whose opener ends an earlier line (lineBeginsRedactedValue) —
// the redactor matches the separator's trailing whitespace across the line
// break, so the wrapped value's own line is masked even though it carries no
// sensitive context of its own. Only such a line may certify a [REDACTED...]
// wildcard in evidence: the model saw every other line unmasked, so a marker
// over that line's text is padding the model invented, not text it could not
// quote.
func (s citationSource) lineRedactable(i int) bool {
	if i < 0 || i >= len(s.lines) {
		return false
	}
	if cached, ok := s.redactableCache[i]; ok {
		return cached
	}
	result := s.lineRedactableUncached(i)
	if s.redactableCache != nil {
		s.redactableCache[i] = result
	}
	return result
}

func (s citationSource) lineRedactableUncached(i int) bool {
	if i < len(s.maskedLines) && s.maskedLines[i] != s.lines[i] {
		return true
	}
	if redactedSegmentPattern.MatchString(s.lines[i]) {
		return true
	}
	if redactionSensitiveLine(s.lines[i]) {
		return true
	}
	return s.lineBeginsRedactedValue(i)
}

// lineBeginsRedactedValue reports whether source line i is where the value
// of a secret-bearing assignment begins when the assignment's opener ends
// an earlier line. The redactor's separator-to-value gap is `\s*`, which
// spans line breaks and blank lines but stops at the first non-whitespace
// rune, so the value it masks starts on the first non-blank line after the
// opener: the walk back skips blank lines only, and a non-blank line that
// does not end in an opener means the assignment was not left open. The
// opener key list is the redactor's sensitive list, so a wrapped value
// under any other key is never masked and its line stays unredactable. This
// can overapproximate (an opener-shaped line the redactor would not
// continue), never underapproximate the wrapped-value mask, which is the
// safe direction for wildcard certification.
func (s citationSource) lineBeginsRedactedValue(i int) bool {
	for j := i - 1; j >= 0; j-- {
		if s.lines[j] == "" {
			continue
		}
		return redactionAssignmentOpenerPattern.MatchString(s.lines[j])
	}
	return false
}

// lineContainsMarker reports whether source line i (in either variant)
// contains a [REDACTED...] marker: only a line that was actually masked by
// the redaction pipeline does.
func (s citationSource) lineContainsMarker(i int) bool {
	if i < 0 || i >= len(s.lines) {
		return false
	}
	if redactedSegmentPattern.MatchString(s.lines[i]) {
		return true
	}
	return i < len(s.maskedLines) && redactedSegmentPattern.MatchString(s.maskedLines[i])
}

// exactFullLine reports whether the evidence is the entire source line i
// (in either variant) and that line is long enough to identify it (see
// minFullLineRunes).
func (s citationSource) exactFullLine(i int, evidence string) bool {
	if i < 0 || i >= len(s.lines) || utf8.RuneCountInString(evidence) < minFullLineRunes {
		return false
	}
	if evidence == s.lines[i] {
		return true
	}
	return i < len(s.maskedLines) && evidence == s.maskedLines[i]
}

// wildcardFullLine reports whether the evidence covers the whole source
// line i (in either variant) through anchored [REDACTED...] wildcards (see
// redactedFullLineMatch), qualifying it as a full-line quotation for the
// strength rule even when its literal runs are short. The wildcards may
// stand only for text the redaction pipeline masked (lineRedactable), and
// the quote must keep at least one literal segment with
// minIdentifyingSegmentRunes of identifying runes (see identifyingRunes):
// a quote whose literals are punctuation alone — for example "[REDACTED];"
// — covers the line only structurally, names none of its code, and would
// fit every similar credential assignment, so it cannot carry a citation.
// A quote that equals the masked line outright is a literal match, not a
// wildcard (see evidenceLineQuality), so a line the pipeline really did
// reduce to a bare marker still verifies through that path.
func (s citationSource) wildcardFullLine(i int, evidence string) bool {
	if i < 0 || i >= len(s.lines) || utf8.RuneCountInString(evidence) < minFullLineRunes {
		return false
	}
	if !s.lineRedactable(i) {
		return false
	}
	if !evidenceHasIdentifyingSegment(evidence) {
		return false
	}
	if redactedFullLineMatch(s.lines[i], evidence) {
		return true
	}
	return i < len(s.maskedLines) && redactedFullLineMatch(s.maskedLines[i], evidence)
}

// evidenceHasIdentifyingSegment reports whether the evidence keeps at least
// one literal segment with minIdentifyingSegmentRunes of identifying runes
// outside its [REDACTED...] markers.
func evidenceHasIdentifyingSegment(evidence string) bool {
	for _, segment := range literalEvidenceSegments(evidence) {
		if identifyingRunes(segment) >= minIdentifyingSegmentRunes {
			return true
		}
	}
	return false
}

// identifyingRunes counts the runes of one literal evidence segment that
// identify code: letters, digits, and the underscore that joins compound
// identifiers. Punctuation and symbol runes match by shape — a semicolon
// or a brace ends many lines — so they carry no identifying content, and a
// segment of punctuation alone cannot bring a redacted quote up to the
// identifying minimum (see minIdentifyingSegmentRunes).
func identifyingRunes(segment string) int {
	total := 0
	for _, r := range segment {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			total++
		}
	}
	return total
}

// citationMatchQualityAt checks the whole evidence against consecutive
// source lines starting at the 1-based line candidate and reports the
// quality of the match: citationMatchNone when the candidate does not
// match, otherwise the weakest per-line quality (see
// citationSource.evidenceLineQuality) — one padded line downgrades an
// otherwise exact quote. The strength rule of the old match is kept: at
// least minEvidenceRunes of counted text in total, or an exact full-line
// quotation of a source line of at least minFullLineRunes — including a
// redacted quote whose anchored wildcards cover the whole line (see
// wildcardFullLine). A blank evidence line matches only a blank source line
// at that position, and [REDACTED...] markers count toward the strength
// minimum only against a source line that itself carries a marker (see
// evidenceStrengthRunes), so marker padding alone cannot make a citation
// pass.
func citationMatchQualityAt(source citationSource, candidate int, evidenceLines []string) int {
	start := candidate - 1
	if start < 0 || start >= len(source.lines) || len(evidenceLines) > len(source.lines)-start {
		return citationMatchNone
	}
	quality := citationMatchVerbatim
	totalRunes := 0
	fullLine := false
	for i, evidence := range evidenceLines {
		index := start + i
		if evidence == "" {
			// A blank evidence line quotes a blank source line and
			// matches only there.
			if source.lines[index] != "" {
				return citationMatchNone
			}
			continue
		}
		lineQuality := source.evidenceLineQuality(index, evidence)
		if lineQuality == citationMatchNone {
			return citationMatchNone
		}
		if lineQuality < quality {
			quality = lineQuality
		}
		totalRunes += evidenceStrengthRunes(source, index, evidence)
		if source.exactFullLine(index, evidence) || source.wildcardFullLine(index, evidence) {
			fullLine = true
		}
	}
	if totalRunes < minEvidenceRunes && !fullLine {
		return citationMatchNone
	}
	return quality
}

// matchCitationAt reports whether the whole evidence matches consecutive
// source lines starting at the 1-based line candidate (any quality); see
// citationMatchQualityAt for the rules.
func matchCitationAt(source citationSource, candidate int, evidenceLines []string) bool {
	return citationMatchQualityAt(source, candidate, evidenceLines) != citationMatchNone
}

// evidenceStrengthRunes counts how much of one matched evidence line counts
// toward the strength minimum in matchCitationAt. [REDACTED...] markers are
// wildcards that match arbitrary text, so against a source line that carries
// no marker they are padding, not evidence, and count nothing: markers alone
// must not reach minEvidenceRunes. When the matched source line itself
// contains a marker — only a line that was actually masked does (see
// citationSource) — each marker in the quote stands for masked secret text
// the model could not quote, so the quote counts as written.
func evidenceStrengthRunes(source citationSource, index int, evidence string) int {
	if !redactedSegmentPattern.MatchString(evidence) {
		return utf8.RuneCountInString(evidence)
	}
	if source.lineContainsMarker(index) {
		return utf8.RuneCountInString(evidence)
	}
	return literalEvidenceRunes(evidence)
}

// buildCitationSources maps each content path to its citation sources.
// Admission rejects duplicate paths, but a defensive caller (or a future
// caller) may hand over duplicates with different content: the sources are
// kept as a list and a finding verifies when it matches any one of them, at
// a consistent line within that same copy. Line numbers are per copy, so a
// match in the second copy corrects the line relative to that copy.
func buildCitationSources(contents []ReviewContentItem) map[string][]citationSource {
	sources := make(map[string][]citationSource)
	for _, item := range contents {
		source := citationSource{redactableCache: map[int]bool{}}
		for _, line := range pythonSplitLines(item.Content) {
			source.lines = append(source.lines, normalizeCitationText(line))
		}
		for _, line := range pythonSplitLines(maskMultilineCredentials(item.Content)) {
			source.maskedLines = append(source.maskedLines, normalizeCitationText(line))
		}
		sources[item.Path] = append(sources[item.Path], source)
	}
	return sources
}

// verifyFindingCitations verifies every finding's quoted evidence against
// the exact contents that were dispatched to the AI service, and returns the
// findings that survive with their per-finding counts. A finding that
// survives gets CitationVerified and Validated set, and its line may be
// corrected for drift (see below). A finding that cannot cite the reviewed
// code is dropped and counted in the returned stats; an unverified finding
// is never kept.
//
// Per finding, in order (see verifyCitationInSource for the full
// match-quality ordering):
//
//   - Empty evidence, evidence that carries no quotable code after
//     normalization (see prepareEvidenceLines and the strength rule on
//     citationMatchQualityAt), evidence beyond the short-quote size bounds
//     (maxEvidenceLines / maxEvidenceRunes), or a file that is not among
//     the contents: dropped.
//   - A match at the claimed line: kept at that line.
//   - No match at the claimed line: drift search. If exactly one position
//     within citationDriftWindow of the claimed line matches, the line is
//     corrected to it and the finding is kept. If no window position
//     matches but exactly one position in the whole file matches, the line
//     is corrected to it and the finding is kept. Multiple matching
//     positions are ambiguous — a wrong claimed line plus several
//     look-alike lines gives no principled choice, and pointing the finding
//     at any one of them would be a guess — so the finding is dropped.
//     The same rule applies per content copy when a path appears more than
//     once (see buildCitationSources).
//
// ctx bounds the work: it is checked before every finding and inside the
// drift scan, so a cancelled job stops verifying instead of scanning whole
// files. On cancellation the third return value carries the context error
// (the surviving findings and stats describe an aborted pass and must not
// be stored — the caller fails the job like any other analyze error, and a
// cancelled job never completes with partial findings).
func verifyFindingCitations(ctx context.Context, findings []ReviewFinding, contents []ReviewContentItem) ([]ReviewFinding, citationStats, error) {
	stats := citationStats{}
	if len(findings) == 0 {
		return findings, stats, nil
	}
	sources := buildCitationSources(contents)
	out := make([]ReviewFinding, 0, len(findings))
	for _, finding := range findings {
		if err := ctx.Err(); err != nil {
			return nil, citationStats{}, fmt.Errorf("citation verification canceled: %w", err)
		}
		line, ok := verifyCitationLine(ctx, finding, sources)
		// A cancellation may have aborted the drift scan mid-file, so
		// either verdict from an aborted pass is untrustworthy: report
		// the cancellation instead of a partial result.
		if err := ctx.Err(); err != nil {
			return nil, citationStats{}, fmt.Errorf("citation verification canceled: %w", err)
		}
		if ok {
			finding.Line = line
			finding.CitationVerified = true
			finding.Validated = true
			// Defense in depth before publication (dashboard, GitHub
			// comment, recorder): a model or deterministic check must
			// never copy a raw secret into a finding. Citation
			// matching above already used the original evidence.
			finding.Title = redactSecretsInText(finding.Title)
			finding.Evidence = redactSecretsInText(finding.Evidence)
			out = append(out, finding)
			stats.Verified++
		} else {
			stats.Dropped++
		}
	}
	return out, stats, nil
}

// verifyCitationLine verifies one finding against its file's sources and
// returns the verified (possibly drift-corrected) line. The evidence is
// prepared in two variants — with each line's leading "123: " prompt prefix
// preserved (a real code line can begin with that shape, and an exact
// quote of it must not lose the prefix) and with the prefixes stripped
// (what a quote copied from the numbered prompt needs) — and both variants
// are checked at the claimed line before any drift search runs, so a
// match at the claimed line in either form outranks a drift correction
// the other form would suggest (see verifyCitationInSource). Evidence
// beyond the short-quote bounds (maxEvidenceLines / maxEvidenceRunes) is
// unverifiable and returns false before any variant is prepared or any
// source line is scanned.
func verifyCitationLine(ctx context.Context, finding ReviewFinding, sources map[string][]citationSource) (int, bool) {
	if !evidenceWithinQuoteLimits(finding.Evidence) {
		return 0, false
	}
	variants := [][]string{preparePrefixedEvidenceLines(finding.Evidence), prepareEvidenceLines(finding.Evidence)}
	for _, source := range sources[finding.File] {
		if ctx.Err() != nil {
			return 0, false
		}
		if line, ok := verifyCitationInSource(ctx, source, finding.Line, variants); ok {
			return line, true
		}
	}
	return 0, false
}

// evidenceWithinQuoteLimits reports whether raw quoted evidence is within
// the short-quote bounds the review prompt sets (maxEvidenceLines /
// maxEvidenceRunes). Oversized evidence is dropped before matching, never
// scanned, so its drop costs one rune/line count instead of a whole-file
// drift comparison.
func evidenceWithinQuoteLimits(evidence string) bool {
	if utf8.RuneCountInString(evidence) > maxEvidenceRunes {
		return false
	}
	return len(pythonSplitLines(evidence)) <= maxEvidenceLines
}

// verifyCitationInSource runs the claimed-line check and the drift search
// for one content copy, in match-quality order (both evidence variants are
// checked at each step before the next step runs, so a match at the
// claimed line in either form always outranks a drift correction):
//
//  1. A verbatim match at the claimed line (either variant) keeps the
//     finding there. Verbatim means the quote is the whole source line —
//     a full-line quotation, including a redacted quote whose anchored
//     wildcards cover the line (see evidenceLineQuality).
//  2. Otherwise, a unique verbatim match within citationDriftWindow of the
//     claimed line — and failing that, in the whole file — corrects the
//     line: a quote that names another line in full outranks a weaker
//     match at the claimed line, so a fragment left after stripping a
//     real numeric key (see prepareEvidenceLines) cannot pin the finding
//     to an adjacent entry that merely shares the quoted value. Several
//     verbatim matches are ambiguous at equal quality and match nothing;
//     the weaker rules below still apply.
//  3. Otherwise, an exact-quality match at the claimed line keeps the
//     finding there: a verbatim fragment the line contains.
//  4. Otherwise, a unique exact-quality match within the window — and
//     failing that, in the whole file — corrects the line, with the same
//     ambiguity rule as step 2.
//  5. Otherwise, a containment-quality match at the claimed line keeps
//     the finding there: a genuine quote of the line plus short trailing
//     context, with no exact match anywhere else.
//  6. Otherwise, the drift search over the remaining (containment-quality)
//     matches keeps the historical rules: a unique window match corrects
//     the line, several window matches are ambiguous and drop the
//     finding, and a unique whole-file match corrects it.
//
// A claimed line outside the source — for example a broken upstream value
// near math.MaxInt — matches nothing, and its drift window is empty once
// citationMatchesBetween clamps the range to the source, so such a finding
// lives or dies by the whole-file rule: it is corrected only when the
// evidence matches exactly one line of the whole file.
func verifyCitationInSource(ctx context.Context, source citationSource, claimed int, variants [][]string) (int, bool) {
	for _, evidenceLines := range variants {
		if citationMatchQualityAt(source, claimed, evidenceLines) == citationMatchVerbatim {
			return claimed, true
		}
	}
	for _, evidenceLines := range variants {
		if line, ok := uniqueQualityMatch(ctx, source, evidenceLines, claimed, citationMatchVerbatim); ok {
			return line, true
		}
	}
	for _, evidenceLines := range variants {
		if citationMatchQualityAt(source, claimed, evidenceLines) >= citationMatchExact {
			return claimed, true
		}
	}
	for _, evidenceLines := range variants {
		if line, ok := uniqueQualityMatch(ctx, source, evidenceLines, claimed, citationMatchExact); ok {
			return line, true
		}
	}
	for _, evidenceLines := range variants {
		if matchCitationAt(source, claimed, evidenceLines) {
			return claimed, true
		}
	}
	for _, evidenceLines := range variants {
		if window := citationMatchesBetween(ctx, source, evidenceLines, claimed-citationDriftWindow, claimed+citationDriftWindow); len(window) == 1 {
			return window[0], true
		} else if len(window) > 1 {
			return 0, false
		}
		if whole := citationMatchesBetween(ctx, source, evidenceLines, 1, len(source.lines)); len(whole) == 1 {
			return whole[0], true
		}
	}
	return 0, false
}

// uniqueQualityMatch looks for exactly one candidate of at least the given
// match quality within citationDriftWindow of the claimed line, falling
// back to the whole file. Several candidates of that quality are ambiguous
// at equal quality and match nothing.
func uniqueQualityMatch(ctx context.Context, source citationSource, evidenceLines []string, claimed, quality int) (int, bool) {
	if window := citationMatchesBetweenQuality(ctx, source, evidenceLines, claimed-citationDriftWindow, claimed+citationDriftWindow, quality); len(window) == 1 {
		return window[0], true
	} else if len(window) > 1 {
		return 0, false
	}
	if whole := citationMatchesBetweenQuality(ctx, source, evidenceLines, 1, len(source.lines), quality); len(whole) == 1 {
		return whole[0], true
	}
	return 0, false
}

// citationMatchesBetween returns the sorted 1-based lines in [from, to]
// where the full evidence matches. The window is clamped to
// [1, len(source.lines)] before scanning, so a broken upstream line number
// near math.MaxInt (or a negative one, or an overflowed window edge such as
// claimed+citationDriftWindow) cannot send the loop outside the source: the
// clamped range is empty, and the caller falls through to the whole-file
// search instead (see verifyCitationInSource).
func citationMatchesBetween(ctx context.Context, source citationSource, evidenceLines []string, from, to int) []int {
	return citationMatchesBetweenQuality(ctx, source, evidenceLines, from, to, citationMatchNone)
}

// citationMatchesBetweenQuality is citationMatchesBetween restricted to
// matches of at least one quality tier: citationMatchNone means any
// quality, and a candidate qualifies when its whole-evidence quality
// reaches the requested tier (the tiers are ordered, so a verbatim match
// qualifies for an exact-quality search). The candidate loop checks ctx
// every iteration, so a cancelled job stops the whole-file drift scan
// immediately; the partial match list it returns is never acted on —
// verifyFindingCitations observes the same cancellation and reports the
// context error, discarding the aborted pass.
func citationMatchesBetweenQuality(ctx context.Context, source citationSource, evidenceLines []string, from, to, quality int) []int {
	matches := []int{}
	if from < 1 {
		from = 1
	}
	if to > len(source.lines) {
		to = len(source.lines)
	}
	for candidate := from; candidate <= to; candidate++ {
		if ctx.Err() != nil {
			return matches
		}
		if matchQuality := citationMatchQualityAt(source, candidate, evidenceLines); matchQuality == citationMatchNone || (quality != citationMatchNone && matchQuality < quality) {
			continue
		}
		matches = append(matches, candidate)
	}
	return matches
}
