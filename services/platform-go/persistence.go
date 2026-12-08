package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	Job         ReviewJob `json:"job"`
	State       JobState  `json:"state"`
	Attempts    int       `json:"attempts"`
	Fingerprint string    `json:"fingerprint"`
	Generation  uint64    `json:"generation"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type fileLifecycleStore struct {
	path    string
	options PersistenceOptions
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
	o.nextGeneration = snapshot.NextGeneration
	for _, dto := range snapshot.Jobs {
		if dto != nil && dto.Generation > o.nextGeneration {
			o.nextGeneration = dto.Generation
		}
	}
	for id, dto := range snapshot.Jobs {
		if dto == nil || dto.Job.JobID != id {
			return fmt.Errorf("invalid lifecycle record %q", id)
		}
		r := &reviewRecord{job: dto.Job, state: dto.State, attempts: dto.Attempts, fingerprint: dto.Fingerprint, generation: dto.Generation, updatedAt: dto.UpdatedAt}
		if r.state == StateRunning {
			r.state = StateQueued
			r.generation = o.advanceGenerationLocked()
			r.updatedAt = s.now()
		}
		o.jobs[id] = r
	}
	for key, id := range snapshot.Idempotency {
		if _, ok := o.jobs[id]; ok {
			o.idempotency[key] = id
		}
	}
	for id, tenant := range snapshot.Owners {
		if _, ok := o.jobs[id]; ok && tenant != "" {
			o.owners[id] = tenant
		}
	}
	o.pruneLocked()
	return nil
}

func (s *fileLifecycleStore) persistLocked(o *Orchestrator) error {
	snapshot := persistedLifecycle{SchemaVersion: lifecycleSchemaVersion, Jobs: make(map[string]*reviewRecordDTO, len(o.jobs)), Idempotency: make(map[string]string, len(o.idempotency)), Owners: make(map[string]string, len(o.owners)), NextGeneration: o.nextGeneration}
	for id, r := range o.jobs {
		snapshot.Jobs[id] = &reviewRecordDTO{Job: r.job, State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, Generation: r.generation, UpdatedAt: r.updatedAt}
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
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create lifecycle directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".lifecycle-*.tmp")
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
	return nil
}

func (o *Orchestrator) persistLocked() error {
	if o.store == nil {
		return nil
	}
	return o.store.persistLocked(o)
}

func (o *Orchestrator) pruneLocked() {
	retention := o.terminalRetention()
	if retention <= 0 {
		return
	}
	cutoff := o.now().Add(-retention)
	for id, r := range o.jobs {
		if (r.state == StateCompleted || r.state == StateCancelled) && !r.updatedAt.After(cutoff) {
			delete(o.jobs, id)
			delete(o.owners, id)
			for key, mappedID := range o.idempotency {
				if mappedID == id {
					delete(o.idempotency, key)
				}
			}
		}
	}
}

// Claim reserves a queued job and returns its generation token. A worker must
// present that token to Complete or Fail; stale workers are rejected after
// restart, cancellation, or a later retry.
func (o *Orchestrator) Claim(jobID string) (ReviewJob, uint64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return ReviewJob{}, 0, errors.New("job not found")
	}
	if r.state != StateQueued {
		return ReviewJob{}, 0, errors.New("job is not queued")
	}
	backup := o.captureMemoryLocked()
	r.state = StateRunning
	r.attempts++
	r.generation = o.advanceGenerationLocked()
	r.updatedAt = o.now()
	if o.store != nil {
		if err := o.persistLocked(); err != nil {
			o.restoreMemoryLocked(backup)
			return ReviewJob{}, 0, err
		}
	}
	return r.job, r.generation, nil
}

func (o *Orchestrator) finishWithGeneration(jobID string, generation uint64, state JobState) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return errors.New("job not found")
	}
	if r.state != StateRunning || r.generation != generation {
		return errors.New("stale generation token")
	}
	backup := o.captureMemoryLocked()
	r.state = state
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		o.restoreMemoryLocked(backup)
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
