package overlay_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
)

// The real plans and overlays of the release sets, installed by golden-overlays.py and by this package into plain
// folders that hold what the plan expects to find, taken from Apple's image. proof/compare.sh sets it up:
//
//	HAO_OVERLAY_PROOF    the folder work/recipe/proof/compare.sh left: PROOF/CASE/python (the overlays) and
//	                     PROOF/CASE/python.meta/overlay-plan.json
//	HAO_OVERLAY_SYSTEM   the macOS 27 System image, mounted read-only
//	HAO_OVERLAY_LAYERS   folders of what a base layer puts over the System before the recipes (Tahoe's native roots and
//	                     extensions), with ":" between them
//	HAO_OVERLAY_HARDWARE the payload of OCLP's hardware overlay, the layer before the recipes: a file a recipe replaces or
//	                     edits there is taken from it by its sha256
//	HAO_OVERLAY_WORK     a folder for what this makes; a case's folder is removed first, so nothing is kept from a run
//	HAO_OVERLAY_VOLUMES  cmd/hao-volumes, built
//	HAO_OVERLAY_CASES    the sets, with ":" between them
//	HAO_OVERLAY_ESP      optional: a folder with two mounted FAT volumes, "py" and "go", used as the EFI partitions (the
//	                     builder VM; without it they are plain folders, which keep modes a FAT volume does not have)

// apple is where Apple's image keeps what the base layers put on VOLUME: the System itself, and the Data template.
func apple(system, volume string) string {
	switch volume {
	case "system":
		return system
	case "data":
		return filepath.Join(system, "System/Library/Templates/Data")
	}
	return ""
}

type seedCount struct {
	folders, files, links, fromStaged, fromLayers, fromHardware int
	bytes                                                       int64
	missing                                                     []string
}

func fileSum(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(from, to string, mode fs.FileMode) (int64, error) {
	in, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(to, mode.Perm())
	}
	return n, err
}

// byHash is every file below DIR by its sha256.
func byHash(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if dir == "" {
		return out
	}
	must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		sum, err := fileSum(p)
		out[sum] = p
		return err
	}))
	return out
}

