package write

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// imageHost is the real diskutil over three disk images that stand for one drive.
type imageHost struct{ *fixture }

func (h imageHost) Run(ctx context.Context, argv ...string) ([]byte, error) {
	out, err := h.System.Run(ctx, argv...)
	if err != nil || argv[0] != "diskutil" {
		return out, err
	}
	var info map[string]any
	if _, err := plist.Unmarshal(out, &info); err != nil {
		return nil, err
	}
	info["ParentWholeDisk"] = "disk4"
	return plist.Marshal(info, plist.XMLFormat)
}

func run(t *testing.T, argv ...string) string {
	t.Helper()
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
	return string(out)
}

// attach makes a disk image with one file system and mounts it in DIR until the test ends.
func attach(t *testing.T, dir, name, fs, size string) work.Volume {
	t.Helper()
	image, mount := filepath.Join(dir, name+".sparseimage"), filepath.Join(dir, name)
	must(t, os.Mkdir(mount, 0o755))
	run(t, "hdiutil", "create", "-quiet", "-type", "SPARSE", "-size", size, "-fs", fs, "-volname", name, image)
	t.Cleanup(func() { _ = os.Remove(image) })
	run(t, "hdiutil", "attach", "-quiet", "-nobrowse", "-owners", "on", "-mountpoint", mount, image)
	t.Cleanup(func() {
		if exec.Command("hdiutil", "detach", "-quiet", mount).Run() != nil {
			run(t, "hdiutil", "detach", "-quiet", "-force", mount)
		}
	})
	var info struct{ DeviceIdentifier, VolumeUUID, DiskUUID string }
	_, err := plist.Unmarshal([]byte(run(t, "diskutil", "info", "-plist", mount)), &info)
	must(t, err)
	if info.VolumeUUID == "" {
		info.VolumeUUID = info.DiskUUID
	}
	return work.Volume{Device: info.DeviceIdentifier, Mount: mount, UUID: info.VolumeUUID}
}

// deviceBytes is how many bytes the disk of V has been given and asked for since it was attached.
func deviceBytes(t *testing.T, v work.Volume) (written, read int64) {
	t.Helper()
	disk := regexp.MustCompile(`^disk[0-9]+`).FindString(v.Device)
	stats := ""
	for line := range strings.Lines(run(t, "ioreg", "-r", "-c", "IOBlockStorageDriver", "-l", "-w0")) {
		if strings.Contains(line, `"Statistics" = `) && strings.Contains(line, `"Bytes (Write)"`) {
			stats = line
		}
		if strings.Contains(line, `"BSD Name" = "`+disk+`"`) {
			break
		}
	}
	number := func(key string) int64 {
		m := regexp.MustCompile(`"Bytes \(` + key + `\)"=([0-9]+)`).FindStringSubmatch(stats)
		if m == nil {
			t.Fatalf("no statistics for %s", disk)
		}
		return get[int64](t)(strconv.ParseInt(m[1], 10, 64))
	}
	return number("Write"), number("Read")
}

func imageFixture(t *testing.T, boot, kit string) *fixture {
	t.Helper()
	if os.Getenv("HAO_IMAGE_TESTS") != "1" {
		t.Skip("attaches disk images: HAO_IMAGE_TESTS=1")
	}
	f := newFixture(t)
	dir := f.path("images")
	must(t, os.Mkdir(dir, 0o755))
	f.vols = work.Volumes{EFI: attach(t, dir, "ESP", "MS-DOS", "200m"), Boot: attach(t, dir, "HAOBOOT", "MS-DOS", boot), Kit: attach(t, dir, "HAO", "HFS+J", kit)}
	return f
}

func (f *fixture) openImages() *Drive {
	f.t.Helper()
	d := get[*Drive](f.t)(Open(f.t.Context(), imageHost{f}, "disk4", f.vols))
	f.t.Cleanup(func() { d.Close() })
	return d
}

