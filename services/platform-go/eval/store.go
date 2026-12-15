package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Store is the on-disk dataset directory: one JSON file per entry, named
// after the entry id. The directory also holds a README describing the
// dataset; the store ignores every non-entry file.
type Store struct {
	dir string
}

// NewStore returns a store rooted at dir. The directory is created lazily
// on the first write so a read-only or absent directory does not break
// construction.
func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("dataset directory is required")
	}
	return &Store{dir: filepath.Clean(dir)}, nil
}

// Dir returns the dataset directory path.
func (s *Store) Dir() string { return s.dir }

// Count returns the number of dataset entry files without loading or
// validating them. It backs the recorder's capacity check.
func (s *Store) Count() (int, error) {
	dir, err := os.Open(s.dir)
	if err != nil {
		// The directory is created lazily on the first Put; a dataset
		// directory that does not exist yet is empty, not broken.
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("open dataset directory: %w", err)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(0)
	if err != nil {
		return 0, fmt.Errorf("list dataset directory: %w", err)
	}
	count := 0
	for _, name := range names {
		if strings.HasSuffix(name, ".json") {
			count++
		}
	}
	return count, nil
}

func (s *Store) pathFor(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", errors.New("entry id is required")
	}
	// Entry ids are generated (webhook) or seeded tags; reject anything
	// that could escape the dataset directory.
	for _, r := range id {
		if r < 'a' || r > 'z' {
			if r < '0' || r > '9' {
				if r != '-' && r != '.' {
					return "", fmt.Errorf("entry id %q contains unsupported characters", id)
				}
			}
		}
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// Exists reports whether an entry file for id is present.
func (s *Store) Exists(id string) bool {
	path, err := s.pathFor(id)
	if err != nil {
		return false
	}
	_, statErr := os.Stat(path)
	return statErr == nil
}

// Put validates and durably writes a new entry. Creation is atomic and
// non-replacing: the entry file is linked into place only when it does not
// exist yet, so a concurrent redelivery (or a confirm run in another
// process) can never overwrite a later state with the freshly recorded
// candidate. It fails when an entry with the same id already exists.
func (s *Store) Put(entry Entry) error {
	if err := entry.Validate(); err != nil {
		return fmt.Errorf("validate entry %s: %w", entry.ID, err)
	}
	path, err := s.pathFor(entry.ID)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return fmt.Errorf("entry %s already exists", entry.ID)
	}
	// Record which directory links this write is about to create so
	// initialization syncs only those parents (see ensureInitialized):
	// pre-provisioned ancestors that are merely searchable are never
	// opened for syncing.
	var missing []string
	for dir := s.dir; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		missing = append(missing, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create dataset directory: %w", err)
	}
	// First-write initialization is retryable: until the created links'
	// parents have been synced and the initialized marker written,
	// every Put re-attempts the pending syncs instead of treating a
	// visible but unsynced directory as established.
	if err := s.ensureInitialized(missing); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("encode dataset entry %s: %w", entry.ID, err)
	}
	tmp, err := os.CreateTemp(s.dir, ".entry-*.tmp")
	if err != nil {
		return fmt.Errorf("create dataset temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("protect dataset temporary file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write dataset entry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync dataset entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close dataset entry: %w", err)
	}
	// A hard link fails with EEXIST when the destination exists, which is
	// the atomic no-replace create the recorder needs; renaming would
	// silently overwrite a confirmed entry written by a concurrent process.
	if err := os.Link(tmpName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("entry %s already exists", entry.ID)
		}
		return fmt.Errorf("link dataset entry into place: %w", err)
	}
	return s.syncDir()
}

// Update rewrites an existing entry after a mutation (for example the
// confirm step changing status). Replacement is intentional here.
func (s *Store) Update(entry Entry) error {
	if err := entry.Validate(); err != nil {
		return fmt.Errorf("validate entry %s: %w", entry.ID, err)
	}
	path, err := s.pathFor(entry.ID)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("entry %s does not exist", entry.ID)
	}
	return s.write(path, entry)
}

// Confirm makes the directory entry for a previously written entry durable.
// It lets the recorder acknowledge a redelivered comment only after the
// durability barrier the first write may have failed to complete.
func (s *Store) Confirm() error {
	return s.syncDir()
}

func (s *Store) syncDir() error {
	return syncDirPath(s.dir)
}

func syncDirPath(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dataset directory for sync: %w", err)
	}
	defer handle.Close()
	if err := handle.Sync(); err != nil {
		return fmt.Errorf("sync dataset directory: %w", err)
	}
	return nil
}

func (s *Store) initializedPath() string {
	return filepath.Join(s.dir, ".store-initialized")
}

func (s *Store) pendingInitPath() string {
	return filepath.Join(s.dir, ".store-init-pending")
}

