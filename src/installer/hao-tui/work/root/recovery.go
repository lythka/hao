package root

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// What root runs besides macOS's own tools, by its sha256. The app sends the bytes; they are run only from a folder that
// nobody but root can open, and only if they are these. TestPins compares them with the repository's rows and file: a new
// livepatch.py or Python needs a new value here.
const livepatchSum = "ac96e2fa5e534e5f4a33aaecd6559b0498b499ed4fda0c49db5286a357224a2d"

var pythonSums = map[string]string{
	"arm64": "9763f43db2481a6af36af82ec40302aab7a73632f880129d07a6e81aec846277", // row python_arm64
	"amd64": "0d6a4a299908123f00bc844df737603f047ff9eba14fda6cad83f3cf3cb3a2af", // row python_x86_64
}

//go:embed install.py
var installer string

const (
	recoverySize   = "3200m" // BaseSystem grown to hold the overlays: the Python is the largest
	recoveryVolume = "macOS Base System"

	baseFile      = "base.dmg"
	pythonFile    = "python.tar.gz"
	livepatchFile = "livepatch.py"

	maxFiles = 200_000
	maxBytes = 16 << 30
)

// The Recovery step's counted phases.
const (
	phaseCopy    = "copying"
	phaseUnpack  = "unpacking"
	phaseInstall = "adding the drivers and the installer"
	phasePack    = "compressing"
	phaseSave    = "saving"
	phases       = 5
)

// recovery prepares the installer's Recovery: a copy of BaseSystem with the overlays installed by livepatch, which needs
// root for the owners and flags. Only the image made here, in a folder only root can open, is ever mounted writable.
type recovery struct {
	run      runner
	tmp      string // where the folder goes
	sums     [2]string
	progress func(phase string, done, total int64)
	log      func(string)
	pause    func(context.Context, time.Duration) error
	unsure   error  // why the image may still be attached
	retained string // a folder that could not be cleared
}

func newRecovery(run runner, progress func(string, int64, int64), log func(string)) *recovery {
	return &recovery{run: run, tmp: "/private/tmp", sums: [2]string{pythonSums[runtime.GOARCH], livepatchSum}, progress: progress, log: log, pause: sleep}
}

var (
	anyDevice   = regexp.MustCompile(`^/dev/disk[0-9]{1,4}(s[0-9]{1,4})*$`)
	overlayFile = regexp.MustCompile(`^overlays/([0-9]{1,3})/(manifest\.json|files/.+)$`)
)

// check refuses a list the app would never send, and returns how many overlays it has.
func (q *recoveryRequest) check() (overlays int, err error) {
	if q == nil || len(q.Files) > maxFiles {
		return 0, errors.New("a wrong list of files")
	}
	seen, total := map[string]bool{}, int64(0)
	for _, f := range q.Files {
		m := overlayFile.FindStringSubmatch(f.Name)
		switch {
		case f.Size < 0 || f.Size > maxBytes || seen[f.Name]:
			return 0, errors.New("a wrong list of files")
		case m != nil && plainPath(f.Name) == nil:
			if n, _ := strconv.Atoi(m[1]); m[2] == "manifest.json" {
				if n != overlays || m[1] != strconv.Itoa(n) { // 0, 1, 2 and so on, each before its files
					return 0, errors.New("a wrong list of overlays")
				}
				overlays++
			} else if n >= overlays {
				return 0, errors.New("an overlay without its manifest")
			}
		case f.Name != baseFile && f.Name != pythonFile && f.Name != livepatchFile:
			return 0, errors.New("a file the Recovery does not need")
		}
		seen[f.Name] = true
		if total += f.Size; total > maxBytes {
			return 0, errors.New("more than a Recovery can be")
		}
	}
	if !seen[baseFile] || !seen[pythonFile] || !seen[livepatchFile] {
		return 0, errors.New("a file the Recovery needs is missing")
	}
	return overlays, nil
}

// plainPath refuses a path that leaves its folder, or says the same as another in other words.
func plainPath(p string) error {
	if !filepath.IsLocal(p) || path.Clean(p) != p || p == "." || strings.ContainsRune(p, 0) {
		return errors.New("a path that leaves its folder")
	}
	return nil
}

