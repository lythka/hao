package seeds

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

// PureProducer returns a strictly pure B2 Producer (OpPureCachesSeeds) that
// reads only from read-only Views["system"] and Views["requests"], never reads
// mtimes or host identity, writes only into StageDir, and returns Artifacts + Delta.
func PureProducer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:     producer.OpPureCachesSeeds,
		Family:   "caches",
		Package:  "producers/caches/seeds",
		Pure:     true,
		Provides: []string{"optional.caches.seeds"},
		States:   []string{"data-cache"},
		Reads:    []string{"system", "requests"},
		Writes:   []string{"Library/Caches/hao/seeds-manifest.json"},
		Effects:  []string{"delta:data"},
	}, runPure)
}

func runPure(_ context.Context, req producer.Request) (producer.Result, error) {
	cfg, ok := req.Settings.(producer.PureCacheSettings)
	if !ok {
		return producer.Result{}, fmt.Errorf("caches.seeds.pure: expected PureCacheSettings, got %T", req.Settings)
	}
	if req.StageDir == "" {
		return producer.Result{}, errors.New("caches.seeds.pure: private StageDir is required")
	}
	reqView := req.Views["requests"]
	if reqView == nil {
		return producer.Result{}, errors.New("caches.seeds.pure: read-only requests view is required")
	}
	listRel := cfg.ListRelPath
	if listRel == "" {
		listRel = "seeds.json"
	}
	rawList, err := reqView.ReadFile(listRel)
	if err != nil {
		return producer.Result{}, fmt.Errorf("caches.seeds.pure: read %s: %w", listRel, err)
	}
	var list RequestList
	if err := json.Unmarshal(rawList, &list); err != nil {
		return producer.Result{}, fmt.Errorf("caches.seeds.pure: parse %s: %w", listRel, err)
	}
	patch := cfg.Patch
	if patch == "" {
		patch = "gen-seeds"
	}

	containers := append([]ContainerSpec(nil), list.Containers...)
	sort.Slice(containers, func(i, j int) bool { return containers[i].Identifier < containers[j].Identifier })
	payload, err := json.MarshalIndent(struct {
		Schema           int             `json:"schema"`
		UserTemplateRoot string          `json:"user_template_root"`
		Containers       []ContainerSpec `json:"containers"`
	}{Schema: SchemaVersion, UserTemplateRoot: list.UserTemplateRoot, Containers: containers}, "", "  ")
	if err != nil {
		return producer.Result{}, err
	}
	payload = append(payload, '\n')

	const outRel = "Library/Caches/hao/seeds-manifest.json"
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
			Reason: "pure seed manifest",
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
