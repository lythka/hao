package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// entry is one thing the job does, as a person sees it: a step, or the downloads that are one thing (Python and its packages).
type entry struct {
	name    string
	version string // its source's, when it is named after its source: "27.2.1" behind "Golden Gate"
	steps   []jobs.StepView
}

// entries are STEPS with downloads of one name together, the largest download first, as they are begun; then the others.
func entries(steps []jobs.StepView) []entry {
	var get, rest []entry
	for _, v := range steps {
		if !jobs.IsDownload(v.ID) {
			rest = append(rest, entry{name: v.Name, steps: []jobs.StepView{v}})
		} else if i := slices.IndexFunc(get, func(e entry) bool { return e.name == v.Name }); i >= 0 {
			get[i].steps = append(get[i].steps, v)
		} else {
			get = append(get, entry{name: v.Name, steps: []jobs.StepView{v}})
		}
	}
	slices.SortStableFunc(get, func(a, b entry) int {
		_, x := a.bytes()
		_, y := b.bytes()
		return cmp.Compare(y, x)
	})
	return append(get, rest...)
}

// files are the job's downloads.
func files(b *jobs.Board) []entry {
	return entries(slices.DeleteFunc(b.Steps(""), func(v jobs.StepView) bool { return !jobs.IsDownload(v.ID) }))
}

func (e entry) download() bool { return jobs.IsDownload(e.steps[0].ID) }

// state is the one that matters most of the entry's steps.
func (e entry) state() work.State {
	order := []work.State{work.Failed, work.Stopped, work.Running, work.Paused, work.Waiting, work.Done, work.Kept}
	best := len(order) - 1
	for _, v := range e.steps {
		best = min(best, slices.Index(order, v.State))
	}
	return order[best]
}

// bytes are what is there of the entry and what it has in all; 0 when nothing counts them.
func (e entry) bytes() (done, total int64) {
	for _, v := range e.steps {
		if v.Unit != "" { // it counts libraries or shaders now
			done, total = done+int64(v.Fraction*float64(v.Size)), total+v.Size
			continue
		}
		size := cmp.Or(v.Size, v.Total)
		total += size
		if v.State.OK() || v.Phase == checking {
			done += size
		} else {
			done += min(v.Done, size)
		}
	}
	return done, total
}

// checking is the phase in which a download that has arrived is compared with the release.
const checking = "checking"

// checks reports an entry that has arrived and is compared; its bar is then that of the check.
func (e entry) checks() bool {
	return len(e.steps) == 1 && e.steps[0].State == work.Running && e.steps[0].Phase == checking
}

func (e entry) fraction() float64 {
	if len(e.steps) == 1 && e.steps[0].Unit != "" {
		return e.steps[0].Fraction
	}
	done, total := e.bytes()
	if e.checks() {
		done, total = e.steps[0].Done, e.steps[0].Total
	}
	if total == 0 {
		return 0
	}
	return float64(done) / float64(total)
}

func (e entry) rate() (r float64) {
	for _, v := range e.steps {
		if v.State == work.Running {
			r += v.Rate
		}
	}
	return r
}

// counted reports an entry with a real fraction to show.
func (e entry) counted() bool {
	_, total := e.bytes()
	return total > 0 && (e.download() || counted(e.steps))
}

// failure is why one of its steps failed, or nil.
func (e entry) failure() *work.Stop {
	for _, v := range e.steps {
		if v.State == work.Failed && v.Err != nil {
			return stopOf(v.Err)
		}
	}
	return nil
}

// ids are the entry's downloads that can be steered now: those that have not ended.
func (e entry) ids() (out []work.StepID) {
	for _, v := range e.steps {
		if e.download() && (!v.State.Ended() || v.State == work.Failed) {
			out = append(out, v.ID)
		}
	}
	return out
}

// verb is what the space key does to the entry, or "".
func (e entry) verb() string {
	if len(e.ids()) == 0 {
		return ""
	}
	switch e.state() {
	case work.Failed:
		return "try again"
	case work.Paused:
		return "resume"
	}
	return "pause"
}

// listing is the downloads as a download manager shows them: a row for each that can be steered or explains a wait
// (running, paused, waiting, failed), and the finished ones folded into one row that enter opens.
type listing struct {
	shown, folded []entry
	open          bool
	done          bool // every download is here: the list is one row
}

// ids are the rows the cursor stops at: the heading, the shown downloads, the folded row and, when it is open, what is in it.
func (z listing) ids() []string {
	out := []string{rowHead}
	if !z.done {
		for _, e := range z.shown {
			out = append(out, string(e.steps[0].ID))
		}
		if len(z.folded) > 0 {
			out = append(out, rowFold)
		}
	}
	if z.open {
		for _, e := range z.folded {
			out = append(out, string(e.steps[0].ID))
		}
	}
	return out
}

// The rows of the downloads that are not one download.
const (
	rowHead = "head" // "Downloads": space pauses or resumes all of them
	rowFold = "fold" // the finished ones
)

