package tui

import (
	"cmp"
	"slices"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

// Image is the image an installer carries, as the stack draws it on every step: its layers, their words and measured
// sizes when somebody measured them (tools/hao/data/image-layers.json), the layers the Mac makes itself while it installs,
// and the sources' versions.
type Image struct {
	Model    string            // "MacBookPro9,2"; the heading names it whole
	Mac      string            // "MacBook Pro (13-inch, Mid 2012)", when there are no words for the Mac
	Layers   []work.Layer      // the plan's: the drive, the tools and the image's layers, bottom first
	Words    engine.ImageSizes // no layers: nobody measured this model, and the stack is drawn in order only
	Later    []work.LayerID    // made by hao install on the Mac it is for (work.MadeOnTarget)
	Versions [4]string         // each source's, where it has one a person knows: "27.2.1", "26.7.3"
	Drive    engine.Drive      // the drive it goes on, once one is chosen
}

// sourceKey is a source's key in the words: gg, ta, oc, ha.
var sourceKey = [...]string{work.GoldenGate: "gg", work.Tahoe: "ta", work.OCLP: "oc", work.Hao: "ha", work.Tools: ""}

// sized reports an image whose every layer was measured: only then is it drawn to scale.
func (im *Image) sized() bool {
	if im == nil || len(im.Words.Layers) == 0 {
		return false
	}
	for _, l := range im.Layers {
		if w, ok := im.Words.Layer(string(l.ID)); imageLayer(l) && (!ok || w.MB == 0) {
			return false
		}
	}
	return true
}

// words are what the graphic says about the layer ID, when it says anything.
func (im *Image) words(id work.LayerID) (engine.LayerSize, bool) {
	if im == nil {
		return engine.LayerSize{}, false
	}
	return im.Words.Layer(string(id))
}

// short is the layer's name in the stack: "Programs, apps and data".
func (im *Image) short(l work.Layer) string {
	w, _ := im.words(l.ID)
	return cmp.Or(w.Short, l.Name)
}

// title is the layer's whole name, over what is said about it: "macOS 27's programs and apps".
func (im *Image) title(l work.Layer) string {
	w, _ := im.words(l.ID)
	return cmp.Or(w.Name, l.Name)
}

// mac is the Mac under the image: its words, or its name.
func (im *Image) mac() (name, line string) {
	if w, ok := im.words("hw"); ok {
		return w.Name, w.Line
	}
	if im == nil {
		return "", ""
	}
	return cmp.Or(im.Mac, im.Model), ""
}

// sealed reports a layer on the System volume, which the snapshot makes read-only.
func (im *Image) sealed(id work.LayerID) bool {
	return im != nil && slices.Contains(im.Words.Sealed, string(id))
}

// imageLayer reports a layer of macOS: not the drive under it and not the tools beside it.
func imageLayer(l work.Layer) bool { return l.Source != work.Tools }

// cond is how far a layer of the image is. Its mark, its word and its fill always say the same.
type cond uint8

const (
	condWaiting cond = iota
	condDownloading
	condHere // its files are here, and it is not made yet
	condMaking
	condMade
	condPaused
	condFailed
	condStopped
	condLater   // the Mac it is for makes it while it installs
	condPlanned // before the job: the layer as it will be
)

// word is the state in the stack's words.
func (c cond) word() string {
	return [...]string{"waiting", "downloading", "files here", "making", "made", "paused", "failed", "stopped", "made on the MacBook Pro", ""}[c]
}

// brick is one layer of the image now: how far its tones reach, its state and its steps.
type brick struct {
	work.Layer
	mb      int64 // what it holds on the installed Mac; 0: not measured
	cond    cond
	files   float64 // how much of what it is made from is here, 0 to 1
	made    float64 // how much of it is made, 0 to 1, never more than files
	steps   []jobs.StepView
	running []jobs.StepView
}

// bricks are the image's layers now, top first, as the board tells them. A nil board is the image before anything
// happens: every layer as it will be.
func bricks(im *Image, b *jobs.Board) []brick {
	if im == nil {
		return nil
	}
	var out []brick
	for _, l := range slices.Backward(im.Layers) {
		if !imageLayer(l) {
			continue
		}
		k := brick{Layer: l}
		if w, ok := im.words(l.ID); ok {
			k.mb = w.MB
		}
		later := slices.Contains(im.Later, l.ID)
		if b == nil {
			k.cond, k.files, k.made = condPlanned, 1, 1
			out = append(out, k)
			continue
		}
		var feeds []jobs.StepView
		for _, v := range b.Steps(l.ID) {
			if !jobs.IsDownload(v.ID) {
				k.steps = append(k.steps, v)
			}
		}
		for _, id := range jobs.Feeds(b.Plan, l.ID) {
			feeds = append(feeds, b.Step(id))
		}
		k.measure(feeds, later)
		out = append(out, k)
	}
	return out
}

// measure works out the brick's tones and state from what it is made from and its own steps.
func (k *brick) measure(feeds []jobs.StepView, later bool) {
	var have, all int64
	seen := map[work.State]bool{}
	for _, v := range feeds {
		d, t := entry{steps: []jobs.StepView{v}}.bytes()
		have, all = have+d, all+t
		seen[v.State] = true
	}
	k.files = 1
	if all > 0 {
		k.files = float64(have) / float64(all)
	}
	making := false
	for _, v := range k.steps {
		seen[v.State] = true
		if v.State == work.Running {
			making = true
			k.running = append(k.running, v)
		}
	}
	switch {
	case len(k.steps) > 0:
		k.made = weighed(k.steps)
	case !later && k.files == 1:
		k.made = 1 // nothing is made of it here: its files are it
	}
	k.made = min(k.made, k.files)
	switch {
	case seen[work.Failed]:
		k.cond = condFailed
	case seen[work.Stopped]:
		k.cond = condStopped
	case making:
		k.cond = condMaking
	case seen[work.Running]:
		k.cond = condDownloading
	case seen[work.Paused]:
		k.cond = condPaused
	case later:
		k.cond = condLater
	case k.made == 1:
		k.cond = condMade
	case k.files == 1:
		k.cond = condHere // what is made of it so far is solid
	case k.files > 0:
		k.cond = condDownloading
	default:
		k.cond = condWaiting
	}
}

// weighed is how much of STEPS is done, by their weights, as work.Board fills a layer.
func weighed(steps []jobs.StepView) float64 {
	var have, all float64
	for _, s := range steps {
		w := max(s.Weight, 0.01)
		all += w
		have += w * s.Fraction
	}
	if all == 0 {
		return 0
	}
	return have / all
}

// since is how long the brick's running step has run, by NOW.
func (k brick) since(now time.Time) time.Duration {
	if len(k.running) == 0 {
		return 0
	}
	return now.Sub(k.running[0].Start)
}

func counted(steps []jobs.StepView) bool {
	for _, s := range steps {
		if s.Counted() {
			return true
		}
	}
	return false
}

// lit is the brick being made, the lowest first, as the image is laid; -1 for none. Files that arrive light no layer: they
// fill every layer they become.
func lit(ks []brick) int {
	for i := len(ks) - 1; i >= 0; i-- {
		if ks[i].cond == condMaking {
			return i
		}
	}
	return -1
}

// plateState is what is done to the drive now: its mark's state and its words.
func plateState(b *jobs.Board) (work.State, string) {
	steps := b.Steps(jobs.LayerDrive)
	if len(steps) == 0 {
		return work.Waiting, ""
	}
	for _, v := range steps {
		switch v.State {
		case work.Failed:
			return work.Failed, "failed"
		case work.Stopped:
			return work.Stopped, "stopped"
		case work.Running:
			return work.Running, v.Doing
		}
	}
	switch last := steps[len(steps)-1]; {
	case last.State.OK():
		return work.Done, "written and checked"
	case steps[0].State.OK():
		return work.Done, "erased"
	}
	return work.Waiting, "to be erased"
}
