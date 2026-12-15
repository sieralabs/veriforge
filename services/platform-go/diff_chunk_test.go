package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// countTestLines mirrors the chunker's line semantics: lines end after '\n'
// keeping the terminator, a trailing run without '\n' is a line, "" has 0
// lines.
func countTestLines(content string) int {
	if content == "" {
		return 0
	}
	n := strings.Count(content, "\n")
	if content[len(content)-1] != '\n' {
		n++
	}
	return n
}

// lineTestRange returns the 1-based inclusive [from, to] lines of content.
func lineTestRange(content string, from, to int) string {
	if to < from {
		return ""
	}
	start := 0
	for i := 1; i < from; i++ {
		start += strings.IndexByte(content[start:], '\n') + 1
	}
	end := start
	for i := from; i <= to; i++ {
		end += strings.IndexByte(content[end:], '\n') + 1
	}
	return content[start:end]
}

// primaryAfterOverlap returns the part of content that follows the first
// overlapLines lines, or "" when content has fewer lines than that.
func primaryAfterOverlap(content string, overlapLines int) string {
	idx := 0
	for i := 0; i < overlapLines; i++ {
		nl := strings.IndexByte(content[idx:], '\n')
		if nl < 0 {
			return ""
		}
		idx += nl + 1
	}
	return content[idx:]
}

