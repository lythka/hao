package tahoe

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/dsc"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// installer is a small installer in the form of Apple's, made with macOS's own tools, and what else the step reads.
type installer struct {
	dir, pkg, sum string
	err           error
}

const build = "25T1"

var smallMade atomic.Bool

var small = sync.OnceValue(func() (in installer) {
	smallMade.Store(true)
	in.dir, in.err = os.MkdirTemp("", "tahoe-test-")
	if in.err != nil {
		return in
	}
	at := func(p ...string) string { return filepath.Join(append([]string{in.dir}, p...)...) }
	do := func(dir, name string, args ...string) {
		if in.err != nil {
			return
		}
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			in.err = fmt.Errorf("%s: %w: %s", name, err, out)
		}
	}
	write := func(name string, b []byte, mode os.FileMode) {
		if in.err == nil {
			in.err = errors.Join(os.MkdirAll(filepath.Dir(at(name)), 0o755), os.WriteFile(at(name), b, 0o644), os.Chmod(at(name), mode))
		}
	}
	image := func(from, to string) {
		do(in.dir, "/usr/bin/hdiutil", "makehybrid", "-quiet", "-hfs", "-hfs-volume-name", "x", "-o", to, from)
	}
	plain := func(s string) []byte { return []byte(s) }
	version := plain(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>ProductBuildVersion</key><string>` + build +
		`</string><key>ProductVersion</key><string>26.9</string></dict></plist>`)

	// Tahoe's System in two pieces, with folders this user could not write into
	write("one/System/Library/Keep/code", programFor(arm, intel), 0o755)
	write("one/System/Library/Keep/closed", plain("secret"), 0o400)
	write("one/System/Library/Keep/.DS_Store", plain("finder"), 0o644)
	write("one/System/Library/Swift27/code", programFor(intel), 0o755)
	write("one/System/Library/Other/unused", plain("unused"), 0o644)
	write("one/"+versionFile, version, 0o644)
	write("two/usr/bin/kmutil", programFor(intel), 0o755)
	write("two/System/Library/Extensions/A.kext/Info.plist", plain("kext"), 0o644)
	write("two/System/Library/Texts/b", plain("b"), 0o444)
	write("two/masters/m", plain("master"), 0o644)
	write("two/usr/standalone/boot.efi", plain("boot"), 0o755)
	do(in.dir, "/bin/ln", "-s", "code", at("one/System/Library/Keep/link"))
	do(in.dir, "/usr/bin/ditto", at("one"), at("all"))
	do(in.dir, "/usr/bin/ditto", at("two"), at("all"))
	do(in.dir, "/bin/chmod", "555", at("two/System/Library/Texts"))
	fields := "pat,typ,lnk,uid,gid,mod,flg,mtm"
	z := at("zip/AssetData")
	write("zip/"+payload+"links.txt", plain("=masters/m\n+System/Library/Texts/alias\n+System/Library/Other/alias\n"), 0o644)
	do(in.dir, "/usr/bin/aa", "archive", "-a", "lzma", "-b", "1m", "-d", at("one"), "-o", filepath.Join(z, "payloadv2/payload.000"))
	do(in.dir, "/usr/bin/aa", "archive", "-a", "lzma", "-b", "1m", "-d", at("two"), "-o", filepath.Join(z, "payloadv2/payload.001"))
	do(in.dir, "/usr/bin/aa", "archive", "-a", "lzma", "-include-field", fields, "-exclude-field", "dat", "-d", at("all"), "-o", filepath.Join(z, "payloadv2/fixup.manifest"))
	do(in.dir, "/bin/chmod", "755", at("two/System/Library/Texts"))

	head := append([]byte("BXDIFF50"), make([]byte, 52)...)
	binary.LittleEndian.PutUint64(head[16:], 11)
	write("zip/"+payload+"basesystem_patches/x86_64BaseSystem.dmg", append(head, "base system"...), 0o644)
	write("zip/"+buildManifest, plain(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>BuildIdentities</key><array>
<dict><key>Info</key><dict><key>Variant</key><string>Customer Software Update</string></dict><key>Manifest</key><dict/></dict>
<dict><key>Info</key><dict><key>Variant</key><string>Customer Erase Install (IPSW)</string></dict>
<key>Manifest</key><dict><key>Trust</key><dict><key>Info</key><dict><key>Path</key><string>Firmware/1.dmg.trustcache</string></dict></dict></dict></dict>
</array></dict></plist>`), 0o644)
	write("zip/AssetData/boot/Firmware/1.dmg.trustcache", plain("trust"), 0o644)
	write("zip/AssetData/boot/Firmware/1.dmg.j1.im4m", plain("ticket"), 0o644)
	write("zip/AssetData/boot/Firmware/2.dmg.j1.im4m", plain("ticket"), 0o644)
	write("zip/AssetData/boot/Firmware/3.dmg.j2.im4m", plain("another"), 0o644)

	// the cryptexes: the test's tool "makes" an image by copying the patch
	for arch, caches := range map[string][]string{"x86_64": {"System/DriverKit/dyld/dyld_shared_cache_x86_64h", "System/Library/dyld/dyld_shared_cache_x86_64h",
		"System/Library/dyld/dyld_shared_cache_x86_64h.01", "System/Library/dyld/dyld_shared_cache_x86_64h.map"},
		"arm64e": {"System/DriverKit/dyld/dyld_shared_cache_x86_64", "System/DriverKit/dyld/dyld_shared_cache_x86_64.atlas", "System/DriverKit/dyld/dyld_shared_cache_arm64e",
			"System/Library/dyld/dyld_shared_cache_x86_64h"}} {
		for _, c := range caches {
			write("cx-"+arch+"/"+c, plain(arch+" "+filepath.Base(c)), 0o755)
		}
		write("cx-"+arch+"/"+versionFile, version, 0o444)
		image(at("cx-"+arch), at("cx-"+arch+".dmg"))
		do(in.dir, "/bin/mkdir", "-p", filepath.Join(z, "payloadv2/image_patches"))
		do(in.dir, "/bin/mv", at("cx-"+arch+".dmg"), filepath.Join(z, "payloadv2/image_patches/cryptex-system-"+arch))
	}

	if in.err == nil {
		in.err = errors.Join(os.MkdirAll(at("shared", assets), 0o755), zipFolder(at("zip"), at("shared", assets, "1.zip")))
	}
	write("pkg/Bom", plain("bom"), 0o644)
	image(at("shared"), at("pkg", imageName))
	do(at("pkg"), "/usr/bin/xar", "--compression", "none", "-cf", at("InstallAssistant.pkg"), "Bom", imageName)

	write("kdk/x/Distribution", plain(`<pkg-ref id="com.apple.pkg.KDK.`+build+`"/>`), 0o644)
	write("kdk/dmg/note", nil, 0o644)
	do(at("kdk/x"), "/usr/bin/xar", "-cf", at("kdk/dmg/KDK.pkg"), "Distribution")

	// macOS 27: Intel code for Swift27, none for Keep, and one text of Tahoe's two
	write("27/System/Library/Keep/code", programFor(arm), 0o755)
	write("27/System/Library/Swift27/code", programFor(arm, intel), 0o755)
	write("27/System/Library/Texts/b", plain("b"), 0o644)
	write("rosetta/"+rosettaCache, sharedCache(false, "/usr/lib/libSystem.dylib"), 0o644)
	do(in.dir, "/bin/mkdir", at("images"))
	image(at("27"), at("images/filesystem.dmg"))
	image(at("rosetta"), at("images/rosetta.dmg"))
	image(at("kdk/dmg"), at("images/kdk.dmg"))
	in.pkg = at("InstallAssistant.pkg")
	if in.err == nil {
		in.sum, in.err = work.HashFile(context.Background(), nil, in.pkg, nil)
	}
	return in
})

