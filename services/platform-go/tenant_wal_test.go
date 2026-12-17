package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTenantWALAppendReplayAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	tenantsDir := filepath.Join(dir, "tenants")
	wal, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("newTenantWAL: %v", err)
	}
	defer wal.Close()

	tenantID := "usr_0123456789abcdef"
	payload1 := []byte(`{"version":1,"user_id":"usr_0123456789abcdef","reviews":[{"job_id":"open-1"}]}`)
	payload2 := []byte(`{"version":1,"user_id":"usr_0123456789abcdef","reviews":[{"job_id":"open-1"},{"job_id":"open-2","repository":"org/a&b<c>"}]}`)

	seq1, err := wal.Append(tenantID, "dashboard.json", payload1)
	if err != nil {
		t.Fatalf("Append 1: %v", err)
	}
	if seq1 != 1 {
		t.Fatalf("seq1 = %d, want 1", seq1)
	}
	// Simulate snapshot written for payload1, then WAL appended for payload2 and process crashed BEFORE snapshot write.
	dashPath := filepath.Join(tenantsDir, tenantID, "dashboard.json")
	if err := writeFileAtomic0600(dashPath, payload1); err != nil {
		t.Fatalf("writeFileAtomic0600: %v", err)
	}

	seq2, err := wal.Append(tenantID, "dashboard.json", payload2)
	if err != nil {
		t.Fatalf("Append 2: %v", err)
	}
	if seq2 != 2 {
		t.Fatalf("seq2 = %d, want 2", seq2)
	}
	if err := wal.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Re-open WAL and replay.
	wal2, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("newTenantWAL reopen: %v", err)
	}
	defer wal2.Close()

	report, err := wal2.Replay(nil)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if report.ReplayedWrites != 1 || report.LastSeq != 2 || report.IgnoredCorrupt != 0 {
		t.Fatalf("unexpected replay report: %+v", report)
	}

	recovered, err := os.ReadFile(dashPath)
	if err != nil {
		t.Fatalf("read recovered dashboard.json: %v", err)
	}
	if !strings.Contains(string(recovered), "open-2") {
		t.Fatalf("expected replayed payload2 in dashboard.json, got: %s", string(recovered))
	}
}

func TestTenantWALTornTailAndCorruptCRCGracefulRecovery(t *testing.T) {
	dir := t.TempDir()
	tenantsDir := filepath.Join(dir, "tenants")
	wal, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("newTenantWAL: %v", err)
	}

	tenantID := "usr_abcdef0123456789"
	goodPayload := []byte(`{"version":1,"user_id":"usr_abcdef0123456789","reviews":[{"job_id":"open-good"}]}`)
	if _, err := wal.Append(tenantID, "dashboard.json", goodPayload); err != nil {
		t.Fatalf("Append good: %v", err)
	}
	if err := wal.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Append a CRC-corrupted record and an unterminated torn JSON tail.
	f, err := os.OpenFile(wal.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open wal for corruption test: %v", err)
	}
	badCRCRec := tenantWALRecord{
		Seq:      2,
		TS:       time.Now().UTC(),
		TenantID: tenantID,
		File:     "dashboard.json",
		Op:       walOpPut,
		CRC32:    0xdeadbeef,
		Payload:  json.RawMessage(`{"version":1,"tampered":true}`),
	}
	badLine, _ := json.Marshal(badCRCRec)
	_, _ = f.Write(append(badLine, '\n'))
	_, _ = f.WriteString(`{"seq":3,"ts":"2026-12-17T15:00:00Z","tenant_id":"usr_abc`) // torn tail without newline
	_ = f.Close()

	wal2, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("reopen wal: %v", err)
	}
	defer wal2.Close()

	report, err := wal2.Replay(nil)
	if err != nil {
		t.Fatalf("Replay with torn tail: %v", err)
	}
	if report.IgnoredCorrupt != 2 {
		t.Fatalf("IgnoredCorrupt = %d, want 2", report.IgnoredCorrupt)
	}
	if report.ReplayedWrites != 1 || report.LastSeq != 1 {
		t.Fatalf("unexpected replay report: %+v", report)
	}

	recovered, err := os.ReadFile(filepath.Join(tenantsDir, tenantID, "dashboard.json"))
	if err != nil {
		t.Fatalf("read recovered file: %v", err)
	}
	if !strings.Contains(string(recovered), "open-good") || strings.Contains(string(recovered), "tampered") {
		t.Fatalf("unexpected recovered dashboard content: %s", string(recovered))
	}

	// Verify subsequent append after torn-tail compaction succeeds cleanly and increments seq!
	nextPayload := []byte(`{"version":1,"user_id":"usr_abcdef0123456789","reviews":[{"job_id":"open-after-recovery"}]}`)
	nextSeq, err := wal2.Append(tenantID, "dashboard.json", nextPayload)
	if err != nil {
		t.Fatalf("Append after torn recovery: %v", err)
	}
	if nextSeq != 2 {
		t.Fatalf("nextSeq = %d, want 2", nextSeq)
	}
	_ = wal2.Close()

	wal3, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("reopen wal3: %v", err)
	}
	defer wal3.Close()
	report3, err := wal3.Replay(nil)
	if err != nil {
		t.Fatalf("Replay 3: %v", err)
	}
	if report3.IgnoredCorrupt != 0 || report3.ReplayedWrites != 1 || report3.LastSeq != 2 {
		t.Fatalf("unexpected report3: %+v", report3)
	}
}

