package main

import (
	"regexp"
	"strings"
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
	// citationEvidenceSlack bounds the contains-source direction of
	// lineMatchesEvidence: normalized evidence that contains the whole
	// source line may exceed that line by at most this many runes, enough
	// for trailing punctuation, a short trailing comment, or minor inline
	// context. Evidence longer than the line plus this slack is padded
	// fabrication — a long invented quote that merely embeds the real
	// line — and must not verify. The source-contains-evidence (fragment
	// quote) direction stays unbounded: a fragment is exactly text that
	// appears in the source, so a short quote of a long line cannot carry
	// invented content.
	citationEvidenceSlack = 40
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

// citationSource holds the pre-normalized source lines of one content item,
// in the model's prompt numbering (Python splitlines order). maskedLines is
// the same content after maskMultilineCredentials: evidence quoting a line
// that the worker itself masked may quote either the raw or the masked text.
type citationSource struct {
	lines       []string
	maskedLines []string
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
	// wrappers are stripped: backticks inside a quote stay verbatim.
	if len(trimmed) >= 6 && strings.HasPrefix(trimmed, "```") && strings.HasSuffix(trimmed, "```") {
		trimmed = strings.TrimSpace(stripFenceInfoLine(trimmed[3 : len(trimmed)-3]))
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

// lineMatchesEvidence reports whether one normalized source line matches one
// normalized evidence line: the source contains the quoted fragment, or the
// quote contains the full source line with at most citationEvidenceSlack
// extra runes (an evidence much longer than the line is padded fabrication
// and does not match). The quote-contains-line direction additionally
// requires the source line itself to reach minEvidenceRunes: a tiny line
// such as "}" is contained in any quote that mentions a brace, so without
// that bound a wrong claimed brace line would verify and incidental short
// lines would compete with the exact line in the drift search. [REDACTED]
// markers in the evidence act as wildcards (see redactedMarker), so a
// quote of redacted output matches the line that still holds the real
// secret. An empty source line matches nothing: blank lines carry no
// quotable code.
func lineMatchesEvidence(source, evidence string) bool {
	if source == "" || evidence == "" {
		return false
	}
	if strings.Contains(source, evidence) {
		return true
	}
	if utf8.RuneCountInString(source) >= minEvidenceRunes &&
		strings.Contains(evidence, source) && utf8.RuneCountInString(evidence) <= utf8.RuneCountInString(source)+citationEvidenceSlack {
		return true
	}
	return redactedSegmentsMatch(source, evidence)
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
	for _, segment := range literalEvidenceSegments(evidence) {
		if utf8.RuneCountInString(segment) >= minIdentifyingSegmentRunes {
			identified = true
		}
		index := strings.Index(source[pos:], segment)
		if index < 0 {
			return false
		}
		pos += index + len(segment)
	}
	return identified
}

// redactedFullLineMatch reports whether redacted evidence covers the whole
// source line: its literal segments appear disjointly and in order, a
// literal at the start of the evidence is anchored to the start of the
// line, a literal at the end of the evidence is anchored to the end of the
// line, and the [REDACTED...] markers in between (and over the unanchored
// ends) stand for the masked text. Such a quote is the whole line with only
// its secrets replaced, so it identifies the line as exactly as a full-line
// quotation and counts as one for strength (see matchCitationAt) even
// when its literal runs alone fall short of minEvidenceRunes. Evidence
// with no literal segment — marker-only or whitespace-segment quotes —
// identifies nothing and never covers a line.
func redactedFullLineMatch(source, evidence string) bool {
	if !redactedSegmentPattern.MatchString(evidence) {
		return false
	}
	segments := literalEvidenceSegments(evidence)
	if len(segments) == 0 {
		return false
	}
	spans := redactedSegmentPattern.FindAllStringIndex(evidence, -1)
	startsWithMarker := spans[0][0] == 0
	endsWithMarker := spans[len(spans)-1][1] == len(evidence)
	pos := 0
	for _, segment := range segments {
		index := strings.Index(source[pos:], segment)
		if index < 0 {
			return false
		}
		pos += index + len(segment)
	}
	if !startsWithMarker && !strings.HasPrefix(source, segments[0]) {
		return false
	}
	if !endsWithMarker && pos != len(source) {
		return false
	}
	return true
}

// evidenceLineMatches reports whether one evidence line matches source line
// i of a citation source, in either the raw or the masked variant.
func (s citationSource) evidenceLineMatches(i int, evidence string) bool {
	if i < 0 || i >= len(s.lines) {
		return false
	}
	if lineMatchesEvidence(s.lines[i], evidence) {
		return true
	}
	return i < len(s.maskedLines) && lineMatchesEvidence(s.maskedLines[i], evidence)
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
// strength rule even when its literal runs are short.
func (s citationSource) wildcardFullLine(i int, evidence string) bool {
	if i < 0 || i >= len(s.lines) || utf8.RuneCountInString(evidence) < minFullLineRunes {
		return false
	}
	if redactedFullLineMatch(s.lines[i], evidence) {
		return true
	}
	return i < len(s.maskedLines) && redactedFullLineMatch(s.maskedLines[i], evidence)
}

// matchCitationAt checks the whole evidence against consecutive source lines
// starting at the 1-based line candidate. It reports whether every evidence
// line matches its source line and the citation is strong enough: at least
// minEvidenceRunes of counted text in total, or an exact full-line quotation
// of a source line of at least minFullLineRunes — including a redacted
// quote whose anchored wildcards cover the whole line (see wildcardFullLine).
// A blank evidence line matches only a blank source line at that position,
// and [REDACTED...] markers count toward the strength minimum only against a
// source line that itself carries a marker (see evidenceStrengthRunes), so
// marker padding alone cannot make a citation pass.
func matchCitationAt(source citationSource, candidate int, evidenceLines []string) bool {
	start := candidate - 1
	if start < 0 || start >= len(source.lines) || len(evidenceLines) > len(source.lines)-start {
		return false
	}
	totalRunes := 0
	fullLine := false
	for i, evidence := range evidenceLines {
		index := start + i
		if evidence == "" {
			// A blank evidence line quotes a blank source line and
			// matches only there.
			if source.lines[index] != "" {
				return false
			}
			continue
		}
		if !source.evidenceLineMatches(index, evidence) {
			return false
		}
		totalRunes += evidenceStrengthRunes(source, index, evidence)
		if source.exactFullLine(index, evidence) || source.wildcardFullLine(index, evidence) {
			fullLine = true
		}
	}
	return totalRunes >= minEvidenceRunes || fullLine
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
		source := citationSource{}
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
// Per finding, in order:
//
//   - Empty evidence, evidence that carries no quotable code after
//     normalization (see prepareEvidenceLines and the strength rule on
//     matchCitationAt), or a file that is not among the contents: dropped.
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
func verifyFindingCitations(findings []ReviewFinding, contents []ReviewContentItem) ([]ReviewFinding, citationStats) {
	stats := citationStats{}
	if len(findings) == 0 {
		return findings, stats
	}
	sources := buildCitationSources(contents)
	out := make([]ReviewFinding, 0, len(findings))
	for _, finding := range findings {
		if line, ok := verifyCitationLine(finding, sources); ok {
			finding.Line = line
			finding.CitationVerified = true
			finding.Validated = true
			out = append(out, finding)
			stats.Verified++
		} else {
			stats.Dropped++
		}
	}
	return out, stats
}

// verifyCitationLine verifies one finding against its file's sources and
// returns the verified (possibly drift-corrected) line. The evidence is
// tried in two variants: first with each line's leading "123: " prompt
// prefix preserved — a real code line can begin with that shape, and an
// exact quote of it must not lose the prefix — and then, as a fallback,
// with the prefixes stripped, which is what a quote copied from the
// numbered prompt needs.
func verifyCitationLine(finding ReviewFinding, sources map[string][]citationSource) (int, bool) {
	if line, ok := verifyEvidenceLines(finding, sources, preparePrefixedEvidenceLines(finding.Evidence)); ok {
		return line, true
	}
	return verifyEvidenceLines(finding, sources, prepareEvidenceLines(finding.Evidence))
}

// verifyEvidenceLines runs the claimed-line check and drift search for one
// prepared evidence variant; see verifyFindingCitations for the rules.
func verifyEvidenceLines(finding ReviewFinding, sources map[string][]citationSource, evidenceLines []string) (int, bool) {
	if len(evidenceLines) == 0 {
		return 0, false
	}
	for _, source := range sources[finding.File] {
		if line, ok := verifyCitationInSource(source, finding.Line, evidenceLines); ok {
			return line, true
		}
	}
	return 0, false
}

// verifyCitationInSource runs the claimed-line check and the drift search
// for one content copy; see verifyFindingCitations for the rules. A claimed
// line outside the source — for example a broken upstream value near
// math.MaxInt — matches nothing, and its drift window is empty once
// citationMatchesBetween clamps the range to the source, so such a finding
// lives or dies by the whole-file rule: it is corrected only when the
// evidence matches exactly one line of the whole file.
func verifyCitationInSource(source citationSource, claimed int, evidenceLines []string) (int, bool) {
	if matchCitationAt(source, claimed, evidenceLines) {
		return claimed, true
	}
	if window := citationMatchesBetween(source, evidenceLines, claimed-citationDriftWindow, claimed+citationDriftWindow); len(window) == 1 {
		return window[0], true
	} else if len(window) > 1 {
		return 0, false
	}
	if whole := citationMatchesBetween(source, evidenceLines, 1, len(source.lines)); len(whole) == 1 {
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
func citationMatchesBetween(source citationSource, evidenceLines []string, from, to int) []int {
	matches := []int{}
	if from < 1 {
		from = 1
	}
	if to > len(source.lines) {
		to = len(source.lines)
	}
	for candidate := from; candidate <= to; candidate++ {
		if matchCitationAt(source, candidate, evidenceLines) {
			matches = append(matches, candidate)
		}
	}
	return matches
}
