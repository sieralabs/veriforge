package main

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAggregateRemapsLinesThroughContentStart(t *testing.T) {
	results := []chunkResult{{
		Index: 0,
		Spans: []chunkSpanRef{{Path: "a.go", ContentStartLine: 100, StartLine: 100, EndLine: 110}},
		Findings: []ReviewFinding{
			{Severity: "high", File: "a.go", Line: 1, Title: "first content line"},
			{Severity: "high", File: "a.go", Line: 5, Title: "middle of primary range"},
		},
	}}
	findings, summary := aggregateChunkResults(results)
	if len(findings) != 2 {
		t.Fatalf("findings = %d, want 2", len(findings))
	}
	if findings[0].Line != 100 || findings[1].Line != 104 {
		t.Fatalf("remapped lines = %d, %d; want 100, 104", findings[0].Line, findings[1].Line)
	}
	if findings[0].Title != "first content line" || findings[0].Severity != "high" {
		t.Fatalf("non-line fields not preserved: %+v", findings[0])
	}
	if !summary.Complete || summary.ChunksReviewed != 1 || summary.FilesTotal != 1 || summary.FilesReviewed != 1 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestAggregateDropsOverlapAndKeepsOwningChunkFinding(t *testing.T) {
	// Two chunks share original lines 100-105 as context. Chunk 0 owns
	// 100-105, chunk 1 owns 106-120; both include the shared band as
	// content overlap. The same defect found in the overlap band must be
	// reported once, by the chunk that owns the line.
	results := []chunkResult{
		{
			Index:    0,
			Spans:    []chunkSpanRef{{Path: "a.go", ContentStartLine: 95, StartLine: 100, EndLine: 105}},
			Findings: []ReviewFinding{{File: "a.go", Line: 6, Title: "overflow in overlap band owned by chunk 0"}}, // original 100
		},
		{
			Index: 1,
			Spans: []chunkSpanRef{{Path: "a.go", ContentStartLine: 100, StartLine: 106, EndLine: 120}},
			Findings: []ReviewFinding{
				{File: "a.go", Line: 1, Title: "overlap finding outside primary range"}, // original 100, dropped
				{File: "a.go", Line: 6, Title: "owned finding at end of primary range"}, // original 105, dropped
				{File: "a.go", Line: 7, Title: "first line of chunk 1 primary range"},   // original 106, kept
				{File: "a.go", Line: 21, Title: "last content line of chunk 1"},         // original 120, kept
				{File: "a.go", Line: 22, Title: "past the end of chunk 1 content span"}, // original 121, dropped
			},
		},
	}
	findings, _ := aggregateChunkResults(results)
	wantTitles := []string{
		"overflow in overlap band owned by chunk 0",
		"first line of chunk 1 primary range",
		"last content line of chunk 1",
	}
	gotTitles := make([]string, 0, len(findings))
	for _, finding := range findings {
		gotTitles = append(gotTitles, finding.Title)
	}
	if len(findings) != len(wantTitles) {
		t.Fatalf("findings = %d (%v), want %d", len(findings), gotTitles, len(wantTitles))
	}
	for i, want := range wantTitles {
		if gotTitles[i] != want {
			t.Fatalf("finding[%d] = %q, want %q", i, gotTitles[i], want)
		}
	}
	if findings[0].Line != 100 || findings[1].Line != 106 || findings[2].Line != 120 {
		t.Fatalf("remapped lines = %d, %d, %d; want 100, 106, 120", findings[0].Line, findings[1].Line, findings[2].Line)
	}
}

func TestAggregateDedupesExactAndNormalizedDuplicates(t *testing.T) {
	// Chunk 1 deliberately declares a primary range overlapping chunk 0's
	// (imperfect tiling), so its duplicate findings remap into kept range
	// and actually reach the dedupe check instead of being dropped by the
	// primary-range rule first.
	results := []chunkResult{
		{
			Index: 0,
			Spans: []chunkSpanRef{{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 20}},
			Findings: []ReviewFinding{
				{File: "a.go", Line: 5, Title: "nil pointer dereference"},
				{File: "a.go", Line: 7, Title: "unchecked  ERROR   return"},
				{File: "a.go", Line: 12, Title: "same-chunk exact duplicate"},
				{File: "a.go", Line: 12, Title: "same-chunk exact duplicate"},
			},
		},
		{
			Index: 1,
			Spans: []chunkSpanRef{{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 40}},
			Findings: []ReviewFinding{
				// Exact duplicate of the chunk 0 finding.
				{File: "a.go", Line: 5, Title: "nil pointer dereference"},
				// Duplicate of the chunk 0 finding up to case and
				// whitespace, so it must dedupe too.
				{File: "a.go", Line: 7, Title: "Unchecked error return"},
				// Same title but a different line: not a duplicate.
				{File: "a.go", Line: 30, Title: "nil pointer dereference"},
			},
		},
	}
	findings, _ := aggregateChunkResults(results)
	if len(findings) != 4 {
		t.Fatalf("findings = %d, want 4 (duplicates and case/whitespace variant dropped)", len(findings))
	}
	// The kept copies are the first occurrences in input order, with
	// their original titles and fields preserved.
	if findings[0].Line != 5 || findings[0].Title != "nil pointer dereference" {
		t.Fatalf("first kept finding = %+v, want the chunk 0 copy at line 5", findings[0])
	}
	if findings[1].Line != 7 || findings[1].Title != "unchecked  ERROR   return" {
		t.Fatalf("second kept finding = %+v, want the chunk 0 copy with its original title", findings[1])
	}
	if findings[2].Line != 12 || findings[2].Title != "same-chunk exact duplicate" {
		t.Fatalf("third kept finding = %+v, want one copy of the same-chunk duplicate", findings[2])
	}
	if findings[3].Line != 30 || findings[3].Title != "nil pointer dereference" {
		t.Fatalf("fourth kept finding = %+v, want the different-line finding", findings[3])
	}
}

func TestAggregateHandlesFailedChunks(t *testing.T) {
	results := []chunkResult{
		{
			Index:    0,
			Spans:    []chunkSpanRef{{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 10}},
			Findings: []ReviewFinding{{File: "a.go", Line: 3, Title: "kept finding"}},
		},
		{
			Index:    5,
			Failed:   true,
			Failure:  "model timeout",
			Spans:    []chunkSpanRef{{Path: "b.go", ContentStartLine: 1, StartLine: 1, EndLine: 10}},
			Findings: []ReviewFinding{{File: "b.go", Line: 3, Title: "ignored finding from failed chunk"}},
		},
		{
			Index:    2,
			Failed:   true,
			Failure:  "reviewer error",
			Findings: nil,
			Spans:    nil,
		},
	}
	findings, summary := aggregateChunkResults(results)
	if len(findings) != 1 || findings[0].Title != "kept finding" {
		t.Fatalf("failed chunk findings not ignored: %+v", findings)
	}
	if summary.ChunksTotal != 3 || summary.ChunksFailed != 2 || summary.ChunksReviewed != 1 {
		t.Fatalf("unexpected chunk counts: %+v", summary)
	}
	if summary.Complete {
		t.Fatal("Complete = true, want false with failed chunks")
	}
	// Ascending by Index regardless of input order.
	if !reflect.DeepEqual(summary.FailedChunks, []int{2, 5}) {
		t.Fatalf("FailedChunks = %v, want [2 5]", summary.FailedChunks)
	}
	// b.go appears only in a failed chunk: counted as total, not reviewed.
	if summary.FilesTotal != 2 || summary.FilesReviewed != 1 {
		t.Fatalf("FilesTotal = %d, FilesReviewed = %d; want 2, 1", summary.FilesTotal, summary.FilesReviewed)
	}
}

func TestAggregateEmptyResults(t *testing.T) {
	for name, results := range map[string][]chunkResult{
		"nil":   nil,
		"empty": {},
	} {
		t.Run(name, func(t *testing.T) {
			findings, summary := aggregateChunkResults(results)
			if findings == nil || len(findings) != 0 {
				t.Fatalf("findings = %#v, want non-nil empty slice", findings)
			}
			want := chunkCoverageSummary{
				ChunksTotal:  0,
				FailedChunks: []int{},
				Complete:     true,
			}
			if !reflect.DeepEqual(summary, want) {
				t.Fatalf("summary = %+v, want %+v", summary, want)
			}
		})
	}
}

func TestAggregateKeepsUnknownFileFindingVerbatim(t *testing.T) {
	// The finding's file matches no span in its chunk: kept with its line
	// unchanged, per the documented rule.
	results := []chunkResult{{
		Index:    0,
		Spans:    []chunkSpanRef{{Path: "a.go", ContentStartLine: 10, StartLine: 10, EndLine: 20}},
		Findings: []ReviewFinding{{File: "context_only.go", Line: 3, Title: "issue in context-only file"}},
	}}
	findings, summary := aggregateChunkResults(results)
	if len(findings) != 1 || findings[0].File != "context_only.go" || findings[0].Line != 3 {
		t.Fatalf("unknown-file finding not kept verbatim: %+v", findings)
	}
	if summary.FilesReviewed != 1 || summary.FilesTotal != 1 {
		t.Fatalf("file counts = %d/%d, want 1/1 (context_only.go has no span)", summary.FilesReviewed, summary.FilesTotal)
	}
}

func TestAggregateKeepsNonPositiveLineFindingVerbatim(t *testing.T) {
	results := []chunkResult{{
		Index: 0,
		Spans: []chunkSpanRef{{Path: "a.go", ContentStartLine: 10, StartLine: 10, EndLine: 20}},
		Findings: []ReviewFinding{
			{File: "a.go", Line: 0, Title: "file-level observation"},
			{File: "a.go", Line: -2, Title: "negative line"},
		},
	}}
	findings, _ := aggregateChunkResults(results)
	// Output is sorted by line, so the -2 finding comes first.
	if len(findings) != 2 || findings[0].Line != -2 || findings[1].Line != 0 {
		t.Fatalf("non-positive-line findings not kept verbatim: %+v", findings)
	}
}

func TestAggregateSortsOutputDeterministically(t *testing.T) {
	results := []chunkResult{
		{
			Index:    0,
			Spans:    []chunkSpanRef{{Path: "z.go", ContentStartLine: 1, StartLine: 1, EndLine: 10}},
			Findings: []ReviewFinding{{File: "z.go", Line: 5, Title: "b title"}},
		},
		{
			Index:    1,
			Spans:    []chunkSpanRef{{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 10}},
			Findings: []ReviewFinding{{File: "a.go", Line: 9, Title: "same title"}},
		},
		{
			Index: 2,
			Spans: []chunkSpanRef{
				{Path: "a.go", ContentStartLine: 50, StartLine: 50, EndLine: 60},
				{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 10},
			},
			// Both findings match the first span (a.go, content starts
			// at 50), so they remap to original lines 52 and 51 and
			// sort by line under the same file and title.
			Findings: []ReviewFinding{
				{File: "a.go", Line: 3, Title: "same title"},
				{File: "a.go", Line: 2, Title: "same title"},
			},
		},
	}
	findings, _ := aggregateChunkResults(results)
	want := []struct {
		file  string
		line  int
		title string
	}{
		{"a.go", 9, "same title"},
		{"a.go", 51, "same title"},
		{"a.go", 52, "same title"},
		{"z.go", 5, "b title"},
	}
	if len(findings) != len(want) {
		t.Fatalf("findings = %d, want %d", len(findings), len(want))
	}
	for i, w := range want {
		if findings[i].File != w.file || findings[i].Line != w.line || findings[i].Title != w.title {
			t.Fatalf("finding[%d] = {%s %d %s}, want {%s %d %s}", i, findings[i].File, findings[i].Line, findings[i].Title, w.file, w.line, w.title)
		}
	}
}

func TestAggregateFirstMatchingSpanWinsForDuplicatePaths(t *testing.T) {
	// A chunk listing two spans for the same path resolves to the first
	// span in slice order; a finding outside that span's primary range is
	// dropped even though the second span would have covered it.
	results := []chunkResult{{
		Index: 0,
		Spans: []chunkSpanRef{
			{Path: "a.go", ContentStartLine: 1, StartLine: 1, EndLine: 10},
			{Path: "a.go", ContentStartLine: 11, StartLine: 11, EndLine: 20},
		},
		Findings: []ReviewFinding{
			{File: "a.go", Line: 5, Title: "inside first span"},
			{File: "a.go", Line: 15, Title: "only inside second span"},
		},
	}}
	findings, summary := aggregateChunkResults(results)
	if len(findings) != 1 || findings[0].Line != 5 || findings[0].Title != "inside first span" {
		t.Fatalf("first-span rule not applied: %+v", findings)
	}
	// Duplicate paths in one chunk still count as one file.
	if summary.FilesTotal != 1 || summary.FilesReviewed != 1 {
		t.Fatalf("file counts = %d/%d, want 1/1", summary.FilesTotal, summary.FilesReviewed)
	}
}

func TestAggregateToleratesNilSlicesAndZeroValueSpans(t *testing.T) {
	results := []chunkResult{
		{Index: 0},
		{Index: 1, Spans: []chunkSpanRef{{}}, Findings: []ReviewFinding{
			{Title: "pathless finding"},
			// A positive-line finding with an empty File must not match
			// the empty-path span and get remapped through its
			// zero-value numbers; it is kept verbatim.
			{File: "", Line: 3, Title: "pathless finding with a line"},
		}},
	}
	findings, summary := aggregateChunkResults(results)
	if len(findings) != 2 || findings[0].Title != "pathless finding" || findings[1].Line != 3 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
	// The zero-value span's empty path is not counted as a file.
	if summary.FilesTotal != 0 || summary.FilesReviewed != 0 {
		t.Fatalf("file counts = %d/%d, want 0/0", summary.FilesTotal, summary.FilesReviewed)
	}
	if !summary.Complete || summary.ChunksReviewed != 2 || summary.ChunksFailed != 0 || len(summary.FailedChunks) != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

// --- Regression: model line numbers survive Unicode separators ---

func TestPythonSplitLineMapMapsSeparatorsToPhysicalLines(t *testing.T) {
	// splitlines breaks on \f, \v, \x1c-\x1e, \x85, U+2028 and U+2029 in
	// addition to the LF lines the chunker counts. Every logical line maps
	// to the physical line holding its first character.
	got := pythonSplitLineMap("one\ntwo\u2028TWO\nthree\fTHREE\nfour")
	want := []int{1, 2, 2, 3, 3, 4}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("line map = %v; want %v", got, want)
	}
	// CRLF is one break; a trailing separator adds no line.
	if got := pythonSplitLineMap("a\r\nb\n"); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("CRLF map = %v; want [1 2]", got)
	}
	// A bare carriage return is a splitlines break but not a physical
	// line: both logical lines stay on the same physical line, so a
	// finding after the separator is not shifted off its chunk span.
	if got := pythonSplitLineMap("a\rb\n"); !reflect.DeepEqual(got, []int{1, 1}) {
		t.Fatalf("bare CR map = %v; want [1 1]", got)
	}
	if got := pythonSplitLineMap(""); len(got) != 0 {
		t.Fatalf("empty map = %v; want empty", got)
	}
}

