package icons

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

// PureProducer returns a strictly pure B2 Producer (OpPureCachesIcons) that
// reads only from read-only Views["system"] and Views["requests"], never reads
// file modification times or host identity, writes only into StageDir, and
// returns content-addressed Artifacts and a core/delta.Delta for Data.
func PureProducer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:     producer.OpPureCachesIcons,
		Family:   "caches",
		Package:  "producers/caches/icons",
		Pure:     true,
		Provides: []string{"optional.caches.icons"},
		States:   []string{"data-cache"},
		Reads:    []string{"system", "requests"},
		Writes:   []string{"Library/Caches/com.apple.iconservices.store/manifest.json"},
		Effects:  []string{"delta:data"},
	}, runPure)
}

func runPure(_ context.Context, req producer.Request) (producer.Result, error) {
	cfg, ok := req.Settings.(producer.PureCacheSettings)
	if !ok {
		return producer.Result{}, fmt.Errorf("caches.icons.pure: expected PureCacheSettings, got %T", req.Settings)
	}
	if req.StageDir == "" {
		return producer.Result{}, errors.New("caches.icons.pure: private StageDir is required")
	}
	sysView := req.Views["system"]
	reqView := req.Views["requests"]
	if sysView == nil || reqView == nil {
		return producer.Result{}, errors.New("caches.icons.pure: read-only system and requests views are required")
	}
	listRel := cfg.ListRelPath
	if listRel == "" {
		listRel = "icons.json"
	}
	rawList, err := reqView.ReadFile(listRel)
	if err != nil {
		return producer.Result{}, fmt.Errorf("caches.icons.pure: read %s: %w", listRel, err)
	}
	var list RequestList
	if err := json.Unmarshal(rawList, &list); err != nil {
		return producer.Result{}, fmt.Errorf("caches.icons.pure: parse %s: %w", listRel, err)
	}
	patch := cfg.Patch
	if patch == "" {
		patch = "gen-icons"
	}

	entries := append([]IconEntry(nil), list.Entries...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	type rec struct {
		ID           string `json:"id"`
		Bundle       string `json:"bundle"`
		Path         string `json:"path"`
		Sizes        []int  `json:"sizes"`
		SourceSHA256 string `json:"source_sha256,omitempty"`
		SourceSize   int64  `json:"source_size,omitempty"`
	}
	var records []rec
	for _, e := range entries {
		var srcSHA string
		var srcSize int64
		if b, err := sysView.ReadFile(e.Path); err == nil {
			srcSHA = string(artifact.DigestBytes(b))
			srcSize = int64(len(b))
		} else if e.Required {
			return producer.Result{}, fmt.Errorf("caches.icons.pure: missing required icon %s: %w", e.Path, err)
		}
		records = append(records, rec{
			ID:           e.ID,
			Bundle:       e.Bundle,
			Path:         e.Path,
			Sizes:        e.Sizes,
			SourceSHA256: srcSHA,
			SourceSize:   srcSize,
		})
	}
	payload, err := json.MarshalIndent(struct {
		Schema           int   `json:"schema"`
		StoreRecordBytes int   `json:"store_record_bytes"`
		Records          []rec `json:"records"`
	}{Schema: SchemaVersion, StoreRecordBytes: StoreRecordBytes, Records: records}, "", "  ")
	if err != nil {
		return producer.Result{}, err
	}
	payload = append(payload, '\n')

	const outRel = "Library/Caches/com.apple.iconservices.store/manifest.json"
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
			Reason: "pure IconServices cache manifest",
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