func TestOnRealVolumes(t *testing.T) {
	f := imageFixture(t, "200m", "200m")
	f.write("kit/with space/naïve 😀.txt", "x") // Mac OS Extended stores another form of the name
	d := f.openImages()
	im := writeImages(t, d, plan)
	stageLinks(t, f, im.Dir)
	k := f.kitOf()
	k.Rows = []Row{rowOf(t, f)}
	for _, fn := range []func(context.Context, *work.Report) error{
		func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, f.bootOf()) },
		func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, k) },
		d.Verify,
	} {
		err, _ := step(t, fn)
		must(t, err)
	}
	must(t, d.Close())
	f.want(f.vols.Kit.Mount, map[string]string{})
	if out := python(t, "import stick; print(stick.check_manifest(sys.argv[1]), end='')", f.vols.Kit.Mount); out != "[]" {
		t.Errorf("stick.py finds %s", out)
	}
	for _, v := range []work.Volume{f.vols.EFI, f.vols.Boot} {
		if out := run(t, "find", v.Mount, "-name", "._*"); out != "" {
			t.Errorf("AppleDouble files: %s", out)
		}
	}
}

// A full drive is said as one, and nothing half written is left of the file it stopped at.
func TestAFullDrive(t *testing.T) {
	f := imageFixture(t, "200m", "20m")
	must(t, os.Truncate(f.write("kit/large", ""), 64<<20))
	d := f.openImages()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, f.kitOf()) })
	if s := stopOf(t, err); s.Why != "the drive is full" || there(f.vols.Kit.Mount+"/kit/large") {
		t.Errorf("%+v", s)
	}
}

// An installer stick.py wrote, HAO_WRITE_FROM, is as its manifest says.
func TestAWholeInstallerOfPythons(t *testing.T) {
	from := os.Getenv("HAO_WRITE_FROM")
	if from == "" {
		t.Skip("HAO_WRITE_FROM names a mounted HAO")
	}
	newFixture(t).want(from, map[string]string{})
}

