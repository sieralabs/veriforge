package main

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// overlapMaxLines is the maximum number of preceding lines carried as leading
// overlap context by each split piece after the first piece of a file.
const overlapMaxLines = 20

// chunkSpan describes where one content item of a chunk came from in the
// original file.
type chunkSpan struct {
	Path string
	// ContentStartLine is the original 1-based line number of the first line
	// included in Content (StartLine itself when the item has no overlap).
	ContentStartLine int
	// StartLine and EndLine are the original 1-based primary range covered by
	// the item, excluding overlap context. For an empty file StartLine is 1
	// and EndLine is 0. For a fragment of a hard-split overlong line all
	// three fields equal that line's number.
	StartLine int
	EndLine   int
}

// reviewChunk is one independently analyzable batch of review content.
type reviewChunk struct {
	Index    int
	Contents []ReviewContentItem
	Spans    []chunkSpan
}

// planReviewChunks splits review file contents into reviewChunk values whose
// items fit the model input budgets. It returns a single chunk when
// everything fits and otherwise packs and splits files deterministically.
//
// Budgets are counted in runes, not bytes. The effective per-segment limit is
// min(perItemChars, totalChars): every item in every chunk is at most
// perItemChars runes, the sum of item rune counts in a chunk is at most
// totalChars, and a chunk holds at most maxItems items. All splitting slices
// the original strings at rune boundaries, so item bytes are preserved
// exactly (invalid UTF-8 is never rewritten).
//
// Whole files are packed first: a file that fits whole in an empty chunk
// (its rune count is within the effective limit) is never split; if it does
// not fit the current chunk's remaining budget or item count, it moves whole
// to the next chunk. Input order is preserved throughout: segments are
// packed next-fit in input order with no reordering and no map iteration.
//
// A file larger than the effective limit is split at line boundaries, never
// mid-line (one exception below). Lines end after '\n', keeping the
// terminator, so joining lines reproduces the file byte-for-byte; CRLF
// content is preserved. When a piece cannot take the rest of the file, the
// split prefers ending after a blank line (trimmed empty) or a closing-brace
// line (trimmed line starts with '}') near the limit over a hard fill to the
// limit: the latest such candidate end line whose primary rune count is at
// least 3/4 of the maximum-fill primary rune count is used, and if none
// qualifies the piece fills to the maximum. If the maximum-fill end line is
// itself blank or a closing-brace line, it is kept.
//
// Every split piece after the first piece of a file carries up to
// overlapMaxLines preceding lines as leading overlap context. Overlap is
// part of Content, counted against the budgets, capped at 1/5 of the
// effective limit in runes (earliest overlap lines dropped first, nearest
// kept), and further dropped as needed so at least the first primary line
// fits. ContentStartLine is the original 1-based line number of the first
// Content line; StartLine and EndLine are the 1-based primary range,
// excluding overlap. Line mapping: with this leading-only overlap, a finding
// reported on 0-based content line i of an item maps to original line
// ContentStartLine+i, and it belongs to this chunk only if that line lies
// within [StartLine, EndLine]. Findings on overlap lines are also reported
// by the earlier chunk that owns those lines as primary lines, so consumers
// must deduplicate by (path, original line) and attribute each finding to
// the single chunk whose primary range contains it.
//
// A single line longer than the effective limit is hard-split into
// rune-boundary fragments of at most the effective limit, each filled to the
// limit except the last. Fragments carry no overlap, each fragment span has
// ContentStartLine = StartLine = EndLine = that line's number, and
// concatenating the fragments reproduces the line exactly, including its
// terminator if present. This hard-split line is the only line whose primary
// range repeats across spans, at fragment granularity. The line following an
// overlong line starts a fresh piece: the overlong line falls out of that
// piece's overlap because it exceeds the overlap cap.
//
// Spans[i] describes Contents[i]; the two slices are parallel and in the
// same order. Segments of the same path may appear more than once in one
// chunk when several split pieces fit that chunk together; the spans
// disambiguate them by their primary ranges.
//
// Primary ranges cover every line of every file exactly once (the hard-split
// fragment repetition above excepted): for each file they are contiguous,
// non-overlapping and in order, from line 1 to the last line. An empty file
// yields one segment with empty content and span ContentStartLine=1,
// StartLine=1, EndLine=0.
//
// Empty input returns no chunks. Non-positive perItemChars, totalChars or
// maxItems returns no chunks, because no valid chunk exists for such
// budgets. The input slice is never mutated. The function is pure and
// deterministic.
func planReviewChunks(contents []ReviewContentItem, perItemChars, totalChars, maxItems int) []reviewChunk {
	if len(contents) == 0 || perItemChars <= 0 || totalChars <= 0 || maxItems <= 0 {
		return nil
	}
	limit := perItemChars
	if totalChars < limit {
		limit = totalChars
	}
	b := &chunkBuilder{totalChars: totalChars, maxItems: maxItems}
	for i := range contents {
		chunkItem(b, contents[i].Path, contents[i].Content, limit)
	}
	return b.chunks
}

