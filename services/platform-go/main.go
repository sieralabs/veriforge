package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/outcomebank"
)

// maxReviewBodyBytes bounds the authenticated review submission body. It is
// raised to 8 MiB for the chunked large-diff path: a chunked job can carry
// up to 2,000,000 content characters, and JSON escaping can roughly
// quadruple them, which aligns with maxGitHubDiffBytes (8 MiB).
const maxReviewBodyBytes int64 = 8 << 20

const (
	// maxReviewContents / maxReviewContentChars / maxReviewTotalContentChars
	// are the per-call caps sized for the Ember 500k-token context window:
	// 400,000 characters of code is roughly 100-130k tokens, and with the
	// system prompt plus the 130k max_tokens output budget the worst-case
	// call stays well inside 500k tokens. Mirrored in the AI service
	// (MAX_FILES / MAX_FILE_CHARS / MAX_TOTAL_CHARS in
	// ai-python/model_adapter.py and MAX_CONTENT_FILES /
	// MAX_CONTENT_CHARS_PER_FILE / MAX_CONTENT_CHARS_TOTAL in server.py).
	// The chunked admission caps (maxChunkedReviewTotalContentChars /
	// maxChunkedReviewChunks) are unchanged.
	maxReviewContents         = 50
	maxReviewContentPathChars = 512
	maxReviewContentChars     = 200000
	// maxReviewTotalContentChars is the aggregate budget shared with the AI
	// service (400,000 on both sides).
	// Enforcing it at admission prevents accepted jobs that the model
	// adapter would reject before analysis.
	maxReviewTotalContentChars = 400000
	maxReviewContextFiles      = 20
	maxReviewContextFileChars  = 100000
	maxReviewContextTotalChars = 200000
	maxReviewDiffContextChars  = 65536
)

var platformMetrics = NewMetrics()

type JobState string

const (
	StateQueued    JobState = "queued"
	StateRunning   JobState = "running"
	StateCompleted JobState = "completed"
	StateFailed    JobState = "failed"
	StateCancelled JobState = "cancelled"
)

type RetryPolicy struct {
	MaxAttempts int
	Backoff     time.Duration
}

func (p RetryPolicy) normalize() RetryPolicy {
	if p.MaxAttempts < 1 {
		p.MaxAttempts = 1
	}
	if p.Backoff < 0 {
		p.Backoff = 0
	}
	return p
}
func (p RetryPolicy) CanRetry(attempts int) bool { return attempts < p.normalize().MaxAttempts }

type ReviewJob struct {
	JobID                string         `json:"job_id"`
	Repository           string         `json:"repository"`
	PullRequest          *int           `json:"pull_request,omitempty"`
	CommitSHA            string         `json:"commit_sha"`
	Mode                 string         `json:"mode"`
	Files                []string       `json:"files,omitempty"`
	Contents             ReviewContents `json:"contents,omitempty"`
	ContextFiles         ReviewContents `json:"context_files,omitempty"`
	DiffContext          string         `json:"diff_context,omitempty"`
	BugBankHints         []BugBankHint  `json:"bug_bank_hints,omitempty"`
	contentKind          bugbank.ContentKind
	contentOriginalPaths []string
	admissionID          uint64
	openInput            *openReviewJobMetadata
	submittedAt          time.Time
	completedAt          time.Time
}

// ReviewContents carries source excerpts with a review job. Its decoder
// rejects an explicit JSON null while leaving an omitted field and an empty
// array valid, matching contracts/review-job.schema.json.
type ReviewContents []ReviewContentItem

func (contents *ReviewContents) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("contents must be an array")
	}
	var items []ReviewContentItem
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	*contents = items
	return nil
}