func (r *run) listing(get []entry) listing {
	z := listing{open: r.opened, done: len(get) > 0}
	for _, e := range get {
		if e.state().OK() {
			z.folded = append(z.folded, e)
		} else {
			z.shown, z.done = append(z.shown, e), false
		}
	}
	return z
}

// byID is the entry whose first step is ID.
func byID(get []entry, id string) (entry, bool) {
	for _, e := range get {
		if string(e.steps[0].ID) == id {
			return e, true
		}
	}
	return entry{}, false
}

// cursor is what the person looks at: a row of the downloads, or a layer of the stack and maybe one of its parts. Until they
// move it, it goes with the work.
type cursor struct {
	moved bool
	layer bool // it is in the stack
	id    string
}

// inStack reports a cursor in the stack: the person's choice, or that every download is here.
func (r *run) inStack(get []entry) bool {
	if r.at.moved {
		return r.at.layer
	}
	for _, e := range get {
		if !e.state().OK() {
			return false
		}
	}
	return true
}

// row is the downloads' row the cursor is on: the one chosen, or the first that matters most.
func (r *run) row(get []entry) string {
	z := r.listing(get)
	ids := z.ids()
	if r.at.moved && !r.at.layer && slices.Contains(ids, r.at.id) {
		return r.at.id
	}
	for _, s := range []work.State{work.Failed, work.Stopped, work.Running, work.Paused, work.Waiting} {
		for _, e := range z.shown {
			if e.state() == s {
				return string(e.steps[0].ID)
			}
		}
	}
	return rowHead
}

// file is the chosen download, and false when the cursor is on the heading or the folded row.
func (r *run) file(get []entry) (entry, bool) { return byID(get, r.row(get)) }

// layer is the chosen brick of KS: the person's, else one that failed, else the one in work, else the top one.
func (r *run) layer(ks []brick) int {
	if r.at.moved && r.at.layer {
		if i := slices.IndexFunc(ks, func(k brick) bool { return string(k.ID) == r.at.id }); i >= 0 {
			return i
		}
	}
	if i := slices.IndexFunc(ks, func(k brick) bool { return k.cond == condFailed }); i >= 0 {
		return i
	}
	return max(0, lit(ks))
}

// toRow and toLayer put the cursor somewhere.
func (r *run) toRow(id string) { r.at, r.part = cursor{true, false, id}, -1 }

func (r *run) toLayer(i int) {
	if ks := r.bricks(); len(ks) > 0 {
		r.at, r.part = cursor{true, true, string(ks[max(0, min(len(ks)-1, i))].ID)}, -1
	}
}

// move moves the cursor by BY rows down the screen: through the downloads, the layers, or the chosen layer's parts.
func (r *run) move(by int) {
	get := files(&r.board)
	if !r.inStack(get) {
		ids := r.listing(get).ids()
		i := slices.Index(ids, r.row(get))
		r.toRow(ids[max(0, min(len(ids)-1, i+by))])
		return
	}
	ks := r.bricks()
	if r.part >= 0 {
		if n := len(r.parts(ks)); n > 0 {
			r.part = max(0, min(n-1, r.part+by))
		}
		return
	}
	r.toLayer(r.layer(ks) + by)
}

// cross moves the cursor to the stack, or back to the downloads. It reports false when it is there already.
func (r *run) cross(stack bool) bool {
	get := files(&r.board)
	if r.inStack(get) == stack || !stack && len(get) == 0 {
		return false
	}
	if stack {
		r.toLayer(r.layer(r.bricks()))
	} else {
		r.toRow(r.row(get))
	}
	return true
}

