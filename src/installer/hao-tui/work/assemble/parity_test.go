package assemble

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The Go assembler and golden-image.py get the same configuration and the same answers of diskutil, hdiutil, bless and
// the rest, and the commands they start are compared: the same programs with the same arguments in the same order, the
// same capture of their output, and for every program of the kit the same environment. testdata/python-commands.json is
// what golden-image.py does, recorded with the fakes of its own tests (testdata/record.py); the fakes here are their
// ports (world_test.go).
//
// The assembler has to leave an equivalent and correct system, not repeat Python's commands: where it starts other
// commands, the difference is in the one list below, with the reason it leaves the same volumes. Anything else that
// differs fails the test.

// difference is one place where the Go assembler starts other commands than golden-image.py.
type difference struct {
	name string
	// python are consecutive commands of golden-image.py this stands for; none: commands only the Go assembler starts.
	python []string
	// golang are the commands the Go assembler may start in their place, any number of times and in any order.
	golang []string
	// must are the ones that have to be there, in this order; with exact they are all of it.
	must  []string
	exact bool
	// env is the environment a program of ours gets in place of golden-image.py's; nil: it has to be Python's
	env    map[string]string
	reason string
}

// A pattern is a command line; * stands for any run of characters.
var differences = []difference{
	{
		name:   "the image is asked for by its file",
		golang: []string{"hdiutil info -plist"},
		reason: "After hdiutil attach, and before every change to the System, the list of attached images has to name this very " +
			"file for the disk (engine.ImageDevices, the rule of work/root). golden-layout.py asks the same inside its own process.",
	},
	{
		name:   "a volume is checked before this program writes to it",
		golang: []string{"diskutil info -plist <root>*/mnt/*"},
		reason: "Before os.Root is opened on a volume, diskutil is asked what is mounted at its mount point: the device and the " +
			"volume UUID this build made. Python joins paths to the mount point and asks nothing.",
	},
	{
		name:   "the System copy is this program's",
		python: []string{"sh /staged/pristine.sh system *"},
		golang: []string{
			"diskutil info -plist /", "diskutil info -plist disk70", "diskutil apfs list -plist disk71", "diskutil apfs list -plist disk1",
			"diskutil info -plist disk71s2",
			"hdiutil attach -readonly -nobrowse -owners on -mountpoint <root>*/work/filesystem /staged/golden-payload/filesystem.dmg",
			"diskutil enableOwnership <root>*/work/mnt/system",
			"ditto --rsrc --extattr --acl <root>*/work/filesystem/* <root>*/work/mnt/system/*",
			"ls -lde <root>*/work/filesystem*", "ls -lde <root>*/work/mnt/system*", "chmod -h +a# *",
			"hdiutil detach <root>*/work/filesystem",
		},
		must: []string{
			"hdiutil attach -readonly -nobrowse -owners on -mountpoint <root>*/work/filesystem /staged/golden-payload/filesystem.dmg",
			"diskutil enableOwnership <root>*/work/mnt/system",
			"ditto --rsrc --extattr --acl <root>*/work/filesystem/System <root>*/work/mnt/system/System",
			"hdiutil detach <root>*/work/filesystem",
		},
		reason: "golden-pristine.sh system and golden-layout.py check-system, copy-system and copy-altlink are in this program: " +
			"the same hdiutil attach, enableOwnership and one ditto per ordinary subtree, the same reads of the container before " +
			"and after (diskutil info, apfs list, hdiutil info), then the detach. Owners, modes, attributes, times and flags of " +
			"the folders above firmlink anchors, the anchors and the links are set with system calls instead of ctypes; an access " +
			"list is read with ls -lde and set with chmod -h +a#, because Go without C has no call that reads one.",
	},
	{
		name:   "the pair is grouped by our own program",
		python: []string{"/staged/python -I /staged/layout.py group *"},
		golang: []string{
			"diskutil info -plist /", "diskutil info -plist disk70", "diskutil apfs list -plist disk71", "diskutil apfs list -plist disk1",
			"diskutil info -plist disk71s2", "diskutil info -plist disk71s3", "diskutil info -plist <root>*/work/mnt/system", "hdiutil info -plist",
			"/staged/volgroup disk71 2 3",
		},
		must: []string{"/staged/volgroup disk71 2 3"},
		env:  map[string]string{"PATH": toolPath, "LC_ALL": "C"}, // it reads none
		reason: "golden-layout.py group makes the private call APFSContainerVolumeGroupAdd from Python. Go without C cannot make it: " +
			"volgroup.c makes the same call and nothing else. The checks before and after it are golden-layout.py's, in this program.",
	},
	{
		name:   "finalize is this program's",
		python: []string{"sh /staged/pristine.sh finalize *"},
		golang: []string{
			"diskutil enableOwnership <root>*/work/mnt/data",
			"ditto --rsrc --extattr --acl <root>*/work/mnt/system/System/Library/Templates/Data <root>*/work/mnt/data",
			"/staged/fl set <root>*/work/mnt/system/* *",
			"/staged/python -I -c * /staged/kdk-preparer.py /staged/kdk/System/Library/Extensions <root>*/work/kdk/kdk-intel",
			"chown -R root:wheel <root>*/work/kdk/kdk-intel",
			"ditto --rsrc --extattr --acl <root>*/work/kdk/kdk-intel <root>*/work/mnt/system/System/Library/Extensions",
			"sync",
		},
		must: []string{
			"diskutil enableOwnership <root>*/work/mnt/data",
			"ditto --rsrc --extattr --acl <root>*/work/mnt/system/System/Library/Templates/Data <root>*/work/mnt/data",
			"/staged/python -I -c * /staged/kdk-preparer.py /staged/kdk/System/Library/Extensions <root>*/work/kdk/kdk-intel",
			"chown -R root:wheel <root>*/work/kdk/kdk-intel",
			"ditto --rsrc --extattr --acl <root>*/work/kdk/kdk-intel <root>*/work/mnt/system/System/Library/Extensions",
			"sync",
		},
		reason: "golden-pristine.sh finalize is in this program, with the commands the script starts, in its order: the Data " +
			"template, fl set for each firmlink (or the list for the target's finish), the pinned KDK preparer, chown and ditto " +
			"of its output, sync. Tahoe's extensions and native roots (tahoe-donors/make install-extensions, install-native) and " +
			"the kernel file (install -o root -g wheel -m 644) are written by this program through os.Root, each file compared " +
			"with its sha256 while it is copied. The scratch folder is WORK/kdk, not a mktemp folder.",
	},
	{
		name:   "Preboot and Recovery files are installed by this program",
		python: []string{"/staged/python -I /staged/tahoe-donors/make install-role *"},
		reason: "tahoe-donors/make install-role is in this program (tahoe.Install): the same entries in the same order, owners, " +
			"modes, attributes and flags from the manifest, through os.Root opened on the group's folder.",
	},
	{
		name:   "a recipe's files are installed by this program",
		python: []string{"/staged/python -I /staged/golden-overlays.py install *"},
		reason: "golden-overlays.py and the file writing of livepatch.py are work/overlay: the same step of the same plan from " +
			"the same staged files onto the same volumes, and the same record in WORK/overlays. No command is started for it " +
			"(ditto only for a file the plan stores compressed). The plan is read and every entry of it checked before the disk " +
			"is touched; a file is written under another name, read back and renamed, where Python renamed and then compared. " +
			"work/overlay's own tests compare the two installers on the release sets' real plans.",
	},
	{
		name: "the linked kernel collections are copied without ditto",
		python: []string{
			"ditto <root>*/work/mnt/system/System/Library/KernelCollections/BootKernelExtensions.kc <root>*/work/BootKernelExtensions.kc",
			"ditto <root>*/work/mnt/system/System/Library/KernelCollections/BootKernelExtensions.kc <root>*/work/kc/BootKernelExtensions.kc",
			"ditto <root>*/work/mnt/system/System/Library/KernelCollections/BootKernelExtensions.kc.elides <root>*/work/kc/BootKernelExtensions.kc.elides",
			"ditto <root>*/work/mnt/system/System/Library/KernelCollections/SystemKernelExtensions.kc <root>*/work/kc/SystemKernelExtensions.kc",
		},
		reason: "System/Library/KernelCollections carries SF_RESTRICTED from macOS 27's filesystem.dmg; ditto tries to set " +
			"that flag on the host Mac's work folder and SIP refuses it. This program copies the bytes directly through os.Root " +
			"into WORK as plain 0644 files.",
	},
	{
		name:   "the disk's identity is engine's",
		python: []string{"diskutil info -plist disk70", "diskutil list -plist disk70"},
		golang: []string{"diskutil info -plist disk70", "diskutil apfs list -plist", "diskutil list -plist disk70"},
		must:   []string{"diskutil info -plist disk70", "diskutil apfs list -plist", "diskutil list -plist disk70"},
		exact:  true,
		reason: "engine.IdentityOf, the one copy of the rule, also reads the APFS containers (its describe): one read more, the " +
			"same identity. The USB installer's behaviour is not changed for it.",
	},
	{
		name:   "teardown retries a refused unmount without forcing",
		python: []string{"diskutil unmount <root>*/work/mnt/data"},
		golang: []string{"diskutil unmount <root>*/work/mnt/data"},
		must:   []string{"diskutil unmount <root>*/work/mnt/data"},
		reason: "On macOS, mds, fseventsd, or Rosetta can briefly hold a volume at teardown. close retries clean diskutil unmount " +
			"up to unmountTries times without forcing; if it still fails, the image stays attached as in golden-image.py.",
	},
}

