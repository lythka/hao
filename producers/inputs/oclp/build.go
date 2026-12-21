package oclp

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// repair is the program of OpenCore Legacy Patcher's source that the row carries beside PatcherSupportPkg's files.
const repair = "payloads/Tools/RSRRepair"

// profile is the hardware map: which of PatcherSupportPkg's files a Mac gets and where they go.
type profile struct {
	text         []byte          // as the row holds it
	SourceCommit string          `json:"source_commit"`
	Image        string          `json:"psp_sha256"`
	Policy       json.RawMessage `json:"donor_policy"`
	Entries      []struct {
		Operation    string   `json:"operation"`
		Path         string   `json:"support_package_relative_path"`
		ExcludePaths []string `json:"exclude_paths"`
	} `json:"entries"`
}

func readProfile(file string) (*profile, error) {
	p := &profile{}
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, p)
	}
	if err == nil {
		p.text, err = pythonJSON(raw)
	}
	if err != nil {
		return nil, fmt.Errorf("the hardware map %s: %w", file, err)
	}
	for _, rel := range p.selected() {
		if !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("the hardware map %s names %q, which is not a path inside PatcherSupportPkg", file, rel)
		}
	}
	for _, e := range p.Entries {
		for _, ex := range e.ExcludePaths {
			if !filepath.IsLocal(ex) {
				return nil, fmt.Errorf("the hardware map %s exclude_paths names %q, which is not a local relative path", file, ex)
			}
		}
	}
	return p, nil
}

func (p *profile) excludes() map[string][]string {
	out := map[string][]string{}
	for _, e := range p.Entries {
		if e.Path != "" && len(e.ExcludePaths) > 0 {
			out[e.Path] = append(out[e.Path], e.ExcludePaths...)
		}
	}
	for k, list := range out {
		slices.Sort(list)
		out[k] = slices.Compact(list)
	}
	return out
}

// selected are the files and folders of PatcherSupportPkg the map names, each once, in the order they are copied.
func (p *profile) selected() []string {
	var out []string
	for _, e := range p.Entries {
		if e.Path == "" && e.Operation == "Remove System Volume" {
			continue
		}
		out = append(out, e.Path)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// open checks the two inputs and begins the row with the repair program. Nothing is made before PatcherSupportPkg's
// image is known to be the one the map was written for.
func (m *maker) open(ctx context.Context) error {
	const image, source = "PatcherSupportPkg's image", "OpenCore Legacy Patcher's source"
	var total int64
	for _, in := range [][2]string{{image, m.Image}, {source, m.Source}} {
		st, err := os.Stat(in[1])
		if err != nil || !st.Mode().IsRegular() {
			return unusable(in[0], "it could not be opened", errors.Join(err, fmt.Errorf("%s is not a file", in[1])))
		}
		total += st.Size()
	}
	m.rep.Phase("opening", total)
	m.rep.Item(filepath.Base(m.Image))
	sum, err := work.HashFile(ctx, nil, m.Image, m.rep.Add)
	if err != nil {
		return unusable(image, "it could not be read", err)
	}
	for _, want := range []string{m.ImagePin.SHA256, m.profile.Image} {
		if sum != want {
			return unusable(image, "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", m.Image, sum, want))
		}
	}
	m.inputs["psp_archive"] = map[string]string{"path": resolved(m.Image), "sha256": sum}

	for _, d := range []string{m.out, filepath.Join(m.out, "payload")} {
		if err := mkdir(d); err != nil {
			return err
		}
	}
	m.rep.Item(filepath.Base(m.Source))
	sum, got, err := m.takeRepair(ctx, filepath.Join(m.out, "payload", filepath.Base(repair)))
	if err != nil {
		return unusable(source, "it could not be read", err)
	}
	if sum != m.SourcePin.SHA256 {
		return unusable(source, "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", m.Source, sum, m.SourcePin.SHA256))
	}
	m.inputs["rsr_repair"] = map[string]string{"path": resolved(m.Source) + ":" + repair, "sha256": got}
	return nil
}

