package write

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const plan = `oclp-hook darwin27-kernel darwin27_kernel tahoe_kmutil
oclp-hook golden-gate-userspace golden_gate_userspace hao_runtime
recovery rec-files something
oclp-hook golden-gate-native-identities golden_gate_userspace
post hao-opencore hao_runtime
`

const row = "golden_gate_userspace"

func TestPlacesAreInputsShs(t *testing.T) {
	for r, want := range map[string][]string{
		row:           {"hooks/02-golden-gate-userspace/inputs/" + row, "hooks/03-golden-gate-native-identities/inputs/" + row},
		"hao_runtime": {"hooks/02-golden-gate-userspace/inputs/hao_runtime", "post/04-hao-opencore/inputs/hao_runtime"},
	} {
		if got := get[[]string](t)(Places([]byte(plan), r)); !slices.Equal(got, want) {
			t.Errorf("%s: %v", r, got)
		}
	}
	if _, err := Places([]byte(plan), "other"); err == nil {
		t.Error("a row nothing reads has a place")
	}
}

var files = map[string]string{"filesystem.dmg": strings.Repeat("F", 5000), "os.dmg": strings.Repeat("O", 3000), "identity.plist": "<plist/>", "userspace.json": "{}"}

// rowOf is a row for FILES, its sha256 from lock.py's own code.
func rowOf(t *testing.T, f *fixture) Row {
	t.Helper()
	for n, data := range files {
		f.write("made/"+n, data)
	}
	r := Row{Name: row, Without: []string{"userspace.json"}}
	root := get[*os.Root](t)(os.OpenRoot(f.path("made")))
	defer root.Close()
	r.SHA256 = get[string](t)(contentSHA256(t.Context(), root, ".", r.Without, func(n string) (string, error) { return work.SHA256([]byte(files[n])), nil }))
	return r
}

// stageLinks makes the staged kit's folders of the row links to TARGET, as inputs.sh does for a row on the drive.
func stageLinks(t *testing.T, f *fixture, target string) []string {
	t.Helper()
	places := get[[]string](t)(Places([]byte(plan), row))
	for _, p := range places {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(f.kit, p)), 0o755))
		must(t, os.Symlink(target, filepath.Join(f.kit, p)))
	}
	return places
}

func writeImages(t *testing.T, d *Drive, p string) *Images {
	t.Helper()
	var im *Images
	err, b := step(t, func(ctx context.Context, rep *work.Report) (err error) {
		if im, err = d.Images(ctx, []byte(p), row); err != nil {
			return err
		}
		rep.Phase("writing", 8000)
		for n, data := range files {
			want := work.SHA256([]byte(data))
			if n == "userspace.json" {
				want = ""
			}
			if err := im.Write(ctx, rep, n, strings.NewReader(data), int64(len(data)), want); err != nil {
				return err
			}
		}
		return im.Flush(ctx)
	})
	must(t, err)
	if v := b.Step(testStep); v.Done != 8000+int64(len("<plist/>{}")) {
		t.Errorf("%d bytes counted", v.Done)
	}
	return im
}

