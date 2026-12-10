package apple27

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

const testKey = "base64:AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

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

func hexSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func put(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, b, mode)); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// images are the decrypted images of the test's restore image.
func images() map[string][]byte {
	return map[string][]byte{"filesystem": bytes.Repeat([]byte("system "), 800_000), "os": bytes.Repeat([]byte("os "), 1000),
		"app": []byte("app"), "rosetta": bytes.Repeat([]byte("rosetta"), 900), "basesystem": []byte("recovery")}
}

// encrypted is B as Apple ships an image. macOS's own aea makes it.
func encrypted(t *testing.T, b []byte) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "aea") // aea cannot write an archive to a pipe
	cmd := exec.Command("/usr/bin/aea", "encrypt", "-profile", "1", "-key-value", testKey, "-o", file)
	cmd.Stdin = bytes.NewReader(b)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// setup makes a small restore image and an ipsw tool that is a shell script: KEY is what it does when asked for a key.
func setup(t *testing.T, key string, change func(identities []any) []any) (Config, map[string]any) {
	t.Helper()
	dir := t.TempDir()
	im, comp := images(), map[string]any{}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, r := range append(slices.Clone(userspace), baseSystem) {
		name, data, method := r.name+"-1.dmg", im[r.name], zip.Deflate
		if r.name != "app" && r.name != "rosetta" {
			name, data, method = name+".aea", encrypted(t, data), zip.Store
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		comp[r.key] = map[string]any{"Info": map[string]any{"Path": name}, "Digest": []byte(r.name)}
	}
	id := map[string]any{"Info": map[string]any{"DeviceClass": Board, "Variant": variant}, "Manifest": comp}
	ids := []any{map[string]any{"Info": map[string]any{"DeviceClass": Board, "Variant": "Customer Upgrade Install (IPSW)"}}, id}
	if change != nil {
		ids = change(ids)
	}
	m, err := plist.Marshal(map[string]any{"BuildIdentities": ids, "ProductBuildVersion": "26B131", "ProductVersion": "27.2.1"}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := z.Create(manifest)
	_, _ = w.Write(m)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "x.ipsw"), b.Bytes(), 0o644)

	script := "#!/bin/sh\n[ \"$1\" = version ] && { echo 'Version: " + ToolVersion + ", BuildCommit: 0'; exit; }\n" + key + "\n"
	var a bytes.Buffer
	g := gzip.NewWriter(&a)
	tw := tar.NewWriter(g)
	_ = tw.WriteHeader(&tar.Header{Name: "README.md", Typeflag: tar.TypeReg})
	_ = tw.WriteHeader(&tar.Header{Name: "ipsw", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(script))})
	_, _ = tw.Write([]byte(script))
	if err := errors.Join(tw.Close(), g.Close()); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "ipsw.tar.gz"), a.Bytes(), 0o644)
	workdir := filepath.Join(dir, "work")
	if err := os.Mkdir(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Config{IPSW: filepath.Join(dir, "x.ipsw"), IPSWPin: Pin{hexSum(b.Bytes()), int64(b.Len())},
		Tool: filepath.Join(dir, "ipsw.tar.gz"), ToolPin: Pin{SHA256: hexSum(a.Bytes())}, Work: workdir, Commit: "c0", runs: system}, id
}

const gives = "echo a note; echo " + testKey

// userspacePin is the row of the test's images.
func userspacePin(t *testing.T, id map[string]any) Pin {
	t.Helper()
	p, err := patch.WritePlist(id, false)
	if err != nil {
		t.Fatal(err)
	}
	files, size := map[string]string{identityF: hexSum(p)}, int64(len(p))
	for _, r := range userspace {
		b := images()[r.name]
		files[r.name+".dmg"], size = hexSum(b), size+int64(len(b))
	}
	return Pin{treeSum(files), size}
}

