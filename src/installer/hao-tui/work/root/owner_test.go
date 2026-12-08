package root

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/charmbracelet/x/term"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The one test with the real sudo, which a person runs in a terminal: HAO_ROOT_TEST=1 and the files below. The helper is
// this test binary. It differs from hao's in one rule: instead of an external drive it may erase only the image file
// usb.img beside itself, and no drive at all. HAO_ROOT_TEST=dry does the same steps without root, with the false sudo.
func onlyTheTestImage(run runner, _ ...string) func(context.Context, *eraseRequest) string {
	return func(ctx context.Context, q *eraseRequest) string {
		self, err := os.Executable()
		if err != nil {
			return err.Error()
		}
		if why := notThisImage(ctx, run, q, filepath.Join(filepath.Dir(resolved(self)), "usb.img")); why != "" {
			return why
		}
		now, err := engine.IdentityOf(ctx, run, q.Disk)
		if err != nil || now.Path != q.Expect.Path || now.Size != q.Expect.Size || !slices.Equal(now.Partitions, q.Expect.Partitions) {
			return "it is not the image that was attached"
		}
		return ""
	}
}

func TestWithRealRoot(t *testing.T) {
	mode := os.Getenv("HAO_ROOT_TEST")
	if mode != "1" && mode != "dry" {
		t.Skip("a person runs this one")
	}
	dry, owner, ownerID, restricted := mode == "dry", "root:wheel", uint32(0), uint32(0x80000) // SF_RESTRICTED
	self, err := os.Executable()
	must(t, err)
	dir := filepath.Dir(resolved(self))
	files, base := Files{Python: os.Getenv("HAO_PYTHON"), Livepatch: os.Getenv("HAO_LIVEPATCH")}, os.Getenv("HAO_BASESYSTEM")
	begin := Start
	if dry { // the real BaseSystem is root's inside: a small one of this account stands in for it
		owner, ownerID, restricted = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), uint32(os.Getuid()), 0
		base = makeBase(t, dir)
		must(t, os.Symlink(self, filepath.Join(dir, "sudo")))
		must(t, os.Mkdir(filepath.Join(dir, "tmp"), 0o700))
		must(t, os.WriteFile(filepath.Join(dir, "mode"), []byte("allowed"), 0o600))
		begin = func(run *work.Run, why string, files Files) (work.Privileged, error) {
			return start(run, why, files, filepath.Join(dir, "sudo"), self)
		}
	}
	usb, out := filepath.Join(dir, "usb.img"), filepath.Join(dir, "prepared.dmg")
	letGo(t, dir)
	ok := func(format string, a ...any) { fmt.Printf("  ok   "+format+"\n", a...) }

	p := &person{}
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: step, Layer: "l", Weight: 1}}}
	j := work.Begin(t.Context(), plan, func(r *work.Run) error {
		return r.Step(step, func(ctx context.Context, rep *work.Report) error {
			target, err := AttachImage(r, usb, imageSize)
			if err != nil {
				return err
			}
			ok("made and attached %s as /dev/%s", usb, target.Disk)
			other, err := AttachImage(r, filepath.Join(dir, "other.img"), 64<<20)
			if err != nil {
				return err
			}
			h, err := begin(r, "to test hao's administrator helper", files)
			if err != nil {
				return err
			}
			ok("the helper runs (root: %v)", !dry)

			drive := target // as a drive: through the helper. The app's own check refuses an image, so the helper is asked directly
			c := h.(*client)
			q := &eraseRequest{Disk: other.Disk, Expect: other.Expect, Sources: []string{}, BootMB: 300}
			if _, err := c.ask(ctx, request{Op: opErase, Erase: q}, nil, nil); err == nil {
				return errors.New("the helper did not refuse another image")
			}
			ok("the helper refuses another image (/dev/%s)", other.Disk)
			q.Disk, q.Expect = target.Disk, target.Expect
			a, err := c.ask(ctx, request{Op: opErase, Erase: q}, nil, nil)
			if err != nil {
				return err
			}
			ok("the helper erased %s", usb)
			for _, v := range []work.Volume{a.Volumes.EFI, a.Volumes.Boot, a.Volumes.Kit} {
				if err := os.WriteFile(filepath.Join(v.Mount, "hao"), []byte("x"), 0o644); err != nil {
					return fmt.Errorf("this account cannot write to %s: %w", v.Mount, err)
				}
				ok("%s at %s can be written by this account", v.Device, v.Mount)
			}
			top, err := openVolume(a.Volumes.Kit)
			if err != nil {
				return err
			}
			ownerless := top.ownerless()
			top.Close()
			info, err := os.Stat(a.Volumes.Kit.Mount)
			if err != nil {
				return err
			}
			if !dry && ownerless || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Mode().Perm() != 0o755 {
				return fmt.Errorf("HAO keeps no owners, or is not this account's: %v %v", ownerless, info.Mode())
			}
			ok("HAO keeps owners (%v) and belongs to this account, mode 0755", !ownerless)
			drive.Image = ""
			if err := h.Eject(ctx, drive); err != nil {
				return err
			}
			if devs := devicesNow(t, usb); len(devs) > 0 {
				return fmt.Errorf("the helper did not eject it: %v", devs)
			}
			ok("ejected")

			tool := makeOverlay(t, dir, owner, map[string]any{"usr/local/hao-link": map[string]any{"target": "ssdtools/a tool", "owner": owner}})
			b, err := os.ReadFile(filepath.Join(tool, "manifest.json"))
			if err != nil {
				return err
			}
			if !dry {
				b = []byte(strings.Replace(string(b), `"mode":"0750"`, `"mode":"0750","flags":["restricted"]`, 1))
			}
			if err := os.WriteFile(filepath.Join(tool, "manifest.json"), b, 0o644); err != nil {
				return err
			}
			if err := h.Recovery(ctx, work.RecoveryRequest{BaseSystem: base, Overlays: []string{tool}, Out: out}, rep); err != nil {
				return err
			}
			ok("prepared %s", out)
			if dry && os.Getenv("HAO_BASESYSTEM") != "" { // the real one, as far as it goes without root: nothing installed in it
				if err := h.Recovery(ctx, work.RecoveryRequest{BaseSystem: os.Getenv("HAO_BASESYSTEM"), Out: filepath.Join(dir, "plain.dmg")}, rep); err != nil {
					return err
				}
				ok("the real BaseSystem unpacked, grown, mounted and compressed again")
			}
			return nil
		})
	})
	ask := make(chan struct{})
	go func() {
		defer close(ask)
		for batch := range j.Events() {
			for _, e := range batch {
				switch e := e.(type) {
				case *work.Ask:
					if e.Wrong != "" {
						fmt.Println("  " + e.Wrong)
					}
					fmt.Print("  Your password, " + e.Text + " (Return alone stops): ")
					b, err := term.ReadPassword(os.Stdin.Fd())
					fmt.Println()
					if err != nil || len(b) == 0 {
						e.Cancel()
					} else {
						e.Answer(b)
					}
				case work.Line:
					if e.Level != work.Info || strings.HasPrefix(e.Text, "$ ") {
						fmt.Println("       " + e.Text)
					}
					p.said = append(p.said, e.Text)
				}
			}
		}
	}()
	err = j.Wait()
	<-ask
	must(t, err)
	look(t, dir, out, func(mount string) {
		for file, flag := range map[string]uint32{"usr/local/ssdtools/a tool": restricted, "usr/local/hao-link": 0} {
			info, err := os.Lstat(filepath.Join(mount, file))
			must(t, err)
			st := info.Sys().(*syscall.Stat_t)
			if st.Uid != ownerID || !dry && st.Gid != 0 || st.Flags&0x80000 != flag || info.Mode().IsRegular() && info.Mode().Perm() != 0o750 {
				t.Errorf("%s: owner %d:%d, flags %x, %v", file, st.Uid, st.Gid, st.Flags, info.Mode())
			}
		}
	})
	if !t.Failed() {
		ok("in the Recovery: files of %s, with their mode and flags", owner)
	}
	left, err := filepath.Glob("/private/tmp/hao-recovery-*")
	if must(t, err); len(left) > 0 {
		t.Errorf("the helper left %v", left)
	} else {
		ok("nothing is left attached or in /private/tmp")
	}
}