// ReviewContentItem carries one file's contents with a review job, matching
// the "contents" array in contracts/review-job.schema.json.
type ReviewContentItem struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// UnmarshalJSON requires both path and content to be present JSON strings,
// so a missing content field cannot masquerade as an explicitly empty
// excerpt. An explicitly empty string stays valid.
func (item *ReviewContentItem) UnmarshalJSON(data []byte) error {
	var raw struct {
		Path    *string `json:"path"`
		Content *string `json:"content"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if raw.Path == nil || raw.Content == nil {
		return errors.New("contents items must include path and content")
	}
	item.Path = *raw.Path
	item.Content = *raw.Content
	return nil
}

type ReviewFinding struct {
	Severity  string `json:"severity"`
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
	Title     string `json:"title"`
	Evidence  string `json:"evidence,omitempty"`
	Validated bool   `json:"validated"`
	// CitationVerified reports that the platform machine-checked the
	// finding's quoted evidence against the reviewed content lines (see
	// citation_verify.go). It is always serialized so consumers can rely
	// on its absence meaning the finding was not verified: only findings
	// whose citation matched the source are stored with it set.
	CitationVerified bool `json:"citation_verified"`
	// lineUnmappable marks a finding whose model line could not be
	// converted to a Git line (see gitNumberedFindings). It is set only
	// on converted in-memory copies and never serialized; matchers use
	// it to keep such findings from establishing matches or definite
	// coverage for located comments.
	lineUnmappable bool
}
type ReviewResult struct {
	JobID    string          `json:"job_id"`
	Status   JobState        `json:"status"`
	Findings []ReviewFinding `json:"findings"`
	// ModelStatus mirrors the AI service model_status field
	// (reviewed/skipped/failed) when the worker has completed the job.
	// It is empty for queued/running results submitted through the
	// platform and omitted from the JSON then.
	ModelStatus string `json:"model_status,omitempty"`
	// Model is the configured provider model identifier reported by the AI
	// service. It is internal provenance metadata only, not public result JSON.
	Model string `json:"-"`
	// CitationsVerified and CitationsDropped report the deterministic
	// citation-verification counts (see citation_verify.go) for a
	// completed job whose worker ran the verification. They are pointers
	// so a verification with zero counts still serializes them: a client
	// can tell a checked-empty review (0/0) from one that was never
	// checked. They stay nil — and omitted from the JSON — for queued,
	// running, or failed results and for completed jobs whose
	// verification did not run.
	CitationsVerified *int `json:"citations_verified,omitempty"`
	CitationsDropped  *int `json:"citations_dropped,omitempty"`
	// Warnings carries the response warnings for this result. Today that
	// is the citation-drop warning (a dropped citation is never silent);
	// it is empty — and omitted from the JSON — when verification ran
	// without dropping anything or did not run at all.
	Warnings []string `json:"warnings,omitempty"`
	// Truncation is the explicit partial-review metadata for this job:
	// whether the admitted input was truncated, why, and received versus
	// reviewed files/characters/chunks. Authenticated jobs reject
	// over-limit input instead of truncating, so theirs reports a
	// complete input; open/GitHub-App jobs carry the admission verdict.
	Truncation *openReviewTruncation `json:"truncation,omitempty"`
	// BugBank labels a completed review that received compressed production
	// bug-bank hints before the model call (bank-assisted tracing). Omitted
	// when retrieval is disabled or nothing cleared the similarity floor.
	BugBank *BugBankMetadata `json:"bug_bank,omitempty"`
}
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

// openReviewJobMetadata carries the admitted open-review input metadata in
// the lifecycle record (and on the job handed to finish listeners). Coverage
// is the chunked review coverage stored by the worker at completion or
// terminal failure; it is nil for single-pass jobs and until a worker
// finishes the job. The citation counts are kept outside Coverage so a
// single-pass job never grows stored coverage (its presence marks chunked
// recordings elsewhere): CitationsRun records that the worker ran
// deterministic citation verification for a completed job, with the kept and
// dropped counts next to it. Oversized records that the admitted input
// exceeded the single-pass limits and took the chunked path, so a fallback
// without stored coverage knows the input was chunked-scale even when the
// excerpts themselves are gone.
type openReviewJobMetadata struct {
	Private             bool                  `json:"private,omitempty"`
	Truncated           bool                  `json:"truncated,omitempty"`
	Truncation          *openReviewTruncation `json:"truncation,omitempty"`
	Warnings            []string              `json:"warnings,omitempty"`
	Coverage            *openReviewCoverage   `json:"coverage,omitempty"`
	Oversized           bool                  `json:"oversized,omitempty"`
	CitationsRun        bool                  `json:"citations_run,omitempty"`
	CitationsVerified   int                   `json:"citations_verified,omitempty"`
	CitationsDropped    int                   `json:"citations_dropped,omitempty"`
	BugBank             *BugBankMetadata      `json:"bug_bank,omitempty"`
	AuthenticatedUserID string                `json:"authenticated_user_id,omitempty"`
}

func cloneOpenReviewJobMetadata(in *openReviewJobMetadata) *openReviewJobMetadata {
	if in == nil {
		return nil
	}
	out := *in
	if in.Warnings != nil {
		out.Warnings = append([]string(nil), in.Warnings...)
	}
	out.Coverage = cloneOpenReviewCoverage(in.Coverage)
	out.Truncation = cloneOpenReviewTruncation(in.Truncation)
	out.BugBank = cloneBugBankMetadata(in.BugBank)
	return &out
}

type reviewRecord struct {
	openInput         *openReviewJobMetadata
	job               ReviewJob
	findings          []ReviewFinding
	state             JobState
	createdAt         time.Time
	attempts          int
	fingerprint       string
	generation        uint64
	updatedAt         time.Time
	durabilityPending bool
	// Pending finish outcome preserved after a persistence failure, so the
	// worker can retry saving it (without rerunning analysis) once storage
	// recovers. pendingState is empty when nothing is pending.
	pendingState       JobState
	pendingFindings    []ReviewFinding
	pendingGeneration  uint64
	pendingModelStatus string
	pendingModel       string
	// pendingCoverage preserves the chunk coverage of a pending finish
	// outcome so a retried persistence keeps the same coverage.
	pendingCoverage *openReviewCoverage
	// pendingCitations preserves the citation-verification counts of a
	// pending finish outcome so a retried persistence keeps the same
	// counts.
	pendingCitations *citationStats
	// pendingBugBank preserves the bank-assisted tracing metadata of a
	// pending finish outcome so a retried persistence keeps the same trace.
	pendingBugBank *BugBankMetadata
	// modelStatus records the AI model execution status stored when the
	// job completes, so the platform result carries the same field the
	// AI service returns. Empty until a worker finishes the job.
	modelStatus string
	model       string
	// admissionID is the immutable identity of this admission, assigned
	// once at submission and never changed by claim or retry. It is
	// persisted in the snapshot record so the committed baseline can
	// tell the admission that committed under a storage ID from a
	// later submission reusing that ID. The generation above stays a
	// separate per-attempt token.
	admissionID uint64
	// waitPins is process-local and protects a record from terminal-result
	// eviction while an open-review waiter is still observing this admission.
	waitPins int
}
type finishListener func(ReviewJob, ReviewResult, time.Time, time.Time)

type Orchestrator struct {
	mu                      sync.RWMutex
	jobs                    map[string]*reviewRecord
	idempotency             map[string]string
	owners                  map[string]string
	nextGeneration          uint64
	nextAdmission           uint64
	retry                   RetryPolicy
	store                   *fileLifecycleStore
	persistenceDirty        bool
	memoryMaxJobs           int
	memoryRetention         time.Duration
	maxRetainedContentBytes int64
	retainedContentBytes    int64
	capacityWarned          bool
	clock                   func() time.Time
	finishListeners         []finishListener
	openArchiveAcked        func(jobID string, admissionID uint64) bool
	lastClaimedPublic       bool
}

const (
	defaultMemoryMaxJobs   = 10000
	defaultMemoryRetention = 30 * time.Minute
	defaultDurableMaxJobs  = 1000
	// Durable terminal jobs are pruned after 24h by default (matching the
	// staging Compose value) so a file-backed store that nobody tuned
	// cannot fill up and start rejecting admissions. Operators can raise
	// or lower it with VERIFORGE_PLATFORM_RETENTION; an explicit 0 is the
	// documented opt-out that disables age-based cleanup.
	defaultDurableRetention        = 24 * time.Hour
	defaultMaxRetainedContentBytes = int64(128 << 20)
	// Storage usage at or above this fraction of either cap (job count or
	// retained content bytes) is surfaced as a warning in logs, /healthz,
	// and /metrics before the store is actually full.
	capacityWarningRatio = 0.8
)

var errTenantQuotaExceeded = errors.New("tenant quota exceeded")
var errTenantOwnership = errors.New("job belongs to a different tenant")
var errIdempotencyConflict = errors.New("idempotency key was used with a different request")
var errLifecycleCapacity = errors.New("lifecycle store capacity exceeded: no terminal jobs available to evict; retry after active jobs finish or raise VERIFORGE_PLATFORM_MAX_CONTENT_BYTES / VERIFORGE_PLATFORM_MAX_JOBS")

func NewOrchestrator(policy RetryPolicy) *Orchestrator {
	return NewBoundedOrchestrator(policy, defaultMemoryMaxJobs, defaultMemoryRetention)
}

func NewBoundedOrchestrator(policy RetryPolicy, maxJobs int, retention time.Duration) *Orchestrator {
	if maxJobs < 1 {
		maxJobs = defaultMemoryMaxJobs
	}
	if retention < 0 {
		retention = defaultMemoryRetention
	}
	return &Orchestrator{jobs: make(map[string]*reviewRecord), idempotency: make(map[string]string), owners: make(map[string]string), nextGeneration: 1, nextAdmission: 1, retry: policy.normalize(), store: nil, memoryMaxJobs: maxJobs, memoryRetention: retention, maxRetainedContentBytes: defaultMaxRetainedContentBytes, lastClaimedPublic: true}
}

// addFinishListener registers a process-local terminal-job observer. The
// listener is never part of durable lifecycle state and runs asynchronously
// after the terminal state has been committed.
func (o *Orchestrator) addFinishListener(listener finishListener) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.finishListeners = append(o.finishListeners, listener)
}

func (o *Orchestrator) now() time.Time {
	if o.store != nil {
		return o.store.now()
	}
	if o.clock != nil {
		return o.clock().UTC()
	}
	return time.Now().UTC()
}

// PersistenceOptions bounds the durable queue and controls terminal-job cleanup.
type PersistenceOptions struct {
	MaxJobs   int
	Retention time.Duration
	Now       func() time.Time
}

func NewPersistentOrchestrator(policy RetryPolicy, path string, options PersistenceOptions) (*Orchestrator, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("persistence path is required")
	}
	if options.MaxJobs < 1 {
		return nil, errors.New("max jobs must be positive")
	}
	store := &fileLifecycleStore{path: filepath.Clean(path), contentsPath: contentsPathFor(path), contentsDir: contentsDirFor(path), options: options}
	o := NewOrchestrator(policy)
	o.store = store
	if err := store.load(o); err != nil {
		store.clearLegacyContentsFileLocked()
		return nil, err
	}
	o.recomputeRetainedContentBytesLocked()
	// No startup prune here: the open-review recorder's archive
	// acknowledgement callback is wired after construction, and pruning
	// before that could delete a terminal public result whose archive
	// write was interrupted. Retention runs on the first access or
	// mutation instead, with the archive guard in place.
	return o, nil
}

func reviewJobForRecord(r *reviewRecord) ReviewJob {
	job := cloneReviewJob(r.job)
	job.admissionID = r.admissionID
	job.openInput = cloneOpenReviewJobMetadata(r.openInput)
	job.submittedAt = r.createdAt
	if r.state == StateCompleted || r.state == StateFailed || r.state == StateCancelled {
		job.completedAt = r.updatedAt
	}
	return job
}

func (o *Orchestrator) notifyFinishListenersLocked(r *reviewRecord) {
	if r.state != StateCompleted && r.state != StateFailed && r.state != StateCancelled {
		return
	}
	job := reviewJobForRecord(r)
	result := resultFor(r)
	for _, listener := range o.finishListeners {
		go listener(job, result, r.createdAt, r.updatedAt)
	}
}

type terminalJobSnapshot struct {
	job       ReviewJob
	result    ReviewResult
	createdAt time.Time
	updatedAt time.Time
}

func (o *Orchestrator) terminalSnapshotsForTenant(tenant string) []terminalJobSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	snapshots := make([]terminalJobSnapshot, 0)
	for id, record := range o.jobs {
		if o.owners[id] != tenant || (record.state != StateCompleted && record.state != StateFailed && record.state != StateCancelled) {
			continue
		}
		snapshots = append(snapshots, terminalJobSnapshot{job: reviewJobForRecord(record), result: resultFor(record), createdAt: record.createdAt, updatedAt: record.updatedAt})
	}
	return snapshots
}

func validTransition(from, to JobState) bool {
	switch from {
	case StateQueued:
		return to == StateRunning || to == StateCancelled
	case StateRunning:
		return to == StateCompleted || to == StateFailed || to == StateCancelled
	case StateFailed:
		return to == StateQueued
	default:
		return false
	}
}
func (o *Orchestrator) transition(jobID string, to JobState) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous := o.captureState()
	o.pruneLocked()
	r, ok := o.jobs[jobID]
	if !ok {
		return errors.New("job not found")
	}
	if !validTransition(r.state, to) {
		return errors.New("invalid job state transition")
	}
	if r.state == StateFailed && to == StateQueued && !o.retry.CanRetry(r.attempts) {
		return errors.New("retry is not allowed")
	}
	if to == StateRunning {
		r.attempts++
		r.generation++
	}
	r.state = to
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
		} else {
			o.restoreState(previous)
		}
		return err
	}
	o.notifyFinishListenersLocked(r)
	return nil
}

func (o *Orchestrator) Submit(job ReviewJob, key string) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.submitLocked(job, key, fingerprint, "", nil, nil, false, false, false)
}

func scopedJobID(id, tenant string) string {
	if tenant == "" {
		return id
	}
	return tenant + "\x00" + id
}

func scopedIdempotencyKey(key, tenant string) string {
	if key == "" || tenant == "" {
		return key
	}
	return tenant + "\x00" + key
}

func (o *Orchestrator) submitLocked(job ReviewJob, key, fingerprint, tenant string, reserve func() error, openInput *openReviewJobMetadata, replayFingerprintMismatch bool, restartTerminal bool, pinForWait bool) (ReviewResult, bool, error) {
	state := o.captureState()
	committed := false
	defer func() {
		if !committed {
			nextAdmission := o.nextAdmission
			o.restoreState(state)
			// Admission IDs are not reused after a rolled-back
			// submission. The orphaned excerpt entry written by that
			// attempt can therefore stay immutable until cleanup removes
			// it, and a retry always writes a distinct entry.
			if nextAdmission > o.nextAdmission {
				o.nextAdmission = nextAdmission
			}
		}
	}()
	o.pruneLocked()
	storageKey := scopedIdempotencyKey(key, tenant)
	if key != "" {
		if existingID, ok := o.idempotency[storageKey]; ok {
			r := o.jobs[existingID]
			if r == nil {
				delete(o.idempotency, storageKey)
			} else {
				if tenant != "" {
					if owner, owned := o.owners[existingID]; !owned || owner != tenant {
						return ReviewResult{}, false, errTenantOwnership
					}
				}
				if r.fingerprint != fingerprint && !replayFingerprintMismatch {
					return ReviewResult{}, false, errIdempotencyConflict
				}
				publicOpenRestart := tenant == openReviewTenant && strings.HasPrefix(job.JobID, openReviewJobPrefix)
				if restartTerminal && publicOpenRestart && r.waitPins == 0 && (r.state == StateCompleted || r.state == StateFailed || r.state == StateCancelled) &&
					(o.openArchiveAcked == nil || o.openArchiveAcked(job.JobID, r.admissionID)) {
					oldBytes := reviewJobRetainedBytes(r.job, r.openInput)
					newBytes := reviewJobRetainedBytes(job, openInput)
					limit := o.maxRetainedContentBytes
					if limit < 1 {
						limit = defaultMaxRetainedContentBytes
					}
					if publicOpenRestart {
						limit -= openReservedAuthenticatedContentBytes(limit)
					}
					capacityExceeded := func() bool {
						return o.retainedContentBytes-oldBytes+newBytes > limit
					}
					// Prune-before-reject in both backends: evict the oldest
					// terminal public records (never queued/running work)
					// before refusing the restart for capacity.
					for capacityExceeded() {
						if !o.evictOldestTerminalExceptLocked(true, existingID) {
							return ReviewResult{}, false, errLifecycleCapacity
						}
					}
					now := o.now()
					o.nextGeneration = maxGeneration(o.nextGeneration, r.generation+1)
					o.retainedContentBytes -= oldBytes
					r.job = cloneReviewJob(job)
					r.openInput = cloneOpenReviewJobMetadata(openInput)
					r.state = StateQueued
					r.findings = nil
					r.createdAt = now
					r.updatedAt = now
					r.attempts = 0
					r.generation = o.nextGeneration
					o.nextGeneration++
					r.fingerprint = fingerprint
					r.admissionID = o.nextAdmission
					o.nextAdmission++
					r.modelStatus = ""
					r.model = ""
					r.pendingState = ""
					r.pendingFindings = nil
					r.pendingGeneration = 0
					r.pendingModelStatus = ""
					r.pendingModel = ""
					r.durabilityPending = false
					o.retainedContentBytes += newBytes
					if err := o.persistLocked(); err != nil {
						if isUncertainPersistence(err) {
							r.durabilityPending = true
							committed = true
						}
						return ReviewResult{}, false, err
					}
					committed = true
					if pinForWait {
						r.waitPins++
					}
					return resultFor(r), false, nil
				}
				if r.durabilityPending {
					if o.store != nil && o.store.snapshotPending {
						// The lifecycle snapshot may not have been
						// fully written or confirmed. Persist it
						// before acknowledging the replay; directory-only
						// confirmation is sufficient only after snapshot
						// replacement.
						if err := o.persistLocked(); err != nil {
							if isUncertainPersistence(err) {
								committed = true
							}
							return ReviewResult{}, false, err
						}
					} else if o.store != nil {
						if err := o.store.confirmDirectorySync(); err != nil {
							committed = true
							return ReviewResult{}, false, err
						}
					}
					r.durabilityPending = false
				}
				if o.persistenceDirty {
					if err := o.persistLocked(); err != nil {
						if isUncertainPersistence(err) {
							r.durabilityPending = true
							committed = true
						}
						return ReviewResult{}, false, err
					}
				}
				committed = true
				if pinForWait {
					r.waitPins++
				}
				return resultFor(r), true, nil
			}
		}
	}
	storageID := scopedJobID(job.JobID, tenant)
	if tenant != "" {
		for existingID, existing := range o.jobs {
			if existing.job.JobID == job.JobID && existingID != storageID {
				return ReviewResult{}, false, errTenantOwnership
			}
		}
	}
	if existing, exists := o.jobs[storageID]; exists {
		if tenant != "" && o.owners[storageID] != tenant {
			return ReviewResult{}, false, errTenantOwnership
		}
		_ = existing
		return ReviewResult{}, false, errors.New("job_id already exists")
	}
	if err := o.admissionCapacityLocked(tenant, job, openInput); err != nil {
		return ReviewResult{}, false, err
	}
	if reserve != nil {
		if err := reserve(); err != nil {
			return ReviewResult{}, false, err
		}
	}
	admittedAt := o.now()
	r := &reviewRecord{job: job, openInput: cloneOpenReviewJobMetadata(openInput), state: StateQueued, createdAt: admittedAt, generation: o.nextGeneration, fingerprint: fingerprint, admissionID: o.nextAdmission}
	o.nextGeneration++
	o.nextAdmission++
	r.updatedAt = admittedAt
	o.jobs[storageID] = r
	o.retainedContentBytes += reviewJobRetainedBytes(job, r.openInput)
	if tenant != "" {
		o.owners[storageID] = tenant
	}
	if key != "" {
		o.idempotency[storageKey] = storageID
	}
	o.checkCapacityWarningLocked()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
			committed = true
		}
		return ReviewResult{}, false, err
	}
	committed = true
	if pinForWait {
		r.waitPins++
	}
	return resultFor(r), false, nil
}
func (o *Orchestrator) Get(jobID string) (ReviewResult, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	r, ok := o.jobs[jobID]
	if !ok {
		return ReviewResult{}, false
	}
	return resultFor(r), true
}
func (o *Orchestrator) Transition(jobID string, to JobState) error { return o.transition(jobID, to) }
func (o *Orchestrator) Cancel(jobID string) error                  { return o.transition(jobID, StateCancelled) }
func (o *Orchestrator) Retry(jobID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous := o.captureState()
	committed := false
	defer func() {
		if !committed {
			o.restoreState(previous)
		}
	}()
	o.pruneLocked()
	r, ok := o.jobs[jobID]
	if !ok {
		return errors.New("job not found")
	}
	if r.state != StateFailed || !o.retry.CanRetry(r.attempts) {
		return errors.New("retry is not allowed")
	}
	r.state = StateQueued
	r.generation++
	// Stale coverage from the failed attempt must never describe the
	// retried run.
	clearRecordCoverage(r)
	r.updatedAt = o.now()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
			committed = true
		}
		return err
	}
	committed = true
	return nil
}
func (o *Orchestrator) Attempts(jobID string) (int, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	r, ok := o.jobs[jobID]
	if !ok {
		return 0, false
	}
	return r.attempts, true
}
func resultFor(r *reviewRecord) ReviewResult {
	findings := cloneFindings(r.findings)
	if findings == nil {
		findings = []ReviewFinding{}
	}
	result := ReviewResult{JobID: r.job.JobID, Status: r.state, Findings: findings, ModelStatus: r.modelStatus, Model: r.model}
	if r.openInput != nil && r.openInput.Truncation != nil {
		result.Truncation = cloneOpenReviewTruncation(r.openInput.Truncation)
	} else if r.openInput != nil && r.openInput.Truncated {
		result.Truncation = legacyTruncationFor(r.job.Contents, true)
	} else {
		result.Truncation = completeTruncationFor(r.job.Contents)
	}
	if r.openInput != nil {
		applyCitationResultFields(&result, r.openInput.CitationsRun, r.openInput.CitationsVerified, r.openInput.CitationsDropped)
		if r.state == StateCompleted && r.openInput.BugBank != nil && r.openInput.BugBank.Assisted {
			result.BugBank = cloneBugBankMetadata(r.openInput.BugBank)
		}
	}
	return result
}
func jobFingerprint(job ReviewJob) string {
	b, _ := json.Marshal(job)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorResponse{Error: ErrorDetail{Code: code, Message: message}})
}
func validateReviewJob(job ReviewJob) error {
	if job.JobID == "" || job.Repository == "" || job.CommitSHA == "" || job.Mode == "" {
		return errors.New("missing required review job field")
	}
	if utf8.RuneCountInString(job.CommitSHA) < 7 {
		return errors.New("commit_sha must be at least 7 characters")
	}
	if job.Mode != "review" && job.Mode != "security" && job.Mode != "qa" {
		return errors.New("mode must be one of review, security, or qa")
	}
	if job.PullRequest != nil && *job.PullRequest < 1 {
		return errors.New("pull_request must be at least 1")
	}
	if len(job.BugBankHints) > 0 {
		return errors.New("bug_bank_hints is worker-managed and cannot be submitted by clients")
	}
	if len(job.Contents) > maxReviewContents {
		return errors.New("contents must contain at most 50 items")
	}
	totalContentChars := 0
	seenPaths := make(map[string]bool, len(job.Contents))
	for _, item := range job.Contents {
		if pathLength := utf8.RuneCountInString(item.Path); pathLength < 1 || pathLength > maxReviewContentPathChars {
			return errors.New("contents path must be between 1 and 512 characters")
		}
		// The AI service rejects duplicate excerpt paths with HTTP 400, so
		// reject them at admission instead of queueing a job that would
		// fail identically on every worker attempt.
		if seenPaths[item.Path] {
			return errors.New("duplicate contents path")
		}
		seenPaths[item.Path] = true
		contentChars := utf8.RuneCountInString(item.Content)
		if contentChars > maxChunkedReviewTotalContentChars {
			return errors.New("contents content must be at most 2000000 characters")
		}
		totalContentChars += contentChars
		if totalContentChars > maxChunkedReviewTotalContentChars {
			return errors.New("contents total must be at most 2000000 characters")
		}
	}
	if err := validateReviewContextFiles(job.ContextFiles); err != nil {
		return err
	}
	if utf8.RuneCountInString(job.DiffContext) > maxReviewDiffContextChars {
		return errors.New("diff_context must be at most 65536 characters")
	}
	// A single-pass job keeps the exact old forwarded-size check: it is
	// still forwarded whole, so it must fit the AI service body limit
	// after JSON encoding. The incoming body size alone does not
	// guarantee that because escaping can expand the payload. The check
	// runs on the MASKED contents the worker dispatches: masking can grow
	// content ([REDACTED] markers are longer than the secrets they
	// replace, and standalone PEM blocks are only removed worker-side),
	// so an admitted job must not fail encode at dispatch. The stored job
	// keeps the raw contents.
	if isSinglePassContents(job.Contents) {
		masked := job
		masked.Contents = maskedReviewContents(job.Contents)
		masked.ContextFiles = maskedReviewContents(job.ContextFiles)
		masked.DiffContext = maskMultilineCredentials(job.DiffContext)
		if _, err := encodeReviewJobForAI(masked); err != nil {
			// Optional context_files / diff_context can be shed at dispatch if they
			// push a near-cap single-pass job past maxAIForwardedBytes.
			masked.ContextFiles = nil
			masked.DiffContext = ""
			if _, err := encodeReviewJobForAI(masked); err != nil {
				return errors.New("review job exceeds the maximum forwarded size")
			}
		}
		return nil
	}
	// An oversized job is reviewed chunk by chunk. The worker masks
	// multiline credentials BEFORE the chunk split (maskedReviewContents),
	// and the [REDACTED] markers can be longer than the secrets they
	// replace, so the admission checks must run on the masked contents: a
	// plan over the raw input can undercount the chunks the worker will
	// review and admit a job the worker then reviews only partially.
	// Masking is idempotent, so masking the dispatched contents again
	// changes nothing, and the raw contents are never mutated or stored.
	// The single-pass checks above stay on the raw input: a single-pass
	// job is forwarded whole and unmasked.
	masked := maskedReviewContents(job.Contents)
	plan := planJobChunks(masked)
	if len(plan) > maxChunkedReviewChunks {
		return fmt.Errorf("contents total must split into at most %d chunks; this input would need %d chunks", maxChunkedReviewChunks, len(plan))
	}
	jobPaths := make(map[string]bool, len(masked))
	for _, item := range masked {
		jobPaths[item.Path] = true
	}
	for index, chunk := range plan {
		if _, err := encodeReviewJobForAI(chunkSubJob(job, chunk, index, chunkSegmentAliases(chunk, index, jobPaths))); err != nil {
			return fmt.Errorf("chunk %d of the split review exceeds the maximum forwarded size", index+1)
		}
	}
	return nil
}
func decodeReviewJob(w http.ResponseWriter, r *http.Request) (ReviewJob, error) {
	var job ReviewJob
	if r.ContentLength > maxReviewBodyBytes {
		return job, &http.MaxBytesError{Limit: maxReviewBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxReviewBodyBytes))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&job); err != nil {
		return job, err
	}
	if err := validateReviewJob(job); err != nil {
		return job, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return job, err
	}
	return job, nil
}
func rejectTrailingJSON(buffered io.Reader, body io.Reader) error {
	for _, source := range []io.Reader{buffered, body} {
		var one [1]byte
		for {
			n, err := source.Read(one[:])
			if n == 1 && !isJSONWhitespace(one[0]) {
				return errors.New("request body must contain exactly one JSON value")
			}
			if err != nil {
				if err == io.EOF {
					break
				}
				return err
			}
		}
	}
	return nil
}
func isJSONWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n' || value == '\r'
}

func reviewsHandlerWith(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Authenticate before decoding: the body can now carry up to
		// maxReviewBodyBytes and validation plans chunks for oversized
		// jobs, so unauthenticated requests must never trigger that
		// work. Authenticate reads only headers. Authorize stays after
		// decoding because it needs job.Repository.
		principal, ok := authorizer.Authenticate(r)
		if !ok {
			writeDenied(w)
			return
		}
		job, err := decodeReviewJob(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				r.Body = http.NoBody
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "review job body exceeds the maximum size")
				return
			}
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_review_job", "review job request is invalid")
			return
		}
		if strings.HasPrefix(job.JobID, openReviewJobPrefix) {
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_review_job", "job_id prefix open- is reserved for open reviews")
			return
		}
		if !authorizer.Authorize(principal, "review_submit", r.Header.Get("X-Veriforge-Tenant"), job.Repository) {
			writeDenied(w)
			return
		}
		reserved := false
		result, duplicate, err := o.SubmitOwnedWithReservation(job, strings.TrimSpace(r.Header.Get("Idempotency-Key")), r.Header.Get("X-Veriforge-Tenant"), func() bool {
			reserved = authorizer.Reserve(principal, "review_submit", r.Header.Get("X-Veriforge-Tenant"), job.Repository)
			return reserved
		})
		if err != nil && reserved && !isUncertainPersistence(err) {
			authorizer.Release(r.Header.Get("X-Veriforge-Tenant"))
		}
		if errors.Is(err, errTenantQuotaExceeded) || errors.Is(err, errTenantOwnership) {
			writeDenied(w)
			return
		}
		if err != nil {
			if errors.Is(err, errLifecycleCapacity) {
				writeError(w, http.StatusConflict, "lifecycle_capacity_exceeded", err.Error())
			} else if errors.Is(err, errIdempotencyConflict) || strings.Contains(err.Error(), "job_id already exists") {
				writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
			} else {
				writeError(w, http.StatusServiceUnavailable, "review_unavailable", "review could not be durably queued")
			}
			return
		}
		if duplicate {
			writeJSON(w, http.StatusOK, result)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	}
}
func cancelHandler(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		tenant := r.Header.Get("X-Veriforge-Tenant")
		principal, authenticated := authorizer.Authenticate(r)
		if !authenticated || principal.TenantID != tenant {
			writeDenied(w)
			return
		}
		result, err := o.cancelOwned(id, tenant, principal, authorizer)
		if err != nil {
			if errors.Is(err, errTenantOwnership) {
				writeDenied(w)
			} else if err.Error() == "job not found" {
				writeError(w, 404, "job_not_found", err.Error())
			} else {
				writeError(w, 409, "invalid_transition", err.Error())
			}
			return
		}
		writeJSON(w, 200, result)
	}
}
func reviewStatusHandler(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		tenant := r.Header.Get("X-Veriforge-Tenant")
		principal, authenticated := authorizer.Authenticate(r)
		if !authenticated || principal.TenantID != tenant {
			writeDenied(w)
			return
		}
		result, repo, owner, ok := o.snapshotOwned(id, tenant)
		if !ok || owner != tenant {
			writeError(w, 404, "job_not_found", "job not found")
			return
		}
		if !authorizer.Authorize(principal, "review_read", tenant, repo) {
			writeDenied(w)
			return
		}
		writeJSON(w, 200, result)
	}
}

func (o *Orchestrator) waitPinCount(jobID string) int {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return 0
	}
	return r.waitPins
}

func (o *Orchestrator) unpinJobForWait(jobID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if r, ok := o.jobs[jobID]; ok && r.waitPins > 0 {
		r.waitPins--
	}
}

func (o *Orchestrator) snapshotOwned(id, tenant string) (ReviewResult, string, string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	r, ok := o.jobs[scopedJobID(id, tenant)]
	if !ok {
		return ReviewResult{}, "", "", false
	}
	return resultFor(r), r.job.Repository, o.owners[scopedJobID(id, tenant)], true
}

func (o *Orchestrator) openSnapshotOwned(id, tenant string) (ReviewResult, ReviewJob, openReviewJobMetadata, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	r, ok := o.jobs[scopedJobID(id, tenant)]
	if !ok || r.openInput == nil {
		return ReviewResult{}, ReviewJob{}, openReviewJobMetadata{}, false
	}
	metadata := openReviewJobMetadata{}
	if r.openInput != nil {
		metadata = *cloneOpenReviewJobMetadata(r.openInput)
	}
	// The admission ID lives on the record, not on the stored job, so it
	// must be stamped here: callers compare recording evidence against the
	// admission the reported result came from.
	job := cloneReviewJob(r.job)
	job.admissionID = r.admissionID
	return resultFor(r), job, metadata, true
}
func (o *Orchestrator) cancelOwned(id, tenant string, principal Principal, a *Authorizer) (ReviewResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := scopedJobID(id, tenant)
	prev := o.captureState()
	o.pruneLocked()
	r, ok := o.jobs[key]
	if !ok {
		return ReviewResult{}, errors.New("job not found")
	}
	if o.owners[key] != tenant {
		return ReviewResult{}, errTenantOwnership
	}
	if !a.Authorize(principal, "review_cancel", tenant, r.job.Repository) {
		return ReviewResult{}, errTenantOwnership
	}
	if !validTransition(r.state, StateCancelled) {
		return ReviewResult{}, errors.New("invalid job state transition")
	}
	r.state = StateCancelled
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
		} else {
			o.restoreState(prev)
		}
		return ReviewResult{}, err
	}
	o.notifyFinishListenersLocked(r)
	return resultFor(r), nil
}

func (o *Orchestrator) admissionUpperBound() uint64 {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.nextAdmission == 0 {
		return 0
	}
	return o.nextAdmission - 1
}

func (o *Orchestrator) reserveAdmissionID(next uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if next > o.nextAdmission && !admissionIDInDerivedRange(next) {
		o.nextAdmission = next
	}
}

func (o *Orchestrator) openInputMetadataForAdmission(jobID string, admissionID uint64) (openReviewJobMetadata, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok || r.openInput == nil || (admissionID != 0 && r.admissionID != admissionID) {
		return openReviewJobMetadata{}, false
	}
	return *cloneOpenReviewJobMetadata(r.openInput), true
}

func (o *Orchestrator) openInputMetadata(jobID string) (openReviewJobMetadata, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok || r.openInput == nil {
		return openReviewJobMetadata{}, false
	}
	return *cloneOpenReviewJobMetadata(r.openInput), true
}

func (o *Orchestrator) job(jobID string) (ReviewJob, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return ReviewJob{}, false
	}
	return reviewJobForRecord(r), true
}
func (o *Orchestrator) hasJobForTenant(jobID, tenant string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	_, ok := o.jobs[scopedJobID(jobID, tenant)]
	return ok
}
func (o *Orchestrator) SubmitOwned(job ReviewJob, key, tenant string) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	result, duplicate, err := o.submitLocked(job, key, fingerprint, tenant, nil, nil, false, false, false)
	return result, duplicate, err
}

func openInputMetadataValue(values []openReviewJobMetadata) *openReviewJobMetadata {
	if len(values) == 0 {
		return nil
	}
	return &values[0]
}

// SubmitOwnedDeterministic replays an existing non-terminal record when the
// deterministic key and job identity match even if re-fetched source excerpts
// differ. A terminal record is readmitted as a new run so an explicit
// resubmission refreshes the recording. It is for derived keys only;
// caller-supplied idempotency keys must keep strict payload fingerprint
// comparison.
func (o *Orchestrator) SubmitOwnedDeterministic(job ReviewJob, key, tenant string, openInput ...openReviewJobMetadata) (ReviewResult, bool, error) {
	result, _, _, duplicate, err := o.submitOwnedDeterministicSnapshot(job, key, tenant, false, openInput...)
	return result, duplicate, err
}

func (o *Orchestrator) SubmitOwnedDeterministicWithWaitPin(job ReviewJob, key, tenant string, openInput ...openReviewJobMetadata) (ReviewResult, bool, error) {
	result, _, _, duplicate, err := o.submitOwnedDeterministicSnapshot(job, key, tenant, true, openInput...)
	return result, duplicate, err
}

func (o *Orchestrator) SubmitOwnedDeterministicSnapshot(job ReviewJob, key, tenant string, openInput ...openReviewJobMetadata) (ReviewResult, ReviewJob, openReviewJobMetadata, bool, error) {
	return o.submitOwnedDeterministicSnapshot(job, key, tenant, false, openInput...)
}

func (o *Orchestrator) SubmitOwnedDeterministicWithWaitPinSnapshot(job ReviewJob, key, tenant string, openInput ...openReviewJobMetadata) (ReviewResult, ReviewJob, openReviewJobMetadata, bool, error) {
	return o.submitOwnedDeterministicSnapshot(job, key, tenant, true, openInput...)
}

func (o *Orchestrator) submitOwnedDeterministicSnapshot(job ReviewJob, key, tenant string, pinForWait bool, openInput ...openReviewJobMetadata) (ReviewResult, ReviewJob, openReviewJobMetadata, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	result, duplicate, err := o.submitLocked(job, key, fingerprint, tenant, nil, openInputMetadataValue(openInput), true, true, pinForWait)
	if err != nil {
		return result, ReviewJob{}, openReviewJobMetadata{}, duplicate, err
	}
	record := o.jobs[scopedJobID(job.JobID, tenant)]
	if record == nil {
		return result, ReviewJob{}, openReviewJobMetadata{}, duplicate, errors.New("admitted job missing")
	}
	metadata := openReviewJobMetadata{}
	if record.openInput != nil {
		metadata = *cloneOpenReviewJobMetadata(record.openInput)
	}
	return result, reviewJobForRecord(record), metadata, duplicate, nil
}

func (o *Orchestrator) SubmitOwnedWithReservation(job ReviewJob, key, tenant string, reserve func() bool) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	result, duplicate, err := o.submitLocked(job, key, fingerprint, tenant, func() error {
		if reserve == nil || reserve() {
			return nil
		}
		return errTenantQuotaExceeded
	}, nil, false, false, false)
	return result, duplicate, err
}
func (o *Orchestrator) owner(jobID string) (string, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if tenant, ok := o.owners[jobID]; ok {
		return tenant, true
	}
	for id, r := range o.jobs {
		if r.job.JobID == jobID {
			tenant, ok := o.owners[id]
			return tenant, ok
		}
	}
	return "", false
}
func (o *Orchestrator) delete(jobID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	state := o.captureState()
	if r, ok := o.jobs[jobID]; ok {
		o.nextGeneration = maxGeneration(o.nextGeneration, r.generation+1)
	}
	if r, ok := o.jobs[jobID]; ok {
		o.retainedContentBytes -= reviewJobRetainedBytes(r.job, r.openInput)
	}
	delete(o.jobs, jobID)
	delete(o.owners, jobID)
	for key, id := range o.idempotency {
		if id == jobID {
			delete(o.idempotency, key)
		}
	}
	if err := o.persistLocked(); err != nil {
		o.restoreState(state)
	}
}

func newHandlerWithAuthorizer(authorizer *Authorizer) http.Handler {
	return newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 3}), authorizer)
}

func newHandlerWithOrchestrator(o *Orchestrator, authorizer *Authorizer) http.Handler {
	userAccounts, err := newUserAccountServiceFromEnv()
	if err != nil {
		log.Printf("veriforge platform: %v", err)
		userAccounts = newUnavailableUserAccountService(err)
	}
	return newHandlerWithOrchestratorAndUsers(o, authorizer, userAccounts)
}

func newHandlerWithOrchestratorAndUsers(o *Orchestrator, authorizer *Authorizer, userAccounts *userAccountService) http.Handler {
	return newHandlerWithOrchestratorUsersAndOutcomes(o, authorizer, userAccounts, newOutcomeStoreFromEnv())
}

func newHandlerWithOrchestratorUsersAndOutcomes(o *Orchestrator, authorizer *Authorizer, userAccounts *userAccountService, outcomeStore *outcomebank.Store) http.Handler {
	return newHandlerWithOrchestratorUsersOutcomesAndRetriever(o, authorizer, userAccounts, outcomeStore, nil)
}

func newHandlerWithOrchestratorUsersOutcomesAndRetriever(o *Orchestrator, authorizer *Authorizer, userAccounts *userAccountService, outcomeStore *outcomebank.Store, retrieverFn func() *bugbank.Retriever) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"service": "platform-go", "status": "ok", "storage": o.storageStatus()})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"service": "platform-go", "status": "ready", "storage": o.storageStatus()})
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		snapshot := platformMetrics.Snapshot()
		snapshot["storage"] = o.storageStatus()
		writeJSON(w, http.StatusOK, snapshot)
	})
	webhookConfig := evalWebhookConfigFromEnv(o)
	var comparatorRecorder *evalRecorder
	if recorder, ok := webhookConfig.Recorder.(*evalRecorder); ok {
		comparatorRecorder = recorder
	}
	openReviews := newOpenReviewService(o)
	openReviews.setUserAccounts(userAccounts)
	codingAgent := newCodingAgentService(openReviews)
	bugReports := newBugReportService(openReviews)
	outcomeBank := newOutcomeBankService(outcomeStore, openReviews, authorizer, userAccounts)
	auditSvc := newAuditService(o, authorizer, openReviews, userAccounts)
	if retrieverFn != nil {
		auditSvc.retrieverFn = retrieverFn
	}
	outcomeBank.setAuditService(auditSvc)
	pocProver := newPocProverService(auditSvc)
	advisoryDedupe := newAdvisoryDedupeService(auditSvc)
	githubApp := newGitHubAppServiceFromEnv(openReviews)
	githubApp.setOutcomeBank(outcomeBank)
	// Missed-finding reads use the review_read authorization and mutations
	// use the owner/operator missed_adjudicate authorization, gated like the
	// other privileged review endpoints. There is no public mutation path.
	missed := newMissedService(openReviews.recorder, authorizer, missedEvalStore(comparatorRecorder), missedWriteMu(comparatorRecorder))
	mux.HandleFunc("GET /v1/missed-findings", missed.listHandler())
	mux.HandleFunc("GET /v1/missed-findings/queue", missed.queueHandler())
	mux.HandleFunc("POST /v1/missed-findings/{item_id}/adjudicate", missed.adjudicateHandler())
	mux.HandleFunc("POST /v1/missed-findings/{item_id}/export", missed.exportHandler())
	mux.HandleFunc("POST /v1/open/reviews", openReviews.submitHandler())
	mux.HandleFunc("GET /v1/open/reviews/{job_id}", openReviews.statusHandler())
	mux.HandleFunc("POST /v1/open/bug-reports", bugReports.submitHandler())
	mux.HandleFunc("GET /v1/open/bug-reports/{id}", bugReports.getHandler())
	mux.HandleFunc("POST /v1/open/coding/turns", codingAgent.submitTurnHandler())
	mux.HandleFunc("GET /v1/open/coding/turns/{job_id}", codingAgent.getTurnHandler())
	mux.HandleFunc("POST /v1/open/coding/run", codingAgent.runHandler())
	mux.HandleFunc("GET /v1/open/bank-stats", bankStatsHandlerWithOutcomes(outcomeBank))
	mux.HandleFunc("GET /v1/open/outcome-stats", outcomeBank.statsHandler())
	mux.HandleFunc("POST /v1/outcomes", outcomeBank.submitHandler())
	mux.HandleFunc("POST /v1/outcomes/bounty", outcomeBank.bountySubmitHandler())
	mux.HandleFunc("POST /v1/audits", auditSvc.submitHandler())
	mux.HandleFunc("POST /v1/audits/dedupe", advisoryDedupe.dedupeHandler())
	mux.HandleFunc("GET /v1/audits/{job_id}", auditSvc.statusHandler())
	mux.HandleFunc("POST /v1/audits/{job_id}/prove", pocProver.proveHandler())
	mux.HandleFunc("POST /v1/reviews", reviewsHandlerWith(o, authorizer))
	mux.HandleFunc("GET /v1/reviews/{job_id}", reviewStatusHandler(o, authorizer))
	mux.HandleFunc("POST /v1/reviews/{job_id}/cancel", cancelHandler(o, authorizer))
	mux.HandleFunc("POST /v1/webhooks/github", githubWebhookHandlerWithAuthorizer(o, authorizer, webhookConfig))
	mux.HandleFunc("POST /v1/webhooks/github-app", githubApp.webhookHandler())
	userAccounts.registerRoutes(mux)
	return observeMiddleware(platformMetrics, mux)
}

func orchestratorFromEnv() (*Orchestrator, error) {
	path := strings.TrimSpace(os.Getenv("VERIFORGE_PLATFORM_STATE_PATH"))
	if path == "" {
		// Deployments that mount the eval dataset directory (staging and
		// production compose) must not silently fall back to the in-memory
		// orchestrator: every container recreate would wipe submitted
		// review jobs, so a job ID returned by submit would 404 on poll.
		// Default the lifecycle state file into that durable directory.
		if dir := strings.TrimSpace(os.Getenv("VERIFORGE_EVAL_DATASET_DIR")); dir != "" {
			path = filepath.Join(dir, "platform-state.json")
		}
	}
	maxContentBytes := defaultMaxRetainedContentBytes
	if value := strings.TrimSpace(os.Getenv("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 1 {
			return nil, errors.New("VERIFORGE_PLATFORM_MAX_CONTENT_BYTES must be a positive integer")
		}
		maxContentBytes = parsed
	}
	if path == "" {
		o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
		o.maxRetainedContentBytes = maxContentBytes
		return o, nil
	}
	maxJobs := defaultDurableMaxJobs
	if value := strings.TrimSpace(os.Getenv("VERIFORGE_PLATFORM_MAX_JOBS")); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			return nil, errors.New("VERIFORGE_PLATFORM_MAX_JOBS must be a positive integer")
		}
		maxJobs = parsed
	}
	// Retention is ON by default for the durable store; only an explicit
	// VERIFORGE_PLATFORM_RETENTION=0 disables age-based cleanup.
	retention := defaultDurableRetention
	if value := strings.TrimSpace(os.Getenv("VERIFORGE_PLATFORM_RETENTION")); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil || parsed < 0 {
			return nil, errors.New("VERIFORGE_PLATFORM_RETENTION must be a non-negative duration")
		}
		retention = parsed
	}
	o, err := NewPersistentOrchestrator(RetryPolicy{MaxAttempts: 3}, path, PersistenceOptions{
		MaxJobs:   maxJobs,
		Retention: retention,
	})
	if err != nil {
		return nil, err
	}
	o.maxRetainedContentBytes = maxContentBytes
	o.mu.Lock()
	o.checkCapacityWarningLocked()
	o.mu.Unlock()
	return o, nil
}
func newHandler() http.Handler {
	a, _ := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	base := newHandlerWithAuthorizer(a)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer test-token")
		}
		if r.Header.Get("X-Veriforge-Tenant") == "" {
			r.Header.Set("X-Veriforge-Tenant", "test-tenant")
		}
		base.ServeHTTP(w, r)
	})
}
func main() {
	if status, handled := runEvalCLI(os.Args[1:]); handled {
		os.Exit(status)
	}
	port := 8080
	if configuredPort := os.Getenv("VERIFORGE_PLATFORM_PORT"); configuredPort != "" {
		parsedPort, err := strconv.Atoi(configuredPort)
		if err != nil || parsedPort < 1 || parsedPort > 65535 {
			log.Fatalf("VERIFORGE_PLATFORM_PORT must be an integer between 1 and 65535")
		}
		port = parsedPort
	}
	authorizer, err := AuthorizerFromEnv()
	if err != nil {
		log.Fatalf("platform authentication configuration error: %v", err)
	}
	orchestrator, err := orchestratorFromEnv()
	if err != nil {
		log.Fatalf("platform lifecycle configuration error: %v", err)
	}
	userAccounts, err := newUserAccountServiceFromEnv()
	if err != nil {
		log.Fatalf("platform user accounts configuration error: %v", err)
	}
	outcomeStore := newOutcomeStoreFromEnv()
	worker := newReviewWorkerFromEnv(orchestrator)
	worker.setOutcomeStore(outcomeStore)
	worker.start()
	server := &http.Server{Addr: ":" + strconv.Itoa(port), Handler: newHandlerWithOrchestratorUsersOutcomesAndRetriever(orchestrator, authorizer, userAccounts, outcomeStore, worker.currentBugBankRetriever), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second}
	log.Printf("veriforge platform listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}