// lineTable precomputes the line structure of a file so each split decision
// costs O(log n) instead of rescanning the content.
type lineTable struct {
	starts []int // byte offset of the first byte of line i
	ends   []int // byte offset just past line i, including its '\n'
	runes  []int // rune count of line i
	prefix []int // prefix[i] is the total rune count of lines [0, i)
}

// newLineTable splits content into lines that end after '\n', keeping the
// terminator in the line. A trailing run without '\n' forms the last line,
// so "" has 0 lines, "\n" has 1 empty line and "a\n\n" has 2 lines.
func newLineTable(content string) *lineTable {
	n := strings.Count(content, "\n")
	if content != "" && content[len(content)-1] != '\n' {
		n++
	}
	lt := &lineTable{
		starts: make([]int, n),
		ends:   make([]int, n),
		runes:  make([]int, n),
		prefix: make([]int, n+1),
	}
	idx := 0
	start := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			lt.starts[idx] = start
			lt.ends[idx] = i + 1
			idx++
			start = i + 1
		}
	}
	if start < len(content) {
		lt.starts[idx] = start
		lt.ends[idx] = len(content)
	}
	for i := 0; i < n; i++ {
		lt.runes[i] = utf8.RuneCountInString(content[lt.starts[i]:lt.ends[i]])
		lt.prefix[i+1] = lt.prefix[i] + lt.runes[i]
	}
	return lt
}

func (lt *lineTable) runesBetween(from, to int) int {
	return lt.prefix[to+1] - lt.prefix[from]
}

// chunkBuilder accumulates chunks, closing the current chunk whenever the
// next segment would exceed the total rune budget or the item count budget.
type chunkBuilder struct {
	chunks     []reviewChunk
	curRunes   int
	totalChars int
	maxItems   int
}

// add appends one segment, moving it to a fresh chunk when it does not fit
// the current chunk. Callers must keep the segment within the per-item
// budget; add enforces the chunk-level budgets.
func (b *chunkBuilder) add(path, content string, span chunkSpan) {
	cur := b.current()
	if cur != nil && (b.curRunes+utf8.RuneCountInString(content) > b.totalChars || len(cur.Contents) >= b.maxItems) {
		b.curRunes = 0
		cur = nil
	}
	if cur == nil {
		b.chunks = append(b.chunks, reviewChunk{Index: len(b.chunks)})
		cur = &b.chunks[len(b.chunks)-1]
	}
	cur.Contents = append(cur.Contents, ReviewContentItem{Path: path, Content: content})
	cur.Spans = append(cur.Spans, span)
	b.curRunes += utf8.RuneCountInString(content)
}

func (b *chunkBuilder) current() *reviewChunk {
	if len(b.chunks) == 0 {
		return nil
	}
	return &b.chunks[len(b.chunks)-1]
}

