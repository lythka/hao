package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao/core/diskio"
	coreplist "github.com/lythka/hao/core/plist"
	"howett.net/plist"
)

// world stands in for macOS's image and volume tools in a test: an image file is a file that starts with a name, and
// the files of its volume are a folder of that name. Attaching copies the folder to the mount point; detaching a
// writable image copies it back. Nothing here needs root or changes a real volume.
type world struct {
	mu       sync.Mutex
	t        *testing.T
	volumes  string            // one folder per image, by the image's name
	attached map[string]string // device -> image file
	mounts   map[string]string // device -> mount point
	writable map[string]bool
	sealed   map[string]bool
	next     int
	log      []string
	// fail stops the command with this number with an error; -1 for none
	fail int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return &world{t: t, volumes: t.TempDir(), attached: map[string]string{}, mounts: map[string]string{}, writable: map[string]bool{},
		sealed: map[string]bool{}, fail: -1}
}

// image makes the image file PATH with the files FILES (name -> content; a content that starts with "->" is a link).
func (w *world) image(path string, files map[string]string) {
	w.t.Helper()
	name := fmt.Sprintf("image-%d-%s", len(w.log)+w.next, filepath.Base(path))
	w.next++
	if err := os.WriteFile(path, []byte(name+"\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	dir := filepath.Join(w.volumes, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	for rel, body := range files {
		put(w.t, filepath.Join(dir, rel), body)
	}
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if target, ok := strings.CutPrefix(body, "->"); ok {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// volume is the folder with the files of the image file at PATH.
func (w *world) volume(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	name, _, _ := strings.Cut(string(data[:min(len(data), 200)]), "\n")
	if !strings.HasPrefix(name, "image-") {
		return ""
	}
	return filepath.Join(w.volumes, name)
}

func copyDir(from, to string) error {
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		target := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		st, _ := d.Info()
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return err
		}
		return os.Chmod(target, st.Mode().Perm()|st.Mode()&(os.ModeSetuid|os.ModeSetgid))
	})
}