func TestImagesAreWrittenOnceToTheirPlace(t *testing.T) {
	for _, c := range []struct{ name, plan string }{
		{"at their place", plan},
		{"the plan changed since", strings.Replace(plan, "oclp-hook darwin27-kernel", "oclp-hook new\noclp-hook darwin27-kernel", 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			d := f.open()
			im := writeImages(t, d, c.plan)
			before := inode(t, filepath.Join(im.Dir, "filesystem.dmg"))
			must(t, im.LinkFrom(f.path("store/userspace/payload")))
			must(t, im.LinkFrom(f.path("store/userspace/payload"))) // again, for the next drive
			must(t, os.Symlink(f.path("old drive"), f.path("store/linked")))
			must(t, im.LinkFrom(f.path("store/linked/payload")))
			if got := get[string](t)(os.Readlink(f.path("store/linked/payload"))); got != im.Dir || there(f.path("old drive")) {
				t.Errorf("the row leads to %s", got)
			}
			if im.LinkFrom(f.write("store/real/payload", "x")) == nil {
				t.Error("a row that is there was replaced")
			}
			places := stageLinks(t, f, im.Dir)
			k := f.kitOf()
			k.Rows = []Row{rowOf(t, f)}
			top := f.vols.Kit.Mount
			err, b := step(t, func(ctx context.Context, rep *work.Report) error {
				if err := d.WriteBoot(ctx, rep, f.bootOf()); err != nil {
					return err
				}
				return d.WriteKit(ctx, rep, k)
			})
			must(t, err)
			if v := b.Step(testStep); v.Done >= v.Total+1 {
				t.Errorf("%d of %d bytes counted: the images were copied", v.Done, v.Total)
			}
			err, _ = step(t, d.Verify)
			must(t, err)
			var made []string
			for _, p := range places {
				for n, data := range files {
					at := filepath.Join(top, "kit", p, n)
					if f.read(at) != data || n == "filesystem.dmg" && inode(t, at) != before {
						t.Errorf("%s is not the file that was written", at)
					}
				}
				made = append(made, "kit/"+p)
			}
			got := stickJSON(f, top)["made_on_drive"].([]any)
			if len(got) != 2 || got[0] != made[0] || got[1] != made[1] {
				t.Errorf("made_on_drive %v", got)
			}
			if c.plan != plan && there(im.Dir) {
				t.Errorf("%s is still there", im.Dir)
			}
			f.want(top, map[string]string{})
		})
	}
}

// What make-on-mac --userspace-on and KIT_ON_DRIVE leave: the images in .hao-build, the kit's links into it.
func TestImagesOfThePythonProducerAreMovedIn(t *testing.T) {
	f := newFixture(t)
	for n, data := range files {
		f.write("Volumes/HAO/.hao-build/.checked.abc/"+row+"/"+n, data)
	}
	places := stageLinks(t, f, filepath.Join(f.vols.Kit.Mount, ".hao-build/.checked.abc", row))
	k := f.kitOf()
	k.Rows = []Row{rowOf(t, f)}
	must(t, os.Symlink("/usr/bin", f.kit+"/bin")) // a link elsewhere stays one
	top := f.written(f.bootOf(), k)
	a, b := filepath.Join(top, "kit", places[0], "os.dmg"), filepath.Join(top, "kit", places[1], "os.dmg")
	if f.read(a) != files["os.dmg"] || inode(t, a) != inode(t, b) || there(top+"/.hao-build") {
		t.Error("the images were not moved once and linked")
	}
	if get[string](t)(os.Readlink(top+"/kit/bin")) != "/usr/bin" {
		t.Error("a link elsewhere was changed")
	}
}

func TestAnImageThatIsNotThePinnedOneIsNotKept(t *testing.T) {
	f := newFixture(t)
	d := f.open()
	im := get[*Images](t)(d.Images(t.Context(), []byte(plan), row))
	for name, c := range map[string]struct {
		file, data string
		size       int64
		want       string
	}{"sha256": {"os.dmg", "abc", 3, work.SHA256([]byte("abd"))}, "short": {"os.dmg", "abc", 4, work.SHA256([]byte("abc"))},
		"long": {"os.dmg", "abc", 2, ""}, "name": {"../os.dmg", "abc", 3, ""}} {
		err, _ := step(t, func(ctx context.Context, rep *work.Report) error {
			return im.Write(ctx, rep, c.file, strings.NewReader(c.data), c.size, c.want)
		})
		stopOf(t, err)
		if names := get[[]os.DirEntry](t)(os.ReadDir(im.Dir)); len(names) > 0 {
			t.Errorf("%s: left behind %v", name, names)
		}
	}
}

