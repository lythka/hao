package root

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write"
)

// These tests use the real hdiutil and diskutil, on image files made here. They need no root.

const imageSize = 8 << 30 // sparse; diskutil makes an EFI partition only on a disk of some size

var quiet = system(func(string) {})

func devicesNow(t *testing.T, image string) []string {
	t.Helper()
	info, err := plistOf(context.Background(), quiet, "hdiutil", "info", "-plist")
	must(t, err)
	return devicesOf(info, image)
}

// attachedIn are the images attached from DIR or below.
func attachedIn(t *testing.T, dir string) (found []string) {
	t.Helper()
	info, err := plistOf(context.Background(), quiet, "hdiutil", "info", "-plist")
	must(t, err)
	for _, i := range info.List("images") {
		if p := engine.AsDict(i).Str("image-path"); strings.HasPrefix(resolved(p), dir+"/") {
			found = append(found, p)
		}
	}
	return found
}

// waitDetached polls hdiutil info briefly after a detach: under load macOS can keep listing the detached image for a moment.
func waitDetached(t *testing.T, check func() []string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		left := check()
		if len(left) == 0 || !time.Now().Before(deadline) {
			return left
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// letGo detaches whatever a failed test left attached in DIR, and nothing else.
func letGo(t *testing.T, dir string) {
	t.Cleanup(func() {
		for _, image := range waitDetached(t, func() []string { return attachedIn(t, dir) }) {
			t.Errorf("%s was still attached", image)
			_ = detach(context.Background(), quiet, devicesNow(t, image))
		}
	})
}

func TestEraseAnImageFile(t *testing.T) {
	dir := stage(t, "allowed")
	letGo(t, dir)
	image := filepath.Join(dir, "installer.img")
	err := job(t, &person{}, func(run *work.Run, ctx context.Context, _ *work.Report) error {
		p, err := startIn(dir, run)
		if err != nil {
			return err
		}
		target, err := AttachImage(run, image, imageSize)
		if err != nil {
			return err
		}
		if _, err := AttachImage(run, image, imageSize); err == nil {
			return errors.New("made over a file that is there")
		}
		// the rule alone, without an erase behind it: this Mac's own disk, another file, another size
		q := &eraseRequest{Disk: target.Disk, Expect: target.Expect, BootMB: 300}
		if why := notThisImage(ctx, quiet, q, image); why != "" {
			return errors.New(why)
		}
		if why := notThisImage(ctx, quiet, q, filepath.Join(dir, "mode")); why == "" {
			return errors.New("another file passes for the image")
		}
		q.Expect.Size++
		if why := notThisImage(ctx, quiet, q, image); why == "" {
			return errors.New("another size passes")
		}
		q.Disk, q.Expect = "disk0", target.Expect
		if why := notThisImage(ctx, quiet, q, image); why == "" {
			return errors.New("disk0 passes for the image")
		}
		// without Image it is a drive, and then a disk image is refused
		drive := target
		drive.Image = ""
		if _, err := p.Erase(ctx, drive, 300); !strings.Contains(stopped(t, err).Why, "virtual") {
			return err
		}
		vols, err := p.Erase(ctx, target, 300)
		if err != nil {
			return err
		}
		d, err := write.Open(ctx, engine.System{}, target.Disk, vols) // the next part of the engine takes them
		if err != nil {
			return err
		}
		if err := d.Close(); err != nil {
			return err
		}
		for _, v := range []work.Volume{vols.EFI, vols.Boot, vols.Kit} {
			if err := os.WriteFile(filepath.Join(v.Mount, "hao"), []byte(v.Device), 0o644); err != nil {
				return err
			}
		}
		if i, err := os.Stat(vols.Kit.Mount); err != nil || i.Mode().Perm() != 0o755 {
			return fmt.Errorf("HAO: %v, %w", i.Mode(), err)
		}
		// something still uses it: not cut off
		f, err := os.Open(filepath.Join(vols.Kit.Mount, "hao"))
		if err != nil {
			return err
		}
		short, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := p.Eject(short, target); err == nil {
			return errors.New("ejected while a file was open")
		}
		f.Close()
		return p.Eject(ctx, target)
	})
	must(t, err)
	if devs := waitDetached(t, func() []string { return devicesNow(t, image) }); len(devs) > 0 {
		t.Errorf("still attached: %v", devs)
	}
	if i, err := os.Stat(image); err != nil || i.Size() != imageSize {
		t.Errorf("the finished image: %v", err)
	}
}

func TestAnUnfinishedImageFileIsRemoved(t *testing.T) {
	dir := stage(t, "allowed")
	letGo(t, dir)
	image := filepath.Join(dir, "installer.img")
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: step, Layer: "l"}}}
	erasing := make(chan struct{})
	j := work.Begin(t.Context(), plan, func(r *work.Run) error {
		return r.Step(step, func(ctx context.Context, rep *work.Report) error {
			p, err := startIn(dir, r)
			if err != nil {
				return err
			}
			target, err := AttachImage(r, image, imageSize)
			if err != nil {
				return err
			}
			close(erasing)
			_, err = p.Erase(ctx, target, 300)
			if err == nil {
				<-ctx.Done()
				err = context.Cause(ctx)
			}
			return err
		})
	})
	<-erasing
	time.Sleep(300 * time.Millisecond) // in the middle of diskutil's work
	j.Stop()
	if err := j.Wait(); !errors.Is(err, work.ErrStopped) {
		t.Error(err)
	}
	if exists(image) {
		t.Error("the unfinished image is still there")
	}
}

