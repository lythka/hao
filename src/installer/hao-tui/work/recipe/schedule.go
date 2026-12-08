package recipe

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// What a post recipe (System read-only) may write: the EFI partition, and Data through the image's firmlinks.
var notSystem = []string{"EFI/", "Preboot/", "System/Volumes/"}

// The script of a recipe's target step, by its stage.
var stepScript = map[string]string{"oclp-hook": "src/kc-hook.sh", "post": "apply.sh"}

// Firmlinks are the folders a firmlink puts on the Data volume, from SYSTEM's usr/share/firmlinks; nil when it has none.
func Firmlinks(system string) ([]string, bool) {
	b, err := os.ReadFile(filepath.Join(system, "usr/share/firmlinks"))
	if system == "" || err != nil {
		return nil, false
	}
	out := []string{}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) != "" {
			name, _, _ := strings.Cut(line, "\t")
			out = append(out, strings.Trim(name, "/"))
		}
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// volumeOf is the volume a recipe of STAGE writes PATH on: "system" for every oclp-hook path, for a post "esp" (EFI/...),
// "data" (under a firmlink) or "system"; "" where an installer may not write it.
func volumeOf(path, stage string, links []string, known bool) string {
	outside := slices.ContainsFunc(notSystem, func(p string) bool { return strings.HasPrefix(path, p) })
	if stage == "oclp-hook" {
		if outside {
			return ""
		}
		return "system"
	}
	if strings.HasPrefix(path, "EFI/") {
		return "esp"
	}
	if outside {
		return ""
	}
	if known && slices.ContainsFunc(links, func(f string) bool { return under(path, f) }) {
		return "data"
	}
	return "system"
}

// InstallOptions say how the recipes of a build install, beyond what the overlays hold.
type InstallOptions struct {
	ForceHook []string          // recipes kept on their own step
	System    string            // the macOS 27 System, for its firmlinks; empty: not known
	Pinned    map[string]string // path: sha256 a later step requires byte for byte; a writer of other bytes keeps its step
}

// kinds says of each recipe whether it has a target step, whether that step does everything itself ("whole"), and whether
// all its files come with a layer before the recipes.
func (t *Tree) kinds(names []string) (noHook, split, layered []string, err error) {
	for _, name := range names {
		p, err := t.Recipe(name)
		if err != nil {
			return nil, nil, nil, err
		}
		script := stepScript[str(get(p, "stage"))]
		step := script != "" && isFile(filepath.Join(t.Patches, name, script))
		switch {
		case !step:
			noHook = append(noHook, name)
		case !truthy(get(get(p, "target_step"), "whole")):
			split = append(split, name)
		}
		files := list(get(p, "files"))
		if len(files) > 0 && !slices.ContainsFunc(files, func(f any) bool { return !truthy(get(f, "layer")) }) {
			layered = append(layered, name)
		}
	}
	return noHook, split, layered, nil
}

// InstallPlan says, for each recipe of STEPS in run order, whether its files install from the overlays in OUT (what Make
// wrote there; RES is its result) or it stays on its own step, as pipeline/overlays.py schedule() does, with each recipe's
// declared preconditions. The plan is the build's overlay-plan.json: {"format", "steps", "deferred", "counts"}. It refuses a
// set where a recipe without a step cannot install from the overlays, and one where a deferred path would be made before
// what it waits for.
func (t *Tree) InstallPlan(steps []Step, res *Result, out string, o InstallOptions) (pyjson.Object, error) {
	plan, err := t.installPlan(steps, res, out, o)
	if err != nil {
		var s *work.Stop
		if errors.As(err, &s) {
			return nil, err
		}
		return nil, &work.Stop{What: "the recipes cannot be installed from the files made here", Why: err.Error(), Left: "nothing was installed", Err: err}
	}
	return plan, nil
}