// checkChunks asserts the core invariants of planReviewChunks output:
// sequential chunk indexes, item count and rune budgets per chunk and per
// item, parallel Contents/Spans with valid span ordering, and per file
// contiguous primary ranges covering lines 1..lineCount exactly once (with
// hard-split fragment repetition allowed) whose primary slices reconstruct
// the original content byte-for-byte, with overlap prefixes matching the
// preceding original lines and respecting the overlap rune cap.
func checkChunks(t *testing.T, name string, contents []ReviewContentItem, chunks []reviewChunk, perItemChars, totalChars, maxItems int) {
	t.Helper()
	if len(contents) == 0 || perItemChars <= 0 || totalChars <= 0 || maxItems <= 0 {
		if len(chunks) != 0 {
			t.Fatalf("%s: expected no chunks, got %d", name, len(chunks))
		}
		return
	}
	limit := perItemChars
	if totalChars < limit {
		limit = totalChars
	}
	for i, ch := range chunks {
		if ch.Index != i {
			t.Fatalf("%s: chunk %d has Index %d", name, i, ch.Index)
		}
		if len(ch.Contents) > maxItems {
			t.Fatalf("%s: chunk %d holds %d items, max %d", name, i, len(ch.Contents), maxItems)
		}
		if len(ch.Contents) != len(ch.Spans) {
			t.Fatalf("%s: chunk %d has %d contents but %d spans", name, i, len(ch.Contents), len(ch.Spans))
		}
		sum := 0
		for j := range ch.Contents {
			item := ch.Contents[j]
			span := ch.Spans[j]
			if span.Path != item.Path {
				t.Fatalf("%s: chunk %d item %d span path %q does not match content path %q", name, i, j, span.Path, item.Path)
			}
			rc := utf8.RuneCountInString(item.Content)
			if rc > perItemChars {
				t.Fatalf("%s: chunk %d item %d has %d runes, over per-item budget %d", name, i, j, rc, perItemChars)
			}
			if rc > limit {
				t.Fatalf("%s: chunk %d item %d has %d runes, over effective limit %d", name, i, j, rc, limit)
			}
			sum += rc
			if span.ContentStartLine > span.StartLine {
				t.Fatalf("%s: chunk %d item %d span ContentStartLine %d > StartLine %d", name, i, j, span.ContentStartLine, span.StartLine)
			}
			emptySpan := span.StartLine == 1 && span.EndLine == 0
			if !emptySpan && span.StartLine > span.EndLine {
				t.Fatalf("%s: chunk %d item %d span StartLine %d > EndLine %d", name, i, j, span.StartLine, span.EndLine)
			}
			if emptySpan && item.Content != "" {
				t.Fatalf("%s: chunk %d item %d empty-file span carries content", name, i, j)
			}
		}
		if sum > totalChars {
			t.Fatalf("%s: chunk %d rune sum %d exceeds total budget %d", name, i, sum, totalChars)
		}
	}

	originals := make(map[string]string)
	for _, it := range contents {
		if prev, ok := originals[it.Path]; ok && prev != it.Content {
			t.Fatalf("%s: helper assumes unique input paths, %q repeated", name, it.Path)
		}
		originals[it.Path] = it.Content
	}
	type coverage struct {
		lastEnd        int
		reconstruction strings.Builder
	}
	coverages := make(map[string]*coverage)
	for _, ch := range chunks {
		for j := range ch.Contents {
			span := ch.Spans[j]
			c, ok := coverages[span.Path]
			if !ok {
				c = &coverage{}
				coverages[span.Path] = c
			}
			content := ch.Contents[j].Content
			orig := originals[span.Path]
			lineCount := countTestLines(orig)
			if span.StartLine == 1 && span.EndLine == 0 {
				if lineCount != 0 || content != "" || c.lastEnd != 0 || span.ContentStartLine != 1 {
					t.Fatalf("%s: %s invalid empty-file span %+v", name, span.Path, span)
				}
				continue
			}
			if span.StartLine == c.lastEnd && c.lastEnd >= 1 {
				// Hard-split fragment continuation of the previous line.
				if span.ContentStartLine != span.StartLine || span.EndLine != span.StartLine {
					t.Fatalf("%s: %s repeated span %+v is not a hard-split fragment", name, span.Path, span)
				}
				c.reconstruction.WriteString(content)
				continue
			}
			if span.StartLine != c.lastEnd+1 {
				t.Fatalf("%s: %s non-contiguous primary range: span starts at %d, coverage reached %d", name, span.Path, span.StartLine, c.lastEnd)
			}
			overlap := span.StartLine - span.ContentStartLine
			if overlap < 0 || overlap > overlapMaxLines {
				t.Fatalf("%s: %s item has %d overlap lines", name, span.Path, overlap)
			}
			if overlap > 0 {
				want := lineTestRange(orig, span.ContentStartLine, span.StartLine-1)
				if !strings.HasPrefix(content, want) {
					t.Fatalf("%s: %s overlap prefix does not match original lines %d..%d", name, span.Path, span.ContentStartLine, span.StartLine-1)
				}
				if utf8.RuneCountInString(want) > limit/5 {
					t.Fatalf("%s: %s overlap of %d runes exceeds cap %d", name, span.Path, utf8.RuneCountInString(want), limit/5)
				}
			}
			primary := primaryAfterOverlap(content, overlap)
			if primary == "" {
				t.Fatalf("%s: %s item covering lines %d..%d has no primary content", name, span.Path, span.StartLine, span.EndLine)
			}
			if countTestLines(primary) != span.EndLine-span.StartLine+1 {
				t.Fatalf("%s: %s primary content has %d lines, span claims %d", name, span.Path, countTestLines(primary), span.EndLine-span.StartLine+1)
			}
			c.reconstruction.WriteString(primary)
			c.lastEnd = span.EndLine
		}
	}
	for path, c := range coverages {
		orig := originals[path]
		if c.lastEnd != countTestLines(orig) {
			t.Fatalf("%s: %s primary ranges cover lines 1..%d, want 1..%d", name, path, c.lastEnd, countTestLines(orig))
		}
		if c.reconstruction.String() != orig {
			t.Fatalf("%s: %s primary slices do not reconstruct the original content", name, path)
		}
	}
	for path := range originals {
		if _, ok := coverages[path]; !ok {
			t.Fatalf("%s: path %s is never covered", name, path)
		}
	}
}

// snapshotContents copies the input so tests can verify it is not mutated.
func snapshotContents(contents []ReviewContentItem) []ReviewContentItem {
	out := make([]ReviewContentItem, len(contents))
	copy(out, contents)
	return out
}

