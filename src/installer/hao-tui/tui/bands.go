package tui

import (
	"strings"
)

// A page of the Make flow is three bands under the step rail: a band of tiles for its facts, the work band of two panels
// (seven and five of twelve columns, of one height, reaching the band under them), and the next band with the step's one
// action. These helpers stand in for the frame's grid until the two are joined; they take the same widths and heights.

// tile is one fact: a quiet label, a bright value, and a line with a mark.
type tile struct{ label, value, status, mark string }

const (
	factsRows = 5 // a tile: its label, value and line, a row of padding above and below
	gridGap   = 2 // between the twelve columns
)

// cols12 are the widths of SPANS of twelve columns across W, with two cells between them; the last takes what is left.
func cols12(w int, spans ...int) []int {
	col := max(1, (w-11*gridGap)/12)
	out := make([]int, len(spans))
	used := 0
	for i, n := range spans {
		out[i] = n*col + (n-1)*gridGap
		used += out[i]
	}
	used += gridGap * (len(spans) - 1)
	out[len(out)-1] += w - used
	return out
}

// tilesRow is the facts band: TILES of one width across W, factsRows high.
func tilesRow(l *look, tiles []tile, w int) []string {
	if len(tiles) == 0 {
		return nil
	}
	widths := spreadEven(w, len(tiles), gridGap)
	if spans := 12 / len(tiles); 12%len(tiles) == 0 && w >= pairFrom { // on the twelve columns, as the panels under them
		cols := make([]int, len(tiles))
		for i := range cols {
			cols[i] = spans
		}
		widths = cols12(w, cols...)
	}
	var blocks [][]string
	on := surface(l)
	for i, t := range tiles {
		line := on.s.Muted.Render(t.status)
		if t.mark != "" {
			line = t.mark + on.s.Base.Render(" "+t.status)
		}
		blocks = append(blocks, l.s.Panel("", "", []string{on.s.Muted.Render(t.label), on.s.Title.Render(t.value), line}, widths[i], factsRows))
	}
	return l.s.Columns(gridGap, widths, blocks...)
}

// factsShown is how many of N tiles a page W by H shows.
func factsShown(n, w, h int) int {
	switch {
	case h < 20:
		return 0
	case w >= pairFrom || h >= 34:
		return n
	}
	return min(2, n)
}

// factsHeight is the rows the facts band takes, with the blank row under it.
func factsHeight(n, w, h int) int {
	shown := factsShown(n, w, h)
	if shown == 0 {
		return 0
	}
	if w >= pairFrom {
		return factsRows + 1
	}
	return (shown+1)/2*factsRows + 1
}

// narrowStack is the rows the stack's panel takes in one column of WORK rows: a row for each layer where there is room for
// that and the panel beside it, else a strip.
func narrowStack(work int) int {
	if work >= 40 {
		return 16
	}
	return 6
}

// panelFn draws a panel W by H and says where its clickable rows are.
type panelFn func(w, h int) ([]string, []place)

// bands lays a page out in W by H: FACTS, the work band of LEFT and RIGHT, and NEXT under it. Under 100 columns there is one
// column: two tiles, the left panel, then the right one.
func bands(l *look, w, h int, facts []tile, left, right panelFn, next []string) ([]string, []place) {
	var out []string
	var places []place
	put := func(rows []string, ps []place, x int) {
		for _, p := range ps {
			places = append(places, place{p.id, p.x + x, p.y + len(out), p.w})
		}
	}
	wide := w >= pairFrom
	switch shown := factsShown(len(facts), w, h); {
	case shown == 0:
	case wide:
		out = append(tilesRow(l, facts, w), "")
	default: // two tiles a row; where there is no room for two rows, the first two
		facts = facts[:shown]
		for i := 0; i < len(facts); i += 2 {
			out = append(out, tilesRow(l, facts[i:min(i+2, len(facts))], w)...)
		}
		out = append(out, "")
	}
	tail := 0
	if len(next) > 0 {
		tail = 1 + len(next)
	}
	work := h - len(out) - tail
	if wide {
		ws := cols12(w, 7, 5)
		lrows, lps := left(ws[0], work)
		rrows, rps := right(ws[1], work)
		put(lrows, lps, 0)
		put(rrows, rps, ws[0]+gridGap)
		out = append(out, joinBeside(fit(lrows, ws[0], work, ""), fit(rrows, ws[1], work, ""), ws[0]+gridGap)...)
	} else {
		rightH := narrowStack(work)
		lrows, lps := left(w, work-rightH-1)
		put(lrows, lps, 0)
		out = append(out, fit(lrows, w, work-rightH-1, "")...)
		out = append(out, "")
		rrows, rps := right(w, rightH)
		put(rrows, rps, 0)
		out = append(out, fit(rrows, w, rightH, "")...)
	}
	if len(next) > 0 {
		out = append(append(out, ""), next...)
	}
	return out, places
}

// nextBand is the step's one action and, beside it or under it, a line on what follows.
func nextBand(l *look, action, after string) []string {
	rows := strings.Split(action, "\n")
	switch {
	case after == "":
	case len(rows) == 3: // a framed action: the line beside its middle
		rows[1] += "   " + l.s.Muted.Render(after)
	default:
		rows = append(rows, l.s.Muted.Render(after))
	}
	return rows
}