// Differences that are no commands, and so not in the list above:
//
//   - macOS's own tools get a fixed environment (PATH of the system folders, LC_ALL=C) and are started by their whole
//     path; golden-image.py gives every command its whole environment and finds it on PATH. Programs and scripts of the
//     kit get exactly Python's environment: that is compared below.
//   - A recipe nothing would install, and a cache rebuild out of place, are refused before the disk is touched, not when
//     their layer is reached.
//   - A disk target without the identity the person confirmed is refused; golden-image.py takes one.
//   - build.json is also written after every step (golden-image.py: at the two cache steps and at the end).

func pattern(p string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*") + "$")
}

func matches(patterns []string, line string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return pattern(p).MatchString(line) })
}

type pythonRun struct {
	commands     []recorded
	record       *pyjson.Object
	config       *pyjson.Object
	failed       bool
	environments []map[string]string
}

func pythonScenario(t *testing.T, o *pyjson.Object) pythonRun {
	t.Helper()
	var envs []map[string]string
	for _, e := range o.List("environments") {
		m := map[string]string{}
		for k, v := range e.(*pyjson.Object).All() {
			m[k], _ = v.(string)
		}
		envs = append(envs, m)
	}
	run := pythonRun{record: o.Obj("record"), config: o.Obj("config"), failed: o.Get("error") != nil, environments: envs}
	for _, c := range o.List("commands") {
		row := c.(*pyjson.Object)
		var argv []string
		for _, a := range row.List("command") {
			argv = append(argv, a.(string))
		}
		capture, _ := row.Get("capture").(bool)
		n, _ := row.Get("environment").(interface{ Int64() (int64, error) }).Int64()
		run.commands = append(run.commands, recorded{Argv: argv, Capture: capture, Env: envs[n]})
	}
	return run
}

