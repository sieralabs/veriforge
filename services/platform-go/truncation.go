package main

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Explicit truncation metadata. A review input that exceeds the review
// limits (50 files, 2,000,000 characters, 20 chunks) is trimmed from the
// tail at admission; that trim must never be silent or vague. Every open
// review response and every job result carries this object so clients can
// tell exactly what was received, what was reviewed, what was dropped, and
// why. When Truncated is true the review is partial: findings cover only
// the reviewed portion, and an empty finding list is not proof that the
// dropped portion is clean.

const (
	truncationReasonFileLimit           = "file_limit"
	truncationReasonCharacterLimit      = "character_limit"
	truncationReasonChunkLimit          = "chunk_limit"
	truncationReasonReconstructionLimit = "reconstruction_limit"
	truncationReasonContentUnavailable  = "content_unavailable"
	// truncationReasonUnknown marks a legacy job recorded before explicit
	// truncation metadata existed: the input was truncated, but the exact
	// reason and dropped counts were not stored.
	truncationReasonUnknown = "unknown"
)

// maxTruncationListedFiles bounds the dropped/partial file name lists in
// responses, job metadata, and recordings. The counts stay exact; names
// past the cap are reported through the *_omitted counters.
const maxTruncationListedFiles = 50

type openReviewTruncationLimits struct {
	MaxFiles      int `json:"max_files"`
	MaxCharacters int `json:"max_characters"`
	MaxChunks     int `json:"max_chunks"`
}

func reviewTruncationLimits() openReviewTruncationLimits {
	return openReviewTruncationLimits{
		MaxFiles:      maxReviewContents,
		MaxCharacters: maxChunkedReviewTotalContentChars,
		MaxChunks:     maxChunkedReviewChunks,
	}
}

type openReviewTruncation struct {
	Truncated bool                       `json:"truncated"`
	Partial   bool                       `json:"partial"`
	Reasons   []string                   `json:"reasons"`
	Limits    openReviewTruncationLimits `json:"limits"`
	// FilesReceived counts reviewable files in the submitted pull request
	// or diff (deleted, binary, and invalid-path files are not reviewable
	// and are not counted). FilesReviewed counts files admitted into the
	// review input; FilesDropped counts received files that were not
	// admitted at all. A file admitted with clipped content counts as
	// reviewed and is named in PartialFiles.
	FilesReceived       int      `json:"files_received"`
	FilesReviewed       int      `json:"files_reviewed"`
	FilesDropped        int      `json:"files_dropped"`
	DroppedFiles        []string `json:"dropped_files"`
	DroppedFilesOmitted int      `json:"dropped_files_omitted"`
	PartialFiles        []string `json:"partial_files"`
	PartialFilesOmitted int      `json:"partial_files_omitted"`
	// CharactersReceived counts characters of reviewable file content or
	// diff excerpts examined before the limits were applied;
	// CharactersReviewed counts characters admitted into the review input.
	CharactersReceived int `json:"characters_received"`
	CharactersReviewed int `json:"characters_reviewed"`
	CharactersDropped  int `json:"characters_dropped"`
	// ChunksReceived counts chunks the received input would need;
	// ChunksReviewed counts chunks the admitted input splits into.
	ChunksReceived int `json:"chunks_received"`
	ChunksReviewed int `json:"chunks_reviewed"`
	ChunksDropped  int `json:"chunks_dropped"`
	// ReceivedCountsAreLowerBounds is true when some received files were
	// never fetched or reconstructed (for example past the file limit on
	// the pull-request path), so the character and chunk received counts
	// are lower bounds. FilesReceived stays exact.
	ReceivedCountsAreLowerBounds bool `json:"received_counts_are_lower_bounds"`
	// Summary is the plain-language verdict clients must surface: a
	// partial review says so, with the numbers, in one sentence.
	Summary string `json:"summary"`
}

func cloneOpenReviewTruncation(in *openReviewTruncation) *openReviewTruncation {
	if in == nil {
		return nil
	}
	out := *in
	// Empty lists stay non-nil: the schemas require arrays, so a clone
	// must never turn [] into a nil that marshals as null.
	out.Reasons = append([]string{}, in.Reasons...)
	out.DroppedFiles = append([]string{}, in.DroppedFiles...)
	out.PartialFiles = append([]string{}, in.PartialFiles...)
	return &out
}

