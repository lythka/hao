package tahoe

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// Where Apple's zip has what.
const (
	assets        = "com_apple_MobileAsset_MacSoftwareUpdate"
	payload       = "AssetData/payloadv2/"
	buildManifest = "AssetData/boot/BuildManifest.plist"
)

var (
	pieceName   = regexp.MustCompile(`^` + payload + `payload\.\d{3}$`)
	cryptexName = regexp.MustCompile(`^` + payload + `image_patches/cryptex-system-[^/]+$`)
)

// unpack takes everything that is needed out of Apple's image. What only reads it comes first, so that the image can go
// while the slow part, the cryptexes, still runs.
func (m *maker) unpack(ctx context.Context) error {
	image, temporary, err := m.open(ctx)
	if err != nil {
		return err
	}
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return m.kdkBuild(ctx) })
	err = m.mounted(ctx, image, func(root *os.Root) error { return m.read(ctx, g, root) })
	if err == nil {
		m.rep.Log(work.Info, "Apple's image is read")
		if temporary {
			err = os.Remove(image)
		}
	}
	if err != nil {
		g.Go(func() error { return err }) // ends the others
	}
	if err := g.Wait(); err != nil {
		return err
	}
	return m.caches.complete(m.recipe)
}

// read reads Apple's zip in the mounted ROOT to the end. Work that goes on without it runs in LATER.
func (m *maker) read(ctx context.Context, later *errgroup.Group, root *os.Root) error {
	names, err := fs.Glob(root.FS(), assets+"/*.zip")
	if err != nil || len(names) != 1 {
		return errors.Join(err, fmt.Errorf("expected one zip of Apple's, found %d", len(names)))
	}
	f, err := root.Open(names[0])
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	z, err := zip.NewReader(f, st.Size())
	if err != nil {
		return err
	}
	m.members = map[string]*zip.File{}
	for _, f := range z.File {
		m.members[f.Name] = f
	}

	base := payload + "basesystem_patches/" + m.recipe.Arch + "BaseSystem.dmg"
	var pieces, cryptexes []string
	for _, name := range slices.Sorted(maps.Keys(m.members)) {
		switch {
		case pieceName.MatchString(name):
			pieces = append(pieces, name)
		case !cryptexName.MatchString(name):
		case strings.HasSuffix(name, "-"+m.recipe.Arch): // first: a cache is taken from the first cryptex that has it
			cryptexes = slices.Insert(cryptexes, 0, name)
		default:
			cryptexes = append(cryptexes, name)
		}
	}
	var lacks []string
	for _, name := range []string{payload + "links.txt", payload + "fixup.manifest", buildManifest, base} {
		if m.members[name] == nil {
			lacks = append(lacks, name)
		}
	}
	if len(pieces) == 0 || len(cryptexes) == 0 || lacks != nil {
		return missing(append(lacks, fmt.Sprintf("%d pieces of the system, %d system images", len(pieces), len(cryptexes))))
	}
	var total int64
	for _, name := range slices.Concat(pieces, cryptexes, []string{base}) {
		total += int64(m.members[name].UncompressedSize64)
	}
	m.rep.Phase("unpacking", total)
	m.rep.Item("")

	text, err := m.readMember(payload + "links.txt")
	if err != nil {
		return err
	}
	m.links = readLinks(string(text))
	var roots []string
	for _, c := range m.choices {
		if c.from != from27 {
			roots = append(roots, c.root)
		}
	}
	m.need = m.recipe.needed(roots, m.links)
	if err := os.WriteFile(m.path(neededFile), []byte(strings.Join(slices.Sorted(maps.Keys(m.need)), "\n")+"\n"), 0o644); err != nil {
		return err
	}

	now, nowCtx := errgroup.WithContext(ctx)
	before := make(chan struct{})
	close(before)
	for _, name := range cryptexes {
		wait, done := before, make(chan struct{})
		before = done
		patch := m.path(path.Base(name))
		now.Go(func() error {
			if err := m.take(nowCtx, name, patch); err != nil {
				return err
			}
			later.Go(func() error { return m.cryptex(ctx, later, patch, m.weight(name), wait, done) })
			return nil
		})
	}
	now.Go(func() error {
		patch := m.path("basesystem")
		if err := m.take(nowCtx, base, patch); err != nil {
			return err
		}
		later.Go(func() error { return m.baseSystem(ctx, patch, m.weight(base)) })
		return nil
	})
	now.Go(func() error { return m.system(nowCtx, pieces) })
	now.Go(func() error { return m.list(nowCtx) })
	now.Go(func() error { return m.layoutFiles(nowCtx) })
	return now.Wait()
}