// compareCommands walks both lists. It returns how often each difference was used.
func compareCommands(t *testing.T, python, golang []recorded, root string) map[string]int {
	t.Helper()
	normal := func(s string) string { return strings.ReplaceAll(s, root, "<root>") }
	line := func(c recorded) string { return normal(strings.Join(c.Argv, " ")) }
	used := map[string]int{}
	i, j := 0, 0
	fail := func(format string, args ...any) {
		t.Helper()
		var around []string
		for k := max(0, j-6); k < min(len(golang), j+4); k++ {
			around = append(around, fmt.Sprintf("  go %d: %s", k, line(golang[k])))
		}
		t.Fatalf("%s\n%s", fmt.Sprintf(format, args...), strings.Join(around, "\n"))
	}
	skipOnly := func() bool { // a command only the Go assembler starts
		for _, d := range differences {
			if len(d.python) == 0 && j < len(golang) && matches(d.golang, line(golang[j])) {
				used[d.name]++
				j++
				return true
			}
		}
		return false
	}
next:
	for i < len(python) {
		for _, d := range differences {
			if len(d.python) == 0 || i+len(d.python) > len(python) {
				continue
			}
			whole := true
			for k, p := range d.python {
				whole = whole && pattern(p).MatchString(line(python[i+k]))
			}
			if !whole {
				continue
			}
			must := 0
			for j < len(golang) && !(d.exact && must == len(d.must)) {
				l := line(golang[j])
				if matches(d.golang, l) {
					if must < len(d.must) && pattern(d.must[must]).MatchString(l) {
						must++
					}
					if golang[j].Env != nil { // a program of the kit, started in place of Python's: with its environment
						want := python[i].Env
						if d.env != nil {
							want = d.env
						}
						if !reflect.DeepEqual(normalEnv(golang[j].Env, root), want) {
							fail("%s: the environment of %q differs from the one golden-image.py gives %q", d.name, l, line(python[i]))
						}
					}
					j++
				} else if !skipOnly() {
					break
				}
			}
			if must != len(d.must) {
				fail("%s: %q is missing, or out of order, where golden-image.py runs %q", d.name, d.must[must], line(python[i]))
			}
			used[d.name]++
			i += len(d.python)
			continue next
		}
		if j < len(golang) && line(python[i]) == line(golang[j]) {
			if python[i].Capture != golang[j].Capture {
				fail("%q: golden-image.py captures %v, the Go assembler %v", line(python[i]), python[i].Capture, golang[j].Capture)
			}
			if golang[j].Env != nil && !reflect.DeepEqual(normalEnv(golang[j].Env, root), python[i].Env) {
				fail("%q: the environment differs:\n  python %v\n  go     %v", line(python[i]), python[i].Env, normalEnv(golang[j].Env, root))
			}
			if kitProgram(python[i].Argv) != (golang[j].Env != nil) {
				fail("%q: a program of the kit gets the recipes' environment, one of macOS's tools never", line(python[i]))
			}
			i++
			j++
			continue
		}
		if skipOnly() {
			continue
		}
		if j < len(golang) {
			fail("golden-image.py command %d is %q; the Go assembler starts %q", i, line(python[i]), line(golang[j]))
		}
		fail("golden-image.py command %d is %q; the Go assembler starts nothing more", i, line(python[i]))
	}
	for j < len(golang) {
		if !skipOnly() {
			fail("the Go assembler also starts %q", line(golang[j]))
		}
	}
	return used
}

