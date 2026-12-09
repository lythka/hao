package cryptex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// The fold (golden-gate-shared-cache's fold.py): the OS cryptex's x86_64 cache becomes a rebuilt family that holds the
// System's on-disk providers as cache images, and those files leave the System, so dyld loads nothing at a cache
// install path from the disk.

const (
	sidecar    = "hao-cache-provider" // beside the cache; the family's guest metadata, not a cache file
	foldRecord = "System/Library/CoreServices/golden-gate-shared-cache.json"
)

func refuse(format string, a ...any) error {
	return &cachefix.Refused{Text: "golden-gate-shared-cache: " + fmt.Sprintf(format, a...)}
}

// reviewed is providers.txt: the install paths, without the leading slash, of the R, C and N lines.
type reviewed struct{ required, companions, notLoaded []string }

func readReviewed(path string) (*reviewed, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r := &reviewed{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			return nil, fmt.Errorf("%s: a line names no path: %q", path, line)
		}
		rel := strings.TrimLeft(strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(line, " \t"), f[0])), "/")
		switch f[0] {
		case "R":
			r.required = append(r.required, rel)
		case "C":
			r.companions = append(r.companions, rel)
		case "N":
			r.notLoaded = append(r.notLoaded, rel)
		default:
			return nil, fmt.Errorf("%s: a line of kind %q", path, f[0])
		}
	}
	sort.Strings(r.notLoaded)
	return r, nil
}

// artifact is what the fold reads of a rebuilt family: its cache files, the roots it retires and the bytes of each
// provider.
type artifact struct {
	dir       string
	files     []string
	roots     []string
	providers map[string]string
	revision  any
	commit    any
	dirty     any
}

// cacheFiles are the x86_64 family's files in DIR (main, subcaches, .map, .atlas) by name, links left out.
func cacheFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), cachefix.Stem) && e.Type()&os.ModeSymlink == 0 {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func text(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return "None"
	}
	return strings.Trim(string(pyjson.Dumps(v, -1, false)), `"`)
}

func loadArtifact(dir string) (*artifact, error) {
	build, err := readObject(filepath.Join(dir, "build.json"))
	if err != nil {
		return nil, err
	}
	if !build.Has("system") {
		return nil, refuse("build.json names no system")
	}
	rawSystem := text(build.Get("system"))
	system := strings.TrimRight(rawSystem, "/") + "/"
	realSystem := ""
	if r, err := filepath.EvalSymlinks(rawSystem); err == nil {
		realSystem = strings.TrimRight(r, "/") + "/"
	}
	a := &artifact{dir: dir, providers: map[string]string{},
		revision: build.Get("revision"), commit: build.Get("git_commit"), dirty: build.Get("git_dirty")}
	roots, err := os.ReadFile(filepath.Join(dir, "retired-roots.txt"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(roots)) {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
			a.roots = append(a.roots, strings.TrimLeft(strings.TrimSpace(line), "/"))
		}
	}
	provenance, err := readObject(filepath.Join(dir, "provider-provenance.json"))
	if err != nil {
		return nil, err
	}
	sources := provenance.Obj("provider_sources")
	if schema, ok := provenance.Int("schema"); !ok || schema != 1 || sources == nil {
		return nil, refuse("provider-provenance.json is not schema 1 with provider_sources")
	}
	for _, name := range sources.Keys() {
		entry := sources.Obj(name)
		if entry == nil {
			return nil, refuse("provider %s: its record is no object", name)
		}
		origin, _ := entry.Get("origin").(string)
		entryPath := text(entry.Get("path"))
		if origin == "system" && !strings.HasPrefix(entryPath, system) && (realSystem == "" || !strings.HasPrefix(entryPath, realSystem)) {
			return nil, refuse("provider %s: %s is not under the artifact system %s", name, entryPath, system)
		}
		if origin != "system" && origin != "file" {
			return nil, refuse("provider %s: unknown origin %s", name, pyRepr(entry.Get("origin")))
		}
		root, sum := strings.TrimLeft(text(entry.Get("install_path")), "/"), entry.Str("sha256")
		if have, ok := a.providers[root]; ok && have != sum {
			return nil, refuse("provider-provenance.json names /%s twice with different bytes", root)
		} else if !ok {
			a.providers[root] = sum
		}
	}
	if a.files, err = cacheFiles(dir); err != nil {
		return nil, err
	}
	if !slices.Contains(a.files, cachefix.Stem) {
		return nil, refuse("%s has no %s", dir, cachefix.Stem)
	}
	return a, nil
}

