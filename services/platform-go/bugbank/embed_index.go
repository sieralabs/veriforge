package bugbank

import (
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
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var magic [8]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return nil, fmt.Errorf("read index magic: %w", err)
	}
	if string(magic[:]) != embedIndexMagic {
		return nil, fmt.Errorf("unsupported embedding index magic %q", string(magic[:]))
	}

	var headerLen uint32
	if err := binary.Read(f, binary.LittleEndian, &headerLen); err != nil {
		return nil, fmt.Errorf("read index header length: %w", err)
	}
	if headerLen == 0 || int(headerLen) > maxEmbedIndexHeaderBytes {
		return nil, fmt.Errorf("invalid index header length %d", headerLen)
	}
	headerBytes := make([]byte, headerLen)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return nil, fmt.Errorf("read index header: %w", err)
	}

	var header embedIndexHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("decode index header: %w", err)
	}
	if header.Version != embedIndexVersion {
		return nil, fmt.Errorf("unsupported embedding index version %d", header.Version)
	}
	if strings.TrimSpace(header.Model) == "" {
		return nil, errors.New("embedding index missing model name")
	}
	if header.Dim < 1 || header.Dim > maxEmbedIndexDim {
		return nil, fmt.Errorf("embedding index dim %d out of range", header.Dim)
	}
	if header.EntryCount != len(header.Entries) || header.EntryCount > maxEmbedIndexEntries {
		return nil, fmt.Errorf("embedding index entry count mismatch (%d vs %d)", header.EntryCount, len(header.Entries))
	}

	seen := make(map[string]bool, header.EntryCount)
	byLang := make(map[string][]int)
	for i, meta := range header.Entries {
		if !productionEntryIDPattern.MatchString(meta.ID) || containsMeasurementMarker(meta.ID) || strings.HasPrefix(strings.ToLower(meta.ID), "vb-") {
			return nil, fmt.Errorf("forbidden non-production entry id %q in embedding index", meta.ID)
		}
		if !validLanguages[meta.Language] {
			return nil, fmt.Errorf("unsupported language %q for entry %q in embedding index", meta.Language, meta.ID)
		}
		if seen[meta.ID] {
			return nil, fmt.Errorf("duplicate entry id %q in embedding index", meta.ID)
		}
		seen[meta.ID] = true
		byLang[meta.Language] = append(byLang[meta.Language], i)
	}

	totalFloats := int64(header.EntryCount) * int64(header.Dim)
	vectorBytes := totalFloats * 4
	if vectorBytes < 0 || vectorBytes > maxEmbedIndexVectorBytes {
		return nil, fmt.Errorf("index vector payload %d bytes exceeds limit %d", vectorBytes, maxEmbedIndexVectorBytes)
	}
	stat, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat embedding index: %w", err)
	}
	expectedMinSize := int64(len(magic)) + 4 + int64(headerLen) + vectorBytes
	if stat.Size() < expectedMinSize {
		return nil, fmt.Errorf("truncated embedding index: file size %d < expected %d", stat.Size(), expectedMinSize)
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
			return nil, fmt.Errorf("read index vectors: %w", err)
		}
		floatsInChunk := toRead / 4
		for j := int64(0); j < floatsInChunk; j++ {
			bits := binary.LittleEndian.Uint32(chunkBuf[j*4 : j*4+4])
			val := math.Float32frombits(bits)
			if math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) {
				return nil, fmt.Errorf("non-finite vector component at offset %d", floatIdx+j)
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
	}, nil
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

func validateAndNormalizeVector(vec []float32) ([]float32, error) {
	if len(vec) == 0 {
		return nil, errors.New("empty vector")
	}
	var normSq float64
	for _, v := range vec {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, errors.New("non-finite component")
		}
		normSq += f * f
	}
	norm := math.Sqrt(normSq)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, errors.New("zero or non-finite vector norm")
	}
	out := make([]float32, len(vec))
	for i, v := range vec {
		scaled := float32(float64(v) / norm)
		if math.IsNaN(float64(scaled)) || math.IsInf(float64(scaled), 0) {
			return nil, errors.New("normalized vector overflow")
		}
		out[i] = scaled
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
