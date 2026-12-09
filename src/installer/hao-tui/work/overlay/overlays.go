package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// OverlayOptions configures ApplyOverlays.
type OverlayOptions struct {
	Attr *Attributes
	Tool func(ctx context.Context, argv ...string) error
}

// ApplyOverlays installs raw overlay folders (each OVERLAY/manifest.json + OVERLAY/files/<path>, the format
// tools/hao/src/livepatch.py reads) onto the single system tree TARGET, in installer mode. Everything that can be
// checked is checked before the first change: every manifest, path, attribute, duplicate and file sha256.
func ApplyOverlays(ctx context.Context, dirs []string, target string, opts *OverlayOptions) (*Record, error) {
	if len(dirs) == 0 {
		return &Record{Recipe: "overlays"}, nil
	}
	step, roots, err := readOverlays(dirs)
	defer func() {
		for _, v := range roots {
			v.leave()
			_ = v.Root.Close()
		}
	}()
	if err != nil {
		return nil, err
	}
	targetRoot, err := os.OpenRoot(target)
	if err != nil {
		return nil, err
	}
	defer targetRoot.Close()
	in := Installer{
		Plan:    &Plan{Steps: []Step{step}, byName: map[string]*Step{step.Name: &step}},
		Volumes: map[string]*Volume{System: {Root: targetRoot, Path: target}},
	}
	if opts != nil {
		in.Attr, in.Tool = opts.Attr, opts.Tool
	}
	return in.Install(ctx, nil, step.Name)
}

func readOverlays(dirs []string) (Step, []*Volume, error) {
	s := Step{Name: "overlays", Mode: "overlay", dirs: map[string]*Dir{}, strictLinks: true}
	var opened []*Volume
	seenFiles := map[string]string{} // path -> pack name
	seenLinks := map[string]bool{}
	dirMap := map[string]Dir{}

	for _, dir := range dirs {
		o, err := readManifest(filepath.Join(dir, "manifest.json"))
		if err != nil {
			return s, opened, fmt.Errorf("%s: %w", dir, err)
		}
		pack, err := text(o, "pack")
		if err != nil || pack == "" {
			return s, opened, fmt.Errorf("%s: manifest has no pack name", dir)
		}
		phase, err := text(o, "phase")
		if err != nil || (phase != "installer" && phase != "live-capable") {
			return s, opened, fmt.Errorf("%s: not an overlay manifest (format 1, phase, files)", dir)
		}
		filesObj, ok := o.Get("files").(*pyjson.Object)
		if !ok {
			return s, opened, fmt.Errorf("%s: not an overlay manifest (format 1, phase, files)", dir)
		}
		switch rawDirs := o.Get("dirs").(type) {
		case nil:
		case *pyjson.Object:
			for _, key := range sortedKeys(rawDirs) {
				meta, ok := rawDirs.Get(key).(*pyjson.Object)
				if !ok {
					return s, opened, fmt.Errorf("%s: the folder %s is not an object", dir, key)
				}
				if err := CheckPath(key); err != nil {
					return s, opened, err
				}
				m, err := parseMeta(meta)
				if err != nil {
					return s, opened, fmt.Errorf("%s: the folder %s: %w", dir, key, err)
				}
				if m.Compress {
					return s, opened, fmt.Errorf("%s: the folder %s: a folder is not stored compressed", dir, key)
				}
				if _, had := dirMap[key]; !had { // livepatch.py: first overlay wins for a dir entry
					dirMap[key] = Dir{Path: key, Volume: System, Meta: m}
				}
			}
		default:
			return s, opened, fmt.Errorf("%s: dirs is not an object", dir)
		}

		var srcVol *Volume
		if filesObj.Len() > 0 {
			filesRoot, err := os.OpenRoot(filepath.Join(dir, "files"))
			if err != nil {
				return s, opened, fmt.Errorf("%s: files folder cannot be opened: %w", dir, err)
			}
			srcVol = &Volume{Root: filesRoot, Path: filepath.Join(dir, "files")}
			opened = append(opened, srcVol)
		}
		for _, key := range sortedKeys(filesObj) {
			meta, ok := filesObj.Get(key).(*pyjson.Object)
			if !ok {
				return s, opened, fmt.Errorf("%s: %s is not an object", dir, key)
			}
			if err := CheckPath(key); err != nil {
				return s, opened, err
			}
			if prev, dup := seenFiles[key]; dup {
				return s, opened, fmt.Errorf("%s is in packs %s and %s", key, prev, pack)
			}
			seenFiles[key] = pack
			sha, _ := text(meta, "sha256")
			if !hashText.MatchString(sha) {
				return s, opened, fmt.Errorf("%s: %s has no sha256", dir, key)
			}
			m, err := parseMeta(meta)
			if err != nil {
				return s, opened, fmt.Errorf("%s: %s: %w", dir, key, err)
			}
			s.Files = append(s.Files, File{Path: key, Volume: System, SHA256: sha, Meta: m, from: srcVol})
		}

		switch rawLinks := o.Get("links").(type) {
		case nil:
		case *pyjson.Object:
			for _, key := range sortedKeys(rawLinks) {
				meta, ok := rawLinks.Get(key).(*pyjson.Object)
				if !ok {
					return s, opened, fmt.Errorf("%s: the link %s is not an object", dir, key)
				}
				if err := CheckPath(key); err != nil {
					return s, opened, err
				}
				target, err := text(meta, "target")
				if err != nil || target == "" || len(target) > 1023 {
					return s, opened, fmt.Errorf("%s: the link %s points nowhere", dir, key)
				}
				m, err := parseMeta(meta)
				if err != nil {
					return s, opened, fmt.Errorf("%s: the link %s: %w", dir, key, err)
				}
				seenLinks[key] = true
				s.Links = append(s.Links, Link{Path: key, Volume: System, Target: target, Meta: m})
			}
		default:
			return s, opened, fmt.Errorf("%s: links is not an object", dir)
		}
	}

	for _, d := range dirMap {
		if _, isFile := seenFiles[d.Path]; isFile {
			return s, opened, fmt.Errorf("%s is in overlays as a file and as a folder", d.Path)
		}
		if seenLinks[d.Path] {
			return s, opened, fmt.Errorf("%s is in overlays as a link and as a folder", d.Path)
		}
		s.Dirs = append(s.Dirs, d)
	}
	for path := range seenLinks {
		if _, isFile := seenFiles[path]; isFile {
			return s, opened, fmt.Errorf("%s is in overlays as a file and as a link", path)
		}
	}
	slices.SortFunc(s.Dirs, func(a, b Dir) int { return strings.Compare(a.Path, b.Path) })
	for i := range s.Dirs {
		s.dirs[s.Dirs[i].Path] = &s.Dirs[i]
	}
	return s, opened, nil
}

func readManifest(name string) (*pyjson.Object, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|unixNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := vol.ReadAll(f, maxPlan)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errors.New("manifest is not UTF-8 text")
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("manifest is not JSON: %w", err)
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, errors.New("manifest is not an object")
	}
	if n, _ := o.Get("format").(json.Number); n.String() != "1" {
		return nil, errors.New("not an overlay manifest (format 1, phase, files)")
	}
	return o, nil
}

func sortedKeys(o *pyjson.Object) []string {
	keys := o.Keys()
	slices.Sort(keys)
	return keys
}
