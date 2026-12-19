package main

import (
	"fmt"
	"strings"
	"testing"
)

func diffForFiles(count int, line string) string {
	var b strings.Builder
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("f%02d.go", i)
		fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n@@ -0,0 +1 @@\n+%s\n", name, name, line)
	}
	return b.String()
}

func TestTruncationOverFileLimit(t *testing.T) {
	input, err := inputFromDiff(diffForFiles(60, "package main"), "review")
	if err != nil {
		t.Fatal(err)
	}
	tr := input.truncation
	if tr == nil || !tr.Truncated || !tr.Partial {
		t.Fatalf("over-file input not partial: %#v", tr)
	}
	if tr.FilesReceived != 60 || tr.FilesReviewed != 50 || tr.FilesDropped != 10 {
		t.Fatalf("file counts = received %d reviewed %d dropped %d; want 60/50/10", tr.FilesReceived, tr.FilesReviewed, tr.FilesDropped)
	}
	if len(tr.DroppedFiles) != 10 || tr.DroppedFiles[0] != "f50.go" || tr.DroppedFiles[9] != "f59.go" {
		t.Fatalf("dropped files = %#v; want f50.go..f59.go", tr.DroppedFiles)
	}
	if len(tr.Reasons) != 1 || tr.Reasons[0] != truncationReasonFileLimit {
		t.Fatalf("reasons = %#v; want [file_limit]", tr.Reasons)
	}
	if tr.Limits.MaxFiles != 50 || tr.Limits.MaxCharacters != 2000000 || tr.Limits.MaxChunks != 20 {
		t.Fatalf("limits = %#v; want 50/2000000/20", tr.Limits)
	}
	if !tr.ReceivedCountsAreLowerBounds {
		t.Fatal("unreconstructed dropped files must mark received counts as lower bounds")
	}
	if !strings.HasPrefix(tr.Summary, "Partial review:") || !strings.Contains(tr.Summary, "50 of 60 files") {
		t.Fatalf("summary does not state partial review with counts: %q", tr.Summary)
	}
	if len(input.warnings) == 0 || input.warnings[0] != tr.Summary {
		t.Fatalf("hard partial warning must lead warnings: %#v", input.warnings)
	}
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, ModelStatus: "reviewed"}, openRateStatus{})
	if response.Truncation == nil || !response.Truncation.Partial || response.Coverage == nil || response.Coverage.Complete {
		t.Fatalf("response must be partial with incomplete coverage: truncation=%#v coverage=%#v", response.Truncation, response.Coverage)
	}
}

func TestTruncationOverCharacterLimit(t *testing.T) {
	// Three files of ~900k characters each: the third is clipped to the
	// remaining 2,000,000-character budget.
	var b strings.Builder
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("big%d.go", i)
		fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n@@ -0,0 +1,10 @@\n", name, name)
		for j := 0; j < 10; j++ {
			b.WriteString("+" + strings.Repeat("x", 90000) + "\n")
		}
	}
	input, err := inputFromDiff(b.String(), "review")
	if err != nil {
		t.Fatal(err)
	}
	tr := input.truncation
	if tr == nil || !tr.Partial {
		t.Fatalf("over-character input not partial: %#v", tr)
	}
	found := false
	for _, reason := range tr.Reasons {
		if reason == truncationReasonCharacterLimit {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasons = %#v; want character_limit", tr.Reasons)
	}
	if tr.CharactersReceived <= 2000000 || tr.CharactersReviewed > 2000000 || tr.CharactersDropped != tr.CharactersReceived-tr.CharactersReviewed {
		t.Fatalf("character counts = received %d reviewed %d dropped %d", tr.CharactersReceived, tr.CharactersReviewed, tr.CharactersDropped)
	}
	if len(tr.PartialFiles) == 0 {
		t.Fatalf("clipped file must be named partial: %#v", tr)
	}
	if !strings.Contains(tr.Summary, "Partial review") {
		t.Fatalf("summary = %q", tr.Summary)
	}
}

func TestTruncationOverChunkLimit(t *testing.T) {
	// Fifty ~199k files plan 25 chunks before trimming; the admitted
	// input must report chunks received versus reviewed and stay partial.
	overPlan := make([]ReviewContentItem, 0, maxReviewContents)
	for i := 0; i < maxReviewContents; i++ {
		overPlan = append(overPlan, ReviewContentItem{Path: fmt.Sprintf("f%d.go", i), Content: strings.Repeat(strings.Repeat("x", 19900)+"\n", 10)})
	}
	tracker := newTruncationTracker()
	for _, item := range overPlan {
		tracker.receivedFile(len(item.Content))
	}
	tracker.notePreTrimContents(overPlan)
	trimmed, trimmedPaths, changed := trimContentsToChunkedCaps(overPlan)
	if !changed {
		t.Fatal("over-plan contents were not trimmed")
	}
	tracker.applyTrim(overPlan, trimmed, trimmedPaths)
	tr := tracker.finalize(trimmed, true)
	if tr.ChunksReceived <= maxChunkedReviewChunks {
		t.Fatalf("chunks received = %d; want > %d", tr.ChunksReceived, maxChunkedReviewChunks)
	}
	if tr.ChunksReviewed > maxChunkedReviewChunks || tr.ChunksDropped != tr.ChunksReceived-tr.ChunksReviewed || tr.ChunksDropped == 0 {
		t.Fatalf("chunk counts = received %d reviewed %d dropped %d", tr.ChunksReceived, tr.ChunksReviewed, tr.ChunksDropped)
	}
	if !tr.Partial || !strings.Contains(tr.Summary, "chunks") {
		t.Fatalf("over-chunk summary must state partial chunks: %q", tr.Summary)
	}

	// A trim that binds without character excess reports chunk_limit.
	small := []ReviewContentItem{{Path: "a.go", Content: "package a\n"}, {Path: "b.go", Content: "package b\n"}}
	unit := newTruncationTracker()
	unit.receivedFile(10)
	unit.receivedFile(10)
	if reason := unit.applyTrim(small, small[:1], map[string]bool{"b.go": true}); reason != truncationReasonChunkLimit {
		t.Fatalf("applyTrim reason = %q; want chunk_limit", reason)
	}
	unitTr := unit.finalize(small[:1], true)
	if unitTr.FilesDropped != 1 || len(unitTr.DroppedFiles) != 1 || unitTr.DroppedFiles[0] != "b.go" {
		t.Fatalf("unit truncation = %#v", unitTr)
	}
}

