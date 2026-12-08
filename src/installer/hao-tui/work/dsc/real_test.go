package dsc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// realCache is Tahoe's shared cache: HAO_DSC_TOP is a hao tree that has the input row tahoe_os_cache_x86_64h in place.
// Nothing is written there.
func realCache(t *testing.T) (top, dir string) {
	t.Helper()
	top = os.Getenv("HAO_DSC_TOP")
	if top == "" {
		t.Skip("HAO_DSC_TOP is not set")
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(top, "store/inputs/25G342/os-cryptex-x86_64h"))
	if err != nil {
		t.Fatal(err)
	}
	return top, dir
}

// shapes are libraries of Tahoe's cache that differ in what a cut has to do: plain C, C++ with weak symbols, a library
// that only re-exports others, Objective-C with categories and protocols, Swift, both, one whose load commands need
// more room than the cache gave it, ones the Python tool refuses, and ones it cannot read.
var shapes = []string{
	"/usr/lib/libKernelCollectionBuilder.dylib",
	"/System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFi",
	"/usr/lib/system/libdyld.dylib",
	"/usr/lib/libc++.1.dylib",
	"/usr/lib/libSystem.B.dylib",
	"/usr/lib/libz.1.dylib",
	"/usr/lib/libsqlite3.dylib",
	"/usr/lib/libicucore.A.dylib",
	"/usr/lib/libxml2.2.dylib",
	"/usr/lib/libcompression.dylib",
	"/System/Library/Frameworks/Accelerate.framework/Versions/A/Frameworks/vecLib.framework/Versions/A/libBLAS.dylib",
	"/System/Library/Frameworks/Security.framework/Versions/A/Security",
	"/System/Library/Frameworks/Metal.framework/Versions/A/Metal",
	"/System/Library/Frameworks/Combine.framework/Versions/A/Combine",
	"/usr/lib/swift/libswiftCore.dylib",
	"/usr/lib/swift/libswiftFoundation.dylib",
	"/usr/lib/swift/libswiftCoreGraphics.dylib",
	"/usr/lib/swift/libswiftCoreAudio.dylib",
	"/System/iOSSupport/System/Library/AccessibilityBundles/SwiftUI.axbundle/Contents/MacOS/SwiftUI",
	"/System/iOSSupport/usr/lib/swift/libswiftWatchKit.dylib",
	"/System/Library/PrivateFrameworks/AccountsDaemon.framework/Versions/A/AccountsDaemon",
	"/System/Library/PrivateFrameworks/AppSSOUI.framework/Versions/A/AppSSOUI",
	"/System/Library/PrivateFrameworks/AMPSharing.framework/Versions/A/AMPSharing",
	"/System/Library/PrivateFrameworks/ScreenTimeSettingsServices.framework/Versions/A/ScreenTimeSettingsServices",
	"/System/Library/QuickLook/iWork.qlgenerator/Contents/Frameworks/PagesQuicklook.framework/Versions/A/PagesQuicklook",
	"/System/iOSSupport/System/Library/PrivateFrameworks/HomeUI2.framework/Versions/A/HomeUI2",
	// refused by both
	"/usr/lib/libobjc.A.dylib",
	"/System/Library/Frameworks/CFNetwork.framework/Versions/A/CFNetwork",
	"/System/Library/Frameworks/Network.framework/Versions/A/Network",
	"/System/Library/Frameworks/SwiftUI.framework/Versions/A/SwiftUI",
	"/System/Library/PrivateFrameworks/GenerativeAssistantActions.framework/Versions/A/GenerativeAssistantActions",
	// a pointer that leads nowhere: Python ends with a LookupError, the cut with the same words
	"/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation",
	"/System/Library/Frameworks/Foundation.framework/Versions/C/Foundation",
	"/System/Library/Frameworks/IOKit.framework/Versions/A/IOKit",
	"/System/Library/Frameworks/QuartzCore.framework/Versions/A/QuartzCore",
	"/System/Library/Frameworks/AppKit.framework/Versions/C/AppKit",
}

// TestTheCutIsPythons cuts libraries of different shape out of Tahoe's cache with the Python tool and with this
// package: the same bytes and the same record, or the same refusal.
func TestTheCutIsPythons(t *testing.T) {
	top, dir := realCache(t)
	if same := asPython(t, top, dir, "x86_64h", shapes); same < 12 {
		t.Errorf("only %d libraries were cut", same)
	}
}

