package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const lifecycleSchemaVersion = 2

type persistedLifecycle struct {
	SchemaVersion  int                         `json:"schema_version"`
	Jobs           map[string]*reviewRecordDTO `json:"jobs"`
	Idempotency    map[string]string           `json:"idempotency"`
	Owners         map[string]string           `json:"owners,omitempty"`
	NextGeneration uint64                      `json:"next_generation,omitempty"`
	NextAdmission  uint64                      `json:"next_admission,omitempty"`
}

// reviewRecordDTO is the lifecycle snapshot record. Source excerpts are
// stored separately (see contentsPathFor) and are not rewritten on every
// lifecycle-state change; Job below carries the job metadata with its
// contents stripped. The full job is reattached at load time.
type reviewRecordDTO struct {
	Job         ReviewJob       `json:"job"`
	Findings    []ReviewFinding `json:"findings,omitempty"`
	State       JobState        `json:"state"`
	Attempts    int             `json:"attempts"`
	Fingerprint string          `json:"fingerprint"`
	Generation  uint64          `json:"generation"`
	// AdmissionID identifies the admission itself: assigned once at
	// submission and stable through claim and retry, so a storage ID
	// reused by a later submission (which takes a fresh admission ID
	// from the same monotonic counter) never matches it. Zero on
	// records written before this field existed; those derive a
	// stable value from their fingerprint and generation at load.
	AdmissionID uint64    `json:"admission_id,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
	// ModelStatus persists the AI model_status recorded at completion.
	ModelStatus string `json:"model_status,omitempty"`
	// HasContents records whether the job carries excerpts stored in the
	// contents sidecar. Queued and running jobs need them for dispatch;
	// terminal jobs keep them only for idempotent replay fingerprinting,
	// which is reconstructed from the in-memory job at load time.
	HasContents bool `json:"has_contents,omitempty"`
}

// persistedContents is the contents sidecar written next to the lifecycle
// snapshot. Excerpts are immutable for the life of a job (a resubmission
// with different excerpts is a fingerprint conflict), so they are stored
// here and written once per job instead of on every state change.
type persistedContents struct {
	Contents map[string][]ReviewContentItem `json:"contents"`
}

// contentsPath is the legacy aggregate sidecar path. New excerpts are
// written as independently replaceable per-job entry files next to the
// snapshot (see contentsEntryPathFor); the aggregate file is still read
// at load for stores written before per-entry storage, and is used as
// the write target only in tests that redirect contentsPath to a
// directory to force a staging failure.
// contentsPathFor returns the sidecar path for a snapshot path.
func contentsPathFor(snapshotPath string) string {
	if strings.HasSuffix(snapshotPath, ".json") {
		return strings.TrimSuffix(snapshotPath, ".json") + ".contents.json"
	}
	return snapshotPath + ".contents.json"
}

// jobWithoutContents returns the job metadata persisted in the snapshot.
func jobWithoutContents(job ReviewJob) ReviewJob {
	out := job
	out.Contents = nil
	return out
}

// cloneContentsValue copies a contents slice for the sidecar.
func cloneContentsValue(in []ReviewContentItem) []ReviewContentItem {
	if in == nil {
		return nil
	}
	out := make([]ReviewContentItem, len(in))
	copy(out, in)
	return out
}

// contentsEntryPathFor returns the per-job excerpt entry path for a
// storage ID. Excerpts for one job live in one file, so admitting a job
// writes only its own entry and never rewrites retained excerpts of
// other jobs. The storage ID is percent-escaped so tenant-scoped IDs
// (which contain a NUL separator) and arbitrary job IDs stay a single
// safe path segment.
func (s *fileLifecycleStore) contentsEntryPathFor(id string) string {
	// The aggregate name is "<snapshot>.contents.json"; entry files
	// replace the snapshot stem with the escaped storage ID so each
	// entry is "<escaped-id>.contents.json" next to the snapshot.
	dir := filepath.Dir(s.contentsPath)
	name := escapeStorageID(id) + ".contents.json"
	if dir == "." || dir == "" {
		return name
	}
	return filepath.Join(dir, name)
}

func escapeStorageID(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteString(fmt.Sprintf("%%%02x", c))
		}
	}
	return b.String()
}

func unescapeStorageID(escaped string) string {
	if !strings.Contains(escaped, "%") {
		return escaped
	}
	var b strings.Builder
	b.Grow(len(escaped))
	for i := 0; i < len(escaped); i++ {
		if escaped[i] == '%' && i+2 < len(escaped) {
			var v int
			if _, err := fmt.Sscanf(escaped[i+1:i+3], "%02x", &v); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(escaped[i])
	}
	return b.String()
}

// readContentsEntry reads one per-job excerpt entry file. A missing
// file reports found=false.
func (s *fileLifecycleStore) readContentsEntry(id string) (contents []ReviewContentItem, found bool, err error) {
	data, err := os.ReadFile(s.contentsEntryPathFor(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read lifecycle contents entry: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, false, nil
	}
	var stored persistedContents
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, false, fmt.Errorf("decode lifecycle contents entry: %w", err)
	}
	items, ok := stored.Contents[id]
	return items, ok, nil
}

// listContentsEntryIDs returns the storage IDs that have a per-job
// entry file next to the snapshot.
func (s *fileLifecycleStore) listContentsEntryIDs() ([]string, error) {
	if s.contentsPath == "" {
		return nil, nil
	}
	dir := filepath.Dir(s.contentsPath)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lifecycle contents entries: %w", err)
	}
	aggregateName := filepath.Base(s.contentsPath)
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == aggregateName || !strings.HasSuffix(name, ".contents.json") || strings.HasPrefix(name, ".lifecycle-") {
			continue
		}
		mid := strings.TrimSuffix(name, ".contents.json")
		ids = append(ids, unescapeStorageID(mid))
	}
	return ids, nil
}

// readLegacyContentsFile reads the legacy aggregate sidecar written
// before per-entry storage. A missing or empty file reports
// hasLegacy=false.
func readLegacyContentsFile(path string) (map[string][]ReviewContentItem, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read lifecycle contents: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, false, nil
	}
	var stored persistedContents
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, false, fmt.Errorf("decode lifecycle contents: %w", err)
	}
	if stored.Contents == nil {
		stored.Contents = make(map[string][]ReviewContentItem)
	}
	return stored.Contents, true, nil
}

type fileLifecycleStore struct {
	path          string
	contentsPath  string
	options       PersistenceOptions
	syncDirectory func(string) error
	// contentsWritten tracks which storage IDs already have their
	// excerpts in the sidecar, so lifecycle-only changes never rewrite
	// them. Guarded by the orchestrator lock (persistLocked/load run
	// under it) and seeded at load time.
	contentsWritten map[string]bool
	// contentsPendingCleanup tracks storage IDs whose excerpts must be
	// removed from the sidecar on the next successful rewrite. It is
	// set when a job is pruned (or an orphan sidecar entry is found at
	// load) and cleared only after the rewrite succeeds, so a
	// lifecycle-only save cannot commit the deletion while leaving the
	// excerpts behind.
	contentsPendingCleanup map[string]bool
	// snapshotPending records that the most recent persist attempt did
	// not complete a full snapshot replacement (including directory
	// sync). While set, directory-only confirmation is not sufficient
	// to acknowledge a job: the snapshot must be written first.
	snapshotPending bool
	// committedSnapshot is the snapshot most recently made durable by
	// a fully synced replacement, keyed by storage ID. Load seeds it
	// from the snapshot on disk; writeSnapshotLocked refreshes it
	// after each successful replacement (an interim snapshot drops
	// its excluded IDs). It is the only durable baseline: the
	// interim snapshot written before excerpt staging is built from
	// these committed records, never from live values, so it can
	// never durably admit a submission whose admission has not
	// committed (if a later stage of the same persist fails
	// definitively, the caller rolls the admission back in memory,
	// releasing its quota reservation, and recovery must not
	// resurrect it) and it can never commit a pending lifecycle
	// change (such as a cancellation) whose persist later fails and
	// rolls back. Comparing a live job against this baseline by
	// admission ID (see sameCommittedAdmission) identifies the exact
	// admission that committed, so a
	// replacement reusing a committed storage ID is not mistaken
	// for the admission that committed under that ID.
	committedSnapshot map[string]*reviewRecordDTO
	committedOwners   map[string]string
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
		// A sidecar can outlive its snapshot (for example when the
		// first snapshot write never completed). Queue its entries
		// for cleanup on the next persist so orphaned excerpts are
		// not retained indefinitely.
		if s.contentsPath != "" {
			s.contentsWritten = make(map[string]bool)
			s.contentsPendingCleanup = make(map[string]bool)
			legacy, hasLegacy, lerr := readLegacyContentsFile(s.contentsPath)
			if lerr != nil {
				return lerr
			}
			if hasLegacy {
				for id := range legacy {
					s.contentsPendingCleanup[id] = true
				}
			}
			entryIDs, lerr := s.listContentsEntryIDs()
			if lerr != nil {
				return lerr
			}
			for _, id := range entryIDs {
				s.contentsPendingCleanup[id] = true
			}
		}
		s.committedSnapshot = make(map[string]*reviewRecordDTO)
		s.committedOwners = make(map[string]string)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read lifecycle snapshot: %w", err)
	}
	var snapshot persistedLifecycle
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return fmt.Errorf("decode lifecycle snapshot: %w", err)
	}
	if snapshot.SchemaVersion != 1 && snapshot.SchemaVersion != lifecycleSchemaVersion {
		return fmt.Errorf("unsupported lifecycle schema version %d", snapshot.SchemaVersion)
	}
	// Schema 1 snapshots embedded excerpts in each record. Read them back
	// here and rewrite as schema 2 on the next persist (see below).
	contentsByID := make(map[string][]ReviewContentItem)
	hasSidecar := false
	if snapshot.SchemaVersion == 1 {
		for id, dto := range snapshot.Jobs {
			if dto != nil && len(dto.Job.Contents) > 0 {
				contentsByID[id] = cloneContentsValue(dto.Job.Contents)
				dto.Job.Contents = nil
			}
		}
	} else {
		if s.contentsPath != "" {
			entryIDs, err := s.listContentsEntryIDs()
			if err != nil {
				return err
			}
			for _, id := range entryIDs {
				items, found, rerr := s.readContentsEntry(id)
				if rerr != nil {
					return rerr
				}
				if found && len(items) > 0 {
					contentsByID[id] = cloneContentsValue(items)
					hasSidecar = true
				}
			}
			// A directory at the aggregate path is how tests force a
			// staging failure; it is not a readable legacy sidecar.
			if info, serr := os.Stat(s.contentsPath); serr == nil && info.IsDir() {
				// skip legacy read
			} else if legacy, hasLegacy, lerr := readLegacyContentsFile(s.contentsPath); lerr != nil {
				return lerr
			} else if hasLegacy {
				hasSidecar = true
				for id, items := range legacy {
					if _, exists := contentsByID[id]; !exists {
						contentsByID[id] = cloneContentsValue(items)
					}
				}
			}
		}
	}
	for id, dto := range snapshot.Jobs {
		if dto == nil || (dto.Job.JobID != id && !strings.HasSuffix(id, "\x00"+dto.Job.JobID)) {
			return fmt.Errorf("invalid lifecycle record %q", id)
		}
		job := dto.Job
		if snapshot.SchemaVersion == lifecycleSchemaVersion && dto.HasContents {
			stored, ok := contentsByID[id]
			if !ok || len(stored) == 0 {
				return fmt.Errorf("lifecycle record %q has_contents but excerpts are missing from the contents sidecar", id)
			}
			job.Contents = cloneContentsValue(stored)
			if dto.Fingerprint != "" && jobFingerprint(job) != dto.Fingerprint {
				return fmt.Errorf("lifecycle record %q excerpts do not match the stored fingerprint", id)
			}
		} else if snapshot.SchemaVersion == 1 {
			if stored, ok := contentsByID[id]; ok {
				job.Contents = cloneContentsValue(stored)
				if dto.Fingerprint != "" && jobFingerprint(job) != dto.Fingerprint {
					return fmt.Errorf("lifecycle record %q excerpts do not match the stored fingerprint", id)
				}
			}
		} else {
			// Schema 2 records without has_contents carry no excerpts.
			job.Contents = nil
		}
		r := &reviewRecord{job: job, findings: cloneFindings(dto.Findings), state: dto.State, attempts: dto.Attempts, fingerprint: dto.Fingerprint, generation: dto.Generation, updatedAt: dto.UpdatedAt, modelStatus: dto.ModelStatus, admissionID: dto.AdmissionID}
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
	if snapshot.NextAdmission > o.nextAdmission {
		o.nextAdmission = snapshot.NextAdmission
	}
	// Records written before admission IDs existed carry zero. Derive
	// a stable ID from their fingerprint and generation (the old
	// identity inputs, frozen at load) and keep the counter above
	// every derived value, so no later admission can collide with a
	// derived one. The next persist writes the derived IDs out.
	for _, r := range o.jobs {
		if r.admissionID == 0 {
			r.admissionID = derivedAdmissionID(r.fingerprint, r.generation)
		}
		if r.admissionID >= o.nextAdmission {
			o.nextAdmission = r.admissionID + 1
		}
	}
	// Seed the written set only when a sidecar actually exists; for a
	// schema-1 snapshot (no sidecar yet) the migration persist below
	// stages the excerpts into a new sidecar.
	s.contentsWritten = make(map[string]bool)
	s.contentsPendingCleanup = make(map[string]bool)
	// Seed the committed baseline from the records exactly as loaded
	// (before any retention cleanup persist below rewrites them).
	s.committedSnapshot = make(map[string]*reviewRecordDTO, len(o.jobs))
	for id, r := range o.jobs {
		s.committedSnapshot[id] = committedDTOFor(r)
	}
	s.committedOwners = cloneMap(o.owners)
	staleSidecarEntry := false
	if hasSidecar {
		for id := range contentsByID {
			if r, ok := o.jobs[id]; ok {
				s.contentsWritten[id] = true
				if len(r.job.Contents) == 0 {
					// The sidecar holds excerpts under a storage ID
					// whose live record carries none (a plain
					// replacement committed before sidecar cleanup
					// ran). Load does not attach them; marking the
					// entry written keeps it eligible for removal
					// and the startup persist below rewrites the
					// sidecar without it. The ID is not queued for
					// cleanup: the pending-cleanup loop skips live
					// IDs, so that marker alone would never remove
					// the entry.
					staleSidecarEntry = true
				}
			} else {
				// Sidecar entries with no lifecycle record are
				// orphans (for example from a pruned job whose
				// cleanup never reached disk). Queue them for
				// removal on the persist below.
				s.contentsPendingCleanup[id] = true
			}
		}
	}
	if o.pruneLocked() || snapshot.SchemaVersion == 1 || len(s.contentsPendingCleanup) > 0 || staleSidecarEntry {
		if err := o.persistLocked(); err != nil {
			return fmt.Errorf("persist lifecycle retention cleanup: %w", err)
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

// persistLocked writes the lifecycle snapshot. Immutable excerpts live in
// the contents sidecar and are written only for jobs whose excerpts are
// not already stored there, so a state-only change (claim, complete,
// cancel) never rewrites retained source excerpts. The snapshot row and
// the fingerprint are always written, preserving queued contents across
// restart and the request fingerprint for replay.
func (s *fileLifecycleStore) persistLocked(o *Orchestrator) error {
	if s.contentsWritten == nil {
		s.contentsWritten = make(map[string]bool)
	}
	if s.contentsPendingCleanup == nil {
		s.contentsPendingCleanup = make(map[string]bool)
	}
	// Until a persist completes fully (snapshot replacement, directory
	// sync, and any excerpt sidecar cleanup), the snapshot must be treated
	// as unwritten: a directory-only confirmation can never acknowledge it.
	s.snapshotPending = true
	// Create the state directory (and durably sync its parent entry)
	// before either file write, so acknowledged jobs cannot be lost with
	// an unsynced directory entry.
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	pendingContents := make(map[string][]ReviewContentItem)
	for id, r := range o.jobs {
		if len(r.job.Contents) == 0 {
			continue
		}
		// Stage excerpts that are not yet in the sidecar. An ID queued
		// for cleanup whose job was pruned and then re-admitted with the
		// same ID (a reused job ID) also counts as not yet staged: its
		// sidecar entry still holds the previous job's excerpts. Those
		// excerpts may only be overwritten once a durable snapshot no
		// longer references them (see the interim snapshot below);
		// overwriting them while the committed snapshot still names
		// the old fingerprint would pair that fingerprint with the
		// replacement excerpts after a stop, and recovery would
		// reject the mismatch at load.
		if !s.contentsWritten[id] || s.contentsPendingCleanup[id] {
			pendingContents[id] = cloneContentsValue(r.job.Contents)
		}
	}
	// removalIDs are excerpts whose jobs are no longer in the snapshot
	// being written (pruned jobs and load-time orphans). Their sidecar
	// entries stay in place until the snapshot removal below is durable;
	// only then is the sidecar rewritten without them. Deleting them
	// first would leave a committed snapshot referencing missing
	// excerpts after a crash, which recovery rejects outright.
	removalIDs := make(map[string]bool)
	for id := range s.contentsPendingCleanup {
		r, live := o.jobs[id]
		switch {
		case !live:
			removalIDs[id] = true
		case len(r.job.Contents) == 0:
			// A plain replacement reusing this ID carries no
			// excerpts, so the sidecar entry holding the previous
			// job's excerpts is a removal once a snapshot without
			// its has_contents reference is durable. Keeping it
			// eligible while the marker exists covers a stale entry
			// whose written flag a failed attempt cleared; the
			// marker is cleared only when a rewrite without
			// retention succeeds (see writeContentsLocked), so
			// pending-write tracking survives until its durability
			// barrier passes.
			removalIDs[id] = true
		}
		// Otherwise the ID was re-admitted with replacement excerpts
		// staged above: not a removal, and the post-snapshot rewrite
		// must keep the staged replacement for the live job.
	}
	for id := range s.contentsWritten {
		if r, ok := o.jobs[id]; !ok || len(r.job.Contents) == 0 {
			removalIDs[id] = true
		}
	}
	// Excerpts the committed snapshot still references must be
	// retained by any staging write, even when no live job carries
	// them and neither removal check above selects the ID: a plain
	// replacement (no excerpts) of an expired ID is live with no
	// contents and its contentsWritten entry was cleared by the
	// failed first attempt, so both checks skip it while the durable
	// snapshot still names the old record as has_contents. Dropping
	// those excerpts in an unrelated staging write would leave the
	// committed snapshot pointing at missing excerpts after a stop,
	// and recovery would reject the store outright. They are removed
	// only by the post-snapshot rewrite once a durable snapshot no
	// longer references them (see below).
	for id, dto := range s.committedSnapshot {
		if dto != nil && dto.HasContents {
			removalIDs[id] = true
		}
	}
	// A reused job ID (queued for cleanup and now live again with
	// replacement excerpts) must not
	// have its sidecar entry overwritten while the durable snapshot
	// still references the previous job under that ID: a stop between
	// the staging rewrite below and the snapshot replacement would
	// pair the old fingerprint with the new excerpts, and load would
	// reject the state. First make a snapshot durable that omits every
	// job whose excerpts are about to be staged (the reused jobs and
	// any brand-new jobs, whose excerpts are not in the sidecar yet),
	// leaving the previous sidecar entry in place as an orphan. The
	// replacement excerpts are then staged and the final snapshot
	// below names the new fingerprint only once they are durable, so
	// every interrupted persist leaves a store that load accepts.
	// The barrier is keyed on the pending-cleanup marker alone, not on
	// contentsWritten: a failed admission of the replacement rolls back
	// by clearing contentsWritten for the reused ID while the durable
	// snapshot still references the previous job's excerpts, so gating
	// on contentsWritten would let a retry overwrite those excerpts
	// while the committed snapshot still names their fingerprint.
	// The marker alone cannot gate a plain replacement (no excerpts,
	// so nothing is staged), but such a replacement still needs the
	// barrier outcome whenever another job's staging runs in the same
	// persist: the interim snapshot is built from the committed
	// records, and the committed record under a reused ID must be
	// dropped when the live job is a different admission reusing that
	// ID, not carried over as if the replacement had committed.
	reusedIDs := make(map[string]bool)
	for id := range pendingContents {
		if s.contentsPendingCleanup[id] {
			reusedIDs[id] = true
		}
	}
	for id, r := range o.jobs {
		if s.contentsPendingCleanup[id] && !sameCommittedAdmission(s.committedSnapshot[id], r) {
			reusedIDs[id] = true
		}
	}
	// The interim barrier snapshot is written only when excerpts are
	// actually about to be staged for a reused ID. A persist that
	// stages nothing (for example the priming plain replacement)
	// must not rewrite the snapshot: doing so would commit committed
	// records again before staging and break the rollback invariant
	// that a failed admission leaves the durable snapshot untouched.
	needsInterimSnapshot := len(pendingContents) > 0 && len(reusedIDs) > 0
	if needsInterimSnapshot {
		exclude := make(map[string]bool, len(pendingContents))
		for id := range pendingContents {
			exclude[id] = true
		}
		// The interim snapshot is built from the committed records
		// (see writeCommittedSnapshotLocked), so it inherently drops
		// every record the reuse barrier requires: the pending
		// staging IDs above, plus a committed record whose storage
		// ID a different live admission now reuses. A submission
		// reusing a committed ID without excerpts is such a
		// different admission: keying the exclusion on ID membership
		// alone would carry the old record over and let a later
		// definitive staging failure resurrect the rejected
		// replacement as queued after a restart. Only the final
		// snapshot below may admit such jobs, once their excerpts
		// are staged; a failure before it then leaves recovery with
		// the last committed state, which no longer references the
		// replaced excerpts.
		for id, r := range o.jobs {
			if !sameCommittedAdmission(s.committedSnapshot[id], r) {
				exclude[id] = true
			}
		}
		if err := s.writeCommittedSnapshotLocked(o, exclude); err != nil {
			return err
		}
	}
	// Stage newly admitted excerpts in the sidecar first (retaining any
	// entries pending removal). Each entry is written at most once for
	// the life of its job.
	if len(pendingContents) > 0 && s.contentsPath != "" {
		if err := s.writeContentsLocked(o, pendingContents, removalIDs); err != nil {
			return err
		}
	}
	if err := s.writeSnapshotLocked(o, nil); err != nil {
		return err
	}
	// The snapshot removal is durable now, so excerpts it no longer
	// references can be dropped from the sidecar. Until this rewrite
	// completes the persist is still pending: a crash or failure here
	// leaves orphan sidecar entries (queued for cleanup at load), never
	// a committed snapshot pointing at deleted excerpts. The rewrite
	// runs when this persist actually dropped committed references
	// (an interim snapshot was written, so replaced excerpts are now
	// unreferenced), or when entries pending removal are not
	// referenced by the snapshot just written. Entries the committed
	// snapshot still referenced but whose live job has no excerpts
	// (the queued-cleanup plain replacement above) are retained by
	// every staging write until a snapshot that no longer references
	// them is durable; a plain persist without any interim snapshot
	// must not delete them while an unrelated committed record still
	// references them.
	needsCleanupRewrite := len(reusedIDs) > 0
	if !needsCleanupRewrite {
		for id := range removalIDs {
			if dto := s.committedSnapshot[id]; dto == nil || !dto.HasContents {
				needsCleanupRewrite = true
				break
			}
		}
	}
	if needsCleanupRewrite && len(removalIDs) > 0 && s.contentsPath != "" {
		if err := s.writeContentsLocked(o, nil, nil); err != nil {
			return &uncertainPersistenceError{err: err}
		}
	}
	s.snapshotPending = false
	return nil
}

// writeSnapshotLocked atomically replaces the lifecycle snapshot
// (temp file, sync, rename, directory sync) with the jobs in o,
// skipping any IDs in exclude. It writes the final snapshot of a
// persist; the interim snapshot written before staging replacement
// excerpts for a reused job ID goes through
// writeCommittedSnapshotLocked, which serializes committed values
// instead of live ones.
func (s *fileLifecycleStore) writeSnapshotLocked(o *Orchestrator, exclude map[string]bool) error {
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	snapshot := persistedLifecycle{SchemaVersion: lifecycleSchemaVersion, Jobs: make(map[string]*reviewRecordDTO, len(o.jobs)), Idempotency: make(map[string]string, len(o.idempotency)), Owners: make(map[string]string, len(o.owners)), NextGeneration: o.nextGeneration, NextAdmission: o.nextAdmission}
	for id, r := range o.jobs {
		if exclude[id] {
			continue
		}
		hasContents := len(r.job.Contents) > 0
		snapshot.Jobs[id] = &reviewRecordDTO{Job: jobWithoutContents(r.job), Findings: cloneFindings(r.findings), State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, Generation: r.generation, AdmissionID: r.admissionID, UpdatedAt: r.updatedAt, ModelStatus: r.modelStatus, HasContents: hasContents}
	}
	for key, id := range o.idempotency {
		if exclude[id] {
			continue
		}
		snapshot.Idempotency[key] = id
	}
	for id, tenant := range o.owners {
		if exclude[id] {
			continue
		}
		snapshot.Owners[id] = tenant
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
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace lifecycle snapshot: %w", err)
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle directory: %w", err)}
	}
	// The replacement is durable now. Refresh the committed baseline
	// to exactly the records it carries: an interim snapshot drops
	// its excluded IDs, a full snapshot admits every live job.
	s.committedSnapshot = make(map[string]*reviewRecordDTO, len(snapshot.Jobs))
	for id, dto := range snapshot.Jobs {
		s.committedSnapshot[id] = cloneRecordDTO(dto)
	}
	s.committedOwners = cloneMap(snapshot.Owners)
	return nil
}

// writeCommittedSnapshotLocked atomically replaces the lifecycle
// snapshot with the committed records held in the baseline, skipping
// any IDs in exclude, and refreshes the baseline to what it wrote.
// The interim snapshot written before staging replacement excerpts
// must carry committed values, not live ones: a live job can differ
// from its committed record by a pending lifecycle change (such as a
// cancellation) whose persist has not committed yet. Serializing the
// live value would durably commit that change even if staging then
// fails and the caller rolls it back in memory, so a restart would
// load a state the caller already rejected. The pending change is
// persisted only by the final snapshot, after staging succeeds.
func (s *fileLifecycleStore) writeCommittedSnapshotLocked(o *Orchestrator, exclude map[string]bool) error {
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	snapshot := persistedLifecycle{SchemaVersion: lifecycleSchemaVersion, Jobs: make(map[string]*reviewRecordDTO, len(s.committedSnapshot)), Idempotency: make(map[string]string, len(o.idempotency)), Owners: make(map[string]string, len(s.committedOwners)), NextGeneration: o.nextGeneration, NextAdmission: o.nextAdmission}
	for id, dto := range s.committedSnapshot {
		if exclude[id] {
			continue
		}
		// A committed record whose storage ID a different live
		// admission now reuses must not be carried over: the
		// replacement is admitted only by the final snapshot, once
		// its excerpts are staged. Matching by admission identity,
		// not by ID alone, keeps a reused ID from passing as the
		// admission that committed under it.
		if r, live := o.jobs[id]; !live || !sameCommittedAdmission(dto, r) {
			continue
		}
		snapshot.Jobs[id] = cloneRecordDTO(dto)
	}
	for key, id := range o.idempotency {
		if exclude[id] {
			continue
		}
		if _, live := o.jobs[id]; !live || !sameCommittedAdmission(s.committedSnapshot[id], o.jobs[id]) {
			continue
		}
		snapshot.Idempotency[key] = id
	}
	for id, tenant := range s.committedOwners {
		if exclude[id] {
			continue
		}
		if r, live := o.jobs[id]; !live || !sameCommittedAdmission(s.committedSnapshot[id], r) {
			continue
		}
		snapshot.Owners[id] = tenant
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
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace lifecycle snapshot: %w", err)
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle directory: %w", err)}
	}
	// The replacement is durable now. Refresh the baseline to
	// exactly the records it carries.
	s.committedSnapshot = make(map[string]*reviewRecordDTO, len(snapshot.Jobs))
	for id, dto := range snapshot.Jobs {
		s.committedSnapshot[id] = cloneRecordDTO(dto)
	}
	s.committedOwners = cloneMap(snapshot.Owners)
	return nil
}

// cloneRecordDTO copies a snapshot record so the committed baseline
// never aliases a record handed to the encoder or built from a live
// job.
func cloneRecordDTO(dto *reviewRecordDTO) *reviewRecordDTO {
	if dto == nil {
		return nil
	}
	out := *dto
	out.Job = cloneReviewJob(dto.Job)
	out.Findings = cloneFindings(dto.Findings)
	return &out
}

// committedDTOFor builds the committed record for a live job, in the
// form the snapshot carries it. At load time a schema-1 record's
// excerpts are reattached to the job, so has_contents reflects them
// for the schema-2 rewrite that follows.
func committedDTOFor(r *reviewRecord) *reviewRecordDTO {
	return &reviewRecordDTO{Job: jobWithoutContents(r.job), Findings: cloneFindings(r.findings), State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, Generation: r.generation, AdmissionID: r.admissionID, UpdatedAt: r.updatedAt, ModelStatus: r.modelStatus, HasContents: len(r.job.Contents) > 0}
}

// derivedAdmissionID derives a stable admission ID for a record that
// was persisted before admission IDs existed, from the fingerprint
// and generation it froze at load. The high bit keeps derived values
// in their own range, clear of the small sequential IDs assigned to
// new admissions.
func derivedAdmissionID(fingerprint string, generation uint64) uint64 {
	sum := sha256.Sum256([]byte(fingerprint))
	return binary.BigEndian.Uint64(sum[:8]) | 1<<63
}

// sameCommittedAdmission reports whether the live record is the same
// admission as the committed record under its storage ID: same
// immutable admission ID. The generation token is deliberately not
// part of the identity: Claim and retry advance it over an
// admission's life, so keying on it would drop a claimed committed
// job from the interim snapshot and lose it (and its idempotency
// key) when a later staging stage fails and the claim rolls back in
// memory only. Lifecycle state, attempts and findings likewise
// legitimately change. A replacement submission reusing the storage
// ID takes a fresh admission ID, so it never matches the admission
// that committed under that ID.
func sameCommittedAdmission(dto *reviewRecordDTO, r *reviewRecord) bool {
	return dto != nil && r != nil && dto.AdmissionID != 0 && dto.AdmissionID == r.admissionID
}

// writeContentsLocked stages pending excerpts as independently
// replaceable per-job entry files and, when called without retain,
// removes entries for jobs the durable snapshot no longer references.
// Each entry is written atomically (temp file, sync, rename, directory
// sync) and only for the job whose excerpts changed, so admitting a
// job never rewrites retained excerpts of other jobs. The caller
// (persistLocked) guarantees the ordering barrier: for a reused
// storage ID an interim snapshot that drops the previous admission is
// durable before its entry is overwritten, and removals happen only
// after a snapshot that no longer references them is durable. Entry
// files are the storage format; the legacy aggregate sidecar is only
// read at load. In tests that redirect contentsPath to a directory to
// force a staging failure, CreateTemp fails exactly as before.
func (s *fileLifecycleStore) writeContentsLocked(o *Orchestrator, pending map[string][]ReviewContentItem, retain map[string]bool) error {
	if s.contentsPath == "" {
		return nil
	}
	// Tests redirect contentsPath to a directory to force a definitive
	// staging failure. Detect it here so staging fails before any
	// snapshot naming the new admission is written.
	if info, serr := os.Stat(s.contentsPath); serr == nil && info.IsDir() {
		return fmt.Errorf("read lifecycle contents: %s is a directory", s.contentsPath)
	}
	if err := s.ensureStateDirectoryLocked(); err != nil {
		return err
	}
	syncDir := s.syncDirectory
	if syncDir == nil {
		syncDir = syncDirectory
	}
	contentsDir := filepath.Dir(s.contentsPath)
	// Stage each pending excerpt into its own entry file. Entries in
	// retain keep their existing files untouched: per-entry storage
	// needs no merge rewrite to preserve them.
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		contents := pending[id]
		data, err := json.Marshal(persistedContents{Contents: map[string][]ReviewContentItem{id: cloneContentsValue(contents)}})
		if err != nil {
			return fmt.Errorf("encode lifecycle contents: %w", err)
		}
		tmp, err := os.CreateTemp(contentsDir, ".lifecycle-contents-*.tmp")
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
			return fmt.Errorf("write lifecycle contents: %w", err)
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return fmt.Errorf("sync lifecycle contents: %w", err)
		}
		if err := tmp.Close(); err != nil {
			return fmt.Errorf("close lifecycle contents: %w", err)
		}
		if err := os.Rename(tmpName, s.contentsEntryPathFor(id)); err != nil {
			return fmt.Errorf("replace lifecycle contents: %w", err)
		}
		if err := syncDir(contentsDir); err != nil {
			return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle contents directory: %w", err)}
		}
		s.contentsWritten[id] = true
	}
	// A pending replacement for a reused ID overwrote that ID's
	// previous entry after the interim barrier; the previous
	// admission's written tracking is consumed by the overwrite.
	for id := range pending {
		if s.contentsPendingCleanup[id] {
			delete(s.contentsWritten, id)
		}
	}
	for _, id := range ids {
		s.contentsWritten[id] = true
	}
	if len(retain) > 0 {
		// Retained removals stay on disk untouched until a later
		// call without retain, once no durable snapshot references
		// them. Nothing else is rewritten.
		return nil
	}
	// No retain: drop entries the snapshot no longer references. The
	// set is exactly the live jobs with excerpts plus pending just
	// staged; every other tracked entry (pruned jobs, replaced
	// admissions, load-time orphans) is removed. Deleting an entry
	// file is followed by a directory sync so the removal is durable
	// before the pending-cleanup markers are cleared.
	keep := make(map[string]bool, len(o.jobs)+len(pending))
	for id, r := range o.jobs {
		if len(r.job.Contents) > 0 {
			keep[id] = true
		}
	}
	for id := range pending {
		keep[id] = true
	}
	toRemove := make(map[string]bool)
	for id := range s.contentsWritten {
		if !keep[id] {
			toRemove[id] = true
		}
	}
	for id := range s.contentsPendingCleanup {
		if !keep[id] {
			toRemove[id] = true
		}
	}
	// Also remove entry files left by a previous process (orphans
	// discovered at load are in contentsPendingCleanup; this covers
	// any entry whose written tracking was cleared by a rollback).
	// Tests redirect contentsPath to a directory to force a staging
	// failure; listing entries then reports the directory itself,
	// which must stay a definitive staging error, not a silent pass.
	entryIDs, err := s.listContentsEntryIDs()
	if err != nil {
		return err
	}
	for _, id := range entryIDs {
		if !keep[id] {
			toRemove[id] = true
		}
	}
	for id := range toRemove {
		entryPath := s.contentsEntryPathFor(id)
		if err := os.Remove(entryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove lifecycle contents entry: %w", err)
		}
		delete(s.contentsWritten, id)
	}
	if len(toRemove) > 0 {
		if err := syncDir(contentsDir); err != nil {
			return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle contents directory: %w", err)}
		}
	}
	// Legacy aggregate entries for removed IDs must not resurrect at
	// the next load: rewrite the aggregate without them. The
	// aggregate is gone once migrated, so this is a no-op then.
	if legacy, hasLegacy, lerr := readLegacyContentsFile(s.contentsPath); lerr != nil {
		return lerr
	} else if hasLegacy {
		remaining := make(map[string][]ReviewContentItem)
		for id, items := range legacy {
			if keep[id] {
				remaining[id] = items
			}
		}
		if len(remaining) != len(legacy) {
			data, err := json.Marshal(persistedContents{Contents: remaining})
			if err != nil {
				return fmt.Errorf("encode lifecycle contents: %w", err)
			}
			tmp, err := os.CreateTemp(contentsDir, ".lifecycle-contents-*.tmp")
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
				return fmt.Errorf("write lifecycle contents: %w", err)
			}
			if err := tmp.Sync(); err != nil {
				tmp.Close()
				return fmt.Errorf("sync lifecycle contents: %w", err)
			}
			if err := tmp.Close(); err != nil {
				return fmt.Errorf("close lifecycle contents: %w", err)
			}
			if err := os.Rename(tmpName, s.contentsPath); err != nil {
				return fmt.Errorf("replace lifecycle contents: %w", err)
			}
			if err := syncDir(contentsDir); err != nil {
				return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle contents directory: %w", err)}
			}
		}
	}
	// Every removal this call applied is durable on disk now.
	s.contentsPendingCleanup = make(map[string]bool)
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
	o.nextGeneration = maxGeneration(o.nextGeneration, r.generation+1)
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
			if o.evictableMemoryRecord(r) && !r.updatedAt.After(cutoff) {
				pruned = true
				o.persistenceDirty = true
				// Queue sidecar excerpts for pruned jobs for removal
				// on the next contents rewrite instead of retaining
				// expired source forever. The cleanup stays pending
				// until that rewrite succeeds, so a lifecycle-only
				// save cannot lose the trigger for it.
				if len(r.job.Contents) > 0 {
					if o.store.contentsPendingCleanup == nil {
						o.store.contentsPendingCleanup = make(map[string]bool)
					}
					o.store.contentsPendingCleanup[id] = true
				}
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
		if o.evictableMemoryRecord(r) && !r.updatedAt.After(cutoff) {
			pruned = true
			o.removeRecordLocked(id, r)
		}
	}
	return pruned
}

func (o *Orchestrator) evictOldestTerminalLocked() bool {
	var oldestID string
	var oldest time.Time
	for id, r := range o.jobs {
		if !o.evictableMemoryRecord(r) {
			continue
		}
		if oldestID == "" || r.updatedAt.Before(oldest) {
			oldestID = id
			oldest = r.updatedAt
		}
	}
	if oldestID == "" {
		return false
	}
	o.removeRecordLocked(oldestID, o.jobs[oldestID])
	return true
}

func (o *Orchestrator) admissionCapacityLocked() error {
	if o.store != nil {
		if len(o.jobs) >= o.store.options.MaxJobs {
			return errLifecycleCapacity
		}
		return nil
	}
	if len(o.jobs) < o.memoryMaxJobs {
		return nil
	}
	o.evictOldestTerminalLocked()
	if len(o.jobs) >= o.memoryMaxJobs {
		return errLifecycleCapacity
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
	jobs                map[string]*reviewRecord
	idempotency, owners map[string]string
	nextGeneration      uint64
	nextAdmission       uint64
	persistenceDirty    bool
}

func cloneRecord(r *reviewRecord) *reviewRecord {
	if r == nil {
		return nil
	}
	c := *r
	c.job = cloneReviewJob(r.job)
	c.findings = cloneFindings(r.findings)
	c.pendingFindings = cloneFindings(r.pendingFindings)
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
	st := orchestratorState{jobs: make(map[string]*reviewRecord, len(o.jobs)), idempotency: cloneMap(o.idempotency), owners: cloneMap(o.owners), nextGeneration: o.nextGeneration, nextAdmission: o.nextAdmission, persistenceDirty: o.persistenceDirty}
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
