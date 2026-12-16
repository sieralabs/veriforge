package bugbank

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

const (
	// DefaultProductionSubdir is the dedicated subdirectory under
	// VERIFORGE_EVAL_DATASET_DIR holding production bug-bank entries.
	// Keeping it separate from the eval-dataset root (vb-*.json) ensures
	// measurement/eval fixtures are never read by the production loader.
	DefaultProductionSubdir = "production"

	maxEntryFileBytes = 64 << 10 // 64 KiB per production entry JSON file
	maxLoadedEntries  = 10000
)

// ErrEvalDatasetRoot is returned when a production bug-bank operation targets
// the eval dataset root directory (VERIFORGE_EVAL_DATASET_DIR or its default)
// rather than a dedicated subdirectory such as <eval-root>/production.
var ErrEvalDatasetRoot = errors.New("production bug-bank directory cannot be the eval dataset root")

// LoadSkip records a file skipped while loading a production bank directory.
type LoadSkip struct {
	File   string
	Reason string
}

// ProductionDirFromEnv resolves the production bug-bank directory:
// VERIFORGE_BUGBANK_PRODUCTION_DIR when set, otherwise
// <VERIFORGE_EVAL_DATASET_DIR>/production.
func ProductionDirFromEnv(getenv func(string) string) string {
	if dir := strings.TrimSpace(getenv("VERIFORGE_BUGBANK_PRODUCTION_DIR")); dir != "" {
		return filepath.Clean(dir)
	}
	return filepath.Join(eval.DatasetDirFromEnv(getenv), DefaultProductionSubdir)
}

// SameCanonicalDir reports whether a and b resolve to the same canonical
// directory path, resolving symlinks across the longest existing prefix of each.
func SameCanonicalDir(a, b string) bool {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	if ta == "" || tb == "" {
		return false
	}
	return resolveExistingPrefix(ta) == resolveExistingPrefix(tb)
}

// IsEvalDatasetRoot reports whether dir resolves to the same canonical
// directory as eval.DatasetDirFromEnv(getenv).
func IsEvalDatasetRoot(dir string, getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return SameCanonicalDir(dir, eval.DatasetDirFromEnv(getenv))
}

// isForbiddenBankDir rejects directories whose path clearly points to a
// measurement, held-out, or h2h evaluation bank.
func isForbiddenBankDir(dir string) bool {
	cleaned := filepath.Clean(dir)
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		lower := strings.ToLower(strings.TrimSpace(seg))
		switch lower {
		case "measurement", "measurements", "held-out", "held_out", "heldout", "eval-h2h":
			return true
		}
	}
	return false
}

// LoadProductionDir loads all valid production bug-bank entries directly inside
// dir. Missing directories return an empty slice and nil error (an empty
// production bank is valid and safe). Subdirectories, symlinks, non-JSON files,
// eval fixtures, and measurement/held-out entries are skipped and reported in
// skips.
func LoadProductionDir(dir string) ([]Entry, []LoadSkip, error) {
	trimmedDir := strings.TrimSpace(dir)
	cleaned := filepath.Clean(trimmedDir)
	if trimmedDir == "" || cleaned == "." {
		return nil, nil, errors.New("production bug-bank directory is empty")
	}
	if isForbiddenBankDir(cleaned) || isForbiddenBankDir(resolveExistingPrefix(cleaned)) {
		return nil, nil, fmt.Errorf("refusing to load forbidden measurement/held-out directory %q", cleaned)
	}
	if IsEvalDatasetRoot(cleaned, os.Getenv) {
		return nil, nil, fmt.Errorf("%w: %q", ErrEvalDatasetRoot, cleaned)
	}
	dirEntries, err := os.ReadDir(cleaned)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read production bug-bank dir %q: %w", cleaned, err)
	}

	sort.Slice(dirEntries, func(i, j int) bool {
		return dirEntries[i].Name() < dirEntries[j].Name()
	})

	var entries []Entry
	var skips []LoadSkip
	seenIDs := make(map[string]bool)

	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		if de.Type()&os.ModeSymlink != 0 {
			skips = append(skips, LoadSkip{File: name, Reason: "symlink skipped"})
			continue
		}
		if !de.Type().IsRegular() {
			skips = append(skips, LoadSkip{File: name, Reason: "non-regular file skipped"})
			continue
		}
		if len(entries) >= maxLoadedEntries {
			skips = append(skips, LoadSkip{File: name, Reason: "max entry limit reached"})
			continue
		}

		path := filepath.Join(cleaned, name)
		entry, loadErr := readProductionEntryFile(path)
		if loadErr != nil {
			skips = append(skips, LoadSkip{File: name, Reason: loadErr.Error()})
			continue
		}
		if seenIDs[entry.ID] {
			skips = append(skips, LoadSkip{File: name, Reason: fmt.Sprintf("duplicate entry id %q", entry.ID)})
			continue
		}
		seenIDs[entry.ID] = true
		entries = append(entries, entry)
	}

	return entries, skips, nil
}

func readProductionEntryFile(path string) (Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return Entry{}, fmt.Errorf("stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Entry{}, errors.New("not a regular file")
	}
	if info.Size() > maxEntryFileBytes {
		return Entry{}, fmt.Errorf("file size %d exceeds %d bytes", info.Size(), maxEntryFileBytes)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxEntryFileBytes+1))
	if err != nil {
		return Entry{}, fmt.Errorf("read: %w", err)
	}
	if len(data) > maxEntryFileBytes {
		return Entry{}, fmt.Errorf("file exceeds %d bytes", maxEntryFileBytes)
	}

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