// truncationTracker accumulates received/dropped/partial accounting while
// an input is prepared, then finalizes against the admitted contents.
type truncationTracker struct {
	reasons            []string
	reasonSet          map[string]bool
	filesReceived      int
	charactersReceived int
	lowerBounds        bool
	dropped            []string
	droppedSet         map[string]bool
	partial            []string
	partialSet         map[string]bool
	chunksReceived     int
}

func newTruncationTracker() *truncationTracker {
	return &truncationTracker{
		reasonSet:  make(map[string]bool),
		droppedSet: make(map[string]bool),
		partialSet: make(map[string]bool),
	}
}

func (t *truncationTracker) addReason(reason string) {
	if reason == "" || t.reasonSet[reason] {
		return
	}
	t.reasonSet[reason] = true
	t.reasons = append(t.reasons, reason)
}

// receivedFile records one reviewable received file and the characters
// examined for it before limits. A negative character count means the
// content was never examined, so received counts become lower bounds.
func (t *truncationTracker) receivedFile(characters int) {
	t.filesReceived++
	if characters < 0 {
		t.lowerBounds = true
		return
	}
	t.charactersReceived += characters
}

func (t *truncationTracker) dropFile(path, reason string) {
	t.addReason(reason)
	if path == "" || t.droppedSet[path] {
		return
	}
	t.droppedSet[path] = true
	t.dropped = append(t.dropped, path)
}

func (t *truncationTracker) partialFile(path, reason string) {
	t.addReason(reason)
	if path == "" || t.partialSet[path] {
		return
	}
	t.partialSet[path] = true
	t.partial = append(t.partial, path)
}

// notePreTrimContents records the chunk plan of the contents before the
// chunked-caps trim, so an over-chunk input reports how many chunks it
// would have needed. The plan runs on the masked contents the worker
// dispatches, matching admission.
func (t *truncationTracker) notePreTrimContents(contents []ReviewContentItem) {
	if isSinglePassContents(contents) {
		// One chunk by definition; finalize derives it without masking
		// or planning, which keeps per-poll result rendering cheap.
		return
	}
	chunks := len(planJobChunks(maskedReviewContents(contents)))
	if chunks > t.chunksReceived {
		t.chunksReceived = chunks
	}
}

// applyTrim folds the chunked-caps trim outcome into the accounting:
// pre-trim files missing from the admitted contents were dropped, and
// trimmed files that remain were partially reviewed.
func (t *truncationTracker) applyTrim(preTrim, admitted []ReviewContentItem, trimmedPaths map[string]bool) string {
	if len(trimmedPaths) == 0 {
		return ""
	}
	admittedPaths := make(map[string]bool, len(admitted))
	for _, item := range admitted {
		admittedPaths[item.Path] = true
	}
	// The binding limit is the character cap when the pre-trim total (raw
	// or masked, whichever the worker would dispatch) exceeds it;
	// otherwise the chunk-plan cap bound the trim.
	reason := truncationReasonChunkLimit
	for _, contents := range [][]ReviewContentItem{preTrim, maskedReviewContents(preTrim)} {
		total := 0
		for _, item := range contents {
			total += utf8.RuneCountInString(item.Content)
		}
		if total > maxChunkedReviewTotalContentChars {
			reason = truncationReasonCharacterLimit
		}
	}
	for _, item := range preTrim {
		if !trimmedPaths[item.Path] {
			continue
		}
		if admittedPaths[item.Path] {
			t.partialFile(item.Path, reason)
		} else {
			t.dropFile(item.Path, reason)
		}
	}
	return reason
}