func (t *Tree) installPlan(rows []Step, res *Result, out string, o InstallOptions) (pyjson.Object, error) {
	names := make([]string, len(rows))
	order, stageOf := map[string]int{}, map[string]string{}
	for i, r := range rows {
		names[i], order[r.Name], stageOf[r.Name] = r.Name, i, r.Stage
	}
	noHook, split, layered, err := t.kinds(names)
	if err != nil {
		return nil, err
	}
	links, known := Firmlinks(o.System)
	volume := func(path, stage string) any {
		if v := volumeOf(path, stage, links, known); v != "" {
			return v
		}
		return nil
	}
	// the manifests, by pack name order as they are read
	manifests := map[string]pyjson.Object{}
	var packs []string
	for _, f := range manifestFiles(out) {
		m, err := readObject(f)
		if err != nil {
			return nil, err
		}
		pack := str(get(m, "pack"))
		if _, there := manifests[pack]; !there {
			packs = append(packs, pack)
		}
		manifests[pack] = m
	}
	members := func(m pyjson.Object, key string) pyjson.Object {
		o, _ := get(m, key).(pyjson.Object)
		return o
	}
	madeSHA := map[string]any{}
	meta, linkMeta, dirs := map[string]pyjson.Object{}, map[string]pyjson.Object{}, map[string]pyjson.Object{}
	var dirOrder []string
	for _, pack := range packs {
		m := manifests[pack]
		for _, f := range members(m, "files") {
			madeSHA[f.Key] = get(f.Value, "sha256")
			meta[f.Key] = append(slices.Clone(f.Value.(pyjson.Object)), pyjson.Member{Key: "pack", Value: pack})
		}
		for _, f := range members(m, "links") {
			linkMeta[f.Key] = append(slices.Clone(f.Value.(pyjson.Object)), pyjson.Member{Key: "pack", Value: pack})
		}
		for _, d := range members(m, "dirs") {
			if _, there := dirs[d.Key]; !there {
				dirs[d.Key] = d.Value.(pyjson.Object)
				dirOrder = append(dirOrder, d.Key)
			}
		}
	}
	byPath := map[string]Outcome{}
	for _, r := range res.Report {
		byPath[r.Path] = r
	}
	ledger := res.Ledger
	writes := map[string][]string{}
	for _, p := range ledger.Paths {
		for _, w := range ledger.Entries[p].Writers {
			writes[w.Recipe] = append(writes[w.Recipe], p)
		}
	}
	inOrder := func(n string) bool { _, ok := order[n]; return ok }
	mode, reason := map[string]string{}, map[string]string{}
	for _, row := range rows {
		name, stage := row.Name, row.Stage
		paths := slices.Clone(writes[name])
		slices.Sort(paths)
		why := ""
		switch {
		case slices.Contains(o.ForceHook, name):
			why = "kept on its hook (--hook)"
		case stage != "oclp-hook" && stage != "post":
			why = "stage " + stage
		case len(paths) == 0:
			if !slices.Contains(split, name) && !slices.Contains(layered, name) {
				why = "declares no files"
			}
		default:
			for _, p := range paths {
				r, reported := byPath[p]
				stepped := slices.ContainsFunc(ledger.Entries[p].Writers, func(w Writer) bool {
					return inOrder(w.Recipe) && !slices.Contains(noHook, w.Recipe) && w.Recipe != name
				})
				// made on the target: a split recipe's own step makes its deferred paths; a recipe without a step leaves
				// it to another writer's step
				if reported && r.Outcome == "deferred" && (slices.Contains(split, name) || slices.Contains(noHook, name) && stepped) {
					continue
				}
				if !reported || r.Outcome != "made" {
					why = p + " is not materialised"
					if reported {
						why = p + " is " + r.Outcome
						if r.Reason != "" {
							why += ": " + r.Reason
						}
					}
					break
				}
				if want, pinned := o.Pinned[p]; pinned && r.Recipe == name && madeSHA[p] != any(want) {
					have := "none"
					if s, ok := madeSHA[p].(string); ok {
						have = s
					}
					why = fmt.Sprintf("%s is pinned by sha256 (%s) and the overlay holds other bytes (%s)", p, want[:min(12, len(want))], have[:min(12, len(have))])
					break
				}
				var foreign []string
				for _, w := range ledger.Entries[p].Writers {
					if !inOrder(w.Recipe) {
						foreign = append(foreign, w.Recipe)
					}
				}
				if foreign != nil {
					why = fmt.Sprintf("%s is also written by %s, which this build leaves out", p, strings.Join(foreign, ", "))
					break
				}
				installed := slices.Clone(r.Paths)
				installed = append(installed, strs(get(r.entry, "dirs"))...)
				installed = append(installed, strs(get(r.entry, "links"))...)
				for _, f := range installed {
					v := volumeOf(f, stage, links, known)
					if v == "" || stage == "post" && v == "system" {
						where := "another volume"
						if v != "" {
							where = "System is read-only after the snapshot"
						}
						why = fmt.Sprintf("%s: a %s recipe cannot install it here (%s)", f, stage, where)
						break
					}
				}
				if why != "" {
					break
				}
			}
		}
		mode[name], reason[name] = "overlay", why
		switch {
		case why != "":
			mode[name] = "hook"
		case len(paths) > 0:
			reason[name] = fmt.Sprintf("every declared file made on the host (%d)", len(paths))
		case slices.Contains(layered, name):
			reason[name] = "its files come with a layer before the recipes"
		default:
			reason[name] = "declares no files: its target step only"
		}
	}
	sorted := slices.Sorted(maps.Keys(ledger.Entries))
	for changed := true; changed; { // an overlay writer never precedes a hook writer of the same path
		changed = false
		for _, path := range sorted {
			var writers []string
			for _, w := range ledger.Entries[path].Writers {
				if inOrder(w.Recipe) {
					writers = append(writers, w.Recipe)
				}
			}
			for i, a := range writers {
				at := slices.IndexFunc(writers[i+1:], func(b string) bool { return mode[b] == "hook" })
				// a deferred path is made on the target by a step, not installed by A's overlay: no order to keep
				stepless := slices.Contains(split, a) || slices.Contains(noHook, a)
				if mode[a] == "overlay" && at >= 0 && !(stepless && byPath[path].Outcome == "deferred") {
					mode[a], reason[a] = "hook", fmt.Sprintf("%s: %s edits it after on its hook", path, writers[i+1+at])
					changed = true
				}
			}
		}
	}
	var stuck []string
	for _, n := range names {
		if (slices.Contains(noHook, n) || slices.Contains(split, n)) && mode[n] == "hook" {
			stuck = append(stuck, fmt.Sprintf("%s (%s)", n, reason[n]))
		}
	}
	if stuck != nil {
		slices.Sort(stuck)
		return nil, fmt.Errorf("no hook to fall back on: %s", strings.Join(stuck, "; "))
	}
	filesOf, linksOf := map[string][]pyjson.Object{}, map[string][]pyjson.Object{}
	created, folders := map[string][]string{}, map[string][]string{}
	for _, r := range res.Report {
		if r.Outcome != "made" {
			continue
		}
		created[r.Recipe] = append(created[r.Recipe], strs(get(r.entry, "dirs"))...)
		if truthy(get(r.entry, "folder")) {
			folders[r.Recipe] = append(folders[r.Recipe], r.Path)
		}
		if truthy(get(r.entry, "archive")) { // tar -xp gives a folder already there its attributes too
			folders[r.Recipe] = append(folders[r.Recipe], strs(get(r.entry, "dirs"))...)
		}
		if !inOrder(r.Recipe) || mode[r.Recipe] != "overlay" {
			continue
		}
		check, _ := get(r.entry, "base").(pyjson.Object)
		for _, w := range strs(get(r.entry, "writers")) {
			if mode[w] != "overlay" {
				check = nil
			}
		}
		if base := str(get(check, "path")); check != nil && base != r.Path && ledger.Entries[base] != nil {
			check = nil // another declared file: changed by the time this installs
		}
		for _, p := range r.Paths {
			m, ok := meta[p]
			if !ok {
				return nil, fmt.Errorf("%s was made but is in no manifest", p)
			}
			row := append(slices.Clone(m), pyjson.Member{Key: "path", Value: p}, pyjson.Member{Key: "volume", Value: volume(p, stageOf[r.Recipe])})
			if check != nil && p == r.Path {
				row = append(row, pyjson.Member{Key: "base", Value: check})
			}
			filesOf[r.Recipe] = append(filesOf[r.Recipe], row)
		}
		for _, p := range strs(get(r.entry, "links")) { // an unpacked archive's symbolic links
			linksOf[r.Recipe] = append(linksOf[r.Recipe], append(slices.Clone(linkMeta[p]), pyjson.Member{Key: "path", Value: p},
				pyjson.Member{Key: "volume", Value: volume(p, stageOf[r.Recipe])}))
		}
	}
	byName := func(a, b pyjson.Object) int { return strings.Compare(str(get(a, "path")), str(get(b, "path"))) }
	var planned []any
	counts := map[string]int{}
	installedAt, systemAfter := map[string]int{}, map[string]int{}
	for _, row := range rows {
		name := row.Name
		step := pyjson.Object{{Key: "name", Value: name}, {Key: "stage", Value: row.Stage}, {Key: "mode", Value: mode[name]}, {Key: "reason", Value: reason[name]}}
		if slices.Contains(split, name) {
			step.Set("step", true) // after its files: the target step, for what only the target makes
		}
		counts[mode[name]]++
		if mode[name] == "overlay" {
			files := slices.Clone(filesOf[name])
			slices.SortStableFunc(files, byName)
			list := []any{}
			for _, f := range files {
				list = append(list, f)
				installedAt[str(get(f, "path"))] = order[name]
				if get(f, "volume") == any("system") {
					systemAfter[name] = order[name]
				}
			}
			counts["files"] += len(files)
			step.Set("files", list)
			stepDirs := pyjson.Object{}
			sortedDirs := slices.Clone(dirOrder)
			slices.Sort(sortedDirs)
			for _, d := range sortedDirs {
				if slices.Contains(created[name], d) || slices.ContainsFunc(files, func(f pyjson.Object) bool { return strings.HasPrefix(str(get(f, "path")), d+"/") }) {
					stepDirs = append(stepDirs, pyjson.Member{Key: d, Value: append(slices.Clone(dirs[d]), pyjson.Member{Key: "volume", Value: volume(d, row.Stage)})})
				}
			}
			step.Set("dirs", stepDirs)
			if f := folders[name]; len(f) > 0 {
				f = slices.Clone(f)
				slices.Sort(f)
				step.Set("folders", slices.Compact(f))
			}
			if l := linksOf[name]; len(l) > 0 {
				l = slices.Clone(l)
				slices.SortStableFunc(l, byName)
				list := []any{}
				for _, x := range l {
					list = append(list, x)
				}
				step.Set("links", list)
			}
		}
		// the installed files the build checks, present or absent, before the recipe's turn
		p, err := t.Recipe(name)
		if err != nil {
			return nil, err
		}
		if pre := list(get(p, "preconditions")); len(pre) > 0 {
			checks := []any{}
			for _, x := range pre {
				v := volumeOf(str(get(x, "path")), row.Stage, links, known)
				if v == "" {
					v = "system"
				}
				o, _ := x.(pyjson.Object)
				checks = append(checks, append(slices.Clone(o), pyjson.Member{Key: "volume", Value: v}))
			}
			step.Set("preconditions", checks)
		}
		planned = append(planned, step)
	}
	deferredAt := map[string]int{}
	waiting := []any{}
	for _, r := range res.Report {
		if r.Outcome == "deferred" && inOrder(r.Recipe) {
			waiting = append(waiting, append(slices.Clone(r.entry), pyjson.Member{Key: "runs_in", Value: r.Recipe}))
			deferredAt[r.Path] = order[r.Recipe]
		}
	}
	// refuse a plan where a deferred step would run before what it waits for
	for _, r := range res.Report {
		if r.Outcome != "deferred" || !inOrder(r.Recipe) {
			continue
		}
		at := order[r.Recipe]
		for _, a := range r.After {
			if a == overlays {
				var late []string
				for n, i := range systemAfter {
					if i > at {
						late = append(late, n)
					}
				}
				if late != nil {
					slices.Sort(late)
					return nil, fmt.Errorf("%s waits for every overlay file, but %s install System files after %s runs", r.Path, strings.Join(late, ", "), r.Recipe)
				}
				continue
			}
			i, installed := installedAt[a]
			j, made := deferredAt[a]
			if installed && i > at || made && j > at {
				return nil, fmt.Errorf("%s waits for %s, which is made after %s runs", r.Path, a, r.Recipe)
			}
		}
	}
	return pyjson.Object{{Key: "format", Value: 1}, {Key: "steps", Value: planned}, {Key: "deferred", Value: waiting},
		{Key: "counts", Value: pyjson.Object{{Key: "overlay", Value: counts["overlay"]}, {Key: "hook", Value: counts["hook"]}, {Key: "files", Value: counts["files"]}}}}, nil
}

// manifestFiles are the manifests of the overlays in OUT, in the order of their folders' names.
func manifestFiles(out string) []string {
	found, _ := filepath.Glob(filepath.Join(out, "*", "manifest.json"))
	slices.SortFunc(found, func(a, b string) int { return strings.Compare(filepath.Dir(a), filepath.Dir(b)) })
	return found
}
