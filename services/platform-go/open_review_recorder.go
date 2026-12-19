package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	openRecordingVersion         = 1
	defaultOpenRecordingDir      = "/var/lib/veriforge/eval-dataset/open-reviews"
	maxOpenRecordingBytes        = 4 << 20
	defaultOpenRecordingMaxBytes = int64(256 << 20)
	maxOpenRecordingFiles        = 10000
	maxComparatorCommentChars    = 5000
	maxOpenComparatorPages       = 2
	maxOpenComparatorRetries     = 1
	maxOpenTerminalWriteRetries  = 5
	comparatorFetchSuccess       = "success"
	comparatorFetchFailed        = "failed"
	comparatorFetchRateLimited   = "rate_limited"
	comparatorFetchNotApplicable = "not_applicable"
	comparatorFetchPending       = "pending"
	codeRabbitAuthor             = "coderabbitai[bot]"
	openRecordingBudgetWarning   = "recording content was truncated or omitted to fit the recording size limit"
	// openRecordingFindingsTruncatedWarning marks recordings whose saved
	// findings were clamped or dropped by the size budget, as opposed to
	// recordings trimmed only in review contents or comparator comments.
	openRecordingFindingsTruncatedWarning = "recording findings were truncated to fit the recording size limit"
	// openRecordingFindingsIntactWarning marks budget-trimmed recordings
	// whose findings survived intact, distinguishing new-writer
	// recordings from older ones that carry only the budget warning.
	openRecordingFindingsIntactWarning = "recording findings are intact after budget trimming"
)

var (
	openRecordingJobPattern  = regexp.MustCompile(`^open-[0-9a-f]{24}$`)
	openRecordingFilePattern = regexp.MustCompile(`^open-[0-9a-f]{24}\.json$`)
)

type openComparatorFetch struct {
	Status       string     `json:"status"`
	FetchedAt    *time.Time `json:"fetched_at,omitempty"`
	Error        string     `json:"error,omitempty"`
	Truncated    bool       `json:"truncated"`
	RetryPending bool       `json:"retry_pending,omitempty"`
}

