package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const lifecycleSchemaVersion = 1

type persistedLifecycle struct {
	SchemaVersion  int                         `json:"schema_version"`
	Jobs           map[string]*reviewRecordDTO `json:"jobs"`
	Idempotency    map[string]string           `json:"idempotency"`
	Owners         map[string]string           `json:"owners,omitempty"`
	NextGeneration uint64                      `json:"next_generation,omitempty"`
}

type reviewRecordDTO struct {
	Job         ReviewJob       `json:"job"`
	Findings    []ReviewFinding `json:"findings,omitempty"`
	State       JobState        `json:"state"`
	Attempts    int             `json:"attempts"`
	Fingerprint string          `json:"fingerprint"`
	Generation  uint64          `json:"generation"`
	UpdatedAt   time.Time       `json:"updated_at"`
	// ModelStatus persists the AI model_status recorded at completion.
	ModelStatus string `json:"model_status,omitempty"`
}

type fileLifecycleStore struct {
	path          string
	options       PersistenceOptions
	syncDirectory func(string) error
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
		return nil
	}
	if err != nil {
		return fmt.Errorf("read lifecycle snapshot: %w", err)
	}
	var snapshot persistedLifecycle
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return fmt.Errorf("decode lifecycle snapshot: %w", err)
	}
	if snapshot.SchemaVersion != lifecycleSchemaVersion {
		return fmt.Errorf("unsupported lifecycle schema version %d", snapshot.SchemaVersion)
	}
	for id, dto := range snapshot.Jobs {
		if dto == nil || (dto.Job.JobID != id && !strings.HasSuffix(id, "\x00"+dto.Job.JobID)) {
			return fmt.Errorf("invalid lifecycle record %q", id)
		}
		r := &reviewRecord{job: dto.Job, findings: cloneFindings(dto.Findings), state: dto.State, attempts: dto.Attempts, fingerprint: dto.Fingerprint, generation: dto.Generation, updatedAt: dto.UpdatedAt, modelStatus: dto.ModelStatus}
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
	if o.pruneLocked() {
		if err := o.persistLocked(); err != nil {
			return fmt.Errorf("persist lifecycle retention cleanup: %w", err)
		}
	}
	return nil
}

func (s *fileLifecycleStore) persistLocked(o *Orchestrator) error {
	snapshot := persistedLifecycle{SchemaVersion: lifecycleSchemaVersion, Jobs: make(map[string]*reviewRecordDTO, len(o.jobs)), Idempotency: make(map[string]string, len(o.idempotency)), Owners: make(map[string]string, len(o.owners)), NextGeneration: o.nextGeneration}
	for id, r := range o.jobs {
		snapshot.Jobs[id] = &reviewRecordDTO{Job: r.job, Findings: cloneFindings(r.findings), State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, Generation: r.generation, UpdatedAt: r.updatedAt, ModelStatus: r.modelStatus}
	}
	for key, id := range o.idempotency {
		snapshot.Idempotency[key] = id
	}
	for id, tenant := range o.owners {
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
	dirExisted := true
	if _, err := os.Stat(dirPath); errors.Is(err, os.ErrNotExist) {
		dirExisted = false
	} else if err != nil {
		return fmt.Errorf("inspect lifecycle directory: %w", err)
	}
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		return fmt.Errorf("create lifecycle directory: %w", err)
	}
	if !dirExisted {
		if err := syncDir(filepath.Dir(dirPath)); err != nil {
			return fmt.Errorf("sync lifecycle parent directory: %w", err)
		}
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
		return fmt.Errorf("close lifecycle snapshot: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace lifecycle snapshot: %w", err)
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return &uncertainPersistenceError{err: fmt.Errorf("sync lifecycle directory: %w", err)}
	}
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
			if (r.state == StateCompleted || r.state == StateCancelled) && !r.updatedAt.After(cutoff) {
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
	st := orchestratorState{jobs: make(map[string]*reviewRecord, len(o.jobs)), idempotency: cloneMap(o.idempotency), owners: cloneMap(o.owners), nextGeneration: o.nextGeneration, persistenceDirty: o.persistenceDirty}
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