func empty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (w *world) apple(_ context.Context, tool string, args ...string) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := filepath.Base(tool) + " " + strings.Join(args, " ")
	n := len(w.log)
	w.log = append(w.log, line)
	if n == w.fail {
		return nil, fmt.Errorf("%s: failed for the test", line)
	}
	last := args[len(args)-1]
	switch filepath.Base(tool) {
	case "hdiutil":
		switch args[0] {
		case "attach":
			device := fmt.Sprintf("/dev/disk%d", 90+len(w.attached)+w.next)
			w.next++
			w.attached[device] = last
			entity := map[string]any{"dev-entry": device, "content-hint": "41504653-0000-11AA-AA11-00306543ECAC"}
			if i := slices.Index(args, "-mountpoint"); i >= 0 {
				volume := w.volume(last)
				if volume == "" {
					delete(w.attached, device)
					return nil, errors.New("attach failed - image not recognized")
				}
				w.mounts[device], w.writable[device] = args[i+1], !slices.Contains(args, "-readonly")
				if err := copyDir(volume, args[i+1]); err != nil {
					return nil, err
				}
			}
			return plist.Marshal(map[string]any{"system-entities": []any{entity}}, plist.XMLFormat)
		case "info":
			var images []any
			for device, image := range w.attached {
				entity := map[string]any{"dev-entry": device}
				if mount, ok := w.mounts[device]; ok {
					entity["mount-point"] = mount
				}
				// macOS may spell an image's path another way than the step did: a mounted one is known by its mount point
				images = append(images, map[string]any{"image-path": w.spelled(image, mount(w, device)), "system-entities": []any{entity}})
			}
			return plist.Marshal(map[string]any{"images": images}, plist.XMLFormat)
		case "detach":
			for device, mount := range w.mounts { // hdiutil takes a mount point as well as a device
				if mount == last {
					last = device
				}
			}
			image, ok := w.attached[last]
			if !ok {
				return nil, errors.New("detach: no such device " + last)
			}
			if mount, ok := w.mounts[last]; ok {
				if w.writable[last] {
					if err := errors.Join(empty(w.volume(image)), copyDir(mount, w.volume(image))); err != nil {
						return nil, err
					}
				}
				if err := empty(mount); err != nil {
					return nil, err
				}
			}
			delete(w.attached, last)
			delete(w.mounts, last)
			return nil, nil
		}
	case "newfs_apfs":
		image := w.attached[last]
		name := "image-new-" + fmt.Sprint(len(w.log)) + "-" + filepath.Base(image)
		f, err := os.OpenFile(image, os.O_WRONLY, 0)
		if err != nil {
			return nil, err
		}
		_, err = f.WriteAt([]byte(name+"\n"), 0)
		f.Close()
		return nil, errors.Join(err, os.MkdirAll(filepath.Join(w.volumes, name), 0o755))
	case "apfs_prepare_cryptex":
		w.sealed[w.attached[last]] = true
		return []byte("made the tree\nRoot hash: 1234\n"), nil
	case "diskutil":
		if args[0] == "info" {
			return plist.Marshal(map[string]any{"VolumeName": "Cryptex", "Sealed": w.sealed[w.attached[last]]}, plist.XMLFormat)
		}
		return nil, nil
	case "ditto":
		from, to := args[len(args)-2], last
		if st, err := os.Stat(from); err == nil && st.IsDir() {
			return nil, copyDir(from, to)
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(to, data, 0o644)
	case "cp":
		from, to := args[len(args)-2], last
		if args[0] == "-a" {
			link, err := os.Readlink(from)
			if err != nil {
				return nil, err
			}
			return nil, os.Symlink(link, to)
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(to, data, 0o644)
	case "chflags":
		return nil, nil
	case "sw_vers":
		return []byte("25G83\n"), nil
	}
	return nil, errors.New("the test has no answer for: " + line)
}

func (w *world) tools() Tools {
	return Tools{DMG: testDMG{run: w.apple}, Apple: w.apple, shrink: func(int64) int64 { return 1 << 20 }, Say: func(s string) {
		w.mu.Lock()
		w.log = append(w.log, "say "+s)
		w.mu.Unlock()
	}}
}

// testDMG implements diskio.DMG on top of a test command runner so producers/cryptex/seal
// unit tests remain standalone (GOWORK=off) without importing disk/dmg.
type testDMG struct{ run command }

var _ diskio.DMG = testDMG{}

func (d testDMG) plistCmd(ctx context.Context, name string, args ...string) (coreplist.Dict, error) {
	b, err := d.run(ctx, name, args...)
	if err != nil {
		return nil, err
	}
	var v map[string]any
	_, err = plist.Unmarshal(b, &v)
	return coreplist.Dict(v), err
}

func (d testDMG) Attach(ctx context.Context, image, dir string, writable bool) (func() error, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	args := []string{"attach"}
	if !writable {
		args = append(args, "-readonly")
	}
	end := func(what string) error {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, err := d.run(dctx, "/usr/bin/hdiutil", "detach", what)
		return err
	}
	attached, err := d.plistCmd(ctx, "/usr/bin/hdiutil", append(args, "-nobrowse", "-owners", "on", "-mountpoint", dir, "-plist", image)...)
	if err != nil {
		return nil, errors.Join(err, os.Remove(dir))
	}
	device := ""
	if entries := attached.List("system-entities"); len(entries) > 0 {
		device = coreplist.AsDict(entries[0]).Str("dev-entry")
	}
	listed, err := d.plistCmd(ctx, "/usr/bin/hdiutil", "info", "-plist")
	if err == nil && !strings.HasPrefix(device, "/dev/") || err == nil && !testMountedHere(listed, device, dir) &&
		!slices.Contains(testImageDevices(listed, image), strings.TrimPrefix(device, "/dev/")) {
		err = fmt.Errorf("cannot establish that %s belongs to %s", device, image)
	}
	if err != nil {
		if e := end(dir); e != nil {
			return nil, errors.Join(err, e)
		}
		return nil, errors.Join(err, os.Remove(dir))
	}
	return func() error { return end(device) }, nil
}

func (d testDMG) AttachReadOnly(ctx context.Context, image, dir string, _ ...string) (func() error, error) {
	return d.Attach(ctx, image, dir, false)
}

func (d testDMG) EnableOwnership(ctx context.Context, device string) error {
	_, err := d.run(ctx, "/usr/sbin/diskutil", "enableOwnership", device)
	return err
}

func (d testDMG) withRaw(ctx context.Context, image string, body func(string, []any, []string) error) (err error) {
	image, err = filepath.Abs(image)
	if err != nil {
		return err
	}
	attached, err := d.plistCmd(ctx, "/usr/bin/hdiutil", "attach", "-nomount", "-plist", "-imagekey", "diskimage-class=CRawDiskImage", image)
	if err != nil {
		return err
	}
	entries := attached.List("system-entities")
	if len(entries) == 0 {
		return errors.New("attachment has no devices")
	}
	whole := coreplist.AsDict(entries[0]).Str("dev-entry")
	devices, err := d.plistCmd(ctx, "/usr/bin/hdiutil", "info", "-plist")
	if err != nil {
		if strings.HasPrefix(whole, "/dev/") {
			_, e := d.run(context.WithoutCancel(ctx), "/usr/bin/hdiutil", "detach", whole)
			err = errors.Join(err, e)
		}
		return err
	}
	ours := testImageDevices(devices, image)
	if !strings.HasPrefix(whole, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(whole, "/dev/")) {
		return fmt.Errorf("cannot establish that %s belongs to %s", whole, image)
	}
	defer func() {
		_, e := d.run(context.WithoutCancel(ctx), "/usr/bin/hdiutil", "detach", whole)
		err = errors.Join(err, e)
	}()
	return body(whole, entries, ours)
}

func (d testDMG) CreateCryptex(ctx context.Context, image string, size int64, like string) (err error) {
	const mib = 1 << 20
	if size <= 0 || size > (1<<63-1)-(mib-1) {
		return errors.New("invalid cryptex size")
	}
	st, err := os.Stat(like)
	if err != nil {
		return err
	}
	meta := st.Sys().(*syscall.Stat_t)
	info, err := d.plistCmd(ctx, "/usr/sbin/diskutil", "info", "-plist", like)
	if err != nil {
		return err
	}
	volume := info.Str("VolumeName")
	if volume == "" {
		return errors.New("reference cryptex has no volume name")
	}
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	err = f.Truncate((size + mib - 1) / mib * mib)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = d.withRaw(ctx, image, func(whole string, _ []any, _ []string) error {
		_, err := d.run(ctx, "/System/Library/Filesystems/apfs.fs/Contents/Resources/newfs_apfs", "-i", "-U", fmt.Sprint(meta.Uid), "-G", fmt.Sprint(meta.Gid), "-v", volume, whole)
		return err
	})
	if err != nil {
		err = errors.Join(err, os.Remove(image))
	}
	return err
}

func (d testDMG) SealCryptex(ctx context.Context, image string) (line string, err error) {
	err = d.withRaw(ctx, image, func(_ string, entries []any, ours []string) error {
		var vol string
		for _, v := range entries {
			e := coreplist.AsDict(v)
			if strings.HasPrefix(e.Str("content-hint"), "41504653") {
				vol = e.Str("dev-entry")
			}
		}
		if !strings.HasPrefix(vol, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(vol, "/dev/")) {
			return errors.New("no verified APFS cryptex volume")
		}
		b, err := d.run(ctx, "/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex", vol)
		if err != nil {
			return err
		}
		v, err := d.plistCmd(ctx, "/usr/sbin/diskutil", "info", "-plist", vol)
		if err != nil {
			return err
		}
		if v["Sealed"] != true && v["Sealed"] != "Yes" {
			return fmt.Errorf("%s did not seal", image)
		}
		output := strings.TrimSpace(string(b))
		for l := range strings.SplitSeq(output, "\n") {
			if strings.Contains(strings.ToLower(l), "root hash") {
				line = l
				return nil
			}
		}
		line = output[max(0, len(output)-200):]
		return nil
	})
	return line, err
}

var testDeviceRe = regexp.MustCompile(`^/dev/disk[0-9]{1,4}(s[0-9]{1,4})*$`)

func testMountedHere(listed coreplist.Dict, device, dir string) bool {
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for _, i := range listed.List("images") {
		has, here := false, false
		for _, e := range coreplist.AsDict(i).List("system-entities") {
			entity := coreplist.AsDict(e)
			has = has || entity.Str("dev-entry") == device
			if at := entity.Str("mount-point"); at != "" {
				if real, err := filepath.EvalSymlinks(at); err == nil && real == want {
					here = true
				}
			}
		}
		if has && here {
			return true
		}
	}
	return false
}

func testImageDevices(info coreplist.Dict, image string) []string {
	want := testResolvedPath(image)
	var devs []string
	for _, i := range info.List("images") {
		row := coreplist.AsDict(i)
		if testResolvedPath(row.Str("image-path")) != want {
			continue
		}
		for _, e := range row.List("system-entities") {
			if dev := coreplist.AsDict(e).Str("dev-entry"); testDeviceRe.MatchString(dev) {
				devs = append(devs, strings.TrimPrefix(dev, "/dev/"))
			}
		}
	}
	return devs
}

func testResolvedPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mount(w *world, device string) bool { _, ok := w.mounts[device]; return ok }

// spelled is the image's path as the stand-in reports it: another spelling for a mounted image.
func (w *world) spelled(image string, mounted bool) string {
	if mounted {
		return "/another/spelling/of" + image
	}
	return image
}