func zipFolder(dir, to string) error {
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	w := zip.NewWriter(f)
	return errors.Join(w.AddFS(os.DirFS(dir)), w.Close(), f.Close())
}

func TestMain(m *testing.M) {
	code := m.Run()
	if smallMade.Load() {
		if in := small(); in.dir != "" {
			_ = removeAll(in.dir)
		}
	}
	os.Exit(code)
}

// fakeTool stands in for ipsw, which makes images from patches only Apple can make.
type fakeTool string

func (f fakeTool) Command(ctx context.Context, args ...string) *exec.Cmd {
	return apple27.Command(ctx, "/bin/sh", append([]string{"-c", string(f), "ipsw"}, args...)...)
}

const worksAsIpsw = `case "$3" in
bxdiff) tail -c +61 "$5" > "$8/$(basename "$5")" ;;
rsr) cp "$5" "$5.dmg" ;;
esac`

// cutter stands in for the cut of a library out of the shared cache, and signer for codesign.
func cutter(_ context.Context, dir, arch, image string) ([]byte, *dsc.Report, error) {
	if _, err := os.Stat(filepath.Join(dir, "dyld_shared_cache_"+arch+".01")); err != nil || image != "/usr/lib/cut.dylib" {
		return nil, nil, fmt.Errorf("asked for %s of %s in %s: %v", image, arch, dir, err)
	}
	return []byte("cut"), &dsc.Report{Image: image, InstallName: image, Stats: &dsc.Stats{}, Cache: dsc.CacheInfo{Directory: dir, Arch: arch}}, nil
}