func TestPlanSmallInputFitsInOneChunk(t *testing.T) {
	input := []ReviewContentItem{
		{Path: "a.go", Content: "package main\n\nfunc main() {}\n"},
		{Path: "b.txt", Content: "hello"},
	}
	snapshot := snapshotContents(input)
	chunks := planReviewChunks(input, 50000, 100000, 20)
	if len(chunks) != 1 {
		t.Fatalf("small input: got %d chunks, want 1", len(chunks))
	}
	ch := chunks[0]
	if ch.Index != 0 || len(ch.Contents) != 2 {
		t.Fatalf("small input: unexpected chunk %+v", ch)
	}
	for i := range input {
		if ch.Contents[i] != input[i] {
			t.Fatalf("small input: item %d content changed: %q", i, ch.Contents[i].Content)
		}
		span := ch.Spans[i]
		if span.Path != input[i].Path || span.ContentStartLine != 1 || span.StartLine != 1 || span.EndLine != countTestLines(input[i].Content) {
			t.Fatalf("small input: item %d span %+v is not a whole-file span", i, span)
		}
	}
	if got := planReviewChunks(input, 50000, 100000, 20); !chunksEqual(got, chunks) {
		t.Fatalf("small input: repeated call is not deterministic")
	}
	checkChunks(t, "small", input, chunks, 50000, 100000, 20)
	for i := range input {
		if input[i] != snapshot[i] {
			t.Fatalf("small input: input slice was mutated at %d", i)
		}
	}
}

func chunksEqual(a, b []reviewChunk) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Index != b[i].Index || len(a[i].Contents) != len(b[i].Contents) {
			return false
		}
		for j := range a[i].Contents {
			if a[i].Contents[j] != b[i].Contents[j] || a[i].Spans[j] != b[i].Spans[j] {
				return false
			}
		}
	}
	return true
}

func TestPlanPackingByTotalChars(t *testing.T) {
	input := []ReviewContentItem{
		{Path: "f1.txt", Content: strings.Repeat("a", 10)},
		{Path: "f2.txt", Content: strings.Repeat("b", 10)},
		{Path: "f3.txt", Content: strings.Repeat("c", 10)},
	}
	chunks := planReviewChunks(input, 100, 25, 10)
	if len(chunks) != 2 {
		t.Fatalf("packing by totalChars: got %d chunks, want 2", len(chunks))
	}
	if len(chunks[0].Contents) != 2 || len(chunks[1].Contents) != 1 {
		t.Fatalf("packing by totalChars: item distribution %d/%d, want 2/1", len(chunks[0].Contents), len(chunks[1].Contents))
	}
	for i, want := range []string{"f1.txt", "f2.txt", "f3.txt"} {
		ch := chunks[0]
		if i == 2 {
			ch = chunks[1]
		}
		if ch.Contents[i%2].Path != want || ch.Contents[i%2].Content != input[i].Content {
			t.Fatalf("packing by totalChars: file %s not packed whole in order", want)
		}
		if ch.Spans[i%2].StartLine != 1 || ch.Spans[i%2].EndLine != 1 {
			t.Fatalf("packing by totalChars: file %s was split", want)
		}
	}
	checkChunks(t, "packing-total", input, chunks, 100, 25, 10)
}

func TestPlanPackingByMaxItems(t *testing.T) {
	input := []ReviewContentItem{
		{Path: "f1.txt", Content: strings.Repeat("a", 10)},
		{Path: "f2.txt", Content: strings.Repeat("b", 10)},
		{Path: "f3.txt", Content: strings.Repeat("c", 10)},
	}
	chunks := planReviewChunks(input, 100, 100, 2)
	if len(chunks) != 2 {
		t.Fatalf("packing by maxItems: got %d chunks, want 2", len(chunks))
	}
	if len(chunks[0].Contents) != 2 || len(chunks[1].Contents) != 1 {
		t.Fatalf("packing by maxItems: item distribution %d/%d, want 2/1", len(chunks[0].Contents), len(chunks[1].Contents))
	}
	if chunks[0].Contents[0].Path != "f1.txt" || chunks[0].Contents[1].Path != "f2.txt" || chunks[1].Contents[0].Path != "f3.txt" {
		t.Fatalf("packing by maxItems: order not preserved")
	}
	checkChunks(t, "packing-items", input, chunks, 100, 100, 2)
}