// finalize builds the response metadata from the tracker and the admitted
// contents. truncated is the admission verdict; a tracker that recorded
// drops or partial files always finalizes as truncated even if a caller
// forgot to set the flag.
func (t *truncationTracker) finalize(admitted []ReviewContentItem, truncated bool) *openReviewTruncation {
	filesReviewed := len(admitted)
	charactersReviewed := 0
	admittedPaths := make(map[string]bool, len(admitted))
	for _, item := range admitted {
		charactersReviewed += utf8.RuneCountInString(item.Content)
		admittedPaths[item.Path] = true
	}
	chunksReviewed := 0
	if len(admitted) > 0 {
		if isSinglePassContents(admitted) {
			chunksReviewed = 1
		} else {
			chunksReviewed = len(planJobChunks(maskedReviewContents(admitted)))
		}
	}
	chunksReceived := t.chunksReceived
	if chunksReceived < chunksReviewed {
		chunksReceived = chunksReviewed
	}
	dropped := make([]string, 0, len(t.dropped))
	for _, path := range t.dropped {
		if !admittedPaths[path] {
			dropped = append(dropped, path)
		}
	}
	partial := make([]string, 0, len(t.partial))
	for _, path := range t.partial {
		if admittedPaths[path] {
			partial = append(partial, path)
		}
	}
	filesReceived := t.filesReceived
	if filesReceived < filesReviewed+len(dropped) {
		filesReceived = filesReviewed + len(dropped)
	}
	charactersReceived := t.charactersReceived
	if charactersReceived < charactersReviewed {
		charactersReceived = charactersReviewed
	}
	truncated = truncated || len(dropped) > 0 || len(partial) > 0
	reasons := append([]string(nil), t.reasons...)
	if truncated && len(reasons) == 0 {
		reasons = []string{truncationReasonUnknown}
	}
	if reasons == nil {
		reasons = []string{}
	}
	out := &openReviewTruncation{
		Truncated:                    truncated,
		Partial:                      truncated,
		Reasons:                      reasons,
		Limits:                       reviewTruncationLimits(),
		FilesReceived:                filesReceived,
		FilesReviewed:                filesReviewed,
		FilesDropped:                 len(dropped),
		CharactersReceived:           charactersReceived,
		CharactersReviewed:           charactersReviewed,
		CharactersDropped:            charactersReceived - charactersReviewed,
		ChunksReceived:               chunksReceived,
		ChunksReviewed:               chunksReviewed,
		ChunksDropped:                chunksReceived - chunksReviewed,
		ReceivedCountsAreLowerBounds: t.lowerBounds,
	}
	out.DroppedFiles, out.DroppedFilesOmitted = capTruncationFileList(dropped)
	out.PartialFiles, out.PartialFilesOmitted = capTruncationFileList(partial)
	out.Summary = truncationSummary(out)
	return out
}

func capTruncationFileList(paths []string) ([]string, int) {
	if len(paths) <= maxTruncationListedFiles {
		out := append([]string(nil), paths...)
		if out == nil {
			out = []string{}
		}
		return out, 0
	}
	return append([]string(nil), paths[:maxTruncationListedFiles]...), len(paths) - maxTruncationListedFiles
}