func signer(_ context.Context, file string) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(", signed")
	return errors.Join(err, f.Close())
}

// newConfig is the step on the small installer, with a hao tree of its own whose rows have the checksums SUMS.
func newConfig(t *testing.T, sums map[string]string) Config {
	t.Helper()
	if os.Getenv("HAO_IMAGE_TESTS") != "1" {
		t.Skip("attaches disk images: HAO_IMAGE_TESTS=1")
	}
	in := small()
	if in.err != nil {
		t.Fatal(in.err)
	}
	top := t.TempDir()
	write := func(name, text string) { put(t, filepath.Join(top, name), []byte(text)) }
	recipe, _ := json.Marshal(map[string]any{
		"system_roots": []string{"System/Library/Keep", "System/Library/Swift27", "System/Library/Texts"}, "build_tools": []string{"usr/bin/kmutil"},
		"extensions_roots": []string{"System/Library/Extensions"}, "excluded_names": []string{".DS_Store"},
		"driverkit": map[string]any{"path": "System/DriverKit/dyld", "required_families": []string{"dyld_shared_cache_x86_64"}, "owner_uid": os.Getuid()},
		"os_cache":  map[string]any{"path": "System/Library/dyld", "families": []string{"dyld_shared_cache_x86_64h"}},
		"cache_images": []any{map[string]any{"path": "usr/lib/cut.dylib", "family": "dyld_shared_cache_x86_64h",
			"metadata": map[string]any{"uid": 0, "gid": 0, "mode": "755", "flags": "80000"}}}, "basesystem_arch": "x86_64", "boot_layout": "layout.tsv",
		"layout_required_volumes": []string{"preboot", "recovery"}, "preboot_exclude": []string{"os.dmg"}, "required_image_roles": []string{"system"},
		"replacement_policy": "replace"})
	write(recipeFile, string(recipe))
	write(filepath.Dir(recipeFile)+"/layout.tsv", "# a layout\n"+strings.Join([]string{
		"preboot\t./\tzip/AssetData/boot/Firmware/*.im4m", "preboot\tone.im4m\tzip/AssetData/boot/Firmware/*.dmg.j1.im4m", "preboot\tos.dmg\tout/none",
		"preboot\ttrust\tmanifest:Trust:*.trustcache", "preboot\tboot.efi\ttree/usr/standalone/boot.efi", "preboot\tKernelCollections/x\ttree/none",
		"recovery\tBaseSystem.dmg\tout/BaseSystem-x86_64.dmg"}, "\n")+"\n")
	write("pipeline/release-classes.json", "{}")
	write("pipeline/assemblies/a.json", `{"golden_build": "27G", "donor_build": "26T"}`)
	write("pipeline/inputs/golden/27G/none", "- none\n")
	write("pipeline/inputs/common/none", "- none\n")
	for _, r := range Rows {
		sum, at := sums[r], "store/rows/"+r
		if sum == "" {
			sum = strings.Repeat("0", 64)
		}
		if r == "tahoe_os_cache_x86_64h" {
			at = "store/cache/dyld_shared_cache_x86_64h"
		}
		write("pipeline/inputs/26T/"+r, "# hash: without build.json\n"+sum+" "+at+"\n")
	}
	// the signed library was checked when its row was pinned: no developer tools are asked for
	write(verifiedCuts, `{"images": {"`+fmt.Sprintf("%x", sha256.Sum256([]byte("cut, signed")))+`": {"verification": {"errors": [], "decoding_artifacts": [], "fixups": 3}}}}`)
	write("work/.keep", "")
	if err := os.Remove(filepath.Join(top, "work/.keep")); err != nil {
		t.Fatal(err)
	}
	tree, err := place.OpenTree(top, "a")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"filesystem.dmg", "rosetta.dmg", "kdk.dmg"} { // an image can be attached only once
		if err := clone(t.Context(), filepath.Join(in.dir, "images", name), filepath.Join(top, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Config{Top: top, Tree: tree, Package: in.pkg, PackagePin: apple27.Pin{SHA256: in.sum}, Images: top, KDK: filepath.Join(top, "kdk.dmg"),
		Work: filepath.Join(top, "work"), Commit: "c0", tool: fakeTool(worksAsIpsw), cutter: cutter, sign: signer,
		checkCut: func(context.Context, string, *dsc.Report) (*dsc.Checked, error) {
			return nil, errors.New("a library that was not checked before")
		}}
}

// nothing refuses anything left of a run that did not end well.
func nothing(t *testing.T, c Config) {
	t.Helper()
	clean(t, c)
	if fileThere(filepath.Join(c.Top, "store")) {
		t.Error("a row was put in place")
	}
}

// rowSum is the sha256 hao's rows give a file or folder, as the Python says it.
func rowSum(t *testing.T, p string) string {
	return strings.TrimSpace(python(t, `import sys
sys.path.insert(0, sys.argv[1])
import lock
print(lock.row_sha256(sys.argv[2], None, ('build.json',)))`, filepath.Join(repository, "pipeline"), p))
}

// pins makes the rows once against checksums that cannot be, which is refused, and gives the ones they have.
var pins = sync.OnceValue(func() map[string]string { return map[string]string{} })

func learn(t *testing.T) map[string]string {
	t.Helper()
	sums := pins()
	if len(sums) > 0 {
		return sums
	}
	c := newConfig(t, nil)
	c.staged = func(rows []place.Row) {
		for _, r := range rows {
			sums[r.Name] = rowSum(t, r.Path)
		}
	}
	end, err := run(t, c, nil)
	var s *work.Stop
	if end.State != work.Failed || !errors.As(err, &s) || !strings.Contains(s.What, "did not come out") {
		t.Fatalf("rows with other checksums: %v %v", end.State, err)
	}
	nothing(t, c)
	if len(sums) != len(Rows) {
		t.Fatal(sums)
	}
	return sums
}

func TestARealInstallerInSmall(t *testing.T) {
	sums := learn(t)
	c := newConfig(t, sums)
	old := syscall.Umask(0o077) // the checksums cover modes: a person's umask must not change them
	end, err := run(t, c, nil)
	syscall.Umask(old)
	if err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, errors.Unwrap(err))
	}
	clean(t, c)
	rows := filepath.Join(c.Top, "store/rows")
	read := func(op string) (m manifest, by map[string]*record, order []string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(rows, "tahoe_"+op+"_donors/manifest.json"))
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err != nil {
			t.Fatal(err)
		}
		by = map[string]*record{}
		for _, r := range m.Entries {
			by[r.Path], order = r, append(order, r.Path)
		}
		return m, by, order
	}
	m, by, order := read("native")
	if want := []string{"System/Library/Keep", "System/Library/Keep/closed", "System/Library/Keep/code", "System/Library/Keep/link", "System/Library/Texts",
		"System/Library/Texts/alias", "System/Library/Texts/b", "usr/bin/kmutil", "usr/lib/cut.dylib"}; !slices.Equal(order, want) {
		t.Errorf("native: %v", order)
	}
	if r := by["usr/lib/cut.dylib"]; r.Mode != "755" || r.Flags != "80000" || r.Size != 11 || r.MetaFrom != "recipe cache_images" ||
		r.Source != "cache/dyld_shared_cache_x86_64h:/usr/lib/cut.dylib" || r.Extraction != "cache-images.json" {
		t.Errorf("the cut library: %+v", r)
	}
	var cuts map[string]struct {
		Cache, Family string
		Main          string `json:"main_sha256"`
		Extraction    dsc.Report
		Verification  dsc.Checked
	}
	b, err := os.ReadFile(filepath.Join(rows, "tahoe_native_donors/cache-images.json"))
	if err == nil {
		err = json.Unmarshal(b, &cuts)
	}
	if cut := cuts["usr/lib/cut.dylib"]; err != nil || cut.Cache != "cache" || cut.Family != "dyld_shared_cache_x86_64h" || len(cut.Main) != 64 ||
		cut.Extraction.Cache.Directory != "cache" || cut.Extraction.Image != "/usr/lib/cut.dylib" || cut.Verification.Fixups != 3 {
		t.Errorf("the cuts' report: %v %+v", err, cut)
	}
	if o := (origin{build, "detected from the installer by pipeline/unpack/donor-inputs", c.PackagePin.SHA256, "26.9"}); m.Origin != o || m.Policy != "replace" || m.Schema != 1 {
		t.Errorf("%+v", m)
	}
	if r := by["System/Library/Texts/alias"]; r.Master != "masters/m" || r.Size != 6 || r.Mode != "644" || r.UID != uint64(os.Getuid()) {
		t.Errorf("an alias: %+v", r)
	}
	if r := by["System/Library/Texts/b"]; r.Mode != "444" || r.Source != "tree/System/Library/Texts/b" || r.MetaFrom != "installer-sys.tsv" {
		t.Errorf("a file: %+v", r)
	}
	if tot := m.Totals["system"]; *tot != (total{2, 5, tot.Bytes, 1}) || m.Totals["build-tools"].Files != 1 {
		t.Errorf("totals: %+v", tot)
	}
	mode := func(p string) os.FileMode {
		st, err := os.Lstat(filepath.Join(rows, p))
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	if a, b := mode("tahoe_native_donors/payload/system/System/Library/Keep/closed"), mode("tahoe_native_donors/payload/system/System/Library/Texts/b"); a != 0o600 || b != 0o644 {
		t.Errorf("modes %o %o", a, b)
	}
	if _, _, order = read("extensions"); !slices.Contains(order, "System/Library/Extensions/A.kext/Info.plist") {
		t.Errorf("extensions: %v", order)
	}
	if m, _, order = read("driverkit"); !slices.Equal(order, []string{"dyld_shared_cache_x86_64", "dyld_shared_cache_x86_64.atlas"}) || !slices.Equal(m.DriverKit, order[:1]) {
		t.Errorf("driverkit: %v %v", order, m.DriverKit)
	}
	if _, by, order = read("boot"); !slices.Equal(order, []string{"1.dmg.j1.im4m", "2.dmg.j1.im4m", "3.dmg.j2.im4m", "one.im4m", "trust", "boot.efi",
		"cryptex1/current/BuildManifest.plist", "restore/BuildManifest.plist"}) || by["boot.efi"].Mode != "755" || by["trust"].MapPath != "GROUP/trust" {
		t.Errorf("boot: %v", order)
	}
	if b, _ := os.ReadFile(filepath.Join(rows, "tahoe_boot_donors/payload/preboot/restore/BuildManifest.plist")); strings.Contains(string(b), "Software Update") || !strings.Contains(string(b), "Erase Install") {
		t.Errorf("the build manifest:\n%s", b)
	}
	for name, want := range map[string]string{"rows/tahoe_basesystem": "base system", "rows/tahoe_recovery_donors/payload/recovery/BaseSystem.dmg": "base system",
		"cache/dyld_shared_cache_x86_64h": "x86_64 dyld_shared_cache_x86_64h", "cache/dyld_shared_cache_x86_64h.map": "x86_64 dyld_shared_cache_x86_64h.map"} {
		if b, err := os.ReadFile(filepath.Join(c.Top, "store", name)); string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}

	// another run keeps them; a wrong one is made again, and only that one is replaced
	if end, err := run(t, c, nil); err != nil || end.State != work.Kept {
		t.Fatalf("%v %v", end.State, err)
	}
	put(t, filepath.Join(rows, "tahoe_basesystem"), []byte("changed"))
	mark := put(t, filepath.Join(c.Top, "store/cache/mine"), nil)
	if end, err := run(t, c, nil); err != nil || end.State != work.Done || !fileThere(mark) {
		t.Fatalf("%v %v", end.State, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rows, "tahoe_basesystem")); string(b) != "base system" {
		t.Errorf("%q", b)
	}
	clean(t, c)
}