func TestPlanHugeFileSplit(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&b, "line %04d %s\n", i, strings.Repeat("x", 40))
	}
	content := b.String()
	if utf8.RuneCountInString(content) <= 100000 {
		t.Fatalf("huge file test content is only %d runes", utf8.RuneCountInString(content))
	}
	input := []ReviewContentItem{{Path: "big.txt", Content: content}}
	chunks := planReviewChunks(input, 50000, 100000, 20)
	if len(chunks) < 2 {
		t.Fatalf("huge file: got %d chunks, want a split", len(chunks))
	}
	checkChunks(t, "huge", input, chunks, 50000, 100000, 20)
	first := true
	for _, ch := range chunks {
		for j := range ch.Contents {
			span := ch.Spans[j]
			if first {
				if span.ContentStartLine != span.StartLine {
					t.Fatalf("huge file: first piece carries overlap: %+v", span)
				}
				first = false
				continue
			}
			if span.StartLine-span.ContentStartLine != overlapMaxLines {
				t.Fatalf("huge file: piece at %d has %d overlap lines, want %d", span.StartLine, span.StartLine-span.ContentStartLine, overlapMaxLines)
			}
			want := lineTestRange(content, span.ContentStartLine, span.StartLine-1)
			if !strings.HasPrefix(ch.Contents[j].Content, want) {
				t.Fatalf("huge file: piece at %d overlap does not match preceding original lines", span.StartLine)
			}
		}
	}
}

func TestPlanBoundaryPreferenceBlankLine(t *testing.T) {
	lines := make([]string, 15)
	for i := range lines {
		if i == 7 {
			lines[i] = "\n"
		} else {
			lines[i] = "0123456789\n"
		}
	}
	content := strings.Join(lines, "")
	input := []ReviewContentItem{{Path: "blank.go", Content: content}}
	chunks := planReviewChunks(input, 100, 1000, 20)
	checkChunks(t, "boundary-blank", input, chunks, 100, 1000, 20)
	span := chunks[0].Spans[0]
	if span.EndLine != 8 {
		t.Fatalf("boundary blank: first piece ends at line %d, want 8 (after the blank line)", span.EndLine)
	}
	if got := chunks[0].Contents[0].Content; got != lineTestRange(content, 1, 8) {
		t.Fatalf("boundary blank: first piece content does not end after the blank line")
	}
	if chunks[0].Spans[1].StartLine != 9 {
		t.Fatalf("boundary blank: second piece starts at line %d, want 9", chunks[0].Spans[1].StartLine)
	}
}

func TestPlanBoundaryPreferenceClosingBrace(t *testing.T) {
	lines := make([]string, 15)
	for i := range lines {
		if i == 7 {
			lines[i] = "}\n"
		} else {
			lines[i] = "0123456789\n"
		}
	}
	content := strings.Join(lines, "")
	input := []ReviewContentItem{{Path: "brace.go", Content: content}}
	chunks := planReviewChunks(input, 100, 1000, 20)
	checkChunks(t, "boundary-brace", input, chunks, 100, 1000, 20)
	span := chunks[0].Spans[0]
	if span.EndLine != 8 {
		t.Fatalf("boundary brace: first piece ends at line %d, want 8 (after the closing brace)", span.EndLine)
	}
	if !strings.HasSuffix(chunks[0].Contents[0].Content, "}\n") {
		t.Fatalf("boundary brace: first piece does not end after the closing brace")
	}
}

func TestPlanOverlongLineHardSplit(t *testing.T) {
	line := strings.Repeat("\u03b1", 12) + "\n" // 13 runes, 25 bytes
	content := line + "ok\n"
	input := []ReviewContentItem{{Path: "overlong.txt", Content: content}}
	chunks := planReviewChunks(input, 10, 100, 5)
	checkChunks(t, "overlong", input, chunks, 10, 100, 5)
	if len(chunks) != 1 {
		t.Fatalf("overlong: got %d chunks, want 1", len(chunks))
	}
	ch := chunks[0]
	if len(ch.Contents) != 3 {
		t.Fatalf("overlong: got %d items, want 3 fragments+line", len(ch.Contents))
	}
	if ch.Contents[0].Content+ch.Contents[1].Content != line {
		t.Fatalf("overlong: fragments do not concatenate to the original line")
	}
	for j := 0; j < 2; j++ {
		span := ch.Spans[j]
		if span.ContentStartLine != 1 || span.StartLine != 1 || span.EndLine != 1 {
			t.Fatalf("overlong: fragment %d span %+v, want line 1 repeated", j, span)
		}
		if rc := utf8.RuneCountInString(ch.Contents[j].Content); rc > 10 {
			t.Fatalf("overlong: fragment %d has %d runes, over limit 10", j, rc)
		}
		if !utf8.ValidString(ch.Contents[j].Content) {
			t.Fatalf("overlong: fragment %d is not valid UTF-8", j)
		}
	}
	if rc := utf8.RuneCountInString(ch.Contents[0].Content); rc != 10 {
		t.Fatalf("overlong: first fragment has %d runes, want a full fill of 10", rc)
	}
	span := ch.Spans[2]
	if span.ContentStartLine != 2 || span.StartLine != 2 || span.EndLine != 2 {
		t.Fatalf("overlong: following line span %+v, want a fresh piece at line 2", span)
	}
	if ch.Contents[2].Content != "ok\n" {
		t.Fatalf("overlong: following line piece is %q, want %q", ch.Contents[2].Content, "ok\n")
	}
}

