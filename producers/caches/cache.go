// Package caches stages the optional Data files requested by a cache list.
package caches

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

type File struct {
	RelPath string
	SHA256  string
	Size    int64
	Reason  string
}

// Producer shares request decoding and delta accounting. Each format owns its
// validation and generator. A generator sees only System and its staging area.
func Producer[T, M any](operation, name string, writes []string, generate func(context.Context, *T, fs.FS, string) ([]File, *M, error)) producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name: operation, Package: "producers/caches/" + name, Family: "caches", Pure: true,
		Reads: []string{"system", "requests"}, Writes: writes, Effects: []string{"delta:data"},
		States: []string{"data-cache"}, Provides: []string{"optional.caches." + name},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		system, requests := req.Views["system"], req.Views["requests"]
		if system == nil || requests == nil || req.StageDir == "" {
			return producer.Result{}, fmt.Errorf("%s requires system, requests and staging", operation)
		}
		raw, err := requests.ReadFile(name + ".json")
		if err != nil {
			return producer.Result{}, err
		}
		var list T
		if err := Decode(raw, &list); err != nil {
			return producer.Result{}, fmt.Errorf("%s: %w", name, err)
		}
		files, _, err := generate(ctx, &list, system, req.StageDir)
		if err != nil {
			return producer.Result{}, err
		}
		d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartData}
		out := producer.Result{Delta: d}
		for _, f := range files {
			d.Entries = append(d.Entries, delta.Entry{
				Path: f.RelPath, Kind: delta.KindFile, Verb: delta.VerbAdded, Patch: "gen-" + name,
				SHA256: f.SHA256, Size: f.Size, Mode: "0644", Owner: "root:wheel", Status: delta.StatusTested,
				Origin: &delta.Origin{Kind: "generated", Name: "gen-" + name}, Reason: f.Reason,
			})
			out.Artifacts = append(out.Artifacts, artifact.Artifact{
				Name: f.RelPath, Path: f.RelPath, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
				Size: f.Size, Digest: artifact.Digest(f.SHA256),
			})
		}
		return out, d.Validate()
	})
}

func Decode(raw []byte, list any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(list); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data in cache request")
	}
	return nil
}
