package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Release is the part of release.json the installer reads (release/release-cut writes it).
type Release struct {
	Contract     int                       `json:"contract_version"`
	Release      string                    `json:"release"`
	Version      string                    `json:"version"`
	Channel      string                    `json:"channel"`
	Prerelease   bool                      `json:"prerelease"`
	ProvenModels []string                  `json:"proven_models"`
	Assembly     string                    `json:"assembly"`
	GoldenBuild  string                    `json:"golden_build"`
	DonorBuild   string                    `json:"donor_build"`
	OCLP         string                    `json:"oclp"`
	HaoRuntime   string                    `json:"hao_runtime"`
	Downloads    []Download                `json:"downloads"`
	MadeOnMac    []MadeOnMac               `json:"made_on_mac"`
	Recipes      map[string]Ref            `json:"recipes"` // recipe name → digest (contract 3) or revision (2)
	Profiles     map[string]map[string]any `json:"profiles"`
	CacheRebuild *struct {
		SpaceBytes int64 `json:"space_bytes"`
	} `json:"cache_rebuild"`
	Unsigned bool `json:"unsigned"`
	SigFile  bool `json:"-"` // release.json.sig is beside the file (LoadRelease); hao checks it before it reads the release

	// What the release explorer shows.
	HaoPatcher  string          `json:"hao_patcher"`
	State       string          `json:"state"`
	Target      string          `json:"target"`
	Packs       map[string]Pack `json:"packs"`
	Assets      []Asset         `json:"assets"`
	Sources     []Asset         `json:"sources"`
	Archives    []Asset         `json:"hao_runtime_archives"`
	Bundle     *Asset `json:"bundle"`
	InCheckout []struct {
		Row  string `json:"row"`
		Path string `json:"path"`
	} `json:"in_checkout"`
	Harvested []string `json:"harvested"`
	DevOnly     []string        `json:"dev_only_recipes"`
	Unvalidated []string        `json:"unvalidated"`
	Notes       []string        `json:"notes"`
}

// Pack is a group of recipes chosen together, and when it is applied.
type Pack struct {
	Phase   string   `json:"phase"`
	Recipes []string `json:"recipes"`
}

// Asset is a file hao's own release carries (built by hao, or a source archive), pinned by sha256.
type Asset struct {
	Row    string `json:"row"`
	File   string `json:"file"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Commit string `json:"commit"`
	Role   string `json:"role"`   // "bootstrap": fetched by the installer itself
	Bundle string `json:"bundle"` // the release bundle this asset comes out of
	// Completed is what this Mac adds to the asset from Apple's own files; an entry with a producer is made, one without
	// is copied from another part.
	Completed []struct {
		Producer string `json:"producer"`
	} `json:"completed_on_mac"`
}

// Download is one file the release fetches, checked by its sha256.
type Download struct {
	Row    string `json:"row"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Contains is the one file in this package that is read. It may be kept instead of the package; nil: there is none.
	Contains *Contained `json:"contains"`
}

// Contained is a file inside a download, with its own pin.
type Contained struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// MadeOnMac is one row the user's Mac makes from Apple's own files.
type MadeOnMac struct {
	Row      string `json:"row"`
	Producer string `json:"producer"`
	Size     int64  `json:"size"` // the bytes of what is made, for its progress; 0 is not known
}

// LoadRelease reads release.json at PATH.
func LoadRelease(path string) (*Release, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Release
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.Version == "" {
		return nil, fmt.Errorf("%s: names no version: it is not a hao release", path)
	}
	_, err = os.Stat(path + ".sig")
	r.SigFile = err == nil
	return &r, nil
}

// Signed reports a release that carries a signature. The app shows it; hao is what checks it.
func (r *Release) Signed() bool { return r.SigFile && !r.Unsigned }

// ProvidedRows returns the set of input row names supplied by this release
// (downloads, assets, sources, runtime archives, made-on-mac producers, and in-checkout files).
func (r *Release) ProvidedRows() map[string]bool {
	out := map[string]bool{}
	if r == nil {
		return out
	}
	for _, d := range r.Downloads {
		if d.Row != "" {
			out[d.Row] = true
		}
	}
	for _, a := range r.Assets {
		if a.Row != "" {
			out[a.Row] = true
		}
	}
	for _, s := range r.Sources {
		if s.Row != "" {
			out[s.Row] = true
		}
	}
	for _, a := range r.Archives {
		if a.Row != "" {
			out[a.Row] = true
		}
	}
	for _, m := range r.MadeOnMac {
		if m.Row != "" {
			out[m.Row] = true
		}
	}
	for _, c := range r.InCheckout {
		if c.Row != "" {
			out[c.Row] = true
		}
	}
	return out
}

// Made is every row this Mac makes: the parts made whole, and the release's own parts it completes from Apple's files, as
// release/make-on-mac counts them.
func (r *Release) Made() []string {
	var out []string
	for _, m := range r.MadeOnMac {
		out = append(out, m.Row)
	}
	for _, a := range r.Assets {
		for _, c := range a.Completed {
			if c.Producer != "" && !slices.Contains(out, a.Row) {
				out = append(out, a.Row)
			}
		}
	}
	return out
}

