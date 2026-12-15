package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	// Record which ancestors are missing before creating them so their
	// directory entries can be synced afterwards (see syncCreatedParents).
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
	if err := syncCreatedParents(missing); err != nil {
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

// syncCreatedParents syncs the parent of each directory MkdirAll just
// created (deepest first), so a crash cannot lose a newly created
// dataset directory chain after Put has returned success. Directories
// that already existed are not re-synced.
func syncCreatedParents(missing []string) error {
	for _, dir := range missing {
		if err := syncDirPath(filepath.Dir(dir)); err != nil {
			return err
		}
	}
	return nil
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