func formatTruncationCount(n int) string {
	s := fmt.Sprintf("%d", n)
	if n < 1000 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// truncationSummary renders the one-sentence verdict. A truncated review
// is always called partial, with received-versus-reviewed numbers, so no
// surface can present it as a full review.
func truncationSummary(t *openReviewTruncation) string {
	limits := fmt.Sprintf("limits: %s files, %s characters, %s chunks",
		formatTruncationCount(t.Limits.MaxFiles),
		formatTruncationCount(t.Limits.MaxCharacters),
		formatTruncationCount(t.Limits.MaxChunks))
	if !t.Truncated {
		return fmt.Sprintf("Complete review input: %s of %s files and %s characters admitted within the review %s.",
			formatTruncationCount(t.FilesReviewed),
			formatTruncationCount(t.FilesReceived),
			formatTruncationCount(t.CharactersReviewed),
			limits)
	}
	atLeast := ""
	if t.ReceivedCountsAreLowerBounds {
		atLeast = "at least "
	}
	return fmt.Sprintf("Partial review: the input was truncated to the review %s. Reviewed %s of %s files, %s of %s%s characters, and %s of %s%s chunks; %s file(s) dropped and %s file(s) partially reviewed. Findings cover only the reviewed portion; no findings there is not proof the dropped portion is clean.",
		limits,
		formatTruncationCount(t.FilesReviewed),
		formatTruncationCount(t.FilesReceived),
		formatTruncationCount(t.CharactersReviewed),
		atLeast,
		formatTruncationCount(t.CharactersReceived),
		formatTruncationCount(t.ChunksReviewed),
		atLeast,
		formatTruncationCount(t.ChunksReceived),
		formatTruncationCount(t.FilesDropped),
		formatTruncationCount(len(t.PartialFiles)+t.PartialFilesOmitted))
}

// completeTruncationFor builds non-truncated metadata for an input that
// was admitted whole (for example an authenticated job, which rejects
// over-limit input instead of truncating it).
func completeTruncationFor(contents []ReviewContentItem) *openReviewTruncation {
	tracker := newTruncationTracker()
	for _, item := range contents {
		tracker.receivedFile(utf8.RuneCountInString(item.Content))
	}
	tracker.notePreTrimContents(contents)
	return tracker.finalize(contents, false)
}

// legacyTruncationFor synthesizes honest metadata for a job recorded
// before explicit truncation metadata existed. A truncated legacy input
// stays partial with unknown reason and lower-bound received counts; it
// never claims dropped counts that were not stored.
func legacyTruncationFor(contents []ReviewContentItem, truncated bool) *openReviewTruncation {
	if !truncated {
		return completeTruncationFor(contents)
	}
	tracker := newTruncationTracker()
	for _, item := range contents {
		tracker.receivedFile(utf8.RuneCountInString(item.Content))
	}
	tracker.lowerBounds = true
	tracker.addReason(truncationReasonUnknown)
	tracker.notePreTrimContents(contents)
	return tracker.finalize(contents, true)
}

// validateOpenReviewTruncation bounds stored truncation metadata so a
// corrupt lifecycle snapshot or recording cannot leak impossible numbers
// or unbounded file lists into responses.
func validateOpenReviewTruncation(t *openReviewTruncation) error {
	if t == nil {
		return nil
	}
	counts := []int{
		t.FilesReceived, t.FilesReviewed, t.FilesDropped,
		t.DroppedFilesOmitted, t.PartialFilesOmitted,
		t.CharactersReceived, t.CharactersReviewed, t.CharactersDropped,
		t.ChunksReceived, t.ChunksReviewed, t.ChunksDropped,
		t.Limits.MaxFiles, t.Limits.MaxCharacters, t.Limits.MaxChunks,
	}
	for _, count := range counts {
		if count < 0 {
			return fmt.Errorf("open review truncation counts must be non-negative")
		}
	}
	if t.FilesReviewed > t.FilesReceived || t.CharactersReviewed > t.CharactersReceived || t.ChunksReviewed > t.ChunksReceived {
		return fmt.Errorf("open review truncation reviewed counts exceed received counts")
	}
	if t.Truncated != t.Partial {
		return fmt.Errorf("open review truncation truncated and partial flags disagree")
	}
	if t.FilesDropped != len(t.DroppedFiles)+t.DroppedFilesOmitted {
		return fmt.Errorf("open review truncation dropped file count is inconsistent")
	}
	if t.CharactersDropped != t.CharactersReceived-t.CharactersReviewed || t.ChunksDropped != t.ChunksReceived-t.ChunksReviewed {
		return fmt.Errorf("open review truncation dropped counts are inconsistent")
	}
	if t.Truncated && len(t.Reasons) == 0 {
		return fmt.Errorf("open review truncation is truncated without a reason")
	}
	if len(t.Reasons) > 8 {
		return fmt.Errorf("open review truncation names too many reasons")
	}
	for _, reason := range t.Reasons {
		switch reason {
		case truncationReasonFileLimit, truncationReasonCharacterLimit, truncationReasonChunkLimit,
			truncationReasonReconstructionLimit, truncationReasonContentUnavailable, truncationReasonUnknown:
		default:
			return fmt.Errorf("open review truncation reason is invalid")
		}
	}
	if len(t.DroppedFiles) > maxTruncationListedFiles || len(t.PartialFiles) > maxTruncationListedFiles {
		return fmt.Errorf("open review truncation lists too many files")
	}
	for _, path := range append(append([]string(nil), t.DroppedFiles...), t.PartialFiles...) {
		if !validGitHubFilePath(path) || hasControlRune(path) {
			return fmt.Errorf("open review truncation file path is invalid")
		}
	}
	if t.Summary == "" || utf8.RuneCountInString(t.Summary) > 1024 {
		return fmt.Errorf("open review truncation summary is too long")
	}
	return nil
}
