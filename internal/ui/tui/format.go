package tui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

// span is a length of time as a person says it: "45 s", "9 min 37 s", "1 h 5 min".
func span(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", max(0, s))
	case s < 600:
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	case s < 3600:
		return fmt.Sprintf("%d min", (s+30)/60)
	}
	return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
}

// left is the time left as a range, or "" while there is too little to go on.
func left(b *jobs.Board, now time.Time) string {
	lo, hi, ok := b.Left(now)
	if !ok {
		return ""
	}
	a, z := int(lo.Minutes()+0.5), int(hi.Minutes()+0.999)
	switch {
	case z <= 1:
		return "less than a minute left"
	case a < 1:
		return fmt.Sprintf("less than %d min left", z)
	case a == z:
		return fmt.Sprintf("about %d min left", z)
	case a >= 90:
		return fmt.Sprintf("%.1f to %.1f h left", lo.Hours(), hi.Hours())
	}
	return fmt.Sprintf("%d to %d min left", a, z)
}

// size is "47.7 GB", "62 GB", "470 MB": a size as Finder shows it, without a ".0".
func size(n int64) string {
	s := engine.HumanSize(n)
	if a, b, ok := strings.Cut(s, ".0 "); ok {
		return a + " " + b
	}
	return s
}

// ran is how long something has run where it is read at a glance: seconds in the first minute, then minutes.
func ran(d time.Duration) string {
	switch s := int(d.Round(time.Second).Seconds()); {
	case s < 60:
		return fmt.Sprintf("%d s", max(0, s))
	case s < 3600:
		return fmt.Sprintf("%d min", s/60)
	default:
		return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
	}
}

// gbColumn is a size in a column whose unit, GB, is in its heading: "23.8", "0.5", "0.02".
func gbColumn(n int64) string {
	g := float64(n) / 1e9
	switch {
	case g >= 0.095:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", g), ".0")
	case g > 0:
		return fmt.Sprintf("%.2f", g)
	}
	return ""
}

// amount is "9.5 of 25.6 GB": one unit, the total's.
func amount(done, total int64) string {
	whole := size(total)
	have, unit := size(done), whole[strings.LastIndex(whole, " ")+1:]
	if n, ok := strings.CutSuffix(have, " "+unit); ok {
		return n + " of " + whole
	}
	if unit == "GB" {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(done)/1e9), ".0") + " of " + whole
	}
	return have + " of " + whole
}

// amountOf is how much of its phase a running step has done, in what it counts: "3.1 of 18.4 GB", "1,216 of 3,400 libraries".
func amountOf(v jobs.StepView) string {
	if v.Unit == "" {
		return amount(v.Done, v.Total)
	}
	return grouped(v.Done) + " of " + grouped(v.Total) + " " + v.Unit
}

// grouped is N with a comma between thousands.
func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// line is an event as one line of words, for the log and for plain output. A step has one, when it has ended. OK is false for
// events that have none.
func line(b *jobs.Board, e work.Event) (text string, at time.Time, level work.Level, ok bool) {
	switch e := e.(type) {
	case work.End:
		v := b.Step(e.Step)
		text = cmp.Or(v.File, v.Name)
		switch {
		case e.State == work.Done:
			text += ", " + span(v.End.Sub(v.Start))
		case e.State == work.Failed && e.Err != nil:
			st := stopOf(e.Err)
			return text + ": " + cmp.Or(st.Why, st.What), e.At, work.Error, true
		case e.State == work.Stopped:
			return text + ", stopped", e.At, work.Warn, true
		}
		if e.Note != "" {
			text += ", " + e.Note
		}
		return text, e.At, work.Info, true
	case work.Held:
		v := b.Step(e.Step)
		text = cmp.Or(v.File, v.Name)
		switch e.State {
		case work.Paused:
			return text + ", paused", e.At, work.Info, true
		case work.Failed:
			st := stopOf(e.Err)
			return text + ": " + cmp.Or(st.Why, st.What), e.At, work.Error, true
		}
	case work.Line:
		return e.Text, e.At, e.Level, true
	}
	return "", time.Time{}, 0, false
}

// sentence starts S with a capital letter, but for names, versions and file names that have none.
func sentence(s string) string {
	first, _, _ := strings.Cut(s, " ")
	if s == "" || strings.HasPrefix(s, "hao") || strings.HasPrefix(s, "macOS") || strings.ContainsAny(first, "0123456789/._") {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

func itoa(n int) string { return strconv.Itoa(n) }

func ansiWidth(s string) int { return ansi.StringWidth(s) }

func ansiStrip(s string) string { return ansi.Strip(s) }

// wrap breaks TEXT at words into lines of at most W cells. A word longer than a line, such as a file's name, is broken
// rather than cut.
func wrap(text string, w int) []string {
	return strings.Split(ansi.Wrap(text, max(1, w), ""), "\n")
}