// takeRepair writes the repair program out of the source archive to DST, with the mode and time the archive gives it. SUM
// is the whole archive's sha256, read in the same pass, and GOT the program's.
func (m *maker) takeRepair(ctx context.Context, dst string) (sum, got string, err error) {
	f, err := os.Open(m.Source)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	whole := sha256.New()
	all := io.TeeReader(work.Reader(ctx, f, m.rep.Add), whole)
	found := false
	for r := tar.NewReader(all); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", err
		}
		if h.Name != repair {
			continue
		}
		if found || h.Typeflag != tar.TypeReg {
			return "", "", fmt.Errorf("%s: %s is not one plain file", m.Source, repair)
		}
		found = true
		// what Python's tarfile gives a file with its "data" filter: nobody else may write it, no set-id bits
		mode := fs.FileMode(h.Mode) & 0o755
		if mode&0o100 == 0 {
			mode &^= 0o111
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", "", err
		}
		got, _, err = work.CopyHash(ctx, out, r, nil)
		if err := errors.Join(err, out.Chmod(mode|0o600), out.Close(), os.Chtimes(dst, h.ModTime, h.ModTime)); err != nil {
			return "", "", err
		}
	}
	if _, err := io.Copy(io.Discard, all); err != nil { // the archive's padding belongs to its sha256
		return "", "", err
	}
	if !found {
		return "", "", fmt.Errorf("%s has no %s", m.Source, repair)
	}
	return hex.EncodeToString(whole.Sum(nil)), got, nil
}

// copy takes the files the map names out of PatcherSupportPkg's image, then adds the map and the program that installs them.
func (m *maker) copy(ctx context.Context) error {
	opened := false
	err := m.mounted(ctx, m.rep, m.dir, m.Image, func(root *os.Root) error { opened = true; return m.take(ctx, root.Name()) },
		"-owners", "on", "-passphrase", passphrase)
	if err != nil && !opened && ctx.Err() == nil {
		return &work.Stop{What: "PatcherSupportPkg's image could not be opened", Why: strings.TrimSpace(fmt.Sprint(errors.Unwrap(err))), Left: "nothing was put in place",
			Do: []string{"Eject the image if another program has it open, and start again."}, Err: err}
	}
	if err != nil {
		return err
	}
	return m.tools()
}

// take copies the selected files from PatcherSupportPkg at ROOT with ditto, which keeps what the installed system needs of
// them: modes, links, extended attributes.
func (m *maker) take(ctx context.Context, root string) error {
	_, err := os.Lstat(filepath.Join(root, ".signed"))
	m.signed = err == nil
	m.inputs["expanded_psp_root"] = resolved(root)
	selected := m.profile.selected()
	sizes := make([]int64, len(selected))
	var total int64
	var missing []string
	for i, rel := range selected {
		if _, err := os.Lstat(filepath.Join(root, rel)); err != nil {
			missing = append(missing, rel)
			continue
		}
		if sizes[i], err = size(filepath.Join(root, rel)); err != nil {
			return err
		}
		total += sizes[i]
	}
	if missing != nil {
		return &work.Stop{What: "PatcherSupportPkg lacks something hao needs", Why: strings.Join(missing, "; "), Left: "nothing was put in place",
			Do: []string{"Send a report: this release of hao and this PatcherSupportPkg do not go together."}}
	}
	excludes := m.profile.excludes()
	m.rep.Phase("copying", total)
	for i, rel := range selected {
		m.rep.Item(rel)
		dst := filepath.Join(m.out, "payload", rel)
		if err := mkdirs(m.out, filepath.Dir(filepath.Join("payload", rel))); err != nil {
			return err
		}
		if out, err := apple27.Command(ctx, "/usr/bin/ditto", filepath.Join(root, rel), dst).CombinedOutput(); err != nil {
			return fmt.Errorf("ditto %s: %w: %s", rel, err, out)
		}
		for _, ex := range excludes[rel] {
			if err := os.RemoveAll(filepath.Join(dst, filepath.FromSlash(ex))); err != nil {
				return fmt.Errorf("exclude %s/%s: %w", rel, ex, err)
			}
		}
		m.rep.Add(sizes[i]) // they are on the disk now
	}
	return nil
}