// A whole installer from the parts of a finished one, HAO_WRITE_FROM (a mounted HAO, read only): its images as a producer
// writes them, its kit without them from HAO_WRITE_STAGED (a copy of kit/ without hooks/*/inputs/golden_gate_userspace).
// The two manifests must be equal but for what this run records. It needs about 35 GB.
func TestAWholeInstaller(t *testing.T) {
	from, staged := os.Getenv("HAO_WRITE_FROM"), os.Getenv("HAO_WRITE_STAGED")
	if from == "" || staged == "" {
		t.Skip("HAO_WRITE_FROM and HAO_WRITE_STAGED name the parts")
	}
	f := imageFixture(t, "1500m", "40g")
	dedupeBytes = 64 << 20
	began := time.Now()
	said := func(what string) {
		w, r := deviceBytes(t, f.vols.Kit)
		t.Logf("%-28s %6.0f s  written to HAO %14d  read %14d", what, time.Since(began).Seconds(), w, r)
	}
	said("attached")
	d := f.openImages()
	planText := get[[]byte](t)(os.ReadFile(filepath.Join(staged, "patches.txt")))
	places := get[[]string](t)(Places(planText, row))
	source := filepath.Join(from, "kit", places[0])
	var made struct {
		Components map[string]struct {
			SHA256 string
			Size   int64
		}
	}
	must(t, json.Unmarshal(get[[]byte](t)(os.ReadFile(source+"/userspace.json")), &made))
	var im *Images
	var images int64
	err, _ := step(t, func(ctx context.Context, rep *work.Report) (err error) {
		if im, err = d.Images(ctx, planText, row); err != nil {
			return err
		}
		for _, e := range get[[]os.DirEntry](t)(os.ReadDir(source)) {
			r := get[*os.File](t)(os.Open(filepath.Join(source, e.Name())))
			defer r.Close()
			info := get[os.FileInfo](t)(r.Stat())
			images += info.Size()
			if err := im.Write(ctx, rep, e.Name(), r, info.Size(), made.Components[strings.TrimSuffix(e.Name(), ".dmg")].SHA256); err != nil {
				return err
			}
		}
		return im.Flush(ctx)
	})
	must(t, err)
	said(fmt.Sprintf("the images (%d)", images))
	links := f.path("kit-links") // the staged kit with its links, without changing HAO_WRITE_STAGED
	run(t, "cp", "-Rc", staged, links)
	f.kit = links
	for _, p := range places {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(links, p)), 0o755))
		must(t, os.Symlink(im.Dir, filepath.Join(links, p)))
	}
	var rec Record
	old := readJSON(t, from+"/stick.json")
	rec.Assembly, rec.Model = old["assembly"].(string), old["model"].(string)
	k := Kit{Staged: links, Hao: from + "/hao", Release: from + "/release.json", Startup: from + "/installer-boot.tar", Record: rec,
		Rows: []Row{get[Row](t)(ReadRow(repo + "/pipeline/inputs/golden/26B131/" + row))}}
	b := Boot{OpenCore: staged + "/assembly-source/esp", Recovery: filepath.Dir(from) + "/HAOBOOT/" + recoveryDir + "/BaseSystem.dmg", Startup: k.Startup}
	err, _ = step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, b) })
	must(t, err)
	said("the startup files")
	err, board := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, k) })
	must(t, err)
	said(fmt.Sprintf("the kit (%d)", board.Step(testStep).Done))
	err, board = step(t, d.Verify)
	must(t, err)
	said(fmt.Sprintf("read back (%d)", board.Step(testStep).Done))
	must(t, d.Close())

	var was, now Manifest
	must(t, json.Unmarshal(get[[]byte](t)(os.ReadFile(from+"/manifest.json")), &was))
	must(t, json.Unmarshal(get[[]byte](t)(os.ReadFile(f.vols.Kit.Mount+"/manifest.json")), &now))
	t.Logf("manifest: %d files, %d links, %d bytes; the other: %d, %d, %d", len(now.Files), len(now.Links), now.Bytes, len(was.Files), len(was.Links), was.Bytes)
	for name, w := range was.Files {
		if n, ok := now.Files[name]; !ok {
			t.Errorf("missing: %s", name)
		} else if n.SHA256 != w.SHA256 || n.Mode != w.Mode || *n.Size != *w.Size {
			t.Logf("differs: %s %s %s %d, was %s %s %d", name, n.Mode, n.SHA256[:12], *n.Size, w.Mode, w.SHA256[:12], *w.Size)
			if name != "stick.json" {
				t.Errorf("%s differs", name)
			}
		}
	}
	for name := range now.Files {
		if _, ok := was.Files[name]; !ok {
			t.Errorf("more: %s", name)
		}
	}
	if fmt.Sprint(was.Links) != fmt.Sprint(now.Links) {
		t.Error("the links differ")
	}
	if out := python(t, "import stick; print(stick.check_manifest(sys.argv[1]), end='')", f.vols.Kit.Mount); out != "[]" {
		t.Errorf("stick.py finds %s", out)
	}
	said("checked by stick.py")
}

func TestStoppingOnARealVolume(t *testing.T) {
	f := imageFixture(t, "200m", "2g")
	d := f.openImages()
	ctx, cancel := context.WithCancelCause(t.Context())
	var stopped time.Time
	err, _ := stepIn(t, ctx, func(ctx context.Context, rep *work.Report) error {
		im, err := d.Images(ctx, []byte(plan), row)
		must(t, err)
		return im.Write(ctx, rep, "filesystem.dmg", &slow{200, func() { stopped = time.Now(); cancel(work.ErrStopped) }}, 1<<40, "")
	})
	took := time.Since(stopped)
	t.Logf("stopped after %v", took)
	if s := stopOf(t, err); s.Left != left || took > 2*time.Second {
		t.Errorf("%v, %+v", took, s)
	}
}
