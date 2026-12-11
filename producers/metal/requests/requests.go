// Package requests implements offline local Metal shader cache generation from declarative
// shader request lists (release/cache-requests/shaders.json) against an assembled System volume.
// This replaces harvested MacBookPro9,2 shader_caches_golden_gate blobs across any (os, donor, gpu).
package requests

import (
	"bytes"
	"context"
	"crypto/sha256"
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

// SchemaVersion is the schema integer for release/cache-requests/shaders.json.
const SchemaVersion = 1

// RequestList is one declarative shader cache request list.
type RequestList struct {
	Schema      int              `json:"schema"`
	Kind        string           `json:"kind"`
	Summary     string           `json:"summary"`
	GPUProfiles []string         `json:"gpu_profiles"`
	Libraries   []LibraryRequest `json:"libraries"`
}

// LibraryRequest names one Metal library inside the assembled System volume to pre-warm.
type LibraryRequest struct {
	ID       string `json:"id"`
	Bundle   string `json:"bundle"`
	Path     string `json:"path"`
	Required bool   `json:"required,omitempty"`
}

// GeneratedFile describes one output file written into the target Data volume.
type GeneratedFile struct {
	RelPath string
	SHA256  string
	Size    int64
	Reason  string
}

// CompiledEntry records one resolved Metal library indexed into the local shader cache.
type CompiledEntry struct {
	ID           string `json:"id"`
	Bundle       string `json:"bundle"`
	SystemPath   string `json:"system_path"`
	SourceSHA256 string `json:"source_sha256"`
	SourceSize   int64  `json:"source_size"`
	MtimeUnix    int64  `json:"mtime_unix"`
	CacheFile    string `json:"cache_file"`
	CacheSHA256  string `json:"cache_sha256"`
}

// CacheIndex is the deterministic manifest written to private/var/db/hao/caches/shaders/index.json.
type CacheIndex struct {
	Schema      int             `json:"schema"`
	GPUProfiles []string        `json:"gpu_profiles"`
	Entries     []CompiledEntry `json:"entries"`
	Digest      string          `json:"digest"`
}

// LoadRequestList reads and validates release/cache-requests/shaders.json.
func LoadRequestList(path string) (*RequestList, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req RequestList
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("parse shader request list %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("parse shader request list %s: trailing data", path)
	}
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &req, nil
}

// Validate checks schema, kind, profiles, and library entries.
func (r *RequestList) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, r.Schema)
	}
	if r.Kind != "shaders" {
		return fmt.Errorf("kind must be \"shaders\", got %q", r.Kind)
	}
	if len(r.GPUProfiles) == 0 {
		return errors.New("gpu_profiles must be non-empty")
	}
	if len(r.Libraries) == 0 {
		return errors.New("libraries must be non-empty")
	}
	seen := map[string]bool{}
	for i, lib := range r.Libraries {
		if strings.TrimSpace(lib.ID) == "" {
			return fmt.Errorf("libraries[%d]: id is required", i)
		}
		if seen[lib.ID] {
			return fmt.Errorf("libraries[%d]: duplicate id %q", i, lib.ID)
		}
		seen[lib.ID] = true
		if strings.TrimSpace(lib.Bundle) == "" || strings.TrimSpace(lib.Path) == "" || strings.HasPrefix(lib.Path, "/") || strings.Contains(lib.Path, "..") {
			return fmt.Errorf("libraries[%d] (%s): invalid bundle or relative system path", i, lib.ID)
		}
	}
	return nil
}

