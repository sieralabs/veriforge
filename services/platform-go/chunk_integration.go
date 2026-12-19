package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// Automatic large-diff chunking integration. These knobs wire the
// rune-budgeted chunker (diff_chunk.go) and the chunk findings aggregator
// (chunk_aggregate.go) end to end: oversized review inputs are admitted in
// full up to the chunked caps, split into per-call chunks by the worker,
// reviewed with one analyze call per chunk, and merged back into one finding
// list plus a real coverage summary.
const (
	// maxChunkedReviewTotalContentChars is the total review content budget
	// for chunked jobs, in runes. It replaces the single-call aggregate cap
	// at admission and in open-review input preparation: one giant file of
	// up to 2,000,000 characters is exactly the input this path exists for.
	maxChunkedReviewTotalContentChars = 2_000_000
	// maxChunkedReviewChunks bounds how many chunks one job may be split
	// into. The chunker packs at most maxReviewTotalContentChars (400k)
	// runes per chunk, but overlap context counts against chunk budgets,
	// so an input at the total cap can plan more than
	// maxChunkedReviewTotalContentChars/400k chunks; the plan-length cap is
	// therefore enforced separately (at admission and by the input trim
	// helper below), never derived from the total cap.
	maxChunkedReviewChunks = 20
	// maxChunkedAnalyzeConcurrency bounds how many chunk analyze calls run
	// in parallel for one job. Chunks are independent, but a review worker
	// also serves other jobs, so unbounded parallelism would let one huge
	// diff monopolize the AI service.
	maxChunkedAnalyzeConcurrency = 4
	// maxChunkedReviewReconstructionWindow is the chunked-scale postimage
	// reconstruction bound: both the highest reconstructed line number
	// accepted for one hunk and the aggregate reconstruction line budget
	// per submission. At this scale a 2,000,000-character file
	// reconstructs fully, while a sparse hunk near line 2,000,000 is
	// still omitted, truncated, and warned about, so padding abuse stays
	// bounded.
	maxChunkedReviewReconstructionWindow = 2_000_000
	// maxOpenReviewCoverageChunks bounds a stored coverage summary at
	// snapshot validation time. It is deliberately far above
	// maxChunkedReviewChunks so legacy or hand-written records still load,
	// while a corrupt snapshot cannot smuggle in unbounded counts.
	maxOpenReviewCoverageChunks = 1024
)

// chunkSegmentSuffix formats the unique alias suffix for one segment of a
// chunk. The chunk and segment indexes keep aliases unique within a chunk
// even when several segments share one original path; the primary line
// range keeps the alias human-readable in review output.
func chunkSegmentSuffix(chunkIndex, segmentIndex, startLine, endLine int) string {
	return fmt.Sprintf("#chunk%d-seg%d-L%d-%d", chunkIndex, segmentIndex, startLine, endLine)
}

// chunkSegmentAliases returns the alias path for every segment of a chunk,
// parallel to chunk.Contents and chunk.Spans. Every segment gets an alias,
// not only duplicate ones, so finding mapping is uniform. Aliases are
// truncated to maxReviewContentPathChars runes (the AI service limit) by
// cutting the original path part, never the suffix. Aliases are kept unique
// within the chunk AND distinct from every original path in the chunk (the
// sub-job advertises those real paths in Files, and the finding remapper
// must be able to tell alias findings from bare-path findings) as well as
// from every real path anywhere else in the job: a later chunk could carry
// a file literally named like an earlier chunk's alias, and job-wide alias
// restoration would then reassign that file's findings. reservedJobPaths
// holds every real content path across all chunks of the job (nil for
// single-chunk callers that cannot collide across chunks). The collision
// loop reserves room for its disambiguator inside the limit.
func chunkSegmentAliases(chunk reviewChunk, chunkIndex int, reservedJobPaths map[string]bool) []string {
	aliases := make([]string, len(chunk.Contents))
	used := make(map[string]bool, len(chunk.Contents))
	reserved := make(map[string]bool, len(chunk.Contents))
	for _, item := range chunk.Contents {
		reserved[item.Path] = true
	}
	for path := range reservedJobPaths {
		reserved[path] = true
	}
	for i := range chunk.Contents {
		span := chunk.Spans[i]
		suffix := chunkSegmentSuffix(chunkIndex, i, span.StartLine, span.EndLine)
		pathBudget := maxReviewContentPathChars - utf8.RuneCountInString(suffix)
		if pathBudget < 1 {
			// Cannot happen with the fixed suffix shapes above, but a
			// defensive floor keeps the alias shorter than the limit
			// even then.
			pathBudget = 1
		}
		path := chunk.Contents[i].Path
		if utf8.RuneCountInString(path) > pathBudget {
			path = string([]rune(path)[:pathBudget])
		}
		alias := path + suffix
		for duplicate := 2; used[alias] || reserved[alias]; duplicate++ {
			disambiguator := fmt.Sprintf("-dup%d", duplicate)
			segment := path
			if overflow := utf8.RuneCountInString(segment) + utf8.RuneCountInString(disambiguator) + utf8.RuneCountInString(suffix) - maxReviewContentPathChars; overflow > 0 {
				if runes := utf8.RuneCountInString(segment) - overflow; runes > 0 {
					segment = string([]rune(segment)[:runes])
				} else {
					segment = ""
				}
			}
			alias = segment + disambiguator + suffix
		}
		used[alias] = true
		aliases[i] = alias
	}
	return aliases
}

// chunkSubJob builds the AI analyze job for one chunk: it carries the same
// job identity as the parent (so the AI response job_id check stays valid),
// the distinct original paths in the chunk as Files (bounded; the parent's
// possibly large Files list is never copied), and the chunk segments with
// unique alias paths as Contents. The aliases slice must come from
// chunkSegmentAliases for the same chunk and index.
func chunkSubJob(parent ReviewJob, chunk reviewChunk, chunkIndex int, aliases []string) ReviewJob {
	sub := ReviewJob{
		JobID:        parent.JobID,
		Repository:   parent.Repository,
		PullRequest:  cloneOpenPullRequest(parent.PullRequest),
		CommitSHA:    parent.CommitSHA,
		Mode:         parent.Mode,
		ContextFiles: append([]ReviewContentItem(nil), parent.ContextFiles...),
		DiffContext:  parent.DiffContext,
		contentKind:  parent.contentKind,
	}
	seen := make(map[string]bool, len(chunk.Contents))
	contents := make([]ReviewContentItem, len(chunk.Contents))
	originalPaths := make([]string, len(chunk.Contents))
	for i, item := range chunk.Contents {
		contents[i] = ReviewContentItem{Path: aliases[i], Content: item.Content}
		originalPaths[i] = item.Path
		if !seen[item.Path] {
			seen[item.Path] = true
			sub.Files = append(sub.Files, item.Path)
		}
	}
	sub.Contents = contents
	sub.contentOriginalPaths = originalPaths
	return sub
}