func pyRepr(v any) string {
	switch t := v.(type) {
	case string:
		return "'" + t + "'"
	case nil:
		return "None"
	}
	return string(pyjson.Dumps(v, -1, false))
}

func pyStrings(v []string) string {
	if len(v) == 0 {
		return "none"
	}
	q := make([]string, len(v))
	for i, s := range v {
		q[i] = "'" + s + "'"
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// checkRoots: the artifact's roots are the reviewed providers, all required ones, nothing unreviewed, none twice.
func checkRoots(roots []string, r *reviewed) error {
	found := slices.Compact(slices.Sorted(slices.Values(roots)))
	if len(found) != len(roots) {
		return refuse("retired-roots.txt lists a root twice")
	}
	var unreviewed, missing []string
	for _, root := range found {
		if !slices.Contains(r.required, root) && !slices.Contains(r.companions, root) {
			unreviewed = append(unreviewed, root)
		}
	}
	for _, root := range slices.Compact(slices.Sorted(slices.Values(r.required))) {
		if !slices.Contains(found, root) {
			missing = append(missing, root)
		}
	}
	if len(unreviewed)+len(missing) > 0 {
		return refuse("retired roots differ from src/providers.txt (not reviewed: %s; required but not folded in: %s)", pyStrings(unreviewed), pyStrings(missing))
	}
	return nil
}

// checkProviders: every root is a file of the System with the bytes the artifact folded in. AUDITED has the sha256 of
// the System's files the source audit hashed, by path: those are not read again.
func checkProviders(ctx context.Context, system string, a *artifact, audited map[string]string) (*pyjson.Object, error) {
	var problems []string
	found := pyjson.New()
	for _, root := range a.roots {
		want, ok := a.providers[root]
		path := filepath.Join(system, root)
		switch {
		case !ok:
			problems = append(problems, root+": no provider-provenance record")
		case !regular(path):
			problems = append(problems, root+": not a file on this System")
		default:
			have, err := audited["/"+root], error(nil)
			if have == "" {
				have, err = work.HashFile(ctx, nil, path, nil)
			}
			if err != nil {
				return nil, err
			}
			if have != want {
				problems = append(problems, fmt.Sprintf("%s: %s on this System, the cache holds %s", root, have[:12], want[:min(12, len(want))]))
			} else {
				found.Set(root, want)
			}
		}
	}
	if len(problems) > 0 {
		return nil, refuse("%d provider(s) differ from the artifact (rebuild it from this image): %s", len(problems), strings.Join(problems, "; "))
	}
	return found, nil
}

// fnmatch is Python's fnmatch.fnmatchcase: * any run, ? any one, [seq] and [!seq] a set; a slash is a character
// like any other.
func fnmatch(name, pattern string) bool {
	var b strings.Builder
	b.WriteString(`(?s)\A`)
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(pattern) && pattern[j] == '!' {
				j++
			}
			if j < len(pattern) && pattern[j] == ']' {
				j++
			}
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j >= len(pattern) {
				b.WriteString(`\[`)
				continue
			}
			set := strings.ReplaceAll(pattern[i+1:j], `\`, `\\`)
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			} else if strings.HasPrefix(set, "^") {
				set = `\` + set
			}
			b.WriteString("[" + set + "]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`\z`)
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

// stillLoaded splits the images of the family that are files of the System, dyld aside: those a pattern allows to
// stay because no process loads them on this Mac, and those dyld would load from the disk.
func stillLoaded(system string, images, allowed, retiring []string) (kept, left []string) {
	for _, p := range cachefix.Overridden(system, images) {
		rel := strings.TrimLeft(p, "/")
		if slices.Contains(retiring, rel) {
			continue
		}
		if slices.ContainsFunc(allowed, func(pattern string) bool { return fnmatch(rel, pattern) }) {
			kept = append(kept, p)
		} else {
			left = append(left, p)
		}
	}
	return kept, left
}