// downloadRows are the downloads in W cells: the heading with what has arrived and how fast, then each row, a bar under
// the ones that arrive, and the folded ones. AIRY sets them as a list, a blank row between two. The numbers are in the
// same columns in every row. OF says which row each line is (its cursor id, or "").
func downloadRows(l *look, z listing, chosen string, w int, choose, airy bool, spin string, now time.Time) (out, of []string) {
	s, g := l.s, l.s.Glyphs
	var done, total int64
	var rate float64
	for _, e := range append(slices.Clone(z.shown), z.folded...) {
		d, t := e.bytes()
		done, total, rate = done+d, total+t, rate+e.rate()
	}
	focus := func(id string) string {
		if choose && id == chosen {
			return s.Focus.Render(g.Focus) + " "
		}
		return "  "
	}
	if z.done {
		head := focus(rowHead) + s.Success.Render(g.Check) + " " + s.Title.Render("Downloads")
		out, of = []string{spread(head, s.Title.Render(size(total)), w)}, []string{rowHead}
	} else {
		all := ""
		if rate >= 1e3 {
			all = speed(rate)
		}
		how := s.Title.Render(amount(done, total)) + "   " + s.Title.Render(cell(g, all, 9, true)) // the rows' columns
		out, of = []string{spread(focus(rowHead)+s.Title.Render("Downloads"), how, w)}, []string{rowHead}
		gap := func() {
			if airy {
				out, of = append(out, ""), append(of, "")
			}
		}
		if !airy { // the heading is the panel's title: a row under it, as in every panel
			out, of = append(out, ""), append(of, "")
		}
		for _, e := range z.shown {
			id := string(e.steps[0].ID)
			line, bar := e.rows(l, w, focus(id), spin, now)
			gap()
			out, of = append(out, line), append(of, id)
			if bar != "" {
				out, of = append(out, bar), append(of, id)
			}
		}
		if n := len(z.folded); n > 0 {
			var bytes int64
			smaller := true
			for _, e := range z.folded {
				_, t := e.bytes()
				bytes += t
				for _, x := range z.shown {
					_, big := x.bytes()
					smaller = smaller && t <= big
				}
			}
			name := fmt.Sprintf("%d files", n)
			if smaller && len(z.shown) > 0 {
				name = fmt.Sprintf("%d smaller files", n)
			}
			if n == 1 {
				name = z.folded[0].name
			}
			line := focus(rowFold) + s.Success.Render(g.Check) + " " + s.Base.Render(name)
			gap()
			out, of = append(out, spread(line, s.Muted.Render(size(bytes))+strings.Repeat(" ", 12), w)), append(of, rowFold)
		}
	}
	if z.open {
		for _, e := range z.folded {
			id := string(e.steps[0].ID)
			_, t := e.bytes()
			line := "    " + focus(id) + s.Success.Render(g.Check) + " " + s.Base.Render(e.name)
			out, of = append(out, spread(line, s.Muted.Render(size(t))+strings.Repeat(" ", 12), w)), append(of, id)
		}
	}
	return out, of
}

func speed(r float64) string { return size(int64(r)) + "/s" }

// rows are the entry in W cells: its mark and name, its source's version, how much of it is here and how fast it arrives;
// and under it a bar in its source's colour with its percentage, while it arrives.
func (e entry) rows(l *look, w int, focus, spin string, now time.Time) (line, bar string) {
	s, g, st := l.s, l.s.Glyphs, e.state()
	name := s.Base
	if st == work.Waiting {
		name = s.Muted
	}
	head := focus + brickMark(l, brick{Layer: work.Layer{Source: sourceOf(e.steps[0])}, cond: condOf(st), running: e.steps}, spin) + " " + name.Render(e.name)
	if v := e.version; v != "" {
		head += s.Muted.Render("  " + v)
	}
	done, total := e.bytes()
	how, as := "", s.Muted
	switch st {
	case work.Running:
		switch r := e.rate(); {
		case e.checks():
			how = checking
		case !e.counted():
			how = ran(now.Sub(e.steps[0].Start))
		case r >= 1e3:
			how, as = speed(r), s.Title
		}
	case work.Paused:
		how, as = "paused", s.Warning
	case work.Failed:
		how, as = "failed", s.Error
	case work.Stopped:
		how, as = "stopped", s.Warning
	}
	much := s.Muted.Render(size(total))
	if e.counted() && (st == work.Running || st == work.Paused || st == work.Failed) && !e.checks() {
		much = s.Title.Render(amount(done, total))
	}
	right := much + "   " + as.Render(cell(g, how, 9, true))
	line = spread(head, right, w)
	if ansi.StringWidth(line) > w { // the name keeps its place; the speed goes first
		line = spread(head, much, w)
	}
	if e.counted() && (st == work.Running || st == work.Paused || st == work.Failed) {
		bw := w - 4 - 6
		bar = "    " + thin(l, bw, e.fraction(), origin(l, int(sourceOf(e.steps[0])))) + s.Base.Render(cell(g, percent(e.fraction()), 6, true))
	}
	return line, bar
}

// condOf is a download's state as a layer's: the same marks in both lists.
func condOf(st work.State) cond {
	switch st {
	case work.Running:
		return condDownloading
	case work.Paused:
		return condPaused
	case work.Failed:
		return condFailed
	case work.Stopped:
		return condStopped
	case work.Done, work.Kept:
		return condMade
	}
	return condWaiting
}

// sourceOf is where a step's part comes from. Python and ipsw are tools and no part of macOS.
func sourceOf(v jobs.StepView) work.Source {
	if v.Layer == jobs.LayerTools {
		return work.Tools
	}
	return v.Source
}

// publisher is who a download comes from, as its server says it: a trust fact.
func publisher(host string) string {
	switch {
	case host == "":
		return ""
	case strings.HasSuffix(host, "apple.com"):
		return "Apple"
	case host == "github.com" || strings.HasSuffix(host, ".github.com") || strings.HasSuffix(host, "githubusercontent.com"):
		return "GitHub"
	case strings.HasSuffix(host, "pythonhosted.org") || strings.HasSuffix(host, "pypi.org"):
		return "PyPI"
	}
	return host
}

// versioned gives the downloads named after their source that source's version, from the image.
func versioned(get []entry, im *Image) []entry {
	if im == nil {
		return get
	}
	for i, e := range get {
		if src := sourceOf(e.steps[0]); int(src) < len(im.Versions) && e.name == src.String() {
			get[i].version = im.Versions[src]
		}
	}
	return get
}
