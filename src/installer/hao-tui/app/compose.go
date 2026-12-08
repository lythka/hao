package app

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Composition is what the image will contain: a Mac from OCLP's model table and a choice of packs, held to the
// rules the build keeps (DESIGN.md, Image). Home, the Image screen and the installer's plan all read this one.
type Composition struct {
	Cat    *engine.Catalog
	Models []engine.Model
	Model  engine.Model
	On     map[string]bool
	Saved  string // the profile file last written for this choice; "" after a change
	top    string
}

// NewComposition starts at MODEL (or the first proven model) with the packs its hardware detects.
func NewComposition(top string, r *engine.Release, model string) *Composition {
	k := &Composition{Cat: engine.LoadCatalog(top, r), Models: engine.LoadModels(top), On: map[string]bool{}, top: top}
	if model == "" && r != nil && len(r.ProvenModels) > 0 {
		model = r.ProvenModels[0]
	}
	k.SetModel(model)
	return k
}

// SetModel picks the Mac by identifier and resets the packs to what it detects.
func (k *Composition) SetModel(id string) {
	for _, m := range k.Models {
		if m.ID == id {
			k.Model = m
			k.Reset()
			return
		}
	}
	switch {
	case id != "": // a Mac OCLP's table does not have (or no table): its identifier alone, software graphics
		k.Model = engine.Model{ID: id}
	case len(k.Models) > 0 && k.Model.ID == "":
		k.Model = k.Models[0]
	}
	k.Reset()
}

// Mac is the composer's Mac for detection.
func (k *Composition) Mac() engine.Mac {
	m := engine.Mac{Model: k.Model.ID, BoardID: k.Model.BoardID, Patchsets: k.Model.Patchsets}
	if len(k.Model.StockGPUs) > 0 {
		m.GPUName = k.Model.StockGPUs[0]
	}
	return m
}

// Reset turns on exactly the packs the Mac's hardware detects; a Mac with no model pack of its own gets generic.
func (k *Composition) Reset() {
	k.On = map[string]bool{}
	mac := k.Mac()
	model := false
	for _, p := range k.Cat.Packs {
		if p.Detected(mac) && p.Available() {
			k.On[p.Name] = true
			model = model || p.Kind == "model"
		}
	}
	if !model {
		if g := k.Cat.ByID["generic"]; g != nil && g.Available() {
			k.On["generic"] = true
		}
	}
	k.Saved = ""
}

// Lock says why a pack cannot be changed for this Mac, or "".
func (k *Composition) Lock(p *engine.PackInfo) string {
	mac := k.Mac()
	switch {
	case p.Name == "base":
		return "every image needs it"
	case p.Phase == "recovery" || strings.HasPrefix(p.Name, "recovery"):
		return "part of the USB installer, not the image"
	case p.Layer == "dev":
		return "bench images only: a release refuses it"
	case !p.Available():
		return "not in this release"
	case p.Layer == "platform" && p.Kind != "model" && !p.OptIn && !p.Detected(mac):
		return "this Mac does not have that hardware"
	case p.Kind == "model" && !p.OptIn && !p.Detected(mac) && p.Name != "generic":
		return "the model files of another Mac"
	case p.Kind != "model" && k.On[p.Name]:
		// hao builds the release's whole set for a Mac (builder.composed takes the packs from the Mac again), so a
		// pack switched off here would be built anyway
		return "this release builds it into every image for this Mac"
	case p.Kind != "model":
		return "this release does not build it into an image for this Mac"
	}
	return ""
}

// Toggle switches a pack; a model pack is a choice of one. It returns why it could not, or "".
func (k *Composition) Toggle(name string) string {
	p := k.Cat.ByID[name]
	if p == nil {
		return "no such pack"
	}
	if why := k.Lock(p); why != "" {
		return why
	}
	if p.Kind == "model" {
		if k.On[name] {
			return "an image needs one model pack: choose another to replace it"
		}
		for _, q := range k.Cat.Packs {
			if q.Kind == "model" {
				delete(k.On, q.Name)
			}
		}
		k.On[name] = true
		k.Saved = ""
		return ""
	}
	if k.On[name] {
		delete(k.On, name)
	} else {
		k.On[name] = true
	}
	k.Saved = ""
	return ""
}

// Chosen is the packs that are on, in catalog order.
func (k *Composition) Chosen() []string {
	var out []string
	for _, p := range k.Cat.Packs {
		if k.On[p.Name] {
			out = append(out, p.Name)
		}
	}
	return out
}

// Installs reports whether a recipe of a chosen pack goes into the image: it is in the release's set (the set the
// release's profile builds, recipes by digest), or it belongs to a pack chosen by name that this release carries.
// Variants and optional recipes outside the set are alternatives the release does not build.
func (k *Composition) Installs(p *engine.PackInfo, r *engine.RecipeInfo) bool {
	if r.Digest != "" {
		return true
	}
	return p.OptIn && r.InRelease && r.Variant == "" && r.Optional == ""
}

// Stats is the image as chosen: recipes, files and files by origin, over the recipes it installs; and how many
// chosen packs are not proven on this Mac.
func (k *Composition) Stats() (recipes, files int, origins [5]int, unproven int) {
	for _, n := range k.Chosen() {
		p := k.Cat.ByID[n]
		for _, r := range p.Recipes {
			if !k.Installs(p, r) {
				continue
			}
			recipes++
			files += r.Files
			for i, x := range r.Origins {
				origins[i] += x
			}
		}
		if !p.Proven(k.Model.ID) {
			unproven++
		}
	}
	return
}

// Coverage is what the chosen packs do for the Mac's hardware items.
func (k *Composition) Coverage() (kept, deferred []engine.Hardware) {
	return k.Cat.Coverage(k.Model, k.Chosen())
}

// Without says what the Mac does without a deferred hardware item.
func Without(h engine.Hardware) string {
	n := strings.ToLower(h.Name)
	switch {
	case strings.HasPrefix(n, "graphics"):
		return "software graphics, no acceleration"
	case strings.Contains(n, "wireless") || strings.Contains(n, "wifi") || strings.HasPrefix(n, "networking"):
		return "no Wi-Fi: Ethernet only"
	case strings.Contains(n, "audio"):
		return "no sound"
	}
	return "left out"
}

// ProfilePath is where the composer saves the profile for this Mac.
func (k *Composition) ProfilePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "hao-"+k.Model.ID+".json")
	}
	return filepath.Join(dir, "hao", "profiles", strings.ReplaceAll(k.Model.ID, ",", "-")+".json")
}

// Save writes the choice as a hao detect profile (format 1) and remembers where.
func (k *Composition) Save() (string, error) {
	path := k.ProfilePath()
	_, deferred := k.Coverage()
	var notes []string
	for _, h := range deferred {
		notes = append(notes, h.Name+": "+Without(h))
	}
	target := ""
	if k.On["generic"] {
		target = "generic"
	}
	if err := engine.WriteProfile(path, k.Mac(), target, k.Chosen(), k.Cat, notes); err != nil {
		return "", err
	}
	k.Saved = path
	return path, nil
}
