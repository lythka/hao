package overlay_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// simple is one recipe "r": an edit of usr/lib/a, a new usr/lib/b and a new Library/c on Data.
func simple(w *world) {
	w.put("system", "usr/share/firmlinks", firmlinks, 0o644)
	w.put("system", "usr/lib/a", "old a", 0o644)
	w.mkdir("data", "Library", 0o755)
	w.steps = []obj{
		{"name": "kept", "stage": "oclp-hook", "mode": "hook", "files": []any{}},
		{"name": "r", "stage": "post", "mode": "overlay", "dirs": obj{}, "files": []any{
			w.stage("system", "usr/lib/a", "new a", obj{"base": obj{"path": "usr/lib/a", "sha256": sum("old a"), "edited": true}}),
			w.stage("system", "usr/lib/b", "new b", nil),
			w.stage("data", "Library/c", "new c", nil),
		}},
	}
}

func (w *world) step(name string) obj {
	for _, s := range w.steps {
		if s["name"] == name {
			return s
		}
	}
	w.t.Fatal("no step " + name)
	return nil
}

func (w *world) file(step, path string) obj {
	for _, f := range w.step(step)["files"].([]any) {
		if f.(obj)["path"] == path {
			return f.(obj)
		}
	}
	w.t.Fatal("no file " + path)
	return nil
}

func (w *world) add(step, key string, entry any) {
	s := w.step(step)
	l, _ := s[key].([]any)
	s[key] = append(l, entry)
}

// refusal is one thing that is wrong, and what each installer does about it.
type refusal struct {
	name    string
	setup   func(w *world)
	recipe  string // default "r"
	volumes []string
	golang  string // a part of this package's refusal; "": it installs
	python  bool   // golden-overlays.py refuses
	// stricter is why this package refuses what golden-overlays.py installs
	stricter string
}