// seed makes, for each volume, a folder with what PLAN's steps expect to find after the base layers: every folder on
// the way to a planned path and every planned folder that Apple's image or one of Tahoe's donor folders (LAYERS) has,
// with its mode (a link as the link); every file they have where the plan puts one; the file each planned file was made
// from or replaces, which when they do not have it with the plan's sha256 is the staged file itself (a file a base layer
// installs from the kit, as the kernel) or the file with that sha256 in OCLP's hardware payload (HARDWARE); the
// firmlinks, and the users and groups.
func seed(t *testing.T, plan *overlay.Plan, system string, layers []string, hardware map[string]string, staged string, roots map[string]string) seedCount {
	t.Helper()
	var c seedCount
	done := map[string]bool{}
	// one name of a volume, as the base layers leave it; it reports whether what is below can be looked at
	one := func(volume, rel string, leaf bool) bool {
		key := volume + "\x00" + rel
		from := apple(system, volume)
		if from == "" {
			return false
		}
		src, dst := filepath.Join(from, rel), filepath.Join(roots[volume], rel)
		if done[key] {
			st, err := os.Lstat(dst)
			return err == nil && st.IsDir()
		}
		done[key] = true
		if volume == "system" { // a base layer's file is what the recipes find
			for _, layer := range layers {
				if _, err := os.Lstat(filepath.Join(layer, rel)); err == nil {
					src = filepath.Join(layer, rel)
					c.fromLayers++
					break
				}
			}
		}
		st, err := os.Lstat(src)
		if err != nil {
			return false
		}
		if _, err := os.Lstat(dst); err == nil { // a file the plan expects was put there, and its folders
			return st.IsDir()
		}
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(src)
			must(t, err)
			must(t, os.Symlink(target, dst))
			c.links++
		case st.IsDir():
			must(t, os.Mkdir(dst, 0o700))
			must(t, os.Chmod(dst, st.Mode().Perm()))
			c.folders++
			return true
		case st.Mode().IsRegular() && leaf:
			n, err := copyFile(src, dst, st.Mode())
			must(t, err)
			c.files++
			c.bytes += n
		}
		return false
	}
	path := func(volume, rel string) {
		parts := strings.Split(rel, "/")
		for i := range parts {
			if !one(volume, strings.Join(parts[:i+1], "/"), i == len(parts)-1) {
				return
			}
		}
	}
	// expect puts the file F was made from at its place when the walk above did not leave it there
	expect := func(f overlay.File) {
		dst := filepath.Join(roots[f.Volume], f.Base.Path)
		if got, _ := fileSum(dst); got == f.Base.SHA256 {
			return
		}
		src := ""
		if got, _ := fileSum(filepath.Join(staged, f.Path)); got == f.Base.SHA256 {
			src = filepath.Join(staged, f.Path)
			c.fromStaged++
		} else if p, ok := hardware[f.Base.SHA256]; ok {
			src = p
			c.fromHardware++
		} else {
			c.missing = append(c.missing, fmt.Sprintf("%s (sha256 %s)", f.Base.Path, f.Base.SHA256))
			return
		}
		if _, err := os.Lstat(dst); err == nil {
			must(t, os.Remove(dst))
			c.files--
		}
		must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		n, err := copyFile(src, dst, 0o644)
		must(t, err)
		c.bytes += n
	}
	for _, dir := range roots {
		must(t, os.MkdirAll(dir, 0o755))
	}
	path("system", "usr/share/firmlinks")
	path("data", "private/etc/passwd")
	path("data", "private/etc/group")
	installed := map[string]bool{} // what an earlier recipe of the plan leaves is not expected of the base layers
	for _, s := range plan.Steps {
		for _, d := range s.Dirs {
			if d.Volume != "" {
				path(d.Volume, d.Path)
			}
		}
		for _, f := range s.Files {
			path(f.Volume, f.Path)
			if f.Base != nil && !installed[f.Volume+"\x00"+f.Base.Path] {
				path(f.Volume, f.Base.Path)
				expect(f)
			}
		}
		for _, f := range s.Files {
			installed[f.Volume+"\x00"+f.Path] = true
		}
		for _, l := range s.Links {
			path(l.Volume, l.Path)
		}
		for _, p := range s.Preconditions {
			path(p.Volume, p.Path)
		}
	}
	return c
}

