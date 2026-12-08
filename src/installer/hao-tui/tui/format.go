package tui

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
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
func left(b *work.Board, now time.Time) string {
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

// amount is "9.5 of 25.6 GB": one unit, the total's.
func amount(done, total int64) string {
	whole := engine.HumanSize(total)
	have, unit := engine.HumanSize(done), whole[strings.LastIndex(whole, " ")+1:]
	if n, ok := strings.CutSuffix(have, " "+unit); ok {
		return n + " of " + whole
	}
	if unit == "GB" {
		return fmt.Sprintf("%.1f of %s", float64(done)/1e9, whole)
	}
	return have + " of " + whole
}

// doing says what a running step does, and its file when that is not its name.
func doing(v work.StepView) string {
	does := cmp.Or(v.Phase, v.Doing)
	if v.ID.IsDownload() {
		return sentence(does) + " " + cmp.Or(v.Item, v.Name)
	}
	if v.Item != "" && v.Item != v.Name {
		does += " (" + v.Item + ")"
	}
	if does == "" {
		return v.Name
	}
	return v.Name + ": " + does
}

// pace says how far a running step is: bytes and speed when they are counted, how long it has run otherwise.
func pace(v work.StepView, now time.Time) string {
	if !v.Counted() {
		return "running for " + span(now.Sub(v.Start))
	}
	s := amount(v.Done, v.Total)
	if v.Rate >= 1e3 {
		s += ", " + engine.HumanSize(int64(v.Rate)) + "/s"
	}
	return s
}

// line is an event as one line of words, for the log and for plain output. A step has one, when it has ended. OK is false for
// events that have none.
func line(b *work.Board, e work.Event) (text string, at time.Time, level work.Level, ok bool) {
	switch e := e.(type) {
	case work.End:
		v := b.Step(e.Step)
		text = v.Name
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

// wrap breaks TEXT at words into lines of at most W cells. A word longer than a line, such as a file's name, is broken
// rather than cut.
func wrap(text string, w int) []string {
	return strings.Split(ansi.Wrap(text, max(1, w), ""), "\n")
}
