package apple27

import (
	"context"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const utilities = "System/Installation/CDIS/Recovery Springboard.app/Contents/Resources/Utilities.plist"

type artFile struct {
	name, path string // in the tar, in the image
	size       int64
}

// artFiles are the icon and the licences of the installer bundle that the Recovery's installer button opens, by name.
func artFiles(root *os.Root) ([]artFile, error) {
	raw, err := root.ReadFile(utilities)
	if err != nil {
		return nil, err
	}
	var u struct {
		Buttons []map[string]any
	}
	if _, err := plist.Unmarshal(raw, &u); err != nil {
		return nil, err
	}
	var bundles []string
	for _, b := range u.Buttons {
		if is, _ := b["IsInstallAssistant"].(bool); is {
			p, _ := b["BundlePath"].(string)
			bundles = append(bundles, p)
		}
	}
	if len(bundles) != 1 || bundles[0] == "" {
		return nil, fmt.Errorf("%d installer buttons in %s, expected 1", len(bundles), utilities)
	}
	res := path.Join(strings.TrimLeft(bundles[0], "/"), "Contents/Resources")
	out := []artFile{{name: "InstallAssistant.icns"}, {name: "Assets.car"}}
	entries, err := fs.ReadDir(root.FS(), res)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		rtf := path.Join(e.Name(), "License.rtf")
		if _, err := root.Lstat(path.Join(res, rtf)); path.Ext(e.Name()) == ".lproj" && err == nil {
			out = append(out, artFile{name: rtf})
		}
	}
	for i, f := range out {
		p := path.Join(res, f.name)
		st, err := root.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("not a file in the installer bundle: %s: %w", p, errors.Join(err, fs.ErrInvalid))
		}
		out[i] = artFile{"Resources/" + f.name, p, st.Size()}
	}
	slices.SortFunc(out, func(a, b artFile) int { return strings.Compare(a.name, b.name) })
	return out, nil
}

// writeTar writes FILES as the tar Python's tarfile makes of them (root:wheel, 0644, time 0): the row pins those bytes.
// archive/tar fills the device fields of a plain file with zeros where Python leaves them empty, so the header is ours.
func writeTar(ctx context.Context, rep *work.Report, root *os.Root, files []artFile, p *part) error {
	for _, f := range files {
		h, err := tarHeader(f)
		if err != nil {
			return err
		}
		if _, err := p.Write(h); err != nil {
			return err
		}
		rep.Item(f.name)
		r, err := root.Open(f.path)
		if err != nil {
			return err
		}
		was := p.n
		err = p.fill(ctx, r, rep)
		r.Close()
		if err != nil {
			return err
		}
		if p.n-was != f.size {
			return fmt.Errorf("%s: %d bytes, expected %d", f.path, p.n-was, f.size)
		}
		if _, err := p.Write(make([]byte, -p.n&511)); err != nil {
			return err
		}
	}
	const record = 10240 // two empty blocks end a tar, and it is filled up to a whole record
	end := (p.n + 1024 + record - 1) / record * record
	_, err := p.Write(make([]byte, end-p.n))
	return err
}

func tarHeader(f artFile) ([]byte, error) {
	if len(f.name) > 100 || f.size >= 1<<33 || strings.ContainsFunc(f.name, func(r rune) bool { return r < ' ' || r > '~' }) {
		return nil, fmt.Errorf("%q does not fit a plain tar header", f.name)
	}
	h := make([]byte, 512)
	copy(h, f.name)
	copy(h[100:], "0000644\x000000000\x000000000\x00")
	copy(h[124:], fmt.Sprintf("%011o\x00%011o\x00", f.size, 0))
	copy(h[148:], "        0")
	copy(h[257:], "ustar\x0000root")
	copy(h[297:], "wheel")
	n := 0
	for _, b := range h {
		n += int(b)
	}
	copy(h[148:], fmt.Sprintf("%06o\x00 ", n))
	return h, nil
}

// intelKernel refuses anything but a thin Intel kernel with a UUID.
func intelKernel(r io.ReaderAt) error {
	m, err := macho.NewFile(r)
	if err != nil {
		return fmt.Errorf("not a thin Mach-O file: %w", err)
	}
	if m.Cpu != macho.CpuAmd64 {
		return fmt.Errorf("it is for %s, not Intel", m.Cpu)
	}
	for _, l := range m.Loads {
		if raw := l.Raw(); len(raw) >= 24 && m.ByteOrder.Uint32(raw) == 0x1b { // LC_UUID
			return nil
		}
	}
	return errors.New("it has no UUID")
}