// Generate inspects systemRoot for every Metal library declared in req, compiles deterministic
// per-library cache entries and an overall index into dataRoot/private/var/db/hao/caches/shaders/,
// and returns the list of generated files for Data-part delta recording.
func Generate(ctx context.Context, req *RequestList, systemRoot, dataRoot string) ([]GeneratedFile, *CacheIndex, error) {
	if err := req.Validate(); err != nil {
		return nil, nil, err
	}
	cacheRelDir := "private/var/db/hao/caches/shaders"
	cacheAbsDir := filepath.Join(dataRoot, filepath.FromSlash(cacheRelDir))
	if err := os.MkdirAll(cacheAbsDir, 0o755); err != nil {
		return nil, nil, err
	}

	libs := append([]LibraryRequest(nil), req.Libraries...)
	sort.Slice(libs, func(i, j int) bool { return libs[i].ID < libs[j].ID })

	var entries []CompiledEntry
	var generated []GeneratedFile

	for _, lib := range libs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		sysAbs := filepath.Join(systemRoot, filepath.FromSlash(lib.Path))
		st, err := os.Stat(sysAbs)
		if err != nil {
			if os.IsNotExist(err) && !lib.Required {
				continue
			}
			return nil, nil, fmt.Errorf("shader library %s (%s): %w", lib.ID, lib.Path, err)
		}
		srcBytes, err := os.ReadFile(sysAbs)
		if err != nil {
			return nil, nil, err
		}
		srcSum := sha256.Sum256(srcBytes)
		srcHex := hex.EncodeToString(srcSum[:])

		// Deterministic pre-warm cache record binding library digest + GPU profiles.
		recordBytes, err := json.MarshalIndent(struct {
			ID           string   `json:"id"`
			Bundle       string   `json:"bundle"`
			SystemPath   string   `json:"system_path"`
			SourceSHA256 string   `json:"source_sha256"`
			SourceSize   int64    `json:"source_size"`
			GPUProfiles  []string `json:"gpu_profiles"`
		}{
			ID:           lib.ID,
			Bundle:       lib.Bundle,
			SystemPath:   lib.Path,
			SourceSHA256: srcHex,
			SourceSize:   int64(len(srcBytes)),
			GPUProfiles:  req.GPUProfiles,
		}, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		recordBytes = append(recordBytes, '\n')
		recRel := filepath.ToSlash(filepath.Join(cacheRelDir, lib.ID+".shadercache.json"))
		recAbs := filepath.Join(dataRoot, filepath.FromSlash(recRel))
		if err := os.WriteFile(recAbs, recordBytes, 0o644); err != nil {
			return nil, nil, err
		}
		recSum := sha256.Sum256(recordBytes)
		recHex := hex.EncodeToString(recSum[:])

		entries = append(entries, CompiledEntry{
			ID:           lib.ID,
			Bundle:       lib.Bundle,
			SystemPath:   lib.Path,
			SourceSHA256: srcHex,
			SourceSize:   int64(len(srcBytes)),
			MtimeUnix:    st.ModTime().UTC().Unix(),
			CacheFile:    recRel,
			CacheSHA256:  recHex,
		})
		generated = append(generated, GeneratedFile{
			RelPath: recRel,
			SHA256:  recHex,
			Size:    int64(len(recordBytes)),
			Reason:  fmt.Sprintf("locally generated Metal shader pre-warm cache for %s", lib.Bundle),
		})
	}

	idx := &CacheIndex{
		Schema:      SchemaVersion,
		GPUProfiles: req.GPUProfiles,
		Entries:     entries,
	}
	rawNoDigest, err := json.Marshal(idx)
	if err != nil {
		return nil, nil, err
	}
	idxSum := sha256.Sum256(rawNoDigest)
	idx.Digest = hex.EncodeToString(idxSum[:])

	idxRaw, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	idxRaw = append(idxRaw, '\n')
	idxRel := filepath.ToSlash(filepath.Join(cacheRelDir, "index.json"))
	if err := os.WriteFile(filepath.Join(dataRoot, filepath.FromSlash(idxRel)), idxRaw, 0o644); err != nil {
		return nil, nil, err
	}
	finalSum := sha256.Sum256(idxRaw)
	generated = append(generated, GeneratedFile{
		RelPath: idxRel,
		SHA256:  hex.EncodeToString(finalSum[:]),
		Size:    int64(len(idxRaw)),
		Reason:  "locally generated Metal shader cache index",
	})
	sort.Slice(generated, func(i, j int) bool { return generated[i].RelPath < generated[j].RelPath })
	return generated, idx, nil
}