// make reads the files of Q from IN, prepares the Recovery and gives it to OUT.
func (r *recovery) make(ctx context.Context, q *recoveryRequest, in io.Reader, out func(io.Reader, int64) error) (err error) {
	r.unsure, r.retained = nil, ""
	defer func() { err = r.stop(ctx, err) }()
	overlays, err := q.check()
	if err != nil {
		return err
	}
	dir, err := r.folder()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.clear(ctx, dir)) }()
	if err := r.receive(ctx, dir, q.Files, in); err != nil {
		return err
	}
	base, image := filepath.Join(dir, baseFile), filepath.Join(dir, "writable.dmg")
	if err := r.convert(ctx, phaseUnpack, base, image, "-format", "UDRW"); err != nil {
		return err
	}
	if _, err := r.run.Run(ctx, "hdiutil", "resize", "-size", recoverySize, "-imageonly", image); err != nil {
		return err
	}
	if err := r.install(ctx, dir, image, overlays); err != nil {
		return err
	}
	// zlib is what the pinned OpenCore reads. It makes the firmware read less from the drive.
	packed := filepath.Join(dir, "prepared.dmg")
	if err := r.convert(ctx, phasePack, image, packed, "-format", "UDZO", "-imagekey", "zlib-level=6"); err != nil {
		return err
	}
	f, err := os.Open(packed)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	r.progress(phaseSave, 0, info.Size())
	return out(f, info.Size())
}