// kitProgram reports a command that is a program or script of the kit: a script run by sh, or something under /staged.
func kitProgram(argv []string) bool {
	return (argv[0] == "sh" && len(argv) > 1) || strings.HasPrefix(argv[0], "/staged/")
}

func normalEnv(env map[string]string, root string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		out[k] = strings.ReplaceAll(v, root, "<root>")
	}
	return out
}

// goScenario is how a scenario of testdata/record.py is set up here: the same as there.
type goScenario struct {
	world  func(w *world, c *Config)
	second bool // a failed run and the run that goes on from it
	after  bool
}

var goScenarios = map[string]goScenario{
	"full":              {},
	"displaced-preboot": {world: func(w *world, _ *Config) { w.displacePreboot = true }},
	"hardware-failure": {world: func(w *world, c *Config) {
		w.fail = func(a []string) bool { return slices.Contains(a, c.Hardware.Tool) }
	}},
	"unmount-failure": {world: func(w *world, c *Config) {
		w.fail = func(a []string) bool { return strings.Join(a, " ") == "diskutil unmount "+c.Work+"/mnt/data" }
	}},
	"overlays":      {},
	"finish":        {},
	"no-hardware":   {},
	"opencore-post": {},
	"cache":         {},
	"resume-boot-and-esp": {second: true, world: func(w *world, _ *Config) {
		w.fail = func(a []string) bool { return a[0] == "ditto" && strings.HasSuffix(a[len(a)-1], "/mnt/esp") }
	}},
	"resume-after-snapshot": {second: true, after: true, world: func(w *world, _ *Config) {
		w.fail = func(a []string) bool { return slices.Contains(a, "/staged/posts/second/apply.sh") }
	}},
	"disk": {world: func(w *world, _ *Config) { w.disk = newDiskFake() }},
}

func scenarioConfig(t *testing.T, python *pyjson.Object, root string) *Config {
	t.Helper()
	raw := mapStrings(python, false, func(s string) string { return strings.ReplaceAll(s, "<root>", root) })
	c, err := ParseConfig(pyjson.Dumps(raw, -1, false))
	must(t, err)
	return c
}