// archive makes a stand-in for the release's Python: an archive with python/bin/python3.12, which is SCRIPT.
func archive(t *testing.T, dir, script string) string {
	t.Helper()
	file := filepath.Join(dir, "python.tar.gz")
	f, err := os.Create(file)
	must(t, err)
	z := gzip.NewWriter(f)
	w := tar.NewWriter(z)
	must(t, w.WriteHeader(&tar.Header{Name: "python/bin/python3.12", Mode: 0o755, Size: int64(len(script))}))
	_, err = io.WriteString(w, script)
	must(t, errors.Join(err, w.Close(), z.Close(), f.Close()))
	return file
}

func sum(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	must(t, err)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// top is this repository.
func top(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../../../../..")
	must(t, err)
	return p
}

// makeBase makes a small image with a "macOS Base System".
func makeBase(t *testing.T, dir string) string {
	return makeVolume(t, filepath.Join(dir, "BaseSystem.dmg"), recoveryVolume)
}

func makeVolume(t *testing.T, base, name string) string {
	t.Helper()
	out, err := exec.Command("hdiutil", "create", "-size", "60m", "-fs", "APFS", "-layout", "GPTSPUD", "-volname", name, base).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return base
}

// makeOverlay makes an overlay whose files get the owner OWNER.
func makeOverlay(t *testing.T, dir, owner string, links map[string]any) string {
	t.Helper()
	o := filepath.Join(dir, "overlay")
	must(t, os.MkdirAll(filepath.Join(o, "files/usr/local/ssdtools"), 0o755))
	tool := filepath.Join(o, "files/usr/local/ssdtools/a tool")
	must(t, os.WriteFile(tool, []byte("tool\n"), 0o644))
	folder := map[string]any{"mode": "0755", "owner": owner}
	manifest, err := json.Marshal(map[string]any{"format": 1, "pack": "recovery", "phase": "installer",
		"files": map[string]any{"usr/local/ssdtools/a tool": map[string]any{"sha256": sum(t, tool), "mode": "0750", "owner": owner}},
		"dirs":  map[string]any{"usr": folder, "usr/local": folder, "usr/local/ssdtools": folder}, "links": links})
	must(t, errors.Join(err, os.WriteFile(filepath.Join(o, "manifest.json"), manifest, 0o644)))
	return o
}

// recoverIn runs a whole Recovery with the helper of DIR. The program it runs as Python is PYTHON.
func recoverIn(t *testing.T, dir, python string, req work.RecoveryRequest) (*person, error) {
	t.Helper()
	live := filepath.Join(top(t), "tools/hao/src/livepatch.py")
	must(t, os.WriteFile(filepath.Join(dir, "sums"), []byte(sum(t, python)+" "+sum(t, live)), 0o600))
	p := &person{}
	err := job(t, p, func(run *work.Run, ctx context.Context, rep *work.Report) error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		h, err := start(run, "", Files{Python: python, Livepatch: live}, filepath.Join(dir, "sudo"), self)
		if err != nil {
			return err
		}
		return h.Recovery(ctx, req, rep)
	})
	if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) > 0 {
		t.Errorf("the helper left %v", left)
	}
	return p, err
}

