package kdk

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// step runs FN as a job of one step and returns how the step ended, its last progress and the job's error. SEE gets every
// progress and the job.
func step(t *testing.T, fn func(context.Context, *work.Report) error, see func(work.Progress, *work.Job)) (work.End, work.Progress, error) {
	t.Helper()
	j := work.Begin(t.Context(), work.Plan{Steps: []work.Step{{ID: "x", Name: "x"}}}, func(r *work.Run) error { return r.Step("x", fn) })
	var end work.End
	var last work.Progress
	for batch := range j.Events() {
		for _, e := range batch {
			switch e := e.(type) {
			case work.End:
				end = e
			case work.Progress:
				if last = e; see != nil {
					see(e, j)
				}
			}
		}
	}
	return end, last, j.Wait()
}

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func hexSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// item is one entry of a test payload: a folder (mode with fs.ModeDir), a link (with fs.ModeSymlink, data its target) or
// a file. Entries with the same ino above 0 are one file.
type item struct {
	name string
	mode fs.FileMode
	data string
	ino  int
}

// cpio is the payload of a package as Apple writes it: the old character format, names from "./".
func cpio(items []item) []byte {
	var b bytes.Buffer
	links := map[int]int{}
	for _, it := range items {
		links[it.ino]++
	}
	put := func(i int, it item) {
		kind, ino, nlink := 0o100000, 1000+i, 1
		switch {
		case it.mode.IsDir():
			kind, nlink = 0o040000, 2
		case it.mode&fs.ModeSymlink != 0:
			kind = 0o120000
		case it.ino > 0:
			ino, nlink = it.ino, links[it.ino]
		}
		fmt.Fprintf(&b, "070707%06o%06o%06o%06o%06o%06o%06o%011o%06o%011o%s\x00%s",
			1, ino, kind|int(it.mode.Perm()), 0, 0, nlink, 0, 1700000000, len(it.name)+1, len(it.data), it.name, it.data)
	}
	for i, it := range items {
		put(i, it)
	}
	put(0, item{name: "TRAILER!!!"})
	return b.Bytes()
}

// pbzx wraps B in Apple's chunked compression, each chunk stored as it is (a chunk as long as its content is not xz).
func pbzx(b []byte) []byte {
	const block = 1 << 24
	out := binary.BigEndian.AppendUint64([]byte("pbzx"), block)
	for len(b) > 0 {
		n := min(len(b), block)
		out = binary.BigEndian.AppendUint64(out, uint64(n))
		out = binary.BigEndian.AppendUint64(out, uint64(n))
		out, b = append(out, b[:n]...), b[n:]
	}
	return out
}

// xar is an installer package with MEMBERS (path, bytes; a path's folders must come before it) stored as they are, or
// each compressed when STYLE is not the plain one.
func xar(style string, members ...[2]string) []byte {
	var heap bytes.Buffer
	var toc strings.Builder
	toc.WriteString(`<?xml version="1.0" encoding="UTF-8"?><xar><toc><checksum style="none"><size>0</size><offset>0</offset></checksum>`)
	var open []string
	for i, m := range members {
		parts := strings.Split(m[0], "/")
		for len(open) > 0 && (len(open) >= len(parts) || !slices.Equal(open, parts[:len(open)])) {
			toc.WriteString("</file>")
			open = open[:len(open)-1]
		}
		for len(open) < len(parts)-1 {
			fmt.Fprintf(&toc, `<file id="d%d%d"><name>%s</name><type>directory</type>`, i, len(open), parts[len(open)])
			open = append(open, parts[len(open)])
		}
		data := []byte(m[1])
		if style != plain {
			var z bytes.Buffer
			w := zlib.NewWriter(&z)
			w.Write(data)
			w.Close()
			data = z.Bytes()
		}
		fmt.Fprintf(&toc, `<file id="%d"><name>%s</name><type>file</type><data><offset>%d</offset><length>%d</length><size>%d</size><encoding style="%s"/></data></file>`,
			i, parts[len(parts)-1], heap.Len(), len(data), len(m[1]), style)
		heap.Write(data)
	}
	toc.WriteString(strings.Repeat("</file>", len(open)) + "</toc></xar>")
	var packed bytes.Buffer
	w := zlib.NewWriter(&packed)
	w.Write([]byte(toc.String()))
	w.Close()
	out := []byte("xar!")
	out = binary.BigEndian.AppendUint16(out, 28)
	out = binary.BigEndian.AppendUint16(out, 1)
	out = binary.BigEndian.AppendUint64(out, uint64(packed.Len()))
	out = binary.BigEndian.AppendUint64(out, uint64(toc.Len()))
	out = binary.BigEndian.AppendUint32(out, 0)
	return append(append(out, packed.Bytes()...), heap.Bytes()...)
}