var refusals = []refusal{
	{name: "nothing is wrong", setup: func(*world) {}},
	{name: "a wrong file there, where the new one is an edit of it", python: true, golang: "the overlay was made from",
		setup: func(w *world) { w.put("system", "usr/lib/a", "another a", 0o644) }},
	{name: "a wrong file there, where the new one replaces it whole", python: true, golang: "it replaces that file whole, and only that file",
		setup: func(w *world) {
			w.put("system", "usr/lib/a", "another a", 0o644)
			w.file("r", "usr/lib/a")["base"].(obj)["edited"] = false
		}},
	{name: "the file the new one was made from is missing", python: true, golang: "usr/lib/a is None here",
		setup: func(w *world) { must(w.t, os.Remove(filepath.Join(w.roots["system"], "usr/lib/a"))) }},
	{name: "a link where the file the new one was made from should be", python: true, golang: "usr/lib/a is None here",
		setup: func(w *world) {
			must(w.t, os.Rename(filepath.Join(w.roots["system"], "usr/lib/a"), filepath.Join(w.roots["system"], "usr/lib/real")))
			must(w.t, os.Symlink("real", filepath.Join(w.roots["system"], "usr/lib/a")))
		}},
	{name: "a wrong staged file", python: true, golang: "usr/lib/b: the staged file does not match the plan's sha256",
		setup: func(w *world) { w.put("files", "usr/lib/b", "tampered", 0o644) }},
	{name: "a staged file is missing", python: true, golang: "usr/lib/b: its staged file cannot be read",
		setup: func(w *world) { must(w.t, os.Remove(filepath.Join(w.files, "usr/lib/b"))) }},
	{name: "a staged file is a link to the right bytes", golang: "usr/lib/b: its staged file cannot be read",
		stricter: "root reads the staged files: a link there can point at any file of the Mac, so only a plain file is read",
		setup: func(w *world) {
			must(w.t, os.Rename(filepath.Join(w.files, "usr/lib/b"), filepath.Join(w.files, "usr/lib/elsewhere")))
			must(w.t, os.Symlink("elsewhere", filepath.Join(w.files, "usr/lib/b")))
		}},
	{name: "a link on the way to a staged file", golang: "its staged file cannot be reached",
		stricter: "the same: the staged folder is entered name by name and no link is followed",
		setup: func(w *world) {
			must(w.t, os.Rename(filepath.Join(w.files, "usr"), filepath.Join(w.dir, "moved")))
			must(w.t, os.Symlink(filepath.Join(w.dir, "moved"), filepath.Join(w.files, "usr")))
		}},
	{name: "a path that leaves the volume", golang: "the path ../outside/x leaves the volume",
		stricter: "golden-overlays.py joins the path to the mount point and writes MOUNT/../outside/x, outside the volume",
		setup:    func(w *world) { w.add("r", "files", w.stage("system", "../outside/x", "x", nil)) }},
	{name: "a path that leaves the volume further down", golang: "leaves the volume",
		stricter: "the same",
		setup: func(w *world) {
			w.mkdir("system", "usr/lib", 0o755)
			w.add("r", "files", w.stage("system", "usr/lib/../../../outside/y", "y", nil))
		}},
	{name: "an absolute path", golang: "is absolute",
		stricter: "golden-overlays.py's Path(MOUNT, '/abs') is /abs: it writes the file at that path of the build Mac",
		setup: func(w *world) {
			real, err := filepath.EvalSymlinks(w.dir) // no link on the way, as on most of a Mac's disk
			must(w.t, err)
			abs := filepath.Join(real, "abs/z")
			must(w.t, os.MkdirAll(filepath.Dir(abs), 0o755))
			must(w.t, os.WriteFile(abs, []byte("z"), 0o644))
			w.add("r", "files", obj{"path": abs, "volume": "system", "sha256": sum("z"), "flags": []any{}, "mode": "0644", "owner": "root:wheel"})
		}},
	{name: "a path that is not in its plain form", golang: "is not in its plain form",
		stricter: "usr//lib/d is another spelling of a path; no plan hao makes has one, and two spellings of one file are two entries",
		setup: func(w *world) {
			f := w.stage("system", "usr/lib/d", "d", nil)
			f["path"] = "usr//lib/d"
			w.add("r", "files", f)
		}},
	{name: "a link in the way: a folder above the file", python: true, golang: "usr/alias is a link: a patch never writes through one",
		setup: func(w *world) {
			must(w.t, os.Symlink("lib", filepath.Join(w.roots["system"], "usr/alias")))
			w.add("r", "files", w.stage("system", "usr/alias/x", "x", nil))
		}},
	{name: "a link in the way: a folder above a folder to make", python: true, golang: "Library/alias is a link: a patch never writes through one",
		setup: func(w *world) {
			must(w.t, os.Symlink("/", filepath.Join(w.roots["data"], "Library/alias")))
			w.step("r")["dirs"] = obj{"Library/alias/made": obj{"mode": "0755", "owner": "root:wheel", "volume": "data"}}
		}},
	{name: "a link in the way: a folder above a link to make", python: true, golang: "Library/alias is a link: a patch never writes through one",
		setup: func(w *world) {
			must(w.t, os.Symlink(".", filepath.Join(w.roots["data"], "Library/alias")))
			w.add("r", "links", obj{"path": "Library/alias/l", "volume": "data", "target": "c"})
		}},
	{name: "a link in the way: a folder above the file the new one was made from", golang: "usr/alias is a link: a patch never writes through one",
		stricter: "golden-overlays.py reads the file through the link; here a file of the image is only read where the plan says it is",
		setup: func(w *world) {
			must(w.t, os.Symlink("lib", filepath.Join(w.roots["system"], "usr/alias")))
			w.file("r", "usr/lib/a")["base"].(obj)["path"] = "usr/alias/a"
		}},
	{name: "a declared folder is a link", python: true, golang: "Library/F is a link: a patch never writes through one",
		setup: func(w *world) {
			must(w.t, os.Symlink(".", filepath.Join(w.roots["data"], "Library/F")))
			w.step("r")["dirs"] = obj{"Library/F": obj{"mode": "0700", "owner": "root:wheel", "volume": "data"}}
			w.step("r")["folders"] = []any{"Library/F"}
		}},
	{name: "a declared folder is a file", python: true, golang: "Library/F is not a folder here",
		setup: func(w *world) {
			w.put("data", "Library/F", "a file", 0o644)
			w.step("r")["dirs"] = obj{"Library/F": obj{"mode": "0700", "owner": "root:wheel", "volume": "data"}}
			w.step("r")["folders"] = []any{"Library/F"}
		}},
	{name: "a file where a folder above the new file should be", python: true, golang: "usr/lib/f is not a folder here",
		setup: func(w *world) {
			w.put("system", "usr/lib/f", "a file", 0o644)
			w.add("r", "files", w.stage("system", "usr/lib/f/under", "u", nil))
		}},
	{name: "a folder where the new file goes", python: true, golang: "a folder is there",
		setup: func(w *world) { w.mkdir("system", "usr/lib/b", 0o755) }},
	{name: "a folder where a link goes", python: true, golang: "a link is never put in its place",
		setup: func(w *world) {
			w.mkdir("data", "Library/l", 0o755)
			w.add("r", "links", obj{"path": "Library/l", "volume": "data", "target": "c"})
		}},
	{name: "a recipe that keeps its own step", recipe: "kept", python: true, golang: "kept is not installed from the overlays in this plan", setup: func(*world) {}},
	{name: "a recipe the plan does not have", recipe: "nobody", python: true, golang: "nobody is not installed from the overlays in this plan", setup: func(*world) {}},
	{name: "the Data volume is not mounted", volumes: []string{"system"}, python: true, golang: "Library/c: no data volume given", setup: func(*world) {}},
	{name: "no firmlink of the image puts the path on Data", python: true, golang: "Library/c: planned on Data, but no firmlink of this image covers it",
		setup: func(w *world) { w.put("system", "usr/share/firmlinks", "/private/var\tprivate/var\n", 0o644) }},
	{name: "the image has no firmlinks", python: true, golang: "Library/c: planned on Data, but the image has no usr/share/firmlinks",
		setup: func(w *world) { must(w.t, os.Remove(filepath.Join(w.roots["system"], "usr/share/firmlinks"))) }},
	{name: "a path that must not be there is", python: true, golang: "Library/c is there: another recipe made it",
		setup: func(w *world) {
			w.put("data", "Library/c", "there", 0o644)
			w.step("r")["preconditions"] = []any{obj{"path": "Library/c", "present": false, "why": "another recipe made it", "volume": "data"}}
		}},
	{name: "a path that must be there is missing", python: true, golang: "usr/lib/z is missing: macOS has it",
		setup: func(w *world) {
			w.step("r")["preconditions"] = []any{obj{"path": "usr/lib/z", "present": true, "why": "macOS has it"}}
		}},
	{name: "a precondition on a path behind a link inside the volume",
		setup: func(w *world) {
			must(w.t, os.Symlink("lib", filepath.Join(w.roots["system"], "usr/alias")))
			w.step("r")["preconditions"] = []any{obj{"path": "usr/alias/a", "present": true, "why": "macOS has it", "volume": "system"}}
		}},
	{name: "a precondition on a path behind a link that leaves the volume", golang: "Library/out/x cannot be looked at on the data volume",
		stricter: "golden-overlays.py follows the link and looks at a file of the build Mac; here what the image holds is not known, so nothing is installed",
		setup: func(w *world) {
			must(w.t, os.MkdirAll(filepath.Join(w.dir, "outside"), 0o755))
			must(w.t, os.WriteFile(filepath.Join(w.dir, "outside/x"), []byte("x"), 0o644))
			must(w.t, os.Symlink(filepath.Join(w.dir, "outside"), filepath.Join(w.roots["data"], "Library/out")))
			w.step("r")["preconditions"] = []any{obj{"path": "Library/out/x", "present": true, "why": "it is there", "volume": "data"}}
		}},
	{name: "a flag hao does not set", python: true, golang: `the flag "bogus" is not one hao sets`,
		setup: func(w *world) { w.file("r", "usr/lib/b")["flags"] = []any{"bogus"} }},
	{name: "a user the image and this Mac do not have", python: true, golang: "unknown user hao_nobody_here",
		setup: func(w *world) { w.file("r", "usr/lib/b")["owner"] = "hao_nobody_here:wheel" }},
	{name: "a file on no volume", python: true, golang: "usr/lib/b: it names no volume",
		setup: func(w *world) { w.file("r", "usr/lib/b")["volume"] = nil }},
	{name: "a link on the EFI partition", volumes: []string{"system", "data", "esp"}, python: true, golang: `the link EFI/l: it names the volume "esp"`,
		setup: func(w *world) { w.add("r", "links", obj{"path": "EFI/l", "volume": "esp", "target": "x"}) }},
	{name: "a mode that is no mode", python: true, golang: `the mode "rwx" is not octal`,
		setup: func(w *world) { w.file("r", "usr/lib/b")["mode"] = "rwx" }},
	{name: "the same file twice", golang: "usr/lib/b is in it as a file and as a file",
		stricter: "golden-overlays.py installs the file twice; two entries for one path cannot both be meant",
		setup:    func(w *world) { w.add("r", "files", w.stage("system", "usr/lib/b", "new b", nil)) }},
}

