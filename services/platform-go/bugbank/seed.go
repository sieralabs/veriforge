package bugbank

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed seed/*.json
var embeddedSeedFS embed.FS

// SeedEntries parses and validates the embedded reviewed production bug-bank
// seed shipped in the binary. Any malformed, invalid, duplicate, or forbidden
// measurement/held-out seed entry returns an error rather than being silently
// skipped.
func SeedEntries() ([]Entry, error) {
	return loadSeedEntriesFromFS(embeddedSeedFS, "seed")
}

func loadSeedEntriesFromFS(fsys fs.FS, dir string) ([]Entry, error) {
	dirEntries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read embedded bug-bank seed dir %q: %w", dir, err)
	}

	sort.Slice(dirEntries, func(i, j int) bool {
		return dirEntries[i].Name() < dirEntries[j].Name()
	})

	var entries []Entry
	seenIDs := make(map[string]bool)

	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			return nil, fmt.Errorf("stat embedded seed %q: %w", name, err)
		}
		if info.Size() > maxEntryFileBytes {
			return nil, fmt.Errorf("embedded seed %q size %d exceeds %d bytes", name, info.Size(), maxEntryFileBytes)
		}
		data, err := fs.ReadFile(fsys, path.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read embedded seed %q: %w", name, err)
		}
		if len(data) > maxEntryFileBytes {
			return nil, fmt.Errorf("embedded seed %q exceeds %d bytes", name, maxEntryFileBytes)
		}
		entry, err := decodeValidatedProductionEntry(data)
		if err != nil {
			return nil, fmt.Errorf("invalid embedded seed %q: %w", name, err)
		}
		if seenIDs[entry.ID] {
			return nil, fmt.Errorf("duplicate embedded seed id %q in %q", entry.ID, name)
		}
		seenIDs[entry.ID] = true
		entries = append(entries, entry)
	}

	return entries, nil
}

// MergeEntries combines on-disk production entries with embedded seed entries,
// deduplicating by entry ID. Valid on-disk entries take precedence over seed
// entries with the same ID so operators can override a shipped seed without
// rebuilding the binary. Any invalid or measurement/held-out entry is dropped.
func MergeEntries(dirEntries, seedEntries []Entry) []Entry {
	merged := make([]Entry, 0, len(dirEntries)+len(seedEntries))
	seenIDs := make(map[string]bool, len(dirEntries)+len(seedEntries))

	appendValid := func(list []Entry) {
		for _, entry := range list {
			if err := entry.Validate(); err != nil {
				continue
			}
			if seenIDs[entry.ID] {
				continue
			}
			seenIDs[entry.ID] = true
			merged = append(merged, entry)
		}
	}

	appendValid(dirEntries)
	appendValid(seedEntries)
	return merged
}