// summary is what of a build record has to be the same from both assemblers.
func summary(record *pyjson.Object, root string) string {
	r := mapStrings(record, false, func(s string) string { return strings.ReplaceAll(s, root, "<root>") }).(*pyjson.Object)
	steps := []any{}
	for _, s := range r.List("steps") {
		row := s.(*pyjson.Object)
		steps = append(steps, pyjson.New().Set("name", row.Str("name")).Set("complete", complete(row)).Set("reused", row.Get("reused") == true))
	}
	out := pyjson.New().Set("status", r.Str("status")).Set("failed", r.Has("error")).Set("steps", steps)
	for _, k := range []string{"volumes", "group_uuid", "snapshot", "owners_fixed", "manifests", "attached_device", "target", "finish", "configuration"} {
		out.Set(k, r.Get(k))
	}
	if resumed := r.Obj("resumed"); resumed != nil {
		out.Set("resumed", resumed)
	}
	return string(pyjson.Dumps(out, 1, true))
}

func TestTheSameCommandsAsGoldenImagePy(t *testing.T) {
	data, err := os.ReadFile("testdata/python-commands.json")
	must(t, err)
	v, err := pyjson.Decode(data)
	must(t, err)
	recorded := v.(*pyjson.Object)
	if recorded.Len() != len(goScenarios) {
		t.Fatalf("testdata has %d scenarios, this test %d", recorded.Len(), len(goScenarios))
	}
	used := map[string]int{}
	for _, name := range recorded.Keys() {
		t.Run(name, func(t *testing.T) {
			s := goScenarios[name]
			python := pythonScenario(t, recorded.Obj(name))
			root := t.TempDir()
			c := scenarioConfig(t, python.config, root)
			if c.Overlays != nil { // the plan record.py wrote for this scenario
				must(t, os.WriteFile(c.Overlays.Plan, []byte(`{"format": 1, "steps": [
					{"name": "darwin27-kernel", "mode": "hook", "files": []}, {"name": "golden-gate-userspace", "mode": "hook", "files": []},
					{"name": "hao", "mode": "overlay", "files": [], "step": {"script": "src/kc-hook.sh"}}, {"name": "selectors", "mode": "overlay", "files": []},
					{"name": "metal", "mode": "hook", "files": []}, {"name": "esp", "mode": "overlay", "files": []}]}`), 0o644))
			}
			kernel := c.Kernel
			makeDonors(t, c)
			if c.Kernel != kernel {
				t.Fatalf("the kernel is at %s here and at %s there", c.Kernel, kernel)
			}
			b, w := worldBuild(t, c)
			if s.world != nil {
				s.world(w, c)
			}
			err := began(t, b)
			if (err != nil) != python.failed {
				t.Fatalf("golden-image.py failed: %v; the Go assembler: %v", python.failed, err)
			}
			for k, n := range compareCommands(t, python.commands, w.calls, root) {
				used[k] += n
			}
			if got, want := summary(readRecord(t, c), root), summary(python.record, "<root>"); got != want {
				t.Errorf("the build records differ\n--- go\n%s\n--- python\n%s", got, want)
			}
			if !s.second {
				return
			}
			again := pythonScenario(t, recorded.Obj(name).Obj("resumed"))
			c2 := scenarioConfig(t, again.config, root).with("image", filepath.Join(root, "b/target.img"))
			prior, err := ReadPrior(c.Work)
			must(t, err)
			w.fail, w.calls, w.config = nil, nil, c2.with("image", c.Image) // the failed run's image is the one attached
			b2, _ := worldBuild(t, c2)
			b2.Runner, b2.Prior, b2.AfterSnapshot = answering{w}, prior, s.after
			if err := began(t, b2); err != nil {
				t.Fatalf("the run that goes on: %v", err)
			}
			for k, n := range compareCommands(t, again.commands, w.calls, root) {
				used[k] += n
			}
			if got, want := summary(readRecord(t, c2), root), summary(again.record, "<root>"); got != want {
				t.Errorf("the records of the run that went on differ\n--- go\n%s\n--- python\n%s", got, want)
			}
		})
	}
	for _, d := range differences {
		if used[d.name] == 0 && !t.Failed() {
			t.Errorf("the difference %q was never met: take it off the list", d.name)
		}
	}
}

