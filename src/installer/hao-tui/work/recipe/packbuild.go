package recipe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// BuildPackConfig configures compiling a set's declared recipe changes into one deterministic patches.haop pack.
type BuildPackConfig struct {
	Tree     *Tree
	Set      string            // set file or profile path
	Target   string            // target file path
	Donor    string            // Tahoe donor build
	Golden   string            // macOS 27 build (optional for recovery sets)
	System   string            // mounted macOS 27 System root (read-only)
	BaseRoot string            // mounted Recovery BaseSystem root (read-only)
	Scope    string            // patch.ScopeLocal or patch.ScopeRelease
	Out      string            // output .haop file path
	Checked  map[string]string // optional pre-checked input rows
	Expanded map[string]string // optional pre-expanded input rows
	Builds   map[string]string // optional pre-built recipe make.sh outputs
}

// BuildPackResult summarizes a compiled patches.haop pack.
type BuildPackResult struct {
	Path          string
	SHA256        string
	Size          int64
	Patches       int
	Bytes         int
	Docs          int
	Late          int
	Skipped       []string
	CopiedBytes   int64
	InsertedBytes int64
	ChainProblems []string
}

func installAttrs(raw any) mk.Attributes {
	attr := mk.Attributes{Mode: "0644", Owner: "root:wheel"}
	if obj, ok := raw.(*pyjson.Object); ok && obj != nil {
		if m := str(obj.Get("mode")); m != "" {
			attr.Mode = m
		}
		if o := str(obj.Get("owner")); o != "" {
			attr.Owner = o
		}
		for _, fl := range list(obj.Get("flags")) {
			if s := str(fl); s != "" {
				attr.Flags = append(attr.Flags, s)
			}
		}
	}
	return attr
}

