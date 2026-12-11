// Package write puts the installer on the USB drive's mounted volumes: OpenCore on EFI, the Recovery on HAOBOOT, hao and
// the installation files on HAO, and at the end reads everything back. It never erases, mounts or ejects.
//
// `hao install` on the MacBook Pro is Python (tools/hao/src: stick.py, builder.py) and reads this drive. It needs:
//   - manifest.json of format 1 at the top of HAO: each file with sha256, size and mode in four octal digits (every hard
//     link by its own name), each link with its target, and nothing else there but what skippedTop and the Finder's
//     .DS_Store leave out. The list of what is left out is stick.py's; changing one means changing both;
//   - the kit at HAO/kit, with kit.json, CPython in py-x86_64 and patches.txt; the images at
//     hooks/NN-RECIPE/inputs/golden_gate_userspace of every recipe that reads them, as real folders (no link leads there),
//     with userspace.json;
//   - the launchers install and report at the top, which set HAO_STICK, and hao in HAO/hao;
//   - no file or folder anyone but its owner can write;
//   - stick.json with hao_commit; release.json with its .sig, or SHA256SUMS for an unsigned release.
//
// manifest.json, stick.json, the launchers and OpenCore's config have the same bytes as stick.py's (python_test.go).
package write

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
	"howett.net/plist"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

const (
	blockSize = 4 << 20 // written or read between two looks at the context: well under a second on a slow drive
	smallFile = 1 << 20 // below this a file is flushed with the others, at the end of its part
)

// left is what a person has after anything here fails: hao install refuses a drive without its manifest, which is
// written last.
const left = "the USB drive is erased and holds no installer"

var again = []string{"Make the installer again. The downloads are kept."}

// Drive is the installer drive while it is written. Everything goes through folders opened once, so a volume that takes
// the drive's mount point later is never written to.
type Drive struct {
	host   engine.Host
	disk   string
	vols   [3]*volume
	record map[string]any // stick.json, filled part by part
	rows   []placedRow    // rows whose files were made on the drive
	ours   []string       // folders of HAO that hold only what hao wrote
}

// Open checks that VOLS are DISK's volumes and opens them. Close it before the drive is ejected.
func Open(ctx context.Context, h engine.Host, disk string, vols jobs.Volumes) (*Drive, error) {
	d := &Drive{host: h, disk: disk, record: map[string]any{}}
	for i, v := range []struct {
		name string
		at   jobs.Volume
		fat  bool
	}{{"EFI", vols.EFI, true}, {"HAOBOOT", vols.Boot, true}, {"HAO", vols.Kit, false}} {
		root, err := os.OpenRoot(v.at.Mount)
		if err != nil {
			d.Close()
			return nil, d.stop(ctx, "the USB drive could not be opened", err)
		}
		d.vols[i] = &volume{Volume: v.at, name: v.name, fat: v.fat, root: root, byName: map[string]string{}, byNode: map[uint64]string{}}
	}
	if err := d.Check(ctx); err != nil { // after opening: what was opened is what was checked
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Drive) efi() *volume  { return d.vols[0] }
func (d *Drive) boot() *volume { return d.vols[1] }
func (d *Drive) kit() *volume  { return d.vols[2] }

// Close lets go of the volumes, so they can be unmounted.
func (d *Drive) Close() error {
	var errs []error
	for _, v := range d.vols {
		if v != nil {
			errs = append(errs, v.root.Close())
		}
	}
	return errors.Join(errs...)
}

// Check makes sure every volume is still the one that was opened: the same partition of the same disk with the same
// volume UUID at the same place. Every part calls it before it writes.
func (d *Drive) Check(ctx context.Context) error {
	for _, v := range d.vols {
		if v.UUID == "" { // without it a partition cannot be told from one that took its place
			return changed(v, errors.New("it has no volume UUID"))
		}
		ask, cancel := context.WithTimeout(ctx, time.Minute)
		out, err := d.host.Run(ask, "diskutil", "info", "-plist", v.Mount)
		cancel()
		if ctx.Err() != nil {
			return d.stop(ctx, "", ctx.Err())
		}
		var info struct{ DeviceIdentifier, ParentWholeDisk, VolumeUUID, DiskUUID string }
		if err == nil {
			_, err = plist.Unmarshal(out, &info)
		}
		if err != nil {
			return changed(v, err)
		}
		uuid := info.VolumeUUID
		if uuid == "" {
			uuid = info.DiskUUID
		}
		if info.DeviceIdentifier != v.Device || (info.ParentWholeDisk != "" && info.ParentWholeDisk != d.disk) || uuid != v.UUID {
			return changed(v, fmt.Errorf("%s is %s of %s, volume %s; it was %s of %s, volume %s", v.Mount, info.DeviceIdentifier,
				info.ParentWholeDisk, uuid, v.Device, d.disk, v.UUID))
		}
		now, err := os.Stat(v.Mount)
		if err != nil {
			return changed(v, err)
		}
		if was, err := v.root.Stat("."); err != nil || !os.SameFile(was, now) {
			return changed(v, errors.Join(errors.New("another volume is mounted in its place"), err))
		}
	}
	return nil
}

func changed(v *volume, err error) error {
	return &work.Stop{What: "the USB drive changed while hao was working", Why: v.name + " is no longer where it was. Was the drive unplugged?",
		Left: "nothing more was written; " + left, Do: []string{"Plug the drive in again, then make the installer again. The downloads are kept."}, Err: err}
}

// stop turns ERR into what a person reads. WHAT is what failed.
func (d *Drive) stop(ctx context.Context, what string, err error) error {
	var s *work.Stop
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return &work.Stop{What: "writing the installer was stopped", Left: left, Do: again, Err: errors.Join(context.Cause(ctx), err)}
	case errors.As(err, &s):
		return err
	}
	s = &work.Stop{What: what, Why: err.Error(), Left: left, Do: again, Err: err}
	for _, e := range []syscall.Errno{unix.EIO, unix.ENXIO, unix.ENODEV, unix.EBADF} {
		if errors.Is(err, e) {
			s.Why = "the drive stopped answering"
			s.Do = []string{"Plug the drive straight into this Mac and make the installer again.", "If it fails again, use another drive."}
		}
	}
	if errors.Is(err, unix.ENOSPC) {
		s.Why, s.Do = "the drive is full", []string{"Use a larger USB drive."}
	}
	return s
}