const plain = "application/octet-stream"

const dir = fs.ModeDir

// kit is a small Kernel Debug Kit's payload: what is used, with every kind of entry, and what is not.
var kit = []item{
	{name: ".", mode: dir | 0o755},
	{name: "./KDK_ReadMe.rtfd", mode: dir | 0o755},
	{name: "./KDK_ReadMe.rtfd/TXT.rtf", mode: 0o644, data: "read me"},
	{name: "./System", mode: dir | 0o755},
	{name: "./System/Library", mode: dir | 0o755},
	{name: "./System/Library/CoreServices", mode: dir | 0o755},
	{name: "./System/Library/CoreServices/Other.plist", mode: 0o644, data: "other"},
	{name: "./System/Library/CoreServices/SystemVersion.plist", mode: 0o644, data: "<plist>25G342</plist>"},
	{name: "./System/Library/Extensions", mode: dir | 0o755},
	{name: "./System/Library/Extensions/A.kext", mode: dir | 0o755},
	{name: "./System/Library/Extensions/A.kext/Contents", mode: dir | 0o750},
	{name: "./System/Library/Extensions/A.kext/Contents/Info.plist", mode: 0o444, data: "<plist>A</plist>"},
	{name: "./System/Library/Extensions/A.kext/Contents/MacOS", mode: dir | 0o755},
	{name: "./System/Library/Extensions/A.kext/Contents/MacOS/A", mode: 0o755, data: "\xcf\xfa\xed\xfe A", ino: 7},
	{name: "./System/Library/Extensions/A.kext/Contents/MacOS/A2", mode: 0o755, data: "\xcf\xfa\xed\xfe A", ino: 7},
	{name: "./System/Library/Extensions/A.kext/Contents/Empty", mode: 0o600},
	{name: "./System/Library/Extensions/A.kext/Current", mode: fs.ModeSymlink | 0o755, data: "Contents/MacOS"},
	{name: "./System/Library/Extensions/B.kext", mode: dir | 0o755},
	{name: "./System/Library/Extensions/B.kext/B", mode: 0o644, data: strings.Repeat("B", 70000)},
	{name: "./System/Library/Extensions2", mode: dir | 0o755},
	{name: "./System/Library/Extensions2/x", mode: 0o644, data: "x"},
	{name: "./System/Library/Kernels", mode: dir | 0o755},
	{name: "./System/Library/Kernels/kernel", mode: 0o755, data: "kernel"},
}

// made is what Expand makes of kit: path, mode and content or link.
var made = []string{
	". drwxr-xr-x",
	"System drwxr-xr-x",
	"System/Library drwxr-xr-x",
	"System/Library/CoreServices drwxr-xr-x",
	"System/Library/CoreServices/SystemVersion.plist -rw-r--r-- <plist>25G342</plist>",
	"System/Library/Extensions drwxr-xr-x",
	"System/Library/Extensions/A.kext drwxr-xr-x",
	"System/Library/Extensions/A.kext/Contents drwxr-x---",
	"System/Library/Extensions/A.kext/Contents/Empty -rw------- ",
	"System/Library/Extensions/A.kext/Contents/Info.plist -r--r--r-- <plist>A</plist>",
	"System/Library/Extensions/A.kext/Contents/MacOS drwxr-xr-x",
	"System/Library/Extensions/A.kext/Contents/MacOS/A -rwxr-xr-x \xcf\xfa\xed\xfe A",
	"System/Library/Extensions/A.kext/Contents/MacOS/A2 -rwxr-xr-x \xcf\xfa\xed\xfe A",
	"System/Library/Extensions/A.kext/Current L Contents/MacOS",
	"System/Library/Extensions/B.kext drwxr-xr-x",
	"System/Library/Extensions/B.kext/B -rw-r--r-- " + strings.Repeat("B", 70000),
}

