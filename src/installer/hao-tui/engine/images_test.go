package engine

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// bundle makes a folder that reads as an ssdimg bundle: IMAGE and one stream file of N bytes.
func bundle(t *testing.T, dir, model string, n int) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	img := "format=ssdstream1\nname=" + filepath.Base(dir) + "\nmodel=" + model + "\nmacos_build=26B131\n"
	if err := os.WriteFile(filepath.Join(dir, "IMAGE"), []byte(img), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stream.000"), make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestImageIndexMissingFileIsEmpty(t *testing.T) {
	x := LoadImageIndex(filepath.Join(t.TempDir(), "nope", "images.json"))
	if len(x.Images) != 0 {
		t.Fatalf("a missing list is empty, got %v", x.Images)
	}
}

func TestImageIndexRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hao", "images.json")
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	var x ImageIndex
	x.Put(ImageRec{Name: "dev-a", Path: "/x/dev-a", Packs: []string{"base", "dev"}, Dev: true, Built: at})
	x.Put(ImageRec{Name: "std-a", Path: "/x/std-a"})
	x.Put(ImageRec{Name: "dev-a", Path: "/x/dev-a", Verified: &Verdict{At: at, OK: true}}) // replaces by path
	if err := x.Save(path); err != nil {
		t.Fatal(err)
	}
	y := LoadImageIndex(path)
	if len(y.Images) != 2 || y.Find("/x/dev-a").Verified == nil || !y.Find("/x/dev-a").Verified.OK {
		t.Fatalf("round trip: %+v", y.Images)
	}
	y.Drop("/x/std-a")
	if len(y.Images) != 1 || y.Find("/x/std-a") != nil {
		t.Fatalf("drop: %+v", y.Images)
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatal("the temporary file is renamed into place")
	}
}

func TestScanImagesMergesTheList(t *testing.T) {
	home, drive := t.TempDir(), t.TempDir()
	a := bundle(t, filepath.Join(home, "hao-images", "dev-MacBookPro9.2-26B131"), "MacBookPro9,2", 1000)
	b := bundle(t, filepath.Join(drive, "macOS27-26B131-mbp92"), "MacBookPro9,2", 50)
	_ = os.MkdirAll(filepath.Join(home, "hao-images", "not-a-bundle"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, "hao-images", ".dev-x.new"), 0o755)
	var x ImageIndex
	x.Put(ImageRec{Name: "dev-MacBookPro9.2-26B131", Path: a, Dev: true, Packs: []string{"base", "dev"}})
	x.Put(ImageRec{Name: "gone", Path: filepath.Join(home, "hao-images", "gone")})
	roots := []Where{{"this Mac", filepath.Join(home, "hao-images")}, {"Drive", drive}}
	got := ScanImages(roots, x)
	if len(got) != 3 {
		t.Fatalf("two bundles and one missing record, got %d: %+v", len(got), got)
	}
	by := map[string]Image{}
	for _, im := range got {
		by[im.Name] = im
	}
	if im := by["dev-MacBookPro9.2-26B131"]; !im.Present || !im.Known || !im.Dev || im.Bytes != 1000+int64(len("format=ssdstream1\nname=dev-MacBookPro9.2-26B131\nmodel=MacBookPro9,2\nmacos_build=26B131\n")) {
		t.Fatalf("the remembered bundle: %+v", im)
	}
	if im := by["macOS27-26B131-mbp92"]; !im.Present || im.Known || im.Model != "MacBookPro9,2" || im.Path != b {
		t.Fatalf("a bundle the CLI made shows as found: %+v", im)
	}
	if im := by["gone"]; im.Present || !im.Known {
		t.Fatalf("a record without its folder shows as missing: %+v", im)
	}
}

func TestImageNames(t *testing.T) {
	if got := SuggestImageName(true, "MacBookPro9,2", "26B131"); got != "dev-MacBookPro9.2-26B131" {
		t.Fatalf("suggested %q", got)
	}
	if got := SuggestImageName(false, "Mac Book/Weird", ""); got != "standard-MacBookWeird" {
		t.Fatalf("suggested %q", got)
	}
	for name, ok := range map[string]bool{"dev-MacBookPro9.2-26B131": true, "a,b+c_d": true, "": false, "-x": false,
		"has space": false, "x/y": false, "dev.new": false, "dev.old": false} {
		if (ImageNameProblem(name) == "") != ok {
			t.Errorf("%q: problem %q", name, ImageNameProblem(name))
		}
	}
	taken := map[string]bool{"a": true, "a-2": true}
	if got := UniqueImageName("a", func(n string) bool { return taken[n] }); got != "a-3" {
		t.Fatalf("unique: %q", got)
	}
}

func TestStepLayer(t *testing.T) {
	for line, want := range map[string]string{"STEP golden-system": "golden-system", "  STEP efi-bundle\n": "efi-bundle",
		"RESUME at recipes": "", "STEP": "", "STEP two words": "", "a STEP layout": ""} {
		got, ok := StepLayer(line)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", line, got, ok)
		}
	}
}

func TestHaoCreateArgs(t *testing.T) {
	r := HaoCreate{Release: "/r/release.json", Unsigned: true, Bundle: func() string { return "/i/dev-a" }}
	got := r.Args(Job{Drive: Drive{ID: "disk4"}, Choice: Choice{Kind: "model", Model: "MacBookPro9,2"}})
	want := []string{"create-installer", "disk4", "--confirm", "disk4", "--model", "MacBookPro9,2", "--release",
		"/r/release.json", "--unsigned", "--bundle", "/i/dev-a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args\n got %q\nwant %q", got, want)
	}
	got = HaoCreate{}.Args(Job{Drive: Drive{ID: "disk5"}, Choice: Choice{Kind: "other", Model: "MacBookAir5,2"}})
	if !reflect.DeepEqual(got, []string{"create-installer", "disk5", "--confirm", "disk5", "--model", "MacBookAir5,2", "--unproven"}) {
		t.Fatalf("another Mac: %q", got)
	}
}
