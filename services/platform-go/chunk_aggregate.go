package main

import (
	"sort"
	"strings"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// Chunk findings aggregation merges the per-chunk results of an automatic
// large-diff split into one finding list plus a coverage summary. Chunks are
// reviewed independently, so each chunk reports findings with line numbers
// relative to its own content, and neighboring chunks may share overlap or
// context lines. Aggregation therefore has to (1) translate chunk-content
// lines back to original file lines, (2) resolve which chunk owns each
// reported line, (3) dedupe identical findings, and (4) report how much of
// the diff was actually reviewed.
//
// Line remapping and the primary-range rule:
//
// chunkSpanRef maps chunk-content line 1 for a file to original line
// ContentStartLine, so a finding reported at chunk-content line L for that
// file maps to original line ContentStartLine+L-1. A finding is kept only
// when its remapped line falls inside the matched span's primary range
// Start..End inclusive: the chunk that owns a line as primary is responsible
// for reporting it, so anything the model found in overlap or context lines
// is reported once, by the owning chunk. This removes overlap duplicates by
// construction instead of by text comparison, and it works even when two
// chunks describe the same defect with different titles.
//
// LineMap, when non-nil, holds the exact prompt numbering of the segment:
// entry k is the 1-based physical (LF-counted) line, relative to the
// segment, whose first character carries splitlines line k+1. The Python
// adapter numbers the prompt with str.splitlines, which also breaks on \f,
// \v, \x1c-\x1e, \x85, U+2028 and U+2029, while the chunker counts only LF
// lines — without the map, model line numbers run ahead of the physical
// lines and the primary-range filter misplaces or drops findings. Spans
// built by chunkSpansFor always carry the map.
type chunkSpanRef struct {
	Path             string
	ContentStartLine int
	StartLine        int
	EndLine          int
	LineMap          []int
}

// Documented edge rules (both chosen to never silently lose a reviewer
// finding, which is the safer default for a review product: a misplaced
// finding can be re-triaged downstream, a dropped one is gone):
//
//   - Finding.Line <= 0 (no usable line): kept verbatim, bypassing both the
//     remap and the primary-range filter. There is no line to remap or
//     range-check, and a file-level observation without a line is still
//     worth surfacing.
//   - Finding.File matches no span in its own chunk: kept with its line
//     unchanged. The model sometimes attributes a finding to a file that
//     only appeared in the chunk as context; dropping such findings would
//     hide real issues from the reviewer.
//
// A chunk may list several spans for the same path; the first matching span
// in slice order wins. Spans with an empty path are skipped everywhere: they
// carry no file identity, so they neither match a finding's empty File in
// the remap (which would remap through zero-value garbage) nor inflate the
// coverage file counts.
//
// Dedupe: findings with the same File, same remapped Line, and same
// normalized Title are identical; only the first occurrence in input
// iteration order (chunk order, then finding order within a chunk, before
// any sorting) is kept. A title is normalized by splitting on whitespace
// runs, joining with single spaces (which also trims), and lower-casing, so
// titles differing only in case or spacing dedupe.
//
// Output ordering: findings are sorted by (File, Line, Title). Chunk order
// would leak the arbitrary chunking of the diff into the review output, so
// the deterministic file/line/title order is preferred.
//
// Empty and degenerate inputs never panic: aggregateChunkResults returns an
// empty non-nil findings slice and FailedChunks slice (they marshal as []
// rather than null in JSON, matching the []ReviewFinding{} convention used
// elsewhere in this service), and Complete is true whenever no chunk
// failed, including the vacuous empty-input case where nothing could have
// failed.

// chunkResult is the raw outcome of reviewing one chunk of a large diff.
// Index identifies the chunk within the split; Failed/Failure mark a chunk
// whose review failed, and Findings from a failed chunk are ignored.
// Citations is the deterministic citation-verification outcome of the
// chunk's analyze call; it is counted only for chunks whose findings are
// actually used (a failed chunk's findings and counts are discarded
// together).
type chunkResult struct {
	Index          int
	Spans          []chunkSpanRef
	Findings       []ReviewFinding
	Failed         bool
	Failure        string
	Citations      citationStats
	BugBank        *BugBankMetadata
	BugBankEntries []bugbank.RetrievedEntry
}

// chunkCoverageSummary reports how completely the chunks covered the diff.
type chunkCoverageSummary struct {
	ChunksTotal    int
	ChunksReviewed int
	ChunksFailed   int
	FilesTotal     int
	FilesReviewed  int
	FailedChunks   []int
	Complete       bool
}

// aggregateFindingKey identifies an aggregated finding for dedupe purposes.
type aggregateFindingKey struct {
	file  string
	line  int
	title string
}

// aggregateChunkResults merges chunk review results into deduplicated
// findings with original-file line numbers, plus a coverage summary. It
// never panics on nil or zero-value inputs.
func aggregateChunkResults(results []chunkResult) ([]ReviewFinding, chunkCoverageSummary) {
	findings := []ReviewFinding{}
	seen := make(map[aggregateFindingKey]struct{})
	filesTotal := make(map[string]struct{})
	filesReviewed := make(map[string]struct{})
	summary := chunkCoverageSummary{
		ChunksTotal:  len(results),
		FailedChunks: []int{},
	}

	for _, result := range results {
		for _, span := range result.Spans {
			if span.Path == "" {
				continue
			}
			filesTotal[span.Path] = struct{}{}
			if !result.Failed {
				filesReviewed[span.Path] = struct{}{}
			}
		}
		if result.Failed {
			summary.ChunksFailed++
			summary.FailedChunks = append(summary.FailedChunks, result.Index)
			continue
		}
		summary.ChunksReviewed++
		for _, finding := range result.Findings {
			kept, report := remapChunkFinding(finding, result.Spans)
			if !report {
				continue
			}
			key := aggregateFindingKey{
				file:  kept.File,
				line:  kept.Line,
				title: normalizeChunkTitle(kept.Title),
			}
			if _, duplicate := seen[key]; duplicate {
				continue
			}
			seen[key] = struct{}{}
			findings = append(findings, kept)
		}
	}

	sort.Ints(summary.FailedChunks)
	summary.FilesTotal = len(filesTotal)
	summary.FilesReviewed = len(filesReviewed)
	summary.Complete = summary.ChunksFailed == 0

	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Title < findings[j].Title
	})
	return findings, summary
}

