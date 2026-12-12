package tahoe

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao/core/producer"
)

func openPlainFile(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}

func readAllBounded(f *os.File, limit int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("%s is no file of a size hao reads", f.Name())
	}
	data := make([]byte, st.Size())
	n, err := f.ReadAt(data, 0)
	if int64(n) == st.Size() {
		err = nil
	}
	return data[:n], err
}

// PlanInstall validates a read-only Tahoe donor artifact's manifest.json for ROLE and returns
// a deterministic, sorted TahoeInstallPlan without touching any mounted target root.
func PlanInstall(art *os.Root, role string) (*producer.TahoeInstallPlan, error) {
	f, err := openPlainFile(art, "manifest.json")
	if err != nil {
		return nil, err
	}
	data, err := readAllBounded(f, 1<<30)
	f.Close()
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: its manifest cannot be read: %w", art.Name(), err)
	}
	var rows []*record
	for _, r := range m.Entries {
		if r.Role == role {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("artifact has no requested donor role: " + role)
	}
	if m.Policy != "" && m.Policy != "replace-maximal-declared-roots" {
		return nil, errors.New("unsupported donor replacement policy")
	}
	if role == "driverkit-cache" {
		for _, family := range m.DriverKit {
			if !slices.ContainsFunc(rows, func(r *record) bool { return r.Path == family }) {
				return nil, errors.New("required DriverKit family missing: " + family)
			}
		}
	}
	for _, r := range rows {
		clean := path.Clean(r.Path)
		if r.Path == "" || strings.HasPrefix(r.Path, "/") || clean == "." || slices.Contains(strings.Split(r.Path, "/"), "..") {
			return nil, errors.New("expected relative donor path: " + r.Path)
		}
		r.Path = clean
	}
	depth := func(p string) int { return strings.Count(p, "/") + 1 }
	slices.SortStableFunc(rows, func(x, y *record) int {
		if d := depth(x.Path) - depth(y.Path); d != 0 {
			return d
		}
		return strings.Compare(x.Path, y.Path)
	})
	declared := map[string]bool{}
	for _, r := range rows {
		declared[r.Path] = true
	}
	var replaceRoots []string
	for _, r := range rows {
		below := false
		for p := path.Dir(r.Path); p != "."; p = path.Dir(p) {
			below = below || declared[p]
		}
		if !below {
			replaceRoots = append(replaceRoots, r.Path)
		}
	}
	entries := make([]producer.TahoeInstallEntry, 0, len(rows))
	for _, r := range rows {
		mode, err := strconv.ParseUint(r.Mode, 8, 32)
		if err != nil {
			return nil, fmt.Errorf("/%s: mode %q", r.Path, r.Mode)
		}
		flags, err := strconv.ParseUint(r.Flags, 16, 32)
		if err != nil {
			return nil, fmt.Errorf("/%s: flags %q", r.Path, r.Flags)
		}
		var xattrs map[string][]byte
		if len(r.Xattrs) > 0 {
			xattrs = make(map[string][]byte, len(r.Xattrs))
			for _, name := range slices.Sorted(maps.Keys(r.Xattrs)) {
				val, err := hex.DecodeString(r.Xattrs[name])
				if err != nil {
					return nil, fmt.Errorf("/%s: attribute %s is no hexadecimal", r.Path, name)
				}
				xattrs[name] = val
			}
		}
		entries = append(entries, producer.TahoeInstallEntry{
			Path:       r.Path,
			Kind:       r.Kind,
			LinkTarget: r.LinkTarget,
			SHA256:     r.SHA256,
			UID:        r.UID,
			GID:        r.GID,
			Mode:       uint32(mode),
			Flags:      uint32(flags),
			MtimeNS:    r.MtimeNS,
			Xattrs:     xattrs,
		})
	}
	return &producer.TahoeInstallPlan{
		Role:         role,
		ReplaceRoots: replaceRoots,
		Entries:      entries,
	}, nil
}