func TestPlanEmptyInputs(t *testing.T) {
	if chunks := planReviewChunks(nil, 50000, 100000, 20); len(chunks) != 0 {
		t.Fatalf("nil input: got %d chunks, want 0", len(chunks))
	}
	if chunks := planReviewChunks([]ReviewContentItem{}, 50000, 100000, 20); len(chunks) != 0 {
		t.Fatalf("empty slice: got %d chunks, want 0", len(chunks))
	}
	input := []ReviewContentItem{{Path: "empty.txt", Content: ""}}
	chunks := planReviewChunks(input, 50000, 100000, 20)
	if len(chunks) != 1 || len(chunks[0].Contents) != 1 {
		t.Fatalf("empty file: got %+v, want one chunk with one segment", chunks)
	}
	if chunks[0].Contents[0].Content != "" {
		t.Fatalf("empty file: content %q, want empty", chunks[0].Contents[0].Content)
	}
	if span := chunks[0].Spans[0]; span.ContentStartLine != 1 || span.StartLine != 1 || span.EndLine != 0 {
		t.Fatalf("empty file: span %+v, want {1 1 0}", span)
	}
	checkChunks(t, "empty-file", input, chunks, 50000, 100000, 20)

	input = []ReviewContentItem{{Path: "nl.txt", Content: "\n"}}
	chunks = planReviewChunks(input, 50000, 100000, 20)
	if len(chunks) != 1 || chunks[0].Contents[0].Content != "\n" {
		t.Fatalf("newline-only file: got %+v, want one segment with \\n", chunks)
	}
	if span := chunks[0].Spans[0]; span.StartLine != 1 || span.EndLine != 1 {
		t.Fatalf("newline-only file: span %+v, want one empty line", span)
	}
	checkChunks(t, "newline-only", input, chunks, 50000, 100000, 20)
}

func TestPlanTotalCharsBelowPerItemChars(t *testing.T) {
	input := []ReviewContentItem{{Path: "small-budget.txt", Content: strings.Repeat("ab", 15) + "\n"}}
	chunks := planReviewChunks(input, 1000, 10, 5)
	if len(chunks) < 2 {
		t.Fatalf("totalChars below perItemChars: got %d chunks, want a split", len(chunks))
	}
	for _, ch := range chunks {
		for j := range ch.Contents {
			if rc := utf8.RuneCountInString(ch.Contents[j].Content); rc > 10 {
				t.Fatalf("totalChars below perItemChars: item has %d runes, over totalChars 10", rc)
			}
		}
	}
	checkChunks(t, "total-below-item", input, chunks, 1000, 10, 5)
}

func TestPlanSingleItemChunks(t *testing.T) {
	input := []ReviewContentItem{
		{Path: "f1.txt", Content: strings.Repeat("a", 10)},
		{Path: "f2.txt", Content: strings.Repeat("b", 10)},
	}
	chunks := planReviewChunks(input, 100, 100, 1)
	if len(chunks) != 2 {
		t.Fatalf("maxItems=1: got %d chunks, want 2", len(chunks))
	}
	for i, ch := range chunks {
		if len(ch.Contents) != 1 {
			t.Fatalf("maxItems=1: chunk %d holds %d items", i, len(ch.Contents))
		}
	}
	checkChunks(t, "max-items-1", input, chunks, 100, 100, 1)

	input = []ReviewContentItem{{Path: "split.txt", Content: strings.Repeat("abcde\n", 10)}}
	chunks = planReviewChunks(input, 10, 100, 1)
	checkChunks(t, "max-items-1-split", input, chunks, 10, 100, 1)
	if len(chunks) < 2 {
		t.Fatalf("maxItems=1 split: got %d chunks, want a split", len(chunks))
	}
	for _, ch := range chunks {
		if len(ch.Contents) != 1 {
			t.Fatalf("maxItems=1 split: chunk %d holds %d items", ch.Index, len(ch.Contents))
		}
	}
}