// Fixes is how many fixes CHOICE gets (the plan's Fixes row), as builder.recipes_by_pack counts them: one per
// recipe in the set, the release's own or, for a generic image, that profile's.
func (r *Release) Fixes(c Choice) int {
	if c.Kind == "generic" {
		if rs, ok := r.Profiles[c.Model]["recipes"].(map[string]any); ok {
			return len(rs)
		}
	}
	return len(r.Recipes)
}

// GenericProfiles are the release's generic-image profiles, for virtual machines and non-Apple PCs.
func (r *Release) GenericProfiles() []string {
	var out []string
	for name, p := range r.Profiles {
		if t, _ := p["target"].(string); t == "generic" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Data is what hao shows that is not code: Apple's model names, macOS versions and the build-time weights
// (tools/hao/data/names.json, release/build-weights.json). A missing file leaves identifiers shown as they are.
type Data struct {
	Models  map[string]string
	MacOS   map[string]string
	Weights struct {
		Rows    map[string]float64 `json:"rows"`
		Default float64            `json:"default"`
		Kit     float64            `json:"kit"`
		Write   float64            `json:"write"`
	}
	Statement string
	Steps     []BuildStep
	Images    []ImageSizes // measured images, for the stack's sizes (tools/hao/data/image-layers.json)
}

// BuildStep is one part hao makes on this Mac (tools/hao/data/build-steps.json): the rows it makes, its plain name, and
// what it is doing while it runs.
type BuildStep struct {
	Rows  []string `json:"rows"`
	Label string   `json:"label"`
	Doing string   `json:"doing"`
}

// Step is the part that makes any of ROWS; an unnamed one is called by its first row.
func (d Data) Step(rows []string) BuildStep {
	for _, st := range d.Steps {
		for _, r := range st.Rows {
			if slices.Contains(rows, r) {
				return st
			}
		}
	}
	return BuildStep{Rows: rows, Label: strings.ReplaceAll(strings.Join(rows[:min(1, len(rows))], ""), "_", " ")}
}

// Cost is how long making ROWS takes on the reference Mac, in minutes (release/build-weights.json).
func (d Data) Cost(rows []string) (n float64) {
	for _, r := range rows {
		if v, ok := d.Weights.Rows[r]; ok {
			n += v
		} else {
			n += d.Weights.Default
		}
	}
	return n
}

// LoadData reads the data files under TOP, the root of a hao tree.
func LoadData(top string) Data {
	var d Data
	var names struct {
		Models map[string]string `json:"models"`
		MacOS  map[string]string `json:"macos"`
	}
	if b, err := os.ReadFile(filepath.Join(top, "release", "data", "names.json")); err == nil {
		_ = json.Unmarshal(b, &names)
	}
	d.Models, d.MacOS = names.Models, names.MacOS
	if b, err := os.ReadFile(filepath.Join(top, "release", "build-weights.json")); err == nil {
		_ = json.Unmarshal(b, &d.Weights)
	}
	var steps struct {
		Steps []BuildStep `json:"steps"`
	}
	if b, err := os.ReadFile(filepath.Join(top, "release", "data", "build-steps.json")); err == nil {
		_ = json.Unmarshal(b, &steps)
	}
	d.Steps = steps.Steps
	if b, err := os.ReadFile(filepath.Join(top, "release", "data", "security-statement.txt")); err == nil {
		d.Statement = string(b)
	}
	d.Images = readImages(top)
	return d
}

// ModelName is Apple's name for MODEL, or MODEL itself.
func (d Data) ModelName(model string) string {
	if n, ok := d.Models[model]; ok {
		return n
	}
	return model
}

// MacOSName is "macOS 27.2.1 (26B131)".
func (d Data) MacOSName(build string) string {
	if build == "" {
		return "macOS 27"
	}
	v, ok := d.MacOS[build]
	if !ok {
		v = "27"
	}
	return fmt.Sprintf("macOS %s (%s)", v, build)
}

// Minutes is about how long this Mac builds (installer.plan_minutes), or 0 when the weights are missing.
func (d Data) Minutes(r *Release) int {
	if d.Weights.Rows == nil {
		return 0
	}
	total := d.Weights.Kit + d.Weights.Write
	for _, m := range r.MadeOnMac {
		if m.Row == "" {
			continue
		}
		if w, ok := d.Weights.Rows[m.Row]; ok {
			total += w
		} else {
			total += d.Weights.Default
		}
	}
	return int(total + 0.5)
}

// Ref is a recipe's identity in release.json: its digest (contract 3) or, in contract 2 releases such as
// v0.0.1-beta.1, its revision number, read as "r16".
type Ref string

// UnmarshalJSON implements json.Unmarshaler.
func (r *Ref) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*r = Ref(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*r = Ref("r" + n.String())
	return nil
}