func TestUserspaceAndBaseSystem(t *testing.T) {
	c, id := setup(t, gives, nil)
	m, dir, pin := New(c), filepath.Join(t.TempDir(), "drive", "payload"), userspacePin(t, id)
	put(t, filepath.Join(dir, "os.dmg"+unfinished), []byte("an earlier run's"), 0o600)
	end, last, err := step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, pin) }, nil)
	if err != nil || end.State != work.Done {
		t.Fatal(end.State, err)
	}
	if last.Done != pin.Size || last.Total != pin.Size || last.Fraction != 1 {
		t.Errorf("counted %d of %d (%v), want %d", last.Done, last.Total, last.Fraction, pin.Size)
	}
	if got, want := names(t, dir), []string{"app.dmg", "filesystem.dmg", identityF, "os.dmg", "rosetta.dmg", recordF}; !slices.Equal(got, want) {
		t.Errorf("made %v", got)
	}
	for _, r := range userspace {
		if b, _ := os.ReadFile(filepath.Join(dir, r.name+".dmg")); !bytes.Equal(b, images()[r.name]) {
			t.Errorf("%s is different", r.name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, recordF)); !strings.Contains(string(b), `"ipsw_sha256": "`+c.IPSWPin.SHA256) ||
		!strings.Contains(string(b), `"member": "os-1.dmg.aea"`) {
		t.Errorf("record: %s", b)
	}

	end, _, err = step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, pin) }, nil)
	if err != nil || end.State != work.Kept {
		t.Errorf("a second run: %v %v", end.State, err)
	}
	put(t, filepath.Join(dir, "app.dmg"), []byte("bad"), 0o644)
	end, _, err = step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, pin) }, nil)
	if b, _ := os.ReadFile(filepath.Join(dir, "app.dmg")); err != nil || end.State != work.Done || string(b) != "app" {
		t.Errorf("a damaged image is made again: %v %v %q", end.State, err, b)
	}

	base := filepath.Join(t.TempDir(), "base.dmg")
	bp := Pin{hexSum(images()["basesystem"]), int64(len(images()["basesystem"]))}
	for _, want := range []work.State{work.Done, work.Kept} {
		end, _, err = step(t, func(ctx context.Context, r *work.Report) error { return m.BaseSystem(ctx, r, base, bp) }, nil)
		if err != nil || end.State != want {
			t.Errorf("BaseSystem: %v %v, want %v", end.State, err, want)
		}
	}
	if err := m.Close(); err != nil || len(names(t, c.Work)) != 0 {
		t.Errorf("closed: %v, left %v", err, names(t, c.Work))
	}
}

// Every refusal is a Stop in plain words and leaves no file.
func TestRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		key    string
		ids    func([]any) []any
		change func(*testing.T, *Config, *Pin, string)
		want   string
	}{
		"another file":   {gives, nil, func(_ *testing.T, c *Config, _ *Pin, _ string) { c.IPSWPin.SHA256 = strings.Repeat("0", 64) }, "not the file this release names"},
		"cut short":      {gives, nil, func(_ *testing.T, c *Config, _ *Pin, _ string) { c.IPSWPin.Size++ }, "it is not whole"},
		"another tool":   {gives, nil, func(_ *testing.T, c *Config, _ *Pin, _ string) { c.ToolPin.SHA256 = strings.Repeat("0", 64) }, "the tool that opens"},
		"no identity":    {gives, func(ids []any) []any { return ids[:1] }, nil, "not what hao knows"},
		"two identities": {gives, func(ids []any) []any { return append(ids, ids[1]) }, nil, "not what hao knows"},
		"no key":         {"echo offline >&2; exit 1", nil, nil, "Apple's key server did not answer"},
		"not a key":      {"echo hello", nil, nil, "Apple's key server did not answer"},
		"a wrong key":    {"echo base64:" + strings.Repeat("A", 43) + "=", nil, nil, "filesystem.dmg could not be written"},
		"another result": {gives, nil, func(_ *testing.T, _ *Config, p *Pin, _ string) { p.SHA256 = strings.Repeat("0", 64) }, "did not come out as this release expects"},
		"a strange file": {gives, nil, func(t *testing.T, _ *Config, _ *Pin, dir string) {
			put(t, filepath.Join(dir, "mine.txt"), nil, 0o644)
		}, "holds something else"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, id := setup(t, c.key, c.ids)
			dir, pin := filepath.Join(t.TempDir(), "payload"), userspacePin(t, id)
			if c.change != nil {
				c.change(t, &cfg, &pin, dir)
			}
			was := names(t, dir)
			m := New(cfg)
			end, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, pin) }, nil)
			var stop *work.Stop
			if end.State != work.Failed || !errors.As(err, &stop) || !strings.Contains(stop.Error(), c.want) || len(stop.Do) == 0 {
				t.Errorf("%v: %v", end.State, err)
			}
			if got := names(t, dir); !slices.Equal(got, was) {
				t.Errorf("left %v", got)
			}
			if err := m.Close(); err != nil || len(names(t, cfg.Work)) != 0 {
				t.Errorf("closed: %v, left %v", err, names(t, cfg.Work))
			}
		})
	}
}

