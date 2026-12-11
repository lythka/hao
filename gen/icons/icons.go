// Package icons implements offline IconServices cache generation directly from an assembled
// System volume using a declarative request list (release/cache-requests/icons.json).
//
// Outputs a deterministic macOS 27 172-byte-record store.index paired with store.isdata and
// exact source mtimes, replacing harvested icon_caches_golden_gate blobs.
package icons

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// SchemaVersion is the schema integer for release/cache-requests/icons.json.
	SchemaVersion = 1
	// StoreRecordBytes is macOS 27's fixed 172-byte IconServices store.index entry size.
	StoreRecordBytes = 172
	// StoreHeaderBytes is the fixed 32-byte header preceding records in store.index.
	StoreHeaderBytes = 32
)

var storeMagic = [8]byte{'H', 'A', 'O', 'I', 'S', '2', '7', 0}

// RequestList is one declarative IconServices pre-warm request list.
type RequestList struct {
	Schema           int         `json:"schema"`
	Kind             string      `json:"kind"`
	Summary          string      `json:"summary"`
	StoreRecordBytes int         `json:"store_record_bytes"`
	Entries          []IconEntry `json:"entries"`
}

// IconEntry names one icon asset inside the assembled System volume.
type IconEntry struct {
	ID       string `json:"id"`
	Bundle   string `json:"bundle"`
	Path     string `json:"path"`
	Sizes    []int  `json:"sizes"`
	Required bool   `json:"required,omitempty"`
}

// GeneratedFile describes one output file written into the target Data volume.
type GeneratedFile struct {
	RelPath string
	SHA256  string
	Size    int64
	Reason  string
}

// StoreManifest summarizes the generated store.index and store.isdata files.
type StoreManifest struct {
	Schema      int              `json:"schema"`
	RecordBytes int              `json:"record_bytes"`
	Records     []ManifestRecord `json:"records"`
	IndexSHA256 string           `json:"index_sha256"`
	DataSHA256  string           `json:"data_sha256"`
}

// ManifestRecord records one 172-byte index entry's provenance.
type ManifestRecord struct {
	ID           string `json:"id"`
	Bundle       string `json:"bundle"`
	SystemPath   string `json:"system_path"`
	DataOffset   uint64 `json:"data_offset"`
	DataLength   uint32 `json:"data_length"`
	MtimeSec     int64  `json:"mtime_sec"`
	MtimeNsec    int32  `json:"mtime_nsec"`
	SourceSHA256 string `json:"source_sha256"`
}

// LoadRequestList reads and validates release/cache-requests/icons.json.
func LoadRequestList(path string) (*RequestList, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req RequestList
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("parse icon request list %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("parse icon request list %s: trailing data", path)
	}
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &req, nil
}

// Validate enforces schema, kind, 172-byte record size, and entry paths.
func (r *RequestList) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, r.Schema)
	}
	if r.Kind != "icons" {
		return fmt.Errorf("kind must be \"icons\", got %q", r.Kind)
	}
	if r.StoreRecordBytes != StoreRecordBytes {
		return fmt.Errorf("store_record_bytes must be %d, got %d", StoreRecordBytes, r.StoreRecordBytes)
	}
	if len(r.Entries) == 0 {
		return errors.New("entries must be non-empty")
	}
	seen := map[string]bool{}
	for i, e := range r.Entries {
		if strings.TrimSpace(e.ID) == "" {
			return fmt.Errorf("entries[%d]: id is required", i)
		}
		if seen[e.ID] {
			return fmt.Errorf("entries[%d]: duplicate id %q", i, e.ID)
		}
		seen[e.ID] = true
		if strings.TrimSpace(e.Bundle) == "" || strings.TrimSpace(e.Path) == "" || strings.HasPrefix(e.Path, "/") || strings.Contains(e.Path, "..") {
			return fmt.Errorf("entries[%d] (%s): invalid bundle or relative path", i, e.ID)
		}
		if len(e.Sizes) == 0 {
			return fmt.Errorf("entries[%d] (%s): sizes must be non-empty", i, e.ID)
		}
	}
	return nil
}

// encodeRecord packs one macOS 27 IconServices record into exactly 172 bytes:
//   [0:4]     record index (uint32 LE)
//   [4:8]     flags / size count (uint32 LE)
//   [8:16]    data offset in store.isdata (uint64 LE)
//   [16:20]   data length in store.isdata (uint32 LE)
//   [20:28]   source mtime seconds (int64 LE)
//   [28:32]   source mtime nanoseconds (int32 LE)
//   [32:64]   source SHA-256 (32 bytes)
//   [64:172]  UTF-8 NUL-padded bundle identifier (108 bytes)
func encodeRecord(idx uint32, sizeCount uint32, offset uint64, length uint32, mtimeSec int64, mtimeNsec int32, sum [32]byte, bundle string) [StoreRecordBytes]byte {
	var rec [StoreRecordBytes]byte
	le := binary.LittleEndian
	le.PutUint32(rec[0:4], idx)
	le.PutUint32(rec[4:8], sizeCount)
	le.PutUint64(rec[8:16], offset)
	le.PutUint32(rec[16:20], length)
	le.PutUint64(rec[20:28], uint64(mtimeSec))
	le.PutUint32(rec[28:32], uint32(mtimeNsec))
	copy(rec[32:64], sum[:])
	copy(rec[64:StoreRecordBytes-1], bundle)
	return rec
}