// TestTheCutOfMacOS27IsPythons does the same with a macOS 27 cache, where the builder moved the Objective-C strings
// out of every library: HAO_DSC_CACHE27 is the folder with dyld_shared_cache_x86_64 of 27.2.1 (26B131), System/Library/dyld
// of its Rosetta cryptex. Metal is the cut src/metal/adapter pins (inputs.json, metal27.cut_sha256).
func TestTheCutOfMacOS27IsPythons(t *testing.T) {
	top, _ := realCache(t)
	dir := os.Getenv("HAO_DSC_CACHE27")
	if dir == "" {
		t.Skip("HAO_DSC_CACHE27 is not set")
	}
	const metal = "/System/Library/Frameworks/Metal.framework/Versions/A/Metal"
	if same := asPython(t, top, dir, "x86_64", []string{metal, "/System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFi", "/usr/lib/libz.1.dylib",
		"/usr/lib/libsqlite3.dylib", "/usr/lib/libxml2.2.dylib", "/usr/lib/libc++.1.dylib", "/System/Library/Frameworks/Security.framework/Versions/A/Security",
		"/System/Library/Frameworks/IOKit.framework/Versions/A/IOKit", "/System/Library/Frameworks/QuartzCore.framework/Versions/A/QuartzCore",
		"/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libLLVM.dylib", "/usr/lib/swift/libswiftCore.dylib", libobjc}); same < 5 {
		t.Errorf("only %d libraries were cut", same)
	}
	c, err := Open(dir, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, form := range []Form{Right, AsRevision9} {
		data, _, err := c.Cut(context.Background(), metal, Options{Form: form})
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); err != nil || got != "dbb5e8e89d66ea1d12bdaf11297ca2c20ab13a495468a2ec6b3ae09405c30d2c" {
			t.Errorf("Metal, form %d: %s %v", form, got, err)
		}
	}
}

// asPython cuts IMAGES out of the cache in DIR with the Python tool of the hao tree TOP and with this package, and
// counts those that are the same bytes with the same record. A refusal must be the same refusal.
func asPython(t *testing.T, top, dir, arch string, images []string) (same int) {
	t.Helper()
	python, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14")
	}
	start := time.Now()
	c, err := Open(dir, arch)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Logf("the cache is open in %.2f s: %d libraries, Objective-C header v%d", time.Since(start).Seconds(), len(c.Paths()), c.ObjCVersion)
	tmp := t.TempDir()
	refused, unread := 0, 0
	var goTime, pyTime time.Duration
	for i, image := range images {
		out, report := filepath.Join(tmp, fmt.Sprint(i)), filepath.Join(tmp, fmt.Sprint(i, ".json"))
		start := time.Now()
		said, pyErr := exec.Command(python, "-I", filepath.Join(top, "src/host-tools/cache-dylib/cache_dylib.py"), "extract", dir, arch, image, out,
			"--report", report).CombinedOutput()
		py := time.Since(start)
		start = time.Now()
		data, rep, err := c.Cut(context.Background(), image, Options{Form: AsRevision9})
		took := time.Since(start)
		pyTime, goTime = pyTime+py, goTime+took
		var no *Unsupported
		switch {
		case pyErr == nil && err == nil:
			want, _ := os.ReadFile(out)
			if !bytes.Equal(data, want) {
				t.Errorf("%s: the bytes differ: %x, Python's %x%s", image, sha256.Sum256(data), sha256.Sum256(want), firstDifference(data, want))
				continue
			}
			wantReport, _ := os.ReadFile(report)
			got, err := rep.JSON(2)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, wantReport) {
				t.Errorf("%s: the records differ:\n%s", image, lineDifference(string(got), string(wantReport)))
				continue
			}
			same++
			t.Logf("same    %-60s %8d bytes  Go %5.2f s  Python %5.2f s  %.12x", filepath.Base(image), len(data), took.Seconds(), py.Seconds(), sha256.Sum256(data))
		case errors.As(err, &no):
			if want := "MISSING/unsupported: " + no.Problems + "\n"; pyErr == nil || string(said) != want {
				t.Errorf("%s: refused, and Python: %v\n%s", image, pyErr, lineDifference(want, string(said)))
				continue
			}
			refused++
			t.Logf("refused %-60s %d lines  Go %5.2f s  Python %5.2f s", filepath.Base(image), strings.Count(no.Problems, "\n")+1, took.Seconds(), py.Seconds())
		case err != nil:
			lines := strings.Split(strings.TrimSpace(string(said)), "\n")
			if last := lines[len(lines)-1]; pyErr == nil || !strings.HasPrefix(last, "LookupError: ") || !strings.HasSuffix(last, err.Error()) {
				t.Errorf("%s: %v, and Python: %v %s", image, err, pyErr, last)
				continue
			}
			unread++
			t.Logf("unread  %-60s %v", filepath.Base(image), err)
		default:
			t.Errorf("%s: cut, and Python refused: %s", image, said)
		}
	}
	t.Logf("%d the same, %d refused alike, %d not readable alike; Go %.1f s, Python %.1f s", same, refused, unread, goTime.Seconds(), pyTime.Seconds())
	return same
}