// BuildPack compiles all applicable Format 1/2 recipe specs for a set/target/build into one patches.haop pack,
// verifies every patch with real patch.Apply during Builder.Add, and checks chain completeness.
func BuildPack(ctx context.Context, c BuildPackConfig) (*BuildPackResult, error) {
	if c.Tree == nil {
		return nil, errors.New("build-pack requires a recipe tree")
	}
	if c.Out == "" {
		return nil, errors.New("build-pack requires an output pack path")
	}
	scope := c.Scope
	if scope == "" {
		scope = patch.ScopeLocal
	}
	t := c.Tree
	build := c.Donor
	if c.Golden != "" {
		build = c.Golden + "/" + c.Donor
	}
	ledger, err := t.ledger(ctx, c.Set, c.Target, build)
	if err != nil {
		return nil, err
	}
	target, err := readObject(c.Target)
	if err != nil {
		return nil, err
	}
	platform := pyjson.New()
	if target.Has("platform_data") {
		if p, ok := get(target, "platform_data").(*pyjson.Object); ok {
			platform = p
		}
	}
	private, err := os.MkdirTemp("", ".hao-build-pack-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(private)

	all, err := t.repoRows(c.Donor, c.Golden)
	if err != nil {
		return nil, err
	}
	copies := map[string]string{}
	maps.Copy(copies, c.Checked)
	rows := &checkedRows{ctx: ctx, top: t.Top, rows: all, folder: private, copies: copies, expanded: c.Expanded}
	built := map[string]string{}
	maps.Copy(built, c.Builds)
	builds := func(recipe string) (string, error) {
		if dir, ok := built[recipe]; ok {
			return dir, nil
		}
		script := filepath.Join(t.Patches, recipe, "make.sh")
		if !isFile(script) {
			return "", nil
		}
		dest := filepath.Join(private, recipe, "build")
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "", err
		}
		if out, err := apple27.Command(ctx, "/bin/sh", script, dest).CombinedOutput(); err != nil {
			return "", fmt.Errorf("%s: make.sh failed: %w: %s", recipe, err, strings.TrimSpace(string(out)))
		}
		built[recipe] = dest
		return dest, nil
	}
	src, err := newSources(rows, c.System, c.BaseRoot, builds)
	if err != nil {
		return nil, err
	}
	defer src.close()

	readFileRef := func(r FileRef) ([]byte, error) {
		if r.Kind == "hao" {
			return src.rowFile(r.Row, r.Source, r.Source)
		}
		return src.base(r.Path, r.Kind)
	}

	b, err := mk.NewBuilder(scope)
	if err != nil {
		return nil, err
	}

	res := &BuildPackResult{Path: c.Out}
	bases := map[string]string{}

	for _, pth := range ledger.Paths {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		e := ledger.Entries[pth]
		if strings.HasPrefix(e.Path, "<") {
			continue
		}
		type specItem struct {
			w    Writer
			spec *mk.Spec
			attr mk.Attributes
		}
		var dataChain []specItem
		var lateItems []specItem
		var origin []byte
		haveOrigin := false

		loadOrigin := func(w Writer) ([]byte, error) {
			switch {
			case e.OwnTree != nil && !truthy(w.Input):
				if e.OwnTree.Unpack {
					m, err := src.archiveTree(str(e.OwnTree.Row), e.OwnTree.Tree, str(e.OwnTree.Source), e.OwnTree.Install, e.OwnTree.Exclude)
					if err != nil {
						return nil, err
					}
					if b, ok := m.files[e.Path]; ok {
						return b, nil
					}
					return nil, fmt.Errorf("%s: not in %s tree %s", e.Path, e.OwnTree.Recipe, e.OwnTree.Tree)
				}
				diskFiles, _, err := src.rowTreePaths(str(e.OwnTree.Row), e.OwnTree.Tree, str(e.OwnTree.Source))
				if err != nil {
					return nil, err
				}
				if p, ok := diskFiles[e.Path]; ok {
					return os.ReadFile(p)
				}
				return nil, fmt.Errorf("%s: not in %s tree %s", e.Path, e.OwnTree.Recipe, e.OwnTree.Tree)
			case truthy(w.Input) && truthy(get(w.Input, "row")):
				return src.rowFile(str(get(w.Input, "row")), e.Path, "")
			case truthy(w.Input):
				return src.base(str(get(w.Input, "path")), str(get(w.Input, "kind")))
			default:
				return src.base(e.Path, e.Base.Kind)
			}
		}

		for _, w := range e.Writers {
			if w.Action == "origin" {
				// Track whole-file origin bytes if an edit follows it in the same chain.
				o := w.Origin
				switch {
				case truthy(get(o, "file")):
					if b, err := os.ReadFile(filepath.Join(t.Patches, w.Recipe, str(get(o, "file")))); err == nil {
						origin, haveOrigin = b, true
					}
				case truthy(get(o, "moved_from")):
					if b, err := src.moved(str(get(o, "moved_from"))); err == nil {
						origin, haveOrigin = b, true
					}
				case truthy(get(o, "row")) && !w.Tree && !w.Unpack:
					if b, err := src.rowFile(str(get(o, "row")), e.Path, str(w.Source)); err == nil {
						origin, haveOrigin = b, true
					}
				}
				continue
			}
			for _, rel := range w.specList() {
				raw, err := os.ReadFile(filepath.Join(t.Patches, w.Recipe, rel))
				if err != nil {
					return nil, err
				}
				sp, err := mk.ReadSpec(raw)
				if err != nil {
					return nil, fmt.Errorf("%s %s: %w", w.Recipe, rel, err)
				}
				if sp.WhenTarget != "" && !platform.Has(sp.WhenTarget) {
					res.Skipped = append(res.Skipped, fmt.Sprintf("%s %s (no platform_data %s)", w.Recipe, rel, sp.WhenTarget))
					continue
				}
				attr := installAttrs(w.Install)
				isLate := sp.Kind == patch.KindLate || truthy(w.After)
				if !isLate {
					for _, ed := range sp.Edits {
						if ed.Kind == "op" && slices.Contains(lateOps, ed.Op) {
							isLate = true
							break
						}
					}
				}
				wCopy := w
				wCopy.Spec = rel
				if isLate {
					lateItems = append(lateItems, specItem{w: wCopy, spec: sp, attr: attr})
					continue
				}
				if !haveOrigin {
					origin, err = loadOrigin(wCopy)
					if err != nil {
						res.Skipped = append(res.Skipped, fmt.Sprintf("%s %s (%v)", w.Recipe, rel, err))
						dataChain = nil
						break
					}
					haveOrigin = true
					bases[e.Path] = work.SHA256(origin)
				}
				dataChain = append(dataChain, specItem{w: wCopy, spec: sp, attr: attr})
			}
		}

		// Compile data chain (bytes or doc) into pack entries.
		if len(dataChain) > 0 {
			allDoc := true
			for _, it := range dataChain {
				if !it.spec.IsDoc() {
					allDoc = false
					break
				}
			}
			if len(dataChain) == 1 || allDoc {
				cur := origin
				for _, it := range dataChain {
					var ents []byte
					if it.spec.Sign != nil && it.spec.Sign.EntitlementsFrom != nil {
						from := it.spec.Sign.EntitlementsFrom
						if ents, err = readFileRef(FileRef{Kind: from["kind"], Path: from["path"], Row: from["row"], Source: from["source"]}); err != nil {
							return nil, fmt.Errorf("%s %s entitlements: %w", it.w.Recipe, it.w.Spec, err)
						}
					}
					made, err := mk.FromSpec(ctx, it.w.Recipe, it.spec, cur, ents, it.attr)
					if err != nil {
						return nil, fmt.Errorf("%s %s: %w", it.w.Recipe, it.w.Spec, err)
					}
					ent, err := b.Add(ctx, made.Patch)
					if err != nil {
						return nil, fmt.Errorf("%s %s: %w", it.w.Recipe, it.w.Spec, err)
					}
					if ent.Kind == patch.KindDoc {
						res.Docs++
					} else {
						res.Bytes++
					}
					cur = made.Output
				}
			} else {
				var links []mk.Link
				for _, it := range dataChain {
					var ents []byte
					if it.spec.Sign != nil && it.spec.Sign.EntitlementsFrom != nil {
						from := it.spec.Sign.EntitlementsFrom
						if ents, err = readFileRef(FileRef{Kind: from["kind"], Path: from["path"], Row: from["row"], Source: from["source"]}); err != nil {
							return nil, fmt.Errorf("%s %s entitlements: %w", it.w.Recipe, it.w.Spec, err)
						}
					}
					links = append(links, mk.Link{Recipe: it.w.Recipe, Spec: it.spec, Entitlements: ents, Attr: it.attr})
				}
				results, err := mk.FromChain(ctx, origin, links)
				if err != nil {
					return nil, fmt.Errorf("%s chain: %w", e.Path, err)
				}
				for _, made := range results {
					if _, err := b.Add(ctx, made.Patch); err != nil {
						return nil, fmt.Errorf("%s chain: %w", e.Path, err)
					}
					res.Bytes++
				}
			}
		}

		// Record Format 2 late entries in the pack index as well.
		for _, it := range lateItems {
			if it.spec.Format == 2 && it.spec.Kind == patch.KindLate && it.spec.Late != nil {
				lp, err := mk.LateFromSpec(it.w.Recipe, it.spec, "", it.attr)
				if err != nil {
					return nil, fmt.Errorf("%s %s: %w", it.w.Recipe, it.w.Spec, err)
				}
				if _, err := b.Add(ctx, lp); err != nil {
					return nil, fmt.Errorf("%s %s: %w", it.w.Recipe, it.w.Spec, err)
				}
				res.Late++
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(c.Out), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.Out), ".hao-pack-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	sum, err := b.Write(tmp)
	if err != nil {
		tmp.Close()
		return nil, err
	}
	size, _ := tmp.Seek(0, io.SeekCurrent)
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), c.Out); err != nil {
		return nil, err
	}

	idx := b.Index()
	res.SHA256 = sum
	res.Size = size
	res.Patches = len(idx.Patches)
	for _, ent := range idx.Patches {
		res.CopiedBytes += ent.Copied
		res.InsertedBytes += ent.Inserted
	}

	plan, err := t.plan(ctx, c.Set, c.Target, build, PlanOptions{})
	if err == nil {
		walk := mk.Chain(idx, plan.Names(), bases)
		res.ChainProblems = walk.Problems
	}
	return res, nil
}