// look attaches IMAGE read only and gives FN its system volume.
func look(t *testing.T, dir, image string, fn func(mount string)) {
	t.Helper()
	mount := filepath.Join(dir, "look")
	must(t, os.MkdirAll(mount, 0o755))
	if out, err := exec.Command("hdiutil", "attach", "-readonly", "-nobrowse", "-owners", "on", "-mountpoint", mount, image).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	defer func() { must(t, detach(context.Background(), quiet, devicesNow(t, image))) }()
	fn(mount)
}

// python is a stand-in archive that runs a Python of this Mac.
func python(t *testing.T, dir string) string {
	t.Helper()
	for _, name := range []string{"python3.14", "python3.13", "python3.12"} {
		if p, err := exec.LookPath(name); err == nil {
			return archive(t, dir, "#!/bin/sh\nexec '"+p+"' \"$@\"\n")
		}
	}
	t.Skip("no Python on this Mac")
	return ""
}

func TestPrepareARecovery(t *testing.T) {
	dir := stage(t, "allowed")
	letGo(t, dir)
	out := filepath.Join(dir, "prepared.dmg")
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) // without root nobody else's files can be made
	req := work.RecoveryRequest{BaseSystem: makeBase(t, dir), Out: out,
		Overlays: []string{makeOverlay(t, dir, me, map[string]any{"usr/local/link": map[string]any{"target": "ssdtools/a tool", "owner": me}})}}
	was := sum(t, req.BaseSystem)
	p, err := recoverIn(t, dir, python(t, dir), req)
	must(t, err)
	if sum(t, req.BaseSystem) != was {
		t.Error("BaseSystem itself changed")
	}
	for _, phase := range []string{phaseInstall, phasePack} { // the others are over before the screen is told again
		if !strings.Contains(p.log(), "Phase:"+phase) {
			t.Errorf("no progress for %q", phase)
		}
	}
	look(t, dir, out, func(mount string) {
		b, err := os.ReadFile(filepath.Join(mount, "usr/local/link"))
		i, e := os.Stat(filepath.Join(mount, "usr/local/ssdtools/a tool"))
		must(t, errors.Join(err, e))
		if string(b) != "tool\n" || i.Mode().Perm() != 0o750 {
			t.Errorf("%q %v", b, i.Mode())
		}
	})
	if _, err := recoverIn(t, dir, filepath.Join(dir, "python.tar.gz"), req); stopped(t, err).Why != "its file could not be made" || !exists(out) {
		t.Error("a file that is there was used or removed:", err)
	}
}

