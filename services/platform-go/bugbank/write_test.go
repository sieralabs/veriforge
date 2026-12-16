package bugbank

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestWriteProductionEntryCreateIdempotentAndConflict(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "nested", "production")
	now := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	entry := testOnlyGoPathTraversalEntry()
	entry.Provenance.AdjudicatedAt = &now

	created, err := WriteProductionEntry(prodDir, entry)
	if err != nil {
		t.Fatalf("WriteProductionEntry create failed: %v", err)
	}
	if !created {
		t.Fatalf("created = false, want true")
	}

	dirInfo, err := os.Stat(prodDir)
	if err != nil {
		t.Fatalf("stat prodDir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", perm)
	}

	filePath := filepath.Join(prodDir, entry.ID+".json")
	fileInfo, err := os.Lstat(filePath)
	if err != nil {
		t.Fatalf("lstat entry file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file perm = %o, want 0600", perm)
	}

	loaded, skips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	if len(skips) != 0 || len(loaded) != 1 || loaded[0].ID != entry.ID {
		t.Fatalf("loaded = %d skips = %d, want 1 entry (%q)", len(loaded), len(skips), entry.ID)
	}

	// Idempotent rewrite with identical content returns created=false, nil error.
	created, err = WriteProductionEntry(prodDir, entry)
	if err != nil {
		t.Fatalf("idempotent WriteProductionEntry failed: %v", err)
	}
	if created {
		t.Fatalf("idempotent write returned created=true, want false")
	}

	// Conflict with same ID and different content returns ErrEntryConflict and
	// leaves existing file untouched.
	originalBytes, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read original bytes: %v", err)
	}
	modified := entry
	modified.Trigger = "Different trigger text for conflict verification"
	created, err = WriteProductionEntry(prodDir, modified)
	if !errors.Is(err, ErrEntryConflict) {
		t.Fatalf("conflict write err = %v, want ErrEntryConflict", err)
	}
	if created {
		t.Fatalf("conflict write returned created=true, want false")
	}
	afterBytes, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read after-conflict bytes: %v", err)
	}
	if string(afterBytes) != string(originalBytes) {
		t.Fatalf("conflict modified existing file on disk")
	}
}

