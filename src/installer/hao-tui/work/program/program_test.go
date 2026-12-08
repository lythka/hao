package program

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// step runs the shell SCRIPT as a step and returns the board, the log and how it ended. DURING gets the job once the
// script has made the file "up" in its folder.
func step(t *testing.T, script string, grace time.Duration, during func(*work.Job)) (*work.Board, string, error) {
	t.Helper()
	dir := t.TempDir()
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "s", Layer: "l", Name: "S"}}}
	j := work.Begin(context.Background(), plan, func(r *work.Run) error {
		return r.Step("s", func(ctx context.Context, p *work.Report) error {
			return Run(ctx, p, Command{Argv: []string{"/bin/sh", "-c", script}, Dir: dir, Grace: grace})
		})
	})
	if during != nil {
		go func() {
			for {
				if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
					during(j)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	var b work.Board
	var log strings.Builder
	for batch := range j.Events() {
		for _, e := range batch {
			b.Apply(e)
			if l, ok := e.(work.Line); ok {
				log.WriteString(l.Text + "\n")
			}
		}
	}
	return &b, log.String(), j.Wait()
}

func TestItsProgressIsTheSteps(t *testing.T) {
	b, log, err := step(t, `echo made it; echo '@hao {"ev":"progress","done":30,"total":40,"unit":"bytes"}'; echo '@hao {"ev":"build.row","done":1}'; echo "$HAO_EVENTS$HAO_APP"`, 0, nil)
	v := b.Step("s")
	if err != nil || v.State != work.Done || v.Done != 30 || v.Total != 40 {
		t.Fatalf("%v %+v", err, v)
	}
	_, log, _ = strings.Cut(log, "\n") // the first line is the command itself
	if strings.Contains(log, "@hao") || !strings.Contains(log, "made it\n11\n") {
		t.Errorf("log:\n%s", log)
	}
}

func TestItsOwnWordsAreTheFailure(t *testing.T) {
	_, _, err := step(t, `echo '@hao {"ev":"stop","what":"the image could not be read","why":"it is damaged","untouched":"nothing was written","options":["download it again"]}'; exit 3`, 0, nil)
	var s *work.Stop
	if !errors.As(err, &s) || s.What != "the image could not be read" || s.Why != "it is damaged" || s.Left != "nothing was written" || len(s.Do) != 1 {
		t.Fatalf("%#v", err)
	}
}

func TestWithoutWordsTheLineThatSaysWhyIsKept(t *testing.T) {
	_, _, err := step(t, `echo starting; echo "kit: sha256 mismatch in payload"; echo cleaning up; exit 1`, 0, nil)
	var f *Failed
	if !errors.As(err, &f) || f.Line != "kit: sha256 mismatch in payload" {
		t.Fatalf("%v", err)
	}
}

func TestStoppingLetsItCleanUp(t *testing.T) {
	_, log, err := step(t, `trap 'echo detached; exit 130' INT; touch up; while :; do sleep 0.05; done`, 0, (*work.Job).Stop)
	if !errors.Is(err, work.ErrStopped) || !strings.Contains(log, "detached") {
		t.Fatalf("%v\n%s", err, log)
	}
}

func TestOneThatWillNotStopIsKilledWithItsChildren(t *testing.T) {
	began := time.Now()
	_, _, err := step(t, `trap '' INT; (trap '' INT; while :; do sleep 0.05; done) & touch up; while :; do sleep 0.05; done`, 200*time.Millisecond, (*work.Job).Stop)
	if !errors.Is(err, work.ErrStopped) || time.Since(began) > 10*time.Second {
		t.Fatalf("%v after %v", err, time.Since(began))
	}
}

func TestAChildLeftBehindDoesNotHoldTheStep(t *testing.T) {
	began := time.Now()
	_, _, err := step(t, `sleep 30 & echo done`, 0, nil)
	if err != nil || time.Since(began) > 4*time.Second {
		t.Fatalf("%v after %v", err, time.Since(began))
	}
}

func TestItHasNoTerminalAndItsCodesAreNotShown(t *testing.T) {
	_, log, err := step(t, `(: </dev/tty) 2>/dev/null && echo has a terminal; printf 'a\033[2Jb\n'`, 0, nil)
	if err != nil || strings.Contains(log, "terminal\n") || strings.Contains(log, "\033") || !strings.Contains(log, "a[2Jb") {
		t.Fatalf("%v\n%q", err, log)
	}
}

func TestAMissingProgramIsSaidPlainly(t *testing.T) {
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "s", Layer: "l"}}}
	j := work.Begin(context.Background(), plan, func(r *work.Run) error {
		return r.Step("s", func(ctx context.Context, p *work.Report) error {
			return Run(ctx, p, Command{Argv: []string{"/nowhere/python3"}})
		})
	})
	var s *work.Stop
	if err := j.Wait(); !errors.As(err, &s) || len(s.Do) == 0 {
		t.Fatal(err)
	}
}