// The tool sees none of the user's environment and has its own home.
func TestToolHasItsOwnHome(t *testing.T) {
	t.Setenv("SECRET", "x")
	t.Setenv("https_proxy", "http://proxy.invalid")
	c, _ := setup(t, `[ -z "$SECRET" ] && [ "$https_proxy" = http://proxy.invalid ] && [ "$HOME" = "$(dirname "$0")" ] && `+gives, nil)
	m := New(c)
	defer m.Close()
	bp := Pin{SHA256: hexSum(images()["basesystem"])}
	out := filepath.Join(t.TempDir(), "b")
	if _, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.BaseSystem(ctx, r, out, bp) }, nil); err != nil {
		t.Fatal(err)
	}
}

// Stopped in the middle of an image: the programs end, also what they started, and nothing is left under any name.
func TestStopInTheMiddleOfAnImage(t *testing.T) {
	c, id := setup(t, gives, nil)
	dir := filepath.Join(t.TempDir(), "payload")
	slow, pid := filepath.Join(t.TempDir(), "aea"), filepath.Join(t.TempDir(), "pid")
	put(t, slow, []byte("#!/bin/sh\nhead -c 9000000 /dev/zero\nsleep 1000 &\necho $! > "+pid+"\nwait\n"), 0o755)
	c.runs.aea = slow
	m := New(c)
	defer m.Close()
	end, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, userspacePin(t, id)) },
		func(p work.Progress, j *work.Job) {
			if p.Phase == "writing" && p.Done > block {
				j.Stop()
			}
		})
	if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
		t.Errorf("%v %v", end.State, err)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left %v", got)
	}
	if b, err := os.ReadFile(pid); err == nil && exec.Command("/bin/kill", "-0", strings.TrimSpace(string(b))).Run() == nil {
		t.Error("what aea started still runs")
	}
}

func TestPlistlibForm(t *testing.T) {
	in, err := os.ReadFile("testdata/identity.in.plist")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if _, err := plist.Unmarshal(in, &v); err != nil {
		t.Fatal(err)
	}
	got, err := patch.WritePlist(v, false)
	want, _ := os.ReadFile("testdata/identity.golden.plist") // plistlib.dumps of the same values
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("%v\n%s", err, got)
	}
	if _, err := patch.WritePlist(map[string]any{"a": "\x01"}, false); err == nil {
		t.Error("a control character was written")
	}
}

// diskImage is a small image with FILES, made by hdiutil.
func diskImage(t *testing.T, files map[string][]byte) string {
	t.Helper()
	if os.Getenv("HAO_IMAGE_TESTS") != "1" {
		t.Skip("attaches disk images: HAO_IMAGE_TESTS=1")
	}
	dir := t.TempDir()
	for name, b := range files {
		put(t, filepath.Join(dir, "src", name), b, 0o644)
	}
	out := filepath.Join(dir, "test.dmg")
	if b, err := exec.Command("/usr/bin/hdiutil", "makehybrid", "-quiet", "-hfs", "-default-volume-name", "hao test",
		"-o", out, filepath.Join(dir, "src")).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil makehybrid: %v: %s", err, b)
	}
	return out
}

func isAttached(t *testing.T, image string) bool {
	t.Helper()
	b, err := exec.Command("/usr/bin/hdiutil", "info", "-plist").Output()
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Images []struct {
			Path string `plist:"image-path"`
		} `plist:"images"`
	}
	if _, err := plist.Unmarshal(b, &info); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(image)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range info.Images {
		p := im.Path
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		if p == real || im.Path == image || im.Path == real {
			return true
		}
	}
	return false
}

