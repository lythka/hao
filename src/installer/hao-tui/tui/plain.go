package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Plain runs T without a screen: one line for each step when it has ended, and one before that for a step that takes long,
// at any width (a phone's terminal too). In a terminal a question is asked there: the password without echo, yes or no
// as a word. In a pipe it cannot be answered, so it is closed, and the job says what that means. It returns when the job
// has ended and cleaned up.
func Plain(ctx context.Context, w io.Writer, t Task) Outcome {
	job := work.Begin(ctx, t.Plan, t.Work)
	var b work.Board
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	told, events := map[work.StepID]bool{}, job.Events()
	for events != nil {
		var batch []work.Event
		select {
		case now := <-tick.C:
			for _, v := range b.Steps("") {
				if v.State == work.Running && now.Sub(v.Start) >= 10*time.Second && !told[v.ID] {
					told[v.ID] = true
					fmt.Fprintln(w, now.Format("15:04:05")+" "+strings.TrimSuffix(v.Name+": "+v.Doing, ": ")+" now")
				}
			}
			continue
		case got, ok := <-events:
			if !ok {
				events = nil
			}
			batch = got
		}
		for _, e := range batch {
			if a, ok := e.(*work.Ask); ok {
				ask(w, os.Stdin, a)
				continue
			}
			b.Apply(e)
			if text, at, _, ok := line(&b, e); ok {
				fmt.Fprintln(w, at.Format("15:04:05")+" "+text)
			}
		}
	}
	err := job.Wait()
	out := Outcome{Ran: true, Stopped: errors.Is(err, work.ErrStopped) || errors.Is(err, context.Canceled), Err: err, Result: t.Done}
	for _, l := range out.Card() {
		fmt.Fprintln(w, l)
	}
	return out
}

// Card is how a job ended in plain lines: the end of plain output, and what the app leaves in the terminal.
func (o Outcome) Card() []string {
	switch {
	case !o.Ran:
		return nil
	case o.Stopped:
		return []string{"Stopped."}
	case o.Err == nil:
		out := []string{o.Result.Title + "."}
		for _, f := range o.Result.Facts {
			out = append(out, f.Label+": "+f.Value)
		}
		for _, n := range o.Result.Next {
			out = append(out, "- "+sentence(n))
		}
		return out
	}
	st := stopOf(o.Err)
	out := []string{"Failed: " + st.What + "."}
	if st.Why != "" {
		out = append(out, sentence(st.Why)+".")
	}
	if st.Left != "" {
		out = append(out, "Now: "+st.Left+".")
	}
	for _, d := range st.Do {
		out = append(out, "- "+sentence(d))
	}
	return out
}

// Doctor prints one line per check, and reports whether none of them stops the work.
func Doctor(w io.Writer, checks []engine.Check) bool {
	for _, c := range checks {
		word := map[engine.State]string{engine.OK: "ok", engine.Warn: "warn", engine.Fail: "fail"}[c.State]
		fmt.Fprintf(w, "%-5s %-10s %s\n", word, c.Name, c.Detail)
		if c.Fix != "" {
			fmt.Fprintf(w, "%-16s %s\n", "", sentence(c.Fix))
		}
	}
	_, stops := problems(checks)
	return !stops
}

// ask puts A to the person at the terminal IN: the password without echo, never shown or kept here; yes or no as a word.
// When IN is no terminal the question is closed.
func ask(w io.Writer, in *os.File, a *work.Ask) {
	if !term.IsTerminal(in.Fd()) {
		fmt.Fprintln(w, "         "+a.Title+": hao cannot ask for it in a pipe")
		a.Cancel()
		return
	}
	if a.Wrong != "" {
		fmt.Fprintln(w, "         "+a.Wrong)
	}
	switch a.Kind {
	case work.AskPassword:
		fmt.Fprintf(w, "         %s, %s: ", a.Title, strings.TrimSuffix(a.Text, "."))
		secret, err := term.ReadPassword(in.Fd())
		fmt.Fprintln(w)
		if err != nil {
			a.Cancel()
			return
		}
		a.Answer(secret)
	case work.AskYesNo:
		for {
			fmt.Fprintf(w, "         %s %s Type yes or no: ", a.Title, a.Text)
			line, err := bufio.NewReader(in).ReadString('\n')
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "yes", "y":
				a.Yes(true)
				return
			case "no", "n":
				a.Yes(false)
				return
			}
			if err != nil {
				a.Cancel()
				return
			}
		}
	default:
		a.Cancel()
	}
}
