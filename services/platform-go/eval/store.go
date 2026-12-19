package eval

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	// Resolve relative paths once so journal plans always record
	// absolute directories that later processes can discover.
	// Canonicalize the existing prefix so a symlink alias of the same
	// dataset shares one store identity and one journal chain.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve dataset directory: %w", err)
	}
	return &Store{dir: canonicalStorePath(abs)}, nil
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
	// Record which directory links this write is about to create, and
	// the highest existing ancestor to journal the plan in, so
	// initialization syncs only those parents (see ensureInitialized):
	// pre-provisioned ancestors that are merely searchable are never
	// opened for syncing.
	var missing []string
	anchor := s.dir
	for dir := s.dir; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			anchor = dir
			break
		}
		missing = append(missing, dir)
		if filepath.Dir(dir) == dir {
			anchor = dir
			break
		}
	}
	// First-write initialization is retryable and journaled before any
	// directory link is created: until the created links' parents have
	// been synced and the initialized marker written, every Put resumes
	// the pending syncs instead of treating a visible but unsynced
	// directory as established.
	if err := s.ensureInitialized(missing, anchor); err != nil {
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

// DeleteCandidate removes an entry only while it is still a
// candidate with the given origin, under the store lock. It frees
// the dataset slot of an export staged candidate that will never be
// promoted (its decision was withdrawn).
func (s *Store) DeleteCandidate(id, origin string) (bool, error) {
	// An uncreated dataset holds no candidate; do not initialize
	// one (the lock file creation would) just to delete from it.
	if _, err := os.Stat(s.dir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	unlock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	entry, err := s.Get(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Already absent: still retry the directory sync so a
			// removal whose sync previously failed is not left
			// silently undurable.
			if syncErr := s.syncDir(); syncErr != nil {
				return false, syncErr
			}
			return false, nil
		}
		return false, err
	}
	if entry.Status != StatusCandidate || entry.Origin != origin {
		return false, nil
	}
	path, err := s.pathFor(id)
	if err != nil {
		return false, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove staged dataset entry: %w", err)
	}
	if err := s.syncDir(); err != nil {
		return false, err
	}
	return true, nil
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

// syncDirPath is a var so tests can record the exact sync targets.
// Targets are opened as directories without following symlinks, so
// a special file named by a journal fails immediately instead of
// blocking the open.
var syncDirPath = func(dir string) error {
	handle, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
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

func (s *Store) initJournalPath(anchor string) string {
	sum := sha256.Sum256([]byte(s.dir))
	return filepath.Join(anchor, ".veriforge-store-init-"+hex.EncodeToString(sum[:])[:12]+".pending")
}

// ensureInitialized journals the initialization plan in the anchor (the
// highest existing ancestor) BEFORE creating directory links, then
// syncs the parents of the links it creates (missing), so a crash
// cannot lose a newly created dataset directory after a write returned
// success. Only created links are synced: pre-existing ancestors are
// never opened, so a dataset under search-only ancestors keeps working.
// A journal left by a concurrent or crashed writer takes precedence
// over the initialized marker: its syncs always run to completion
// before the marker is rewritten, so no writer can acknowledge while
// another writer's created links are still unsynced.
// validInitJournal reports whether journal contents are a complete plan:
// non-empty with every line an absolute directory path. A partial copy
// left by a failed write is invalid and must not suppress an intact
// ancestor journal.
// maxInitJournalBytes bounds journal files; writers refuse plans
// that recovery could not read back.
const maxInitJournalBytes = 1 << 20

// encodeInitJournal renders a sync plan as a JSON string array.
// Each path is base64-prefixed so arbitrary filesystem bytes
// (newlines, invalid UTF-8) survive exactly; plain elements from
// earlier JSON journals decode as themselves.
func encodeInitJournal(dirs []string) []byte {
	elems := make([]string, len(dirs))
	for i, dir := range dirs {
		elems[i] = "b64:" + base64.RawStdEncoding.EncodeToString([]byte(dir))
	}
	encoded, err := json.Marshal(elems)
	if err != nil {
		return nil
	}
	return append(encoded, '\n')
}

func decodeInitJournalElems(elems []string) []string {
	dirs := make([]string, len(elems))
	for i, elem := range elems {
		if strings.HasPrefix(elem, "b64:") {
			if decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(elem, "b64:")); err == nil {
				dirs[i] = string(decoded)
				continue
			}
		}
		dirs[i] = elem
	}
	return dirs
}

// initJournalLines decodes journal contents. New journals are a
// JSON string array, so a directory name containing a newline stays
// one record; legacy newline-separated journals are still read,
// splitting on the terminating newline only so a trailing space in
// a directory name survives.
func initJournalLines(data []byte) []string {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "[") {
		var elems []string
		if err := json.Unmarshal([]byte(trimmed), &elems); err == nil {
			return decodeInitJournalElems(elems)
		}
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// readInitJournalFile reads a journal without ever blocking on a
// special file: the open is nonblocking and does not follow
// symlinks, the descriptor must refer to a regular file, and the
// read is bounded.
var errUntrustedInitJournal = errors.New("untrusted init journal")

func isTrustedJournalOwnership(info os.FileInfo) bool {
	if !info.Mode().IsRegular() {
		return false
	}
	if info.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Geteuid())
}

func isSharedWritableDir(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil {
		return true
	}
	if info.Mode().Perm()&0o002 != 0 {
		return true
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Geteuid()) && info.Mode().Perm()&0o020 != 0 {
			return true
		}
	}
	return false
}

func readInitJournalFile(path string) ([]byte, error) {
	// In shared/world-writable ancestor directories (e.g. /tmp), verify entry
	// ownership before opening so an unreadable file planted by another user
	// is rejected as untrusted rather than failing recovery.
	if isSharedWritableDir(filepath.Dir(path)) {
		linfo, lerr := os.Lstat(path)
		if lerr != nil {
			return nil, lerr
		}
		if !isTrustedJournalOwnership(linfo) {
			return nil, fmt.Errorf("%w: %s", errUntrustedInitJournal, path)
		}
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("init journal %s is not a regular file", path)
	}
	if !isTrustedJournalOwnership(info) {
		return nil, fmt.Errorf("%w: %s", errUntrustedInitJournal, path)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxInitJournalBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxInitJournalBytes {
		return nil, fmt.Errorf("init journal %s exceeds size limit", path)
	}
	return data, nil
}

// canonicalStorePath resolves symlinks in the longest existing
// prefix of path and reattaches the not-yet-existing remainder
// lexically, so paths below a not-yet-created directory still
// canonicalize through their existing ancestors.
func canonicalStorePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	suffix := ""
	for cur := abs; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			if suffix == "" {
				return resolved
			}
			return filepath.Join(resolved, suffix)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		suffix = filepath.Join(filepath.Base(cur), suffix)
		cur = parent
	}
}

