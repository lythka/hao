package tui

// The page's bands (the opening or the rail, the facts, the work, the next) are the frame's: makePage, bandRows, factsBand
// and next. What is here is the inside of the work band: two panels that say where their clickable rows are.

// panelFn draws a panel W by H and says where its clickable rows are.
type panelFn func(w, h int) ([]string, []place)

// narrowStack is the rows the stack's panel takes in one column of WORK rows: a row for each layer where there is room for
// that and the panel beside it, else a strip.
func narrowStack(work int) int {
	if work >= 40 {
		return 16
	}
	return 6
}

// workBand is the work band in H rows: LEFT and RIGHT on seven and five of the grid's columns, both H high; in one column
// LEFT, then RIGHT under it in STACK rows, or LEFT alone in every row when STACK is 0. The places are counted from the
// band's first row.
func workBand(lay layout, h, stack int, left, right panelFn) ([]string, []place) {
	var places []place
	put := func(ps []place, x, y int) {
		for _, p := range ps {
			places = append(places, place{p.id, p.x + x, p.y + y, p.w})
		}
	}
	if lay.right > 0 {
		x, _ := lay.span(7, 5)
		lrows, lps := left(lay.left, h)
		rrows, rps := right(lay.right, h)
		put(lps, 0, 0)
		put(rps, x, 0)
		return joinBeside(fit(lrows, lay.left, h, ""), fit(rrows, lay.right, h, ""), x), places
	}
	if stack <= 0 {
		return left(lay.w, h)
	}
	lrows, lps := left(lay.w, h-stack-1)
	put(lps, 0, 0)
	out := append(fit(lrows, lay.w, h-stack-1, ""), "")
	rrows, rps := right(lay.w, stack)
	put(rps, 0, len(out))
	return append(out, fit(rrows, lay.w, stack, "")...), places
}