// snapshot is every volume of the world with its dates, to see that nothing was touched.
func (w *world) snapshot() map[string][]assemble.Entry {
	out := map[string][]assemble.Entry{}
	for v, dir := range w.roots {
		out[v] = list(w.t, dir)
	}
	return out
}

func TestRefusals(t *testing.T) {
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			volumes := c.volumes
			if volumes == nil {
				volumes = []string{"system", "data"}
			}
			recipe := c.recipe
			if recipe == "" {
				recipe = "r"
			}
			dir := t.TempDir()
			py, golang := newWorld(t, filepath.Join(dir, "py"), volumes...), newWorld(t, filepath.Join(dir, "go"), volumes...)
			for _, w := range []*world{py, golang} {
				simple(w)
				c.setup(w)
			}
			before := golang.snapshot()
			got := golang.golang([]string{recipe}, false, nil)
			switch {
			case c.golang == "" && got.refused != "":
				t.Fatalf("this package refuses: %s", got.refused)
			case c.golang != "" && !strings.Contains(got.refused, c.golang):
				t.Fatalf("this package says %q, not %q", got.refused, c.golang)
			}
			if c.golang != "" {
				// refused before the first change: the volumes are as they were, to the nanosecond
				if !strings.Contains(got.refused, "[nothing of "+recipe+" was written]") && !strings.Contains(got.refused, "[nothing was written]") {
					t.Errorf("the refusal does not say that nothing was written: %s", got.refused)
				}
				after := golang.snapshot()
				for v := range before {
					for _, d := range (assemble.Compare{Times: true}).Differences(before[v], after[v]) {
						t.Errorf("refused, and %s changed: %s", v, d)
					}
				}
				if !strings.Contains(got.refused, recipe) && !strings.Contains(got.refused, "install plan") {
					t.Errorf("the refusal does not name the recipe: %s", got.refused)
				}
			}
			want := py.python([]string{recipe}, false, "")
			if (want.refused != "") != c.python {
				t.Fatalf("golden-overlays.py refuses: %q; expected to refuse: %v", want.refused, c.python)
			}
			switch {
			case c.python == (c.golang != ""):
				if c.stricter != "" {
					t.Error("the two decide the same, and the table says why they do not")
				}
			case c.golang == "":
				t.Error("golden-overlays.py refuses what this package installs")
			case c.stricter == "":
				t.Error("this package refuses what golden-overlays.py installs, and the table does not say why")
			}
			if c.golang == "" && !c.python {
				sameRecords(t, want.records, got.records)
				sameTrees(t, py, golang, py.steps)
			}
		})
	}
}

