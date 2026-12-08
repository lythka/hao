package tui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The explanation panel says what the chosen thing is: what it is in a sentence or two, where it is from, its parts and
// what more there is to know, in the words of image-layers.json; for a download, what it becomes. Its blocks are added
// while they fit; enter shows all of it.

// blocks are the explanation in groups that are shown whole or not at all.
type blocks [][]string

// fit is as many whole blocks as fit in H rows, a blank row between them, and whether some were left out.
func (b blocks) fit(h int) (out []string, cut bool) {
	for i, blk := range b {
		if len(blk) == 0 {
			continue
		}
		need := len(blk)
		if len(out) > 0 {
			need++
		}
		if len(out)+need > h {
			return out, i < len(b)
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, blk...)
	}
	return out, false
}

// richest is the one of VS, each a way to say the same with less, that fills most of H rows; the first of equals.
func richest(h int, vs ...blocks) []string {
	var best []string
	for _, v := range vs {
		if out, _ := v.fit(h); len(out) > len(best) {
			best = out
		}
	}
	return best
}

// all is every block.
func (b blocks) all() []string {
	out, _ := b.fit(1 << 20)
	return out
}

// para is TEXT in ST, as wide as a paragraph is set, with no word left alone on its last line.
func para(text string, w int, st lipgloss.Style) (out []string) {
	for _, t := range even(text, min(w, prose)) {
		out = append(out, st.Render(t))
	}
	return out
}

// even wraps TEXT in W cells so that its last line is not one word on its own: a narrower measure takes a word down with it.
func even(text string, w int) []string {
	lines := wrap(text, w)
	for n := w - 1; n >= w*3/4 && len(lines) > 1 && !strings.Contains(strings.TrimSpace(lines[len(lines)-1]), " "); n-- {
		if try := wrap(text, n); len(try) == len(lines) {
			lines = try
		}
	}
	return lines
}

// facts are labels and values in two columns, the values bright and wrapped under themselves.
func facts(s style.Styles, rows [][2]string, w int) []string {
	lw := 0
	for _, r := range rows {
		lw = max(lw, ansi.StringWidth(r[0]))
	}
	lw += 3
	var out []string
	for _, r := range rows {
		for i, t := range even(r[1], max(10, w-lw)) {
			label := ""
			if i == 0 {
				label = r[0]
			}
			out = append(out, s.Muted.Render(cell(s.Glyphs, label, lw, false))+s.Title.Render(t))
		}
	}
	return out
}

// headline is a panel's first row: its title, quiet words after it, and META at the right.
func headline(s style.Styles, title, after, meta string, w int) string {
	left := s.Title.Render(title)
	if after != "" {
		left += s.Muted.Render("  " + after)
	}
	return spread(left, meta, w)
}

// layerSay is what the panel says about brick K of IM in W cells: its name and state, its sentence, its steps in this job,
// where it is from with its facts, its parts with PART chosen, the runtime's strip, and the rest.
func layerSay(l *look, im *Image, k brick, part int, picture bool, strip stripLook, w int, spin string, now time.Time) (head string, b blocks) {
	s := l.s
	words, ok := im.words(k.ID)
	meta := ink(l, origin(l, int(k.Source))).Render(s.Glyphs.Swatch) + s.Muted.Render(" "+k.Source.String())
	if !picture {
		meta = brickMark(l, k, spin) + " " + k.styledWord(l, now)
	}
	head = headline(s, im.title(k.Layer), "", meta, w)
	b = append(b, para(sentence(cmp.Or(words.About, k.About)), w, s.Base))
	if !picture && len(k.steps) > 0 {
		b = append(b, phaseRows(l, k.steps, w, spin, now))
	}
	if ok {
		var rows [][2]string
		if src, ok := im.Words.Source(words.Source); ok && src.From != "" {
			rows = append(rows, [2]string{"From", src.From})
		}
		rows = append(rows, words.Facts...)
		b = append(b, facts(s, rows, w))
		if len(words.Parts) > 0 {
			b = append(b, partRows(l, words.Parts, part, w))
		}
		if part >= 0 && part < len(words.Parts) {
			if mode := words.Parts[part].Key; strings.Contains(" aot jit int br ", " "+mode+" ") {
				b = append(b, strip.rows(l, mode, runsWord(im, mode), w))
			}
		}
		for _, m := range words.More {
			b = append(b, moreRows(s, m, w))
		}
	}
	if slices.Contains(im.Later, k.ID) {
		b = append(b, para("Made on the MacBook Pro by hao install, before the first start.", w, s.Muted))
	}
	return head, b
}

