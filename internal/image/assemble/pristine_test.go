package assemble

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"howett.net/plist"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/disk/vol"
	"github.com/lythka/hao/internal/engine/delta"
	mk "github.com/lythka/hao/internal/engine/make"
	"github.com/lythka/hao/internal/engine/patch"
	"github.com/lythka/hao/internal/engine/schema3"
	"github.com/lythka/hao/internal/plan/jobs"
)

func TestRestoreSubtreeFlagsOnLinksAndDirs(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	dstDir := filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(srcDir, "sub", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dstDir, "sub", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "inner", "file.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "sub", "inner", "file.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inner/file.txt", filepath.Join(srcDir, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inner/file.txt", filepath.Join(dstDir, "sub", "link")); err != nil {
		t.Fatal(err)
	}

	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	// Set UF_HIDDEN (0x8000, unprivileged user flag) on source dir, subdir, and symlink; leave dst flags 0.
	const ufHidden = 0x8000
	for _, rel := range []string{"sub", "sub/inner", "sub/link"} {
		n, err := vol.At(srcRoot, rel)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Chflags(ufHidden); err != nil {
			n.Close()
			t.Fatal(err)
		}
		n.Close()
	}

	if _, err := restoreSetID(context.Background(), srcRoot, dstRoot, "sub"); err != nil {
		t.Fatalf("restoreSetID: %v", err)
	}

	for _, rel := range []string{"sub", "sub/inner", "sub/link"} {
		n, err := vol.At(dstRoot, rel)
		if err != nil {
			t.Fatal(err)
		}
		st, err := n.Lstat()
		n.Close()
		if err != nil {
			t.Fatal(err)
		}
		if st.Flags&ufHidden == 0 {
			t.Errorf("%s: dst flags = 0x%x, want UF_HIDDEN (0x%x)", rel, st.Flags, ufHidden)
		}
	}
}