// An image changed after it was written, or one no row covers, never gets a manifest.
func TestImagesAreCheckedAgainstTheirRow(t *testing.T) {
	for _, c := range []struct {
		what   string
		change func(f *fixture, im *Images, k *Kit)
	}{
		{"sha256", func(f *fixture, im *Images, _ *Kit) {
			must(f.t, os.WriteFile(im.Dir+"/identity.plist", []byte("<Plist/>"), 0o644))
		}},
		{"sha256", func(f *fixture, im *Images, _ *Kit) { must(f.t, os.WriteFile(im.Dir+"/extra", nil, 0o644)) }},
		{"sha256", func(f *fixture, im *Images, _ *Kit) { must(f.t, os.Chmod(im.Dir+"/os.dmg", 0o600)) }},
		{"no row says", func(_ *fixture, _ *Images, k *Kit) { k.Rows = nil }},
		{"do not use other", func(_ *fixture, _ *Images, k *Kit) { k.Rows = append(k.Rows, Row{Name: "other"}) }},
	} {
		f := newFixture(t)
		d := f.open()
		im := writeImages(t, d, plan)
		stageLinks(t, f, im.Dir)
		k := f.kitOf()
		k.Rows = []Row{rowOf(t, f)}
		c.change(f, im, &k)
		err, _ := step(t, func(ctx context.Context, rep *work.Report) error {
			if err := d.WriteKit(ctx, rep, k); err != nil {
				return err
			}
			return d.Verify(ctx, rep)
		})
		if s := stopOf(t, err); !strings.Contains(s.Why, c.what) {
			t.Errorf("%s: %+v", c.what, s)
		}
		if there(f.vols.Kit.Mount + "/manifest.json") {
			t.Error("the drive has a manifest")
		}
	}
}

func TestReadRow(t *testing.T) {
	f := newFixture(t)
	sum := strings.Repeat("ab", 32)
	r := get[Row](t)(ReadRow(f.write("rows/u", "# what it is\n# hash: without userspace.json notes  # why\n"+sum+" store/u/payload\n")))
	if r.Name != "u" || r.SHA256 != sum || !slices.Equal(r.Without, []string{"userspace.json", "notes"}) {
		t.Errorf("%+v", r)
	}
	for _, bad := range []string{"- store/u\n", "# hash: release-files\n" + sum + " store/u\n"} {
		if _, err := ReadRow(f.write("rows/bad", bad)); err == nil {
			t.Errorf("%q is a row", bad)
		}
	}
}

const repo = "../../../../.."

// python runs CODE with hao's own modules on its path, or skips the test where there is no Python 3.14 or no repository.
func python(t *testing.T, code string, args ...string) string {
	t.Helper()
	py, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14")
	}
	if _, err := os.Stat(repo + "/tools/hao/src/stick.py"); err != nil {
		t.Skip("not in hao's repository")
	}
	top := get[string](t)(filepath.Abs(repo))
	cmd := exec.Command(py, append([]string{"-I", "-B", "-c", "import sys\nsys.path[:0] = [" +
		"'" + top + "/tools/hao/src', '" + top + "/pipeline']\n" + code}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	return string(out)
}

func TestTheRowsHashIsLockPys(t *testing.T) {
	f := newFixture(t)
	for _, n := range []string{"b/x", "b/a/y", "a.txt", "b.txt", "left/out", "c"} {
		f.write("tree/"+n, n)
	}
	must(t, os.Chmod(f.path("tree/c"), 0o755))
	must(t, os.Symlink("b/x", f.path("tree/link")))
	must(t, os.Symlink("b", f.path("tree/linked-folder")))
	root := get[*os.Root](t)(os.OpenRoot(f.path("tree")))
	defer root.Close()
	got := get[string](t)(contentSHA256(t.Context(), root, ".", []string{"left"}, func(n string) (string, error) { return hashOf(t.Context(), nil, root, n) }))
	if want := python(t, "import lock; print(lock.content_sha256(sys.argv[1], None, ['left']), end='')", f.path("tree")); got != want {
		t.Errorf("%s, lock.py says %s", got, want)
	}
}
