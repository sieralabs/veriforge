package bugbank

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	embedIndexMagic          = "VFIDX001"
	embedIndexVersion        = 1
	maxEmbedIndexDim         = 16384
	maxEmbedIndexHeaderBytes = 32 * 1024 * 1024  // 32 MiB header guard
	maxEmbedIndexVectorBytes = 256 * 1024 * 1024 // 256 MiB packed float32 guard (safe inside 512 MiB container)
	maxEmbedIndexEntries     = 200_000
)

// EmbedIndexEntryMeta stores metadata for one pre-computed production pattern
// vector in a VFIDX001 binary index.
type EmbedIndexEntryMeta struct {
	ID          string `json:"id"`
	Language    string `json:"language"`
	ContentHash string `json:"content_hash"`
}

type embedIndexHeader struct {
	Version    int                   `json:"version"`
	Model      string                `json:"model"`
	Dim        int                   `json:"dim"`
	EntryCount int                   `json:"entry_count"`
	Entries    []EmbedIndexEntryMeta `json:"entries"`
}

// EmbeddingIndex holds L2-normalized pre-computed neural embeddings for
// production bug-bank entries. It is immutable after loading and safe for
// concurrent reads across worker goroutines.
type EmbeddingIndex struct {
	model      string
	dim        int
	entries    []EmbedIndexEntryMeta
	vectors    []float32 // packed row-major: len == len(entries) * dim
	byLanguage map[string][]int
}

// EmbedIndexHit is one recalled candidate from EmbeddingIndex.SearchTopK.
type EmbedIndexHit struct {
	ID          string
	Language    string
	ContentHash string
	Similarity  float64
}

// EntryContentHash computes a stable SHA-256 hex digest of an entry's
// embedding text so stale pre-computed vectors are detected cleanly.
func EntryContentHash(e Entry) string {
	sum := sha256.Sum256([]byte(e.EmbeddingText()))
	return hex.EncodeToString(sum[:16])
}

// Model returns the embedding model identifier stored in this index.
func (idx *EmbeddingIndex) Model() string {
	if idx == nil {
		return ""
	}
	return idx.model
}

// Dim returns the vector dimensionality of this index.
func (idx *EmbeddingIndex) Dim() int {
	if idx == nil {
		return 0
	}
	return idx.dim
}

// Count returns the number of indexed production entries.
func (idx *EmbeddingIndex) Count() int {
	if idx == nil {
		return 0
	}
	return len(idx.entries)
}

// VectorMap returns a map from entry ID to its stored metadata and copied
// unit vector so incremental index rebuilds can reuse unchanged entries.
func (idx *EmbeddingIndex) VectorMap() map[string]struct {
	ContentHash string
	Vector      []float32
} {
	if idx == nil || len(idx.entries) == 0 || idx.dim <= 0 {
		return nil
	}
	out := make(map[string]struct {
		ContentHash string
		Vector      []float32
	}, len(idx.entries))
	for row, meta := range idx.entries {
		offset := row * idx.dim
		vec := make([]float32, idx.dim)
		copy(vec, idx.vectors[offset:offset+idx.dim])
		out[meta.ID] = struct {
			ContentHash string
			Vector      []float32
		}{
			ContentHash: meta.ContentHash,
			Vector:      vec,
		}
	}
	return out
}

