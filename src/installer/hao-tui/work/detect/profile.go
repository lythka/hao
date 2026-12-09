package detect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// Match is a device a rule knows, with the OCLP patch sets the rule gives it.
type Match struct {
	Device, Role, Family string // Device is "vendor:device"
	Patchsets            []string
}

// Unknown is a graphics, Wi-Fi or sound device no rule knows.
type Unknown struct{ Role, Device, Name string }

// Profile is a Mac as hao sees it (the file `hao detect` writes): what it has, the OCLP patch sets that follow, where they
// come from, the packs they select and whether those are proven on the model.
type Profile struct {
	Model, Board, CPU string
	Memory            int64
	Machine           string
	GPU, WiFi, Audio  []Device
	Matched           []Match
	Patchsets         []string
	Source            Source
	Packs             []string
	Proven            map[string]bool // by pack
	ProvenModel       bool
	Notes             []string
	Firmware          string
	Features          []string
	Unknown           []Unknown
	Target            string // the reviewed or composed target; empty: none
	From              string // "model": a model named, no Mac read
	GPUName           string // a named model's graphics, from its target

	// What a named or composed Mac adds to the facts.
	Composed *Composition
	named    bool // from a recorded profile: the file has "gpu_name"
}

// Source is where a profile's patch sets come from.
type Source struct {
	Kind     string // recorded, rules, table
	Recorded string // the recorded OCLP profile's name
	OCLP     string // its OCLP version, or empty
}

type rule struct {
	Role, Class, Vendor, Family string
	Devices, Patchsets          []string
}

func (t *Tree) rules() ([]rule, error) {
	data, err := os.ReadFile(t.path("tools", "hao", "data", "detect-rules.json"))
	if err != nil {
		return nil, err
	}
	var f struct{ Rules []rule }
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, damaged("tools/hao/data/detect-rules.json", err)
	}
	return f.Rules, nil
}

// byRules is what the device rules say: the patch sets in rule order, each device a rule knows, and the graphics, Wi-Fi and
// sound devices none knows.
func byRules(devices []Device, rules []rule) (sets []string, matched []Match, unknown []Device) {
	sets = []string{}
	for _, d := range devices {
		i := slices.IndexFunc(rules, func(r rule) bool {
			return r.Class == d.Class && r.Vendor == d.Vendor && slices.Contains(r.Devices, d.Device)
		})
		switch {
		case i >= 0:
			matched = append(matched, Match{Device: d.Vendor + ":" + d.Device, Role: d.Role, Family: rules[i].Family, Patchsets: rules[i].Patchsets})
			for _, s := range rules[i].Patchsets {
				if !slices.Contains(sets, s) {
					sets = append(sets, s)
				}
			}
		case d.Role == "gpu" || d.Role == "wifi" || d.Role == "audio":
			unknown = append(unknown, d)
		}
	}
	return sets, matched, unknown
}

// Profile is the profile of a Mac that said F: its patch sets from OCLP's recorded profile of the model, else from the
// device rules; the packs they select; and whether each is proven on the model.
func (t *Tree) Profile(f Facts) (*Profile, error) {
	rules, err := t.rules()
	if err != nil {
		return nil, err
	}
	name, rec, err := forModel(t.recorded(), f.Model, nil)
	if err != nil {
		return nil, err
	}
	p := &Profile{Model: f.Model, Board: f.Board, CPU: f.CPU, Memory: f.Memory, Machine: f.Machine, Firmware: f.Firmware,
		Features: append([]string{}, f.Features...), Proven: map[string]bool{}, Notes: []string{}}
	sets, matched, unknown := byRules(f.Devices, rules)
	p.Matched = matched
	if rec != nil {
		p.Patchsets = strs(get(rec, "patchset_order"))
		p.Source = Source{Kind: "recorded", Recorded: name, OCLP: str(get(rec, "oclp_version"))}
	} else {
		p.Patchsets = sets
		p.Source = Source{Kind: "rules"}
		p.Notes = append(p.Notes, noteNoRecorded(f.Model))
	}
	for _, d := range unknown {
		p.Notes = append(p.Notes, noteNoRule(d))
		p.Unknown = append(p.Unknown, Unknown{Role: d.Role, Device: d.Vendor + ":" + d.Device, Name: d.Name})
	}
	intel := f.Machine == "" || f.Machine == "x86_64"
	if !intel {
		p.Notes = append(p.Notes, noteNotIntel(f.Machine))
	}
	chosen, err := t.rec.SelectPacks(p.Patchsets, orNull(f.Board))
	if err != nil {
		return nil, err
	}
	p.Packs = []string{}
	for _, n := range chosen {
		pk, _ := t.pack(n)
		if !intel && truthy(get(get(pk.Def, "detect"), "any_intel")) { // "any Intel" means an Intel Mac
			continue
		}
		p.Packs = append(p.Packs, n)
	}
	var not []string
	for _, n := range p.Packs {
		if p.Proven[n] = t.provenOn(n, f.Model); !p.Proven[n] {
			not = append(not, n)
		}
	}
	if len(not) > 0 {
		p.Notes = append(p.Notes, notePacksNotProven(f.Model, not))
	}
	p.ProvenModel = len(p.Packs) > 0 && len(not) == 0
	for _, d := range f.Devices {
		switch d.Role {
		case "gpu":
			p.GPU = append(p.GPU, d)
		case "wifi":
			p.WiFi = append(p.WiFi, d)
		case "audio":
			p.Audio = append(p.Audio, d)
		}
	}
	return p, nil
}