func TestARecoveryThatMustNotBeMade(t *testing.T) {
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	for name, c := range map[string]struct {
		owner string
		links map[string]any
		spoil func(dir string, req *work.RecoveryRequest)
		why   string
	}{
		"owners cannot be set":       {owner: "0:0", why: "owners or flags were not set"},
		"a link out of the image":    {owner: me, links: map[string]any{"../../escaped": map[string]any{"target": "/etc"}}, why: "outside the Recovery"},
		"a link at the top of a Mac": {owner: me, links: map[string]any{"/private/tmp/hao-escaped": map[string]any{"target": "/etc"}}, why: "outside the Recovery"},
		"a link in the overlay": {owner: me, why: "could not be read", spoil: func(dir string, _ *work.RecoveryRequest) {
			must(t, os.Symlink("/etc/master.passwd", filepath.Join(dir, "overlay/files/secret")))
		}},
		"another Python": {owner: me, why: "python.tar.gz is not the one", spoil: func(dir string, _ *work.RecoveryRequest) {
			must(t, os.Rename(filepath.Join(dir, "python.tar.gz"), filepath.Join(dir, "good")))
			must(t, os.WriteFile(filepath.Join(dir, "evil"), []byte("evil"), 0o600))
			must(t, os.Symlink("evil", filepath.Join(dir, "python.tar.gz")))
		}},
		"no system in the image": {owner: me, why: "0 of its system volume", spoil: func(dir string, req *work.RecoveryRequest) {
			req.BaseSystem = makeVolume(t, filepath.Join(dir, "other.dmg"), "Another")
		}},
		"no image": {owner: me, why: "hdiutil", spoil: func(dir string, req *work.RecoveryRequest) {
			req.BaseSystem = filepath.Join(dir, "junk.dmg")
			must(t, os.WriteFile(req.BaseSystem, []byte(strings.Repeat("junk", 4096)), 0o600))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stage(t, "allowed")
			letGo(t, dir)
			out := filepath.Join(dir, "prepared.dmg")
			req := work.RecoveryRequest{BaseSystem: makeBase(t, dir), Out: out, Overlays: []string{makeOverlay(t, dir, c.owner, c.links)}}
			py := python(t, dir)
			live := filepath.Join(top(t), "tools/hao/src/livepatch.py")
			must(t, os.WriteFile(filepath.Join(dir, "sums"), []byte(sum(t, py)+" "+sum(t, live)), 0o600))
			if c.spoil != nil {
				c.spoil(dir, &req)
			}
			err := job(t, &person{}, func(run *work.Run, ctx context.Context, rep *work.Report) error {
				self, _ := os.Executable()
				h, err := start(run, "", Files{Python: py, Livepatch: live}, filepath.Join(dir, "sudo"), self)
				if err != nil {
					return err
				}
				return h.Recovery(ctx, req, rep)
			})
			if s := stopped(t, err); !strings.Contains(s.Why, c.why) {
				t.Error(everything(err))
			}
			if exists(out) || exists(filepath.Join(dir, "escaped")) || exists("/private/tmp/hao-escaped") {
				t.Error("something was made")
			}
			if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) > 0 {
				t.Errorf("the helper left %v", left)
			}
		})
	}
}

// hang is a Python that says it runs and then never ends, with a child that ignores a polite end.
const hang = `#!/bin/sh
up="$(dirname "$0")/../../../.."
(trap '' TERM; exec sh -c 'echo $$ > "$1"; exec sleep 600' child "$up/child.new") &
until [ -s "$up/child.new" ]; do :; done
mv "$up/child.new" "$up/child"
wait
`

// fakeApp is the app in a process of its own, with a Recovery that hangs. Its Python writes "child" in DIR.
func fakeApp(dir string) {
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: step, Layer: "l"}}}
	err := work.Begin(context.Background(), plan, func(r *work.Run) error {
		return r.Step(step, func(ctx context.Context, rep *work.Report) error {
			self, _ := os.Executable()
			h, err := start(r, "", Files{Python: filepath.Join(dir, "python.tar.gz"), Livepatch: filepath.Join(dir, "livepatch.py")}, filepath.Join(dir, "sudo"), self)
			if err != nil {
				return err
			}
			return h.Recovery(ctx, work.RecoveryRequest{BaseSystem: filepath.Join(dir, "BaseSystem.dmg"), Overlays: []string{filepath.Join(dir, "overlay")},
				Out: filepath.Join(dir, "prepared.dmg")}, rep)
		})
	}).Wait()
	fmt.Println(err)
	os.Exit(1)
}

// hanging gets DIR ready for fakeApp.
func hanging(t *testing.T) string {
	t.Helper()
	dir := stage(t, "allowed")
	letGo(t, dir)
	makeBase(t, dir)
	makeOverlay(t, dir, "0:0", nil)
	live := filepath.Join(dir, "livepatch.py")
	must(t, os.WriteFile(live, nil, 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "sums"), []byte(sum(t, archive(t, dir, hang))+" "+sum(t, live)), 0o600))
	return dir
}