// BuildEmbeddingIndex constructs an in-memory EmbeddingIndex from validated
// production entries and their corresponding L2-normalized vectors. Any
// measurement, held-out, invalid, or dimension-mismatched entry is rejected
// with an error so held-out items can NEVER enter the production index.
func BuildEmbeddingIndex(model string, dim int, entries []Entry, vectors [][]float32) (*EmbeddingIndex, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, errors.New("embedding index model is required")
	}
	if dim < 1 || dim > maxEmbedIndexDim {
		return nil, fmt.Errorf("embedding index dim %d out of range [1, %d]", dim, maxEmbedIndexDim)
	}
	if len(entries) != len(vectors) {
		return nil, fmt.Errorf("entries count (%d) != vectors count (%d)", len(entries), len(vectors))
	}
	if len(entries) > maxEmbedIndexEntries {
		return nil, fmt.Errorf("embedding index entries %d exceeds max %d", len(entries), maxEmbedIndexEntries)
	}
	vectorBytes := int64(len(entries)) * int64(dim) * 4
	if vectorBytes < 0 || vectorBytes > maxEmbedIndexVectorBytes {
		return nil, fmt.Errorf("embedding index payload %d bytes exceeds limit %d", vectorBytes, maxEmbedIndexVectorBytes)
	}

	metas := make([]EmbedIndexEntryMeta, 0, len(entries))
	packed := make([]float32, 0, len(entries)*dim)
	byLang := make(map[string][]int)
	seen := make(map[string]bool, len(entries))

	for i, entry := range entries {
		if entry.IsMeasurementOrHeldOut() {
			return nil, fmt.Errorf("refusing to embed measurement or held-out entry %q into production index", entry.ID)
		}
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("invalid production entry %q: %w", entry.ID, err)
		}
		if seen[entry.ID] {
			return nil, fmt.Errorf("duplicate production entry id %q in embedding index", entry.ID)
		}
		seen[entry.ID] = true

		vec := vectors[i]
		if len(vec) != dim {
			return nil, fmt.Errorf("entry %q vector dim %d != expected %d", entry.ID, len(vec), dim)
		}
		normed, err := validateAndNormalizeVector(vec)
		if err != nil {
			return nil, fmt.Errorf("entry %q vector invalid: %w", entry.ID, err)
		}

		row := len(metas)
		metas = append(metas, EmbedIndexEntryMeta{
			ID:          entry.ID,
			Language:    entry.Language,
			ContentHash: EntryContentHash(entry),
		})
		packed = append(packed, normed...)
		byLang[entry.Language] = append(byLang[entry.Language], row)
	}

	return &EmbeddingIndex{
		model:      model,
		dim:        dim,
		entries:    metas,
		vectors:    packed,
		byLanguage: byLang,
	}, nil
}