// runsWord is the runtime's words for its way MODE.
func runsWord(im *Image, mode string) string {
	r := im.Words.Runs
	return map[string]string{"aot": r.AOT, "jit": r.JIT, "int": r.Int, "br": r.Bridge}[mode]
}

// partRows are a layer's parts: each title in its source's colour and its note, the chosen one marked.
func partRows(l *look, parts []engine.PartWords, chosen, w int) []string {
	s := l.s
	var out []string
	tw := 0
	for _, p := range parts {
		tw = max(tw, ansi.StringWidth(p.Title))
	}
	tw = min(tw+3, w/2)
	for i, p := range parts {
		mark := "  "
		title := s.Base.Bold(true)
		if i == chosen {
			mark, title = s.Focus.Render(s.Glyphs.Focus)+" ", s.Title
		}
		sw := ink(l, sourceColour(l, p.Source)).Render(s.Glyphs.Swatch) + " "
		for j, t := range even(p.Note, max(10, w-4-tw)) {
			left := strings.Repeat(" ", 4+tw)
			if j == 0 {
				left = mark + sw + title.Render(cell(s.Glyphs, p.Title, tw, false))
			}
			out = append(out, left+s.Muted.Render(t))
		}
	}
	return out
}

// moreRows is one further group: a note, rows of a term and its sentence, or tags.
func moreRows(s style.Styles, m engine.MoreWords, w int) []string {
	var out []string
	if m.Heading != "" {
		out = append(out, s.Muted.Bold(true).Render(m.Heading))
	}
	switch m.Kind {
	case "note":
		out = append(out, para(m.Text, w, s.Base)...)
	case "rows":
		for _, r := range m.Rows {
			out = append(out, s.Title.Render(r[0]))
			out = append(out, para(r[1], w, s.Base)...)
		}
	default: // tags, and "tags no": what is not covered, quieter
		ink := s.Base
		if m.Kind == "tags no" {
			ink = s.Muted
		}
		out = append(out, para(strings.Join(m.Tags, "  ·  "), w, ink)...)
	}
	return out
}

// phaseRows are a layer's steps in this job: each with its mark, its name and its time or how much of it is done, and a
// bar under the one that counts its bytes.
func phaseRows(l *look, steps []work.StepView, w int, spin string, now time.Time) []string {
	s, g := l.s, l.s.Glyphs
	var out []string
	for _, v := range steps {
		k := brick{Layer: work.Layer{Source: v.Source}, cond: condOf(v.State), running: []work.StepView{v}}
		if v.State == work.Running {
			k.cond = condMaking
		}
		name := s.Base
		if v.State == work.Waiting {
			name = s.Muted
		}
		right := ""
		switch {
		case v.State == work.Running && v.Counted():
			right = s.Title.Render(amount(v.Done, v.Total))
		case v.State == work.Running:
			right = s.Title.Render(ran(now.Sub(v.Start)))
		case v.State.OK() && !v.End.IsZero():
			right = s.Muted.Render(ran(v.End.Sub(v.Start)))
		case v.State == work.Failed:
			right = s.Error.Render("failed")
		}
		out = append(out, spread(brickMark(l, k, spin)+" "+name.Render(v.Name), right, w))
		if v.State == work.Running && v.Counted() {
			out = append(out, "  "+thin(l, w-8, v.Fraction, origin(l, int(v.Source)))+s.Base.Render(cell(g, percent(v.Fraction), 6, true)))
		}
	}
	return out
}

// stripLook is how far the runtime's strip has run, and whether it moves.
type stripLook struct {
	frames int
	motion bool
}