// folder makes the folder everything happens in. In a folder where others can rename or replace it, they decide what root
// works on: the one above must be root's, and sticky if others can write to it.
func (r *recovery) folder() (string, error) {
	var st unix.Stat_t
	if err := unix.Lstat(r.tmp, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 && st.Mode&unix.S_ISVTX == 0 {
		return "", fmt.Errorf("%s is not a folder root can work in safely", r.tmp)
	}
	return os.MkdirTemp(r.tmp, "hao-recovery-")
}

// receive writes the files the app sends, and refuses the programs that are not hao's.
func (r *recovery) receive(ctx context.Context, dir string, files []sentFile, in io.Reader) error {
	top, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer top.Close()
	var total, done int64
	for _, f := range files {
		total += f.Size
	}
	r.progress(phaseCopy, 0, total)
	counted := readerFunc(func(b []byte) (int, error) {
		n, err := in.Read(b)
		done += int64(n)
		r.progress(phaseCopy, done, total)
		return n, err
	})
	want := map[string]string{pythonFile: r.sums[0], livepatchFile: r.sums[1]}
	for _, f := range files {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := top.MkdirAll(path.Dir(f.Name), 0o700); err != nil {
			return err
		}
		got, _, err := work.NewFile(ctx, top, f.Name, 0o600, &exactly{r: counted, left: f.Size}, nil)
		if err != nil {
			return err
		}
		if sum, ours := want[f.Name]; ours && (sum == "" || got != sum) {
			return &work.Stop{What: "the installer's Recovery was not prepared", Why: f.Name + " is not the one of this version of hao, so it was not run",
				Do: []string{"Run the install command again: it puts hao's files back in place."}, Err: errors.New("sha256 differs")}
		}
	}
	return nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// exactly reads LEFT bytes and takes an earlier end for what it is.
type exactly struct {
	r    io.Reader
	left int64
}

func (e *exactly) Read(b []byte) (int, error) {
	if e.left == 0 {
		return 0, io.EOF
	}
	n, err := e.r.Read(b[:min(int64(len(b)), e.left)])
	e.left -= int64(n)
	if err == io.EOF && e.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// convert makes the image TO from FROM. hdiutil says how far it is.
func (r *recovery) convert(ctx context.Context, phase, from, to string, how ...string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	size := info.Size()
	r.progress(phase, 0, size)
	argv := append([]string{"hdiutil", "convert", from, "-puppetstrings", "-o", to}, how...)
	_, err = r.run(ctx, call{argv: argv, limit: 30 * time.Minute, out: &percent{tell: func(p float64) {
		r.progress(phase, int64(float64(size)*p/100), size)
	}}})
	return err
}

// percent finds hdiutil's PERCENT: lines in what is written to it.
type percent struct {
	tell func(float64)
	line []byte
}

func (p *percent) Write(b []byte) (int, error) {
	for _, c := range b {
		if c != '\n' {
			p.line = append(p.line, c)
			continue
		}
		if s, ok := strings.CutPrefix(string(p.line), "PERCENT:"); ok {
			if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && v >= 0 && v <= 100 {
				p.tell(v)
			}
		}
		p.line = p.line[:0]
	}
	return len(b), nil
}

// install attaches IMAGE, grows its container, mounts its system volume and runs livepatch over it. However it ends, the
// image is let go of.
func (r *recovery) install(ctx context.Context, dir, image string, overlays int) (err error) {
	r.progress(phaseInstall, 0, 0)
	attached := false
	defer func() { // also when attach failed or was stopped: it may have attached the image before that
		r.unsure = r.letGo(context.WithoutCancel(ctx), image, attached)
		err = errors.Join(err, r.unsure)
	}()
	if _, err := r.run.Run(ctx, "hdiutil", "attach", "-nomount", "-plist", image); err != nil {
		return err
	}
	attached = true
	store, err := r.one(ctx, image, "its container", func(i engine.Dict) bool { return i.Str("Content") == "Apple_APFS" })
	if err != nil {
		return err
	}
	// macOS sometimes refuses this on an image it has only just attached (-69606, seen under load) and does it a moment later.
	err = settled(ctx, sleep, func() error {
		_, err := r.run.Run(ctx, "diskutil", "apfs", "resizeContainer", store, "0")
		return err
	})
	if err != nil {
		return err
	}
	system, err := r.one(ctx, image, "its system volume", func(i engine.Dict) bool { return i.Str("VolumeName") == recoveryVolume })
	if err != nil {
		return err
	}
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0o700); err != nil {
		return err
	}
	defer func() {
		if mountedAt(mount) == "" {
			return
		}
		if _, e := r.run.clean(ctx, "umount", mount); e != nil {
			_, e = r.run.clean(ctx, "umount", "-f", mount)
			err = errors.Join(err, e)
		}
	}()
	// Nothing in the image is for this Mac: no program in it may run here, with or without its owner's rights.
	if _, err := r.run.Run(ctx, "mount", "-t", "apfs", "-o", "nobrowse,nosuid,nodev,noexec", "/dev/"+system, mount); err != nil {
		return err
	}
	err = settled(ctx, sleep, func() error {
		devs, err := r.devices(ctx, image)
		if err == nil && (!slices.Contains(devs, system) || mountedAt(mount) != "/dev/"+system) {
			err = errors.New("another disk took the place of the Recovery's image")
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := r.livepatch(ctx, dir, mount, overlays); err != nil {
		return err
	}
	unix.Sync()
	_, err = r.run.Run(ctx, "umount", mount)
	return err
}

// letGo detaches IMAGE and no other. One that was ATTACHED must be found: it is not gone only because nobody lists it.
func (r *recovery) letGo(ctx context.Context, image string, attached bool) error {
	var devs []string
	err := settled(ctx, sleep, func() (err error) {
		if devs, err = r.devices(ctx, image); err == nil && attached && len(devs) == 0 {
			err = errors.New("macOS does not list the Recovery's image any more")
		}
		return err
	})
	if err != nil {
		return err
	}
	return detach(ctx, r.run, devs)
}

// livepatch unpacks the checked Python and runs the checked livepatch.py with it.
func (r *recovery) livepatch(ctx context.Context, dir, mount string, overlays int) error {
	if overlays == 0 {
		return nil
	}
	if _, err := r.run.Run(ctx, "tar", "--no-same-owner", "-xzf", filepath.Join(dir, pythonFile), "-C", dir); err != nil {
		return err
	}
	// -I and -S: nothing from the environment, the user's folders or site-packages is loaded.
	argv := []string{"python3", "-I", "-S", "-B", "-c", installer, dir, mount, filepath.Join(dir, "state")}
	for i := range overlays {
		argv = append(argv, filepath.Join(dir, "overlays", strconv.Itoa(i)))
	}
	out, err := r.run(ctx, call{argv: argv, prog: filepath.Join(dir, "python", "bin", "python3.12"), limit: 30 * time.Minute})
	if err == nil {
		r.log("the Recovery's overlays: " + strings.TrimSpace(string(out)))
	}
	return err
}

// attached is every image attached to this Mac. Cleaning up asks this too, so a cancel does not stop it.
func (r *recovery) attached(ctx context.Context) (engine.Dict, error) {
	out, err := r.run.clean(ctx, "hdiutil", "info", "-plist")
	if err != nil {
		return nil, err
	}
	info, err := dict(out)
	if _, known := info["images"]; err == nil && !known {
		err = errors.New("hdiutil did not list the attached images")
	}
	return info, err
}

// devices are the devices of IMAGE now.
func (r *recovery) devices(ctx context.Context, image string) ([]string, error) {
	info, err := r.attached(ctx)
	if err != nil {
		return nil, err
	}
	return devicesOf(info, image), nil
}

// one is the only device of IMAGE that IS.
func (r *recovery) one(ctx context.Context, image, what string, is func(engine.Dict) bool) (dev string, err error) {
	err = settled(ctx, sleep, func() (err error) { dev, err = r.oneNow(ctx, image, what, is); return err })
	return dev, err
}

func (r *recovery) oneNow(ctx context.Context, image, what string, is func(engine.Dict) bool) (string, error) {
	devs, err := r.devices(ctx, image)
	if err != nil {
		return "", err
	}
	var found []string
	for _, dev := range devs {
		info, err := plistOf(ctx, r.run, "diskutil", "info", "-plist", dev)
		if err != nil {
			return "", err
		}
		if is(info) && !slices.Contains(found, dev) {
			found = append(found, dev)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("the Recovery image has %d of %s and not one", len(found), what)
	}
	return found[0], nil
}

// mountedAt is the device mounted at DIR itself, or "".
func mountedAt(dir string) string {
	var fs unix.Statfs_t
	if unix.Statfs(dir, &fs) != nil || unix.ByteSliceToString(fs.Mntonname[:]) != dir {
		return ""
	}
	return unix.ByteSliceToString(fs.Mntfromname[:])
}

// clear removes DIR, unless something in it is still attached or mounted, or nobody can say: removing it would then empty
// the mounted system. Under load hdiutil info can briefly list a detached image, so a clean detach waits for it to clear.
func (r *recovery) clear(ctx context.Context, dir string) error {
	check := func() error {
		info, err := r.attached(ctx)
		err = errors.Join(err, r.unsure) // what hdiutil leaves out now does not make up for a detach that failed
		for _, i := range info.List("images") {
			if p := resolved(engine.AsDict(i).Str("image-path")); p == dir || strings.HasPrefix(p, dir+"/") {
				err = errors.New(p + " is still attached")
			}
		}
		if at := mountedAt(filepath.Join(dir, "mount")); at != "" {
			err = errors.New(at + " is still mounted")
		}
		return err
	}
	err := r.unsure
	if err == nil {
		err = settled(context.WithoutCancel(ctx), r.pause, check)
	} else {
		err = check()
	}
	if err != nil {
		r.retained = dir
		r.log("kept " + dir + ", because the Recovery's image may still be attached: " + err.Error())
		return fmt.Errorf("the Recovery's image may still be attached: %w", err)
	}
	return os.RemoveAll(dir)
}

func (r *recovery) stop(ctx context.Context, err error) error {
	var s *work.Stop
	switch {
	case err == nil:
		return nil
	case context.Cause(ctx) != nil:
		s = &work.Stop{What: "preparing the installer's Recovery was stopped", Err: errors.Join(context.Cause(ctx), err)}
	case errors.As(err, &s):
		s = &work.Stop{What: s.What, Why: s.Why, Do: s.Do, Err: err}
	default:
		s = &work.Stop{What: "the installer's Recovery could not be prepared", Why: reason(err), Err: err,
			Do: []string{"Make the installer again. The downloads are kept."}}
		if errors.Is(err, unix.ENOSPC) || strings.Contains(err.Error(), "No space left") {
			s.Why, s.Do = "this Mac's disk is full", []string{"Free about 8 GB, then make the installer again. The downloads are kept."}
		}
	}
	s.Left = "the Recovery is not on the drive"
	if r.retained != "" {
		s.Do = append(s.Do, "Restart this Mac to let go of the image in "+r.retained+".")
	}
	return s
}