// pythonSplitLineMap maps the Python prompt numbering of a segment onto the
// chunker's physical lines. The AI service numbers the prompt with
// str.splitlines, which breaks on \n, \r, \r\n, \v, \f, \x1c, \x1d, \x1e,
// \x85, U+2028 and U+2029, while the chunker counts only LF lines; entry k
// of the result is the 1-based physical line containing the first character
// of splitlines line k+1. Line numbers from the model must be translated
// through this map before the primary-range filter, or they run ahead of
// the physical lines and findings get misplaced or dropped.
func pythonSplitLineMap(content string) []int {
	lineMap := []int{}
	if content == "" {
		return lineMap
	}
	physical := 1
	logicalStarted := true
	for i := 0; i < len(content); {
		if logicalStarted {
			lineMap = append(lineMap, physical)
			logicalStarted = false
		}
		r, size := utf8.DecodeRuneInString(content[i:])
		switch r {
		case '\n':
			physical++
			logicalStarted = true
		case '\r':
			i += size
			if i < len(content) && content[i] == '\n' {
				// CRLF is one splitlines break that ends one physical
				// line.
				i++
				physical++
			} else {
				// A bare carriage return is a splitlines break but not
				// a physical line: the chunker counts only LF lines,
				// so the next splitlines line starts on the same
				// physical line and the map must not advance it.
			}
			logicalStarted = true
			continue
		case '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			logicalStarted = true
		}
		i += size
	}
	return lineMap
}

// chunkSpansFor converts a chunk's spans into the alias-keyed span refs the
// aggregator consumes. Spans stay parallel to the chunk's contents, and each
// span carries the segment's Python-numbering line map so finding lines are
// translated against the exact segment text.
func chunkSpansFor(chunk reviewChunk, aliases []string) []chunkSpanRef {
	spans := make([]chunkSpanRef, len(chunk.Spans))
	for i, span := range chunk.Spans {
		var lineMap []int
		if i < len(chunk.Contents) {
			lineMap = pythonSplitLineMap(chunk.Contents[i].Content)
		}
		// Aliases are built per chunk and are parallel to Contents, but
		// a caller passing a shorter slice must not panic here: the span
		// keeps an empty path, which the aggregator treats as unknown.
		if i < len(aliases) {
			spans[i].Path = aliases[i]
		}
		spans[i].ContentStartLine = span.ContentStartLine
		spans[i].StartLine = span.StartLine
		spans[i].EndLine = span.EndLine
		spans[i].LineMap = lineMap
	}
	return spans
}

// remapChunkFindingsToAliases rewrites finding files to the alias paths the
// aggregator matches against. A finding whose File is already an alias in
// this chunk passes through. A finding on a bare original path is rewritten
// to that path's alias only when the chunk holds exactly one segment of the
// path. With several segments the bare path is ambiguous — the sub-job's
// contents carry only alias paths, so the model's line cannot be attributed
// to one segment — and a finding with a usable line is therefore dropped
// before aggregation instead of being remapped against an unrelated first
// segment and published at a wrong line. Findings without a usable line and
// unknown files are left unchanged for the aggregator's documented edge
// rules.
func remapChunkFindingsToAliases(findings []ReviewFinding, chunk reviewChunk, aliases []string) []ReviewFinding {
	if len(findings) == 0 {
		return findings
	}
	aliasSet := make(map[string]bool, len(aliases))
	segmentsByPath := make(map[string][]int)
	for i, span := range chunk.Spans {
		aliasSet[aliases[i]] = true
		segmentsByPath[span.Path] = append(segmentsByPath[span.Path], i)
	}
	out := make([]ReviewFinding, 0, len(findings))
	for _, finding := range findings {
		if !aliasSet[finding.File] {
			indexes := segmentsByPath[finding.File]
			if len(indexes) == 1 {
				finding.File = aliases[indexes[0]]
			} else if len(indexes) > 1 && finding.Line > 0 {
				continue
			}
		}
		out = append(out, finding)
	}
	return out
}

// rewriteAliasFindings replaces alias paths with their original paths after
// aggregation. Findings that were kept verbatim under a bare original path
// (unknown-file rule) are unaffected: bare original paths are not aliases.
func rewriteAliasFindings(findings []ReviewFinding, origins map[string]string) []ReviewFinding {
	if len(findings) == 0 || len(origins) == 0 {
		return findings
	}
	for i := range findings {
		if original, ok := origins[findings[i].File]; ok {
			findings[i].File = original
		}
	}
	return findings
}

// dedupeRewrittenFindings removes duplicates that the aggregator could not
// see: it dedupes on the alias path, and a line-less finding (no usable
// line) kept verbatim in two chunks of one file carries two different alias
// paths that rewrite to the same original path. Dedupe keeps the first
// occurrence and re-sorts by (File, Line, Title), the aggregator's output
// ordering, now over original paths.
func dedupeRewrittenFindings(findings []ReviewFinding) []ReviewFinding {
	if len(findings) < 2 {
		return findings
	}
	seen := make(map[aggregateFindingKey]struct{}, len(findings))
	out := make([]ReviewFinding, 0, len(findings))
	for _, finding := range findings {
		key := aggregateFindingKey{file: finding.File, line: finding.Line, title: normalizeChunkTitle(finding.Title)}
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, finding)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Title < out[j].Title
	})
	return out
}

// chunkAliasOrigins maps every alias used across the executed chunks back to
// its original content path.
func chunkAliasOrigins(chunks []reviewChunk, aliasList [][]string) map[string]string {
	origins := make(map[string]string)
	for i := range chunks {
		for j, span := range chunks[i].Spans {
			if j < len(aliasList[i]) {
				origins[aliasList[i][j]] = span.Path
			}
		}
	}
	return origins
}

// isSinglePassContents reports whether contents fit one analyze call under
// the unchanged single-pass caps (at most 50 items, at most 200k runes per
// item, at most 400k runes in total). Single-pass behavior must stay
// byte-for-byte the old behavior.
func isSinglePassContents(contents []ReviewContentItem) bool {
	if len(contents) > maxReviewContents {
		return false
	}
	total := 0
	for _, item := range contents {
		runes := utf8.RuneCountInString(item.Content)
		if runes > maxReviewContentChars {
			return false
		}
		total += runes
		if total > maxReviewTotalContentChars {
			return false
		}
	}
	return true
}

// planJobChunks plans the chunk split with the pinned production budgets:
// planReviewChunks(contents, 200000, 400000, 50). The chunking admission
// caps stay 2,000,000 total runes / 20 chunks.
func planJobChunks(contents []ReviewContentItem) []reviewChunk {
	return planReviewChunks(contents, maxReviewContentChars, maxReviewTotalContentChars, maxReviewContents)
}