// ensureInitialized syncs the parents of the directory links this Put
// created (missing), so a crash cannot lose a newly created dataset
// directory after the write returned success. Only created links are
// synced: pre-existing ancestors are never opened, so a dataset under
// search-only ancestors keeps working. Pending syncs are recorded in a
// file inside the dataset directory before they run, so a failed or
// crashed attempt is resumed by the next write in any process instead
// of being forgotten when the directories become visible.
func (s *Store) ensureInitialized(missing []string) error {
	_, initErr := os.Stat(s.initializedPath())
	pendingData, pendingErr := os.ReadFile(s.pendingInitPath())
	if initErr == nil && errors.Is(pendingErr, os.ErrNotExist) {
		return nil
	}
	todo := []string{}
	queued := make(map[string]bool)
	queue := func(dir string) {
		if !queued[dir] {
			queued[dir] = true
			todo = append(todo, dir)
		}
	}
	if pendingErr == nil {
		for _, dir := range strings.Split(strings.TrimSpace(string(pendingData)), "\n") {
			if dir != "" {
				queue(dir)
			}
		}
	}
	for _, dir := range missing {
		queue(filepath.Dir(dir))
	}
	if len(todo) > 0 {
		if err := os.WriteFile(s.pendingInitPath(), []byte(strings.Join(todo, "\n")+"\n"), 0o600); err != nil {
			return fmt.Errorf("record pending dataset directory syncs: %w", err)
		}
		if err := s.syncDir(); err != nil {
			return err
		}
		for _, parent := range todo {
			if err := syncDirPath(parent); err != nil {
				return err
			}
		}
		if err := os.Remove(s.pendingInitPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear pending dataset directory syncs: %w", err)
		}
		if err := s.syncDir(); err != nil {
			return err
		}
	}
	marker, err := os.OpenFile(s.initializedPath(), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create dataset initialization marker: %w", err)
	}
	if err := marker.Close(); err != nil {
		return fmt.Errorf("close dataset initialization marker: %w", err)
	}
	return s.syncDir()
}

// lock acquires the store-wide file lock serializing conditional updates
// across processes (the platform and the eval CLI).
func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create dataset directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(s.dir, ".store.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open dataset lock file: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock dataset store: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, nil
}

// UpdateFunc atomically re-reads an entry, applies mutate to the current
// stored state, and writes the result when mutate reports a change.
// Both dataset writers (the platform and the eval CLI) route status
// changes through it so a stale read can never overwrite a concurrent
// confirmation. The returned entry is the stored state after the call.
func (s *Store) UpdateFunc(id string, mutate func(existing Entry) (updated Entry, changed bool, err error)) (Entry, error) {
	unlock, err := s.lock()
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	existing, err := s.Get(id)
	if err != nil {
		return Entry{}, err
	}
	updated, changed, err := mutate(existing)
	if err != nil {
		return Entry{}, err
	}
	if !changed {
		if err := s.syncDir(); err != nil {
			return Entry{}, err
		}
		return existing, nil
	}
	if updated.ID != id {
		return Entry{}, fmt.Errorf("dataset entry id %q does not match update target %q", updated.ID, id)
	}
	path, err := s.pathFor(id)
	if err != nil {
		return Entry{}, err
	}
	if err := s.write(path, updated); err != nil {
		return Entry{}, err
	}
	return updated, nil
}

// Get loads and validates one entry by id.
func (s *Store) Get(id string) (Entry, error) {
	path, err := s.pathFor(id)
	if err != nil {
		return Entry{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, fmt.Errorf("read dataset entry: %w", err)
	}
	var entry Entry
	if err := json.Unmarshal(data, &entry); err != nil {
		return Entry{}, fmt.Errorf("decode dataset entry %s: %w", id, err)
	}
	if entry.ID != id {
		return Entry{}, fmt.Errorf("dataset entry file %s holds entry id %q", id, entry.ID)
	}
	if err := entry.Validate(); err != nil {
		return Entry{}, fmt.Errorf("validate dataset entry %s: %w", id, err)
	}
	return entry, nil
}

// ListResult is the outcome of listing the dataset directory.
type ListResult struct {
	Entries []Entry
	// InvalidFiles counts non-entry JSON files that failed validation; the
	// entry id (when recoverable) and failure reason are in Errors.
	InvalidFiles int
	Errors       []string
}

// List loads every valid entry file in the dataset directory. Invalid or
// unreadable files are skipped and reported, so one bad file cannot block
// replay over the rest of the dataset.
func (s *Store) List() (ListResult, error) {
	items, err := os.ReadDir(s.dir)
	if err != nil {
		return ListResult{}, fmt.Errorf("read dataset directory: %w", err)
	}
	result := ListResult{Entries: []Entry{}}
	for _, item := range items {
		if item.IsDir() || item.Name() == "README.md" || !strings.HasSuffix(item.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(item.Name(), ".json")
		entry, err := s.Get(id)
		if err != nil {
			result.InvalidFiles++
			result.Errors = append(result.Errors, err.Error())
			continue
		}
		result.Entries = append(result.Entries, entry)
	}
	sort.Slice(result.Entries, func(i, j int) bool { return result.Entries[i].ID < result.Entries[j].ID })
	return result, nil
}

// write atomically replaces one entry file: temp file in the dataset
// directory, fsync, rename, then a directory fsync so the rename itself is
// durable. This mirrors the lifecycle snapshot durability rules. Only
// Update uses it; Put creates non-replacing via a hard link.
func (s *Store) write(path string, entry Entry) error {
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("encode dataset entry %s: %w", entry.ID, err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create dataset directory: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".entry-*.tmp")
	if err != nil {
		return fmt.Errorf("create dataset temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("protect dataset temporary file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write dataset entry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync dataset entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close dataset entry: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace dataset entry: %w", err)
	}
	return s.syncDir()
}