func TestTenantWALCompactionAndDeleteReplay(t *testing.T) {
	dir := t.TempDir()
	tenantsDir := filepath.Join(dir, "tenants")
	wal, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("newTenantWAL: %v", err)
	}
	defer wal.Close()
	wal.maxEntries = 4

	tenantID := "usr_1111222233334444"
	for i := 1; i <= 5; i++ {
		payload := []byte(fmt.Sprintf(`{"version":1,"iter":%d}`, i))
		if _, err := wal.Append(tenantID, "features.json", payload); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
		if err := writeFileAtomic0600(filepath.Join(tenantsDir, tenantID, "features.json"), payload); err != nil {
			t.Fatalf("write snapshot %d: %v", i, err)
		}
		compacted, err := wal.MaybeCompact()
		if err != nil {
			t.Fatalf("MaybeCompact %d: %v", i, err)
		}
		if i == 4 && !compacted {
			t.Fatalf("expected WAL compaction on 4th entry")
		}
	}

	rawWAL, err := os.ReadFile(wal.path)
	if err != nil {
		t.Fatalf("read compacted WAL: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawWAL)), "\n")
	// 1 checkpoint line + 1 entry written after compaction = 2 lines.
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines after compaction+1 append, got %d:\n%s", len(lines), string(rawWAL))
	}

	// Test delete_tenant WAL replay removes leftover tenant directory.
	if _, err := wal.AppendDeleteTenant(tenantID); err != nil {
		t.Fatalf("AppendDeleteTenant: %v", err)
	}
	_ = wal.Close()

	wal2, err := newTenantWAL(tenantsDir)
	if err != nil {
		t.Fatalf("reopen wal2: %v", err)
	}
	defer wal2.Close()
	report, err := wal2.Replay(nil)
	if err != nil {
		t.Fatalf("Replay delete: %v", err)
	}
	if report.ReplayedDeletes != 1 {
		t.Fatalf("ReplayedDeletes = %d, want 1", report.ReplayedDeletes)
	}
	if _, err := os.Stat(filepath.Join(tenantsDir, tenantID)); !os.IsNotExist(err) {
		t.Fatalf("expected tenant directory to be removed by delete replay")
	}
}

func TestTenantWALRejectsTraversalAndDisallowedFiles(t *testing.T) {
	dir := t.TempDir()
	wal, err := newTenantWAL(filepath.Join(dir, "tenants"))
	if err != nil {
		t.Fatalf("newTenantWAL: %v", err)
	}
	defer wal.Close()

	if _, err := wal.Append("../escape", "dashboard.json", []byte(`{}`)); err == nil {
		t.Fatalf("expected error for invalid tenant id")
	}
	if _, err := wal.Append("usr_0123456789abcdef", "evil.json", []byte(`{}`)); err == nil {
		t.Fatalf("expected error for disallowed file name")
	}
}

func TestTenantWALConcurrentAppendRace(t *testing.T) {
	dir := t.TempDir()
	wal, err := newTenantWAL(filepath.Join(dir, "tenants"))
	if err != nil {
		t.Fatalf("newTenantWAL: %v", err)
	}
	defer wal.Close()
	wal.maxEntries = 10

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			tid := fmt.Sprintf("usr_%016x", worker+1)
			for i := 0; i < 8; i++ {
				payload := []byte(fmt.Sprintf(`{"worker":%d,"step":%d}`, worker, i))
				if _, err := wal.Append(tid, "dashboard.json", payload); err != nil {
					t.Errorf("concurrent Append failed: %v", err)
					return
				}
				if i%4 == 3 {
					_, _ = wal.MaybeCompact()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestUserAccountStoreWALCrashRecoveryIntegration(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	user, _, err := store.signup("wal-user@example.com", "strong-pass-123", "WAL User", "free")
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	if _, err := store.upsertReview(user.ID, UserReviewRecord{
		JobID:         "open-aabbccddeeff001122334455",
		Kind:          "diff",
		Repository:    "veriforge/core",
		Mode:          "review",
		Status:        "completed",
		FindingsCount: 2,
		RecordedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("upsertReview: %v", err)
	}
	_ = store.wal.Close()

	// Simulate crash by deleting dashboard.json on disk while WAL still holds the record!
	dashPath := filepath.Join(dir, "tenants", user.ID, "dashboard.json")
	if err := os.Remove(dashPath); err != nil {
		t.Fatalf("remove dashboard.json: %v", err)
	}

	// Re-initialize store -> WAL replay MUST restore dashboard.json!
	store2, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("reopen store2: %v", err)
	}
	defer store2.wal.Close()

	dash, err := store2.getDashboard(user.ID)
	if err != nil {
		t.Fatalf("getDashboard after WAL recovery: %v", err)
	}
	if len(dash.Reviews) != 1 || dash.Reviews[0].JobID != "open-aabbccddeeff001122334455" {
		t.Fatalf("expected WAL-recovered review, got %+v", dash.Reviews)
	}
}