// Save atomically writes the binary VFIDX001 index to path with 0600 permissions.
func (idx *EmbeddingIndex) Save(path string) error {
	if idx == nil {
		return errors.New("embedding index is nil")
	}
	header := embedIndexHeader{
		Version:    embedIndexVersion,
		Model:      idx.model,
		Dim:        idx.dim,
		EntryCount: len(idx.entries),
		Entries:    idx.entries,
	}
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return fmt.Errorf("marshal embedding index header: %w", err)
	}
	if len(headerBytes) > maxEmbedIndexHeaderBytes {
		return fmt.Errorf("embedding index header exceeds %d bytes", maxEmbedIndexHeaderBytes)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create index dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".vfidx-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp index file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	if _, err := tmp.Write([]byte(embedIndexMagic)); err != nil {
		cleanup()
		return err
	}
	if err := binary.Write(tmp, binary.LittleEndian, uint32(len(headerBytes))); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(headerBytes); err != nil {
		cleanup()
		return err
	}

	// Write packed float32 vectors in 64 KiB chunks to keep memory flat.
	buf := make([]byte, 0, 65536)
	for _, f := range idx.vectors {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], math.Float32bits(f))
		buf = append(buf, b[:]...)
		if len(buf) >= 65536 {
			if _, err := tmp.Write(buf); err != nil {
				cleanup()
				return err
			}
			buf = buf[:0]
		}
	}
	if len(buf) > 0 {
		if _, err := tmp.Write(buf); err != nil {
			cleanup()
			return err
		}
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// LoadEmbeddingIndex reads and validates a binary VFIDX001 production index.
// Any measurement/held-out entry ID or non-finite vector is rejected.
func LoadEmbeddingIndex(path string) (*EmbeddingIndex, error) {
	idx, _, err := LoadEmbeddingIndexWithStat(path)
	return idx, err
}

// LoadEmbeddingIndexWithStat reads and validates a binary VFIDX001 production
// index and returns the os.FileInfo of the exact file descriptor that was
// loaded, so callers can record the loaded file's signature without a
// separate post-load stat race.
func LoadEmbeddingIndexWithStat(path string) (*EmbeddingIndex, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	var magic [8]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return nil, nil, fmt.Errorf("read index magic: %w", err)
	}
	if string(magic[:]) != embedIndexMagic {
		return nil, nil, fmt.Errorf("unsupported embedding index magic %q", string(magic[:]))
	}

	var headerLen uint32
	if err := binary.Read(f, binary.LittleEndian, &headerLen); err != nil {
		return nil, nil, fmt.Errorf("read index header length: %w", err)
	}
	if headerLen == 0 || int(headerLen) > maxEmbedIndexHeaderBytes {
		return nil, nil, fmt.Errorf("invalid index header length %d", headerLen)
	}
	headerBytes := make([]byte, headerLen)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return nil, nil, fmt.Errorf("read index header: %w", err)
	}

	var header embedIndexHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, nil, fmt.Errorf("decode index header: %w", err)
	}
	if header.Version != embedIndexVersion {
		return nil, nil, fmt.Errorf("unsupported embedding index version %d", header.Version)
	}
	if strings.TrimSpace(header.Model) == "" {
		return nil, nil, errors.New("embedding index missing model name")
	}
	if header.Dim < 1 || header.Dim > maxEmbedIndexDim {
		return nil, nil, fmt.Errorf("embedding index dim %d out of range", header.Dim)
	}
	if header.EntryCount != len(header.Entries) || header.EntryCount > maxEmbedIndexEntries {
		return nil, nil, fmt.Errorf("embedding index entry count mismatch (%d vs %d)", header.EntryCount, len(header.Entries))
	}

	seen := make(map[string]bool, header.EntryCount)
	byLang := make(map[string][]int)
	for i, meta := range header.Entries {
		if !productionEntryIDPattern.MatchString(meta.ID) || containsMeasurementMarker(meta.ID) || strings.HasPrefix(strings.ToLower(meta.ID), "vb-") {
			return nil, nil, fmt.Errorf("forbidden non-production entry id %q in embedding index", meta.ID)
		}
		if !validLanguages[meta.Language] {
			return nil, nil, fmt.Errorf("unsupported language %q for entry %q in embedding index", meta.Language, meta.ID)
		}
		if seen[meta.ID] {
			return nil, nil, fmt.Errorf("duplicate entry id %q in embedding index", meta.ID)
		}
		seen[meta.ID] = true
		byLang[meta.Language] = append(byLang[meta.Language], i)
	}

	totalFloats := int64(header.EntryCount) * int64(header.Dim)
	vectorBytes := totalFloats * 4
	if vectorBytes < 0 || vectorBytes > maxEmbedIndexVectorBytes {
		return nil, nil, fmt.Errorf("index vector payload %d bytes exceeds limit %d", vectorBytes, maxEmbedIndexVectorBytes)
	}
	stat, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat embedding index: %w", err)
	}
	expectedMinSize := int64(len(magic)) + 4 + int64(headerLen) + vectorBytes
	if stat.Size() < expectedMinSize {
		return nil, nil, fmt.Errorf("truncated embedding index: file size %d < expected %d", stat.Size(), expectedMinSize)
	}

	// Stream-decode vectors in 64 KiB chunks directly into packed float32 slice
	// so peak memory never doubles during load.
	packed := make([]float32, totalFloats)
	chunkBuf := make([]byte, 65536) // multiple of 4 bytes
	var floatIdx int64
	for floatIdx < totalFloats {
		remainingBytes := (totalFloats - floatIdx) * 4
		toRead := int64(len(chunkBuf))
		if remainingBytes < toRead {
			toRead = remainingBytes
		}
		if _, err := io.ReadFull(f, chunkBuf[:toRead]); err != nil {
			return nil, nil, fmt.Errorf("read index vectors: %w", err)
		}
		floatsInChunk := toRead / 4
		for j := int64(0); j < floatsInChunk; j++ {
			bits := binary.LittleEndian.Uint32(chunkBuf[j*4 : j*4+4])
			val := math.Float32frombits(bits)
			if math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) {
				return nil, nil, fmt.Errorf("non-finite vector component at offset %d", floatIdx+j)
			}
			packed[floatIdx+j] = val
		}
		floatIdx += floatsInChunk
	}

	return &EmbeddingIndex{
		model:      header.Model,
		dim:        header.Dim,
		entries:    header.Entries,
		vectors:    packed,
		byLanguage: byLang,
	}, stat, nil
}