// An app that is killed, or whose terminal closes, cannot tell the helper anything. The helper still lets go of everything.
func TestTheAppGoesAway(t *testing.T) {
	for name, sig := range map[string]syscall.Signal{"killed": syscall.SIGKILL, "terminal closed": syscall.SIGHUP} {
		t.Run(name, func(t *testing.T) {
			dir := hanging(t)
			self, err := os.Executable()
			must(t, err)
			must(t, os.Symlink(self, filepath.Join(dir, "app")))
			app := exec.Command(filepath.Join(dir, "app"))
			app.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			must(t, app.Start())
			until(t, "the helper runs its Python", func() bool { return exists(filepath.Join(dir, "child")) })
			if len(attachedIn(t, dir)) != 1 {
				t.Error("no image is attached")
			}
			must(t, syscall.Kill(-app.Process.Pid, sig)) // the whole session, as a closing terminal does
			_ = app.Wait()
			until(t, "the helper ends", func() bool { return exists(filepath.Join(dir, "helper-ended")) })
			checkGone(t, dir)
		})
	}
}

func checkGone(t *testing.T, dir string) {
	t.Helper()
	if a := waitDetached(t, func() []string { return attachedIn(t, dir) }); len(a) > 0 {
		t.Errorf("still attached: %v", a)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) > 0 {
		t.Errorf("the helper left %v", left)
	}
	var pid int
	b, _ := os.ReadFile(filepath.Join(dir, "child"))
	fmt.Sscan(string(b), &pid)
	if pid <= 1 {
		t.Error("its Python did not run")
	} else if syscall.Kill(pid, syscall.SIGKILL) == nil {
		t.Errorf("what the helper started still ran: %d", pid)
	}
}

func TestStoppingARecovery(t *testing.T) {
	dir := hanging(t)
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: step, Layer: "l"}}}
	j := work.Begin(t.Context(), plan, func(r *work.Run) error {
		return r.Step(step, func(ctx context.Context, rep *work.Report) error {
			self, _ := os.Executable()
			h, err := start(r, "", Files{Python: filepath.Join(dir, "python.tar.gz"), Livepatch: filepath.Join(dir, "livepatch.py")}, filepath.Join(dir, "sudo"), self)
			if err != nil {
				return err
			}
			err = h.Recovery(ctx, work.RecoveryRequest{BaseSystem: filepath.Join(dir, "BaseSystem.dmg"), Overlays: []string{filepath.Join(dir, "overlay")},
				Out: filepath.Join(dir, "prepared.dmg")}, rep)
			if attached := waitDetached(t, func() []string { return attachedIn(t, dir) }); len(attached) > 0 { // the answer comes after the cleanup
				return fmt.Errorf("answered with %v attached: %w", attached, err)
			}
			return err
		})
	})
	for !exists(filepath.Join(dir, "child")) { // its Python runs
		select {
		case <-j.Done():
			t.Fatal("it ended before its Python ran: ", everything(j.Wait()))
		case <-time.After(20 * time.Millisecond):
		}
	}
	j.Stop()
	err := j.Wait()
	if s := stopped(t, err); !errors.Is(err, work.ErrStopped) || !strings.Contains(s.What, "stopped") {
		t.Error(everything(err))
	}
	checkGone(t, dir)
	if exists(filepath.Join(dir, "prepared.dmg")) {
		t.Error("half a Recovery is left")
	}
}

func TestPins(t *testing.T) {
	if got := sum(t, filepath.Join(top(t), "tools/hao/src/livepatch.py")); got != livepatchSum {
		t.Errorf("tools/hao/src/livepatch.py changed: read what changed as something that runs as root, then set livepatchSum to %s", got)
	}
	for arch, row := range map[string]string{"arm64": "python_arm64", "amd64": "python_x86_64"} {
		b, err := os.ReadFile(filepath.Join(top(t), "pipeline/inputs/common", row))
		must(t, err)
		if !slices.Contains(strings.Fields(string(b)), pythonSums[arch]) {
			t.Errorf("the row %s has another Python", row)
		}
	}
}
