package tahoe

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// mapped is a layout rule's file: its place on the volume and where its bytes are in the private folder.
type mapped struct{ volume, to, from string }

// layoutFiles takes the files of Apple's zip that the layout names.
func (m *maker) layoutFiles(ctx context.Context) error {
	b, err := m.readMember(buildManifest)
	if err != nil {
		return err
	}
	var bm identities
	if _, err := plist.Unmarshal(b, &bm); err != nil {
		return fmt.Errorf("%s: %w", buildManifest, err)
	}
	m.named = map[rule][]string{}
	for _, r := range m.recipe.rules {
		names, err := m.fromZip(r, bm)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := m.takeOnce(ctx, name); err != nil {
				return err
			}
			m.named[r] = append(m.named[r], "zip/"+name)
		}
	}
	return m.takeOnce(ctx, buildManifest)
}

func (m *maker) takeOnce(ctx context.Context, name string) error {
	dst := m.path("zip", name)
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	if !filepath.IsLocal(name) {
		return fmt.Errorf("%q is not a path inside Apple's zip", name)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return m.take(ctx, name, dst)
}

// identities are the Macs in Apple's build manifest, with the file each has for a role.
type identities struct {
	List []struct {
		Manifest map[string]struct{ Info struct{ Path string } }
	} `plist:"BuildIdentities"`
}

// fromZip are the members the rule R names. "manifest:ROLE:PATTERN" is the file the build manifest names for ROLE.
func (m *maker) fromZip(r rule, bm identities) ([]string, error) {
	if pattern, ok := strings.CutPrefix(r.from, "zip/"); ok {
		match := glob(pattern)
		return slices.DeleteFunc(slices.Sorted(maps.Keys(m.members)), func(name string) bool { return !match(name) }), nil
	}
	spec, ok := strings.CutPrefix(r.from, "manifest:")
	if !ok {
		return nil, nil
	}
	i := strings.LastIndexByte(spec, ':')
	if i < 0 {
		return nil, fmt.Errorf("the layout says %q", r.from)
	}
	role, match := spec[:i], glob(spec[i+1:])
	found := map[string]bool{}
	for _, id := range bm.List {
		if p := id.Manifest[role].Info.Path; match(p) {
			found[p] = true
		}
	}
	if len(found) > 1 {
		return nil, missing([]string{fmt.Sprintf("one file for %s: there are %s", role, strings.Join(slices.Sorted(maps.Keys(found)), ", "))})
	}
	for p := range found {
		if name := "AssetData/boot/" + p; m.members[name] != nil {
			return []string{name}, nil
		}
	}
	return nil, nil
}

// resolve is the whole layout: every rule's files, in the layout's order.
func (m *maker) resolve(ctx context.Context) (out []mapped, lacks []string, err error) {
	for _, r := range m.recipe.rules {
		var from []string
		switch kind, rest, _ := strings.Cut(r.from, "/"); kind {
		case "tree", "out":
			if st, err := os.Lstat(m.path(kind, rest)); err == nil && st.Mode().IsRegular() {
				from = []string{r.from}
			}
		default:
			from = m.named[r]
		}
		folder := strings.HasSuffix(r.to, "/")
		if len(from) > 1 && !folder {
			sums := map[string]bool{}
			for _, f := range from {
				sum, err := work.HashFile(ctx, nil, m.path(f), nil)
				if err != nil {
					return nil, nil, err
				}
				sums[sum] = true
			}
			if len(sums) > 1 {
				from = nil // not one file but several
			} else {
				from = from[:1]
			}
		}
		if len(from) == 0 && slices.Contains(m.recipe.RequiredVolumes, r.volume) {
			lacks = append(lacks, r.volume+" "+r.to)
		}
		for _, f := range from {
			to := strings.TrimPrefix(r.to, "./")
			if folder {
				to += path.Base(f)
			}
			out = append(out, mapped{r.volume, to, f})
		}
	}
	return out, lacks, nil
}