// oldOrNew checks the rule of a stop: every file of the step holds its old bytes or its new ones with the new mode,
// nothing with a temporary name is left, and it returns how many are new.
func oldOrNew(t *testing.T, w *world, old map[string]string) int {
	t.Helper()
	fresh := 0
	for _, f := range rows(w.step("caches")["files"]) {
		path, volume := f["path"].(string), f["volume"].(string)
		data, err := os.ReadFile(filepath.Join(w.roots[volume], path))
		had, was := old[volume+":"+path]
		switch {
		case err != nil && !was:
		case err != nil:
			t.Errorf("%s is gone", path)
		case sum(string(data)) == f["sha256"]:
			fresh++
			if st, _ := os.Stat(filepath.Join(w.roots[volume], path)); volume != "esp" && st.Mode().Perm() != 0o644 && f["mode"] == "0644" {
				t.Errorf("%s has the new bytes and the mode %v", path, st.Mode().Perm())
			}
		case was && string(data) == had:
		default:
			t.Errorf("%s holds %q: neither what was there nor the new file", path, data)
		}
	}
	for _, dir := range w.roots {
		filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error {
			if strings.Contains(filepath.Base(p), ".hao-") {
				t.Errorf("%s was left behind", p)
			}
			return nil
		})
	}
	return fresh
}