func TestRemapUsesSegmentLineMapBeforeRangeFilter(t *testing.T) {
	// The segment holds one physical line whose content carries U+2028, so
	// the model's splitlines numbering runs one ahead of the physical
	// lines. A finding reported after the separator must map to the
	// physical line inside the primary range, and a finding on the last
	// logical line must not be dropped at the range boundary the way the
	// raw model line would be.
	content := "first\nsecond\u2028SECOND\nthird\nfourth\n"
	spans := []chunkSpanRef{{Path: "a.go", ContentStartLine: 4, StartLine: 4, EndLine: 7, LineMap: pythonSplitLineMap(content)}}
	// Model lines: 1 first, 2 second, 3 SECOND, 4 third, 5 fourth.
	findings := []ReviewFinding{
		{Severity: "low", File: "a.go", Line: 3, Title: "after the separator"},
		{Severity: "low", File: "a.go", Line: 5, Title: "last logical line"},
	}
	remapped := make([]ReviewFinding, 0, len(findings))
	for _, finding := range findings {
		got, report := remapChunkFinding(finding, spans)
		if !report {
			t.Fatalf("finding %+v was dropped at the range boundary", finding)
		}
		remapped = append(remapped, got)
	}
	if remapped[0].Line != 5 || remapped[1].Line != 7 {
		t.Fatalf("remapped lines = %d,%d; want 5,7 (physical lines of the segment)", remapped[0].Line, remapped[1].Line)
	}

	// A form feed shifts the numbering the same way.
	content = "alpha\nbeta\fBETA\ngamma\n"
	spans = []chunkSpanRef{{Path: "b.go", ContentStartLine: 2, StartLine: 2, EndLine: 4, LineMap: pythonSplitLineMap(content)}}
	got, report := remapChunkFinding(ReviewFinding{Severity: "low", File: "b.go", Line: 4, Title: "after form feed"}, spans)
	if !report || got.Line != 4 {
		t.Fatalf("form-feed finding = %+v report=%t; want line 4 kept", got, report)
	}

	// The phantom empty tail line _numbered appends when the segment ends
	// with a separator has no physical line: kept, marked unmappable.
	spans = []chunkSpanRef{{Path: "c.go", ContentStartLine: 1, StartLine: 1, EndLine: 2, LineMap: pythonSplitLineMap("a\nb\n")}}
	got, report = remapChunkFinding(ReviewFinding{Severity: "low", File: "c.go", Line: 3, Title: "phantom tail"}, spans)
	if !report || got.Line != 0 || !got.lineUnmappable {
		t.Fatalf("phantom-tail finding = %+v report=%t; want kept unmappable", got, report)
	}
}