// testdata/python-commands.json is what golden-image.py does now.
func TestThePythonRecordIsCurrent(t *testing.T) {
	python, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14 on this Mac: the record cannot be made again")
	}
	if out, err := exec.Command(python, "-I", "-B", "testdata/record.py", "--check").CombinedOutput(); err != nil {
		t.Fatalf("%s%v", out, err)
	}
	if out, err := exec.Command(python, "-I", "-B", "testdata/record_kit.py").CombinedOutput(); err != nil {
		t.Fatalf("%s%v", out, err)
	}
	if out, _ := exec.Command("git", "status", "--porcelain", "testdata/kit").Output(); len(out) > 0 {
		t.Fatalf("pipeline/kit.py now renders other bytes than testdata/kit has:\n%s", out)
	}
}

// A recipe the plan installs from the overlays gets its files from this program, on the volumes the build made, and its
// record where golden-overlays.py wrote it; a staged file with other bytes stops the build at that recipe.
func TestARecipesFilesComeFromTheOverlays(t *testing.T) {
	data, err := os.ReadFile("testdata/python-commands.json")
	must(t, err)
	v, err := pyjson.Decode(data)
	must(t, err)
	for _, tampered := range []bool{false, true} {
		root := t.TempDir()
		python := pythonScenario(t, v.(*pyjson.Object).Obj("overlays"))
		c := scenarioConfig(t, python.config, root)
		files := filepath.Join(root, "overlay-files")
		c = c.with("overlays", pyjson.New().Set("plan", c.Overlays.Plan).Set("files", files).Set("installer", c.Overlays.Installer).Set("livepatch", c.Overlays.Livepatch))
		must(t, os.MkdirAll(filepath.Join(files, "usr/lib"), 0o755))
		must(t, os.MkdirAll(filepath.Join(files, "EFI/OC"), 0o755))
		must(t, os.WriteFile(filepath.Join(files, "usr/lib/selectors.dylib"), []byte("selectors"), 0o644))
		must(t, os.WriteFile(filepath.Join(files, "EFI/OC/hao.plist"), []byte("for the EFI partition"), 0o644))
		if tampered {
			must(t, os.WriteFile(filepath.Join(files, "EFI/OC/hao.plist"), []byte("other bytes"), 0o644))
		}
		must(t, os.WriteFile(c.Overlays.Plan, []byte(`{"format": 1, "steps": [
			{"name": "darwin27-kernel", "mode": "hook", "files": []}, {"name": "golden-gate-userspace", "mode": "hook", "files": []},
			{"name": "hao", "mode": "overlay", "files": [], "step": {"script": "src/kc-hook.sh"}},
			{"name": "selectors", "mode": "overlay", "dirs": {}, "files": [{"path": "usr/lib/selectors.dylib", "volume": "system", "mode": "0755",
				"owner": "root:wheel", "flags": [], "sha256": "`+work.SHA256([]byte("selectors"))+`"}]},
			{"name": "metal", "mode": "hook", "files": []},
			{"name": "esp", "mode": "overlay", "files": [{"path": "EFI/OC/hao.plist", "volume": "esp", "sha256": "`+work.SHA256([]byte("for the EFI partition"))+`"}]}]}`), 0o644))
		makeDonors(t, c)
		b, _ := worldBuild(t, c)
		err := began(t, b)
		record, rerr := os.ReadFile(filepath.Join(c.Work, "overlays/selectors.json"))
		must(t, rerr)
		for _, part := range []string{`"recipe": "selectors"`, `"path": "usr/lib/selectors.dylib"`, `"before": null`, `"after": "` + work.SHA256([]byte("selectors")) + `"`} {
			if !strings.Contains(string(record), part) {
				t.Errorf("the record of selectors has no %s:\n%s", part, record)
			}
		}
		_, esp := os.Stat(filepath.Join(c.Work, "overlays/esp.json"))
		if tampered {
			var stop *work.Stop
			if !errors.As(err, &stop) || stop.What != "the files of esp were not installed" || stop.Left != "nothing of esp was written" ||
				stop.Why != "EFI/OC/hao.plist: the staged file does not match the plan's sha256" {
				t.Errorf("a staged file with other bytes: %v", err)
			}
			if esp == nil {
				t.Error("the refused recipe has a record")
			}
			continue
		}
		must(t, err)
		must(t, esp)
	}
}