// chunkItem adds one file, packing it whole when it fits the effective limit
// and otherwise splitting it into line-boundary segments.
func chunkItem(b *chunkBuilder, path, content string, limit int) {
	if utf8.RuneCountInString(content) <= limit {
		b.add(path, content, chunkSpan{
			Path:             path,
			ContentStartLine: 1,
			StartLine:        1,
			EndLine:          countLines(content),
		})
		return
	}
	lt := newLineTable(content)
	n := len(lt.starts)
	overlapCap := limit / 5
	pos := 0
	for pos < n {
		if lt.runes[pos] > limit {
			pos = hardSplitLine(b, path, content, lt, pos, limit)
			continue
		}
		// Leading overlap: up to overlapMaxLines preceding lines, capped in
		// runes (earliest dropped first), then dropped further until the
		// first primary line fits the limit alongside the overlap.
		ovl := pos - overlapMaxLines
		if ovl < 0 {
			ovl = 0
		}
		for ovl < pos && lt.runesBetween(ovl, pos-1) > overlapCap {
			ovl++
		}
		for ovl < pos && lt.runesBetween(ovl, pos-1)+lt.runes[pos] > limit {
			ovl++
		}
		primaryBudget := limit - lt.runesBetween(ovl, pos-1)
		maxEnd := maxFillEnd(lt, pos, primaryBudget)
		end := maxEnd
		if maxEnd < n-1 {
			// Prefer ending after a blank or closing-brace line near the
			// limit: scan back from the maximum-fill end while candidates
			// can still reach 3/4 of the maximum-fill primary rune count.
			maxCount := lt.runesBetween(pos, maxEnd)
			for e := maxEnd; e >= pos; e-- {
				if 4*lt.runesBetween(pos, e) < 3*maxCount {
					break
				}
				if isBoundaryLine(content[lt.starts[e]:lt.ends[e]]) {
					end = e
					break
				}
			}
		}
		b.add(path, content[lt.starts[ovl]:lt.ends[end]], chunkSpan{
			Path:             path,
			ContentStartLine: ovl + 1,
			StartLine:        pos + 1,
			EndLine:          end + 1,
		})
		pos = end + 1
	}
}

// maxFillEnd returns the largest end line (inclusive, 0-based) such that the
// primary rune count of lines [pos, end] is at most budget. The caller
// guarantees line pos alone fits the budget, so the result is at least pos.
func maxFillEnd(lt *lineTable, pos, budget int) int {
	target := lt.prefix[pos] + budget
	j := sort.Search(len(lt.prefix), func(i int) bool { return lt.prefix[i] > target })
	return j - 2
}

// hardSplitLine cuts the overlong line at pos into rune-boundary fragments
// of at most limit runes, filling each fragment to the limit except the
// last, and returns the next line's index. Fragments carry no overlap and
// all report the line's own number as their primary range.
func hardSplitLine(b *chunkBuilder, path, content string, lt *lineTable, pos, limit int) int {
	start, end := lt.starts[pos], lt.ends[pos]
	lineNum := pos + 1
	for off := start; off < end; {
		idx := off
		for runes := 0; idx < end && runes < limit; runes++ {
			_, sz := utf8.DecodeRuneInString(content[idx:])
			idx += sz
		}
		b.add(path, content[off:idx], chunkSpan{
			Path:             path,
			ContentStartLine: lineNum,
			StartLine:        lineNum,
			EndLine:          lineNum,
		})
		off = idx
	}
	return pos + 1
}

// isBoundaryLine reports whether a line is a preferred split boundary: blank
// after trimming, or a closing brace after trimming.
func isBoundaryLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed == "" || strings.HasPrefix(trimmed, "}")
}

// countLines counts lines under the chunker's line semantics: lines end
// after '\n', a trailing run without '\n' is a line, "" has 0 lines.
func countLines(content string) int {
	if content == "" {
		return 0
	}
	n := strings.Count(content, "\n")
	if content[len(content)-1] != '\n' {
		n++
	}
	return n
}