// TestAStopAtAnyFile stops the second recipe of the plan at every file, at each point of its installation: while it is
// copied, before it gets its name, and after. Each time every file is the old one or the new one, nothing is left over,
// and the stop names the recipe and the file.
func TestAStopAtAnyFile(t *testing.T) {
	probe := newWorld(t, filepath.Join(t.TempDir(), "probe"), "system", "data", "esp")
	everything(probe, false)
	var paths []string
	for _, f := range rows(probe.step("caches")["files"]) {
		paths = append(paths, f["path"].(string))
	}
	full := &os.PathError{Op: "write", Path: "x", Err: unix.ENOSPC}
	for _, how := range []string{"stopped while copying", "the volume is full", "stopped before the rename", "stopped after the file"} {
		for k, at := range paths {
			t.Run(how+"/"+at, func(t *testing.T) {
				w := newWorld(t, filepath.Join(t.TempDir(), "w"), "system", "data", "esp")
				everything(w, false)
				old := map[string]string{}
				for _, f := range rows(w.step("caches")["files"]) {
					if data, err := os.ReadFile(filepath.Join(w.roots[f["volume"].(string)], f["path"].(string))); err == nil {
						old[f["volume"].(string)+":"+f["path"].(string)] = string(data)
					}
				}
				if out := w.golang([]string{"libraries"}, false, nil); out.refused != "" {
					t.Fatal(out.refused)
				}
				in, _, done := w.installer(false)
				defer done()
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				stopped := errors.New("the person stopped the build")
				in.SetFault(func(point, path string) error {
					if path != at {
						return nil
					}
					switch {
					case how == "stopped while copying" && point == "copy":
						cancel(stopped)
					case how == "the volume is full" && point == "copy":
						return full
					case how == "stopped before the rename" && point == "rename":
						cancel(stopped)
						return stopped
					case how == "stopped after the file" && point == "made":
						cancel(stopped)
					}
					return nil
				})
				_, err := in.Install(ctx, nil, "caches")
				last := how == "stopped after the file" && k == len(paths)-1
				var stop *work.Stop
				if !errors.As(err, &stop) {
					if last && err == nil { // nothing left to stop: links and dates are quick and go on
						return
					}
					t.Fatalf("the stop is %v", err)
				}
				fresh := oldOrNew(t, w, old)
				wantFresh, named := k, at
				if how == "stopped after the file" {
					wantFresh = k + 1
					if k+1 < len(paths) {
						named = paths[k+1]
					} else {
						named = "Library/There/link"
					}
				}
				if fresh != wantFresh {
					t.Errorf("%d files are new, %d were installed before the stop", fresh, wantFresh)
				}
				if !strings.Contains(stop.What, "caches") || !strings.Contains(stop.What, named) {
					t.Errorf("the stop does not name the recipe and the file %s: %q", named, stop.What)
				}
				if !strings.Contains(stop.Left, "each complete") || !strings.Contains(stop.Left, named) {
					t.Errorf("the stop does not say what is on the volumes: %q", stop.Left)
				}
				if how == "the volume is full" {
					if !strings.Contains(stop.Why, "the volume is full") {
						t.Errorf("a full volume is not named: %q", stop.Why)
					}
				} else if !strings.Contains(stop.Why, "it was stopped") && !errors.Is(err, stopped) {
					t.Errorf("the stop is not the person's: %q", stop.Why)
				}
			})
		}
	}
}

