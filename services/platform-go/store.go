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

const jobStoreSchemaVersion = 1

// jobStoreFile is the durable database contract. Writes are replaced atomically;
// callers must treat the file as an implementation detail and use this package.
type jobStoreFile struct {
	SchemaVersion int                     `json:"schema_version"`
	Jobs          map[string]persistedJob `json:"jobs"`
	Idempotency   map[string]string       `json:"idempotency"`
}

type persistedJob struct {
	Job         ReviewJob `json:"job"`
	State       JobState  `json:"state"`
	Attempts    int       `json:"attempts"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// jobStore is a small durable database suitable for the initial single-process
// deployment. The contract and atomic replacement make backup/restore explicit;
// deployments needing multi-writer coordination should replace this component.
type jobStore struct{ path string }

func newJobStore(path string) (*jobStore, error) {
	if path == "" {
		return nil, errors.New("job store path is required")
	}
	return &jobStore{path: path}, nil
}

func (s *jobStore) load() (jobStoreFile, error) {
	state := jobStoreFile{SchemaVersion: jobStoreSchemaVersion, Jobs: map[string]persistedJob{}, Idempotency: map[string]string{}}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read job store: %w", err)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("decode job store: %w", err)
	}
	if state.SchemaVersion != jobStoreSchemaVersion {
		return state, fmt.Errorf("unsupported job store schema version %d", state.SchemaVersion)
	}
	if state.Jobs == nil {
		state.Jobs = map[string]persistedJob{}
	}
	if state.Idempotency == nil {
		state.Idempotency = map[string]string{}
	}
	return state, nil
}

func (s *jobStore) save(state jobStoreFile) error {
	state.SchemaVersion = jobStoreSchemaVersion
	if state.Jobs == nil {
		state.Jobs = map[string]persistedJob{}
	}
	if state.Idempotency == nil {
		state.Idempotency = map[string]string{}
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode job store: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create job store directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".jobs-*.tmp")
	if err != nil {
		return fmt.Errorf("create job store temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write job store: %w", err)
	}
	if err = os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace job store: %w", err)
	}
	return nil
}

func (s *jobStore) backup(destination string) error {
	state, err := s.load()
	if err != nil {
		return err
	}
	backup, err := newJobStore(destination)
	if err != nil {
		return err
	}
	return backup.save(state)
}

func (s *jobStore) restore(source string) error {
	backup, err := newJobStore(source)
	if err != nil {
		return err
	}
	state, err := backup.load()
	if err != nil {
		return err
	}
	return s.save(state)
}

func sortedQueued(state jobStoreFile) []persistedJob {
	jobs := make([]persistedJob, 0, len(state.Jobs))
	for _, job := range state.Jobs {
		if job.State == StateQueued {
			jobs = append(jobs, job)
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.Before(jobs[j].CreatedAt) })
	return jobs
}