func TestTheImageIsKept(t *testing.T) {
	sums := learn(t)
	c := newConfig(t, sums)
	sum, err := work.HashFile(t.Context(), nil, filepath.Join(small().dir, "pkg", imageName), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Image, c.ImagePin = filepath.Join(c.Top, imageName), apple27.Pin{SHA256: sum}
	taken := false
	c.Taken = func() error { taken = fileThere(c.Image); return nil }
	if end, err := run(t, c, nil); err != nil || end.State != work.Done || !taken || !fileThere(c.Image) {
		t.Fatalf("%v %v", end.State, err)
	}
	if err := os.RemoveAll(filepath.Join(c.Top, "store")); err != nil {
		t.Fatal(err)
	}
	c.Package = "/nowhere" // it is not needed any more
	if end, err := run(t, c, nil); err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, err)
	}
	clean(t, c)
}

func TestWhatIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*testing.T, *Config)
		says   string
	}{
		"another package":     {func(_ *testing.T, c *Config) { c.PackagePin.SHA256 = strings.Repeat("1", 64) }, "not the file this release names"},
		"no package":          {func(_ *testing.T, c *Config) { c.Package = "/nowhere" }, "could not be opened"},
		"not a package":       {func(t *testing.T, c *Config) { c.Package = put(t, filepath.Join(c.Top, "x"), []byte("x")) }, "not an installer hao knows"},
		"another KDK":         {func(_ *testing.T, c *Config) { c.KDK = filepath.Join(c.Top, "rosetta.dmg") }, "no package"},
		"a tool that fails":   {func(_ *testing.T, c *Config) { c.tool = fakeTool("echo no such patch; exit 3") }, "no such patch"},
		"a tool that is mute": {func(_ *testing.T, c *Config) { c.tool = fakeTool("exit 0") }, "made nothing"},
		"a library the cut refuses": {func(_ *testing.T, c *Config) {
			c.cutter = func(context.Context, string, string, string) ([]byte, *dsc.Report, error) {
				return nil, nil, &dsc.Unsupported{Problems: "selector x has no copy in the image"}
			}
		}, "selector x has no copy"},
		"a signer that fails": {func(_ *testing.T, c *Config) {
			c.sign = func(context.Context, string) error { return errors.New("codesign: no") }
		}, "codesign: no"},
		"a cut library that was never checked": {func(_ *testing.T, c *Config) {
			c.sign = func(context.Context, string) error { return nil }
		}, "not checked before"},
		"a cut library with faults": {func(_ *testing.T, c *Config) {
			c.sign = func(context.Context, string) error { return nil }
			c.checkCut = func(context.Context, string, *dsc.Report) (*dsc.Checked, error) {
				return &dsc.Checked{Errors: []string{"instruction Ivy Bridge lacks: tzcnt"}}, nil
			}
		}, "Ivy Bridge lacks"},
		"a folder Tahoe lacks": {func(t *testing.T, c *Config) {
			file := filepath.Join(c.Top, recipeFile)
			b, _ := os.ReadFile(file)
			put(t, file, []byte(strings.Replace(string(b), `"System/Library/Keep"`, `"System/Library/Keep", "System/Library/Gone"`, 1)))
		}, "System/Library/Gone"},
		"several files for one place": {func(t *testing.T, c *Config) {
			put(t, filepath.Join(c.Top, filepath.Dir(recipeFile), "layout.tsv"), []byte("preboot\tone\tzip/AssetData/boot/Firmware/*.im4m\n"))
		}, "preboot one"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conf := newConfig(t, nil)
			c.change(t, &conf)
			end, err := run(t, conf, nil)
			var s *work.Stop
			if end.State != work.Failed || !errors.As(err, &s) || len(s.Do) == 0 {
				t.Fatalf("%v %#v", end.State, err)
			}
			if text := fmt.Sprint(s, s.Err); !strings.Contains(text, c.says) {
				t.Errorf("it says %q", text)
			}
			nothing(t, conf)
		})
	}
}

func TestStoppedWhileAToolRuns(t *testing.T) {
	for name, script := range map[string]string{
		"BaseSystem": `test "$3" = rsr && cp "$5" "$5.dmg" && exit; touch "$UP"; sleep 60`,
		"a cryptex":  `test "$3" = bxdiff && exit 1; touch "$UP"; sleep 60`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newConfig(t, nil)
			up := filepath.Join(c.Top, "up")
			c.tool = fakeTool(strings.ReplaceAll(strings.ReplaceAll(script, "$UP", up), "exit 1", "sleep 60"))
			id := work.MakeStep(Rows[0])
			plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l"}}}
			j := work.Begin(t.Context(), plan, func(r *work.Run) error {
				return r.Step(id, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
			})
			for !fileThere(up) {
				time.Sleep(5 * time.Millisecond)
			}
			asked := time.Now()
			j.Stop()
			if err := j.Wait(); !errors.Is(err, work.ErrStopped) || time.Since(asked) > 10*time.Second {
				t.Fatalf("%v after %v", err, time.Since(asked))
			}
			nothing(t, c)
		})
	}
}