// neededFile lists what is needed, for aa.
const neededFile = "needed.txt"

func (m *maker) weight(member string) int64 { return int64(m.members[member].UncompressedSize64) }

func (m *maker) readMember(name string) ([]byte, error) {
	r, err := m.members[name].Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// take copies the member NAME to the new file DST.
func (m *maker) take(ctx context.Context, name, dst string) error {
	r, err := m.members[name].Open()
	if err != nil {
		return err
	}
	defer r.Close()
	return writeFile(ctx, dst, r)
}

// system unpacks what is needed of Tahoe's System. Each of Apple's PIECES is a compressed stream of its own (pbzx: a header
// of 12 bytes, then blocks). The first one and the others without their headers are one stream, which aa decodes on every
// processor at once.
func (m *maker) system(ctx context.Context, pieces []string) error {
	// Owners and flags can only be set by root: they are in Apple's list, and go from there into the manifests.
	cmd := apple27.Command(ctx, "/usr/bin/aa", "extract", "-include-path-list", m.path(neededFile),
		"-exclude-field", "uid,gid,flg", "-d", m.path("tree"))
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	fed := m.feed(ctx, in, pieces)
	in.Close()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("aa: %w: %s", errors.Join(err, fed), bytes.TrimSpace(said.Bytes()))
	}
	if fed != nil {
		return fed
	}
	m.rep.Log(work.Info, "Tahoe's system files are unpacked")
	return m.join(ctx)
}

func (m *maker) feed(ctx context.Context, aa io.Writer, pieces []string) error {
	var first []byte
	for _, name := range pieces {
		r, err := m.members[name].Open()
		if err != nil {
			return err
		}
		head := make([]byte, 12)
		_, err = io.ReadFull(r, head)
		switch {
		case err != nil:
		case !bytes.HasPrefix(head, []byte("pbzx")) || first != nil && !bytes.Equal(head, first):
			err = errors.New("it is not compressed the way hao knows")
		case first == nil:
			first = head
			_, err = aa.Write(head)
		}
		if err == nil {
			m.rep.Add(int64(len(head)))
			_, err = work.Copy(ctx, aa, r, m.rep.Add)
		}
		r.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// join makes the unpacked tree readable and gives it the other names of its files, which the archive leaves out.
func (m *maker) join(ctx context.Context) error {
	tree := m.path("tree")
	if err := readable(tree); err != nil {
		return err
	}
	for _, l := range m.links {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if !m.need.has(l.alias) || !m.need.has(l.master) {
			continue
		}
		if !filepath.IsLocal(l.alias) || !filepath.IsLocal(l.master) {
			return fmt.Errorf("%q and %q are not paths inside macOS", l.master, l.alias)
		}
		from, to := filepath.Join(tree, l.master), filepath.Join(tree, l.alias)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Link(from, to); err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// list reads Apple's list of owners, modes, flags and attributes.
func (m *maker) list(ctx context.Context) error {
	r, err := m.members[payload+"fixup.manifest"].Open()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := apple27.Command(ctx, "/usr/bin/aa", "convert", "-a", "raw", "-include-path-list", m.path(neededFile))
	var said bytes.Buffer
	cmd.Stdin, cmd.Stderr = r, &said
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.apple, err = readList(out, m.need, m.links)
	if err != nil {
		_, _ = io.Copy(io.Discard, out) // let the program end
		err = fmt.Errorf("Apple's list of files: %w", err)
	}
	if e := cmd.Wait(); e != nil {
		err = errors.Join(err, fmt.Errorf("aa: %w: %s", e, bytes.TrimSpace(said.Bytes())))
	}
	return err
}
