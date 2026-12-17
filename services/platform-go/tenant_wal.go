package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	tenantWALFileName           = "tenant_wal.ndjson"
	defaultWALCompactMaxBytes   = int64(2 << 20) // 2 MiB
	defaultWALCompactMaxEntries = 500
	maxWALLineBytes             = 16 << 20 // 16 MiB per NDJSON record

	walOpPut          = "put"
	walOpDeleteTenant = "delete_tenant"
	walOpCheckpoint   = "checkpoint"
)

var errWALRecordTooLarge = errors.New("tenant WAL record exceeds maximum line size")

type tenantWALRecord struct {
	Seq      uint64          `json:"seq"`
	TS       time.Time       `json:"ts"`
	TenantID string          `json:"tenant_id,omitempty"`
	File     string          `json:"file,omitempty"`
	Op       string          `json:"op,omitempty"`
	CRC32    uint32          `json:"crc32"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

type tenantWALReplayReport struct {
	TotalRecords    int
	ReplayedWrites  int
	ReplayedDeletes int
	IgnoredCorrupt  int
	LastSeq         uint64
}

type tenantWAL struct {
	mu         sync.Mutex
	tenantsDir string
	path       string
	file       *os.File
	seq        uint64
	entries    int
	fileBytes  int64
	maxBytes   int64
	maxEntries int
	now        func() time.Time
}

func newTenantWAL(tenantsDir string) (*tenantWAL, error) {
	cleaned := strings.TrimSpace(tenantsDir)
	if cleaned == "" {
		return nil, errors.New("tenant WAL directory is required")
	}
	cleaned = filepath.Clean(cleaned)
	walPath := filepath.Join(filepath.Dir(cleaned), tenantWALFileName)
	return newTenantWALAt(walPath, cleaned)
}

func newTenantWALAt(walPath, tenantsDir string) (*tenantWAL, error) {
	cleanedTenants := strings.TrimSpace(tenantsDir)
	if cleanedTenants == "" {
		return nil, errors.New("tenant WAL directory is required")
	}
	cleanedTenants = filepath.Clean(cleanedTenants)
	if err := os.MkdirAll(cleanedTenants, 0o700); err != nil {
		return nil, fmt.Errorf("create tenant WAL directory: %w", err)
	}
	cleanedWAL := filepath.Clean(strings.TrimSpace(walPath))
	if err := os.MkdirAll(filepath.Dir(cleanedWAL), 0o700); err != nil {
		return nil, fmt.Errorf("create tenant WAL parent directory: %w", err)
	}
	w := &tenantWAL{
		tenantsDir: cleanedTenants,
		path:       cleanedWAL,
		maxBytes:   defaultWALCompactMaxBytes,
		maxEntries: defaultWALCompactMaxEntries,
		now:        func() time.Time { return time.Now().UTC() },
	}
	if info, err := os.Stat(cleanedWAL); err == nil {
		w.fileBytes = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat tenant WAL: %w", err)
	}
	return w, nil
}

func isAllowedTenantWALFile(name string) bool {
	switch name {
	case "dashboard.json", "features.json", "complete.json":
		return true
	default:
		return false
	}
}

func computeWALRecordCRC32(seq uint64, ts time.Time, tenantID, file, op string, payload []byte) uint32 {
	h := crc32.NewIEEE()
	var seqBuf [8]byte
	binary.BigEndian.PutUint64(seqBuf[:], seq)
	_, _ = h.Write(seqBuf[:])

	writeField := func(b []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(b)
	}
	writeField([]byte(ts.UTC().Format(time.RFC3339Nano)))
	writeField([]byte(tenantID))
	writeField([]byte(file))
	writeField([]byte(op))
	writeField(payload)
	return h.Sum32()
}

func compactJSONBytes(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(stripUTF8BOM(raw))
	if len(trimmed) == 0 {
		return nil, errors.New("empty JSON payload")
	}
	var buf bytes.Buffer
	buf.Grow(len(trimmed))
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (w *tenantWAL) ensureOpenLocked() error {
	if w.file != nil {
		return nil
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open tenant WAL: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod tenant WAL: %w", err)
	}
	w.file = f
	return nil
}

func (w *tenantWAL) appendRecordLocked(tenantID, file, op string, compactPayload []byte) (uint64, error) {
	if err := w.ensureOpenLocked(); err != nil {
		return 0, err
	}
	nextSeq := w.seq + 1
	ts := w.now().UTC()
	rec := tenantWALRecord{
		Seq:      nextSeq,
		TS:       ts,
		TenantID: tenantID,
		File:     file,
		Op:       op,
		CRC32:    computeWALRecordCRC32(nextSeq, ts, tenantID, file, op, compactPayload),
	}
	if len(compactPayload) > 0 {
		rec.Payload = json.RawMessage(compactPayload)
	}
	var lineBuf bytes.Buffer
	enc := json.NewEncoder(&lineBuf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return 0, fmt.Errorf("marshal tenant WAL record: %w", err)
	}
	line := lineBuf.Bytes()
	if len(line) > maxWALLineBytes {
		return 0, errWALRecordTooLarge
	}
	startOffset := w.fileBytes
	if info, statErr := w.file.Stat(); statErr == nil {
		startOffset = info.Size()
	}
	cleanupPartial := func() {
		if truncErr := w.file.Truncate(startOffset); truncErr != nil {
			log.Printf("veriforge platform: tenant WAL truncate after failed write failed: %v", truncErr)
			_, _ = w.file.Write([]byte("\n"))
		}
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
		w.seq = nextSeq
	}
	if _, err := w.file.Write(line); err != nil {
		cleanupPartial()
		return 0, fmt.Errorf("write tenant WAL record: %w", err)
	}
	if err := w.file.Sync(); err != nil {
		cleanupPartial()
		return 0, fmt.Errorf("sync tenant WAL: %w", err)
	}
	w.seq = nextSeq
	w.entries++
	w.fileBytes = startOffset + int64(len(line))
	return nextSeq, nil
}

// Append writes a CRC32-checksummed tenant state mutation to the WAL and fsyncs
// it before the caller atomically replaces the target tenant JSON snapshot.
func (w *tenantWAL) Append(tenantID, file string, payload []byte) (uint64, error) {
	if err := validateUserID(tenantID); err != nil {
		return 0, err
	}
	if !isAllowedTenantWALFile(file) {
		return 0, fmt.Errorf("disallowed tenant WAL file %q", file)
	}
	compactPayload, err := compactJSONBytes(payload)
	if err != nil {
		return 0, fmt.Errorf("compact tenant WAL payload: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendRecordLocked(tenantID, file, walOpPut, compactPayload)
}

// AppendDeleteTenant records a tenant deletion in the WAL and fsyncs it.
func (w *tenantWAL) AppendDeleteTenant(tenantID string) (uint64, error) {
	if err := validateUserID(tenantID); err != nil {
		return 0, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendRecordLocked(tenantID, "", walOpDeleteTenant, nil)
}

func (w *tenantWAL) resolveTenantFilePath(tenantID, file string) (string, error) {
	if err := validateUserID(tenantID); err != nil {
		return "", err
	}
	if !isAllowedTenantWALFile(file) {
		return "", fmt.Errorf("disallowed tenant file %q", file)
	}
	resolvedRoot, err := filepath.EvalSymlinks(w.tenantsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("resolve tenants root: %w", err)
		}
		resolvedRoot, err = filepath.Abs(w.tenantsDir)
		if err != nil {
			return "", err
		}
	}
	tenantDir := filepath.Join(w.tenantsDir, tenantID)
	target := filepath.Join(tenantDir, file)
	if !pathWithinBaseDir(w.tenantsDir, target) {
		return "", errInvalidUserID
	}
	expectedTenantDir := filepath.Join(resolvedRoot, tenantID)
	if dirInfo, lstatErr := os.Lstat(tenantDir); lstatErr == nil {
		if dirInfo.Mode()&os.ModeSymlink != 0 {
			return "", errInvalidUserID
		}
		resolvedTenantDir, err := filepath.EvalSymlinks(tenantDir)
		if err != nil || resolvedTenantDir != expectedTenantDir {
			return "", errInvalidUserID
		}
		resolvedTargetPath := filepath.Join(resolvedTenantDir, file)
		if targetInfo, targetLstatErr := os.Lstat(resolvedTargetPath); targetLstatErr == nil {
			if targetInfo.Mode()&os.ModeSymlink != 0 {
				return "", errInvalidUserID
			}
			resolvedTarget, err := filepath.EvalSymlinks(resolvedTargetPath)
			if err != nil || resolvedTarget != resolvedTargetPath {
				return "", errInvalidUserID
			}
			return resolvedTarget, nil
		} else if !errors.Is(targetLstatErr, os.ErrNotExist) {
			return "", targetLstatErr
		}
		return resolvedTargetPath, nil
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return "", lstatErr
	}
	return filepath.Join(resolvedRoot, tenantID, file), nil
}

func (w *tenantWAL) resolveTenantDirPath(tenantID string) (string, error) {
	if err := validateUserID(tenantID); err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(w.tenantsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("resolve tenants root: %w", err)
		}
		resolvedRoot, err = filepath.Abs(w.tenantsDir)
		if err != nil {
			return "", err
		}
	}
	tenantDir := filepath.Join(w.tenantsDir, tenantID)
	if !pathWithinBaseDir(w.tenantsDir, tenantDir) {
		return "", errInvalidUserID
	}
	expectedTenantDir := filepath.Join(resolvedRoot, tenantID)
	if info, lstatErr := os.Lstat(tenantDir); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errInvalidUserID
		}
		resolvedTenantDir, err := filepath.EvalSymlinks(tenantDir)
		if err != nil || resolvedTenantDir != expectedTenantDir {
			return "", errInvalidUserID
		}
		return resolvedTenantDir, nil
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return "", lstatErr
	}
	return filepath.Join(resolvedRoot, tenantID), nil
}

type walTenantFileKey struct {
	tenantID string
	file     string
}

func readBoundedWALLine(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > maxBytes {
			// Drain until newline or EOF so subsequent lines stay aligned.
			if errors.Is(err, bufio.ErrBufferFull) {
				for errors.Is(err, bufio.ErrBufferFull) {
					_, err = r.ReadSlice('\n')
				}
			}
			return nil, false, errWALRecordTooLarge
		}
		line = append(line, frag...)
		if err == nil {
			return line, true, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, false, io.EOF
			}
			return line, false, nil
		}
		return nil, false, err
	}
}

func validateWALRecord(rec tenantWALRecord) (string, []byte, bool) {
	if rec.Seq == 0 || rec.TS.IsZero() {
		return "", nil, false
	}
	op := rec.Op
	if op == "" {
		op = walOpPut
	}
	switch op {
	case walOpPut:
		if validateUserID(rec.TenantID) != nil || !isAllowedTenantWALFile(rec.File) {
			return "", nil, false
		}
		compactPayload, err := compactJSONBytes(rec.Payload)
		if err != nil {
			return "", nil, false
		}
		expected := computeWALRecordCRC32(rec.Seq, rec.TS, rec.TenantID, rec.File, rec.Op, compactPayload)
		if expected != rec.CRC32 {
			return "", nil, false
		}
		return walOpPut, compactPayload, true
	case walOpDeleteTenant:
		if validateUserID(rec.TenantID) != nil || rec.File != "" || len(bytes.TrimSpace(rec.Payload)) != 0 {
			return "", nil, false
		}
		expected := computeWALRecordCRC32(rec.Seq, rec.TS, rec.TenantID, rec.File, rec.Op, nil)
		if expected != rec.CRC32 {
			return "", nil, false
		}
		return walOpDeleteTenant, nil, true
	case walOpCheckpoint:
		if rec.TenantID != "" || rec.File != "" || len(bytes.TrimSpace(rec.Payload)) != 0 {
			return "", nil, false
		}
		expected := computeWALRecordCRC32(rec.Seq, rec.TS, rec.TenantID, rec.File, rec.Op, nil)
		if expected != rec.CRC32 {
			return "", nil, false
		}
		return walOpCheckpoint, nil, true
	default:
		return "", nil, false
	}
}

// Replay scans wal.ndjson, validates CRC32 checksums, gracefully ignores torn
// or corrupt records, and replays any newer/uncommitted tenant snapshots onto
// disk. If any corrupt/torn tail or unterminated line was encountered, Replay
// compacts the WAL cleanly so subsequent appends never collide with partial bytes.
func (w *tenantWAL) Replay(validTenant func(tenantID string) bool) (tenantWALReplayReport, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	var report tenantWALReplayReport
	f, err := os.Open(w.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("open tenant WAL for replay: %w", err)
	}
	info, statErr := f.Stat()
	reader := bufio.NewReaderSize(f, 64<<10)

	latestPuts := make(map[walTenantFileKey]tenantWALRecord)
	latestPayloads := make(map[walTenantFileKey][]byte)
	latestDeletes := make(map[string]uint64)
	var maxSeq uint64
	var dataEntries int
	needsTrailingRewrite := false

	for {
		line, terminated, readErr := readBoundedWALLine(reader, maxWALLineBytes)
		if errors.Is(readErr, io.EOF) {
			break
		}
		if errors.Is(readErr, errWALRecordTooLarge) {
			report.IgnoredCorrupt++
			needsTrailingRewrite = true
			continue
		}
		if readErr != nil {
			_ = f.Close()
			return report, fmt.Errorf("read tenant WAL: %w", readErr)
		}
		trimmed := bytes.TrimSpace(stripUTF8BOM(line))
		if len(trimmed) == 0 {
			continue
		}
		if !terminated {
			// An unterminated trailing line is either a torn write or needs newline repair.
			needsTrailingRewrite = true
		}
		var rec tenantWALRecord
		if err := json.Unmarshal(trimmed, &rec); err != nil {
			report.IgnoredCorrupt++
			needsTrailingRewrite = true
			continue
		}
		op, compactPayload, ok := validateWALRecord(rec)
		if !ok {
			report.IgnoredCorrupt++
			needsTrailingRewrite = true
			continue
		}
		report.TotalRecords++
		if rec.Seq > maxSeq {
			maxSeq = rec.Seq
		}
		switch op {
		case walOpPut:
			dataEntries++
			key := walTenantFileKey{tenantID: rec.TenantID, file: rec.File}
			if prev, exists := latestPuts[key]; !exists || rec.Seq >= prev.Seq {
				latestPuts[key] = rec
				latestPayloads[key] = compactPayload
			}
		case walOpDeleteTenant:
			dataEntries++
			if rec.Seq >= latestDeletes[rec.TenantID] {
				latestDeletes[rec.TenantID] = rec.Seq
			}
		case walOpCheckpoint:
			// Checkpoint advances sequence tracking only.
		}
	}
	_ = f.Close()

	// Replay tenant deletes first (for tenants whose latest op is delete_tenant).
	deleteIDs := make([]string, 0, len(latestDeletes))
	for tenantID := range latestDeletes {
		deleteIDs = append(deleteIDs, tenantID)
	}
	sort.Strings(deleteIDs)
	for _, tenantID := range deleteIDs {
		delSeq := latestDeletes[tenantID]
		hasNewerPut := false
		for key, rec := range latestPuts {
			if key.tenantID == tenantID && rec.Seq > delSeq {
				hasNewerPut = true
				break
			}
		}
		if hasNewerPut {
			continue
		}
		tenantDir, err := w.resolveTenantDirPath(tenantID)
		if err != nil {
			continue
		}
		if _, statErr := os.Lstat(tenantDir); statErr == nil {
			if err := os.RemoveAll(tenantDir); err != nil {
				return report, fmt.Errorf("replay delete tenant %s: %w", tenantID, err)
			}
			report.ReplayedDeletes++
		}
	}

	// Replay put snapshots in deterministic order.
	putKeys := make([]walTenantFileKey, 0, len(latestPuts))
	for k := range latestPuts {
		putKeys = append(putKeys, k)
	}
	sort.Slice(putKeys, func(i, j int) bool {
		if putKeys[i].tenantID != putKeys[j].tenantID {
			return putKeys[i].tenantID < putKeys[j].tenantID
		}
		return putKeys[i].file < putKeys[j].file
	})

	for _, key := range putKeys {
		rec := latestPuts[key]
		if delSeq, deleted := latestDeletes[key.tenantID]; deleted && delSeq >= rec.Seq {
			continue
		}
		if validTenant != nil && !validTenant(key.tenantID) {
			continue
		}
		targetPath, err := w.resolveTenantFilePath(key.tenantID, key.file)
		if err != nil {
			if errors.Is(err, errInvalidUserID) {
				log.Printf("veriforge platform: tenant WAL replay skipped unsafe path for %s/%s", key.tenantID, key.file)
				continue
			}
			return report, err
		}
		if info, statErr := os.Lstat(targetPath); statErr == nil && (info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			log.Printf("veriforge platform: tenant WAL replay skipped non-regular target for %s/%s", key.tenantID, key.file)
			continue
		}
		wantCompact := latestPayloads[key]
		needsWrite := true
		if existingBytes, err := os.ReadFile(targetPath); err == nil {
			if existingCompact, cmpErr := compactJSONBytes(existingBytes); cmpErr == nil && bytes.Equal(existingCompact, wantCompact) {
				needsWrite = false
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return report, fmt.Errorf("read tenant snapshot %s during WAL replay: %w", key.file, err)
		}
		if needsWrite {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, wantCompact, "", "  "); err != nil {
				return report, fmt.Errorf("format replayed tenant snapshot: %w", err)
			}
			if err := writeFileAtomic0600(targetPath, pretty.Bytes()); err != nil {
				return report, fmt.Errorf("write replayed tenant snapshot: %w", err)
			}
			report.ReplayedWrites++
		}
	}

	w.seq = maxSeq
	w.entries = dataEntries
	if statErr == nil {
		w.fileBytes = info.Size()
	}
	report.LastSeq = maxSeq

	if report.IgnoredCorrupt > 0 || report.ReplayedWrites > 0 || report.ReplayedDeletes > 0 {
		log.Printf(
			"veriforge platform: tenant WAL replay complete (records=%d replayed_writes=%d replayed_deletes=%d ignored_corrupt=%d last_seq=%d)",
			report.TotalRecords, report.ReplayedWrites, report.ReplayedDeletes, report.IgnoredCorrupt, report.LastSeq,
		)
	}

	// Compact cleanly if there were torn/corrupt entries or thresholds are already exceeded.
	if needsTrailingRewrite || w.entries >= w.maxEntries || w.fileBytes >= w.maxBytes {
		if err := w.compactLocked(); err != nil {
			return report, fmt.Errorf("compact tenant WAL after replay: %w", err)
		}
	}
	return report, nil
}

// MaybeCompact atomically compacts the WAL to a single checkpoint record once
// the entry count or file size threshold is reached.
func (w *tenantWAL) MaybeCompact() (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.entries < w.maxEntries && w.fileBytes < w.maxBytes {
		return false, nil
	}
	if err := w.compactLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// Compact unconditionally compacts the WAL to a single checkpoint record.
func (w *tenantWAL) Compact() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.compactLocked()
}

func (w *tenantWAL) compactLocked() error {
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			w.file = nil
			return fmt.Errorf("close tenant WAL before compact: %w", err)
		}
		w.file = nil
	}

	var data []byte
	if w.seq > 0 {
		ts := w.now().UTC()
		cp := tenantWALRecord{
			Seq:   w.seq,
			TS:    ts,
			Op:    walOpCheckpoint,
			CRC32: computeWALRecordCRC32(w.seq, ts, "", "", walOpCheckpoint, nil),
		}
		encoded, err := json.Marshal(cp)
		if err != nil {
			return fmt.Errorf("marshal tenant WAL checkpoint: %w", err)
		}
		data = append(encoded, '\n')
	}

	if err := writeFileAtomic0600(w.path, data); err != nil {
		return fmt.Errorf("atomic write compacted tenant WAL: %w", err)
	}
	w.entries = 0
	w.fileBytes = int64(len(data))
	return nil
}

// Close releases the underlying WAL file handle.
func (w *tenantWAL) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
