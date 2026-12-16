package bugbank

import (
	"errors"
	"os"
	"path/filepath"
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
