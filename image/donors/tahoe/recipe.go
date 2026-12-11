package tahoe

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// recipeFile says what hao needs of macOS Tahoe, for every Tahoe build. The Python tools read the same file.
const recipeFile = "release/host-tools/tahoe-donors/recipes/intel-donors.json"

// recipe is the part of recipeFile that is used here. Paths have no leading slash.
type recipe struct {
	SystemRoots    []string          `json:"system_roots"` // taken only where macOS 27 has no Intel code of its own
	BuildTools     []string          `json:"build_tools"`
	ExtensionRoots []string          `json:"extensions_roots"`
	KeepRoots      []string          `json:"keep_donor_roots"` // taken always
	PairedRoots    map[string]string `json:"kext_paired_roots"`
	OptionalRoots  []string          `json:"optional_roots"`
	ExcludedNames  []string          `json:"excluded_names"`
	DriverKit      struct {
		Path     string   `json:"path"`
		Required []string `json:"required_families"`
		Optional []string `json:"optional_families"`
		OwnerUID *uint32  `json:"owner_uid"`
	} `json:"driverkit"`
	OSCache struct {
		Path     string   `json:"path"`
		Families []string `json:"families"`
	} `json:"os_cache"`
	CacheImages     []cutImage `json:"cache_images"`
	Arch            string     `json:"basesystem_arch"`
	Layout          string     `json:"boot_layout"` // beside the recipe
	RequiredVolumes []string   `json:"layout_required_volumes"`
	PrebootExclude  []string   `json:"preboot_exclude"`
	ImageRoles      []string   `json:"required_image_roles"`
	Policy          string     `json:"replacement_policy"`

	rules []rule
}

// rule is a line of the Preboot and Recovery layout: where a file goes, and where it comes from.
type rule struct{ volume, to, from string }

func readRecipe(top string) (*recipe, error) {
	file := filepath.Join(top, recipeFile)
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var r recipe
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if r.Arch == "" || len(r.SystemRoots) == 0 || len(r.BuildTools) == 0 || !filepath.IsLocal(r.Layout) {
		return nil, fmt.Errorf("%s: it does not say what is needed", file)
	}
	for _, p := range slices.Concat(r.SystemRoots, r.BuildTools, r.ExtensionRoots, []string{r.DriverKit.Path, r.OSCache.Path}) {
		if !filepath.IsLocal(p) || path.Clean(p) != p {
			return nil, fmt.Errorf("%s: %q is not a path inside macOS", file, p)
		}
	}
	for _, c := range r.CacheImages {
		if !filepath.IsLocal(c.Path) || path.Clean(c.Path) != c.Path {
			return nil, fmt.Errorf("%s: %q is not a path inside macOS", file, c.Path)
		}
		if !strings.HasPrefix(c.Family, "dyld_shared_cache_") || filepath.Base(c.Family) != c.Family || c.Metadata == nil {
			return nil, fmt.Errorf("%s: it does not say which cache %s is cut out of, or what the file gets", file, c.Path)
		}
	}
	b, err = os.ReadFile(filepath.Join(filepath.Dir(file), r.Layout))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimRight(line, "\n")
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 3 || !filepath.IsLocal(f[1]) {
			return nil, fmt.Errorf("%s: bad line %q", r.Layout, line)
		}
		if f[0] == "preboot" && r.leftOut(strings.TrimPrefix(f[1], "./")) {
			continue
		}
		r.rules = append(r.rules, rule{f[0], f[1], f[2]})
	}
	return &r, nil
}

// leftOut reports a Preboot file an image makes itself: the cryptexes, SystemVersion.plist and the kernel collections.
func (r *recipe) leftOut(rel string) bool {
	return slices.Contains(r.PrebootExclude, rel) || slices.Contains(strings.Split(rel, "/"), "KernelCollections")
}

// glob matches names by a pattern in which * stands for anything, a slash too.
func glob(pattern string) func(string) bool {
	re := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, `(?s:.*)`) + "$")
	return re.MatchString
}

// paths is a set of files and folders; a folder stands for everything below it.
type paths map[string]bool

func (s paths) has(p string) bool {
	for {
		if s[p] {
			return true
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			return false
		}
		p = p[:i]
	}
}

// link is a name of a file that has another name with its contents, the master.
type link struct{ master, alias string }

func readLinks(text string) []link {
	var out []link
	var master string
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if m, ok := strings.CutPrefix(line, "="); ok {
			master = m
		} else if a, ok := strings.CutPrefix(line, "+"); ok {
			out = append(out, link{master, a})
		}
	}
	return out
}

// needed is what is unpacked of Tahoe's System: ROOTS, the files of the layout, and the master of every alias among them,
// because the archive has the contents only there.
func (r *recipe) needed(roots []string, links []link) paths {
	need := paths{versionFile: true}
	for _, p := range slices.Concat(roots, r.BuildTools, r.ExtensionRoots) {
		need[p] = true
	}
	for _, l := range r.rules {
		if p, ok := strings.CutPrefix(l.from, "tree/"); ok {
			need[p] = true
		}
	}
	for _, l := range links {
		if need.has(l.alias) && !need.has(l.master) {
			need[l.master] = true
		}
	}
	return need
}

const versionFile = "System/Library/CoreServices/SystemVersion.plist"