func TestRemapHardSplitFragmentWithSeparatorKeepsFinding(t *testing.T) {
	// A 60,000-rune line hard-splits into two fragments of at most 50,000
	// runes. U+2028 sits inside the SECOND fragment, so the model numbers
	// its logical lines from 1 again; the old arithmetic placed the
	// finding one line past the fragment's primary range and dropped it.
	long := strings.Repeat("x", 54000) + "\u2028" + strings.Repeat("y", 5998) + "\n"
	if utf8.RuneCountInString(long) != 60000 {
		t.Fatalf("fixture line = %d runes; want 60000", utf8.RuneCountInString(long))
	}
	chunks := planReviewChunks([]ReviewContentItem{{Path: "long.txt", Content: long}}, 50000, 100000, 20)
	if len(chunks) != 1 || len(chunks[0].Spans) != 2 || chunks[0].Spans[1].StartLine != 1 || chunks[0].Spans[1].EndLine != 1 {
		t.Fatalf("fixture chunks = %#v; want one chunk holding two hard-split fragments of line 1", len(chunks))
	}
	spans := chunkSpansFor(chunks[0], chunkSegmentAliases(chunks[0], 0, map[string]bool{"long.txt": true}))
	// The second logical line of the second fragment is the y-tail. The
	// finding goes through the real pipeline: remap, aggregate, and the
	// alias-to-original rewrite.
	finding := ReviewFinding{Severity: "low", File: spans[1].Path, Line: 2, Title: "tail of the long line"}
	results := []chunkResult{{Index: 0, Spans: spans, Findings: []ReviewFinding{finding}}}
	aggregated, _ := aggregateChunkResults(results)
	aggregated = rewriteAliasFindings(aggregated, map[string]string{spans[1].Path: "long.txt"})
	if len(aggregated) != 1 {
		t.Fatalf("findings = %#v; want the hard-split finding kept", aggregated)
	}
	got := aggregated[0]
	if got.File != "long.txt" || got.Line != 1 {
		t.Fatalf("finding = %+v; want long.txt line 1", got)
	}
}
