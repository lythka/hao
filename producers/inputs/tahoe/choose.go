package tahoe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// source is where a folder of the installed system comes from.
type source uint8

const (
	fromTahoe source = iota
	from27
	undecided // neither has Intel code for it as far as macOS 27 shows: Tahoe's files decide
)

// choice is the decision for one root, and why.
type choice struct {
	root string
	from source
	why  string
	has  map[string]bool // undecided: macOS 27's files there
}

const intel = 0x01000007

// machO says whether HEAD, a file's first bytes, is a program or library, and whether it has code for x86_64.
func machO(head []byte) (is, x86 bool, err error) {
	if len(head) < 8 {
		return false, false, nil
	}
	switch magic := binary.BigEndian.Uint32(head); magic {
	case 0xcafebabe, 0xcafebabf: // for several processors
		n, size := int(binary.BigEndian.Uint32(head[4:])), 20
		if magic == 0xcafebabf {
			size = 32
		}
		if n > 64 || len(head) < 8+n*size {
			return false, false, errors.New("its list of processors is not one hao knows")
		}
		for i := range n {
			x86 = x86 || binary.BigEndian.Uint32(head[8+i*size:]) == intel
		}
		return true, x86, nil
	case 0xcffaedfe, 0xcefaedfe:
		return true, binary.LittleEndian.Uint32(head[4:]) == intel, nil
	}
	return false, false, nil
}

// readMachO is machO of the file NAME. One that this user may not read counts as no program.
func readMachO(fsys fs.FS, name string) (is, x86 bool, err error) {
	f, err := fsys.Open(name)
	if errors.Is(err, fs.ErrPermission) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, false, err
	}
	is, x86, err = machO(head[:n])
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return is, x86, err
}

// walk gives FN every file and link under ROOT (itself, when it is one).
func walk(ctx context.Context, fsys fs.FS, root string, fn func(name string, d fs.DirEntry) error) error {
	return fs.WalkDir(fsys, root, func(name string, d fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case errors.Is(err, fs.ErrPermission):
			return nil
		case err != nil:
			return err
		case d.IsDir():
			return nil
		}
		return fn(name, d)
	})
}

// choose decides each root of the recipe: hao takes one from Tahoe only where macOS 27 has no Intel code for it, on the disk
// (TARGET) or in Rosetta's cache (IMAGES), or where the recipe says so.
func (r *recipe) choose(ctx context.Context, target fs.FS, images []string) ([]choice, error) {
	var out []choice
	for _, root := range r.SystemRoots {
		c := choice{root: root, has: map[string]bool{}}
		if slices.Contains(r.KeepRoots, root) {
			if c.why = r.PairedRoots[root]; c.why == "" {
				c.why = "the recipe names it"
			}
			out = append(out, c)
			continue
		}
		if _, err := fs.Lstat(target, root); errors.Is(err, fs.ErrNotExist) {
			c.why = "macOS 27 lacks it"
			out = append(out, c)
			continue
		} else if err != nil {
			return nil, err
		}
		programs, without := 0, 0
		err := walk(ctx, target, root, func(name string, d fs.DirEntry) error {
			c.has[name] = true
			if !d.Type().IsRegular() {
				return nil
			}
			is, x86, err := readMachO(target, name)
			if is {
				programs++
				if !x86 {
					without++
				}
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		inCache := slices.ContainsFunc(images, func(i string) bool { return strings.HasPrefix(i, root+"/") })
		switch {
		case without > 0:
			c.why = fmt.Sprintf("macOS 27 has %d of %d binaries without x86_64", without, programs)
		case programs > 0:
			c.from, c.why = from27, "macOS 27 has x86_64 code on disk"
		case inCache:
			c.from, c.why = from27, "macOS 27 has x86_64 code in its shared cache"
		default:
			c.from = undecided
		}
		out = append(out, c)
	}
	return out, nil
}

// settle decides an undecided root by Tahoe's own files in TREE.
func (c *choice) settle(ctx context.Context, tree fs.FS) error {
	if c.from != undecided {
		return nil
	}
	if _, err := fs.Stat(tree, c.root); errors.Is(err, fs.ErrNotExist) {
		c.from = fromTahoe // not there: it is reported as missing
		return nil
	}
	code := false
	var lacking []string
	err := walk(ctx, tree, c.root, func(name string, d fs.DirEntry) error {
		if d.Type()&fs.ModeSymlink != 0 {
			if st, err := fs.Stat(tree, name); err == nil && st.IsDir() {
				return nil
			}
		} else if _, x86, err := readMachO(tree, name); err != nil {
			return err
		} else if x86 {
			code = true
		}
		if !c.has[name] {
			lacking = append(lacking, path.Base(name))
		}
		return nil
	})
	if err != nil {
		return err
	}
	switch {
	case code:
		c.from, c.why = fromTahoe, "macOS 27 has no x86_64 code on disk or in its cache"
	case len(lacking) > 0:
		c.from = fromTahoe
		c.why = fmt.Sprintf("macOS 27 lacks %d of its files, such as %s", len(lacking), strings.Join(lacking[:min(3, len(lacking))], ", "))
	default:
		c.from, c.why = from27, "macOS 27 has every file of it, and it has no binaries"
	}
	return nil
}

// cacheImages are the paths, without the leading slash, of the libraries in the x86_64 shared cache F. They are listed in the
// cache's main file.
func cacheImages(f io.ReaderAt) ([]string, error) {
	const modern, old = 448, 0x18 // where the header has the list's place and length
	head := make([]byte, 512)
	if _, err := f.ReadAt(head, 0); err != nil && err != io.EOF {
		return nil, err
	}
	if !bytes.HasPrefix(head, []byte("dyld_v1")) || !bytes.Contains(head[:16], []byte("x86_64")) {
		return nil, errors.New("it is not an x86_64 shared cache")
	}
	at := func(i int) (off, n uint32) {
		return binary.LittleEndian.Uint32(head[i:]), binary.LittleEndian.Uint32(head[i+4:])
	}
	off, n := at(modern)
	if off == 0 || n == 0 {
		off, n = at(old)
	}
	if n > 1<<16 {
		return nil, fmt.Errorf("%d libraries are more than a shared cache has", n)
	}
	table := make([]byte, int(n)*32)
	if _, err := f.ReadAt(table, int64(off)); err != nil {
		return nil, fmt.Errorf("its list of libraries: %w", err)
	}
	var out []string
	for i := range int(n) {
		name := make([]byte, 1024)
		k, err := f.ReadAt(name, int64(binary.LittleEndian.Uint32(table[i*32+24:])))
		if err != nil && err != io.EOF {
			return nil, err
		}
		text, _, ended := bytes.Cut(name[:k], []byte{0})
		if !ended || !bytes.HasPrefix(text, []byte("/")) {
			return nil, fmt.Errorf("library %d has no path", i)
		}
		out = append(out, strings.TrimLeft(string(text), "/"))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// rosettaCache is the x86_64 shared cache in macOS 27's Rosetta image.
const rosettaCache = "System/Library/dyld/dyld_shared_cache_x86_64"

func rosettaImages(root *os.Root) ([]string, error) {
	f, err := root.Open(rosettaCache)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return cacheImages(f)
}
