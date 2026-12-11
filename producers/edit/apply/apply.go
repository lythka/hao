// Package apply implements pure declarative file and plist edits (Standard B2).
// It reads solely from read-only artifact.Views, writes only into its private
// StageDir, and returns a content-addressed Artifact and core/delta.Delta.
package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the pure stamped B2 Producer for OpPureEditFile.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpPureEditFile,
		Family:  "edit",
		Package: "producers/edit/apply",
		Pure:    true,
		States:  []string{"system-edit", "data-edit", "preboot-edit", "efi-edit"},
		Reads:   []string{"target"},
		Writes:  []string{"target"},
		Effects: []string{"delta"},
	}, runEdit)
}

func runEdit(_ context.Context, req producer.Request) (producer.Result, error) {
	cfg, ok := req.Settings.(producer.PureEditSettings)
	if !ok {
		return producer.Result{}, fmt.Errorf("edit.file: expected PureEditSettings, got %T", req.Settings)
	}
	if !delta.ValidPart(cfg.Part) {
		return producer.Result{}, fmt.Errorf("edit.file: invalid part %q", cfg.Part)
	}
	if !delta.PlainPath(cfg.Path) {
		return producer.Result{}, fmt.Errorf("edit.file: unsafe path %q", cfg.Path)
	}
	if cfg.Patch == "" {
		return producer.Result{}, errors.New("edit.file: patch name is required")
	}
	if req.StageDir == "" {
		return producer.Result{}, errors.New("edit.file: private StageDir is required")
	}
	mode := cfg.Mode
	if mode == "" {
		mode = "0644"
	}

	view := req.Views[string(cfg.Part)]
	if view == nil {
		view = req.Views["target"]
	}

	var stockBytes []byte
	var exists bool
	if view != nil {
		b, err := view.ReadFile(cfg.Path)
		if err == nil {
			stockBytes = b
			exists = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return producer.Result{}, fmt.Errorf("edit.file: read %s: %w", cfg.Path, err)
		}
	}

	var (
		outBytes []byte
		verb     delta.Verb
		ops      []string
	)
	switch cfg.Op {
	case "write":
		outBytes = append([]byte(nil), cfg.NewBytes...)
		if exists {
			verb = delta.VerbReplaced
		} else {
			verb = delta.VerbAdded
		}
	case "replace":
		if !exists {
			return producer.Result{}, fmt.Errorf("edit.file: cannot replace missing file %s", cfg.Path)
		}
		if len(cfg.OldBytes) == 0 || !bytes.Contains(stockBytes, cfg.OldBytes) {
			return producer.Result{}, fmt.Errorf("edit.file: target bytes not found in %s", cfg.Path)
		}
		outBytes = bytes.Replace(stockBytes, cfg.OldBytes, cfg.NewBytes, 1)
		verb = delta.VerbModified
		ops = []string{"bytes.replace"}
	case "plist.set":
		if !exists {
			return producer.Result{}, fmt.Errorf("edit.file: cannot edit missing plist %s", cfg.Path)
		}
		if len(cfg.PlistKey) == 0 {
			return producer.Result{}, errors.New("edit.file: plist.set requires non-empty PlistKey")
		}
		val, _, err := coreplist.ReadPlist(stockBytes)
		if err != nil {
			return producer.Result{}, fmt.Errorf("edit.file: parse plist %s: %w", cfg.Path, err)
		}
		root, ok := val.(*coreplist.PlistDict)
		if !ok {
			return producer.Result{}, fmt.Errorf("edit.file: plist %s root is not a dict", cfg.Path)
		}
		cur := root
		for _, k := range cfg.PlistKey[:len(cfg.PlistKey)-1] {
			sub, ok := cur.Get(k)
			if !ok {
				nd := &coreplist.PlistDict{}
				cur.Set(k, nd)
				cur = nd
				continue
			}
			nd, ok := sub.(*coreplist.PlistDict)
			if !ok {
				return producer.Result{}, fmt.Errorf("edit.file: plist key %q is not a dict", k)
			}
			cur = nd
		}
		cur.Set(cfg.PlistKey[len(cfg.PlistKey)-1], cfg.PlistValue)
		outBytes, err = coreplist.WritePlist(root, false)
		if err != nil {
			return producer.Result{}, fmt.Errorf("edit.file: marshal plist %s: %w", cfg.Path, err)
		}
		verb = delta.VerbModified
		ops = []string{"plist.set:" + jsonKey(cfg.PlistKey)}
	default:
		return producer.Result{}, fmt.Errorf("edit.file: unsupported op %q", cfg.Op)
	}

	stagedPath := filepath.Join(req.StageDir, filepath.FromSlash(cfg.Path))
	if err := os.MkdirAll(filepath.Dir(stagedPath), 0o755); err != nil {
		return producer.Result{}, err
	}
	if err := os.WriteFile(stagedPath, outBytes, 0o644); err != nil {
		return producer.Result{}, err
	}

	dig := artifact.DigestBytes(outBytes)
	entry := delta.Entry{
		Path:   cfg.Path,
		Verb:   verb,
		Kind:   delta.KindFile,
		Patch:  cfg.Patch,
		Status: delta.StatusTested,
		Reason: cfg.Reason,
		SHA256: string(dig),
		Size:   int64(len(outBytes)),
		Mode:   mode,
		Ops:    ops,
	}
	if exists {
		entry.StockSHA256 = string(artifact.DigestBytes(stockBytes))
	}
	if verb == delta.VerbAdded || verb == delta.VerbReplaced {
		okind := cfg.OriginKind
		if okind == "" {
			okind = "hao"
		}
		oname := cfg.OriginName
		if oname == "" {
			oname = cfg.Patch
		}
		entry.Origin = &delta.Origin{Kind: okind, Name: oname}
	}

	d := &delta.Delta{
		Schema:  delta.SchemaVersion,
		Part:    cfg.Part,
		Entries: []delta.Entry{entry},
	}
	if err := d.Validate(); err != nil {
		return producer.Result{}, err
	}
	return producer.Result{
		Artifacts: []artifact.Artifact{{
			Name:   cfg.Path,
			Kind:   artifact.ArtifactBlob,
			Scope:  artifact.ScopeFile,
			Digest: dig,
			Size:   int64(len(outBytes)),
			Path:   cfg.Path,
		}},
		Delta: d,
	}, nil
}

func jsonKey(parts []string) string {
	b, _ := json.Marshal(parts)
	return string(b)
}