// sensitiveAssignmentPrefix matches the assignment prefix grammar of the
// Python redaction in services/ai-python/review_pipeline.py
// (_SENSITIVE_ASSIGNMENT and _AUTHORIZATION): an optionally quoted
// sensitive key, a colon or equals sign, and whitespace. The masked value
// handling itself is done below with explicit scanning so multiline values
// can be masked before the chunk split.
var sensitiveAssignmentPrefix = regexp.MustCompile(`(?i)["']?\b(?:auth[_-]?token|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key|[a-z0-9_]+_(?:TOKEN|SECRET|PASSWORD|PASSWD|KEY)|[a-zA-Z0-9_]*?(?:[Aa]pi[Kk]ey|[Aa]ccess[Kk]ey|[Pp]rivate[Kk]ey|Token|Secret|Password|Passwd|Key)|authorization)\b["']?\s*[:=]\s*`)

// pemBlockPattern matches a PEM private-key block from its BEGIN marker to
// its END marker (or to the end of the content when the block is cut off).
// The header grammar covers the real marker spellings: words, digits (the
// SSH2 markers), and spaces around PRIVATE KEY, plus a trailing word such
// as BLOCK on the PGP markers. The three capture groups — BEGIN header,
// body, END marker — give the masking pass the exact header/body boundary:
// the END marker alone cannot, because the body may contain anything.
var pemBlockPattern = regexp.MustCompile(`(-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----)([\s\S]*?)(-----END [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----|\z)`)

// secretLineBreaks are the characters the Python prompt numbering
// (str.splitlines) treats as line separators. maskSecretSpan keeps them so
// masking never changes the physical line structure of the content.
const secretLineBreaks = "\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029"