// remapChunkFinding translates one finding's chunk-content line to an
// original file line and decides whether the finding survives the
// primary-range rule. The chunk-content line is a Python splitlines number
// (see chunkSpanRef.LineMap), so it is translated against the segment's
// line map before the range filter; without a map the old arithmetic
// applies. It reports false only for findings dropped because their
// remapped line lies outside every matched span's primary range; findings
// with no usable line and findings for unknown files are kept verbatim, as
// documented on aggregateChunkResults. A model line past the segment's
// physical lines (the phantom empty tail line _numbered appends when the
// segment ends with a separator) has no physical line: the finding is kept
// with its line marked unmappable instead of being dropped or misplaced.
func remapChunkFinding(finding ReviewFinding, spans []chunkSpanRef) (ReviewFinding, bool) {
	if finding.Line <= 0 {
		return finding, true
	}
	for _, span := range spans {
		if span.Path == "" || span.Path != finding.File {
			continue
		}
		remapped := finding
		if span.LineMap != nil {
			index := finding.Line - 1
			if index >= len(span.LineMap) {
				remapped.Line = 0
				remapped.lineUnmappable = true
				return remapped, true
			}
			remapped.Line = span.ContentStartLine + span.LineMap[index] - 1
		} else {
			remapped.Line = span.ContentStartLine + finding.Line - 1
		}
		if remapped.Line < span.StartLine || remapped.Line > span.EndLine {
			return ReviewFinding{}, false
		}
		return remapped, true
	}
	return finding, true
}

// normalizeChunkTitle normalizes a finding title for dedupe comparison:
// whitespace runs collapse to single spaces (which also trims the ends)
// and the result is lower-cased.
func normalizeChunkTitle(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), " "))
}
