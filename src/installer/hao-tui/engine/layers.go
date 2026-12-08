package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// ImageSizes is one finished image as the install page's layer graphic and the app's stack tell it
// (tools/hao/data/image-layers.json): every layer's words and measured size, the sources' totals and how the image is laid
// down. A model without one is drawn in the order its layers are made, never with sizes made up.
type ImageSizes struct {
	Model    string        `json:"model"`
	Build    string        `json:"build"`
	Measured string        `json:"measured"` // where the figures come from
	ToScale  []string      `json:"to_scale"` // what the by-size view says: a title and a sentence
	Sources  []SourceWords `json:"sources"`
	Layers   []LayerSize   `json:"layers"`
	Band     string        `json:"band"`        // the small layers that share a row by size: "Graphics, kernel and OpenCore"
	Sealed   []string      `json:"sealed"`      // the layers on the System volume, which the snapshot makes read-only
	Runs     RunsWords     `json:"runs"`        // how hao-runtime runs code, by part
	Steps    []BuildWords  `json:"build_steps"` // how the image is laid down on the Mac it is for
}

// SourceWords is one source of the image: its name, how the graphic says where a layer is from, its share of the image
// and what that share holds. The Mac itself is a source with only "from".
type SourceWords struct {
	Source string `json:"source"` // gg, ta, oc, ha, hw
	Name   string `json:"name"`
	From   string `json:"from"`
	MB     int64  `json:"mb"`
	Holds  string `json:"holds"`
}

// LayerSize is one layer of a measured image, in the graphic's words.
type LayerSize struct {
	Layer  string      `json:"layer"`  // the app's layer ID (work/installer_plan.go): "apps", "xnu"; "hw" is the Mac
	Source string      `json:"source"` // gg, ta, oc, ha, hw
	Name   string      `json:"name"`   // "macOS 27's programs and apps"
	Short  string      `json:"short"`  // "Programs, apps and data": its name in the stack
	Line   string      `json:"line"`
	MB     int64       `json:"mb"` // what its files use on the installed Mac; 0 for the Mac
	About  string      `json:"about"`
	Facts  [][2]string `json:"facts"`
	Parts  []PartWords `json:"parts"`
	More   []MoreWords `json:"more"`
}

// PartWords is a part of a layer: the graphic's chip.
type PartWords struct {
	Source string `json:"source"`
	Title  string `json:"title"`
	Note   string `json:"note"`
	Key    string `json:"key"` // aot, jit, int, br for the runtime's ways of running code
}

// MoreWords is a further group about a layer: a note, rows of a term and its sentence, or tags (Kind "tags no": what is
// not covered).
type MoreWords struct {
	Kind    string      `json:"kind"`
	Heading string      `json:"heading"`
	Text    string      `json:"text"`
	Rows    [][2]string `json:"rows"`
	Tags    []string    `json:"tags"`
}

// RunsWords say what the runtime does with a program's code in each of its ways.
type RunsWords struct {
	AOT    string `json:"aot"`
	JIT    string `json:"jit"`
	Int    string `json:"int"`
	Bridge string `json:"br"`
}

// BuildWords is one step of laying the image down: the layer it is on, its title, its sentence, "Layer 7 of 10", the
// layers it adds, the parts it lights, and whether the System is sealed from here.
type BuildWords struct {
	Layer string   `json:"layer"`
	Title string   `json:"title"`
	Text  string   `json:"text"`
	Tag   string   `json:"tag"`
	Adds  []string `json:"adds"`
	Parts []string `json:"parts"`
	Seal  bool     `json:"seal"`
}

// Bytes is the layer's size in bytes.
func (l LayerSize) Bytes() int64 { return l.MB * 1_000_000 }

// Bytes is the whole image's size.
func (s ImageSizes) Bytes() (n int64) {
	for _, l := range s.Layers {
		n += l.Bytes()
	}
	return n
}

// Layer is the measured layer ID, and whether there is one.
func (s ImageSizes) Layer(id string) (LayerSize, bool) {
	for _, l := range s.Layers {
		if l.Layer == id {
			return l, true
		}
	}
	return LayerSize{}, false
}

// Source is the words of the source KEY (gg, ta, oc, ha, hw).
func (s ImageSizes) Source(key string) (SourceWords, bool) {
	for _, x := range s.Sources {
		if x.Source == key {
			return x, true
		}
	}
	return SourceWords{}, false
}

// Sizes is MODEL's image of macOS 27 BUILD, and false when nobody has measured it.
func (d Data) Sizes(model, build string) (ImageSizes, bool) {
	for _, s := range d.Images {
		if s.Model == model && s.Build == build && len(s.Layers) > 0 {
			return s, true
		}
	}
	return ImageSizes{}, false
}

// readImages reads tools/hao/data/image-layers.json under TOP. A missing or damaged file is no measurements.
func readImages(top string) []ImageSizes {
	var f struct {
		Images []ImageSizes `json:"images"`
	}
	if b, err := os.ReadFile(filepath.Join(top, "tools", "hao", "data", "image-layers.json")); err == nil {
		if json.Unmarshal(b, &f) != nil {
			return nil
		}
	}
	return f.Images
}