func TestWriteProductionEntryRejectsForbiddenDirsAndHeldOutEntries(t *testing.T) {
	entry := testOnlyGoPathTraversalEntry()

	// Forbidden directories.
	base := t.TempDir()
	for _, seg := range []string{"measurement", "measurements", "held-out", "held_out", "heldout", "eval-h2h"} {
		badDir := filepath.Join(base, seg)
		if created, err := WriteProductionEntry(badDir, entry); err == nil || created {
			t.Fatalf("WriteProductionEntry(%q) = (%v, %v), want error", badDir, created, err)
		}
		if _, statErr := os.Stat(badDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("forbidden dir %q should not have been created", badDir)
		}
	}

	// Empty directory.
	if created, err := WriteProductionEntry("   ", entry); err == nil || created {
		t.Fatalf("WriteProductionEntry empty dir = (%v, %v), want error", created, err)
	}

	// Symlink directory pointing to a forbidden dir.
	forbiddenReal := filepath.Join(base, "held-out-real", "held-out")
	if err := os.MkdirAll(forbiddenReal, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkDir := filepath.Join(base, "innocent-link")
	if err := os.Symlink(forbiddenReal, symlinkDir); err != nil {
		t.Fatal(err)
	}
	if created, err := WriteProductionEntry(symlinkDir, entry); err == nil || created {
		t.Fatalf("WriteProductionEntry via symlink to forbidden dir = (%v, %v), want error", created, err)
	}

	// Held-out / measurement entries rejected via entry.Validate().
	prodDir := filepath.Join(base, "production")
	for _, pr := range []int{51, 52, 53} {
		bad := testOnlyGoPathTraversalEntry()
		prCopy := pr
		bad.Provenance.PRNumber = &prCopy
		if created, err := WriteProductionEntry(prodDir, bad); err == nil || created {
			t.Fatalf("WriteProductionEntry PR #%d = (%v, %v), want error", pr, created, err)
		}
	}

	heldOut := testOnlyGoPathTraversalEntry()
	heldOut.Provenance.HeldOut = true
	if created, err := WriteProductionEntry(prodDir, heldOut); err == nil || created {
		t.Fatalf("WriteProductionEntry held_out=true = (%v, %v), want error", created, err)
	}

	evalID := testOnlyGoPathTraversalEntry()
	evalID.ID = "vb-1234567890abcdef"
	if created, err := WriteProductionEntry(prodDir, evalID); err == nil || created {
		t.Fatalf("WriteProductionEntry vb-* id = (%v, %v), want error", created, err)
	}

	// Schema-strict checks on write: non-exact bank, non-empty purpose, pr_number <= 0, raw length > cap.
	badBank := testOnlyGoPathTraversalEntry()
	badBank.Bank = "PRODUCTION"
	if _, err := WriteProductionEntry(prodDir, badBank); err == nil {
		t.Fatalf("WriteProductionEntry bank=%q should fail", badBank.Bank)
	}
	badPurpose := testOnlyGoPathTraversalEntry()
	badPurpose.Purpose = "custom-purpose"
	if _, err := WriteProductionEntry(prodDir, badPurpose); err == nil {
		t.Fatalf("WriteProductionEntry non-empty purpose should fail")
	}
	zeroPR := 0
	badPR := testOnlyGoPathTraversalEntry()
	badPR.Provenance.PRNumber = &zeroPR
	if _, err := WriteProductionEntry(prodDir, badPR); err == nil {
		t.Fatalf("WriteProductionEntry pr_number=0 should fail")
	}

	// Relative path inside a forbidden directory must still be rejected.
	forbiddenBase := filepath.Join(base, "held-out")
	if err := os.MkdirAll(forbiddenBase, 0o700); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(forbiddenBase); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if _, err := WriteProductionEntry("production", entry); err == nil {
		t.Fatalf("WriteProductionEntry relative path inside forbidden dir should fail")
	}
	if _, _, err := LoadProductionDir("production"); err == nil {
		t.Fatalf("LoadProductionDir relative path inside forbidden dir should fail")
	}
}

func TestReadProductionEntryRejectsMismatchedID(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	entry := testOnlyGoPathTraversalEntry()
	if _, err := WriteProductionEntry(prodDir, entry); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(prodDir, entry.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	aliasID := "pb-different-id"
	if err := os.WriteFile(filepath.Join(prodDir, aliasID+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProductionEntry(prodDir, aliasID); err == nil {
		t.Fatalf("ReadProductionEntry(%q) should fail on mismatched internal ID", aliasID)
	}
}

func TestReadAndLoadProductionEntryWithUTF8BOM(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		t.Fatal(err)
	}

	entry := testOnlyGoPathTraversalEntry()
	raw, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, raw...)
	withBOM = append(withBOM, '\n')

	target := filepath.Join(prodDir, entry.ID+".json")
	if err := os.WriteFile(target, withBOM, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ReadProductionEntry(prodDir, entry.ID)
	if err != nil {
		t.Fatalf("ReadProductionEntry with UTF-8 BOM failed: %v", err)
	}
	if !reflect.DeepEqual(got, entry) {
		t.Fatalf("ReadProductionEntry mismatch:\ngot:  %+v\nwant: %+v", got, entry)
	}

	loaded, skips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir with UTF-8 BOM failed: %v", err)
	}
	if len(skips) != 0 {
		t.Fatalf("LoadProductionDir unexpected skips: %+v", skips)
	}
	if len(loaded) != 1 || !reflect.DeepEqual(loaded[0], entry) {
		t.Fatalf("LoadProductionDir mismatch: got %+v, want [%+v]", loaded, entry)
	}
}

func TestWriteProductionEntryRefusesTargetSymlink(t *testing.T) {
	base := t.TempDir()
	prodDir := filepath.Join(base, "production")
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.json")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	entry := testOnlyGoPathTraversalEntry()
	linkTarget := filepath.Join(prodDir, entry.ID+".json")
	if err := os.Symlink(outside, linkTarget); err != nil {
		t.Fatal(err)
	}

	created, err := WriteProductionEntry(prodDir, entry)
	if err == nil || created {
		t.Fatalf("WriteProductionEntry through symlink = (%v, %v), want error", created, err)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "untouched" {
		t.Fatalf("symlink target was modified: %q", string(data))
	}

	// Also test dangling symlink.
	entry2 := testOnlyGoUncheckedErrEntry()
	danglingTarget := filepath.Join(prodDir, entry2.ID+".json")
	danglingDest := filepath.Join(base, "does-not-exist.json")
	if err := os.Symlink(danglingDest, danglingTarget); err != nil {
		t.Fatal(err)
	}
	created, err = WriteProductionEntry(prodDir, entry2)
	if err == nil || created {
		t.Fatalf("WriteProductionEntry through dangling symlink = (%v, %v), want error", created, err)
	}
	if _, statErr := os.Stat(danglingDest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("dangling symlink target should not have been created")
	}
}

func TestWriteProductionEntryConcurrentIdenticalWrites(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	entry := testOnlyGoUncheckedErrEntry()

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	createdCh := make(chan bool, workers)

	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			created, err := WriteProductionEntry(prodDir, entry)
			if err != nil {
				errs <- err
				return
			}
			createdCh <- created
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	close(createdCh)

	for err := range errs {
		t.Fatalf("concurrent WriteProductionEntry failed: %v", err)
	}
	createdCount := 0
	for created := range createdCh {
		if created {
			createdCount++
		}
	}
	if createdCount != 1 {
		t.Fatalf("created count = %d, want exactly 1", createdCount)
	}

	// Verify no leftover temp files and entry loads cleanly.
	entries, skips, err := LoadProductionDir(prodDir)
	if err != nil {
		t.Fatalf("LoadProductionDir failed: %v", err)
	}
	if len(skips) != 0 || len(entries) != 1 || entries[0].ID != entry.ID {
		t.Fatalf("loaded = %d skips = %d, want 1", len(entries), len(skips))
	}
	dirEntries, err := os.ReadDir(prodDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 {
		t.Fatalf("expected 1 file in prodDir, found %d: %v", len(dirEntries), dirEntries)
	}
}

func TestWriteProductionEntryNestedDirSyncsAllCreatedParents(t *testing.T) {
	base := t.TempDir()
	prodDir := filepath.Join(base, "a", "b", "production")

	origSync := syncProductionDirFunc
	t.Cleanup(func() { syncProductionDirFunc = origSync })

	var synced []string
	syncProductionDirFunc = func(dir string) error {
		synced = append(synced, dir)
		return origSync(dir)
	}

	entry := testOnlyGoPathTraversalEntry()
	created, err := WriteProductionEntry(prodDir, entry)
	if err != nil {
		t.Fatalf("WriteProductionEntry failed: %v", err)
	}
	if !created {
		t.Fatalf("created = false, want true")
	}

	want := []string{
		base,
		filepath.Join(base, "a"),
		filepath.Join(base, "a", "b"),
		prodDir,
	}
	if !reflect.DeepEqual(synced, want) {
		t.Fatalf("synced dirs = %v, want %v", synced, want)
	}

	// Writing another entry into the now-existing directory should only sync
	// the production directory itself, not pre-existing ancestors.
	synced = nil
	entry2 := testOnlyGoUncheckedErrEntry()
	created, err = WriteProductionEntry(prodDir, entry2)
	if err != nil {
		t.Fatalf("second WriteProductionEntry failed: %v", err)
	}
	if !created {
		t.Fatalf("second write created = false, want true")
	}
	wantSecond := []string{prodDir}
	if !reflect.DeepEqual(synced, wantSecond) {
		t.Fatalf("second write synced dirs = %v, want %v", synced, wantSecond)
	}
}

func TestWriteProductionEntryParentSyncFailureReturnsError(t *testing.T) {
	base := t.TempDir()
	prodDir := filepath.Join(base, "a", "b", "production")
	failParent := filepath.Join(base, "a")
	injectedErr := errors.New("injected parent fsync failure")

	origSync := syncProductionDirFunc
	t.Cleanup(func() { syncProductionDirFunc = origSync })

	syncProductionDirFunc = func(dir string) error {
		if dir == failParent {
			return injectedErr
		}
		return origSync(dir)
	}

	entry := testOnlyGoPathTraversalEntry()
	created, err := WriteProductionEntry(prodDir, entry)
	if !errors.Is(err, injectedErr) {
		t.Fatalf("WriteProductionEntry err = %v, want wrapped %v", err, injectedErr)
	}
	if created {
		t.Fatalf("WriteProductionEntry returned created=true on parent sync failure, want false")
	}
	if _, statErr := os.Stat(filepath.Join(prodDir, entry.ID+".json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("entry file should not exist after parent sync failure, stat err = %v", statErr)
	}
}

func TestWriteProductionEntryExistingEntryFastPathSyncsDir(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		t.Fatal(err)
	}

	injectedErr := errors.New("injected dir fsync failure")
	origSync := syncProductionDirFunc
	t.Cleanup(func() { syncProductionDirFunc = origSync })

	failSync := true
	var synced []string
	syncProductionDirFunc = func(dir string) error {
		synced = append(synced, dir)
		if failSync {
			return injectedErr
		}
		return origSync(dir)
	}

	entry := testOnlyGoPathTraversalEntry()

	// First write links the entry, then fails on directory sync: must return
	// (false, err), never success.
	created, err := WriteProductionEntry(prodDir, entry)
	if !errors.Is(err, injectedErr) {
		t.Fatalf("first WriteProductionEntry err = %v, want wrapped %v", err, injectedErr)
	}
	if created {
		t.Fatalf("first WriteProductionEntry returned created=true on sync failure, want false")
	}
	if _, statErr := os.Lstat(filepath.Join(prodDir, entry.ID+".json")); statErr != nil {
		t.Fatalf("expected linked entry on disk before retry: %v", statErr)
	}

	// Retry hits the existing identical entry fast path, syncs prodDir, and
	// succeeds with created=false, err=nil.
	failSync = false
	synced = nil
	created, err = WriteProductionEntry(prodDir, entry)
	if err != nil {
		t.Fatalf("retry WriteProductionEntry failed: %v", err)
	}
	if created {
		t.Fatalf("retry WriteProductionEntry created = true, want false")
	}
	if !reflect.DeepEqual(synced, []string{prodDir}) {
		t.Fatalf("retry synced dirs = %v, want [%s]", synced, prodDir)
	}

	// When sync fails on the existing-entry fast path, WriteProductionEntry
	// must return an error rather than acknowledging.
	failSync = true
	synced = nil
	created, err = WriteProductionEntry(prodDir, entry)
	if !errors.Is(err, injectedErr) {
		t.Fatalf("existing-entry fast-path sync failure err = %v, want wrapped %v", err, injectedErr)
	}
	if created {
		t.Fatalf("existing-entry fast-path sync failure created = true, want false")
	}
	if !reflect.DeepEqual(synced, []string{prodDir}) {
		t.Fatalf("fast-path failure synced dirs = %v, want [%s]", synced, prodDir)
	}
}

func TestProductionBugBankRejectsEvalDatasetRoot(t *testing.T) {
	base := t.TempDir()
	evalDir := filepath.Join(base, "eval-dataset")
	if err := os.MkdirAll(evalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	evalLink := filepath.Join(base, "eval-link")
	if err := os.Symlink(evalDir, evalLink); err != nil {
		t.Fatal(err)
	}

	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", evalDir)

	// Verify exported helper semantics directly.
	if SameCanonicalDir("", evalDir) || SameCanonicalDir(evalDir, "   ") {
		t.Fatalf("SameCanonicalDir should return false for empty paths")
	}
	if !SameCanonicalDir(evalDir, evalLink) {
		t.Fatalf("SameCanonicalDir(%q, %q) = false, want true", evalDir, evalLink)
	}
	if !IsEvalDatasetRoot(evalDir, os.Getenv) || !IsEvalDatasetRoot(evalLink, os.Getenv) {
		t.Fatalf("IsEvalDatasetRoot should match both direct eval root and symlink")
	}

	entry := testOnlyGoPathTraversalEntry()

	for _, targetDir := range []string{evalDir, evalLink} {
		created, err := WriteProductionEntry(targetDir, entry)
		if !errors.Is(err, ErrEvalDatasetRoot) || created {
			t.Fatalf("WriteProductionEntry(%q) = (%v, %v), want (false, ErrEvalDatasetRoot)", targetDir, created, err)
		}
		if _, err := ReadProductionEntry(targetDir, entry.ID); !errors.Is(err, ErrEvalDatasetRoot) {
			t.Fatalf("ReadProductionEntry(%q) err = %v, want ErrEvalDatasetRoot", targetDir, err)
		}
		if _, _, err := LoadProductionDir(targetDir); !errors.Is(err, ErrEvalDatasetRoot) {
			t.Fatalf("LoadProductionDir(%q) err = %v, want ErrEvalDatasetRoot", targetDir, err)
		}
	}

	// Ensure no pb-*.json file was written into evalDir.
	evalEntries, err := os.ReadDir(evalDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(evalEntries) != 0 {
		t.Fatalf("eval root should remain empty, found %d entries", len(evalEntries))
	}

	// Non-existent eval root must also be rejected without creating it.
	t.Run("nonexistent-eval-root-not-created", func(t *testing.T) {
		missingEvalDir := filepath.Join(t.TempDir(), "missing-eval-root")
		t.Setenv("VERIFORGE_EVAL_DATASET_DIR", missingEvalDir)
		created, err := WriteProductionEntry(missingEvalDir, entry)
		if !errors.Is(err, ErrEvalDatasetRoot) || created {
			t.Fatalf("WriteProductionEntry(%q) = (%v, %v), want (false, ErrEvalDatasetRoot)", missingEvalDir, created, err)
		}
		if _, statErr := os.Stat(missingEvalDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("missing eval root should not have been created, stat err = %v", statErr)
		}
	})

	// <evalDir>/production must still work for write, read, and load.
	prodDir := filepath.Join(evalDir, DefaultProductionSubdir)
	if IsEvalDatasetRoot(prodDir, os.Getenv) {
		t.Fatalf("IsEvalDatasetRoot(%q) = true, want false", prodDir)
	}
	created, err := WriteProductionEntry(prodDir, entry)
	if err != nil || !created {
		t.Fatalf("WriteProductionEntry(%q) = (%v, %v), want (true, nil)", prodDir, created, err)
	}
	got, err := ReadProductionEntry(prodDir, entry.ID)
	if err != nil || got.ID != entry.ID {
		t.Fatalf("ReadProductionEntry(%q, %q) = (%q, %v), want id %q", prodDir, entry.ID, got.ID, err, entry.ID)
	}
	loaded, skips, err := LoadProductionDir(prodDir)
	if err != nil || len(skips) != 0 || len(loaded) != 1 || loaded[0].ID != entry.ID {
		t.Fatalf("LoadProductionDir(%q) = (%d entries, %d skips, %v), want 1 entry (%q)", prodDir, len(loaded), len(skips), err, entry.ID)
	}
}