func TestPlanNonPositiveBudgets(t *testing.T) {
	input := []ReviewContentItem{{Path: "f.txt", Content: "content"}}
	for _, budgets := range [][3]int{{0, 100, 10}, {100, 0, 10}, {100, 100, 0}, {-1, 100, 10}, {100, -1, 10}, {100, 100, -1}} {
		if chunks := planReviewChunks(input, budgets[0], budgets[1], budgets[2]); len(chunks) != 0 {
			t.Fatalf("budgets %v: got %d chunks, want 0", budgets, len(chunks))
		}
	}
}

func TestPlanNoTrailingNewlineAndCRLFPreserved(t *testing.T) {
	content := "alpha\nbeta\ngamma"
	input := []ReviewContentItem{{Path: "plain.txt", Content: content}}
	chunks := planReviewChunks(input, 6, 10, 20)
	checkChunks(t, "no-trailing-newline", input, chunks, 6, 10, 20)
	if len(chunks) < 2 {
		t.Fatalf("no-trailing-newline: got %d chunks, want a split", len(chunks))
	}
	var sb strings.Builder
	for _, ch := range chunks {
		for j := range ch.Contents {
			span := ch.Spans[j]
			primary := primaryAfterOverlap(ch.Contents[j].Content, span.StartLine-span.ContentStartLine)
			sb.WriteString(primary)
		}
	}
	if sb.String() != content {
		t.Fatalf("no-trailing-newline: reconstruction %q, want %q", sb.String(), content)
	}

	content = "alpha\r\nbeta\r\ngamma\r\ndelta\r\n"
	input = []ReviewContentItem{{Path: "crlf.txt", Content: content}}
	chunks = planReviewChunks(input, 7, 14, 20)
	checkChunks(t, "crlf", input, chunks, 7, 14, 20)
	if len(chunks) < 2 {
		t.Fatalf("crlf: got %d chunks, want a split", len(chunks))
	}
	sb.Reset()
	for _, ch := range chunks {
		for j := range ch.Contents {
			span := ch.Spans[j]
			sb.WriteString(primaryAfterOverlap(ch.Contents[j].Content, span.StartLine-span.ContentStartLine))
		}
	}
	if sb.String() != content {
		t.Fatalf("crlf: reconstruction %q, want %q", sb.String(), content)
	}
	if !strings.Contains(chunks[0].Contents[0].Content, "\r\n") {
		t.Fatalf("crlf: chunk content lost CRLF terminators")
	}
}

func TestPlanDuplicatePathSegmentsInOneChunk(t *testing.T) {
	content := strings.Repeat("abcde\n", 20)
	input := []ReviewContentItem{{Path: "dup.txt", Content: content}}
	chunks := planReviewChunks(input, 50, 1000, 20)
	checkChunks(t, "duplicate-path", input, chunks, 50, 1000, 20)
	if len(chunks) != 1 {
		t.Fatalf("duplicate-path: got %d chunks, want 1", len(chunks))
	}
	ch := chunks[0]
	if len(ch.Contents) < 2 {
		t.Fatalf("duplicate-path: got %d segments, want several split pieces in one chunk", len(ch.Contents))
	}
	seen := map[string]int{}
	for j := range ch.Contents {
		if ch.Contents[j].Path != "dup.txt" {
			t.Fatalf("duplicate-path: unexpected path %q", ch.Contents[j].Path)
		}
		seen[fmt.Sprintf("%d-%d", ch.Spans[j].StartLine, ch.Spans[j].EndLine)]++
	}
	dupes := 0
	for _, count := range seen {
		if count > 1 {
			dupes += count - 1
		}
	}
	if dupes != 0 {
		t.Fatalf("duplicate-path: non-fragment spans repeat a primary range")
	}
}