// rows are the runtime's strip for its way MODE: sixteen blocks of a program between ARM64 and x86_64, all translated
// ahead (aot), filling one after another as it runs (jit), one instruction at a time (int), or a call crossing from the
// ARM side to the Intel side (br). Without motion it stands still where the page's does.
func (x stripLook) rows(l *look, mode, label string, w int) []string {
	s := l.s
	const n = 16
	each, gap := 2, 1
	if 6+1+n*(each+gap)+6 > w {
		each, gap = 1, 1
	}
	if 6+1+n*(each+gap)+6 > w {
		gap = 0
	}
	gg := s.Tones(origin(l, int(work.GoldenGate)))
	hao := origin(l, int(work.Hao))
	empty, filled, lit, intel := gg.Pale, hao, s.Tokens.Text, gg.Solid
	f := float64(x.frames)
	state := func(i int) string { // the colour of block I now
		switch mode {
		case "aot":
			return filled
		case "jit":
			if !x.motion {
				return filled
			}
			p := frac((f - 4.8*float64(i)) / 102)
			if p >= 0.09 && p <= 0.86 {
				return filled
			}
		case "int":
			if x.motion && frac((f-5.1*float64(i))/81.6) <= 0.05 {
				return lit
			}
		case "br":
			if i >= n/2 {
				return intel
			}
		}
		return empty
	}
	glyphs := map[string]string{filled: s.Glyphs.Fill, lit: "▓", intel: "▒", empty: s.Glyphs.Empty}
	marker := -1
	if mode == "br" && x.motion {
		t := frac(f / 90) // 1.5 s each way
		if t > 0.5 {
			t = 1 - t
		}
		t *= 2
		t = t * t * (3 - 2*t) // ease in and out
		marker = int((0.28 + (0.67-0.28)*t) * n)
	}
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteString(strings.Repeat(" ", gap))
		}
		c, glyph := state(i), strings.Repeat("█", each)
		if s.NoColor {
			glyph = strings.Repeat(glyphs[c], each)
		}
		if i == marker {
			c, glyph = hao, strings.Repeat("┃", each)
		}
		b.WriteString(ink(l, c).Render(glyph))
	}
	arm, intelW := s.Muted.Render("ARM64 "), s.Muted.Render(" x86_64")
	return []string{arm + b.String() + intelW, strings.Repeat(" ", 6) + s.Muted.Render(label)}
}

// frac is the part of X after its whole number.
func frac(x float64) float64 { return x - math.Floor(x) }

// fileSay is what the panel says about the download E of PLAN in W cells: what it is, who it comes from, and what it
// becomes; what waits behind it in this job, which are the steps that make those layers (KS are the layers now); with
// DETAILS its file and its server; when it failed, why.
func fileSay(l *look, p work.Plan, im *Image, ks []brick, e entry, details bool, w int, spin string, now time.Time) (head string, b blocks) {
	s := l.s
	v := e.steps[0]
	meta := ""
	if who := publisher(v.From); who != "" {
		meta = s.Muted.Render("from ") + s.Base.Render(who)
		if src := sourceOf(v); src != work.Tools {
			meta = ink(l, origin(l, int(src))).Render(s.Glyphs.Swatch) + " " + meta
		}
	}
	head = headline(s, e.name, e.version, meta, w)
	b = append(b, para(v.About, w, s.Base))
	if f := e.failure(); f != nil {
		blk := para(s.Glyphs.Cross+" "+sentence(cmp.Or(f.Why, f.What))+".", w, s.Error)
		if f.Left != "" {
			blk = append(blk, para(sentence(f.Left)+".", w, s.Base)...)
		}
		b = append(b, blk)
	}
	var rows [][2]string
	becomes := p.Becomes(v.ID)
	var lines []string
	for _, ly := range slices.Backward(p.Layers) { // top first, as the stack has them
		if !slices.Contains(becomes, ly.ID) {
			continue
		}
		words, _ := im.words(ly.ID)
		lines = append(lines, ink(l, origin(l, int(ly.Source))).Render(s.Glyphs.Swatch)+" "+s.Title.Render(im.short(ly)))
		if line := cmp.Or(words.Line, ly.About); line != "" {
			for _, t := range even(line, w-2) {
				lines = append(lines, "  "+s.Muted.Render(t))
			}
		}
	}
	if len(lines) > 0 {
		b = append(b, append([]string{s.Muted.Render("Becomes")}, lines...))
	}
	if after := madeFrom(p, ks, becomes); len(after) > 0 {
		b = append(b, append([]string{s.Muted.Render("Then, in this job")}, phaseRows(l, after, w, spin, now)...))
	}
	if sourceOf(v) == work.Tools {
		rows = append(rows, [2]string{"Becomes", "nothing on the Mac: a tool for this one"})
	}
	if details {
		file := v.File
		if n := len(e.steps); n > 1 {
			file = fmt.Sprintf("%d files", n)
		}
		rows = append(rows, [2]string{"File", file}, [2]string{"Server", v.From})
	}
	if len(rows) > 0 {
		b = append(b, facts(s, rows, w))
	}
	return head, b
}

// madeFrom are the steps of P that make LAYERS, in the plan's order, as KS have them now: what a download waits to be
// used by.
func madeFrom(p work.Plan, ks []brick, layers []work.LayerID) []work.StepView {
	now := map[work.StepID]work.StepView{}
	for _, k := range ks {
		for _, v := range k.steps {
			now[v.ID] = v
		}
	}
	var out []work.StepView
	for _, st := range p.Steps {
		if v, ok := now[st.ID]; ok && !st.ID.IsDownload() && slices.Contains(layers, st.Layer) {
			out = append(out, v)
		}
	}
	return out
}