// A staged file that changes between its check and its copy is not installed.
func TestAStagedFileThatChangesAfterItsCheck(t *testing.T) {
	w := newWorld(t, filepath.Join(t.TempDir(), "w"), "system", "data")
	simple(w)
	in, _, done := w.installer(false)
	defer done()
	in.SetFault(func(point, path string) error {
		if point == "made" && path == "usr/lib/a" {
			return os.WriteFile(filepath.Join(w.files, "usr/lib/b"), []byte("tampered"), 0o644)
		}
		return nil
	})
	_, err := in.Install(context.Background(), nil, "r")
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, "it changed after it was checked") || !strings.Contains(stop.What, "usr/lib/b") {
		t.Fatalf("the stop is %v", err)
	}
	if _, err := os.Lstat(filepath.Join(w.roots["system"], "usr/lib/b")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the changed file was installed")
	}
	if data, _ := os.ReadFile(filepath.Join(w.roots["system"], "usr/lib/a")); string(data) != "new a" {
		t.Errorf("the file before it is %q", data)
	}
	found, _ := filepath.Glob(filepath.Join(w.roots["system"], "usr/lib/.hao-*"))
	if len(found) > 0 {
		t.Errorf("left behind: %v", found)
	}
}

// A file stored compressed goes through ditto with golden-overlays.py's arguments, inside the folder it is written to.
func TestCompressedThroughDitto(t *testing.T) {
	w := newWorld(t, filepath.Join(t.TempDir(), "w"), "system")
	w.steps = []obj{{"name": "r", "mode": "overlay", "files": []any{w.stage("system", "usr/lib/packed", strings.Repeat("packed ", 9000), obj{"flags": []any{"compressed"}})}}}
	in, _, done := w.installer(false)
	defer done()
	var calls [][]string
	in.Tool = func(ctx context.Context, argv ...string) error {
		calls = append(calls, argv)
		data, err := os.ReadFile(argv[2])
		if err != nil {
			return err
		}
		return os.WriteFile(argv[3], data, 0o600)
	}
	record, err := in.Install(context.Background(), nil, "r")
	must(t, err)
	folder := filepath.Join(w.roots["system"], "usr/lib") + "/"
	if len(calls) != 1 || len(calls[0]) != 4 || calls[0][0] != "/usr/bin/ditto" || calls[0][1] != "--hfsCompression" ||
		!strings.HasPrefix(calls[0][2], folder+".hao-patch-packed.") || calls[0][3] != calls[0][2]+".z" {
		t.Errorf("ditto was called as %q", calls)
	}
	if len(record.Files) != 1 || len(record.Files[0].NotSet) != 2 { // uid and gid, without root
		t.Errorf("the record is %+v", record.Files)
	}
	found, _ := filepath.Glob(folder + ".hao-*")
	if len(found) > 0 {
		t.Errorf("left behind: %v", found)
	}
	// a copy that reads other bytes is refused, and the place stays empty
	in.Tool = func(ctx context.Context, argv ...string) error { return os.WriteFile(argv[3], []byte("other"), 0o600) }
	must(t, os.Remove(folder+"packed"))
	if _, err := in.Install(context.Background(), nil, "r"); err == nil || !strings.Contains(err.Error(), "its compressed copy reads other bytes") {
		t.Errorf("a wrong compressed copy: %v", err)
	}
	if found, _ := filepath.Glob(folder + "*"); len(found) > 0 {
		t.Errorf("left behind: %v", found)
	}
}