// pathOnStoreChain reports whether dir is storeDir itself or one of
// its ancestors: the directories whose sync this store's own writes
// depend on. Both paths are canonicalized first so a symlink alias
// of the same directory still matches the chain.
func pathOnStoreChain(dir, storeDir string) bool {
	dir = canonicalStorePath(dir)
	storeDir = canonicalStorePath(storeDir)
	if dir == storeDir {
		return true
	}
	rel, err := filepath.Rel(dir, storeDir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validInitJournal(data []byte) bool {
	// A journal that opens as JSON must parse as JSON: falling back
	// to legacy line splitting would let a truncated plan pass (and
	// suppress an intact ancestor copy) with fragment paths.
	if strings.HasPrefix(strings.TrimSpace(string(data)), "[") {
		var elems []string
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &elems); err != nil || len(elems) == 0 {
			return false
		}
		for _, dir := range decodeInitJournalElems(elems) {
			if dir == "" || !filepath.IsAbs(dir) {
				return false
			}
		}
		return true
	}
	lines := initJournalLines(data)
	if len(lines) == 0 {
		return false
	}
	for _, dir := range lines {
		if dir == "" || !filepath.IsAbs(dir) {
			return false
		}
	}
	return true
}

// writeInitJournal publishes a journal atomically (temp file, fsync,
// rename, directory sync) so readers only ever see complete plans.
func writeInitJournal(path string, dirs []string) error {
	// Refuse a plan recovery could not read back, before any
	// directory is created for it.
	encoded := encodeInitJournal(dirs)
	if encoded == nil || len(encoded) > maxInitJournalBytes {
		return fmt.Errorf("record pending dataset directory syncs: plan exceeds recoverable size")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".init-journal-*")
	if err != nil {
		return fmt.Errorf("record pending dataset directory syncs: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(encoded); err != nil {
		tmp.Close()
		return fmt.Errorf("record pending dataset directory syncs: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("record pending dataset directory syncs: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("record pending dataset directory syncs: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("record pending dataset directory syncs: %w", err)
	}
	return syncDirPath(filepath.Dir(path))
}

// findInitJournal locates an initialization journal left by a concurrent
// or crashed writer: the leaf copy first, then journals in ancestors
// from the leaf upward (the creating writer's anchor is an ancestor
// once the dataset directory exists). Incomplete copies are skipped in
// favor of an intact ancestor plan.
func (s *Store) findInitJournal() (string, []byte, bool, error) {
	ownPath := ""
	var lines []string
	var readErr error
	seen := make(map[string]bool)
	noteRead := func(err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errUntrustedInitJournal) && readErr == nil {
			readErr = err
		}
	}
	collect := func(data []byte, foreign bool) {
		for _, dir := range initJournalLines(data) {
			if dir == "" {
				continue
			}
			// Always validate and persist the canonical filesystem path
			// (not the raw uncleaned string) and restrict recovered
			// targets to this store's own ancestor chain so neither
			// foreign nor ancestor journals can inject arbitrary sync
			// targets.
			canon := canonicalStorePath(dir)
			if canon == "" || !pathOnStoreChain(canon, s.dir) {
				continue
			}
			if seen[canon] {
				continue
			}
			seen[canon] = true
			lines = append(lines, canon)
		}
	}
	ownName := filepath.Base(s.initJournalPath(s.dir))
	if path := s.initJournalPath(s.dir); path != "" {
		data, err := readInitJournalFile(path)
		noteRead(err)
		if err == nil && validInitJournal(data) {
			ownPath = path
			collect(data, false)
		}
	}
	// Sweep every ancestor for any store's initialization journal: the
	// adjudication store defaults under the dataset directory and may
	// have created a shared ancestor whose sync is still pending, and
	// vice versa through the missed store's own sweep.
	for dir := s.dir; ; dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasPrefix(name, ".veriforge-") || !strings.HasSuffix(name, ".pending") || name == ownName {
					continue
				}
				// Foreign read errors are ignored: an unreadable
				// unrelated journal in a shared ancestor must not
				// block an initialized healthy store. Only own
				// journal failures are fatal (above and below).
				data, err := readInitJournalFile(filepath.Join(dir, name))
				_ = err
				if err == nil && validInitJournal(data) {
					collect(data, true)
				}
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if ownPath == "" {
		for dir := filepath.Dir(s.dir); ; dir = filepath.Dir(dir) {
			path := s.initJournalPath(dir)
			data, err := readInitJournalFile(path)
			noteRead(err)
			if err == nil && validInitJournal(data) {
				ownPath = path
				collect(data, false)
				break
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	// An unreadable journal is not an absent one: fail so the
	// caller cannot acknowledge a write while recorded parent syncs
	// may still be pending. Only an intact OWN copy (leaf or anchor
	// fallback, ownPath set) suppresses the error; a foreign
	// journal may carry only part of this store's plan.
	if readErr != nil && ownPath == "" {
		return "", nil, false, fmt.Errorf("read init journal: %w", readErr)
	}
	if len(lines) == 0 {
		return ownPath, nil, false, nil
	}
	// Transport the aggregated plan as JSON too: joining with
	// newlines would split a directory name containing one into
	// separate records before the caller re-parses it.
	encoded := encodeInitJournal(lines)
	if encoded == nil {
		return ownPath, nil, false, nil
	}
	return ownPath, encoded, true, nil
}

func (s *Store) ensureInitialized(missing []string, anchor string) error {
	journalPath := s.initJournalPath(anchor)
	leafJournalPath := s.initJournalPath(s.dir)
	_, initErr := os.Stat(s.initializedPath())
	foundPath, journalData, anyJournal, journalErr := s.findInitJournal()
	if journalErr != nil {
		return journalErr
	}
	if initErr == nil && !anyJournal && len(missing) == 0 {
		return nil
	}
	todo := []string{}
	queued := make(map[string]bool)
	queue := func(dir string) {
		canon := canonicalStorePath(dir)
		if canon == "" || !pathOnStoreChain(canon, s.dir) {
			return
		}
		if !queued[canon] {
			queued[canon] = true
			todo = append(todo, canon)
		}
	}
	if anyJournal {
		// Split on the terminating newline only: trimming the whole
		// journal would eat a trailing space from a parent directory
		// name and sync the wrong sibling instead.
		for _, dir := range initJournalLines(journalData) {
			if dir != "" {
				queue(dir)
			}
		}
	}
	for _, dir := range missing {
		queue(filepath.Dir(dir))
	}
	if len(todo) > 0 {
		if err := writeInitJournal(journalPath, todo); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create dataset directory: %w", err)
	}
	if len(todo) > 0 {
		// Leaf copy: once the dataset directory exists, later writers
		// anchor their lookup at the leaf, so the plan must also be
		// discoverable there. The anchor journal remains as well; a
		// failure here leaves it to resume from.
		if err := writeInitJournal(leafJournalPath, todo); err != nil {
			return err
		}
	}
	for _, parent := range todo {
		if err := syncDirPath(parent); err != nil {
			// A missing directory on this store's own chain is a
			// required parent whose sync cannot be skipped or
			// discarded: keep the journal and fail so the next
			// writer retries. Only off-chain targets (possible in
			// this store's own journal after a config move) may be
			// tolerated as gone.
			if errors.Is(err, os.ErrNotExist) && !pathOnStoreChain(parent, s.dir) {
				continue
			}
			return err
		}
	}
	if len(todo) > 0 {
		for _, path := range []string{foundPath, journalPath, leafJournalPath} {
			if path == "" {
				continue
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("clear pending dataset directory syncs: %w", err)
			}
		}
		if err := syncDirPath(anchor); err != nil {
			return err
		}
		if err := s.syncDir(); err != nil {
			return err
		}
	}
	if initErr == nil {
		return nil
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
// across processes (the platform and the eval CLI). It never creates
// the dataset directory: lock-time creation would be unjournaled, and a
// later Put would mistake the visible directory for an initialized one.
func (s *Store) lock() (func(), error) {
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
	if err := updated.Validate(); err != nil {
		return Entry{}, fmt.Errorf("validate entry %s: %w", updated.ID, err)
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
