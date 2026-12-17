package bugbank

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrEntryConflict is returned by WriteProductionEntry when a production entry
// file already exists for the same ID with different content. The existing file
// is left untouched.
var ErrEntryConflict = errors.New("production bug-bank entry already exists with different content")

// syncProductionDirFunc is the directory fsync implementation used by
// WriteProductionEntry. Tests may override it to observe or fault-inject
// directory syncs.
var syncProductionDirFunc = syncProductionDir

// WriteProductionEntry validates and atomically writes one production bug-bank
// entry to <dir>/<entry.ID>.json with mode 0600 (creating dir with mode 0700
// if missing).
//
// Forbidden measurement/held-out directories and entries that fail
// entry.Validate() are rejected. Writes never follow a symlink at the target
// path and publish via temp file + fsync + hard link + directory fsync so no
// partial file is ever visible.
//
// Idempotency: if <entry.ID>.json already exists with identical content,
// WriteProductionEntry returns (false, nil). If it exists with different
// content, WriteProductionEntry returns (false, ErrEntryConflict) and leaves
// the existing file untouched.
func WriteProductionEntry(dir string, entry Entry) (bool, error) {
	trimmedDir := strings.TrimSpace(dir)
	cleaned := filepath.Clean(trimmedDir)
	if trimmedDir == "" || cleaned == "." {
		return false, errors.New("production bug-bank directory is empty")
	}
	if isForbiddenBankDir(cleaned) || isForbiddenBankDir(resolveExistingPrefix(cleaned)) {
		return false, fmt.Errorf("refusing to write to forbidden measurement/held-out directory %q", cleaned)
	}
	if IsEvalDatasetRoot(cleaned, os.Getenv) {
		return false, fmt.Errorf("%w: %q", ErrEvalDatasetRoot, cleaned)
	}
	if err := validateProductionEntryForWrite(entry); err != nil {
		return false, fmt.Errorf("validate production bug-bank entry: %w", err)
	}

	data, err := marshalProductionEntry(entry)
	if err != nil {
		return false, err
	}
	if len(data) > maxEntryFileBytes {
		return false, fmt.Errorf("production entry %q exceeds %d bytes", entry.ID, maxEntryFileBytes)
	}

	absDir, err := filepath.Abs(cleaned)
	if err != nil {
		return false, fmt.Errorf("resolve production bug-bank dir %q: %w", cleaned, err)
	}
	var missingDirs []string
	for cur := absDir; ; {
		if _, statErr := os.Stat(cur); statErr == nil {
			break
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return false, fmt.Errorf("stat production bug-bank dir %q: %w", cur, statErr)
		}
		missingDirs = append(missingDirs, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	if err := os.MkdirAll(cleaned, 0o700); err != nil {
		return false, fmt.Errorf("create production bug-bank dir %q: %w", cleaned, err)
	}
	if isForbiddenBankDir(resolveExistingPrefix(cleaned)) {
		return false, fmt.Errorf("refusing to write to forbidden measurement/held-out directory %q", cleaned)
	}
	if IsEvalDatasetRoot(cleaned, os.Getenv) {
		return false, fmt.Errorf("%w: %q", ErrEvalDatasetRoot, cleaned)
	}

	// Sync each newly created directory's parent top-down (shallowest to deepest)
	// so every created directory link is durable before acknowledging any write.
	for i := len(missingDirs) - 1; i >= 0; i-- {
		parent := filepath.Dir(missingDirs[i])
		if parent == missingDirs[i] {
			continue
		}
		if err := syncProductionDirFunc(parent); err != nil {
			return false, fmt.Errorf("sync production bug-bank parent dir %q: %w", parent, err)
		}
	}

	target := filepath.Join(cleaned, entry.ID+".json")
	if filepath.Base(target) != entry.ID+".json" {
		return false, fmt.Errorf("invalid production entry filename for %q", entry.ID)
	}

	// Fast-path check before creating a temp file: never follow symlinks.
	if info, statErr := os.Lstat(target); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("refusing to follow symlink at %q", target)
		}
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("target %q is not a regular file", target)
		}
		created, checkErr := checkExistingProductionEntry(target, data, entry)
		if checkErr == nil {
			if syncErr := syncProductionDirFunc(absDir); syncErr != nil {
				return false, fmt.Errorf("sync production bug-bank dir %q: %w", cleaned, syncErr)
			}
		}
		return created, checkErr
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, fmt.Errorf("stat production entry %q: %w", target, statErr)
	}

	tmp, err := os.CreateTemp(cleaned, ".pb-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create temporary production entry file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return false, fmt.Errorf("chmod temporary production entry file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, fmt.Errorf("write temporary production entry file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, fmt.Errorf("sync temporary production entry file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("close temporary production entry file: %w", err)
	}

	// os.Link is atomic, fails with EEXIST if target already exists, and does
	// not follow a symlink at target. Under concurrent identical writes, one
	// caller links the already-synced inode and the others observe EEXIST and
	// verify identical content cleanly.
	if err := os.Link(tmpName, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			created, checkErr := checkExistingProductionEntry(target, data, entry)
			if checkErr == nil {
				_ = os.Remove(tmpName)
				if syncErr := syncProductionDirFunc(absDir); syncErr != nil {
					return false, fmt.Errorf("sync production bug-bank dir %q: %w", cleaned, syncErr)
				}
			}
			return created, checkErr
		}
		return false, fmt.Errorf("link production entry %q: %w", target, err)
	}

	// Unlink the temporary name before syncing the directory so a crash after
	// return does not leave an orphaned .pb-*.tmp entry behind.
	_ = os.Remove(tmpName)
	if err := syncProductionDirFunc(absDir); err != nil {
		return false, fmt.Errorf("sync production bug-bank dir %q: %w", cleaned, err)
	}
	return true, nil
}