func TestPlanIsCheckedWhenRead(t *testing.T) {
	for text, why := range map[string]string{
		`[]`:            "it is not an object",
		`{"format": 2}`: "it is not format 1",
		`{"format": 1}`: "it has no steps",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay"}, {"name": "a", "mode": "hook"}]}`:                                                             "the recipe a is in it twice",
		`{"format": 1, "steps": [{"name": "../a", "mode": "overlay"}]}`:                                                                                         "its name is no recipe's",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "files": [{"path": "x", "volume": "system", "sha256": "12"}]}]}`:                              "x has no sha256",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "folders": ["x"]}]}`:                                                                          "dirs does not say which",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "dirs": {"x": {"volume": "system", "xattrs": {"n": "zz"}}}}]}`:                                "the attribute n is not hexadecimal",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "dirs": {"x": {"volume": "system", "owner": "a b:c"}}}]}`:                                     "is no user and group",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "links": [{"path": "l", "volume": "data", "target": ""}]}]}`:                                  "the link l points nowhere",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "preconditions": [{"path": "p", "why": "x"}]}]}`:                                              "does not say whether it is to be there",
		`{"format": 1, "steps": [{"name": "a", "mode": "overlay", "files": [{"path": "x", "volume": "system", "sha256": "` + sum("") + `", "mtime": "now"}]}]}`: "mtime is not a number",
	} {
		_, err := overlay.ParsePlan([]byte(text))
		var stop *work.Stop
		if !errors.As(err, &stop) || !strings.Contains(stop.Why, why) || stop.Left != "nothing was written" {
			t.Errorf("%s: %v, not %q", text, err, why)
		}
	}
	// a recipe on its own step is not looked into
	plan, err := overlay.ParsePlan([]byte(`{"format": 1, "steps": [{"name": "a", "mode": "hook", "files": [{"path": "/x"}], "step": {"script": "s"}}]}`))
	must(t, err)
	if s := plan.Step("a"); s == nil || !s.Then || s.Mode != "hook" || plan.Step("b") != nil {
		t.Errorf("the step is %+v", s)
	}
}

// failing cannot set flags.
type failing struct{ recorder }

func (f *failing) Chflags(at overlay.Place, n vol.Node, flags uint32) error {
	if flags != 0 {
		return unix.EPERM
	}
	return nil
}

// A file whose flags cannot be set after it got its name is the new file, and the stop says so.
func TestAFileInPlaceWithoutItsFlags(t *testing.T) {
	w := newWorld(t, filepath.Join(t.TempDir(), "w"), "system", "data")
	simple(w)
	w.file("r", "usr/lib/b")["flags"] = []any{"restricted"}
	in, _, done := w.installer(false)
	defer done()
	in.Attr = &overlay.Attributes{Privileged: true, Set: &failing{}}
	_, err := in.Install(context.Background(), nil, "r")
	var stop *work.Stop
	if !errors.As(err, &stop) || stop.What != "installing r stopped at usr/lib/b" || !strings.Contains(stop.Why, "its flags could not be set") ||
		stop.Left != "1 of 3 files of r are in place, each complete; usr/lib/b is the new file too, without all of its flags; every one after it is as it was" {
		t.Fatalf("the stop is %#v", stop)
	}
	if data, _ := os.ReadFile(filepath.Join(w.roots["system"], "usr/lib/b")); string(data) != "new b" {
		t.Errorf("the file is %q", data)
	}
	if _, err := os.Lstat(filepath.Join(w.roots["data"], "Library/c")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a file after it was installed")
	}
}