// maskSecretSpan replaces one secret span with a marker while keeping every
// line-break character in place, so masking changes neither the number of
// lines nor any physical line offset in the content.
func maskSecretSpan(span string) string {
	var b strings.Builder
	b.WriteString("[REDACTED]")
	for _, r := range span {
		if strings.ContainsRune(secretLineBreaks, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// indexUnescaped returns the index of the first unescaped occurrence of
// needle at or after from, or -1. A backslash escapes the following byte
// (Python and shell quoting); escaped quote pairs never close the literal.
func indexUnescaped(content string, from int, needle string) int {
	for i := from; i+len(needle) <= len(content); {
		if content[i] == '\\' {
			i += 2
			continue
		}
		if strings.HasPrefix(content[i:], needle) {
			return i
		}
		i++
	}
	return -1
}

// maskMultilineCredentials masks multiline credential values in one review
// content item before the chunk split. The AI service redacts every excerpt
// it receives, but it sees one chunk at a time: when a multiline secret
// straddles a chunk boundary, the continuation lines reach a chunk without
// their assignment prefix and the per-chunk redaction cannot recognize
// them. Masking on the full admitted content closes that hole. Masking
// keeps every line-break character in place, so line counts and offsets are
// unchanged and chunk spans, line mapping, and primary ranges stay valid.
// Single-line values are left to the Python redaction, which already masks
// them reliably within a chunk.
func maskMultilineCredentials(content string) string {
	if content == "" {
		return content
	}
	masked := content
	if containsSensitiveKeyword(content) {
		masked = maskMultilineCredentialAssignments(content)
	}
	masked = maskPEMPrivateKeys(masked)
	// Known token formats, URL passwords, and secret-shaped plain
	// literals carry no sensitive assignment prefix, so the multiline
	// assignment scan cannot see them; mask them on the full content
	// before the chunk split so no fragment reaches a chunk (or the
	// provider) unrecognised. Placeholder and environment-lookup
	// traps are preserved.
	return maskKnownAndLiteralSecrets(masked)
}

// maskedReviewContents returns the contents exactly as the chunked worker
// dispatches them: multiline credentials masked before the chunk split. The
// [REDACTED] markers can be longer than the secrets they replace, so masking
// can expand a content's rune count, and a plan over the raw input can
// undercount the chunks the worker will review. Every site that plans the
// chunks to admit, trim, or report coverage for must therefore plan on these
// masked copies. Masking is idempotent on already-masked content (each pass
// re-masks to the same marker and keeps every line break in place), so
// masking the dispatched contents again changes nothing, and the raw
// contents the caller passes in are never mutated: secrets stay out of
// admission errors, logs, and stored jobs.
func maskedReviewContents(contents []ReviewContentItem) []ReviewContentItem {
	masked := make([]ReviewContentItem, len(contents))
	for i, item := range contents {
		masked[i] = ReviewContentItem{Path: item.Path, Content: maskMultilineCredentials(item.Content)}
	}
	return masked
}

// maskMultilineCredentialAssignments walks the content and masks the value
// of every sensitive assignment whose value is or continues a multiline
// string: triple-quoted values (masked through their closing quotes, or to
// the end of the content when unclosed), quoted values that contain a line
// break, and the continued statements of both quoted and bare values
// (parenthesized or operator-continued concatenation). The scan resumes
// after every handled value, so a value that is itself not multiline never
// hides a later multiline secret from the scan.
func maskMultilineCredentialAssignments(content string) string {
	var b strings.Builder
	b.Grow(len(content))
	pos := 0
	for pos < len(content) {
		loc := sensitiveAssignmentPrefix.FindStringIndex(content[pos:])
		if loc == nil {
			b.WriteString(content[pos:])
			break
		}
		valueStart := pos + loc[1]
		b.WriteString(content[pos:valueStart])
		if envEnd := envReferenceSpan(content[valueStart:]); envEnd > 0 {
			// Environment lookup trap: preserve the lookup verbatim.
			// Continuation scanning still masks any fallback literal
			// after it on the statement.
			b.WriteString(content[valueStart : valueStart+envEnd])
			pos = maskContinuationLines(&b, content, valueStart+envEnd, &continuationState{depth: openBracketDepth(content[valueStart : valueStart+envEnd])})
			continue
		}
		pos = maskCredentialValue(&b, content, valueStart)
	}
	return b.String()
}

// openBracketDepth counts unclosed brackets in a copied span so the
// continuation scanner knows a call such as os.getenv("NAME", is still
// open across following comment and default-value lines.
func openBracketDepth(span string) int {
	depth := 0
	var quote byte
	for i := 0; i < len(span); i++ {
		c := span[i]
		if quote != 0 {
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth
}

// continuationState carries the scanner state across the lines of one
// continued credential statement: the open string literal (if any), whether
// that literal is triple-quoted, the open bracket depth, and whether a
// block comment is open. Bracket depth, literal state, and the open block
// comment decide when the statement ends. lineCodeEnd records where the
// last processed line's trailing comment begins (or the line length), so
// the continuation check reads the operators before the comment and never
// the comment text. pendingOperator remembers a continuation operator that
// sits before an open block comment; carriedOperator applies it to the
// line after the comment closes with no code following it.
type continuationState struct {
	quote           byte
	triple          bool
	depth           int
	blockComment    bool
	lineCodeEnd     int
	pendingOperator bool
	carriedOperator bool
}

// continuationOperators are the line-final operators that continue a
// credential statement outside open brackets: the explicit continuation
// backslash and the concatenation, call-chain, comma, assignment, and pipe
// operators whose operand lines follow. The line's trailing comment is
// stripped before this check, so an operator inside a comment never
// continues a statement the code ended.
var continuationOperators = []string{"\\", "+", ",", ".", "=", "|"}

// codeEndsWithContinuationOperator reports whether a line's code — with any
// trailing comment already stripped — ends with a continuation operator.
func codeEndsWithContinuationOperator(code string) bool {
	trimmed := strings.TrimRight(code, " \t\r")
	for _, operator := range continuationOperators {
		if strings.HasSuffix(trimmed, operator) {
			return true
		}
	}
	return false
}

// continues reports whether the statement continues past the end of the
// processed line: a literal or block comment is still open (it continues on
// the next line), a bracket is still open, the line's code — everything
// before its trailing comment — ends with a continuation operator, or an
// operator before a block comment still awaits its operand. Trailing
// whitespace and a CRLF carriage return are not operators. A trailing
// comma inside open brackets is covered by the depth.
func (s *continuationState) continues(line string) bool {
	if s.quote != 0 || s.depth > 0 || s.blockComment || s.carriedOperator {
		return true
	}
	codeEnd := s.lineCodeEnd
	if codeEnd < 0 || codeEnd > len(line) {
		codeEnd = len(line)
	}
	return codeEndsWithContinuationOperator(line[:codeEnd])
}

// maskContinuationLine masks the contents of every string literal on one
// line of a continued credential statement, keeping quotes, brackets,
// operators, indentation, and every other byte in place, and updates the
// cross-line state. Comments are not code: a # or // line comment outside a
// literal is copied verbatim and ends the line's scan (an apostrophe inside
// a comment must not open a literal that then masks the rest of the
// content), and an open block comment is copied verbatim until its closing
// delimiter, across as many lines as it spans. It reports whether a
// single-quoted literal opened on (or before) this line never closes: the
// value then runs to the end of the content and the caller masks the rest.
func maskContinuationLine(b *strings.Builder, line string, state *continuationState) bool {
	state.lineCodeEnd = len(line)
	state.carriedOperator = false
	codeEnd := len(line)
	for i := 0; i < len(line); {
		if state.blockComment {
			end := strings.Index(line[i:], "*/")
			if end < 0 {
				// The block comment continues on the next line.
				b.WriteString(line[i:])
				i = len(line)
				continue
			}
			b.WriteString(line[i : i+end+2])
			i += end + 2
			state.blockComment = false
			// A continuation operator before the comment still awaits
			// its operand: when the comment's closing line carries no
			// code after it, the statement continues on the next line.
			if state.pendingOperator {
				state.pendingOperator = false
				if strings.TrimSpace(line[i:]) == "" {
					state.carriedOperator = true
				}
			}
			continue
		}
		if state.quote != 0 {
			quote := string(state.quote)
			if state.triple {
				quote = strings.Repeat(quote, 3)
			}
			end := indexUnescaped(line, i, quote)
			if end < 0 {
				if !state.triple && state.quote != '`' {
					// A single-quoted literal that never closes: the
					// value runs to the end of the content.
					b.WriteString(maskSecretSpan(line[i:]))
					return true
				}
				// The triple-quoted or backtick literal continues on
				// the next line.
				b.WriteString(maskSecretSpan(line[i:]))
				i = len(line)
				continue
			}
			b.WriteString(maskSecretSpan(line[i:end]))
			b.WriteString(quote)
			i = end + len(quote)
			state.quote, state.triple = 0, false
			continue
		}
		switch r, size := utf8.DecodeRuneInString(line[i:]); {
		case r == '"' || r == '\'' || r == '`':
			if r != '`' && (strings.HasPrefix(line[i:], `"""`) || strings.HasPrefix(line[i:], "'''")) {
				state.quote = byte(r)
				state.triple = true
				b.WriteString(line[i : i+3])
				i += 3
			} else {
				state.quote = byte(r)
				b.WriteString(line[i : i+1])
				i++
			}
		case r == '(' || r == '[' || r == '{':
			state.depth++
			b.WriteString(line[i : i+size])
			i += size
		case r == ')' || r == ']' || r == '}':
			if state.depth > 0 {
				state.depth--
			}
			b.WriteString(line[i : i+size])
			i += size
		case r == '#':
			// A line comment is never code: copy its text verbatim and
			// record where it starts, so the continuation check reads
			// only the operators before it. No literal state is opened
			// from inside the comment.
			codeEnd = i
			b.WriteString(line[i:])
			i = len(line)
		case r == '/' && strings.HasPrefix(line[i:], "//"):
			codeEnd = i
			b.WriteString(line[i:])
			i = len(line)
		case r == '/' && strings.HasPrefix(line[i:], "/*"):
			state.pendingOperator = codeEndsWithContinuationOperator(line[:i])
			state.blockComment = true
			b.WriteString(line[i : i+2])
			i += 2
		default:
			b.WriteString(line[i : i+size])
			i += size
		}
	}
	state.lineCodeEnd = codeEnd
	return false
}

// maskContinuationLines masks the string-literal contents of a continued
// credential statement starting at pos (the remainder of the value's own
// line, then the continuation lines), keeping every other byte and the line
// structure in place. The scan stops after the first line that leaves the
// statement closed — no open literal or block comment, bracket depth 0, and
// no continuation operator before the line's trailing comment — and returns
// the position just past it, so the
// caller's assignment scan resumes there and later secrets are still
// masked. An unterminated single-quoted literal masks the rest of the
// content (the value cannot be distinguished from the code that follows)
// and ends the scan; nothing is dropped.
func maskContinuationLines(b *strings.Builder, content string, pos int, state *continuationState) int {
	for pos < len(content) {
		lineEnd := strings.IndexByte(content[pos:], '\n')
		var line, tail string
		if lineEnd < 0 {
			line, tail = content[pos:], ""
		} else {
			line, tail = content[pos:pos+lineEnd], "\n"
		}
		if maskContinuationLine(b, line, state) {
			// An unterminated single-quoted literal: the rest of the
			// content is masked, and this line's break is kept so no
			// line is lost.
			b.WriteString(tail)
			rest := content[pos+len(line)+len(tail):]
			b.WriteString(maskSecretSpan(rest))
			return len(content)
		}
		b.WriteString(tail)
		pos += len(line) + len(tail)
		if !state.continues(line) {
			return pos
		}
	}
	return pos
}

// maskCredentialValue masks the credential value that starts at valueStart,
// writes the result to b, and returns the scan position just past the
// handled value.
func maskCredentialValue(b *strings.Builder, content string, valueStart int) int {
	rest := content[valueStart:]
	switch {
	case strings.HasPrefix(rest, `"""`), strings.HasPrefix(rest, "'''"):
		quote := rest[:3]
		b.WriteString(quote)
		innerStart := valueStart + 3
		end := indexUnescaped(content, innerStart, quote)
		if end < 0 {
			// Unterminated multiline value: the secret runs to the end
			// of the content.
			b.WriteString(maskSecretSpan(content[innerStart:]))
			return len(content)
		}
		b.WriteString(maskSecretSpan(content[innerStart:end]))
		b.WriteString(quote)
		return end + 3
	case strings.HasPrefix(rest, "`"):
		b.WriteString("`")
		innerStart := valueStart + 1
		end := indexUnescaped(content, innerStart, "`")
		if end < 0 {
			b.WriteString(maskSecretSpan(content[innerStart:]))
			return len(content)
		}
		if strings.ContainsAny(content[innerStart:end], secretLineBreaks) {
			b.WriteString(maskSecretSpan(content[innerStart:end]))
			b.WriteString("`")
			return end + 1
		}
		b.WriteString(content[innerStart : end+1])
		return maskContinuationLines(b, content, end+1, &continuationState{})
	case strings.HasPrefix(rest, `"`), strings.HasPrefix(rest, "'"):
		quote := rest[:1]
		b.WriteString(quote)
		innerStart := valueStart + 1
		end := indexUnescaped(content, innerStart, quote)
		if end < 0 {
			b.WriteString(maskSecretSpan(content[innerStart:]))
			return len(content)
		}
		if strings.ContainsAny(content[innerStart:end], secretLineBreaks) {
			// The quoted value itself spans physical lines: mask the
			// whole body so no continuation line leaks.
			b.WriteString(maskSecretSpan(content[innerStart:end]))
			b.WriteString(quote)
			return end + 1
		}
		// Closed within the excerpt without a line break: the Python
		// per-chunk redaction masks the value itself. Copy it verbatim,
		// then mask the rest of the statement — further literals on the
		// same line and bare string-literal continuations on later lines
		// (parenthesized or operator-continued concatenation) carry no
		// assignment for the per-chunk redaction to match. The scan
		// resumes where the statement ends.
		b.WriteString(content[innerStart : end+1])
		return maskContinuationLines(b, content, end+1, &continuationState{})
	default:
		// No quoted opener: the value is a bare expression. Its
		// single-line form is masked by the Python per-chunk redaction,
		// but the statement can continue on later lines (parenthesized
		// or operator-continued), and its own line can carry string
		// literals that reach a chunk without the assignment. Mask the
		// literals from here on and resume the assignment scan where the
		// statement ends, so a bare value never hides a later multiline
		// secret from the scan.
		return maskContinuationLines(b, content, valueStart, &continuationState{})
	}
}

// maskPEMPrivateKeys masks bare PEM private-key blocks: the body between
// the BEGIN and END markers is replaced with a marker while the markers and
// every line break are kept in place. All matches are found on the input in
// one pass (the regex never matches inside a body it is masking, because a
// body's text is replaced wholesale) and the output is assembled once, so
// the cost is linear in the input regardless of the block count.
func maskPEMPrivateKeys(content string) string {
	matches := pemBlockPattern.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return content
	}
	var b strings.Builder
	b.Grow(len(content))
	pos := 0
	for _, loc := range matches {
		// The BEGIN header is group 1, the body group 2, the END marker
		// group 3. A cut-off block's third group matches empty at the
		// end of the content, so the body runs to the end and there is
		// no END marker to keep.
		b.WriteString(content[pos:loc[2]])
		b.WriteString(content[loc[2]:loc[3]])
		b.WriteString(maskSecretSpan(content[loc[4]:loc[5]]))
		b.WriteString(content[loc[6]:loc[7]])
		pos = loc[7]
	}
	b.WriteString(content[pos:])
	return b.String()
}

// contentsWithinChunkedCaps reports whether contents satisfy both chunked
// bounds: total runes within maxChunkedReviewTotalContentChars and a chunk
// plan of at most maxChunkedReviewChunks chunks. Callers deciding admission,
// trimming, or coverage pass the masked contents the worker dispatches
// (maskedReviewContents), because bounds that hold on the raw input can
// fail on the masked copies.
func contentsWithinChunkedCaps(contents []ReviewContentItem) bool {
	if len(contents) > maxReviewContents {
		return false
	}
	total := 0
	for _, item := range contents {
		runes := utf8.RuneCountInString(item.Content)
		if runes > maxChunkedReviewTotalContentChars {
			return false
		}
		total += runes
		if total > maxChunkedReviewTotalContentChars {
			return false
		}
	}
	return len(planJobChunks(contents)) <= maxChunkedReviewChunks
}

// trimContentsToChunkedCaps trims oversized review contents from the tail
// until both chunked bounds hold on the masked contents the worker will
// dispatch (the [REDACTED] markers can be longer than the secrets they
// replace, so bounds that hold on the raw input can fail on the masked
// copies): total runes within maxChunkedReviewTotalContentChars and a chunk
// plan of at most maxChunkedReviewChunks chunks. The clips stay applied to
// the raw contents, which are returned unchanged in kind, so secrets are
// never stored; masking is idempotent, so the worker's own masking of the
// trimmed contents changes nothing. When the total is over the cap the last
// item is clipped at a line boundary to the remaining budget. When the
// chunk plan is over the cap, the last item keeps its maximal prefix that
// still satisfies both bounds (binary search over its line count, verified
// against both caps, with a linear walk past the search result in case
// replanning shifts a boundary); only when no non-empty prefix fits is the
// item dropped. Trimming a fitting prefix instead of halving keeps close to
// maxChunkedReviewChunks chunks' worth of reviewable code from an oversized
// tail file. Total rune volume strictly decreases every iteration, so the
// helper terminates and never returns contents that still violate either
// bound (the empty set satisfies both). It reports the paths whose content
// was clipped or dropped so callers can mark the input truncated.
func trimContentsToChunkedCaps(contents []ReviewContentItem) ([]ReviewContentItem, map[string]bool, bool) {
	out := append([]ReviewContentItem(nil), contents...)
	trimmedPaths := make(map[string]bool)
	trimmed := false
	for !contentsWithinChunkedCaps(maskedReviewContents(out)) {
		if len(out) == 0 {
			return out, trimmedPaths, trimmed
		}
		last := len(out) - 1
		path := out[last].Path
		total := 0
		for _, item := range out {
			total += utf8.RuneCountInString(item.Content)
		}
		lastRunes := utf8.RuneCountInString(out[last].Content)
		if total > maxChunkedReviewTotalContentChars {
			remaining := maxChunkedReviewTotalContentChars - (total - lastRunes)
			var clipped string
			if remaining > 0 {
				clipped = clipRunesAtLineBoundary(out[last].Content, remaining)
			}
			if clipped != "" && utf8.RuneCountInString(clipped) < lastRunes {
				out[last].Content = clipped
			} else {
				out = out[:last]
			}
			trimmedPaths[path] = true
			trimmed = true
			continue
		}
		// Total is within the cap, so the chunk plan must be over
		// maxChunkedReviewChunks. Keep the maximal fitting prefix of the
		// last item instead of halving it away. A prefix that holds only
		// blank lines is kept here and dropped by the caller (which marks
		// the path omitted), so the trim result stays within the caps
		// either way.
		prefix, ok := longestFittingTrailingPrefix(out)
		if !ok {
			out = out[:last]
		} else {
			out[last].Content = prefix
		}
		trimmedPaths[path] = true
		trimmed = true
	}
	return out, trimmedPaths, trimmed
}

// longestFittingTrailingPrefix returns the maximal line-aligned prefix of
// the last item's content that keeps the whole content list within both
// chunked bounds on the masked contents the worker dispatches. The caller
// guarantees the caps are currently violated on those masked contents, so
// a non-empty result is always strictly shorter than the full content. The
// caller also guarantees the total is within the rune cap, so the binding
// constraint here is the chunk plan.
func longestFittingTrailingPrefix(out []ReviewContentItem) (string, bool) {
	last := len(out) - 1
	content := out[last].Content
	var lineEnds []int
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			lineEnds = append(lineEnds, i+1)
		}
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		lineEnds = append(lineEnds, len(content))
	}
	prefix := func(lines int) string {
		if lines <= 0 {
			return ""
		}
		return content[:lineEnds[lines-1]]
	}
	fits := func(lines int) bool {
		candidate := append(out[:last:last], ReviewContentItem{Path: out[last].Path, Content: prefix(lines)})
		return contentsWithinChunkedCaps(maskedReviewContents(candidate))
	}
	lo, hi, best := 0, len(lineEnds), -1
	for lo <= hi {
		mid := (lo + hi) / 2
		if fits(mid) {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	// Replanning can shift a boundary, so walk forward while a longer
	// prefix still fits.
	for best+1 <= len(lineEnds) && fits(best+1) {
		best++
	}
	if best < 0 {
		return "", false
	}
	return prefix(best), true
}

// excerptHasSourceLine reports whether the excerpt has at least one
// non-blank line: a trimmed excerpt that carries only blank lines has no
// reviewable code and must not be planned or sent to the model.
func excerptHasSourceLine(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}

// dropBlankTrimmedExcerpts removes the excerpts that trimming left with no
// non-blank line and returns their paths, so callers can mark them omitted
// and truncated. Only excerpts whose path the trim actually touched are
// dropped: a passage that was never trimmed keeps the behavior of the code
// that assembled it, so a legitimately empty excerpt is not reported as a
// truncation casualty.
func dropBlankTrimmedExcerpts(contents []ReviewContentItem, trimmedPaths map[string]bool) ([]ReviewContentItem, []string) {
	dropped := []string{}
	out := make([]ReviewContentItem, 0, len(contents))
	for _, item := range contents {
		if excerptHasSourceLine(item.Content) || !trimmedPaths[item.Path] {
			out = append(out, item)
			continue
		}
		dropped = append(dropped, item.Path)
	}
	return out, dropped
}

// chunkCoverageFromSummary converts the aggregator's coverage summary into
// the response shape. The file counts are recomputed on original paths:
// aggregateChunkResults counts distinct span paths, and spans are keyed by
// unique alias paths here, so one original file split across several chunks
// would otherwise count once per segment.
func chunkCoverageFromSummary(summary chunkCoverageSummary, results []chunkResult, origins map[string]string) openReviewCoverage {
	filesTotal := make(map[string]struct{})
	filesReviewed := make(map[string]struct{})
	for _, result := range results {
		for _, span := range result.Spans {
			original, ok := origins[span.Path]
			if !ok {
				original = span.Path
			}
			if original == "" {
				continue
			}
			filesTotal[original] = struct{}{}
			if !result.Failed {
				filesReviewed[original] = struct{}{}
			}
		}
	}
	summary.FilesTotal = len(filesTotal)
	summary.FilesReviewed = len(filesReviewed)
	coverage := openReviewCoverage{
		ChunksTotal:    summary.ChunksTotal,
		ChunksReviewed: summary.ChunksReviewed,
		ChunksFailed:   summary.ChunksFailed,
		FilesTotal:     summary.FilesTotal,
		FilesReviewed:  summary.FilesReviewed,
		Complete:       summary.Complete,
		FailedChunks:   summary.FailedChunks,
	}
	if coverage.FailedChunks == nil {
		coverage.FailedChunks = []int{}
	}
	return coverage
}

// chunkExecution tracks the per-chunk classify information the aggregator's
// chunkResult does not carry: whether the analyze call reached the AI
// service (HTTP ok) and which model_status it reported.
type chunkExecution struct {
	httpOK      bool
	modelStatus string
	model       string
}

// aggregatedChunkModelStatus documents the model_status aggregation rule:
// "reviewed" if any chunk was reviewed; otherwise "skipped" if any chunk
// was skipped; otherwise "failed".
func aggregatedChunkModelStatus(executions []chunkExecution) string {
	anyReviewed := false
	anySkipped := false
	for _, execution := range executions {
		switch execution.modelStatus {
		case "reviewed":
			anyReviewed = true
		case "skipped":
			anySkipped = true
		}
	}
	if anyReviewed {
		return "reviewed"
	}
	if anySkipped {
		return "skipped"
	}
	return "failed"
}

// aggregatedChunkModel returns every distinct non-empty normalized model
// name that produced chunk findings, in chunk order and joined with "+"
// (for example "muse-ember-1.1+muse-spark-1.0"): a chunked review may mix
// the primary and fallback models when the primary times out on some
// chunks, and the label must not depend on call completion order. Each
// per-chunk model is already normalizeModelName-clean (analyzeOnce), so
// the join only concatenates valid single names; normalizeModelName
// accepts the joined form up to maxJoinedModelNameRunes.
func aggregatedChunkModel(executions []chunkExecution) string {
	seen := make(map[string]bool)
	models := make([]string, 0, len(executions))
	for _, execution := range executions {
		if execution.model == "" || seen[execution.model] {
			continue
		}
		seen[execution.model] = true
		models = append(models, execution.model)
	}
	return strings.Join(models, "+")
}

// analyzeChunked reviews an oversized job with one analyze call per chunk,
// at most maxChunkedAnalyzeConcurrency calls in parallel, and deterministic
// result order by chunk index regardless of completion order.
//
// Multiline credentials are masked on the full admitted content BEFORE the
// chunk split (maskMultilineCredentials): the AI service redacts each
// excerpt it receives, but a chunk carrying only the continuation lines of
// a multiline secret has no assignment prefix for that redaction to match,
// so per-chunk redaction alone would leak the fragment.
//
// Chunk result classification:
//   - a chunk whose analyze call errors (transport, HTTP status, decode, or
//     job_id mismatch) is a failed chunk and its findings are ignored;
//   - a chunk that returned HTTP ok with model_status "failed" is a failed
//     chunk for the same reason;
//   - an HTTP-ok chunk whose model_status is anything else — including a
//     response that omits the field entirely — is also a failed chunk, so
//     coverage never counts an unclassified status as reviewed;
//   - only HTTP-ok chunks with model_status exactly "reviewed" or "skipped"
//     are successes; a skipped chunk simply has no findings.
//
// Every chunk's analyze call also runs deterministic citation verification
// against the exact contents that call dispatched (see analyzeOnce); a
// finding whose quoted evidence does not match is dropped before
// aggregation, and the per-chunk drop counts are summed into the outcome.
//
// If at least one chunk succeeded the job completes with the aggregated
// findings and model_status, and coverage.Complete is false when any chunk
// failed. If no chunk reached the AI service at all (every call errored),
// analyzeChunked returns an error so the job fails or retries exactly as a
// single-pass job would, but the coverage computed so far is still returned
// in the outcome so it can be stored with the terminal result.
//
// A plan over maxChunkedReviewChunks should be impossible after admission;
// legacy persisted jobs can still carry one. The first
// maxChunkedReviewChunks chunks are then reviewed and the rest are
// synthesized as failed chunks, so coverage names them and Complete stays
// false instead of silently dropping them.
//
// cancelCheck, when non-nil, is consulted before every chunk dispatch: once
// it reports true (the claim was cancelled or superseded), undispatched
// chunks never start — they are recorded as failed chunks that were not
// dispatched — and a derived context cancels the in-flight chunk calls.
func (w *reviewWorker) analyzeChunked(ctx context.Context, job ReviewJob, cancelCheck func() bool) (analysisOutcome, error) {
	// Mask before planning: chunk budgets, spans, and the model's line
	// numbering all see the masked content, and masking preserves the
	// physical line structure, so line mapping is unaffected.
	job.Contents = maskedReviewContents(job.Contents)

	chunks := planJobChunks(job.Contents)
	total := len(chunks)
	reviewable := chunks
	if total > maxChunkedReviewChunks {
		reviewable = chunks[:maxChunkedReviewChunks]
	}
	aliasList := make([][]string, total)
	jobPaths := make(map[string]bool)
	for i := range chunks {
		for _, item := range chunks[i].Contents {
			jobPaths[item.Path] = true
		}
	}
	for i := range chunks {
		aliasList[i] = chunkSegmentAliases(chunks[i], i, jobPaths)
	}
	results := make([]chunkResult, total)
	executions := make([]chunkExecution, total)
	for i := len(reviewable); i < total; i++ {
		results[i] = chunkResult{Index: i, Spans: chunkSpansFor(chunks[i], aliasList[i]), Failed: true, Failure: "chunk plan exceeds the maximum chunk count; the chunk was not reviewed"}
	}

	// jobCtx cancels the in-flight chunk calls as soon as the claim stops
	// being active. Without a cancelCheck (direct analyze calls in tests)
	// the parent context governs the calls unchanged.
	jobCtx := ctx
	var jobCancel context.CancelFunc
	if cancelCheck != nil {
		jobCtx, jobCancel = context.WithCancel(ctx)
		defer jobCancel()
		stopWatching := make(chan struct{})
		defer close(stopWatching)
		go func() {
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopWatching:
					return
				case <-ticker.C:
					if cancelCheck() {
						jobCancel()
						return
					}
				}
			}
		}()
	}

	sem := make(chan struct{}, maxChunkedAnalyzeConcurrency)
	var wg sync.WaitGroup
	// stopDispatch records the cancellation the dispatch checks observed
	// and cancels the derived context immediately, so in-flight chunk
	// calls do not keep running until the watcher's next tick and a
	// cancellation observed between dispatches can never pass as a
	// successful completion at the end.
	stopDispatch := func() {
		if jobCancel != nil {
			jobCancel()
		}
	}
	for i := range reviewable {
		if cancelCheck != nil && cancelCheck() {
			stopDispatch()
			results[i] = chunkResult{Index: i, Spans: chunkSpansFor(reviewable[i], aliasList[i]), Failed: true, Failure: "chunk was not dispatched because the review was cancelled"}
			continue
		}
		wg.Add(1)
		go func(index int, chunk reviewChunk) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if cancelCheck != nil && cancelCheck() {
				stopDispatch()
				results[index] = chunkResult{Index: index, Spans: chunkSpansFor(chunk, aliasList[index]), Failed: true, Failure: "chunk was not dispatched because the review was cancelled"}
				return
			}
			results[index], executions[index] = w.analyzeChunk(jobCtx, job, chunk, index, aliasList[index])
			if w.onChunkClassified != nil {
				w.onChunkClassified(index, executions[index], results[index])
			}
		}(i, reviewable[i])
	}
	wg.Wait()

	findings, summary := aggregateChunkResults(results)
	origins := chunkAliasOrigins(chunks, aliasList)
	findings = rewriteAliasFindings(findings, origins)
	findings = dedupeRewrittenFindings(findings)
	coverage := chunkCoverageFromSummary(summary, results, origins)
	// Citation verification ran per chunk inside analyzeOnce, against that
	// chunk's dispatched contents; the job total sums the chunks whose
	// findings are actually used. (Duplicate findings removed by the
	// aggregator's dedupe were each verified before dedupe, so the counts
	// describe verification events, not the final deduplicated list.)
	citations := citationStats{}
	var chunkBugBanks []*BugBankMetadata
	var chunkBugBankEntries []bugbank.RetrievedEntry
	seenBugBankEntryID := make(map[string]struct{})
	for _, result := range results {
		if !result.Failed {
			citations.Verified += result.Citations.Verified
			citations.Dropped += result.Citations.Dropped
			if result.BugBank != nil {
				chunkBugBanks = append(chunkBugBanks, result.BugBank)
			}
			for _, entry := range result.BugBankEntries {
				if _, dup := seenBugBankEntryID[entry.ID]; dup {
					continue
				}
				seenBugBankEntryID[entry.ID] = struct{}{}
				chunkBugBankEntries = append(chunkBugBankEntries, entry)
			}
		}
	}
	bugBank := mergeBugBankMetadata(chunkBugBanks)

	if err := jobCtx.Err(); err != nil {
		// Cancellation must fail the job like a single-pass analyze
		// does, never complete it with findings from only the chunks
		// that finished; the partial coverage still names what
		// happened.
		return analysisOutcome{coverage: &coverage}, fmt.Errorf("chunked analyze canceled: %w", err)
	}
	if summary.ChunksReviewed > 0 {
		var detErr error
		findings, citations, detErr = applyDeterministicCSSFindings(jobCtx, findings, citations, job.Contents, maskedReviewContents(job.ContextFiles))
		if detErr != nil {
			if jobCtx.Err() != nil {
				return analysisOutcome{coverage: &coverage}, fmt.Errorf("chunked analyze canceled: %w", detErr)
			}
			return analysisOutcome{coverage: &coverage}, fmt.Errorf("deterministic CSS check failed: %w", detErr)
		}
	}
	findings = calibrateAndSortFindings(findings, job.Contents, chunkBugBankEntries)

	anyHTTP := false
	for _, execution := range executions {
		if execution.httpOK {
			anyHTTP = true
			break
		}
	}
	if !anyHTTP {
		message := "no chunk analyze call succeeded"
		for i := range results {
			if results[i].Failure != "" {
				message = fmt.Sprintf("all %d chunk analyze calls failed; first error: %s", total, results[i].Failure)
				break
			}
		}
		return analysisOutcome{coverage: &coverage}, errors.New(message)
	}
	model := aggregatedChunkModel(executions)
	return analysisOutcome{findings: findings, modelStatus: aggregatedChunkModelStatus(executions), model: model, coverage: &coverage, citations: citations, bugBank: bugBank}, nil
}

// analyzeChunk runs one chunk's analyze call and classifies the outcome as
// documented on analyzeChunked. Findings are remapped onto the chunk's alias
// paths before aggregation.
func (w *reviewWorker) analyzeChunk(ctx context.Context, parent ReviewJob, chunk reviewChunk, chunkIndex int, aliases []string) (chunkResult, chunkExecution) {
	result := chunkResult{Index: chunkIndex, Spans: chunkSpansFor(chunk, aliases)}
	execution := chunkExecution{}
	subJob := chunkSubJob(parent, chunk, chunkIndex, aliases)
	outcome, err := w.analyzeOnce(ctx, subJob)
	if err != nil {
		result.Failed = true
		result.Failure = err.Error()
		return result, execution
	}
	execution.httpOK = true
	execution.modelStatus = outcome.modelStatus
	execution.model = outcome.model
	if outcome.modelStatus != "reviewed" && outcome.modelStatus != "skipped" {
		result.Failed = true
		result.Failure = fmt.Sprintf("chunk model_status %q is neither reviewed nor skipped", outcome.modelStatus)
		return result, execution
	}
	// The chunk's findings survived citation verification inside analyzeOnce
	// (against the alias-path segment contents this call dispatched); keep
	// its counts so the job total reports the drops honestly. A chunk that
	// failed above discards its findings and its counts together.
	result.Citations = outcome.citations
	result.BugBank = cloneBugBankMetadata(outcome.bugBank)
	result.BugBankEntries = outcome.bugBankEntries
	result.Findings = remapChunkFindingsToAliases(outcome.findings, chunk, aliases)
	return result, execution
}

// applyDeterministicCSSFindings runs deterministic CSS/accessibility checks on
// the reviewed contents (with optional read-only context files), verifies every
// emitted finding through verifyFindingCitations, and merges non-duplicate
// findings into the review outcome.
func applyDeterministicCSSFindings(
	ctx context.Context,
	findings []ReviewFinding,
	citations citationStats,
	contents []ReviewContentItem,
	contextFiles []ReviewContentItem,
) ([]ReviewFinding, citationStats, error) {
	detRaw := runDeterministicCSSChecks(contents, contextFiles)
	if len(detRaw) == 0 {
		return findings, citations, nil
	}
	detVerified, detStats, err := verifyFindingCitations(ctx, detRaw, contents)
	if err != nil {
		return findings, citations, err
	}
	if len(detVerified) == 0 {
		return findings, citations, nil
	}
	before := len(findings)
	merged := mergeDeterministicFindings(findings, detVerified)
	added := len(merged) - before
	if added > 0 {
		citations.Verified += added
	}
	_ = detStats
	return merged, citations, nil
}

// analyze reviews one job. A single-pass job keeps one analyze call for the
// whole job and no chunk coverage, with the contents masked exactly like the
// chunked path (the Python redactor does not remove standalone PEM private
// keys, and the raised per-call caps route previously-chunked excerpts
// single-pass). An oversized job is split by planJobChunks and reviewed
// chunk by chunk.
func (w *reviewWorker) analyze(ctx context.Context, job ReviewJob) (analysisOutcome, error) {
	if isSinglePassContents(job.Contents) {
		job.Contents = maskedReviewContents(job.Contents)
		outcome, err := w.analyzeOnce(ctx, job)
		if err != nil {
			return outcome, err
		}
		if outcome.modelStatus == "reviewed" {
			outcome.findings, outcome.citations, err = applyDeterministicCSSFindings(
				ctx, outcome.findings, outcome.citations, job.Contents, maskedReviewContents(job.ContextFiles),
			)
			if err != nil {
				return analysisOutcome{}, err
			}
		}
		outcome.findings = calibrateAndSortFindings(outcome.findings, job.Contents, outcome.bugBankEntries)
		return outcome, nil
	}
	return w.analyzeChunked(ctx, job, nil)
}

// analyzeClaimed reviews one claimed job, tying dispatch to the claim's
// liveness: cancelOwned's state transition (or any generation change) stops
// further chunk dispatches and cancels the in-flight calls — for chunked and
// single-pass reviews alike, so a cancelled single-pass review cannot keep
// the sole worker busy until the AI service responds. The generation check
// before publishing results stays in finishClaimed.
func (w *reviewWorker) analyzeClaimed(ctx context.Context, claimed claimedJob) (analysisOutcome, error) {
	if isSinglePassContents(claimed.job.Contents) {
		job := claimed.job
		job.Contents = maskedReviewContents(job.Contents)
		cancelCheck := func() bool { return !w.orchestrator.claimActive(claimed.storageID, claimed.generation) }
		// Same watcher pattern as the chunked path: the derived context
		// aborts the in-flight analyze call; defer stop/close releases the
		// watcher so it never leaks.
		jobCtx, jobCancel := context.WithCancel(ctx)
		defer jobCancel()
		stopWatching := make(chan struct{})
		defer close(stopWatching)
		go func() {
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopWatching:
					return
				case <-ticker.C:
					if cancelCheck() {
						jobCancel()
						return
					}
				}
			}
		}()
		outcome, err := w.analyzeOnce(jobCtx, job)
		if ctxErr := jobCtx.Err(); ctxErr != nil && ctx.Err() == nil {
			// The claim died and aborted the call: report cancellation
			// like the chunked path does instead of a transport error
			// that would read as a provider failure.
			return analysisOutcome{}, fmt.Errorf("analyze canceled: %w", ctxErr)
		}
		if err == nil && outcome.modelStatus == "reviewed" {
			outcome.findings, outcome.citations, err = applyDeterministicCSSFindings(
				jobCtx, outcome.findings, outcome.citations, job.Contents, maskedReviewContents(job.ContextFiles),
			)
			if ctxErr := jobCtx.Err(); ctxErr != nil && ctx.Err() == nil {
				return analysisOutcome{}, fmt.Errorf("analyze canceled: %w", ctxErr)
			}
		}
		if err == nil {
			outcome.findings = calibrateAndSortFindings(outcome.findings, job.Contents, outcome.bugBankEntries)
		}
		return outcome, err
	}
	cancelCheck := func() bool { return !w.orchestrator.claimActive(claimed.storageID, claimed.generation) }
	return w.analyzeChunked(ctx, claimed.job, cancelCheck)
}

// trimWarningMessage is the shared truncation warning for open inputs that
// the chunked-cap trim helper had to shorten. It names both chunked limits.
func trimWarningMessage(source string) string {
	return fmt.Sprintf("%s exceeded the chunked review limit of %d characters or %d chunks; trailing content was truncated", source, maxChunkedReviewTotalContentChars, maxChunkedReviewChunks)
}

// distinctContentPaths counts the distinct non-empty content paths.
func distinctContentPaths(contents []ReviewContentItem) int {
	seen := make(map[string]bool, len(contents))
	for _, item := range contents {
		if item.Path != "" {
			seen[item.Path] = true
		}
	}
	return len(seen)
}