// SearchTopK computes cosine similarity between queryVec (must be L2-normalized
// with length idx.Dim()) and all entries matching languages, returning up to
// topK candidates at or above minSimilarity sorted by (similarity desc, id asc).
func (idx *EmbeddingIndex) SearchTopK(queryVec []float32, languages map[string]bool, topK int, minSimilarity float64) []EmbedIndexHit {
	if idx == nil || len(idx.entries) == 0 || len(queryVec) != idx.dim || topK <= 0 {
		return nil
	}
	if isZeroVector(queryVec) {
		return nil
	}

	var rows []int
	if len(languages) == 0 {
		rows = make([]int, len(idx.entries))
		for i := range idx.entries {
			rows[i] = i
		}
	} else {
		for lang := range languages {
			rows = append(rows, idx.byLanguage[lang]...)
		}
	}
	if len(rows) == 0 {
		return nil
	}

	hits := make([]EmbedIndexHit, 0, min(len(rows), topK*2))
	dim := idx.dim
	for _, row := range rows {
		offset := row * dim
		sim := dotProductFloat32(queryVec, idx.vectors[offset:offset+dim])
		if math.IsNaN(sim) || math.IsInf(sim, 0) || sim < minSimilarity {
			continue
		}
		meta := idx.entries[row]
		hits = append(hits, EmbedIndexHit{
			ID:          meta.ID,
			Language:    meta.Language,
			ContentHash: meta.ContentHash,
			Similarity:  roundSimilarity(sim),
		})
	}
	if len(hits) == 0 {
		return nil
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Similarity != hits[j].Similarity {
			return hits[i].Similarity > hits[j].Similarity
		}
		return hits[i].ID < hits[j].ID
	})
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}

// BatchEmbedder embeds a batch of production pattern texts into unit vectors
// and returns the provider-reported token count.
type BatchEmbedder interface {
	EmbedBatch(ctx context.Context, texts []string) ([][]float32, int, error)
}

// IncrementalBuildResult reports the built index and reuse/embedding counts
// from BuildEmbeddingIndexIncremental. When Partial is true, a later batch
// failed after earlier batches succeeded; Index contains all reused entries
// plus the completed paid batches so callers may checkpoint progress on disk.
type IncrementalBuildResult struct {
	Index       *EmbeddingIndex
	Reused      int
	Embedded    int
	Tokens      int
	ListCostUSD float64
	Changed     bool
	Partial     bool
}