// tools adds the map as the row pins it, and the program that installs the row with nothing but the row.
func (m *maker) tools() error {
	if err := work.WriteNew(filepath.Join(m.out, "install-map.json"), m.profile.text, 0o644); err != nil {
		return err
	}
	from, to := filepath.Join(m.Top, unit), filepath.Join(m.out, "install-tools")
	if err := mkdir(to); err != nil {
		return err
	}
	for src, dst := range map[string]string{"oclp-hardware": "apply", "LICENSE.txt": "LICENSE.txt"} {
		if err := copyFile(filepath.Join(from, src), filepath.Join(to, dst)); err != nil {
			return err
		}
	}
	return filepath.WalkDir(filepath.Join(from, "lib"), func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, name)
		switch {
		case d.Name() == "__pycache__":
			return filepath.SkipDir
		case d.IsDir():
			return mkdir(filepath.Join(to, rel))
		}
		return copyFile(name, filepath.Join(to, rel))
	})
}

// The row's sha256 covers modes. They are set, not left to the person's umask or to how the hao tree was unpacked.

func mkdir(dir string) error {
	return errors.Join(os.Mkdir(dir, 0o755), os.Chmod(dir, 0o755))
}

// mkdirs makes the folders of REL below TOP that are not there.
func mkdirs(top, rel string) error {
	at := top
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		if _, err := os.Lstat(at); err == nil {
			continue
		}
		if err := mkdir(at); err != nil {
			return err
		}
	}
	return nil
}

// copyFile copies a file of the hao tree with its time: a program stays one.
func copyFile(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", src)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if st.Mode()&0o100 != 0 {
		mode = 0o755
	}
	return errors.Join(work.WriteNew(dst, b, mode), os.Chtimes(dst, st.ModTime(), st.ModTime()))
}

// resolved is NAME as a whole path with its links followed, for the record.
func resolved(name string) string {
	if p, err := filepath.EvalSymlinks(name); err == nil {
		name = p
	}
	if p, err := filepath.Abs(name); err == nil {
		name = p
	}
	return name
}

// record writes build.json: what the row was made from and what it holds, and returns each regular file's sha256 by path
// below m.out so the row check does not read the files a second time. The row's sha256 leaves build.json out; the program
// that installs the row reads it.
func (m *maker) record(ctx context.Context) (map[string]string, error) {
	files := map[string]any{}
	known := map[string]string{}
	err := filepath.WalkDir(m.out, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == m.out {
			return err
		}
		rel, _ := filepath.Rel(m.out, name)
		st, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(name)
			if err != nil {
				return err
			}
			files[rel] = map[string]any{"type": "symlink", "target": target, "mode": modeBits(st.Mode())}
		case d.Type().IsRegular():
			sum, err := work.HashFile(ctx, nil, name, m.rep.Add)
			if err != nil {
				return err
			}
			known[rel] = sum
			files[rel] = map[string]any{"type": "file", "sha256": sum, "mode": modeBits(st.Mode()), "mtime_ns": st.ModTime().UnixNano()}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sources := map[string]string{}
	from := filepath.Join(m.Top, unit)
	err = filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Name() == "__pycache__":
			return filepath.SkipDir
		case !d.Type().IsRegular():
			return nil
		}
		rel, _ := filepath.Rel(from, name)
		sources[rel], err = work.HashFile(ctx, nil, name, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(struct {
		Unit       string            `json:"unit"`
		MadeBy     string            `json:"made_by"`
		Revision   int               `json:"revision"`
		Commit     string            `json:"commit"`
		Sources    map[string]string `json:"source_files"`
		OCLP       string            `json:"oclp_source_commit"`
		Policy     json.RawMessage   `json:"donor_policy"`
		Signed     bool              `json:"psp_custom_signature"`
		Inputs     map[string]any    `json:"inputs"`
		Files      map[string]any    `json:"files"`
		Validation string            `json:"validation"`
	}{unit, "the hao app (work/oclp)", 1, m.Commit, sources, m.profile.SourceCommit, m.profile.Policy, m.signed, m.inputs, files,
		"BUILT ONLY; target boot acceptance remains separate"}, "", "  ")
	if err != nil {
		return nil, err
	}
	return known, work.WriteNew(filepath.Join(m.out, "build.json"), append(b, '\n'), 0o644)
}

// modeBits are a file's permission bits with its set-id and sticky bits, as a number.
func modeBits(m fs.FileMode) uint32 {
	bits := uint32(m.Perm())
	for flag, bit := range map[fs.FileMode]uint32{fs.ModeSetuid: 0o4000, fs.ModeSetgid: 0o2000, fs.ModeSticky: 0o1000} {
		if m&flag != 0 {
			bits |= bit
		}
	}
	return bits
}
