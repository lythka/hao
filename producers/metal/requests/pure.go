package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// PureProducer returns a strictly pure B2 Producer (OpPureCachesShaders) that
// reads only from read-only Views["system"] and Views["requests"], never reads
// mtimes or host identity, writes only into StageDir, and returns Artifacts + Delta.
func PureProducer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:     producer.OpPureCachesShaders,
		Family:   "metal",
		Package:  "producers/metal/requests",
		Pure:     true,
		Provides: []string{"optional.caches.shaders"},
		States:   []string{"data-cache"},
		Reads:    []string{"system", "requests"},
		Writes:   []string{"Library/Caches/com.apple.metal/shader-index.json"},
		Effects:  []string{"delta:data"},
	}, runPure)
}

func runPure(_ context.Context, req producer.Request) (producer.Result, error) {
	cfg, ok := req.Settings.(producer.PureCacheSettings)
	if !ok {
		return producer.Result{}, fmt.Errorf("caches.shaders.pure: expected PureCacheSettings, got %T", req.Settings)
	}
	if req.StageDir == "" {
		return producer.Result{}, errors.New("caches.shaders.pure: private StageDir is required")
	}
	sysView := req.Views["system"]
	reqView := req.Views["requests"]
	if sysView == nil || reqView == nil {
		return producer.Result{}, errors.New("caches.shaders.pure: read-only system and requests views are required")
	}
	listRel := cfg.ListRelPath
	if listRel == "" {
		listRel = "shaders.json"
	}
	rawList, err := reqView.ReadFile(listRel)
	if err != nil {
		return producer.Result{}, fmt.Errorf("caches.shaders.pure: read %s: %w", listRel, err)
	}
	var list RequestList
	if err := json.Unmarshal(rawList, &list); err != nil {
		return producer.Result{}, fmt.Errorf("caches.shaders.pure: parse %s: %w", listRel, err)
	}
	patch := cfg.Patch
	if patch == "" {
		patch = "gen-shaders"
	}

	libs := append([]LibraryRequest(nil), list.Libraries...)
	sort.Slice(libs, func(i, j int) bool { return libs[i].ID < libs[j].ID })
	type rec struct {
		ID           string `json:"id"`
		Bundle       string `json:"bundle"`
		Path         string `json:"path"`
		SourceSHA256 string `json:"source_sha256,omitempty"`
		SourceSize   int64  `json:"source_size,omitempty"`
	}
	var records []rec
	for _, lib := range libs {
		var srcSHA string
		var srcSize int64
		if b, err := sysView.ReadFile(lib.Path); err == nil {
			srcSHA = string(artifact.DigestBytes(b))
			srcSize = int64(len(b))
		} else if lib.Required {
			return producer.Result{}, fmt.Errorf("caches.shaders.pure: missing required library %s: %w", lib.Path, err)
		}
		records = append(records, rec{
			ID:           lib.ID,
			Bundle:       lib.Bundle,
			Path:         lib.Path,
			SourceSHA256: srcSHA,
			SourceSize:   srcSize,
		})
	}
	payload, err := json.MarshalIndent(struct {
		Schema      int      `json:"schema"`
		GPUProfiles []string `json:"gpu_profiles"`
		Records     []rec    `json:"records"`
	}{Schema: SchemaVersion, GPUProfiles: list.GPUProfiles, Records: records}, "", "  ")
	if err != nil {
		return producer.Result{}, err
	}
	payload = append(payload, '\n')

	const outRel = "Library/Caches/com.apple.metal/shader-index.json"
	staged := filepath.Join(req.StageDir, filepath.FromSlash(outRel))
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		return producer.Result{}, err
	}
	if err := os.WriteFile(staged, payload, 0o644); err != nil {
		return producer.Result{}, err
	}
	dig := artifact.DigestBytes(payload)
	d := &delta.Delta{
		Schema: delta.SchemaVersion,
		Part:   delta.PartData,
		Entries: []delta.Entry{{
			Path:   outRel,
			Verb:   delta.VerbAdded,
			Kind:   delta.KindFile,
			Patch:  patch,
			Status: delta.StatusTested,
			Reason: "pure Metal shader cache index",
			SHA256: string(dig),
			Size:   int64(len(payload)),
			Mode:   "0644",
			Origin: &delta.Origin{Kind: "generated", Name: patch},
		}},
	}
	if err := d.Validate(); err != nil {
		return producer.Result{}, err
	}
	return producer.Result{
		Artifacts: []artifact.Artifact{{
			Name:   outRel,
			Kind:   artifact.ArtifactBlob,
			Scope:  artifact.ScopeFile,
			Digest: dig,
			Size:   int64(len(payload)),
			Path:   outRel,
		}},
		Delta: d,
	}, nil
}