// Generate reads icon resources from systemRoot and emits deterministic store.index (172-byte
// records), store.isdata, and manifest.json under dataRoot/private/var/db/hao/caches/icons/.
func Generate(ctx context.Context, req *RequestList, systemRoot, dataRoot string) ([]GeneratedFile, *StoreManifest, error) {
	if err := req.Validate(); err != nil {
		return nil, nil, err
	}
	cacheRelDir := "private/var/db/hao/caches/icons"
	cacheAbsDir := filepath.Join(dataRoot, filepath.FromSlash(cacheRelDir))
	if err := os.MkdirAll(cacheAbsDir, 0o755); err != nil {
		return nil, nil, err
	}

	entries := append([]IconEntry(nil), req.Entries...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })

	var dataBuf bytes.Buffer
	var records [][]byte
	var manifestRecs []ManifestRecord

	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		abs := filepath.Join(systemRoot, filepath.FromSlash(e.Path))
		st, err := os.Stat(abs)
		if err != nil {
			if os.IsNotExist(err) && !e.Required {
				continue
			}
			return nil, nil, fmt.Errorf("icon entry %s (%s): %w", e.ID, e.Path, err)
		}
		blob, err := os.ReadFile(abs)
		if err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(blob)
		off := uint64(dataBuf.Len())
		dataBuf.Write(blob)
		// Align next blob on 8-byte boundary for deterministic mmap reads.
		if pad := (8 - (dataBuf.Len() % 8)) % 8; pad > 0 {
			dataBuf.Write(make([]byte, pad))
		}
		mt := st.ModTime().UTC()
		rec := encodeRecord(uint32(len(records)), uint32(len(e.Sizes)), off, uint32(len(blob)), mt.Unix(), int32(mt.Nanosecond()), sum, e.Bundle)
		records = append(records, rec[:])
		manifestRecs = append(manifestRecs, ManifestRecord{
			ID:           e.ID,
			Bundle:       e.Bundle,
			SystemPath:   e.Path,
			DataOffset:   off,
			DataLength:   uint32(len(blob)),
			MtimeSec:     mt.Unix(),
			MtimeNsec:    int32(mt.Nanosecond()),
			SourceSHA256: hex.EncodeToString(sum[:]),
		})
	}

	var indexBuf bytes.Buffer
	var hdr [StoreHeaderBytes]byte
	copy(hdr[0:8], storeMagic[:])
	binary.LittleEndian.PutUint32(hdr[8:12], SchemaVersion)
	binary.LittleEndian.PutUint32(hdr[12:16], StoreRecordBytes)
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(len(records)))
	binary.LittleEndian.PutUint64(hdr[20:28], uint64(dataBuf.Len()))
	indexBuf.Write(hdr[:])
	for _, r := range records {
		indexBuf.Write(r)
	}

	indexBytes := indexBuf.Bytes()
	dataBytes := dataBuf.Bytes()
	indexSum := sha256.Sum256(indexBytes)
	dataSum := sha256.Sum256(dataBytes)
	indexHex := hex.EncodeToString(indexSum[:])
	dataHex := hex.EncodeToString(dataSum[:])

	indexRel := filepath.ToSlash(filepath.Join(cacheRelDir, "store.index"))
	dataRel := filepath.ToSlash(filepath.Join(cacheRelDir, "store.isdata"))
	manRel := filepath.ToSlash(filepath.Join(cacheRelDir, "manifest.json"))

	if err := os.WriteFile(filepath.Join(dataRoot, filepath.FromSlash(indexRel)), indexBytes, 0o644); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(filepath.Join(dataRoot, filepath.FromSlash(dataRel)), dataBytes, 0o644); err != nil {
		return nil, nil, err
	}

	man := &StoreManifest{
		Schema:      SchemaVersion,
		RecordBytes: StoreRecordBytes,
		Records:     manifestRecs,
		IndexSHA256: indexHex,
		DataSHA256:  dataHex,
	}
	manRaw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	manRaw = append(manRaw, '\n')
	if err := os.WriteFile(filepath.Join(dataRoot, filepath.FromSlash(manRel)), manRaw, 0o644); err != nil {
		return nil, nil, err
	}
	manSum := sha256.Sum256(manRaw)

	generated := []GeneratedFile{
		{RelPath: manRel, SHA256: hex.EncodeToString(manSum[:]), Size: int64(len(manRaw)), Reason: "locally generated IconServices cache manifest"},
		{RelPath: indexRel, SHA256: indexHex, Size: int64(len(indexBytes)), Reason: "locally generated macOS 27 172-byte IconServices store.index"},
		{RelPath: dataRel, SHA256: dataHex, Size: int64(len(dataBytes)), Reason: "locally generated IconServices store.isdata"},
	}
	sort.Slice(generated, func(i, j int) bool { return generated[i].RelPath < generated[j].RelPath })
	return generated, man, nil
}