// ForModel is a profile for MODEL without the Mac: its recorded OCLP profile and its target's board id. Nil when the model
// has no recorded profile or no target: such a Mac is composed.
func (t *Tree) ForModel(model string) (*Profile, error) {
	_, rec, err := forModel(t.recorded(), model, nil)
	if err != nil {
		return nil, err
	}
	name, target, err := forModel(t.targets(), model, nil)
	if err != nil || rec == nil || target == nil {
		return nil, err
	}
	p, err := t.Profile(Facts{Model: model, Board: str(get(target, "board_id")), Machine: "x86_64"})
	if err != nil {
		return nil, err
	}
	p.Target, p.From, p.named = name, "model", true
	if p.GPUName = str(get(target, "gpu")); p.GPUName == "" && truthy(get(target, "generic")) {
		p.GPUName = softwareGraphics
	}
	return p, nil
}

// Named is the profile of a model named alone that has no reviewed target: what composing needs, nothing read.
func Named(model string) *Profile {
	return &Profile{Model: model, Machine: "x86_64", Source: Source{Kind: "table"}, Packs: []string{}, Proven: map[string]bool{},
		Notes: []string{}, Features: []string{}, From: "model"}
}

// JSON is the profile as `hao detect` writes it, key by key.
func (p *Profile) JSON() pyjson.Object {
	devices := func(l []Device) []any {
		out := []any{}
		for _, d := range l {
			out = append(out, obj("vendor", d.Vendor, "device", d.Device, "class", d.Class, "role", orNull(d.Role), "name", orNull(d.Name)))
		}
		return out
	}
	matched := []any{}
	for _, m := range p.Matched {
		matched = append(matched, obj("device", m.Device, "role", orNull(m.Role), "family", m.Family, "patchsets", anys(m.Patchsets)))
	}
	proven := pyjson.Object{}
	for _, n := range p.Packs {
		proven = append(proven, pyjson.Member{Key: n, Value: p.Proven[n]})
	}
	unknown := []any{}
	for _, u := range p.Unknown {
		unknown = append(unknown, obj("role", u.Role, "device", u.Device, "name", orNull(u.Name)))
	}
	var memory any
	if p.Memory > 0 {
		memory = p.Memory
	}
	out := obj("format", 1, "model", p.Model, "board_id", orNull(p.Board), "cpu", orNull(p.CPU), "memory_bytes", memory,
		"machine", p.Machine, "gpu", devices(p.GPU), "wifi", devices(p.WiFi), "audio", devices(p.Audio), "matched", matched,
		"oclp_patchsets", anys(p.Patchsets), "patchsets_source", sourceWords(p.Source), "packs", anys(p.Packs),
		"proven", proven, "proven_model", p.ProvenModel, "notes", anys(p.Notes), "firmware_vendor", orNull(p.Firmware),
		"cpu_features", anys(p.Features), "unknown", unknown, "target", orNull(p.Target))
	if p.From != "" {
		out.Set("from", p.From)
	}
	if p.named {
		out.Set("gpu_name", orNull(p.GPUName))
	}
	return out
}

// File is the profile's file: `hao detect --out`.
func (p *Profile) File() []byte {
	data, _ := pyjson.Dumps(p.JSON(), false)
	return data
}

// recordedFile is where a composed target's or a reviewed one's OCLP profile is.
func (t *Tree) recordedFile(name string) string { return filepath.Join(t.recorded(), name+".json") }
