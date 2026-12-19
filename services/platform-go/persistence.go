package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const lifecycleSchemaVersion = 4

// derivedAdmissionIDHighBit keeps admission IDs derived for legacy lifecycle
// records in a range clear of the small sequential IDs assigned to new
// submissions.
const derivedAdmissionIDHighBit = uint64(1) << 63

type persistedLifecycle struct {
	SchemaVersion  int                         `json:"schema_version"`
	Jobs           map[string]*reviewRecordDTO `json:"jobs"`
	Idempotency    map[string]string           `json:"idempotency"`
	Owners         map[string]string           `json:"owners,omitempty"`
	NextGeneration uint64                      `json:"next_generation,omitempty"`
	NextAdmission  uint64                      `json:"next_admission,omitempty"`
}

// reviewRecordDTO is the lifecycle snapshot record. Source excerpts are
// stored in independent per-admission entries (see contentsDirFor) and are
// not rewritten on lifecycle-state changes; Job below carries the job
// metadata with its contents stripped. The full job is reattached at load.
type reviewRecordDTO struct {
	Job       ReviewJob              `json:"job"`
	OpenInput *openReviewJobMetadata `json:"open_input,omitempty"`
	Findings  []ReviewFinding        `json:"findings,omitempty"`
	// UnmappableFindings records the indexes into Findings whose line the
	// model could not map (ReviewFinding.lineUnmappable). The flag is
	// unexported and never serialized with the finding, so the snapshot
	// carries the affected indexes; they are re-applied to the restored
	// findings at load, and a restart between the completion persistence
	// and the terminal archive write keeps the recording's markers.
	UnmappableFindings []int    `json:"unmappable_findings,omitempty"`
	State              JobState `json:"state"`
	Attempts           int      `json:"attempts"`
	Fingerprint        string   `json:"fingerprint"`
	Generation         uint64   `json:"generation"`
	// AdmissionID identifies the admission itself: assigned once at
	// submission and stable through claim and retry, so a storage ID
	// reused by a later submission (which takes a fresh admission ID
	// from the same monotonic counter) never matches it. Zero on
	// records written before this field existed; those derive a
	// stable value from their fingerprint and generation at load.
	AdmissionID uint64    `json:"admission_id,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
	// ModelStatus persists the AI model_status recorded at completion.
	ModelStatus string `json:"model_status,omitempty"`
	// Model persists the provider model identifier reported at completion.
	Model string `json:"model,omitempty"`
	// HasContents records whether the job carries excerpts stored in an
	// independent contents entry. Queued and running jobs need them for
	// dispatch; terminal jobs keep them only for idempotent replay
	// fingerprinting, which is reconstructed from the in-memory job at load.
	HasContents bool `json:"has_contents,omitempty"`
}

const (
	maxOpenInputWarnings          = 32
	maxOpenInputWarningChars      = 1024
	maxOpenInputWarningTotalChars = 24576
)

func validateOpenReviewJobMetadata(metadata *openReviewJobMetadata) error {
	if metadata == nil {
		return nil
	}
	if len(metadata.Warnings) > maxOpenInputWarnings {
		return errors.New("open input warnings contain too many entries")
	}
	total := 0
	for _, warning := range metadata.Warnings {
		chars := utf8.RuneCountInString(warning)
		if chars > maxOpenInputWarningChars {
			return errors.New("open input warning is too long")
		}
		total += chars
	}
	if total > maxOpenInputWarningTotalChars {
		return errors.New("open input warnings are too long in total")
	}
	if metadata.CitationsVerified < 0 || metadata.CitationsDropped < 0 {
		return errors.New("open input citation counts must be non-negative")
	}
	if err := validateBugBankMetadata(metadata.BugBank); err != nil {
		return err
	}
	if err := validateOpenReviewTruncation(metadata.Truncation); err != nil {
		return err
	}
	return validateOpenReviewCoverage(metadata.Coverage)
}

// validateOpenReviewCoverage bounds a stored chunk coverage summary so a
// corrupt lifecycle snapshot or recording cannot leak impossible numbers
// into responses: counts are non-negative, reviewed plus failed chunks fit
// within the chunk total, the chunk total stays sane, and every failed
// index is within range in a bounded list.
func validateOpenReviewCoverage(coverage *openReviewCoverage) error {
	if coverage == nil {
		return nil
	}
	if coverage.ChunksTotal < 0 || coverage.ChunksReviewed < 0 || coverage.ChunksFailed < 0 || coverage.FilesTotal < 0 || coverage.FilesReviewed < 0 {
		return errors.New("open review coverage counts must be non-negative")
	}
	if (coverage.CitationsVerified != nil && *coverage.CitationsVerified < 0) || (coverage.CitationsDropped != nil && *coverage.CitationsDropped < 0) {
		return errors.New("open review coverage citation counts must be non-negative")
	}
	if coverage.ChunksTotal > maxOpenReviewCoverageChunks {
		return errors.New("open review coverage names too many chunks")
	}
	// Subtract instead of adding: with hostile snapshot integers the sum
	// could overflow past the total and bypass the check.
	if coverage.ChunksReviewed > coverage.ChunksTotal || coverage.ChunksFailed > coverage.ChunksTotal-coverage.ChunksReviewed {
		return errors.New("open review coverage reviewed and failed chunks exceed the chunk total")
	}
	if len(coverage.FailedChunks) > coverage.ChunksTotal {
		return errors.New("open review coverage failed chunk list exceeds the chunk total")
	}
	for _, index := range coverage.FailedChunks {
		if index < 0 || index >= coverage.ChunksTotal {
			return errors.New("open review coverage failed chunk index is out of range")
		}
	}
	return nil
}

// persistedContentEntry is one admission's immutable excerpt entry.
type persistedContentEntry struct {
	StorageID   string              `json:"storage_id"`
	AdmissionID uint64              `json:"admission_id"`
	Contents    []ReviewContentItem `json:"contents"`
	// ContextFiles and DiffContext are part of the job fingerprint, so
	// they must round-trip with the excerpts or a restored job can never
	// match its stored fingerprint (open diff reviews always carry a
	// DiffContext). Entries written before these fields existed decode
	// with them empty.
	ContextFiles []ReviewContentItem `json:"context_files,omitempty"`
	DiffContext  string              `json:"diff_context,omitempty"`
}

// jobHasPersistedExcerpts reports whether the job carries any excerpt
// payload that jobWithoutContents strips from the snapshot and that the
// content entry must therefore preserve for fingerprint reconstruction.
func jobHasPersistedExcerpts(job ReviewJob) bool {
	return len(job.Contents) > 0 || len(job.ContextFiles) > 0 || job.DiffContext != ""
}

// contentsPathFor returns the legacy monolithic sidecar path for a snapshot
// path. New snapshots never reference it; it is removed after migration.
func contentsPathFor(snapshotPath string) string {
	if strings.HasSuffix(snapshotPath, ".json") {
		return strings.TrimSuffix(snapshotPath, ".json") + ".contents.json"
	}
	return snapshotPath + ".contents.json"
}

// contentsDirFor returns the directory holding independent excerpt entries.
// Concatenating the complete snapshot path keeps the namespaces injective:
// paths such as state and state.json must not share excerpt cleanup.
func contentsDirFor(snapshotPath string) string {
	return snapshotPath + ".contents"
}

// contentsRefFor derives the immutable entry name for one admission. The
// storage ID is hashed because it can contain tenant separators and other
// bytes that are unsafe in a file name; the admission ID distinguishes a
// later submission that reuses the same storage ID after retention expiry.
func contentsRefFor(storageID string, admissionID uint64) string {
	sum := sha256.Sum256([]byte(storageID))
	return hex.EncodeToString(sum[:]) + fmt.Sprintf("-%016x.json", admissionID)
}

func (s *fileLifecycleStore) contentsEntryPath(storageID string, admissionID uint64) string {
	return filepath.Join(s.contentsDir, contentsRefFor(storageID, admissionID))
}

// jobWithoutContents returns the job metadata persisted in the snapshot.
func jobWithoutContents(job ReviewJob) ReviewJob {
	out := job
	out.Contents = nil
	out.ContextFiles = nil
	out.DiffContext = ""
	return out
}

// cloneContentsValue copies a contents slice for durable storage.
func cloneContentsValue(in []ReviewContentItem) []ReviewContentItem {
	if in == nil {
		return nil
	}
	out := make([]ReviewContentItem, len(in))
	copy(out, in)
	return out
}

type fileLifecycleStore struct {
	path          string
	contentsPath  string
	contentsDir   string
	options       PersistenceOptions
	syncDirectory func(string) error
	removeFile    func(string) error
	// contentsWritten tracks immutable excerpt entry names already made
	// durable, keyed by entry file name. Guarded by the orchestrator lock
	// (persistLocked/load run under it) and seeded at load time.
	contentsWritten map[string]bool
	// snapshotPending records that the most recent persist attempt did
	// not complete a full snapshot replacement (including directory
	// sync). While set, directory-only confirmation is not sufficient
	// to acknowledge a job: the snapshot must be written first.
	snapshotPending bool
	// legacyContentsFile holds the validated schema-2 sidecar open until
	// cleanup. The file descriptor pins its inode, so cleanup can tell a
	// same-named replacement apart from the file this store validated.
	legacyContentsFile *os.File
	// stateDirCreated records that this process created the state
	// directory, and stateDirParentSynced that its parent entry has been
	// synced since. Until the parent sync succeeds, later persists retry
	// it before either file write proceeds.
	stateDirCreated      bool
	stateDirParentSynced bool
}

// setPathForTest redirects the snapshot path. Callers in tests must hold
// the orchestrator lock (or otherwise synchronize with worker reads);
// production code never changes the path after construction.
func (s *fileLifecycleStore) setPathForTest(path string) {
	s.path = path
	s.contentsPath = contentsPathFor(path)
	s.contentsDir = contentsDirFor(path)
	s.clearLegacyContentsFileLocked()
}

func (s *fileLifecycleStore) now() time.Time {
	if s.options.Now != nil {
		return s.options.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *fileLifecycleStore) load(o *Orchestrator) error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		// Without a durable snapshot no entry can be referenced. Remove
		// interrupted writes opportunistically; a removal failure does
		// not affect an empty lifecycle and is retried by the first
		// successful persist.
		s.contentsWritten = make(map[string]bool)
		s.cleanupContentsBestEffortLocked(make(map[string]bool))
		return nil
	}
	if err != nil {
		return fmt.Errorf("read lifecycle snapshot: %w", err)
	}
	var snapshot persistedLifecycle
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return fmt.Errorf("decode lifecycle snapshot: %w", err)
	}
	if snapshot.SchemaVersion < 1 || snapshot.SchemaVersion > lifecycleSchemaVersion {
		return fmt.Errorf("unsupported lifecycle schema version %d", snapshot.SchemaVersion)
	}

	// Schema 1 snapshots embedded excerpts in each record. Schema 2 kept
	// them in the legacy monolithic sidecar. Schema 3 introduced
	// independent immutable entries; schema 4 adds open-input metadata.
	// Versions 3 and 4 read those entries below. Only the schema-2
	// migration may adopt and remove that sidecar: the same file name can
	// belong to another store,
	// so a leftover after an interrupted migration is retained rather than
	// guessed at from its shape alone.
	legacyContentsByID := make(map[string][]ReviewContentItem)
	if snapshot.SchemaVersion == 1 {
		for id, dto := range snapshot.Jobs {
			if dto != nil && len(dto.Job.Contents) > 0 {
				legacyContentsByID[id] = cloneContentsValue(dto.Job.Contents)
				dto.Job.Contents = nil
			}
		}
	} else if snapshot.SchemaVersion == 2 && s.contentsPath != "" {
		legacyFile, err := os.Open(s.contentsPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read lifecycle contents: %w", err)
		}
		if err == nil {
			sidecar, readErr := io.ReadAll(legacyFile)
			if readErr != nil {
				legacyFile.Close()
				return fmt.Errorf("read lifecycle contents: %w", readErr)
			}
			if contents, ok := decodeLegacyContents(sidecar); ok {
				legacyContentsByID = contents
				s.legacyContentsFile = legacyFile
			} else {
				legacyFile.Close()
			}
		}
	}

	for id, dto := range snapshot.Jobs {
		if dto == nil || (dto.Job.JobID != id && !strings.HasSuffix(id, "\x00"+dto.Job.JobID)) {
			return fmt.Errorf("invalid lifecycle record %q", id)
		}
		if dto.OpenInput != nil {
			// Sanitize persisted bug_bank tracing entries before strict
			// validation so unknown languages written by a newer binary cannot
			// fail snapshot load after a rollback.
			dto.OpenInput.BugBank = sanitizeStoredBugBankMetadata(dto.OpenInput.BugBank)
		}
		if err := validateOpenReviewJobMetadata(dto.OpenInput); err != nil {
			return fmt.Errorf("invalid lifecycle record %q open input metadata: %w", id, err)
		}
		job := dto.Job
		admissionID := dto.AdmissionID
		if admissionID == 0 {
			// Records written before admission IDs existed derive a stable
			// one from the identity inputs they did persist.
			admissionID = derivedAdmissionID(dto.Fingerprint, dto.Generation)
		}
		legacyContents, hasLegacyContents := legacyContentsByID[id]
		hasContents := dto.HasContents
		if snapshot.SchemaVersion == 1 {
			hasContents = hasLegacyContents
		}
		if hasContents {
			var stored []ReviewContentItem
			if snapshot.SchemaVersion >= 3 {
				entry, err := s.readContentEntryLocked(id, admissionID)
				if err != nil {
					return fmt.Errorf("lifecycle record %q excerpts are unavailable: %w", id, err)
				}
				stored = entry.Contents
				job.ContextFiles = cloneContentsValue(entry.ContextFiles)
				job.DiffContext = entry.DiffContext
			} else {
				if !hasLegacyContents || len(legacyContents) == 0 {
					return fmt.Errorf("lifecycle record %q has_contents but excerpts are missing from the contents sidecar", id)
				}
				stored = legacyContents
			}
			if len(stored) == 0 && len(job.ContextFiles) == 0 && job.DiffContext == "" {
				return fmt.Errorf("lifecycle record %q has_contents but excerpts are empty", id)
			}
			job.Contents = cloneContentsValue(stored)
			if dto.Fingerprint != "" && jobFingerprint(job) != dto.Fingerprint {
				if dto.State == StateCompleted || dto.State == StateFailed {
					// A terminal record only serves idempotent replay;
					// dropping it loses history, while failing load
					// downs the whole platform (observed 2026-12-19:
					// records written before ContextFiles/DiffContext
					// were persisted could never match). Queued and
					// running records stay fatal: their excerpts are
					// the work itself and a mismatch means corruption.
					log.Printf("veriforge platform: dropping terminal lifecycle record %q with fingerprint mismatch", sanitizeForLog(id))
					continue
				}
				return fmt.Errorf("lifecycle record %q excerpts do not match the stored fingerprint", id)
			}
		} else {
			job.Contents = nil
		}
		createdAt := dto.CreatedAt
		if createdAt.IsZero() {
			createdAt = dto.UpdatedAt
		}
		r := &reviewRecord{job: job, openInput: cloneOpenReviewJobMetadata(dto.OpenInput), findings: restoreUnmappableFindingFlags(cloneFindings(dto.Findings), dto.UnmappableFindings), state: dto.State, createdAt: createdAt, attempts: dto.Attempts, fingerprint: dto.Fingerprint, generation: dto.Generation, updatedAt: dto.UpdatedAt, modelStatus: dto.ModelStatus, model: dto.Model, admissionID: admissionID}
		if r.state == StateRunning {
			r.state = StateQueued
			r.generation++
			r.updatedAt = s.now()
		}
		o.jobs[id] = r
		if r.generation >= o.nextGeneration {
			o.nextGeneration = r.generation + 1
		}
	}
	for key, id := range snapshot.Idempotency {
		if _, ok := o.jobs[id]; ok {
			o.idempotency[key] = id
		}
	}
	if snapshot.NextGeneration > o.nextGeneration {
		o.nextGeneration = snapshot.NextGeneration
	}
	for id, tenant := range snapshot.Owners {
		if _, ok := o.jobs[id]; ok && tenant != "" {
			o.owners[id] = tenant
		}
	}
	// A counter persisted by an older build can sit in the derived
	// high-bit range after derived legacy admissions advanced it. Fresh
	// submissions must never be allocated from that range, or they would
	// be mistaken for restored legacy runs; sequential records and
	// recordings re-raise the counter below and at recorder startup.
	if snapshot.NextAdmission > o.nextAdmission && !admissionIDInDerivedRange(snapshot.NextAdmission) {
		o.nextAdmission = snapshot.NextAdmission
	}
	for _, r := range o.jobs {
		if !admissionIDInDerivedRange(r.admissionID) && r.admissionID >= o.nextAdmission {
			o.nextAdmission = r.admissionID + 1
		}
	}

	s.contentsWritten = make(map[string]bool)
	if snapshot.SchemaVersion >= 3 {
		for id, r := range o.jobs {
			if jobHasPersistedExcerpts(r.job) {
				s.contentsWritten[contentsRefFor(id, r.admissionID)] = true
			}
		}
		// A visible snapshot rename is durable only after its directory
		// sync. Do not remove entries it stops referencing before that
		// barrier: if the unlink persists but the rename does not, an
		// older snapshot can still need those entries. Cleanup is best
		// effort because unreferenced entries are never read again.
		syncDir := s.syncDirectory
		if syncDir == nil {
			syncDir = syncDirectory
		}
		if err := syncDir(filepath.Dir(s.path)); err != nil {
			log.Printf("veriforge platform: skipping lifecycle contents cleanup until the snapshot directory syncs: %s", sanitizeForLog(err.Error()))
		} else {
			s.cleanupContentsBestEffortLocked(referencedContentsForJobs(o.jobs))
		}
	}
	if o.pruneLocked() || snapshot.SchemaVersion != lifecycleSchemaVersion {
		if err := o.persistLocked(); err != nil {
			return fmt.Errorf("persist lifecycle migration or retention cleanup: %w", err)
		}
	}
	return nil
}

// ensureStateDirectoryLocked creates the state directory if needed.
// When this process creates it, the parent directory is synced so the
// new entry is durable before any file write inside it is acknowledged.
// A failed parent sync leaves stateDirParentSynced false and is retried
// on the next persist.
func (s *fileLifecycleStore) ensureStateDirectoryLocked() error {
	dirPath := filepath.Dir(s.path)
	info, err := os.Stat(dirPath)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("lifecycle directory %q is not a directory", dirPath)
		}
		if s.stateDirCreated && !s.stateDirParentSynced {
			return s.syncParentDirectoryLocked(dirPath)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect lifecycle directory: %w", err)
	}
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		return fmt.Errorf("create lifecycle directory: %w", err)
	}
	s.stateDirCreated = true
	return s.syncParentDirectoryLocked(dirPath)
}

func (s *fileLifecycleStore) syncParentDirectoryLocked(dirPath string) error {
	syncDir := s.syncDirectory
	if syncDir == nil {
		syncDir = syncDirectory
	}
	if err := syncDir(filepath.Dir(dirPath)); err != nil {
		return fmt.Errorf("sync lifecycle parent directory: %w", err)
	}
	s.stateDirParentSynced = true
	return nil
}

// persistLocked writes newly admitted excerpt entries first, then the
// lifecycle snapshot that references them. Because entry names include the
// admission ID and entries are immutable, a later admission writes only its
// own excerpts; state-only changes write no excerpts at all. Unreferenced
// entries are removed only after the replacement snapshot is durable.
func (s *fileLifecycleStore) persistLocked(o *Orchestrator) error {
	if s.contentsWritten == nil {
		s.contentsWritten = make(map[string]bool)
	}
	// Until a persist completes snapshot replacement and directory sync,
	// the snapshot must be treated as unwritten: a directory-only
	// confirmation can never acknowledge it.
	s.snapshotPending = true
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	ids := make([]string, 0, len(o.jobs))
	for id := range o.jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := o.jobs[id]
		if !jobHasPersistedExcerpts(r.job) {
			continue
		}
		ref := contentsRefFor(id, r.admissionID)
		if s.contentsWritten[ref] {
			continue
		}
		if err := s.writeContentEntryLocked(id, r.admissionID, r.job); err != nil {
			return err
		}
		s.contentsWritten[ref] = true
	}
	if err := s.writeSnapshotLocked(o); err != nil {
		return err
	}
	s.snapshotPending = false
	referenced := referencedContentsForJobs(o.jobs)
	s.cleanupContentsBestEffortLocked(referenced)
	for ref := range s.contentsWritten {
		if !referenced[ref] {
			delete(s.contentsWritten, ref)
		}
	}
	return nil
}

// writeSnapshotLocked atomically replaces the lifecycle snapshot
// (temp file, sync, rename, directory sync) with the jobs in o.
func (s *fileLifecycleStore) writeSnapshotLocked(o *Orchestrator) error {
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	snapshot := persistedLifecycle{SchemaVersion: lifecycleSchemaVersion, Jobs: make(map[string]*reviewRecordDTO, len(o.jobs)), Idempotency: make(map[string]string, len(o.idempotency)), Owners: make(map[string]string, len(o.owners)), NextGeneration: o.nextGeneration, NextAdmission: o.nextAdmission}
	for id, r := range o.jobs {
		hasContents := jobHasPersistedExcerpts(r.job)
		snapshot.Jobs[id] = &reviewRecordDTO{Job: jobWithoutContents(r.job), OpenInput: cloneOpenReviewJobMetadata(r.openInput), Findings: cloneFindings(r.findings), UnmappableFindings: unmappableFindingIndexes(r.findings), State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, Generation: r.generation, AdmissionID: r.admissionID, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt, ModelStatus: r.modelStatus, Model: r.model, HasContents: hasContents}
	}
	for key, id := range o.idempotency {
		if _, ok := o.jobs[id]; ok {
			snapshot.Idempotency[key] = id
		}
	}
	for id, tenant := range o.owners {
		if _, ok := o.jobs[id]; ok {
			snapshot.Owners[id] = tenant
		}
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return fmt.Errorf("encode lifecycle snapshot: %w", err)
	}
	dirPath := filepath.Dir(s.path)
	syncDir := s.syncDirectory
	if syncDir == nil {
		syncDir = syncDirectory
	}
	tmp, err := os.CreateTemp(dirPath, ".lifecycle-*.tmp")
	if err != nil {
		return fmt.Errorf("create lifecycle temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("protect lifecycle temporary file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write lifecycle snapshot: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync lifecycle snapshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		tmp.Close()
		return fmt.Errorf("close lifecycle snapshot: %w", err)
	}
	dirLock, err := lockLifecycleDirectory(dirPath)
	if err != nil {
		return fmt.Errorf("lock lifecycle directory for snapshot replacement: %w", err)
	}
	renameErr := os.Rename(tmpName, s.path)
	unlockLifecycleDirectory(dirLock)
	if renameErr != nil {
		return fmt.Errorf("replace lifecycle snapshot: %w", renameErr)
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle directory: %w", err)}
	}
	return nil
}

// derivedAdmissionID derives a stable admission ID for a record that
// was persisted before admission IDs existed, from the fingerprint
// and generation it froze at load. The high bit keeps derived values
// in their own range, clear of the small sequential IDs assigned to
// new admissions.
func derivedAdmissionID(fingerprint string, generation uint64) uint64 {
	sum := sha256.Sum256([]byte(fingerprint))
	return binary.BigEndian.Uint64(sum[:8]) | derivedAdmissionIDHighBit
}

// admissionIDInDerivedRange reports whether admissionID belongs to the
// high-bit range reserved for admissions derived from legacy lifecycle
// records rather than assigned to a new submission.
func admissionIDInDerivedRange(admissionID uint64) bool {
	return admissionID&derivedAdmissionIDHighBit != 0
}

// writeContentEntryLocked atomically writes one admission's immutable
// excerpt entry (temp file, sync, rename, directory sync). It never reads or
// rewrites any other admission's excerpts.
func (s *fileLifecycleStore) writeContentEntryLocked(storageID string, admissionID uint64, job ReviewJob) error {
	if admissionID == 0 {
		return errors.New("contents admission ID is zero")
	}
	data, err := json.Marshal(persistedContentEntry{StorageID: storageID, AdmissionID: admissionID, Contents: cloneContentsValue(job.Contents), ContextFiles: cloneContentsValue(job.ContextFiles), DiffContext: job.DiffContext})
	if err != nil {
		return fmt.Errorf("encode lifecycle contents entry: %w", err)
	}
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.contentsDir, 0o700); err != nil {
		return fmt.Errorf("create lifecycle contents directory: %w", err)
	}
	syncDir := s.syncDirectory
	if syncDir == nil {
		syncDir = syncDirectory
	}
	// Make the contents directory entry itself durable before creating a
	// file inside it.
	if err := syncDir(filepath.Dir(s.contentsDir)); err != nil {
		return fmt.Errorf("sync lifecycle contents parent directory: %w", err)
	}
	tmp, err := os.CreateTemp(s.contentsDir, ".contents-*.tmp")
	if err != nil {
		return fmt.Errorf("create lifecycle contents temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("protect lifecycle contents temporary file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write lifecycle contents entry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync lifecycle contents entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		tmp.Close()
		return fmt.Errorf("close lifecycle contents entry: %w", err)
	}
	if err := os.Rename(tmpName, s.contentsEntryPath(storageID, admissionID)); err != nil {
		return fmt.Errorf("replace lifecycle contents entry: %w", err)
	}
	if err := syncDir(s.contentsDir); err != nil {
		// The snapshot stage has not started, so this admission is
		// definitively absent from the durable snapshot even when the
		// renamed entry itself is durable. The caller may roll back and
		// retry with a fresh admission ID; the orphaned entry is removed
		// after a later snapshot is durable.
		return fmt.Errorf("sync lifecycle contents directory: %w", err)
	}
	return nil
}

// readContentEntryLocked reads and validates one immutable excerpt entry.
func (s *fileLifecycleStore) readContentEntryLocked(storageID string, admissionID uint64) (*persistedContentEntry, error) {
	data, err := os.ReadFile(s.contentsEntryPath(storageID, admissionID))
	if err != nil {
		return nil, fmt.Errorf("read lifecycle contents entry: %w", err)
	}
	var entry persistedContentEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, fmt.Errorf("decode lifecycle contents entry: %w", err)
	}
	if entry.StorageID != storageID || entry.AdmissionID != admissionID {
		return nil, errors.New("lifecycle contents entry identity mismatch")
	}
	if len(entry.Contents) == 0 && len(entry.ContextFiles) == 0 && entry.DiffContext == "" {
		return nil, errors.New("lifecycle contents entry is empty")
	}
	return &entry, nil
}

// referencedContentsForJobs returns the entry names referenced by the given
// snapshot job set.
func referencedContentsForJobs(jobs map[string]*reviewRecord) map[string]bool {
	referenced := make(map[string]bool)
	for id, r := range jobs {
		if jobHasPersistedExcerpts(r.job) && r.admissionID != 0 {
			referenced[contentsRefFor(id, r.admissionID)] = true
		}
	}
	return referenced
}

func (s *fileLifecycleStore) cleanupContentsBestEffortLocked(referenced map[string]bool) {
	if err := s.cleanupContentsLocked(referenced); err != nil {
		log.Printf("veriforge platform: could not clean unreferenced lifecycle contents: %s", sanitizeForLog(err.Error()))
	}
}

// decodeLegacyContents accepts only the schema-2 monolithic sidecar
// shape. A lifecycle snapshot can use the same file name, so unknown
// top-level fields such as schema_version must reject it before cleanup
// is allowed to remove it.
func decodeLegacyContents(data []byte) (map[string][]ReviewContentItem, bool) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || len(fields) != 1 {
		return nil, false
	}
	rawContents, ok := fields["contents"]
	if !ok || len(rawContents) == 0 {
		return nil, false
	}
	var contents map[string][]ReviewContentItem
	if err := json.Unmarshal(rawContents, &contents); err != nil || contents == nil {
		return nil, false
	}
	return contents, true
}

func (s *fileLifecycleStore) clearLegacyContentsFileLocked() {
	if s.legacyContentsFile != nil {
		s.legacyContentsFile.Close()
		s.legacyContentsFile = nil
	}
}

// lockLifecycleDirectory serializes snapshot replacement with legacy
// sidecar removal for every cooperative store using the same directory.
// The directory itself is locked, avoiding another colliding file name.
func lockLifecycleDirectory(dirPath string) (*os.File, error) {
	lock, err := os.Open(dirPath)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func unlockLifecycleDirectory(lock *os.File) {
	if lock == nil {
		return
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	lock.Close()
}

// cleanupContentsLocked removes excerpt entries not referenced by the
// durable snapshot represented in referenced. It runs only after that
// snapshot replacement is durable. Temporary files and a legacy sidecar
// owned by this migration are never referenced by a schema-3 snapshot and
// are removed too.
func (s *fileLifecycleStore) cleanupContentsLocked(referenced map[string]bool) error {
	var firstErr error
	remember := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	removeFile := s.removeFile
	if removeFile == nil {
		removeFile = os.Remove
	}
	entries, err := os.ReadDir(s.contentsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		remember(fmt.Errorf("read lifecycle contents directory: %w", err))
	}
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() || referenced[entry.Name()] {
				continue
			}
			if err := removeFile(filepath.Join(s.contentsDir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				remember(fmt.Errorf("remove unreferenced lifecycle contents entry: %w", err))
			}
		}
	}
	remember(s.removeLegacyContentsLocked())
	return firstErr
}

// removeLegacyContentsLocked removes only the exact sidecar inode validated
// by this store. Snapshot replacement takes the same directory lock, so a
// cooperative replacement cannot interleave between the identity check and
// removal; if replacement happened before the lock, the path is left alone.
func (s *fileLifecycleStore) removeLegacyContentsLocked() error {
	if s.contentsPath == "" || s.legacyContentsFile == nil {
		return nil
	}
	dirLock, err := lockLifecycleDirectory(filepath.Dir(s.path))
	if err != nil {
		return fmt.Errorf("lock lifecycle directory for legacy contents cleanup: %w", err)
	}
	defer unlockLifecycleDirectory(dirLock)

	current, err := os.Stat(s.contentsPath)
	if errors.Is(err, os.ErrNotExist) {
		s.clearLegacyContentsFileLocked()
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect legacy lifecycle contents sidecar: %w", err)
	}
	owned, err := s.legacyContentsFile.Stat()
	if err != nil {
		return fmt.Errorf("inspect owned lifecycle contents sidecar: %w", err)
	}
	if !os.SameFile(owned, current) {
		s.clearLegacyContentsFileLocked()
		return nil
	}
	removeFile := s.removeFile
	if removeFile == nil {
		removeFile = os.Remove
	}
	if err := removeFile(s.contentsPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.clearLegacyContentsFileLocked()
			return nil
		}
		return fmt.Errorf("remove legacy lifecycle contents sidecar: %w", err)
	}
	s.clearLegacyContentsFileLocked()
	return nil
}

func (s *fileLifecycleStore) confirmDirectorySync() error {
	syncDir := s.syncDirectory
	if syncDir == nil {
		syncDir = syncDirectory
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return &uncertainPersistenceError{err: fmt.Errorf("confirm lifecycle directory sync: %w", err)}
	}
	return nil
}

func (o *Orchestrator) persistLocked() error {
	if o.store == nil {
		return nil
	}
	if err := o.store.persistLocked(o); err != nil {
		return err
	}
	o.persistenceDirty = false
	return nil
}

func (o *Orchestrator) evictableMemoryRecord(r *reviewRecord) bool {
	if r.state == StateCompleted || r.state == StateCancelled {
		return true
	}
	return r.state == StateFailed && !o.retry.CanRetry(r.attempts)
}

func (o *Orchestrator) removeRecordLocked(id string, r *reviewRecord) {
	if o.store != nil {
		o.persistenceDirty = true
	}
	o.nextGeneration = maxGeneration(o.nextGeneration, r.generation+1)
	o.retainedContentBytes -= reviewJobRetainedBytes(r.job, r.openInput)
	delete(o.jobs, id)
	delete(o.owners, id)
	for key, mappedID := range o.idempotency {
		if mappedID == id {
			delete(o.idempotency, key)
		}
	}
}

func (o *Orchestrator) pruneLocked() bool {
	if o.store != nil {
		if o.store.options.Retention <= 0 {
			return false
		}
		pruned := false
		cutoff := o.store.now().Add(-o.store.options.Retention)
		for id, r := range o.jobs {
			if r.waitPins == 0 && !r.durabilityPending && !o.archiveProtectedLocked(id, r) && o.evictableMemoryRecord(r) && !r.updatedAt.After(cutoff) {
				pruned = true
				o.persistenceDirty = true
				o.removeRecordLocked(id, r)
			}
		}
		return pruned
	}
	if o.memoryRetention <= 0 {
		return false
	}
	// Age-based eviction applies only to terminal records. Queued and
	// running jobs are accepted work: deleting them on a poll would lose
	// reviews that have not run yet. They are bounded instead by the
	// admission capacity in admissionCapacityLocked, which only evicts
	// terminal records.
	pruned := false
	cutoff := o.now().Add(-o.memoryRetention)
	for id, r := range o.jobs {
		if r.waitPins == 0 && !r.durabilityPending && !o.archiveProtectedLocked(id, r) && o.evictableMemoryRecord(r) && !r.updatedAt.After(cutoff) {
			pruned = true
			o.removeRecordLocked(id, r)
		}
	}
	return pruned
}

func isPublicOpenReviewRecord(owner string, r *reviewRecord) bool {
	return owner == openReviewTenant && r.openInput != nil && strings.HasPrefix(r.job.JobID, openReviewJobPrefix)
}

// archiveProtectedLocked reports whether a terminal public open-review
// record must be retained because the recorder has not yet acknowledged
// durable ownership of its archive. Deleting it first (retention prune
// or capacity eviction) would make archive recovery after a restart
// impossible. A nil callback (no recorder configured) counts as
// acknowledged, matching the restart-terminal path.
func (o *Orchestrator) archiveProtectedLocked(id string, r *reviewRecord) bool {
	return isPublicOpenReviewRecord(o.owners[id], r) && o.openArchiveAcked != nil && !o.openArchiveAcked(r.job.JobID, r.admissionID)
}

func (o *Orchestrator) evictOldestTerminalLocked(publicOnly bool) bool {
	return o.evictOldestTerminalExceptLocked(publicOnly, "")
}

func (o *Orchestrator) evictOldestTerminalExceptLocked(publicOnly bool, excludeID string) bool {
	var oldestID string
	var oldest time.Time
	for id, r := range o.jobs {
		if id == excludeID || r.waitPins > 0 || r.durabilityPending || o.archiveProtectedLocked(id, r) || !o.evictableMemoryRecord(r) {
			continue
		}
		if publicOnly && !isPublicOpenReviewRecord(o.owners[id], r) {
			continue
		}
		// Oldest terminal record first; storage ID breaks updated_at ties
		// so eviction order is deterministic.
		if oldestID == "" || r.updatedAt.Before(oldest) || (r.updatedAt.Equal(oldest) && id < oldestID) {
			oldestID = id
			oldest = r.updatedAt
		}
	}
	if oldestID == "" {
		return false
	}
	log.Printf("veriforge platform: storage capacity pressure: evicting oldest terminal job %s (retained_content_bytes=%d max_content_bytes=%d jobs=%d)", sanitizeForLog(oldestID), o.retainedContentBytes, o.contentLimitLocked(), len(o.jobs))
	o.removeRecordLocked(oldestID, o.jobs[oldestID])
	return true
}

// contentLimitLocked is the effective retained-content byte cap.
func (o *Orchestrator) contentLimitLocked() int64 {
	limit := o.maxRetainedContentBytes
	if limit < 1 {
		limit = defaultMaxRetainedContentBytes
	}
	return limit
}

// jobLimitLocked is the effective retained-record cap for this backend.
func (o *Orchestrator) jobLimitLocked() int {
	if o.store != nil {
		return o.store.options.MaxJobs
	}
	if o.memoryMaxJobs < 1 {
		return defaultMemoryMaxJobs
	}
	return o.memoryMaxJobs
}

// retentionLocked is the effective terminal-record retention for this
// backend (0 means age-based cleanup is disabled).
func (o *Orchestrator) retentionLocked() time.Duration {
	if o.store != nil {
		return o.store.options.Retention
	}
	return o.memoryRetention
}

// storageStatus is the operator-visible storage snapshot exposed on
// /healthz, /readyz, and /metrics. Counts and byte totals only; never job
// contents, tenants, or identifiers.
type storageStatus struct {
	Durable              bool    `json:"durable"`
	Jobs                 int     `json:"jobs"`
	MaxJobs              int     `json:"max_jobs"`
	ActiveJobs           int     `json:"active_jobs"`
	TerminalJobs         int     `json:"terminal_jobs"`
	RetainedContentBytes int64   `json:"retained_content_bytes"`
	MaxContentBytes      int64   `json:"max_content_bytes"`
	UsedRatio            float64 `json:"used_ratio"`
	Retention            string  `json:"retention"`
	Warning              bool    `json:"warning"`
}

func (o *Orchestrator) storageStatusLocked() storageStatus {
	status := storageStatus{
		Durable:              o.store != nil,
		Jobs:                 len(o.jobs),
		MaxJobs:              o.jobLimitLocked(),
		RetainedContentBytes: o.retainedContentBytes,
		MaxContentBytes:      o.contentLimitLocked(),
		Retention:            o.retentionLocked().String(),
	}
	for _, r := range o.jobs {
		if o.evictableMemoryRecord(r) {
			status.TerminalJobs++
		} else {
			status.ActiveJobs++
		}
	}
	if status.MaxContentBytes > 0 {
		status.UsedRatio = float64(status.RetainedContentBytes) / float64(status.MaxContentBytes)
	}
	if status.MaxJobs > 0 {
		if ratio := float64(status.Jobs) / float64(status.MaxJobs); ratio > status.UsedRatio {
			status.UsedRatio = ratio
		}
	}
	status.Warning = status.UsedRatio >= capacityWarningRatio
	return status
}

func (o *Orchestrator) storageStatus() storageStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.storageStatusLocked()
}

// checkCapacityWarningLocked logs once when storage usage crosses the
// warning threshold (and re-arms when usage drops back below it), so
// operators see capacity pressure in logs before admissions start
// failing. Callers hold o.mu.
func (o *Orchestrator) checkCapacityWarningLocked() {
	status := o.storageStatusLocked()
	if !status.Warning {
		o.capacityWarned = false
		return
	}
	if o.capacityWarned {
		return
	}
	o.capacityWarned = true
	log.Printf("veriforge platform: storage capacity warning: used_ratio=%.2f jobs=%d/%d retained_content_bytes=%d/%d retention=%s; terminal jobs are evicted oldest-first under pressure, raise VERIFORGE_PLATFORM_MAX_CONTENT_BYTES / VERIFORGE_PLATFORM_MAX_JOBS or shorten VERIFORGE_PLATFORM_RETENTION if this persists", status.UsedRatio, status.Jobs, status.MaxJobs, status.RetainedContentBytes, status.MaxContentBytes, status.Retention)
}

func (o *Orchestrator) publicOpenReviewCountLocked() int {
	count := 0
	for id, r := range o.jobs {
		if isPublicOpenReviewRecord(o.owners[id], r) {
			count++
		}
	}
	return count
}

func reviewJobRetainedBytes(job ReviewJob, openInput *openReviewJobMetadata) int64 {
	total := int64(len(job.JobID) + len(job.Repository) + len(job.CommitSHA) + len(job.Mode))
	for _, file := range job.Files {
		total += int64(len(file))
	}
	for _, item := range job.Contents {
		total += int64(len(item.Path) + len(item.Content))
	}
	for _, item := range job.ContextFiles {
		total += int64(len(item.Path) + len(item.Content))
	}
	total += int64(len(job.DiffContext))
	if openInput != nil {
		for _, warning := range openInput.Warnings {
			total += int64(len(warning))
		}
	}
	return total
}

func (o *Orchestrator) recomputeRetainedContentBytesLocked() {
	var total int64
	for _, r := range o.jobs {
		total += reviewJobRetainedBytes(r.job, r.openInput)
	}
	o.retainedContentBytes = total
}

func openReservedAuthenticatedContentBytes(limit int64) int64 {
	if limit <= 1 {
		return 0
	}
	reserved := limit / 10
	if reserved < 1 {
		reserved = 1
	}
	if reserved > 32<<20 {
		reserved = 32 << 20
	}
	return reserved
}

func (o *Orchestrator) contentCapacityExceededLocked(job ReviewJob, openInput *openReviewJobMetadata, publicAdmission bool) bool {
	limit := o.maxRetainedContentBytes
	if limit < 1 {
		limit = defaultMaxRetainedContentBytes
	}
	if publicAdmission {
		limit -= openReservedAuthenticatedContentBytes(limit)
	}
	return o.retainedContentBytes+reviewJobRetainedBytes(job, openInput) > limit
}

// admissionCapacityLocked enforces the job-count and retained-content
// caps identically for the memory and durable backends:
// prune-before-reject. Under capacity pressure the oldest terminal
// records are evicted first (public admissions may only evict public
// terminal records, so anonymous traffic cannot displace authenticated
// results); queued, running, retryable-failed, wait-pinned, and
// durability-pending records are never evicted. Admission is refused
// only when no terminal record can make room.
func (o *Orchestrator) admissionCapacityLocked(tenant string, job ReviewJob, openInput *openReviewJobMetadata) error {
	totalLimit := o.jobLimitLocked()
	publicAdmission := tenant == openReviewTenant && strings.HasPrefix(job.JobID, openReviewJobPrefix)
	if !publicAdmission {
		for len(o.jobs) >= totalLimit || o.contentCapacityExceededLocked(job, openInput, publicAdmission) {
			if !o.evictOldestTerminalLocked(false) {
				o.checkCapacityWarningLocked()
				return errLifecycleCapacity
			}
		}
		return nil
	}
	publicLimit := totalLimit - openReservedAuthenticatedJobs(totalLimit)
	for len(o.jobs) >= totalLimit || o.publicOpenReviewCountLocked() >= publicLimit || o.contentCapacityExceededLocked(job, openInput, publicAdmission) {
		if !o.evictOldestTerminalLocked(true) {
			o.checkCapacityWarningLocked()
			return errLifecycleCapacity
		}
	}
	return nil
}

// Claim reserves a queued job and returns its generation token. A worker must
// present that token to Complete or Fail; stale workers are rejected after
// restart, cancellation, or a later retry.
func (o *Orchestrator) Claim(jobID string) (ReviewJob, uint64, error) {
	return o.claimOwned(jobID, "")
}

// ClaimOwned addresses the storage-scoped key used by tenant-owned submissions.
func (o *Orchestrator) ClaimOwned(jobID, tenant string) (ReviewJob, uint64, error) {
	return o.claimOwned(jobID, tenant)
}

func (o *Orchestrator) claimOwned(jobID, tenant string) (ReviewJob, uint64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	state := o.captureState()
	committed := false
	defer func() {
		if !committed {
			o.restoreState(state)
		}
	}()
	o.pruneLocked()
	storageID := scopedJobID(jobID, tenant)
	r, ok := o.jobs[storageID]
	if !ok {
		return ReviewJob{}, 0, errors.New("job not found")
	}
	if r.state != StateQueued {
		return ReviewJob{}, 0, errors.New("job is not queued")
	}
	r.state = StateRunning
	r.attempts++
	r.generation++
	r.updatedAt = o.now()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			committed = true
		}
		return ReviewJob{}, 0, err
	}
	committed = true
	return r.job, r.generation, nil
}

func (o *Orchestrator) finishWithGeneration(jobID string, generation uint64, state JobState) error {
	return o.finishWithGenerationOwned(jobID, "", generation, state)
}

func (o *Orchestrator) finishWithGenerationOwned(jobID, tenant string, generation uint64, state JobState) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous := o.captureState()
	o.pruneLocked()
	r, ok := o.jobs[scopedJobID(jobID, tenant)]
	if !ok {
		return errors.New("job not found")
	}
	if r.state != StateRunning || r.generation != generation {
		return errors.New("stale generation token")
	}
	r.state = state
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		if !isUncertainPersistence(err) {
			o.restoreState(previous)
		}
		return err
	}
	return nil
}

func (o *Orchestrator) Complete(jobID string, generation uint64) error {
	return o.finishWithGeneration(jobID, generation, StateCompleted)
}

func (o *Orchestrator) Fail(jobID string, generation uint64) error {
	return o.finishWithGeneration(jobID, generation, StateFailed)
}

func (o *Orchestrator) CompleteOwned(jobID, tenant string, generation uint64) error {
	return o.finishWithGenerationOwned(jobID, tenant, generation, StateCompleted)
}

func (o *Orchestrator) FailOwned(jobID, tenant string, generation uint64) error {
	return o.finishWithGenerationOwned(jobID, tenant, generation, StateFailed)
}

func (o *Orchestrator) SnapshotIDs() []string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	ids := make([]string, 0, len(o.jobs))
	for id := range o.jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

type orchestratorState struct {
	jobs                 map[string]*reviewRecord
	idempotency, owners  map[string]string
	nextGeneration       uint64
	nextAdmission        uint64
	persistenceDirty     bool
	retainedContentBytes int64
	capacityWarned       bool
}

func cloneRecord(r *reviewRecord) *reviewRecord {
	if r == nil {
		return nil
	}
	c := *r
	c.job = cloneReviewJob(r.job)
	c.openInput = cloneOpenReviewJobMetadata(r.openInput)
	c.findings = cloneFindings(r.findings)
	c.pendingFindings = cloneFindings(r.pendingFindings)
	c.pendingCoverage = cloneOpenReviewCoverage(r.pendingCoverage)
	c.pendingCitations = cloneCitations(r.pendingCitations)
	c.pendingBugBank = cloneBugBankMetadata(r.pendingBugBank)
	return &c
}
func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
func (o *Orchestrator) captureState() orchestratorState {
	st := orchestratorState{jobs: make(map[string]*reviewRecord, len(o.jobs)), idempotency: cloneMap(o.idempotency), owners: cloneMap(o.owners), nextGeneration: o.nextGeneration, nextAdmission: o.nextAdmission, persistenceDirty: o.persistenceDirty, retainedContentBytes: o.retainedContentBytes, capacityWarned: o.capacityWarned}
	for id, r := range o.jobs {
		st.jobs[id] = cloneRecord(r)
	}
	return st
}
func (o *Orchestrator) restoreState(st orchestratorState) {
	o.jobs = st.jobs
	o.idempotency = st.idempotency
	o.owners = st.owners
	o.nextGeneration = st.nextGeneration
	o.nextAdmission = st.nextAdmission
	o.persistenceDirty = st.persistenceDirty
	o.retainedContentBytes = st.retainedContentBytes
	o.capacityWarned = st.capacityWarned
}
func maxGeneration(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

type uncertainPersistenceError struct{ err error }

func (e *uncertainPersistenceError) Error() string { return e.err.Error() }
func (e *uncertainPersistenceError) Unwrap() error { return e.err }
func isUncertainPersistence(err error) bool {
	var target *uncertainPersistenceError
	return errors.As(err, &target)
}
func syncDirectory(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