// ReadProductionEntry reads and validates a single production bug-bank entry
// by ID from dir without following symlinks.
func ReadProductionEntry(dir, id string) (Entry, error) {
	trimmedDir := strings.TrimSpace(dir)
	cleaned := filepath.Clean(trimmedDir)
	if trimmedDir == "" || cleaned == "." {
		return Entry{}, errors.New("production bug-bank directory is empty")
	}
	if isForbiddenBankDir(cleaned) || isForbiddenBankDir(resolveExistingPrefix(cleaned)) {
		return Entry{}, fmt.Errorf("refusing to read forbidden measurement/held-out directory %q", cleaned)
	}
	if IsEvalDatasetRoot(cleaned, os.Getenv) {
		return Entry{}, fmt.Errorf("%w: %q", ErrEvalDatasetRoot, cleaned)
	}
	if !productionEntryIDPattern.MatchString(id) || len(id) > 128 {
		return Entry{}, fmt.Errorf("invalid production entry id %q", id)
	}
	target := filepath.Join(cleaned, id+".json")
	raw, err := readRegularNoFollow(target)
	if err != nil {
		return Entry{}, err
	}
	entry, err := decodeValidatedProductionEntry(raw)
	if err != nil {
		return Entry{}, err
	}
	if entry.ID != id {
		return Entry{}, fmt.Errorf("production entry file %q contains mismatched id %q", id+".json", entry.ID)
	}
	return entry, nil
}

func validateProductionEntryForWrite(entry Entry) error {
	if err := entry.Validate(); err != nil {
		return err
	}
	// Enforce strict contracts/bug-bank-entry.schema.json compliance on write.
	if entry.Bank != BankProduction {
		return fmt.Errorf("entry bank must be exactly %q", BankProduction)
	}
	if entry.Purpose != "" {
		return errors.New("production bug-bank entry must not set purpose")
	}
	if entry.Provenance != nil && entry.Provenance.PRNumber != nil && *entry.Provenance.PRNumber < 1 {
		return fmt.Errorf("entry provenance pr_number %d must be >= 1", *entry.Provenance.PRNumber)
	}
	for _, field := range []struct {
		name     string
		val      string
		maxRunes int
	}{
		{"class", entry.Class, MaxClassChars},
		{"trigger", entry.Trigger, MaxHintFieldChars},
		{"guard_missing", entry.GuardMissing, MaxHintFieldChars},
		{"example", entry.Example, MaxHintFieldChars},
		{"trap", entry.Trap, MaxHintFieldChars},
		{"category", entry.Category, MaxHintFieldChars},
		{"root_cause", entry.RootCause, MaxHintFieldChars},
		{"fix_example", entry.FixExample, MaxHintFieldChars},
	} {
		if len([]rune(field.val)) > field.maxRunes {
			return fmt.Errorf("bug-bank entry %s raw length exceeds %d characters", field.name, field.maxRunes)
		}
	}
	return nil
}

func marshalProductionEntry(entry Entry) ([]byte, error) {
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode production entry %q: %w", entry.ID, err)
	}
	return append(data, '\n'), nil
}

func readRegularNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", path)
	}
	if info.Size() > maxEntryFileBytes {
		return nil, fmt.Errorf("file size %d exceeds %d bytes", info.Size(), maxEntryFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEntryFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", path, err)
	}
	if len(data) > maxEntryFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxEntryFileBytes)
	}
	return data, nil
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func decodeValidatedProductionEntry(data []byte) (Entry, error) {
	data = bytes.TrimPrefix(data, utf8BOM)
	var entry Entry
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entry); err != nil {
		return Entry{}, fmt.Errorf("decode: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Entry{}, errors.New("unexpected trailing JSON data")
	}
	if err := entry.Validate(); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func checkExistingProductionEntry(target string, wantBytes []byte, wantEntry Entry) (bool, error) {
	existingBytes, err := readRegularNoFollow(target)
	if err != nil {
		return false, fmt.Errorf("read existing production entry %q: %w", target, err)
	}
	if bytes.Equal(existingBytes, wantBytes) {
		return false, nil
	}
	existingEntry, decodeErr := decodeValidatedProductionEntry(existingBytes)
	if decodeErr == nil {
		a, errA := canonicalProductionEntryBytes(existingEntry)
		b, errB := canonicalProductionEntryBytes(wantEntry)
		if errA == nil && errB == nil && bytes.Equal(a, b) {
			return false, nil
		}
	}
	return false, fmt.Errorf("%w: %s", ErrEntryConflict, wantEntry.ID)
}

func canonicalProductionEntryBytes(entry Entry) ([]byte, error) {
	normalized := entry
	if entry.Provenance != nil {
		prov := *entry.Provenance
		if entry.Provenance.AdjudicatedAt != nil {
			utc := entry.Provenance.AdjudicatedAt.UTC()
			prov.AdjudicatedAt = &utc
		}
		normalized.Provenance = &prov
	}
	return json.Marshal(normalized)
}

func resolveExistingPrefix(path string) string {
	cur := filepath.Clean(path)
	if abs, err := filepath.Abs(cur); err == nil {
		cur = abs
	}
	suffix := ""
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			if suffix == "" {
				return resolved
			}
			return filepath.Join(resolved, suffix)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			if suffix == "" {
				return cur
			}
			return filepath.Join(cur, suffix)
		}
		if suffix == "" {
			suffix = filepath.Base(cur)
		} else {
			suffix = filepath.Join(filepath.Base(cur), suffix)
		}
		cur = parent
	}
}

func syncProductionDir(dir string) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