func TestCopyDataTemplateSymlinkPatterns(t *testing.T) {
	dir := t.TempDir()
	sysTop := filepath.Join(dir, "System")
	tmplRoot := filepath.Join(sysTop, "System/Library/Templates")
	srcTop := filepath.Join(tmplRoot, "Data")
	dstTop := filepath.Join(dir, "Data")
	if err := os.MkdirAll(dstTop, 0o755); err != nil {
		t.Fatal(err)
	}
	sysVerPath := filepath.Join(sysTop, "System/Library/CoreServices/SystemVersion.plist")
	if err := os.MkdirAll(filepath.Dir(sysVerPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sysVerBody := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>ProductBuildVersion</key>
	<string>26B131</string>
	<key>ProductVersion</key>
	<string>27.2.1</string>
</dict>
</plist>
`
	if err := os.WriteFile(sysVerPath, []byte(sysVerBody), 0o644); err != nil {
		t.Fatal(err)
	}

	patterns := "" +
		"Library/Application Support/Apple/Photos/Print Products/Catalogs/*.ppcatalog/Contents/\n" +
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices*.bundle/Contents/Resources/*.icns\n" +
		"Library/User Pictures/**\n"
	if err := os.MkdirAll(tmplRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmplRoot, "Data.symlink-patterns"), []byte(patterns), 0o644); err != nil {
		t.Fatal(err)
	}

	// Populate template tree covering all 3 pattern types plus a normal file.
	write := func(rel, body string) {
		p := filepath.Join(srcTop, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/Info.plist", "plist")
	write("System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns", "icns")
	write("System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/other.txt", "txt")
	write("Library/User Pictures/Animals/Eagle.heic", "heic")
	write("private/tmp/keep.txt", "keep")

	// Seed a real template BOM inside srcTop (matching macOS 27's System/Library/Templates/Data) before adding the BOM itself.
	tmplBomTmp := filepath.Join(dir, "seed.bom")
	if out, err := exec.Command("/usr/bin/mkbom", srcTop, tmplBomTmp).CombinedOutput(); err != nil {
		t.Fatalf("seed mkbom: %v: %s", err, out)
	}
	srcBomPath := filepath.Join(srcTop, receiptBomRel)
	if err := os.MkdirAll(filepath.Dir(srcBomPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmplBomTmp, srcBomPath); err != nil {
		t.Fatal(err)
	}

	// Mark private with UF_HIDDEN to verify ditto-dropped dir flags are restored too.
	srcRoot, err := os.OpenRoot(srcTop)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	pn, err := vol.At(srcRoot, "private")
	if err != nil {
		t.Fatal(err)
	}
	if err := pn.Chflags(0x8000); err != nil {
		pn.Close()
		t.Fatal(err)
	}
	pn.Close()

	sysRoot, err := os.OpenRoot(sysTop)
	if err != nil {
		t.Fatal(err)
	}
	defer sysRoot.Close()
	dstRoot, err := os.OpenRoot(dstTop)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	a := &assembler{
		build: &Build{now: func() time.Time { return fixedTime }},
		work:  workDir,
		cmd:   &commands{runner: System{}, work: workDir, now: time.Now, say: func(string) {}},
	}
	if err := a.copyDataTemplate(context.Background(), sysRoot, srcTop, dstTop, dstRoot); err != nil {
		t.Fatalf("copyDataTemplate: %v", err)
	}

	wantLinks := map[string]string{
		"Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents":                         "../../../../../../../System/Library/Templates/Data/Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/",
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns": "../../../../../../../../../System/Library/Templates/Data/System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns",
		"Library/User Pictures/Animals/Eagle.heic":                                                                         "../../../System/Library/Templates/Data/Library/User Pictures/Animals/Eagle.heic",
	}
	for rel, want := range wantLinks {
		got, err := dstRoot.Readlink(rel)
		if err != nil {
			t.Errorf("%s: expected symlink, got err %v", rel, err)
			continue
		}
		if got != want {
			t.Errorf("%s: symlink target = %q, want %q", rel, got, want)
		}
	}
	// Sibling non-matching file and normal file must be real regular files.
	for _, rel := range []string{
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/other.txt",
		"private/tmp/keep.txt",
	} {
		st, err := dstRoot.Lstat(rel)
		if err != nil || !st.Mode().IsRegular() {
			t.Errorf("%s: expected regular file, got err=%v mode=%v", rel, err, st)
		}
	}
	// Library/User Pictures/Animals must remain a real directory (not a symlink).
	if st, err := dstRoot.Lstat("Library/User Pictures/Animals"); err != nil || !st.IsDir() {
		t.Errorf("Library/User Pictures/Animals: expected dir, got err=%v", err)
	}
	// private must retain UF_HIDDEN even though ditto copied it.
	dpn, err := vol.At(dstRoot, "private")
	if err != nil {
		t.Fatal(err)
	}
	dstSt, err := dpn.Lstat()
	dpn.Close()
	if err != nil || dstSt.Flags&unix.UF_HIDDEN == 0 {
		t.Errorf("private: expected UF_HIDDEN restored, err=%v flags=0x%x", err, dstSt.Flags)
	}

	// Verify com.apple.files.data-template.plist receipt metadata.
	rawPlist, err := dstRoot.ReadFile(receiptPlistRel)
	if err != nil {
		t.Fatalf("read receipt plist: %v", err)
	}
	var gotReceipt dataTemplateReceipt
	if _, err := plist.Unmarshal(rawPlist, &gotReceipt); err != nil {
		t.Fatalf("unmarshal receipt plist: %v", err)
	}
	if gotReceipt.PackageIdentifier != "com.apple.files.data-template" ||
		gotReceipt.PackageVersion != "27.2.1" ||
		gotReceipt.InstallProcessName != "templateMigrator" ||
		gotReceipt.InstallPrefixPath != "/" ||
		gotReceipt.AdditionalInformation.SystemBuild != "26B131" ||
		gotReceipt.AdditionalInformation.SystemVersion != "27.2.1" {
		t.Errorf("unexpected receipt plist: %+v", gotReceipt)
	}
	wantDirPats := []string{"Library/Application Support/Apple/Photos/Print Products/Catalogs/*.ppcatalog/Contents"}
	wantFilePats := []string{
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices*.bundle/Contents/Resources/*.icns",
		"Library/User Pictures/**",
	}
	if !slices.Equal(gotReceipt.AdditionalInformation.SymlinkedDirectoryPatterns, wantDirPats) {
		t.Errorf("dir patterns = %v, want %v", gotReceipt.AdditionalInformation.SymlinkedDirectoryPatterns, wantDirPats)
	}
	if !slices.Equal(gotReceipt.AdditionalInformation.SymlinkedFilePatterns, wantFilePats) {
		t.Errorf("file patterns = %v, want %v", gotReceipt.AdditionalInformation.SymlinkedFilePatterns, wantFilePats)
	}

	// Verify regenerated com.apple.files.data-template.bom reflects symlinked dirs/files and omits shadowed children.
	bomOut, err := exec.Command("/usr/bin/lsbom", filepath.Join(dstTop, receiptBomRel)).CombinedOutput()
	if err != nil {
		t.Fatalf("lsbom regenerated receipt: %v: %s", err, bomOut)
	}
	bomLines := strings.Split(strings.TrimSpace(string(bomOut)), "\n")
	bomByPath := map[string]string{}
	for _, line := range bomLines {
		p, _, _ := strings.Cut(line, "\t")
		bomByPath[p] = line
	}
	if _, exists := bomByPath["./Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/Info.plist"]; exists {
		t.Errorf("shadowed child Info.plist must be omitted from regenerated BOM")
	}
	for rel, target := range wantLinks {
		line, ok := bomByPath["./"+rel]
		if !ok {
			t.Errorf("BOM missing symlink entry %s", rel)
			continue
		}
		if !strings.Contains(line, "\t120755\t0/0\t") || !strings.HasSuffix(line, "\t"+target) {
			t.Errorf("BOM symlink line mismatch for %s: %q", rel, line)
		}
	}
	if _, ok := bomByPath["./private/tmp/keep.txt"]; !ok {
		t.Errorf("BOM missing normal file ./private/tmp/keep.txt")
	}
}

func TestPosixCksum(t *testing.T) {
	if got := posixCksum(nil); got != 4294967295 {
		t.Errorf("posixCksum(nil) = %d, want 4294967295", got)
	}
	target := "../../../../../../../System/Library/Templates/Data/Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/"
	if got := posixCksum([]byte(target)); got != 9171305 {
		t.Errorf("posixCksum(symlink target) = %d, want 9171305", got)
	}
}

func TestClosePreservesPatchPack(t *testing.T) {
	dir := t.TempDir()
	packPath := filepath.Join(dir, "patches.haop")
	b, err := mk.NewBuilder(patch.ScopeLocal)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	f, err := os.Create(packPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write(f); err != nil {
		f.Close()
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	a := &assembler{
		target: &imageTarget{},
		roots:  map[string]*os.Root{},
		mounts: map[string]string{},
	}
	if err := a.openPack(packPath); err != nil {
		t.Fatalf("openPack: %v", err)
	}
	if errs := a.close(context.Background()); len(errs) != 0 {
		t.Fatalf("close: %v", errs)
	}
	if a.pack == nil || a.packFile == nil {
		t.Fatal("close() unexpectedly closed patches.haop pack (breaks saveBaseCache -> recipes)")
	}
	a.closePack()
	if a.pack != nil || a.packFile != nil {
		t.Fatal("closePack() did not release patches.haop pack")
	}
}

func TestBuildRecipeTasksContracts(t *testing.T) {
	a := &assembler{
		schema3ByID: map[string]*schema3.Patch{
			"darwin27-kernel":               {ID: "darwin27-kernel", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "System/Library/Extensions/Foo.kext/Contents/Info.plist"}}},
			"golden-gate-userspace":         {ID: "golden-gate-userspace", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "System/Library/xpc/launchd.plist"}}},
			"hao-runtime-fold-catalog":      {ID: "hao-runtime-fold-catalog", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "usr/lib/hao/libhao.dylib"}}},
			"golden-gate-metal-framebuffer": {ID: "golden-gate-metal-framebuffer", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/Driver"}}},
			"golden-gate-metal-argbuf":      {ID: "golden-gate-metal-argbuf", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/Driver"}}},
			"golden-gate-hello":             {ID: "golden-gate-hello", Part: delta.PartSystem, Install: []schema3.InstallItem{{To: "System/Library/Frameworks/Metal.framework/Versions/A/Metal"}}},
		},
	}
	items := []item{
		{step: "schema3 darwin27-kernel", recipe: "darwin27-kernel", kind: "schema3"},
		{step: "recipe darwin27-kernel", recipe: "darwin27-kernel", kind: "recipe"},
		{step: "schema3 golden-gate-userspace", recipe: "golden-gate-userspace", kind: "schema3"},
		{step: "recipe golden-gate-userspace", recipe: "golden-gate-userspace", kind: "recipe"},
		{step: "schema3 hao-runtime-fold-catalog", recipe: "hao-runtime-fold-catalog", kind: "schema3"},
		{step: "recipe hao-runtime-fold-catalog", recipe: "hao-runtime-fold-catalog", kind: "recipe"},
		{step: "schema3 golden-gate-metal-framebuffer", recipe: "golden-gate-metal-framebuffer", kind: "schema3"},
		{step: "schema3 golden-gate-metal-argbuf", recipe: "golden-gate-metal-argbuf", kind: "schema3"},
		{step: "schema3 golden-gate-hello", recipe: "golden-gate-hello", kind: "schema3"},
		{step: "recipe golden-gate-control-center-guards", recipe: "golden-gate-control-center-guards", kind: "recipe"},
	}
	tasks := a.buildRecipeTasks(items)
	if len(tasks) != len(items) {
		t.Fatalf("tasks = %d, want %d", len(tasks), len(items))
	}
	for i := range tasks {
		tasks[i].Run = func(context.Context, jobs.Budget) error { return nil }
	}
	if err := jobs.Schedule(context.Background(), tasks, jobs.Pool{CPU: 4, DiskIO: 4}); err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	byID := map[work.StepID]jobs.Task{}
	for _, tk := range tasks {
		byID[tk.ID] = tk
	}
	hasEdge := func(taskID, afterID work.StepID) bool {
		for _, e := range byID[taskID].After {
			if e.After == afterID {
				return true
			}
		}
		return false
	}
	// Shared Metal driver path must serialize argbuf after framebuffer.
	if !hasEdge("rec-07:schema3 golden-gate-metal-argbuf", "rec-06:schema3 golden-gate-metal-framebuffer") {
		t.Errorf("expected argbuf to depend on framebuffer for shared driver path")
	}
	// Disjoint post-Embed schema3 patch (hello) and control-center-guards both wait only on Embed barrier, NOT on each other.
	embedID := work.StepID("rec-05:recipe hao-runtime-fold-catalog")
	if !hasEdge("rec-08:schema3 golden-gate-hello", embedID) {
		t.Errorf("expected hello patch to wait on Embed barrier")
	}
	if hasEdge("rec-08:schema3 golden-gate-hello", "rec-07:schema3 golden-gate-metal-argbuf") {
		t.Errorf("disjoint hello patch should not depend on metal-argbuf")
	}
	if !hasEdge("rec-09:recipe golden-gate-control-center-guards", embedID) {
		t.Errorf("expected control-center-guards to wait on Embed barrier")
	}
	if hasEdge("rec-09:recipe golden-gate-control-center-guards", "rec-08:schema3 golden-gate-hello") {
		t.Errorf("control-center-guards should overlap disjoint hello patch")
	}
}
