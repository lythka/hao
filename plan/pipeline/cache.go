package pipeline

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// KeyInput holds every factor that determines a producer execution's result key.
// Unrelated metadata (Mac model display names, OS build labels, timestamps,
// screen source files) is strictly excluded.
type KeyInput struct {
	Operation          string                     `json:"operation"`
	ImplementationHash artifact.Digest            `json:"implementation_hash"`
	SettingsDigest     artifact.Digest            `json:"settings_digest"`
	InputDigests       map[string]artifact.Digest `json:"input_digests,omitempty"`
	Toolchain          map[string]string          `json:"toolchain,omitempty"`
}

// ResultKey computes the single authoritative SHA-256 content-addressed cache key
// for a producer execution.
func ResultKey(in KeyInput) (artifact.Digest, error) {
	if in.Operation == "" {
		return "", fmt.Errorf("result key: empty operation")
	}
	if !in.ImplementationHash.Valid() {
		return "", fmt.Errorf("result key for %q: invalid implementation hash %q", in.Operation, in.ImplementationHash)
	}
	if !in.SettingsDigest.Valid() {
		return "", fmt.Errorf("result key for %q: invalid settings digest %q", in.Operation, in.SettingsDigest)
	}
	for k, d := range in.InputDigests {
		if !d.Valid() {
			return "", fmt.Errorf("result key for %q: invalid input digest %q=%q", in.Operation, k, d)
		}
	}
	return artifact.DigestJSON(in)
}

// OutputDigest computes the canonical SHA-256 digest of a producer's actual outputs
// (Artifacts + Delta) so downstream operations key on actual output digests.
func OutputDigest(res producer.Result) (artifact.Digest, error) {
	type artSummary struct {
		Name   string          `json:"name"`
		Kind   string          `json:"kind"`
		Digest artifact.Digest `json:"digest"`
		Size   int64           `json:"size"`
		Path   string          `json:"path"`
	}
	arts := make([]artSummary, len(res.Artifacts))
	for i, a := range res.Artifacts {
		arts[i] = artSummary{Name: a.Name, Kind: string(a.Kind), Digest: a.Digest, Size: a.Size, Path: a.Path}
	}
	sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
	return artifact.DigestJSON(struct {
		Artifacts []artSummary `json:"artifacts,omitempty"`
		Delta     *delta.Delta `json:"delta,omitempty"`
	}{
		Artifacts: arts,
		Delta:     res.Delta,
	})
}

// CachedResult is a persisted content-addressed execution result.
type CachedResult struct {
	Key          artifact.Digest     `json:"key"`
	Operation    string              `json:"operation"`
	OutputDigest artifact.Digest     `json:"output_digest"`
	Artifacts    []artifact.Artifact `json:"artifacts,omitempty"`
	Delta        *delta.Delta        `json:"delta,omitempty"`
	StageDir     string              `json:"-"`
}

// Store is a content-addressed on-disk result cache owned exclusively by the executor.
type Store struct {
	dir string
}

// OpenStore opens or creates an executor result cache at dir.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Lookup returns the cached result for key after verifying every cached staged
// file matches its recorded SHA-256 digest.
func (s *Store) Lookup(key artifact.Digest) (*CachedResult, bool) {
	if s == nil || !key.Valid() {
		return nil, false
	}
	entryDir := filepath.Join(s.dir, string(key))
	raw, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return nil, false
	}
	var cr CachedResult
	if err := json.Unmarshal(raw, &cr); err != nil {
		return nil, false
	}
	if cr.Key != key || !cr.OutputDigest.Valid() {
		return nil, false
	}
	stageDir := filepath.Join(entryDir, "stage")
	// Verify every file declared in Delta or Artifacts exists and matches its SHA-256.
	if cr.Delta != nil {
		for _, e := range cr.Delta.Entries {
			if e.Verb == delta.VerbRemoved || e.EffectiveKind() != delta.KindFile {
				continue
			}
			b, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(e.Path)))
			if err != nil || string(artifact.DigestBytes(b)) != e.SHA256 {
				return nil, false
			}
		}
	}
	for _, a := range cr.Artifacts {
		if a.Kind != artifact.ArtifactBlob || a.Path == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(a.Path)))
		if err != nil || artifact.DigestBytes(b) != a.Digest {
			return nil, false
		}
	}
	cr.StageDir = stageDir
	return &cr, true
}

// Put atomically stores a completed execution result and its staged files under key.
func (s *Store) Put(key artifact.Digest, op string, outDig artifact.Digest, res producer.Result, srcStage string) (*CachedResult, error) {
	cr := &CachedResult{
		Key:          key,
		Operation:    op,
		OutputDigest: outDig,
		Artifacts:    res.Artifacts,
		Delta:        res.Delta,
		StageDir:     srcStage,
	}
	if s == nil {
		return cr, nil
	}
	finalDir := filepath.Join(s.dir, string(key))
	if existing, ok := s.Lookup(key); ok {
		return existing, nil
	}
	tmpDir, err := os.MkdirTemp(s.dir, ".put-*")
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	dstStage := filepath.Join(tmpDir, "stage")
	if err := os.MkdirAll(dstStage, 0o755); err != nil {
		return nil, err
	}
	if srcStage != "" {
		if err := copyStageTree(srcStage, dstStage); err != nil {
			return nil, err
		}
	}
	raw, err := json.MarshalIndent(cr, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "entry.json"), append(raw, '\n'), 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		if existing, ok := s.Lookup(key); ok {
			return existing, nil
		}
		return nil, err
	}
	cleanup = false
	cr.StageDir = filepath.Join(finalDir, "stage")
	return cr, nil
}

func copyStageTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}