// volume is one mounted volume, written only through root.
type volume struct {
	jobs.Volume
	name string
	fat  bool // no owners, modes or links, and times nobody reads
	root *os.Root

	// What was written, by its sha256. FAT has no lasting file numbers and Mac OS Extended stores names in another
	// Unicode form than they were given in, so each is kept the way that volume can be asked.
	byName map[string]string // FAT
	byNode map[uint64]string // Mac OS Extended: hard links are one file
	paths  []string          // Mac OS Extended: every name written
	small  []string          // written and not flushed yet
}

// meta is what a file keeps of its source besides its bytes.
type meta struct {
	mode fs.FileMode
	time time.Time // zero: now
}

// put writes R as the new file NAME and returns its sha256. A name that exists is an error: the volume was just erased,
// and nothing on it is replaced. Nothing is left of a file that was not written whole.
func (v *volume) put(ctx context.Context, rep *work.Report, name string, r io.Reader, m meta) (sum string, err error) {
	if err := v.folder(path.Dir(name)); err != nil {
		return "", err
	}
	f, err := v.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, f.Close())
		if err != nil {
			_ = v.root.Remove(name)
		}
	}()
	uncached(f)
	h := sha256.New()
	n, err := pour(ctx, rep, io.MultiWriter(f, h), r)
	if err != nil {
		return "", err
	}
	sum = hex.EncodeToString(h.Sum(nil))
	if v.fat {
		v.byName[name] = sum
	} else {
		if err := f.Chmod(m.mode); err != nil {
			return "", err
		}
		if !m.time.IsZero() { // bundle times are part of what IconServices knows an app by
			if err := v.root.Chtimes(name, m.time, m.time); err != nil {
				return "", err
			}
		}
		info, err := f.Stat()
		if err != nil {
			return "", err
		}
		v.byNode[node(info)] = sum
		v.paths = append(v.paths, name)
	}
	if n < smallFile {
		v.small = append(v.small, name)
		return sum, nil
	}
	return sum, unix.Fsync(int(f.Fd()))
}

// folder makes NAME and the folders above it, as Python's mkdir does under the usual umask.
func (v *volume) folder(name string) error {
	if name == "." {
		return nil
	}
	return v.root.MkdirAll(name, 0o755)
}

// flush returns when everything written so far is on the drive itself. Each file goes to the drive, then one full sync
// empties the drive's own cache: a full sync for each of the 35,000 small files would take longer than writing them.
func (v *volume) flush(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for _, name := range v.small {
		g.Go(func() error {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			f, err := v.root.Open(name)
			if err != nil {
				return err
			}
			defer f.Close()
			return unix.Fsync(int(f.Fd()))
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	v.small = nil
	top, err := v.root.Open(".")
	if err != nil {
		return err
	}
	defer top.Close()
	return top.Sync()
}

var blocks = sync.Pool{New: func() any { b := make([]byte, blockSize); return &b }}

// pour copies R to W block by block, counting each once it is written, and stops when CTX ends. REP is nil for the few small
// files that are not in a step's total. Not work.Copy: the drive is written and read uncached, so each block is filled
// whole.
func pour(ctx context.Context, rep *work.Report, w io.Writer, r io.Reader) (int64, error) {
	block := blocks.Get().(*[]byte)
	defer blocks.Put(block)
	buf := *block
	var total int64
	for {
		if err := context.Cause(ctx); err != nil {
			return total, err
		}
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
			if rep != nil {
				rep.Add(int64(n))
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// uncached keeps F's bytes out of memory: the read-back reads the drive and not what was just written, and 30 GB do not
// push everything else out.
func uncached(f *os.File) { _, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1) }

// plain opens the regular file NAME of ROOT, and refuses a link or anything else.
func plain(root *os.Root, name string) (*os.File, error) {
	was, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !was.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if now, err := f.Stat(); err != nil || !os.SameFile(was, now) {
		f.Close()
		return nil, errors.Join(fmt.Errorf("%s changed while it was opened", name), err)
	}
	return f, nil
}

// hashOf reads NAME of ROOT whole and returns its sha256, counting the bytes.
func hashOf(ctx context.Context, rep *work.Report, root *os.Root, name string) (string, error) {
	f, err := plain(root, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	uncached(f)
	h := sha256.New()
	if _, err := pour(ctx, rep, h, f); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func node(i fs.FileInfo) uint64 { return i.Sys().(*syscall.Stat_t).Ino }

func modeBits(i fs.FileInfo) uint32 { return uint32(i.Sys().(*syscall.Stat_t).Mode) & 0o7777 }

// perm is a file's mode as a manifest has it: 0644, 4755.
func perm(i fs.FileInfo) string {
	return fmt.Sprintf("%04o", modeBits(i))
}

// resolved is P with every link followed.
func resolved(p string) (string, error) {
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}
