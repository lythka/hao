package cryptex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/work"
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

const prefix = "dyld_shared_cache_x86_64"

type cacheSpec struct {
	UUID  string `json:"cache_uuid"`
	Files map[string]string
}
type entry struct {
	SHA256 string   `json:"sha256"`
	Mode   string   `json:"mode"`
	Owner  string   `json:"owner"`
	Flags  []string `json:"flags"`
}

// CacheManifest checks the sealed view's complete Intel cache family and records its installed metadata.
func CacheManifest(ctx context.Context, dir *os.Root, spec []byte) ([]byte, error) {
	var want cacheSpec
	if err := json.Unmarshal(spec, &want); err != nil {
		return nil, err
	}
	if _, ok := want.Files[prefix]; !ok {
		return nil, errors.New("no main cache pin")
	}
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, prefix) })
	slices.Sort(names)
	if !slices.Equal(names, slices.Sorted(maps.Keys(want.Files))) {
		return nil, errors.New("cache family file list differs")
	}
	type checked struct {
		name string
		sum  string
		ent  entry
	}
	results := make([]checked, len(names))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
	for i, n := range names {
		g.Go(func() error {
			f, err := openPlainFile(dir, n)
			if err != nil {
				return err
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil {
				return err
			}
			if n == prefix {
				var b [104]byte
				_, err = io.ReadFull(f, b[:])
				if err == nil && (!strings.HasPrefix(string(b[:]), "dyld_v1") || !strings.EqualFold(fmt.Sprintf("%x-%x-%x-%x-%x", b[88:92], b[92:94], b[94:96], b[96:98], b[98:104]), want.UUID)) {
					err = errors.New("cache family UUID differs")
				}
				if err != nil {
					return err
				}
			}
			sum, err := work.HashAt(gctx, f, 0, st.Size(), nil)
			if err != nil {
				return err
			}
			stat := st.Sys().(*syscall.Stat_t)
			flags := []string{}
			for bit, label := range map[uint32]string{0x80000: "restricted", 0x20000: "schg", 0x100000: "sunlnk", 2: "uchg", 0x8000: "hidden", 1: "nodump"} {
				if stat.Flags&bit != 0 {
					flags = append(flags, label)
				}
			}
			slices.Sort(flags)
			results[i] = checked{
				name: n,
				sum:  sum,
				ent:  entry{sum, fmt.Sprintf("%04o", stat.Mode&07777), fmt.Sprintf("%d:%d", stat.Uid, stat.Gid), flags},
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	byName := make(map[string]string, len(results))
	files := make(map[string]entry, len(results))
	for _, r := range results {
		byName[r.name] = r.sum
		files["System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/"+r.name] = r.ent
	}
	for _, n := range names {
		if wantSum := want.Files[n]; wantSum != "" && byName[n] != wantSum {
			return nil, fmt.Errorf("installed digest differs for %s", n)
		}
	}
	list := pyjson.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		e := files[name]
		list.Set(name, pyjson.New().Set("sha256", e.SHA256).Set("mode", e.Mode).Set("owner", e.Owner).Set("flags", e.Flags))
	}
	// as rebuild.py writes its record: keys in order, two spaces, a last line end
	record := pyjson.New().Set("format", 1).Set("recipe", "golden-gate-shared-cache-install").Set("pack", "base").Set("files", list).Set("dirs", pyjson.New())
	return append(pyjson.Dumps(record, 2, true), '\n'), nil
}