func firstDifference(a, b []byte) string {
	if len(a) != len(b) {
		return fmt.Sprintf("; %d bytes, Python's %d", len(a), len(b))
	}
	n := 0
	first := -1
	for i := range a {
		if a[i] != b[i] {
			if first < 0 {
				first = i
			}
			n++
		}
	}
	return fmt.Sprintf("; %d bytes differ, the first at %#x", n, first)
}

func lineDifference(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return fmt.Sprintf("line %d: %q\nPython's:  %q", i+1, x[i], y[i])
		}
	}
	return fmt.Sprintf("%d lines, Python's %d", len(x), len(y))
}

// TestTheCheckIsPythons signs the cut libraries, in the right form, and checks them here and with the Python tool's
// check.py (otool, dyld_info and llvm-objdump of Apple's developer tools): the same record, and a signature macOS takes.
func TestTheCheckIsPythons(t *testing.T) {
	top, dir := realCache(t)
	python, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14")
	}
	if err := exec.Command("/usr/bin/xcrun", "-f", "llvm-objdump").Run(); err != nil {
		t.Skip("no developer tools")
	}
	c, err := Open(dir, "x86_64h")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const code = `import json, sys
sys.path.insert(0, sys.argv[1])
import check
print(json.dumps(check.check(sys.argv[2], json.load(open(sys.argv[3]))), indent=1))`
	checked, faulty := 0, 0
	for _, image := range shapes[:26] {
		data, rep, err := c.Cut(context.Background(), image, Options{})
		if err != nil {
			t.Errorf("%s: %v", image, err)
			continue
		}
		tmp := t.TempDir()
		if keep := os.Getenv("HAO_DSC_KEEP"); keep != "" { // the signed libraries stay there, each in a folder of its own, for other tools
			tmp = filepath.Join(keep, strings.ReplaceAll(strings.TrimPrefix(image, "/"), "/", "_"))
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		file, report := filepath.Join(tmp, filepath.Base(image)), filepath.Join(tmp, "report.json")
		text, _ := rep.JSON(2)
		if err := errors.Join(os.WriteFile(file, data, 0o755), os.WriteFile(report, text, 0o644), Sign(context.Background(), file)); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(codesign, "--verify", "--strict", "--verbose=4", file).CombinedOutput(); err != nil {
			t.Errorf("%s: codesign --verify: %v %s", image, err, out)
		}
		start := time.Now()
		got, err := Check(context.Background(), file, rep)
		if err != nil {
			t.Errorf("%s: %v", image, err)
			continue
		}
		took := time.Since(start)
		start = time.Now()
		theirs, pyErr := exec.Command(python, "-I", "-c", code, filepath.Join(top, "src/host-tools/cache-dylib"), file, report).Output()
		raw, _ := marshal(got)
		var ours bytes.Buffer
		json.Indent(&ours, raw, "", " ")
		ours.WriteByte('\n')
		// check.py ends with status 1 when it found faults; its record is the same either way
		var status *exec.ExitError
		if (pyErr != nil && !errors.As(pyErr, &status)) || string(ASCII(ours.Bytes())) != string(theirs) {
			t.Errorf("%s: the records differ (%v):\n%s", image, pyErr, lineDifference(string(ASCII(ours.Bytes())), string(theirs)))
			continue
		}
		checked++
		if len(got.Errors) > 0 { // a cache for Haswell and later may hold what Ivy Bridge lacks: such a library is refused
			faulty++
			t.Logf("faults  %-44s %d, the first: %s", filepath.Base(image), len(got.Errors), got.Errors[0])
			continue
		}
		t.Logf("checked %-44s %6d operands %5d slots %6d fixups %5d Swift pointers %3d artifacts  Go %4.1f s  Python %4.1f s", filepath.Base(image),
			got.RIPOperands, got.GOTSlotsUsed, got.Fixups, got.SwiftPointers, len(got.Artifacts), took.Seconds(), time.Since(start).Seconds())
	}
	t.Logf("%d libraries: the same record as check.py, %d of them with faults; every signature valid", checked, faulty)
	if checked-faulty < 10 {
		t.Errorf("only %d libraries without a fault", checked-faulty)
	}
}