func TestRealInstall(t *testing.T) {
	proof, system, workDir, volumes := os.Getenv("HAO_OVERLAY_PROOF"), os.Getenv("HAO_OVERLAY_SYSTEM"), os.Getenv("HAO_OVERLAY_WORK"), os.Getenv("HAO_OVERLAY_VOLUMES")
	if proof == "" || system == "" || workDir == "" || volumes == "" {
		t.Skip("the real plans and overlays are not here: see proof/compare.sh")
	}
	cases := strings.Split(os.Getenv("HAO_OVERLAY_CASES"), ":")
	if cases[0] == "" {
		cases = []string{"beta-v0.0.1", "golden-gate-26B131", "generic"}
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(workDir, name)
			if _, err := os.Stat(dir); err == nil {
				unlockAll(dir)
				must(t, os.RemoveAll(dir))
			}
			must(t, os.MkdirAll(dir, 0o755))
			planFile := filepath.Join(proof, name, "python.meta/overlay-plan.json")
			overlays := filepath.Join(proof, name, "python")
			plan, err := overlay.ReadPlan(planFile)
			must(t, err)
			var raw struct {
				Steps []obj `json:"steps"`
			}
			data, err := os.ReadFile(planFile)
			must(t, err)
			must(t, json.Unmarshal(data, &raw))
			files := filepath.Join(dir, "files")
			worlds := map[string]*world{}
			for _, kind := range []string{"seed", "py", "go", "py-root", "go-root"} {
				w := &world{t: t, dir: filepath.Join(dir, kind), roots: map[string]string{}, files: files, plan: planFile}
				for _, v := range []string{"system", "data", "esp"} {
					w.roots[v] = filepath.Join(w.dir, "mnt", v)
				}
				worlds[kind] = w
			}
			// the staged files, linked by pipeline/overlays.py stage_files as golden-run stages them
			staging := &world{t: t, dir: filepath.Join(dir, "stage"), roots: map[string]string{"system": filepath.Join(dir, "stage/none")}, files: files, plan: planFile}
			must(t, os.MkdirAll(staging.roots["system"], 0o755))
			if out := staging.python([]string{}, false, overlays); out.refused != "" {
				t.Fatal(out.refused)
			}
			var layers []string
			if l := os.Getenv("HAO_OVERLAY_LAYERS"); l != "" {
				layers = strings.Split(l, ":")
			}
			c := seed(t, plan, system, layers, byHash(t, os.Getenv("HAO_OVERLAY_HARDWARE")), files, worlds["seed"].roots)
			if len(c.missing) > 0 {
				t.Fatalf("the plan expects %d files that no source has: %s", len(c.missing), strings.Join(c.missing, "; "))
			}
			t.Logf("what the plan expects to find: %d folders, %d files and %d links from Apple's image and Tahoe's donor folders (%d names from the donors), %d files from OCLP's hardware payload by their sha256, and %d that a base layer installs from the kit (the staged file itself); %d bytes",
				c.folders, c.files, c.links, c.fromLayers, c.fromHardware, c.fromStaged, c.bytes)
			for _, kind := range []string{"py", "go", "py-root", "go-root"} {
				must(t, os.MkdirAll(worlds[kind].dir, 0o755))
				if out, err := exec.Command("/bin/cp", "-Rc", filepath.Join(worlds["seed"].dir, "mnt"), filepath.Join(worlds[kind].dir, "mnt")).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			if esp := os.Getenv("HAO_OVERLAY_ESP"); esp != "" {
				worlds["py"].roots["esp"], worlds["go"].roots["esp"] = filepath.Join(esp, "py"), filepath.Join(esp, "go")
				for _, kind := range []string{"py", "go"} { // emptied: nothing of an earlier case is on them
					found, err := os.ReadDir(worlds[kind].roots["esp"])
					must(t, err)
					for _, e := range found {
						if !strings.HasPrefix(e.Name(), ".") { // not the volume's own .fseventsd and the like
							must(t, os.RemoveAll(filepath.Join(worlds[kind].roots["esp"], e.Name())))
						}
					}
				}
			}
			// every owner the plan names is the same number in the image's own tables and on this Mac, where Python asks
			owners := map[string]bool{}
			for _, s := range plan.Steps {
				for _, f := range s.Files {
					owners[f.Owner] = true
				}
				for _, d := range s.Dirs {
					owners[d.Owner] = true
				}
				for _, l := range s.Links {
					owners[l.Owner] = true
				}
			}
			names := slices.Sorted(func(yield func(string) bool) {
				for o := range owners {
					if !yield(o) {
						return
					}
				}
			})
			for _, o := range names {
				who, group, _ := strings.Cut(o, ":")
				for _, x := range [][2]string{{who, "passwd"}, {group, "group"}} {
					if x[0] == "" || strings.Trim(x[0], "0123456789") == "" {
						continue
					}
					theirs, here := "", ""
					table, err := os.ReadFile(filepath.Join(apple(system, "data"), "private/etc", x[1]))
					must(t, err)
					for _, line := range strings.Split(string(table), "\n") {
						if parts := strings.Split(line, ":"); len(parts) > 2 && parts[0] == x[0] && theirs == "" {
							theirs = parts[2]
						}
					}
					if x[1] == "passwd" {
						if u, err := user.Lookup(x[0]); err == nil {
							here = u.Uid
						}
					} else if g, err := user.LookupGroup(x[0]); err == nil {
						here = g.Gid
					}
					if theirs == "" || theirs != here {
						t.Errorf("%s is %q in the image's own %s and %q on this Mac, where golden-overlays.py asks", x[0], theirs, x[1], here)
					}
				}
			}
			t.Logf("the owners of the plan: %q; each name is the same number in the image's own passwd and group and on this Mac", names)

			want, got := worlds["py"].python(nil, false, ""), worlds["go"].golang(nil, false, nil)
			if want.refused != "" || got.refused != "" {
				t.Fatalf("golden-overlays.py: %q; this package: %q", want.refused, got.refused)
			}
			sameRecords(t, want.records, got.records)
			entries, onDate := sameTrees(t, worlds["py"], worlds["go"], raw.Steps)
			// the same with cmd/hao-volumes itself, and its lists kept
			for _, v := range []string{"system", "data", "esp"} {
				var lists [2]string
				for i, kind := range []string{"py", "go"} {
					lists[i] = filepath.Join(dir, kind+"-"+v+".jsonl")
					out, err := exec.Command(volumes, "list", worlds[kind].roots[v]).Output()
					must(t, err)
					must(t, os.WriteFile(lists[i], out, 0o644))
				}
				out, err := exec.Command(volumes, "compare", lists[0], lists[1]).CombinedOutput()
				if err != nil {
					t.Errorf("hao-volumes compare %s: %v\n%.3000s", v, err, out)
				}
				t.Logf("hao-volumes compare, %s: %s", v, strings.TrimSpace(string(out)))
			}
			nFiles, links, folders := 0, 0, 0
			for _, r := range got.records {
				var rec struct {
					Files   []any `json:"files"`
					Links   []any `json:"links"`
					Folders []any `json:"folders"`
				}
				must(t, json.Unmarshal([]byte(r), &rec))
				nFiles, links, folders = nFiles+len(rec.Files), links+len(rec.Links), folders+len(rec.Folders)
			}
			dates := 0
			for _, paths := range dated(raw.Steps) {
				dates += len(paths)
			}
			t.Logf("%d recipes installed by both: %d files, %d links, %d folders in the records, each record the same bytes; %d entries of the three volumes equal; of %d paths the plan dates, %d have that date in both and the others the time of a later recipe's write in both",
				len(got.records), nFiles, links, folders, entries, dates, onDate)

			// told that they are root: the owner and flag calls of every path
			wantRoot, gotRoot := worlds["py-root"].python(nil, true, ""), worlds["go-root"].golang(nil, true, nil)
			if wantRoot.refused != "" || gotRoot.refused != "" {
				t.Fatalf("told it is root: golden-overlays.py: %q; this package: %q", wantRoot.refused, gotRoot.refused)
			}
			sameCalls(t, wantRoot.calls, gotRoot.calls)
			sameRecords(t, wantRoot.records, gotRoot.records)
			sameTrees(t, worlds["py-root"], worlds["go-root"], raw.Steps)
			kinds := map[string]int{}
			for _, c := range gotRoot.calls {
				op, rest, _ := strings.Cut(c, " ")
				_, numbers, _ := strings.Cut(rest, "\t")
				kinds[op+" "+numbers]++
			}
			var said []string
			for k, n := range kinds {
				said = append(said, fmt.Sprintf("%s: %d", k, n))
			}
			sort.Strings(said)
			must(t, os.WriteFile(filepath.Join(dir, "root-calls-go.txt"), []byte(strings.Join(gotRoot.calls, "\n")+"\n"), 0o644))
			must(t, os.WriteFile(filepath.Join(dir, "root-calls-python.txt"), []byte(strings.Join(wantRoot.calls, "\n")+"\n"), 0o644))
			t.Logf("told it is root: %d owner and flag calls by golden-overlays.py, %d here, the same for each of %d paths: %s",
				len(wantRoot.calls), len(gotRoot.calls), len(byPath(gotRoot.calls)), strings.Join(said, "; "))
			if bytes.Contains([]byte(strings.Join(said, ";")), []byte("chflags")) == false && name != "generic" {
				t.Error("no flag call was made: the plan's restricted files were not reached")
			}
		})
	}
}