func tree(t *testing.T, top string) (out []string) {
	t.Helper()
	err := filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, name)
		switch {
		case d.IsDir():
			out = append(out, rel+" "+st.Mode().String())
		case d.Type()&fs.ModeSymlink != 0:
			to, err := os.Readlink(name)
			out = append(out, rel+" L "+to)
			return err
		default:
			b, err := os.ReadFile(name)
			out = append(out, rel+" "+st.Mode().String()+" "+string(b))
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// newConfig is a Config whose image is the file IMAGE, opened as a folder that holds FILES.
func newConfig(t *testing.T, image []byte, files map[string][]byte) Config {
	t.Helper()
	top := t.TempDir()
	c := Config{Image: filepath.Join(top, "kdk.dmg"), Pin: apple27.Pin{SHA256: hexSum(image)}, Work: filepath.Join(top, "work"),
		Out: filepath.Join(top, "out", "kdk")}
	inside := filepath.Join(top, "inside")
	for _, d := range []string{c.Work, filepath.Dir(c.Out), inside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(c.Image, image, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(inside, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c.mounted = func(_ context.Context, _ *work.Report, dir, image string, fn func(*os.Root) error) error {
		if b, err := os.ReadFile(image); err != nil || filepath.Dir(filepath.Dir(image)) != c.Work || hexSum(b) != c.Pin.SHA256 {
			t.Errorf("opened %s, which is not the checked copy: %v", image, err)
		}
		root, err := os.OpenRoot(inside)
		if err != nil {
			return err
		}
		defer root.Close()
		return fn(root)
	}
	return c
}

func kitPackage(payload []byte) map[string][]byte {
	return map[string][]byte{packageName: xar(plain, [2]string{"Distribution", "<installer-gui-script/>"},
		[2]string{"KDK_SDK.pkg/Payload", "sdk"}, [2]string{"KDK.pkg/Bom", "bom"}, [2]string{"KDK.pkg/Payload", string(payload)})}
}

// nothing checks that a step that did not end well left nothing.
func nothing(t *testing.T, c Config) {
	t.Helper()
	if left := slices.Concat(names(t, c.Work), names(t, filepath.Dir(c.Out))); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestExpand(t *testing.T) {
	for name, payload := range map[string][]byte{"cpio": cpio(kit), "pbzx": pbzx(cpio(kit)), "copied": cpio(kit)} {
		t.Run(name, func(t *testing.T) {
			c := newConfig(t, []byte("the image"), kitPackage(payload))
			if name == "copied" { // a volume that cannot share: the image is copied, and checked as it is
				c.clone = func(string, string) error { return syscall.ENOTSUP }
			}
			end, last, err := step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, func(p work.Progress, _ *work.Job) {
				if p.Done > p.Total {
					t.Errorf("%s: %d of %d", p.Phase, p.Done, p.Total)
				}
			})
			if err != nil || !end.State.OK() {
				t.Fatal(end.State, err)
			}
			if got := tree(t, c.Out); !slices.Equal(got, made) {
				t.Errorf("made\n%.2000q\nwant\n%.2000q", got, made)
			}
			macos := filepath.Join(c.Out, Extensions, "A.kext/Contents/MacOS")
			if a, b := stat(t, macos+"/A"), stat(t, macos+"/A2"); !os.SameFile(a, b) {
				t.Error("two names of one file were made two files")
			}
			if last.Phase != "unpacking" || last.Done != int64(len(payload)) || last.Done != last.Total || last.Fraction != 1 {
				t.Errorf("at the end %s: %d of %d (%v); the payload has %d", last.Phase, last.Done, last.Total, last.Fraction, len(payload))
			}
			if left := slices.Concat(names(t, c.Work), names(t, filepath.Dir(c.Out))); !slices.Equal(left, []string{"kdk"}) {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func stat(t *testing.T, name string) os.FileInfo {
	t.Helper()
	st, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// An image made by hdiutil is attached, read and detached.
func TestExpandFromAnImage(t *testing.T) {
	if os.Getenv("HAO_IMAGE_TESTS") != "1" {
		t.Skip("attaches disk images: HAO_IMAGE_TESTS=1")
	}
	top := t.TempDir()
	src := filepath.Join(top, "src")
	if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, packageName), kitPackage(pbzx(cpio(kit)))[packageName], 0o644)); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(top, "kit.dmg")
	if b, err := exec.Command("/usr/bin/hdiutil", "makehybrid", "-quiet", "-hfs", "-default-volume-name", "hao test", "-o", image, src).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil makehybrid: %v: %s", err, b)
	}
	b, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Image: image, Pin: apple27.Pin{SHA256: hexSum(b)}, Work: filepath.Join(top, "work"), Out: filepath.Join(top, "out", "kdk")}
	if err := errors.Join(os.Mkdir(c.Work, 0o700), os.Mkdir(filepath.Dir(c.Out), 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, nil); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, c.Out); !slices.Equal(got, made) {
		t.Errorf("made\n%.2000q\nwant\n%.2000q", got, made)
	}
	if left, on := names(t, c.Work), attachedUnder(t, top); len(left) != 0 || len(on) != 0 {
		t.Errorf("left in the work folder: %v; attached: %v", left, on)
	}

	// An image that is not one: nothing is attached, and the person is told.
	c.Image = filepath.Join(src, packageName)
	b, _ = os.ReadFile(c.Image)
	c.Pin.SHA256, c.Out = hexSum(b), filepath.Join(top, "out", "second")
	_, _, err = step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, nil)
	var s *work.Stop
	if !errors.As(err, &s) || s.What != "the Kernel Debug Kit's image could not be opened" {
		t.Errorf("not an image: %v", err)
	}
	if left, on := slices.Concat(names(t, c.Work), names(t, filepath.Dir(c.Out))), attachedUnder(t, top); !slices.Equal(left, []string{"kdk"}) || len(on) != 0 {
		t.Errorf("left: %v; attached: %v", left, on)
	}
}

func TestRefusals(t *testing.T) {
	without := func(name string) []item {
		return slices.DeleteFunc(slices.Clone(kit), func(it item) bool { return strings.HasPrefix(it.name, name) })
	}
	good := kitPackage(cpio(kit))
	for name, tc := range map[string]struct {
		files  map[string][]byte
		change func(*Config)
		what   string
		why    string
	}{
		"another file": {files: good, change: func(c *Config) { c.Pin.SHA256 = hexSum(nil) },
			what: "the Kernel Debug Kit is not the file this release expects", why: "the checksum is different"},
		"no checksum": {files: good, change: func(c *Config) { c.Pin.SHA256 = "" },
			what: "the Kernel Debug Kit has no checksum to be checked against"},
		"no image": {files: good, change: func(c *Config) { c.Image += ".not" }, what: notRead, why: "no such file"},
		"the folder is there": {files: good, change: func(c *Config) { os.Mkdir(c.Out, 0o755) },
			what: "the folder for the Kernel Debug Kit's files is there already"},
		"no package":       {files: map[string][]byte{"Other.pkg": good[packageName]}, what: lacksWhat, why: packageName},
		"not a package":    {files: map[string][]byte{packageName: []byte(strings.Repeat("not a xar ", 10))}, what: lacksWhat, why: "it is not an installer package"},
		"a cut package":    {files: map[string][]byte{packageName: good[packageName][:len(good[packageName])-10]}, what: lacksWhat, why: "is not all there"},
		"no payload":       {files: map[string][]byte{packageName: xar(plain, [2]string{"KDK.pkg/Bom", "bom"})}, what: lacksWhat, why: "the package has no KDK.pkg/Payload"},
		"a packed payload": {files: map[string][]byte{packageName: xar("application/x-gzip", [2]string{"KDK.pkg/Payload", string(cpio(kit))})}, what: lacksWhat, why: "packed in a way hao does not know"},
		"not a payload":    {files: kitPackage([]byte(strings.Repeat("not cpio ", 100))), what: notExpanded, why: "aa:"},
		"no extensions":    {files: kitPackage(cpio(without("./System/Library/Extensions/"))), what: lacksWhat, why: "no kernel extensions"},
		"no version":       {files: kitPackage(cpio(without("./System/Library/CoreServices/S"))), what: lacksWhat},
		"aa fails":         {files: good, change: func(c *Config) { c.aa = "/usr/bin/false" }, what: notExpanded, why: "aa: exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newConfig(t, []byte("the image"), tc.files)
			if tc.change != nil {
				tc.change(&c)
			}
			end, _, err := step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, nil)
			var s *work.Stop
			if !errors.As(err, &s) || end.State.OK() || s.What != tc.what || !strings.Contains(s.Why, tc.why) || s.Left == "" || len(s.Do) == 0 {
				t.Fatalf("%v: %#v", end.State, err)
			}
			if name == "the folder is there" {
				if err := os.Remove(c.Out); err != nil {
					t.Error("the folder that was there:", err)
				}
			}
			nothing(t, c)
		})
	}
}

const lacksWhat = "the Kernel Debug Kit lacks something hao needs"

// Stopped while aa runs: the step ends at once and leaves nothing.
func TestStoppedWhileUnpacking(t *testing.T) {
	c := newConfig(t, []byte("the image"), kitPackage(cpio(kit)))
	up := filepath.Join(filepath.Dir(c.Work), "up")
	c.aa = filepath.Join(filepath.Dir(c.Work), "aa")
	if err := os.WriteFile(c.aa, []byte("#!/bin/sh\ntouch '"+up+"'\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var asked time.Time
	j := work.Begin(t.Context(), work.Plan{Steps: []work.Step{{ID: "x"}}}, func(r *work.Run) error {
		return r.Step("x", func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) })
	})
	for {
		if _, err := os.Lstat(up); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	asked = time.Now()
	j.Stop()
	if err := j.Wait(); !errors.Is(err, work.ErrStopped) || time.Since(asked) > 10*time.Second {
		t.Fatalf("%v after %v", err, time.Since(asked))
	}
	nothing(t, c)
}