type openComparatorComment struct {
	ID            int64     `json:"id"`
	Author        string    `json:"author"`
	Path          string    `json:"path,omitempty"`
	Line          int       `json:"line,omitempty"`
	Side          string    `json:"side,omitempty"`
	Body          string    `json:"body"`
	BodyTruncated *bool     `json:"body_truncated,omitempty"`
	DiffHunk      string    `json:"diff_hunk,omitempty"`
	HTMLURL       string    `json:"html_url,omitempty"`
	CommitSHA     string    `json:"commit_sha,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type openReviewRecording struct {
	Version        int                 `json:"version"`
	JobID          string              `json:"job_id"`
	AdmissionID    uint64              `json:"admission_id,omitempty"`
	Status         JobState            `json:"status"`
	Private        bool                `json:"private,omitempty"`
	Repository     string              `json:"repository"`
	PullRequest    *int                `json:"pull_request,omitempty"`
	PullRequestURL string              `json:"pull_request_url,omitempty"`
	CommitSHA      string              `json:"commit_sha"`
	Mode           string              `json:"mode"`
	ModelStatus    string              `json:"model_status,omitempty"`
	Model          string              `json:"model,omitempty"`
	Findings       []ReviewFinding     `json:"findings"`
	Contents       []ReviewContentItem `json:"contents,omitempty"`
	FilesReviewed  int                 `json:"files_reviewed"`
	Truncated      bool                `json:"truncated"`
	Warnings       []string            `json:"warnings,omitempty"`
	// AdmissionTruncated records the admitted input's truncation separately
	// from Truncated: the fit pass below also sets Truncated when the
	// archive JSON exceeded the recording size limit, and that archive
	// trimming says nothing about how much of the review input was
	// admitted. Nil on recordings written before this field existed; those
	// fall back to Truncated.
	AdmissionTruncated *bool `json:"admission_truncated,omitempty"`
	// Truncation carries the explicit partial-review metadata so a
	// recording-backed status response keeps the received-versus-reviewed
	// numbers after lifecycle eviction. Nil on recordings written before
	// this field existed; those synthesize legacy metadata on read.
	Truncation *openReviewTruncation `json:"truncation,omitempty"`
	// Chunked records that the admitted input exceeded the single-pass
	// limits and took the chunked path, so a fallback without stored
	// coverage knows the input was chunked-scale even when the excerpts
	// are gone. Its findings, when present, are already in original-file
	// coordinates.
	Chunked bool `json:"chunked,omitempty"`
	// Coverage carries the stored chunk coverage so the recording fallback
	// reports real numbers after lifecycle eviction. Nil on recordings
	// written before this field existed (omitempty keeps them loadable).
	Coverage *openReviewCoverage `json:"coverage,omitempty"`
	// CitationsRun/CitationsVerified/CitationsDropped persist the
	// deterministic citation-verification counts from the admitted job
	// metadata at terminal recording time, so a recording-backed status
	// response keeps reporting the counts (and the drop warning) after
	// the lifecycle job expires. They are separate omitempty fields, not
	// coverage: a single-pass job never grows stored chunk coverage (its
	// presence marks chunked recordings elsewhere). Zero on recordings
	// written before these fields existed; those restore as verification
	// not run.
	CitationsRun      bool `json:"citations_run,omitempty"`
	CitationsVerified int  `json:"citations_verified,omitempty"`
	CitationsDropped  int  `json:"citations_dropped,omitempty"`
	// BugBank persists the bank-assisted tracing metadata when production
	// bug-bank hints were injected before the model call.
	BugBank *BugBankMetadata `json:"bug_bank,omitempty"`
	// UnmappableFindings records the indexes into Findings whose line the
	// chunk remapper could not map to an original-file line (see
	// ReviewFinding.lineUnmappable, which is unexported and never
	// serialized with the finding itself). The missed-findings comparison
	// re-applies the markers from these indexes; empty for recordings
	// without unmappable findings.
	UnmappableFindings []int                   `json:"unmappable_findings,omitempty"`
	ComparatorFetch    openComparatorFetch     `json:"comparator_fetch"`
	ComparatorComments []openComparatorComment `json:"comparator_comments,omitempty"`
	SubmittedAt        time.Time               `json:"submitted_at"`
	UpdatedAt          time.Time               `json:"updated_at"`
	CompletedAt        *time.Time              `json:"completed_at,omitempty"`
}

type openReviewRecorder struct {
	dir                  string
	github               *githubOpenClient
	clock                func() time.Time
	comparatorRetryDelay time.Duration
	maxTotalBytes        int64
	maxFiles             int
	writeMu              sync.Mutex
	writeRecording       func(string, openReviewRecording) error
	terminalLocks        [256]sync.Mutex
	terminalRetryDelay   time.Duration
	terminalRetryMu      sync.Mutex
	terminalRetries      map[string]*openTerminalRetryState
	archiveAckMu         sync.Mutex
	archiveAcked         map[string]uint64
	comparatorRetryMu    sync.Mutex
	comparatorRetries    map[string]bool
	comparatorFetchMu    sync.Mutex
	comparatorFetches    map[string]bool
	orchestrator         *Orchestrator
	lifecycleMu          sync.Mutex
	closed               bool
	ctx                  context.Context
	cancel               context.CancelFunc
	wg                   sync.WaitGroup
}

var (
	openReviewRecorderCreatedMu sync.RWMutex
	openReviewRecorderCreated   func(*openReviewRecorder)
)

func setOpenReviewRecorderCreatedHook(fn func(*openReviewRecorder)) {
	openReviewRecorderCreatedMu.Lock()
	openReviewRecorderCreated = fn
	openReviewRecorderCreatedMu.Unlock()
}

func (r *openReviewRecorder) beginWork() bool {
	if r == nil {
		return false
	}
	r.lifecycleMu.Lock()
	if r.closed {
		r.lifecycleMu.Unlock()
		return false
	}
	r.wg.Add(1)
	r.lifecycleMu.Unlock()
	return true
}

func (r *openReviewRecorder) endWork() {
	r.wg.Done()
}

func (r *openReviewRecorder) isClosed() bool {
	if r == nil {
		return true
	}
	r.lifecycleMu.Lock()
	closed := r.closed
	r.lifecycleMu.Unlock()
	return closed
}

func (r *openReviewRecorder) baseContext() context.Context {
	if r != nil && r.ctx != nil {
		return r.ctx
	}
	return context.Background()
}

func (r *openReviewRecorder) goWork(fn func()) {
	if !r.beginWork() {
		return
	}
	go func() {
		defer r.endWork()
		fn()
	}()
}

// close cancels pending retry timers and comparator fetches, rejects any new
// async writes, and waits for in-flight recorder goroutines to finish.
func (r *openReviewRecorder) close() {
	if r == nil {
		return
	}
	r.lifecycleMu.Lock()
	if !r.closed {
		r.closed = true
		if r.cancel != nil {
			r.cancel()
		}
	}
	r.lifecycleMu.Unlock()
	r.wg.Wait()
}

func openRecordingDirFromEnv() string {
	if dir := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR")); dir != "" {
		return dir
	}
	return defaultOpenRecordingDir
}

func openRecordingMaxBytesFromEnv() int64 {
	raw := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_MAX_BYTES"))
	if raw == "" {
		return defaultOpenRecordingMaxBytes
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed < maxOpenRecordingBytes {
		log.Printf("veriforge platform: invalid VERIFORGE_OPEN_REVIEW_RECORDINGS_MAX_BYTES; using %d", defaultOpenRecordingMaxBytes)
		return defaultOpenRecordingMaxBytes
	}
	return parsed
}

func newOpenReviewRecorderFromEnv(github *githubOpenClient) *openReviewRecorder {
	recorder, err := newOpenReviewRecorder(openRecordingDirFromEnv(), github)
	if err != nil {
		log.Printf("veriforge platform: open review recording disabled: %s", sanitizeForLog(err.Error()))
		return nil
	}
	recorder.maxTotalBytes = openRecordingMaxBytesFromEnv()
	return recorder
}

func newOpenReviewRecorder(dir string, github *githubOpenClient) (*openReviewRecorder, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("recording directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create open review recording directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("protect open review recording directory: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	recorder := &openReviewRecorder{dir: dir, github: github, clock: func() time.Time { return time.Now().UTC() }, comparatorRetryDelay: 2 * time.Minute, terminalRetryDelay: 5 * time.Second, terminalRetries: make(map[string]*openTerminalRetryState), archiveAcked: make(map[string]uint64), comparatorRetries: make(map[string]bool), comparatorFetches: make(map[string]bool), maxTotalBytes: defaultOpenRecordingMaxBytes, maxFiles: maxOpenRecordingFiles, writeRecording: writeOpenRecordingAtomic, ctx: ctx, cancel: cancel}
	openReviewRecorderCreatedMu.RLock()
	hook := openReviewRecorderCreated
	openReviewRecorderCreatedMu.RUnlock()
	if hook != nil {
		hook(recorder)
	}
	return recorder, nil
}

func (r *openReviewRecorder) path(jobID string) (string, error) {
	if !openRecordingJobPattern.MatchString(jobID) {
		return "", errors.New("invalid open recording job id")
	}
	return filepath.Join(r.dir, jobID+".json"), nil
}

func clampRecordingText(value string, maxChars int) (string, bool) {
	truncated := false
	if utf8.RuneCountInString(value) > maxChars {
		runes := []rune(value)
		value = string(runes[:maxChars])
		truncated = true
	}
	if len(value) > maxChars {
		cut := maxChars
		for cut > 0 && !utf8.ValidString(value[:cut]) {
			cut--
		}
		value = value[:cut]
		truncated = true
	}
	return value, truncated
}

func (r *openReviewRecorder) readLocked(jobID string) (openReviewRecording, bool, error) {
	path, err := r.path(jobID)
	if err != nil {
		return openReviewRecording{}, false, err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return openReviewRecording{}, false, nil
	}
	if err != nil {
		return openReviewRecording{}, false, err
	}
	if len(body) > maxOpenRecordingBytes {
		return openReviewRecording{}, false, errors.New("open review recording exceeds maximum size")
	}
	var record openReviewRecording
	if err := json.Unmarshal(body, &record); err != nil {
		return openReviewRecording{}, false, err
	}
	if record.JobID != jobID || record.Version != openRecordingVersion {
		return openReviewRecording{}, false, errors.New("open review recording identity is invalid")
	}
	return record, true, nil
}

func openReviewRecordFits(record openReviewRecording) bool {
	body, err := json.MarshalIndent(record, "", "  ")
	return err == nil && len(body) <= maxOpenRecordingBytes
}

func isOpenRecordingTrimWarning(warning string) bool {
	switch warning {
	case openRecordingBudgetWarning, openRecordingFindingsTruncatedWarning, openRecordingFindingsIntactWarning:
		return true
	default:
		return false
	}
}

// addOpenRecordingTrimWarning appends a trim marker without ever
// overwriting another trim marker: at the warning cap it replaces the
// last ordinary warning instead, so the budget reason and the findings
// marker both survive the pass.
func addOpenRecordingTrimWarning(record *openReviewRecording, warning string) {
	for _, existing := range record.Warnings {
		if existing == warning {
			return
		}
	}
	if len(record.Warnings) < maxOpenInputWarnings {
		record.Warnings = append(record.Warnings, warning)
		return
	}
	for i := len(record.Warnings) - 1; i >= 0; i-- {
		if !isOpenRecordingTrimWarning(record.Warnings[i]) {
			record.Warnings[i] = warning
			return
		}
	}
	record.Warnings = append(record.Warnings, warning)
}

func removeOpenRecordingWarning(record *openReviewRecording, warning string) {
	filtered := record.Warnings[:0]
	for _, existing := range record.Warnings {
		if existing != warning {
			filtered = append(filtered, existing)
		}
	}
	record.Warnings = filtered
}

func markOpenRecordingBudgetTrimmed(record *openReviewRecording) {
	record.Truncated = true
	addOpenRecordingTrimWarning(record, openRecordingBudgetWarning)
}

func markOpenRecordingFindingsTruncated(record *openReviewRecording) {
	addOpenRecordingTrimWarning(record, openRecordingFindingsTruncatedWarning)
}

func markOpenRecordingFindingsIntact(record *openReviewRecording) {
	addOpenRecordingTrimWarning(record, openRecordingFindingsIntactWarning)
}

func fitOpenReviewRecord(record *openReviewRecording) {
	if openReviewRecordFits(*record) {
		return
	}
	// A budget warning already on the record means an earlier pass (or
	// the legacy writer) trimmed it without proving the findings
	// survived. This pass cannot retroactively prove them intact.
	hadBudgetWarning := false
	for _, warning := range record.Warnings {
		if warning == openRecordingBudgetWarning {
			hadBudgetWarning = true
			break
		}
	}
	markOpenRecordingBudgetTrimmed(record)
	// Reviewed excerpts are recovery metadata, not part of the required
	// recording. Drop them before sacrificing comparator or finding evidence.
	if len(record.Contents) > 0 {
		record.Contents = nil
	}
	// Comparator comments are the additive payload. Omit trailing comments
	// before touching the saved review findings; the fetch is explicitly
	// marked truncated when any comment is omitted.
	if !openReviewRecordFits(*record) && len(record.ComparatorComments) > 0 {
		original := len(record.ComparatorComments)
		low, high, best := 0, original, -1
		for low <= high {
			middle := (low + high) / 2
			candidate := *record
			candidate.ComparatorComments = record.ComparatorComments[:middle]
			if openReviewRecordFits(candidate) {
				best = middle
				low = middle + 1
			} else {
				high = middle - 1
			}
		}
		if best < 0 {
			record.ComparatorComments = []openComparatorComment{}
		} else {
			record.ComparatorComments = record.ComparatorComments[:best]
		}
		if len(record.ComparatorComments) != original {
			record.ComparatorFetch.Truncated = true
		}
	}
	findingsShortened := false
	if !openReviewRecordFits(*record) {
		for _, limit := range []int{1024, 256, 64} {
			for i := range record.Findings {
				if value, truncated := clampRecordingText(record.Findings[i].Evidence, limit); truncated {
					record.Findings[i].Evidence = value
					findingsShortened = true
				}
				if value, truncated := clampRecordingText(record.Findings[i].Title, limit); truncated {
					record.Findings[i].Title = value
					findingsShortened = true
				}
			}
			if openReviewRecordFits(*record) {
				break
			}
		}
	}
	if !openReviewRecordFits(*record) && len(record.Findings) > 0 {
		original := len(record.Findings)
		low, high, best := 0, original, -1
		for low <= high {
			middle := (low + high) / 2
			candidate := *record
			candidate.Findings = record.Findings[:middle]
			if openReviewRecordFits(candidate) {
				best = middle
				low = middle + 1
			} else {
				high = middle - 1
			}
		}
		if best < 0 {
			record.Findings = []ReviewFinding{}
		} else {
			record.Findings = record.Findings[:best]
		}
		if len(record.Findings) != original {
			findingsShortened = true
		}
	}
	if findingsShortened {
		markOpenRecordingFindingsTruncated(record)
		// Drop trailing findings if the marker itself tips a record
		// that the trim decisions left just under the limit.
		for len(record.Findings) > 0 && !openReviewRecordFits(*record) {
			record.Findings = record.Findings[:len(record.Findings)-1]
		}
		// The truncation keeps a prefix of the findings, so the surviving
		// unmappable indexes stay valid; drop the ones past the new end
		// and any negative index a corrupt recording carried in.
		kept := record.UnmappableFindings[:0]
		for _, index := range record.UnmappableFindings {
			if index >= 0 && index < len(record.Findings) {
				kept = append(kept, index)
			}
		}
		record.UnmappableFindings = kept
	} else if !hadBudgetWarning {
		markOpenRecordingFindingsIntact(record)
		if !openReviewRecordFits(*record) {
			// The intact marker alone tips the record over the limit.
			// Drop the marker (the budget warning then reads as an
			// unknown legacy trim) instead of discarding findings
			// that fit without it.
			removeOpenRecordingWarning(record, openRecordingFindingsIntactWarning)
		}
	}
}

func writeOpenRecordingAtomic(path string, record openReviewRecording) error {
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if len(body) > maxOpenRecordingBytes {
		return errors.New("open review recording exceeds maximum size")
	}
	return writeOpenRecordingBytesAtomic(path, body)
}

func writeOpenRecordingBytesAtomic(path string, body []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".open-review-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(body); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func (r *openReviewRecorder) evictionsDir() string {
	return filepath.Join(r.dir, ".evicted")
}

func (r *openReviewRecorder) evictionPath(jobID string) (string, error) {
	if !openRecordingJobPattern.MatchString(jobID) {
		return "", errors.New("invalid open recording job id")
	}
	return filepath.Join(r.evictionsDir(), jobID), nil
}

func (r *openReviewRecorder) ensureEvictionsDirLocked() error {
	if err := os.MkdirAll(r.evictionsDir(), 0o700); err != nil {
		return fmt.Errorf("create open review eviction directory: %w", err)
	}
	if err := os.Chmod(r.evictionsDir(), 0o700); err != nil {
		return fmt.Errorf("protect open review eviction directory: %w", err)
	}
	return syncDirectory(r.dir)
}

func (r *openReviewRecorder) evictedLocked() map[string]uint64 {
	entries, err := os.ReadDir(r.evictionsDir())
	if err != nil {
		return map[string]uint64{}
	}
	set := make(map[string]uint64, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !openRecordingJobPattern.MatchString(entry.Name()) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(r.evictionsDir(), entry.Name()))
		if err != nil {
			continue
		}
		admissionID, _ := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 64)
		set[entry.Name()] = admissionID
	}
	return set
}

// Admission zero identifies recordings written before admission IDs; any
// nonzero admission assigned to a new submission is newer than that legacy
// recording. High-bit admissions are not new submissions: they are derived
// when a pre-admission lifecycle record is restored, so legacy eviction
// markers still apply to them.
func evictionAppliesToAdmission(markerAdmissionID, admissionID uint64) bool {
	if admissionID == 0 {
		return true
	}
	admissionDerived := admissionIDInDerivedRange(admissionID)
	if admissionDerived {
		if markerAdmissionID == 0 {
			return true
		}
		if admissionIDInDerivedRange(markerAdmissionID) {
			return admissionID == markerAdmissionID
		}
		return true
	}
	if markerAdmissionID == 0 || admissionIDInDerivedRange(markerAdmissionID) {
		return false
	}
	return admissionID <= markerAdmissionID
}

// Admission IDs come from three origins that numeric comparison cannot
// order: zero (recordings written before admission IDs), high-bit IDs
// derived when a pre-admission lifecycle record is restored, and small
// sequential IDs assigned to new submissions. A sequential admission is
// always newer than a derived or legacy one, and a derived admission is
// newer than a legacy recording. Derived IDs are hashes, so two distinct
// derived admissions are unordered; only equality identifies the same run.
func admissionOriginRank(admissionID uint64) int {
	if admissionID == 0 {
		return 0
	}
	if admissionIDInDerivedRange(admissionID) {
		return 1
	}
	return 2
}

func admissionNewerThan(admissionID, other uint64) bool {
	rank, otherRank := admissionOriginRank(admissionID), admissionOriginRank(other)
	if rank != otherRank {
		return rank > otherRank
	}
	return rank == 2 && admissionID > other
}

type openEvictionMarkerInfo struct {
	jobID       string
	admissionID uint64
	modTime     time.Time
	active      bool
}

const (
	maxOpenEvictionMarkers         = maxOpenRecordingFiles
	openEvictionMarkerMinRetention = 24 * time.Hour
)

func (r *openReviewRecorder) evictionMarkersLocked(o *Orchestrator) []openEvictionMarkerInfo {
	entries, err := os.ReadDir(r.evictionsDir())
	if err != nil {
		return nil
	}
	markers := make([]openEvictionMarkerInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !openRecordingJobPattern.MatchString(entry.Name()) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(r.evictionsDir(), entry.Name()))
		if err != nil {
			continue
		}
		admissionID, _ := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 64)
		marker := openEvictionMarkerInfo{jobID: entry.Name(), admissionID: admissionID, modTime: info.ModTime()}
		if o != nil {
			if current, exists := o.job(scopedJobID(entry.Name(), openReviewTenant)); exists && evictionAppliesToAdmission(admissionID, current.admissionID) {
				marker.active = true
			}
		}
		markers = append(markers, marker)
	}
	return markers
}

func (r *openReviewRecorder) pruneEvictedLocked(o *Orchestrator) error {
	markers := r.evictionMarkersLocked(o)
	inactive := make([]openEvictionMarkerInfo, 0, len(markers))
	activeCount := 0
	now := r.clock().UTC()
	for _, marker := range markers {
		if marker.active {
			activeCount++
			continue
		}
		inactive = append(inactive, marker)
	}
	sort.Slice(inactive, func(i, j int) bool {
		if inactive[i].modTime.Equal(inactive[j].modTime) {
			return inactive[i].jobID < inactive[j].jobID
		}
		return inactive[i].modTime.Before(inactive[j].modTime)
	})
	prune := make(map[string]bool)
	remaining := len(markers)
	for _, marker := range inactive {
		if now.Sub(marker.modTime) < openEvictionMarkerMinRetention {
			break
		}
		prune[marker.jobID] = true
		remaining--
	}
	for _, marker := range inactive {
		if remaining <= maxOpenEvictionMarkers || activeCount >= remaining {
			break
		}
		if !prune[marker.jobID] {
			prune[marker.jobID] = true
			remaining--
		}
	}
	if len(prune) == 0 {
		return nil
	}
	var pruneErr error
	for jobID := range prune {
		if err := r.removeEvictedLocked(jobID); err != nil && pruneErr == nil {
			pruneErr = err
		}
	}
	if err := syncDirectory(r.evictionsDir()); err != nil && pruneErr == nil {
		pruneErr = err
	}
	return pruneErr
}

func (r *openReviewRecorder) markEvictedLocked(jobIDs []string) error {
	if len(jobIDs) == 0 {
		return nil
	}
	if err := r.pruneEvictedLocked(r.orchestrator); err != nil {
		return fmt.Errorf("prune open review eviction markers: %w", err)
	}
	if err := r.ensureEvictionsDirLocked(); err != nil {
		return err
	}
	for _, jobID := range jobIDs {
		path, err := r.evictionPath(jobID)
		if err != nil {
			return err
		}
		admissionID := uint64(0)
		if record, exists, readErr := r.readLocked(jobID); readErr == nil && exists {
			admissionID = record.AdmissionID
		}
		if body, err := os.ReadFile(path); err == nil {
			if markerAdmissionID, valid := parseOpenEvictionMarker(body); valid {
				if evictionAppliesToAdmission(markerAdmissionID, admissionID) {
					continue
				}
			}
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("replace stale open review eviction marker: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("validate open review eviction marker: %w", err)
		}
		if err := writeOpenEvictionMarkerAtomic(path, admissionID); err != nil {
			return fmt.Errorf("record open review eviction marker: %w", err)
		}
	}
	return syncDirectory(r.evictionsDir())
}

func (r *openReviewRecorder) clearEvictedLocked(jobID string) {
	path, err := r.evictionPath(jobID)
	if err != nil {
		return
	}
	if err := os.Remove(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("veriforge platform: could not clear recording eviction marker: %s", sanitizeForLog(err.Error()))
		}
		return
	}
	if err := syncDirectory(r.evictionsDir()); err != nil {
		log.Printf("veriforge platform: could not sync recording eviction markers: %s", sanitizeForLog(err.Error()))
	}
}

func (r *openReviewRecorder) removeEvictedLocked(jobID string) error {
	path, err := r.evictionPath(jobID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func parseOpenEvictionMarker(body []byte) (uint64, bool) {
	text := string(body)
	if strings.Count(text, "\n") != 1 || !strings.HasSuffix(text, "\n") {
		return 0, false
	}
	digits := strings.TrimSuffix(text, "\n")
	if digits == "" {
		return 0, false
	}
	admissionID, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || strconv.FormatUint(admissionID, 10) != digits {
		return 0, false
	}
	return admissionID, true
}

func writeOpenEvictionMarkerAtomic(path string, admissionID uint64) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if _, err := fmt.Fprintf(temp, "%d\n", admissionID); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

type openRecordingFileInfo struct {
	path    string
	size    int64
	modTime time.Time
}

// enforceQuotaLocked bounds unauthenticated recording growth. It evicts the
// oldest recording files first; malformed foreign files are left untouched.
func (r *openReviewRecorder) enforceQuotaLocked() error {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return err
	}
	files := []openRecordingFileInfo{}
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !openRecordingFilePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, openRecordingFileInfo{path: filepath.Join(r.dir, entry.Name()), size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
	}
	if total <= r.maxTotalBytes && len(files) <= r.maxFiles {
		return nil
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path
		}
		return files[i].modTime.Before(files[j].modTime)
	})
	victims := []openRecordingFileInfo{}
	for len(files) > 0 && (total > r.maxTotalBytes || len(files) > r.maxFiles) {
		oldest := files[0]
		files = files[1:]
		victims = append(victims, oldest)
		total -= oldest.size
	}
	if len(victims) > 0 {
		evicted := make([]string, 0, len(victims))
		for _, victim := range victims {
			evicted = append(evicted, strings.TrimSuffix(filepath.Base(victim.path), ".json"))
		}
		if err := r.markEvictedLocked(evicted); err != nil {
			return fmt.Errorf("record open review eviction index: %w", err)
		}
		for _, victim := range victims {
			if err := os.Remove(victim.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("evict open review recording: %w", err)
			}
		}
		return syncDirectory(r.dir)
	}
	return nil
}

var errStaleOpenRecordingRun = errors.New("stale open review recording run")

// unmappableFindingIndexes returns the indexes of the findings whose line
// could not be mapped (ReviewFinding.lineUnmappable). The flag does not
// survive the recording's JSON round-trip, so the recording stores the
// indexes and the missed-findings comparison re-applies them.
func unmappableFindingIndexes(findings []ReviewFinding) []int {
	indexes := []int{}
	for i, finding := range findings {
		if finding.lineUnmappable {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// restoreUnmappableFindingFlags re-applies persisted unmappable-line indexes
// to restored findings: the flag is unexported and never serialized with the
// finding, so the lifecycle snapshot carries the affected indexes and the
// flags are restored at load, keeping the markers through a restart between
// the completion persistence and the terminal archive write. Out-of-bounds
// indexes are ignored, so a snapshot recorded before the indexes existed
// restores unchanged.
func restoreUnmappableFindingFlags(findings []ReviewFinding, indexes []int) []ReviewFinding {
	for _, index := range indexes {
		if index >= 0 && index < len(findings) {
			findings[index].lineUnmappable = true
		}
	}
	return findings
}

// setRecordingFindings replaces a recording's findings and recomputes the
// unmappable-line indexes from the in-memory flags.
func setRecordingFindings(record *openReviewRecording, findings []ReviewFinding) {
	record.Findings = cloneFindings(findings)
	record.UnmappableFindings = unmappableFindingIndexes(record.Findings)
}

func newOpenReviewRecording(jobID string, admissionID uint64, now time.Time) openReviewRecording {
	return openReviewRecording{Version: openRecordingVersion, JobID: jobID, AdmissionID: admissionID, Findings: []ReviewFinding{}, ComparatorComments: []openComparatorComment{}, ComparatorFetch: openComparatorFetch{Status: comparatorFetchPending}, SubmittedAt: now.UTC()}
}

func sameOpenRecordingRun(record openReviewRecording, job ReviewJob) bool {
	return record.AdmissionID == 0 || job.admissionID == 0 || record.AdmissionID == job.admissionID
}

func (r *openReviewRecorder) update(jobID string, admissionID uint64, mutate func(*openReviewRecording) error) error {
	_, err := r.updateWithCreate(jobID, true, true, admissionID, mutate)
	return err
}

func (r *openReviewRecorder) updateExisting(jobID string, mutate func(*openReviewRecording) error) (bool, error) {
	return r.updateWithCreate(jobID, false, false, 0, mutate)
}

func (r *openReviewRecorder) updateTerminal(jobID string, create bool, admissionID uint64, mutate func(*openReviewRecording) error) (bool, error) {
	return r.updateWithCreate(jobID, create, true, admissionID, mutate)
}

type openRecordingSkipReason int

const (
	openRecordingSkipNone openRecordingSkipReason = iota
	openRecordingSkipNotCreated
	openRecordingSkipIntentionalEviction
	openRecordingSkipStaleAdmission
)

func (r *openReviewRecorder) updateWithCreate(jobID string, create bool, respectEviction bool, admissionID uint64, mutate func(*openReviewRecording) error) (bool, error) {
	exists, _, err := r.updateWithCreateAndSkipReason(jobID, create, respectEviction, admissionID, mutate)
	return exists, err
}

func (r *openReviewRecorder) updateTerminalWithSkipReason(jobID string, create bool, admissionID uint64, mutate func(*openReviewRecording) error) (bool, openRecordingSkipReason, error) {
	return r.updateWithCreateAndSkipReason(jobID, create, true, admissionID, mutate)
}

func (r *openReviewRecorder) updateWithCreateAndSkipReason(jobID string, create bool, respectEviction bool, admissionID uint64, mutate func(*openReviewRecording) error) (bool, openRecordingSkipReason, error) {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	record, exists, err := r.readLocked(jobID)
	if err != nil {
		return false, openRecordingSkipNone, err
	}
	if !exists {
		markerAdmissionID, evicted := r.evictedLocked()[jobID]
		if !create {
			return false, openRecordingSkipNotCreated, nil
		}
		if respectEviction && evicted && evictionAppliesToAdmission(markerAdmissionID, admissionID) {
			return false, openRecordingSkipIntentionalEviction, nil
		}
		if admissionID != 0 && r.orchestrator != nil {
			current, currentExists := r.orchestrator.job(scopedJobID(jobID, openReviewTenant))
			if currentExists && current.admissionID != admissionID {
				return false, openRecordingSkipStaleAdmission, nil
			}
		}
		record = newOpenReviewRecording(jobID, 0, r.clock().UTC())
		r.clearEvictedLocked(jobID)
	}
	if err := mutate(&record); err != nil {
		return false, openRecordingSkipNone, err
	}
	record.UpdatedAt = r.clock().UTC()
	fitOpenReviewRecord(&record)
	path, err := r.path(jobID)
	if err != nil {
		return false, openRecordingSkipNone, err
	}
	var previous []byte
	if exists {
		previous, err = os.ReadFile(path)
		if err != nil {
			return false, openRecordingSkipNone, fmt.Errorf("read existing open review recording before replacement: %w", err)
		}
	}
	if err := r.writeRecording(path, record); err != nil {
		return false, openRecordingSkipNone, err
	}
	if err := r.enforceQuotaLocked(); err != nil {
		markerAdmissionID, markerExists := r.evictedLocked()[jobID]
		intentionallyEvicted := markerExists && evictionAppliesToAdmission(markerAdmissionID, record.AdmissionID)
		if exists && !intentionallyEvicted {
			if restoreErr := writeOpenRecordingBytesAtomic(path, previous); restoreErr != nil {
				log.Printf("veriforge platform: could not restore open review recording after quota failure: %s", sanitizeForLog(restoreErr.Error()))
			}
		} else if !exists {
			if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				log.Printf("veriforge platform: could not undo open review recording write after quota failure: %s", sanitizeForLog(removeErr.Error()))
			}
			_ = syncDirectory(r.dir)
		}
		return true, openRecordingSkipNone, err
	}
	return true, openRecordingSkipNone, nil
}

func recordingTerminal(status JobState) bool {
	return status == StateCompleted || status == StateFailed || status == StateCancelled
}

func (r *openReviewRecorder) snapshot(jobID string) (openReviewRecording, bool, error) {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.readLocked(jobID)
}

// probeRepository best-effort reads only the repository field of a stored
// recording whose full decode failed, so callers can scope-mask the error
// response without learning whether another scope's recording exists.
func (r *openReviewRecorder) probeRepository(jobID string) (string, error) {
	repository, _, err := r.probeScope(jobID)
	return repository, err
}

// probeScope best-effort reads only the repository and pull request scope
// fields of a stored recording whose full decode failed. Fields decode
// independently: a malformed pull_request does not discard a valid
// repository, and vice versa. An error is returned only when the file
// cannot be read or is not a JSON object at all.
func (r *openReviewRecorder) probeScope(jobID string) (string, *int, error) {
	path, err := r.path(jobID)
	if err != nil {
		return "", nil, err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return "", nil, err
	}
	repository := ""
	if raw, ok := fields["repository"]; ok {
		_ = json.Unmarshal(raw, &repository)
	}
	var pullRequest *int
	if raw, ok := fields["pull_request"]; ok {
		var value int
		if err := json.Unmarshal(raw, &value); err == nil {
			pullRequest = &value
		}
	}
	return repository, pullRequest, nil
}

func (r *openReviewRecorder) recoverTerminalRecordings(o *Orchestrator) {
	if r == nil || o == nil || !r.beginWork() {
		return
	}
	defer r.endWork()
	snapshots := o.terminalSnapshotsForTenant(openReviewTenant)
	r.writeMu.Lock()
	if err := r.pruneEvictedLocked(o); err != nil {
		log.Printf("veriforge platform: could not prune recording eviction markers: %s", sanitizeForLog(err.Error()))
	}
	if err := r.enforceQuotaLocked(); err != nil {
		log.Printf("veriforge platform: could not apply open review recording quota during recovery: %s", sanitizeForLog(err.Error()))
	}
	r.writeMu.Unlock()
	for _, snapshot := range snapshots {
		if r.isClosed() {
			return
		}
		record, exists, err := r.snapshot(snapshot.job.JobID)
		create := true
		if err == nil && exists {
			create = false
		}
		if err == nil && !exists {
			r.writeMu.Lock()
			markerAdmissionID, markerExists := r.evictedLocked()[snapshot.job.JobID]
			intentionallyEvicted := markerExists && evictionAppliesToAdmission(markerAdmissionID, snapshot.job.admissionID)
			r.writeMu.Unlock()
			if intentionallyEvicted {
				// The archive was deliberately evicted; there is no
				// handoff left to protect, so readmission may proceed.
				r.markArchiveAcked(snapshot.job.JobID, snapshot.job.admissionID)
				continue
			}
		}
		if err == nil && exists && recordingTerminal(record.Status) && record.AdmissionID == snapshot.job.admissionID {
			r.markArchiveAcked(snapshot.job.JobID, snapshot.job.admissionID)
		}
		complete := err == nil && exists && recordingTerminal(record.Status) && comparatorCollectionFinished(record.ComparatorFetch) &&
			(record.AdmissionID == snapshot.job.admissionID || (record.AdmissionID == 0 && admissionIDInDerivedRange(snapshot.job.admissionID)))
		if complete {
			r.markArchiveAcked(snapshot.job.JobID, snapshot.job.admissionID)
			continue
		}
		r.goWork(func() {
			r.recordTerminalAttemptWithCreateAndTiming(snapshot.job, snapshot.result, 0, create, &openRecordingTiming{submittedAt: snapshot.createdAt, completedAt: snapshot.updatedAt})
		})
	}
}

func reviewJobForOpenRecording(record openReviewRecording) ReviewJob {
	job := ReviewJob{JobID: record.JobID, Repository: record.Repository, CommitSHA: record.CommitSHA, Mode: record.Mode}
	if record.PullRequest != nil {
		pr := *record.PullRequest
		job.PullRequest = &pr
	}
	job.Contents = cloneContentsValue(record.Contents)
	job.admissionID = record.AdmissionID
	return job
}

func (r *openReviewRecorder) reserveRecordedAdmissions(o *Orchestrator) {
	if r == nil || o == nil {
		return
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		log.Printf("veriforge platform: could not scan open review recording admission identifiers: %s", sanitizeForLog(err.Error()))
		return
	}
	var maxAdmission uint64
	for _, entry := range entries {
		if entry.IsDir() || !openRecordingFilePattern.MatchString(entry.Name()) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(r.dir, entry.Name()))
		if err != nil || len(body) > maxOpenRecordingBytes {
			continue
		}
		var probe struct {
			AdmissionID uint64 `json:"admission_id"`
		}
		if err := json.Unmarshal(body, &probe); err == nil && !admissionIDInDerivedRange(probe.AdmissionID) && probe.AdmissionID > maxAdmission {
			maxAdmission = probe.AdmissionID
		}
	}
	for _, admissionID := range r.evictedLocked() {
		if !admissionIDInDerivedRange(admissionID) && admissionID > maxAdmission {
			maxAdmission = admissionID
		}
	}
	if maxAdmission > 0 && maxAdmission < ^uint64(0) {
		o.reserveAdmissionID(maxAdmission + 1)
	}
}

func (r *openReviewRecorder) recoverComparatorRetries(orchestrator *Orchestrator) {
	if r == nil || !r.beginWork() {
		return
	}
	defer r.endWork()
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		log.Printf("veriforge platform: could not scan open review recordings for comparator retries: %s", sanitizeForLog(err.Error()))
		return
	}
	for _, entry := range entries {
		if r.isClosed() {
			return
		}
		if entry.IsDir() || !openRecordingFilePattern.MatchString(entry.Name()) {
			continue
		}
		jobID := strings.TrimSuffix(entry.Name(), ".json")
		record, exists, readErr := r.snapshot(jobID)
		if readErr != nil || !exists || !recordingTerminal(record.Status) {
			continue
		}
		job := reviewJobForOpenRecording(record)
		result := ReviewResult{JobID: record.JobID, Status: record.Status, Findings: cloneFindings(record.Findings), ModelStatus: record.ModelStatus, Model: record.Model}
		if comparatorCollectionFinished(record.ComparatorFetch) && len(record.ComparatorComments) > 0 {
			continue
		}
		initialPending := record.ComparatorFetch.Status == comparatorFetchPending && record.ComparatorFetch.FetchedAt == nil
		if !record.ComparatorFetch.RetryPending && !initialPending {
			continue
		}
		if orchestrator != nil && orchestrator.hasJobForTenant(jobID, openReviewTenant) {
			continue
		}
		wait, pending := r.comparatorRetryWait(record.ComparatorFetch)
		if pending && wait > 0 {
			r.scheduleComparatorRetry(job, result, wait)
			continue
		}
		completedAt := time.Time{}
		if record.CompletedAt != nil {
			completedAt = *record.CompletedAt
		}
		r.goWork(func() {
			r.recordTerminalAttemptWithCreateAndTiming(job, result, 0, false, &openRecordingTiming{submittedAt: record.SubmittedAt, completedAt: completedAt})
		})
	}
}

func (r *openReviewRecorder) recordSubmission(input openReviewInput, job ReviewJob, result ReviewResult) {
	if r == nil || !r.beginWork() {
		return
	}
	defer r.endWork()
	err := r.update(result.JobID, job.admissionID, func(record *openReviewRecording) error {
		if record.AdmissionID != 0 && job.admissionID != 0 && admissionNewerThan(record.AdmissionID, job.admissionID) {
			return errStaleOpenRecordingRun
		}
		submittedAt := r.clock().UTC()
		if !job.submittedAt.IsZero() {
			submittedAt = job.submittedAt.UTC()
		}
		legacyAdmission := record.AdmissionID == 0 && job.admissionID != 0
		if legacyAdmission {
			if recordingTerminal(record.Status) && !recordingTerminal(result.Status) {
				return nil
			}
			pendingRetry := record.ComparatorFetch
			*record = newOpenReviewRecording(job.JobID, job.admissionID, submittedAt)
			if pendingRetry.RetryPending {
				record.ComparatorFetch = pendingRetry
			}
		} else if !sameOpenRecordingRun(*record, job) {
			if recordingTerminal(record.Status) && !recordingTerminal(result.Status) {
				return nil
			}
			pendingRetry := record.ComparatorFetch
			*record = newOpenReviewRecording(job.JobID, job.admissionID, submittedAt)
			if pendingRetry.RetryPending {
				record.ComparatorFetch = pendingRetry
			}
		}
		record.SubmittedAt = submittedAt
		alreadyTerminal := recordingTerminal(record.Status)
		budgetTrimmed := false
		findingsTrimmed := false
		findingsIntact := false
		for _, warning := range record.Warnings {
			if warning == openRecordingBudgetWarning {
				budgetTrimmed = true
			}
			if warning == openRecordingFindingsTruncatedWarning {
				findingsTrimmed = true
			}
			if warning == openRecordingFindingsIntactWarning {
				findingsIntact = true
			}
		}
		// The findings-truncated marker is not restored unconditionally:
		// when this path replaces the findings wholesale, the fit pass
		// recomputes the marker from the new findings. The delayed-
		// submission guard below keeps the old findings, so there the
		// marker is restored with them.
		record.Private = record.Private || input.private
		record.Repository = input.repository
		record.PullRequest = input.pullRequest
		record.PullRequestURL = input.pullRequestURL
		record.CommitSHA = input.commitSHA
		record.Mode = input.mode
		record.Contents = cloneContentsValue(input.contents)
		record.FilesReviewed = len(input.contents)
		record.Truncated = input.truncated
		admissionTruncated := input.truncated
		record.AdmissionTruncated = &admissionTruncated
		record.Truncation = cloneOpenReviewTruncation(input.truncation)
		record.Chunked = !isSinglePassContents(input.contents)
		record.Warnings = append([]string(nil), input.warnings...)
		if budgetTrimmed {
			markOpenRecordingBudgetTrimmed(record)
		}
		if findingsIntact {
			markOpenRecordingFindingsIntact(record)
		}
		if alreadyTerminal && !recordingTerminal(result.Status) {
			// The saved findings are kept, so their truncation marker
			// must stay with them and any restored intact marker for
			// the old findings goes away.
			if findingsTrimmed {
				markOpenRecordingFindingsTruncated(record)
				removeOpenRecordingWarning(record, openRecordingFindingsIntactWarning)
			}
			// The saved run's terminal state, findings, and stored
			// coverage are kept: a fast worker can finish a chunked
			// job before the handler's submission snapshot lands, and
			// the submit-time input never carries worker coverage.
			return nil
		}
		record.Coverage = cloneOpenReviewCoverage(input.coverage)
		record.Status = result.Status
		record.ModelStatus = result.ModelStatus
		record.Model = result.Model
		setRecordingFindings(record, result.Findings)
		// The replacement findings are intact unless the fit pass trims
		// them (which adds its own marker). Without this, a fitting
		// replacement after a budget trim would read as unknown. The
		// old record's truncated marker describes the old list, not
		// this replacement, so it must not suppress the intact marker.
		if budgetTrimmed {
			markOpenRecordingFindingsIntact(record)
		}
		if recordingTerminal(result.Status) && record.CompletedAt == nil {
			completed := job.completedAt.UTC()
			if completed.IsZero() {
				completed = r.clock().UTC()
			}
			record.CompletedAt = &completed
		}
		return nil
	})
	if errors.Is(err, errStaleOpenRecordingRun) {
		return
	}
	if err != nil {
		log.Printf("veriforge platform: could not record open review submission %s: %s", sanitizeJobIDForLog(result.JobID), sanitizeForLog(err.Error()))
		return
	}
	if recordingTerminal(result.Status) {
		r.goWork(func() {
			r.recordTerminalAttemptWithCreateAndTiming(job, result, 0, true, openRecordingTimingForJob(job))
		})
	}
}

func (r *openReviewRecorder) isCurrentAdmission(job ReviewJob) bool {
	if r == nil || r.orchestrator == nil || job.admissionID == 0 {
		return false
	}
	current, ok := r.orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	return ok && current.admissionID == job.admissionID
}

// markArchiveAcked records that the terminal archive write for an
// admission is durable. Readmission of a terminal job is gated on this
// acknowledgement so a completed replacement cannot be erased from
// lifecycle state before its archive write lands.
func (r *openReviewRecorder) markArchiveAcked(jobID string, admissionID uint64) {
	if r == nil || admissionID == 0 {
		return
	}
	r.archiveAckMu.Lock()
	defer r.archiveAckMu.Unlock()
	if r.archiveAcked == nil {
		r.archiveAcked = make(map[string]uint64)
	}
	if existing, ok := r.archiveAcked[jobID]; ok && existing != admissionID && !admissionNewerThan(admissionID, existing) {
		return
	}
	r.archiveAcked[jobID] = admissionID
}

func (r *openReviewRecorder) archiveAckedFor(jobID string, admissionID uint64) bool {
	if r == nil {
		return true
	}
	r.archiveAckMu.Lock()
	defer r.archiveAckMu.Unlock()
	return r.archiveAcked[jobID] == admissionID
}

func (r *openReviewRecorder) admissionReplaced(job ReviewJob) bool {
	if r == nil || r.orchestrator == nil || job.admissionID == 0 {
		return false
	}
	current, ok := r.orchestrator.job(scopedJobID(job.JobID, openReviewTenant))
	return ok && current.admissionID != job.admissionID
}

// sameFindingsIgnoringUnmappable reports whether the recovered findings are
// value-identical to the saved ones. The unexported lineUnmappable flag is
// ignored: it is derived provenance that never survives the recording's
// JSON round trip, so an archive copy recovered by a comparator retry
// differs from the saved findings in the flag alone.
func sameFindingsIgnoringUnmappable(saved, recovered []ReviewFinding) bool {
	if len(saved) != len(recovered) {
		return false
	}
	for i := range saved {
		left, right := saved[i], recovered[i]
		left.lineUnmappable, right.lineUnmappable = false, false
		if left != right {
			return false
		}
	}
	return true
}

func mergeRecordingJob(record *openReviewRecording, job ReviewJob, result ReviewResult, completedAt time.Time) {
	if record.AdmissionID == 0 {
		record.AdmissionID = job.admissionID
	}
	record.Status = result.Status
	record.Repository = job.Repository
	record.PullRequest = job.PullRequest
	if job.PullRequest != nil && strings.Count(job.Repository, "/") == 1 {
		record.PullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", job.Repository, *job.PullRequest)
	}
	record.CommitSHA = job.CommitSHA
	record.Mode = job.Mode
	record.ModelStatus = result.ModelStatus
	record.Model = result.Model
	// A comparator retry that recovers from the archive carries a copy
	// of the saved findings. When the supplied findings are identical to
	// the saved ones, their provenance is unchanged: preserve the saved
	// truncation/intact markers instead of relabeling already-trimmed
	// findings as intact. Only fresh findings get their marker
	// recomputed (the fit pass adds the truncated marker back if it has
	// to shorten them).
	archivedFindings := sameFindingsIgnoringUnmappable(record.Findings, result.Findings)
	savedUnmappable := append([]int(nil), record.UnmappableFindings...)
	setRecordingFindings(record, result.Findings)
	if archivedFindings {
		// The retry re-stores the saved findings verbatim, but the
		// archive round trip lost the in-memory lineUnmappable flags
		// the recomputation above reads, so it cleared every saved
		// marker. Keep the saved indexes — they describe this exact
		// findings list — filtered to the list's bounds.
		kept := record.UnmappableFindings[:0]
		for _, index := range savedUnmappable {
			if index >= 0 && index < len(record.Findings) {
				kept = append(kept, index)
			}
		}
		record.UnmappableFindings = kept
	}
	if !archivedFindings {
		removeOpenRecordingWarning(record, openRecordingFindingsTruncatedWarning)
		for _, warning := range record.Warnings {
			if warning == openRecordingBudgetWarning {
				markOpenRecordingFindingsIntact(record)
				break
			}
		}
	}
	if len(job.Contents) > 0 {
		record.Contents = cloneContentsValue(job.Contents)
		record.FilesReviewed = len(job.Contents)
		if !isSinglePassContents(job.Contents) {
			record.Chunked = true
		}
	}
	if record.CompletedAt == nil {
		completed := completedAt.UTC()
		record.CompletedAt = &completed
	}
	if record.ComparatorFetch.Status == "" {
		record.ComparatorFetch.Status = comparatorFetchPending
	}
}

func (r *openReviewRecorder) terminalLock(jobID string) *sync.Mutex {
	index := 0
	if len(jobID) >= 2 {
		if value, err := strconv.ParseUint(jobID[len(jobID)-2:], 16, 8); err == nil {
			index = int(value)
		}
	}
	return &r.terminalLocks[index]
}

func comparatorCollectionFinished(fetch openComparatorFetch) bool {
	return (fetch.Status == comparatorFetchSuccess || fetch.Status == comparatorFetchNotApplicable) && !fetch.RetryPending
}

func (r *openReviewRecorder) comparatorRetryWait(fetch openComparatorFetch) (time.Duration, bool) {
	if !fetch.RetryPending {
		return 0, false
	}
	if fetch.FetchedAt == nil || r.comparatorRetryDelay <= 0 {
		return 0, true
	}
	remaining := fetch.FetchedAt.Add(r.comparatorRetryDelay).Sub(r.clock().UTC())
	if remaining <= 0 {
		return 0, true
	}
	return remaining, true
}

func (r *openReviewRecorder) scheduleComparatorRetry(job ReviewJob, result ReviewResult, delay time.Duration) {
	if delay <= 0 || !r.beginWork() {
		return
	}
	key := fmt.Sprintf("%s:%d", job.JobID, job.admissionID)
	r.comparatorRetryMu.Lock()
	if r.comparatorRetries[key] {
		r.comparatorRetryMu.Unlock()
		r.endWork()
		return
	}
	r.comparatorRetries[key] = true
	r.comparatorRetryMu.Unlock()
	retryJob := cloneReviewJob(job)
	retryResult := result
	retryResult.Findings = cloneFindings(result.Findings)
	go func() {
		defer r.endWork()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.baseContext().Done():
			r.comparatorRetryMu.Lock()
			delete(r.comparatorRetries, key)
			r.comparatorRetryMu.Unlock()
			return
		}
		r.comparatorRetryMu.Lock()
		delete(r.comparatorRetries, key)
		r.comparatorRetryMu.Unlock()
		r.recordTerminalAttemptWithCreate(retryJob, retryResult, 0, false)
	}()
}

type openTerminalRetryState struct {
	attempts  int
	pending   bool
	exhausted bool
	cancelled bool
}

func terminalRetryOwnerKey(job ReviewJob) string {
	return fmt.Sprintf("%s:%d", job.JobID, job.admissionID)
}

func (r *openReviewRecorder) clearTerminalRetries(job ReviewJob) {
	key := terminalRetryOwnerKey(job)
	r.terminalRetryMu.Lock()
	if state := r.terminalRetries[key]; state != nil {
		state.cancelled = true
		state.pending = false
		delete(r.terminalRetries, key)
	}
	r.terminalRetryMu.Unlock()
}

func (r *openReviewRecorder) scheduleTerminalRetry(job ReviewJob, result ReviewResult, attempt int, create bool, timing *openRecordingTiming) {
	if r == nil || r.terminalRetryDelay <= 0 || !r.beginWork() {
		return
	}
	delay := r.terminalRetryDelay
	key := terminalRetryOwnerKey(job)
	r.terminalRetryMu.Lock()
	state := r.terminalRetries[key]
	if state == nil {
		state = &openTerminalRetryState{}
		r.terminalRetries[key] = state
	}
	if state.cancelled || state.exhausted || state.pending {
		r.terminalRetryMu.Unlock()
		r.endWork()
		return
	}
	if state.attempts >= maxOpenTerminalWriteRetries {
		state.exhausted = true
		r.terminalRetryMu.Unlock()
		r.endWork()
		return
	}
	state.attempts++
	state.pending = true
	r.terminalRetryMu.Unlock()
	retryJob := cloneReviewJob(job)
	retryResult := result
	retryResult.Findings = cloneFindings(result.Findings)
	go func() {
		defer r.endWork()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.baseContext().Done():
			r.terminalRetryMu.Lock()
			state.pending = false
			r.terminalRetryMu.Unlock()
			return
		}
		r.terminalRetryMu.Lock()
		if state.cancelled {
			r.terminalRetryMu.Unlock()
			return
		}
		state.pending = false
		r.terminalRetryMu.Unlock()
		r.recordTerminalAttemptWithCreateAndTiming(retryJob, retryResult, attempt, create, timing)
	}()
}

func (r *openReviewRecorder) recordTerminal(job ReviewJob, result ReviewResult) {
	r.recordTerminalAttempt(job, result, 0)
}

func (r *openReviewRecorder) recordTerminalAttempt(job ReviewJob, result ReviewResult, attempt int) {
	r.recordTerminalAttemptWithCreate(job, result, attempt, attempt == 0)
}

type openRecordingTiming struct {
	submittedAt time.Time
	completedAt time.Time
}

func openRecordingTimingForJob(job ReviewJob) *openRecordingTiming {
	if job.submittedAt.IsZero() && job.completedAt.IsZero() {
		return nil
	}
	return &openRecordingTiming{submittedAt: job.submittedAt, completedAt: job.completedAt}
}

func (r *openReviewRecorder) recordTerminalAttemptWithCreate(job ReviewJob, result ReviewResult, attempt int, create bool) {
	r.recordTerminalAttemptWithCreateAndTiming(job, result, attempt, create, nil)
}

func (r *openReviewRecorder) recordTerminalAttemptWithCreateAndTiming(job ReviewJob, result ReviewResult, attempt int, create bool, timing *openRecordingTiming) {
	if r == nil || !strings.HasPrefix(job.JobID, openReviewJobPrefix) || !recordingTerminal(result.Status) {
		return
	}
	if !r.beginWork() {
		return
	}
	defer r.endWork()
	lock := r.terminalLock(job.JobID)
	lock.Lock()
	defer lock.Unlock()
	if r.isClosed() {
		return
	}
	now := r.clock().UTC()
	submittedAt := now
	completedAt := now
	if timing == nil {
		timing = openRecordingTimingForJob(job)
	}
	if timing != nil {
		if !timing.submittedAt.IsZero() {
			submittedAt = timing.submittedAt.UTC()
		}
		if !timing.completedAt.IsZero() {
			completedAt = timing.completedAt.UTC()
		}
	}
	admitted := cloneOpenReviewJobMetadata(job.openInput)
	if r.orchestrator != nil {
		if metadata, ok := r.orchestrator.openInputMetadataForAdmission(scopedJobID(job.JobID, openReviewTenant), job.admissionID); ok {
			admitted = &metadata
		}
	}
	comparatorFetch := openComparatorFetch{}
	mutate := func(record *openReviewRecording) error {
		legacyAdmission := record.AdmissionID == 0 && job.admissionID != 0
		legacyTruncated := record.Truncated
		legacyWarnings := append([]string(nil), record.Warnings...)
		if legacyAdmission {
			pendingRetry := record.ComparatorFetch
			*record = newOpenReviewRecording(job.JobID, job.admissionID, submittedAt)
			if pendingRetry.RetryPending {
				record.ComparatorFetch = pendingRetry
			}
		} else {
			if timing != nil && record.AdmissionID == 0 {
				record.SubmittedAt = submittedAt
			}
		}
		if !sameOpenRecordingRun(*record, job) {
			// A recording admission can also be numerically newer when IDs
			// were reused across a lifecycle rollback; the live lifecycle
			// admission stays authoritative in that case. Only late work
			// that is no longer current is fenced by origin ordering.
			if record.AdmissionID != 0 && job.admissionID != 0 && admissionNewerThan(record.AdmissionID, job.admissionID) && !r.isCurrentAdmission(job) {
				return errStaleOpenRecordingRun
			}
			if r.admissionReplaced(job) {
				return errStaleOpenRecordingRun
			}
			if !r.isCurrentAdmission(job) {
				if record.AdmissionID == 0 || job.admissionID == 0 || !admissionNewerThan(job.admissionID, record.AdmissionID) {
					return errStaleOpenRecordingRun
				}
			}
			pendingRetry := record.ComparatorFetch
			*record = newOpenReviewRecording(job.JobID, job.admissionID, submittedAt)
			if pendingRetry.RetryPending {
				record.ComparatorFetch = pendingRetry
			}
		}
		mergeRecordingJob(record, job, result, completedAt)
		if admitted != nil {
			record.Private = record.Private || admitted.Private
			record.Truncated = admitted.Truncated
			admissionTruncated := admitted.Truncated
			record.AdmissionTruncated = &admissionTruncated
			record.Truncation = cloneOpenReviewTruncation(admitted.Truncation)
			record.Chunked = record.Chunked || admitted.Oversized
			record.Warnings = append([]string(nil), admitted.Warnings...)
			record.Coverage = cloneOpenReviewCoverage(admitted.Coverage)
			record.CitationsRun = admitted.CitationsRun
			record.CitationsVerified = admitted.CitationsVerified
			record.CitationsDropped = admitted.CitationsDropped
			record.BugBank = cloneBugBankMetadata(admitted.BugBank)
		} else if legacyAdmission {
			record.Truncated = legacyTruncated
			record.Warnings = legacyWarnings
		}
		comparatorFetch = record.ComparatorFetch
		return nil
	}
	// A fast worker can finish before the HTTP handler writes the submission
	// snapshot, so the first terminal update may create the record. Retries are
	// different: once their original record was evicted, recreating it would
	// lose the admitted input metadata and can displace newer recordings.
	exists, skipReason, err := r.updateTerminalWithSkipReason(job.JobID, create, job.admissionID, mutate)
	if errors.Is(err, errStaleOpenRecordingRun) {
		r.clearTerminalRetries(job)
		return
	}
	if err != nil {
		log.Printf("veriforge platform: could not record terminal open review %s: %s", sanitizeJobIDForLog(job.JobID), sanitizeForLog(err.Error()))
		r.scheduleTerminalRetry(job, result, attempt, create, timing)
		return
	}
	if !exists {
		if skipReason == openRecordingSkipIntentionalEviction {
			r.markArchiveAcked(job.JobID, job.admissionID)
		}
		return
	}
	r.markArchiveAcked(job.JobID, job.admissionID)
	if job.PullRequest == nil || strings.Count(job.Repository, "/") != 1 {
		_, updateErr := r.updateExisting(job.JobID, func(record *openReviewRecording) error {
			if !sameOpenRecordingRun(*record, job) {
				return errStaleOpenRecordingRun
			}
			record.ComparatorFetch.Status = comparatorFetchNotApplicable
			record.ComparatorFetch.Error = ""
			return nil
		})
		if errors.Is(updateErr, errStaleOpenRecordingRun) {
			return
		}
		if updateErr != nil {
			log.Printf("veriforge platform: could not finish comparator status for %s: %s", sanitizeJobIDForLog(job.JobID), sanitizeForLog(updateErr.Error()))
			r.scheduleTerminalRetry(job, result, attempt, false, timing)
		} else {
			r.clearTerminalRetries(job)
		}
		return
	}
	// Stored comparator comments feed missed-finding comparison only. They
	// never enter the bug bank automatically; export requires an explicit
	// confirmed adjudication (see missed_findings.go).
	if attempt == 0 && comparatorCollectionFinished(comparatorFetch) {
		r.clearTerminalRetries(job)
		return
	}
	if wait, pending := r.comparatorRetryWait(comparatorFetch); pending {
		if wait > 0 {
			r.scheduleComparatorRetry(job, result, wait)
			return
		}
	}
	parts := strings.SplitN(job.Repository, "/", 2)
	fetchKey := fmt.Sprintf("%s:%d", job.JobID, job.admissionID)
	r.comparatorFetchMu.Lock()
	if r.comparatorFetches[fetchKey] {
		r.comparatorFetchMu.Unlock()
		return
	}
	r.comparatorFetches[fetchKey] = true
	r.comparatorFetchMu.Unlock()
	ctx, cancel := context.WithTimeout(r.baseContext(), 45*time.Second)
	// The striped lock only serializes recorder state. GitHub's network latency
	// must not block terminal writes for unrelated recordings that share a stripe.
	lock.Unlock()
	comments, truncated, err := r.github.codeRabbitReviewComments(ctx, openPullRequest{Owner: parts[0], Repo: parts[1], Number: *job.PullRequest})
	cancel()
	lock.Lock()
	r.comparatorFetchMu.Lock()
	delete(r.comparatorFetches, fetchKey)
	r.comparatorFetchMu.Unlock()
	if r.isClosed() {
		return
	}
	fetchedAt := r.clock().UTC()
	status := comparatorFetchSuccess
	message := ""
	if err != nil {
		status = comparatorFetchFailed
		message = err.Error()
		var openErr *openAPIError
		if errors.As(err, &openErr) && openErr.code == "github_rate_limited" {
			status = comparatorFetchRateLimited
			message = "GitHub public rate limit was reached while fetching comparator comments"
		}
	}
	retryPending := false
	stored, updateErr := r.updateExisting(job.JobID, func(record *openReviewRecording) error {
		if !sameOpenRecordingRun(*record, job) {
			return errStaleOpenRecordingRun
		}
		retryPending = err == nil && len(comments) == 0 && !record.ComparatorFetch.RetryPending && maxOpenComparatorRetries > 0
		record.ComparatorFetch = openComparatorFetch{Status: status, FetchedAt: &fetchedAt, Error: message, Truncated: truncated, RetryPending: retryPending}
		if err == nil {
			record.ComparatorComments = append([]openComparatorComment(nil), comments...)
		}
		return nil
	})
	if errors.Is(updateErr, errStaleOpenRecordingRun) {
		return
	}
	if updateErr != nil {
		log.Printf("veriforge platform: could not store comparator comments for %s: %s", sanitizeJobIDForLog(job.JobID), sanitizeForLog(updateErr.Error()))
		r.scheduleTerminalRetry(job, result, attempt, false, timing)
		return
	}
	if !stored {
		return
	}
	r.clearTerminalRetries(job)
	if err == nil {
		if retryPending {
			r.scheduleComparatorRetry(job, result, r.comparatorRetryDelay)
		}
	}
}

func pythonNumberedLineToGitLine(content string, line int) (int, bool) {
	if line <= 1 {
		if line == 1 && content == "" {
			return 0, false
		}
		return line, true
	}
	logicalLine, gitLine := 1, 1
	runes := []rune(content)
	for index := 0; index < len(runes); index++ {
		width, advancesGit := 0, false
		switch runes[index] {
		case '\r':
			width = 1
			if index+1 < len(runes) && runes[index+1] == '\n' {
				width = 2
				advancesGit = true
			}
		case '\n':
			width = 1
			advancesGit = true
		case '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', '\u2028', '\u2029':
			width = 1
		}
		if width == 0 {
			continue
		}
		logicalLine++
		if advancesGit {
			gitLine++
		}
		if logicalLine == line {
			if index+width >= len(runes) {
				// The requested logical line is the empty tail after
				// the final break: it has no Git line in the excerpt.
				return 0, false
			}
			return gitLine, true
		}
		index += width - 1
	}
	// The requested line lies past the end of the excerpt: no Git line
	// corresponds to it, and returning the last line would invent one.
	return 0, false
}

func gitNumberedFindings(findings []ReviewFinding, contents []ReviewContentItem) []ReviewFinding {
	if len(findings) == 0 || len(contents) == 0 {
		return cloneFindings(findings)
	}
	byPath := make(map[string]string, len(contents))
	byRawPath := make(map[string]string, len(contents))
	ambiguousRaw := make(map[string]bool)
	ambiguous := make(map[string]bool)
	recorded := make([]string, 0, len(contents))
	for _, item := range contents {
		if existing, ok := byRawPath[item.Path]; ok && existing != item.Content {
			ambiguousRaw[item.Path] = true
		} else {
			byRawPath[item.Path] = item.Content
		}
		key := normalizeMissedPath(item.Path)
		recorded = append(recorded, key)
		if existing, ok := byPath[key]; ok && existing != item.Content {
			// Distinct recorded files can alias to one normalized key
			// (for example src\\main.go and src/main.go). Never
			// translate a line with another file's content.
			ambiguous[key] = true
			continue
		}
		byPath[key] = item.Content
	}
	resolveContent := func(file string) (string, bool) {
		// An exact raw spelling identifies its file even when another
		// recorded spelling aliases to the same normalized key.
		if content, ok := byRawPath[file]; ok && !ambiguousRaw[file] {
			return content, true
		}
		key := normalizeMissedPath(file)
		if ambiguous[key] {
			return "", false
		}
		if content, ok := byPath[key]; ok {
			return content, true
		}
		if strings.Contains(key, "/") {
			return "", false
		}
		// Bare names resolve only to a unique recorded suffix match
		// (an exact recorded root path already matched above).
		// Ambiguous keys still count as candidates: skipping one could
		// make a different file look uniquely resolved.
		match := ""
		for _, candidate := range recorded {
			if !strings.HasSuffix(candidate, "/"+key) {
				continue
			}
			if match != "" && match != candidate {
				return "", false
			}
			match = candidate
		}
		if match == "" || ambiguous[match] {
			return "", false
		}
		return byPath[match], true
	}
	out := cloneFindings(findings)
	for index := range out {
		content, ok := resolveContent(out[index].File)
		if ok && out[index].Line > 0 {
			if gitLine, mappable := pythonNumberedLineToGitLine(content, out[index].Line); mappable {
				out[index].Line = gitLine
			} else {
				// No Git line corresponds to this model line: report
				// the line as unknown and flag it so matchers do not
				// let this finding establish a match or coverage for a
				// located comment by token similarity alone.
				out[index].Line = 0
				out[index].lineUnmappable = true
			}
		}
	}
	return out
}

func reviewedLineCovered(content string, line int) bool {
	if content == "" || line < 1 {
		return false
	}
	lines := strings.Split(content, "\n")
	if strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}
	if line > len(lines) {
		return false
	}
	// Reconstructed diff excerpts use empty lines as placeholders for omitted
	// source. A nonblank line is therefore the only line certain to have been
	// visible to the reviewer; blank commented lines are conservatively not
	// promoted because they cannot carry executable defect evidence.
	return strings.TrimSpace(lines[line-1]) != ""
}

type githubReviewComment struct {
	ID               int64     `json:"id"`
	Body             string    `json:"body"`
	Path             string    `json:"path"`
	Line             *int      `json:"line"`
	OriginalLine     *int      `json:"original_line"`
	DiffHunk         string    `json:"diff_hunk"`
	OriginalDiffHunk string    `json:"original_diff_hunk"`
	Side             string    `json:"side"`
	OriginalSide     string    `json:"original_side"`
	HTMLURL          string    `json:"html_url"`
	CommitID         string    `json:"commit_id"`
	OriginalCommitID string    `json:"original_commit_id"`
	CreatedAt        time.Time `json:"created_at"`
	User             struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c *githubOpenClient) codeRabbitReviewComments(ctx context.Context, pr openPullRequest) ([]openComparatorComment, bool, error) {
	comments := []openComparatorComment{}
	truncated := false
	for page := 1; page <= maxOpenComparatorPages; page++ {
		requestURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d/comments?per_page=100&page=%d", pr.Owner, pr.Repo, pr.Number, page)
		body, err := c.get(ctx, requestURL, maxOpenRecordingBytes)
		if err != nil {
			return nil, truncated, err
		}
		var pageComments []githubReviewComment
		if err := json.Unmarshal(body, &pageComments); err != nil {
			return nil, truncated, fmt.Errorf("decode comparator comments: %w", err)
		}
		for _, comment := range pageComments {
			if comment.User.Login != codeRabbitAuthor {
				continue
			}
			text, bodyTruncated := clampRecordingText(comment.Body, maxComparatorCommentChars)
			rawHunk := comment.OriginalDiffHunk
			if rawHunk == "" {
				rawHunk = comment.DiffHunk
			}
			hunk, hunkTruncated := clampRecordingText(rawHunk, maxComparatorCommentChars)
			truncated = truncated || bodyTruncated || hunkTruncated
			line := 0
			if comment.OriginalLine != nil {
				line = *comment.OriginalLine
			} else if comment.Line != nil {
				line = *comment.Line
			}
			sha := comment.OriginalCommitID
			if sha == "" {
				sha = comment.CommitID
			}
			side := comment.OriginalSide
			if side == "" {
				side = comment.Side
			}
			bodyTruncatedValue := bodyTruncated
			comments = append(comments, openComparatorComment{ID: comment.ID, Author: comment.User.Login, Path: comment.Path, Line: line, Side: side, Body: text, BodyTruncated: &bodyTruncatedValue, DiffHunk: hunk, HTMLURL: comment.HTMLURL, CommitSHA: sha, CreatedAt: comment.CreatedAt})
		}
		if len(pageComments) < 100 {
			return comments, truncated, nil
		}
	}
	return comments, true, nil
}