// BuildEmbeddingIndexIncremental builds a production EmbeddingIndex for
// entries, reusing unchanged entry vectors directly from existing when model,
// language, and content hash match, and embedding only missing or modified
// entries via embedder in batches of batchSize. Measurement and held-out
// entries are strictly rejected before any network call.
//
// Unlike extracting a full copy of existing via VectorMap, reused vectors are
// copied directly from existing's packed float32 buffer into the new packed
// buffer to avoid doubling peak memory in bounded containers.
func BuildEmbeddingIndexIncremental(
	ctx context.Context,
	model string,
	existing *EmbeddingIndex,
	entries []Entry,
	embedder BatchEmbedder,
	batchSize int,
) (*IncrementalBuildResult, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, errors.New("embedding index model is required")
	}
	if batchSize <= 0 {
		batchSize = DefaultZeroGEmbedBatchSize
	}
	if batchSize > 256 {
		return nil, fmt.Errorf("embedding batch size %d out of range [1, 256]", batchSize)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})

	// Strict production-only & held-out isolation check before any network call.
	validEntries := make([]Entry, 0, len(sorted))
	contentHashes := make([]string, 0, len(sorted))
	seen := make(map[string]bool, len(sorted))
	for _, entry := range sorted {
		if entry.IsMeasurementOrHeldOut() {
			return nil, fmt.Errorf("refusing to embed measurement or held-out entry %q into production index", entry.ID)
		}
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("invalid production entry %q: %w", entry.ID, err)
		}
		if seen[entry.ID] {
			return nil, fmt.Errorf("duplicate production entry id %q in embedding index", entry.ID)
		}
		seen[entry.ID] = true
		validEntries = append(validEntries, entry)
		contentHashes = append(contentHashes, EntryContentHash(entry))
	}
	if len(validEntries) == 0 {
		return nil, errors.New("no production entries to embed")
	}
	if len(validEntries) > maxEmbedIndexEntries {
		return nil, fmt.Errorf("embedding index entries %d exceeds max %d", len(validEntries), maxEmbedIndexEntries)
	}

	var existingRowByID map[string]int
	var cachedDim int
	canReuse := existing != nil && existing.model == model && existing.dim > 0 && existing.dim <= maxEmbedIndexDim &&
		len(existing.vectors) == len(existing.entries)*existing.dim
	if canReuse {
		cachedDim = existing.dim
		existingRowByID = make(map[string]int, len(existing.entries))
		for row, meta := range existing.entries {
			existingRowByID[meta.ID] = row
		}
	}

	reusedRows := make([]int, len(validEntries))
	for i := range reusedRows {
		reusedRows[i] = -1
	}
	var toEmbedIdx []int
	var toEmbedTexts []string
	reused := 0
	for i, entry := range validEntries {
		if existingRowByID != nil {
			if row, ok := existingRowByID[entry.ID]; ok {
				meta := existing.entries[row]
				offset := row * cachedDim
				if meta.Language == entry.Language &&
					meta.ContentHash == contentHashes[i] &&
					isValidVector(existing.vectors[offset:offset+cachedDim]) {
					reusedRows[i] = row
					reused++
					continue
				}
			}
		}
		toEmbedIdx = append(toEmbedIdx, i)
		toEmbedTexts = append(toEmbedTexts, entry.EmbeddingText())
	}

	if len(toEmbedIdx) == 0 && canReuse && existing.Count() == len(validEntries) {
		return &IncrementalBuildResult{
			Index:   existing,
			Reused:  reused,
			Changed: false,
		}, nil
	}

	dim := cachedDim
	if reused == 0 {
		dim = 0
	}
	if dim > 0 {
		projectedBytes := int64(len(validEntries)) * int64(dim) * 4
		if projectedBytes < 0 || projectedBytes > maxEmbedIndexVectorBytes {
			return nil, fmt.Errorf("embedding index payload %d bytes exceeds limit %d", projectedBytes, maxEmbedIndexVectorBytes)
		}
	}

	totalTokens := 0
	newVecs := make(map[int][]float32, len(toEmbedIdx))

	assembleIndex := func(partial bool) (*EmbeddingIndex, error) {
		if dim < 1 || dim > maxEmbedIndexDim {
			return nil, fmt.Errorf("embedding index dim %d out of range [1, %d]", dim, maxEmbedIndexDim)
		}
		count := 0
		if partial {
			for i := range validEntries {
				if reusedRows[i] >= 0 || newVecs[i] != nil {
					count++
				}
			}
		} else {
			count = len(validEntries)
		}
		if count == 0 {
			return nil, errors.New("no embedded entries available to assemble index")
		}
		vectorBytes := int64(count) * int64(dim) * 4
		if vectorBytes < 0 || vectorBytes > maxEmbedIndexVectorBytes {
			return nil, fmt.Errorf("embedding index payload %d bytes exceeds limit %d", vectorBytes, maxEmbedIndexVectorBytes)
		}
		metas := make([]EmbedIndexEntryMeta, 0, count)
		packed := make([]float32, count*dim)
		byLang := make(map[string][]int)

		rowOut := 0
		for i, entry := range validEntries {
			var src []float32
			if row := reusedRows[i]; row >= 0 {
				offset := row * dim
				src = existing.vectors[offset : offset+dim]
			} else if v, ok := newVecs[i]; ok {
				src = v
			} else if partial {
				continue
			}
			if len(src) != dim {
				return nil, fmt.Errorf("entry %q vector dim %d != expected %d", entry.ID, len(src), dim)
			}
			dstOffset := rowOut * dim
			if err := copyNormalizedInto(packed[dstOffset:dstOffset+dim], src); err != nil {
				return nil, fmt.Errorf("entry %q vector invalid: %w", entry.ID, err)
			}
			metas = append(metas, EmbedIndexEntryMeta{
				ID:          entry.ID,
				Language:    entry.Language,
				ContentHash: contentHashes[i],
			})
			byLang[entry.Language] = append(byLang[entry.Language], rowOut)
			rowOut++
		}
		return &EmbeddingIndex{
			model:      model,
			dim:        dim,
			entries:    metas,
			vectors:    packed,
			byLanguage: byLang,
		}, nil
	}

	buildPartialOnErr := func(cause error) (*IncrementalBuildResult, error) {
		if len(newVecs) == 0 {
			return nil, cause
		}
		partialIdx, buildErr := assembleIndex(true)
		if buildErr != nil {
			return nil, cause
		}
		return &IncrementalBuildResult{
			Index:       partialIdx,
			Reused:      reused,
			Embedded:    len(newVecs),
			Tokens:      totalTokens,
			ListCostUSD: EstimateEmbeddingCostUSD(model, totalTokens),
			Changed:     true,
			Partial:     true,
		}, cause
	}

	if len(toEmbedIdx) > 0 {
		if embedder == nil {
			return nil, errors.New("embedding client is required for uncovered entries")
		}
		for start := 0; start < len(toEmbedIdx); start += batchSize {
			if err := ctx.Err(); err != nil {
				return buildPartialOnErr(fmt.Errorf("embedding cancelled before batch %d: %w", start, err))
			}
			end := start + batchSize
			if end > len(toEmbedIdx) {
				end = len(toEmbedIdx)
			}
			batchVecs, tokens, batchErr := embedder.EmbedBatch(ctx, toEmbedTexts[start:end])
			if batchErr != nil {
				return buildPartialOnErr(fmt.Errorf("embed batch %d..%d failed: %w", start, end, batchErr))
			}
			if len(batchVecs) != end-start {
				return buildPartialOnErr(fmt.Errorf("embed batch %d..%d returned %d vectors for %d inputs", start, end, len(batchVecs), end-start))
			}
			totalTokens += tokens
			for offset, vec := range batchVecs {
				if dim == 0 {
					dim = len(vec)
				}
				if dim < 1 || dim > maxEmbedIndexDim {
					return buildPartialOnErr(fmt.Errorf("embedding index dim %d out of range [1, %d]", dim, maxEmbedIndexDim))
				}
				if len(vec) != dim {
					return buildPartialOnErr(fmt.Errorf("inconsistent embedding dim %d != %d", len(vec), dim))
				}
				projectedBytes := int64(len(validEntries)) * int64(dim) * 4
				if projectedBytes < 0 || projectedBytes > maxEmbedIndexVectorBytes {
					return nil, fmt.Errorf("embedding index payload %d bytes exceeds limit %d", projectedBytes, maxEmbedIndexVectorBytes)
				}
				if !isValidVector(vec) {
					return buildPartialOnErr(fmt.Errorf("entry %q vector invalid: zero or non-finite norm", validEntries[toEmbedIdx[start+offset]].ID))
				}
				newVecs[toEmbedIdx[start+offset]] = vec
			}
			if err := ctx.Err(); err != nil {
				return buildPartialOnErr(fmt.Errorf("embedding cancelled after batch %d..%d: %w", start, end, err))
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return buildPartialOnErr(fmt.Errorf("embedding cancelled before finalizing index: %w", err))
	}

	idx, err := assembleIndex(false)
	if err != nil {
		return nil, err
	}

	return &IncrementalBuildResult{
		Index:       idx,
		Reused:      reused,
		Embedded:    len(toEmbedIdx),
		Tokens:      totalTokens,
		ListCostUSD: EstimateEmbeddingCostUSD(model, totalTokens),
		Changed:     true,
	}, nil
}

func isValidVector(vec []float32) bool {
	if len(vec) == 0 {
		return false
	}
	var normSq float64
	for _, v := range vec {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
		normSq += f * f
	}
	norm := math.Sqrt(normSq)
	return norm > 0 && !math.IsNaN(norm) && !math.IsInf(norm, 0)
}

func copyNormalizedInto(dst, src []float32) error {
	if len(src) == 0 || len(dst) != len(src) {
		return errors.New("empty or mismatched vector")
	}
	var normSq float64
	for _, v := range src {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return errors.New("non-finite component")
		}
		normSq += f * f
	}
	norm := math.Sqrt(normSq)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return errors.New("zero or non-finite vector norm")
	}
	for i, v := range src {
		scaled := float32(float64(v) / norm)
		if math.IsNaN(float64(scaled)) || math.IsInf(float64(scaled), 0) {
			return errors.New("normalized vector overflow")
		}
		dst[i] = scaled
	}
	return nil
}

func validateAndNormalizeVector(vec []float32) ([]float32, error) {
	if len(vec) == 0 {
		return nil, errors.New("empty vector")
	}
	out := make([]float32, len(vec))
	if err := copyNormalizedInto(out, vec); err != nil {
		return nil, err
	}
	return out, nil
}

func dotProductFloat32(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