// waitAttached polls hdiutil info briefly: under load DiskArbitration can lag behind attach or detach.
func waitAttached(t *testing.T, image string, want bool) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := isAttached(t, image)
		if got == want || !time.Now().Before(deadline) {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func artImage(t *testing.T, buttons int) string {
	u := map[string]any{"Buttons": []any{map[string]any{"BundlePath": "/Other.app"}}}
	for range buttons {
		u["Buttons"] = append(u["Buttons"].([]any), map[string]any{"IsInstallAssistant": true, "BundlePath": "/Install.app"})
	}
	b, err := plist.Marshal(u, plist.BinaryFormat)
	if err != nil {
		t.Fatal(err)
	}
	res := "Install.app/Contents/Resources/"
	return diskImage(t, map[string][]byte{utilities: b, res + "InstallAssistant.icns": []byte("icon"), res + "Assets.car": bytes.Repeat([]byte("c"), 1500),
		res + "en.lproj/License.rtf": []byte(`{\rtf1 en}`), res + "de.lproj/License.rtf": bytes.Repeat([]byte("x"), 512),
		res + "fr.lproj/Other.strings": []byte("no"), res + "License.rtf": []byte("no")})
}

func TestInstallerArt(t *testing.T) {
	// sha256 of the tar Python's tarfile makes of the same four files (pipeline/unpack/installer-art write)
	pin := Pin{SHA256: "8ca99e945f2a36e1bea4350593faf51e8d50c6fbb7a3c8b7b46a4978c3dc50c2"}
	dir, dmg := t.TempDir(), artImage(t, 1)
	m := New(Config{Work: dir})
	out := filepath.Join(t.TempDir(), "art", "art.tar")
	end, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.InstallerArt(ctx, r, dmg, out, pin) }, nil)
	if err != nil || end.State != work.Done {
		t.Error(end.State, err)
	}
	if got := names(t, filepath.Dir(out)); !slices.Equal(got, []string{"art.tar"}) || waitAttached(t, dmg, false) || len(names(t, dir)) != 0 {
		t.Errorf("made %v, attached %v, left %v", got, isAttached(t, dmg), names(t, dir))
	}
	for _, n := range []int{0, 2} {
		dmg, out := artImage(t, n), filepath.Join(t.TempDir(), "art.tar")
		_, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.InstallerArt(ctx, r, dmg, out, pin) }, nil)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d installer buttons", n)) || waitAttached(t, dmg, false) {
			t.Errorf("%d buttons: %v", n, err)
		}
	}
}

// macho64 is a Mach-O header for CPU with one LC_UUID, or without it.
func macho64(cpu uint32, uuid bool) []byte {
	var b []byte
	le := func(vs ...uint32) {
		for _, v := range vs {
			b = append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
		}
	}
	cmds := uint32(0)
	if uuid {
		cmds = 1
	}
	le(0xfeedfacf, cpu, 3, 2, cmds, cmds*24, 0, 0)
	if uuid {
		le(0x1b, 24, 1, 2, 3, 4)
	}
	return append(b, bytes.Repeat([]byte("k"), 5000)...)
}

func TestKernel(t *testing.T) {
	const intel, arm = 0x1000007, 0x100000c
	for want, kernel := range map[string][]byte{"": macho64(intel, true), "not Intel": macho64(arm, true), "no UUID": macho64(intel, false),
		"not a thin Mach-O": bytes.Repeat([]byte("x"), 5000)} {
		dmg, out := diskImage(t, map[string][]byte{"System/Library/Kernels/kernel": kernel}), filepath.Join(t.TempDir(), "payload", "kernel")
		m := New(Config{Work: t.TempDir()})
		_, _, err := step(t, func(ctx context.Context, r *work.Report) error {
			return m.Kernel(ctx, r, dmg, out, Pin{SHA256: hexSum(kernel)})
		}, nil)
		got, _ := os.ReadFile(out)
		if want == "" && (err != nil || !bytes.Equal(got, kernel)) || want != "" && (err == nil || !strings.Contains(err.Error(), want) || got != nil) {
			t.Errorf("want %q: %v, %d bytes", want, err, len(got))
		}
		if waitAttached(t, dmg, false) {
			t.Errorf("want %q: still attached", want)
		}
	}
}

// Stopped, failed or with a fault while an image is mounted: it is detached and its mount point is gone.
func TestNothingStaysAttached(t *testing.T) {
	dmg := diskImage(t, map[string][]byte{"a": []byte("a")})
	for name, fn := range map[string]func(context.Context, *work.Job) error{
		"stopped": func(ctx context.Context, j *work.Job) error { j.Stop(); <-ctx.Done(); return context.Cause(ctx) },
		"failed":  func(context.Context, *work.Job) error { return errors.New("x") },
		"a fault": func(context.Context, *work.Job) error { panic("x") },
	} {
		dir, jobs := t.TempDir(), make(chan *work.Job, 1)
		m := New(Config{Work: dir})
		j := work.Begin(t.Context(), work.Plan{Steps: []work.Step{{ID: "x"}}}, func(r *work.Run) error {
			return r.Step("x", func(ctx context.Context, rep *work.Report) error {
				return m.mounted(ctx, rep, dmg, func(root *os.Root) error {
					if _, err := root.Stat("a"); err != nil || !waitAttached(t, dmg, true) {
						t.Errorf("%s: not attached: %v", name, err)
					}
					return fn(ctx, <-jobs)
				})
			})
		})
		jobs <- j
		if err := j.Wait(); err == nil || waitAttached(t, dmg, false) || len(names(t, dir)) != 0 {
			t.Errorf("%s: %v, attached %v, left %v", name, err, isAttached(t, dmg), names(t, dir))
		}
	}
}