func TestTruncationUnderLimitNoWarning(t *testing.T) {
	input, err := inputFromDiff(diffForFiles(2, "package main"), "review")
	if err != nil {
		t.Fatal(err)
	}
	tr := input.truncation
	if tr == nil || tr.Truncated || tr.Partial {
		t.Fatalf("under-limit input marked truncated: %#v", tr)
	}
	if tr.FilesReceived != 2 || tr.FilesReviewed != 2 || tr.FilesDropped != 0 || len(tr.Reasons) != 0 || len(tr.DroppedFiles) != 0 {
		t.Fatalf("under-limit counts = %#v", tr)
	}
	if !strings.HasPrefix(tr.Summary, "Complete review input:") {
		t.Fatalf("summary = %q", tr.Summary)
	}
	for _, warning := range input.warnings {
		if strings.Contains(warning, "Partial review") || strings.Contains(warning, "truncated") {
			t.Fatalf("under-limit input carries a truncation warning: %q", warning)
		}
	}
	response := openResponseFor(input, ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, ModelStatus: "reviewed"}, openRateStatus{})
	if response.Truncated || response.Truncation == nil || response.Truncation.Partial {
		t.Fatalf("under-limit response = truncated %v truncation %#v", response.Truncated, response.Truncation)
	}
}

func TestTruncationLegacyAndValidation(t *testing.T) {
	contents := []ReviewContentItem{{Path: "a.go", Content: "package a\n"}}
	legacy := legacyTruncationFor(contents, true)
	if !legacy.Partial || len(legacy.Reasons) != 1 || legacy.Reasons[0] != truncationReasonUnknown || !legacy.ReceivedCountsAreLowerBounds {
		t.Fatalf("legacy truncation = %#v", legacy)
	}
	if err := validateOpenReviewTruncation(legacy); err != nil {
		t.Fatalf("valid truncation rejected: %v", err)
	}
	bad := *legacy
	bad.Reasons = []string{"bogus"}
	if err := validateOpenReviewTruncation(&bad); err == nil {
		t.Fatal("invalid reason accepted")
	}
	bad = *legacy
	bad.FilesReviewed = bad.FilesReceived + 1
	if err := validateOpenReviewTruncation(&bad); err == nil {
		t.Fatal("reviewed > received accepted")
	}
	bad = *legacy
	bad.DroppedFiles = []string{"../escape.go"}
	bad.FilesDropped = 1
	if err := validateOpenReviewTruncation(&bad); err == nil {
		t.Fatal("unsafe dropped path accepted")
	}
	bad = *legacy
	bad.Partial = false
	if err := validateOpenReviewTruncation(&bad); err == nil {
		t.Fatal("truncated/partial mismatch accepted")
	}
	bad = *legacy
	bad.Summary = ""
	if err := validateOpenReviewTruncation(&bad); err == nil {
		t.Fatal("empty summary accepted")
	}
	clone := cloneOpenReviewTruncation(completeTruncationFor(contents))
	if clone.Reasons == nil || clone.DroppedFiles == nil || clone.PartialFiles == nil {
		t.Fatal("clone turned empty lists into nil")
	}
}

func TestGitHubAppCommentHardTruncationWarning(t *testing.T) {
	input, err := inputFromDiff(diffForFiles(60, "package main"), "review")
	if err != nil {
		t.Fatal(err)
	}
	req := githubAppReviewRequest{FullName: "org/repo", PullRequest: 7, HeadSHA: strings.Repeat("a", 40)}
	result := ReviewResult{Status: StateCompleted, ModelStatus: "reviewed", Findings: []ReviewFinding{}}
	body := formatGitHubAppComment("<!-- marker -->", req, "open-0123456789abcdef01234567", result, input, "https://veriforge.sieralabs.com")
	if !strings.Contains(body, "Partial review — input truncated") {
		t.Fatalf("comment lacks hard partial warning:\n%s", body)
	}
	if !strings.Contains(body, "50 of 60 files") || !strings.Contains(body, "f50.go") {
		t.Fatalf("comment lacks counts/dropped names:\n%s", body)
	}
	if strings.Contains(body, "No issues found in the reviewed diff.") {
		t.Fatalf("partial comment claims a clean reviewed diff:\n%s", body)
	}
	if !strings.Contains(body, "not a clean verdict") {
		t.Fatalf("partial no-issues wording missing:\n%s", body)
	}
	// The hard warning leads, before the findings verdict.
	if strings.Index(body, "Partial review") > strings.Index(body, "No issues") {
		t.Fatalf("partial warning must precede the verdict:\n%s", body)
	}
}
