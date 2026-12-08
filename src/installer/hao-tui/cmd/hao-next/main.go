// Command hao-next is the new hao app on a pretend Mac: every screen is real, and the work is a replay of a recorded run.
// It erases, downloads and writes nothing. It goes when the app is joined to the engine.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/fang/v2"
	"github.com/charmbracelet/x/term"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/replay"
	"github.com/spf13/cobra"
)

// Exit codes, as hao documents them (docs/commands.md).
const (
	exitFailed  = 1
	exitUsage   = 2
	exitRefused = 5
	exitStopped = 130
)

type flags struct {
	top, theme, password, failAt, erase, model, newer, mac string
	speed                                                  float64
	have, noColor, noMotion, noSplash                      bool
	snap                                                   snapFlags
}

var exitCode int

func main() {
	if err := fang.Execute(context.Background(), command()); err != nil && exitCode == 0 {
		exitCode = exitUsage
	}
	os.Exit(exitCode)
}

func command() *cobra.Command {
	f := &flags{}
	root := &cobra.Command{Use: "hao-next", Short: "the new hao app, on a pretend Mac with a replayed run", SilenceUsage: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd.Context(), cmd.OutOrStdout()) }}
	p := root.PersistentFlags()
	p.StringVar(&f.top, "top", "", "the hao tree whose data files name models and macOS builds")
	p.StringVar(&f.theme, "theme", os.Getenv("HAO_THEME"), "a theme for this run")
	p.Float64Var(&f.speed, "speed", 60, "60: a minute of the real run takes a second")
	p.StringVar(&f.password, "password", "hao", "the password the pretend Mac accepts; empty: it asks for none")
	p.StringVar(&f.failAt, "fail-at", "", "the step that fails, such as make:oclp_hardware")
	p.BoolVar(&f.have, "have", false, "every download is here already")
	p.StringVar(&f.newer, "newer", "none", "what asking for a newer release answers: none, asking, fail, or a version such as v0.0.2")
	p.StringVar(&f.mac, "for", "", "the Mac hao is set up for, by its Model Identifier (default: the one kept from last time)")
	p.BoolVar(&f.noColor, "no-color", os.Getenv("NO_COLOR") != "", "no colour (also NO_COLOR=1)")
	p.BoolVar(&f.noMotion, "no-motion", os.Getenv("HAO_REDUCED_MOTION") != "", "no springs and no splash (also HAO_REDUCED_MOTION=1)")
	p.BoolVar(&f.noSplash, "no-splash", false, "open straight to the first question")
	p.StringVar(&f.snap.size, "snapshot", "", "print the screen at WxH and leave")
	p.StringVar(&f.snap.press, "press", "", "with --snapshot: keys to press first, comma-separated (enter, esc, ctrl+k, =TEXT)")
	p.Float64Var(&f.snap.at, "at", -1, "with --snapshot: the installer's run at this fraction, 0 to 1")

	run := &cobra.Command{Use: "make diskN --model MODEL --erase diskN", Short: "make the installer without a screen: one line per step", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return f.plain(cmd.Context(), cmd.OutOrStdout(), args[0])
		}}
	run.Flags().StringVar(&f.model, "model", "", "the Mac the installer is for")
	run.Flags().StringVar(&f.erase, "erase", "", "the drive's name again: it is erased")
	doctor := &cobra.Command{Use: "doctor", Short: "is this Mac ready to make the installer", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := f.demo()
			if err != nil {
				return err
			}
			if !tui.Doctor(cmd.OutOrStdout(), d.checks(cmd.Context(), 812*engine.GB)) {
				exitCode = exitRefused
			}
			return nil
		}}
	root.AddCommand(run, doctor)
	return root
}

func (f *flags) demo() (demo, error) {
	if f.top == "" {
		f.top = findTop()
	}
	return newDemo(f.top, replay.Options{Speed: f.speed, Password: f.password, FailAt: work.StepID(f.failAt), Have: f.have})
}

func (f *flags) options() (tui.Options, demo, error) {
	d, err := f.demo()
	if err != nil {
		return tui.Options{}, d, err
	}
	prefs := tui.LoadPrefs(tui.PrefsPath())
	if f.theme == "" {
		f.theme = prefs.Theme
	}
	if f.mac == "" {
		f.mac = prefs.Mac
	}
	th, _ := theme.Get(f.theme)
	o := tui.Options{Installer: d, Images: d, NetBoot: d, Tools: tools{d, f.newer}, Version: d.release.Version, Channel: d.release.Channel,
		Note: "demo", This: engine.ThisMac{MacOS: "27.2", FreeBytes: 812 * engine.GB}, Theme: th, Glyphs: style.TierUnicode, NoColor: f.noColor, Motion: !f.noMotion && (prefs.Motion == nil || *prefs.Motion),
		NoMouse: prefs.Mouse != nil && !*prefs.Mouse, For: f.mac, Splash: !f.noSplash, Now: time.Now}
	if f.password != "" {
		o.Note = "demo, password " + f.password
	}
	return o, d, nil
}

func (f *flags) open(ctx context.Context, w io.Writer) error {
	o, d, err := f.options()
	if err != nil {
		return err
	}
	if f.snap.size != "" {
		return f.snap.print(ctx, w, o, d)
	}
	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
		exitCode = exitUsage
		return errors.New("the hao app needs a terminal; hao-next make and hao-next doctor print plain lines")
	}
	end, err := tui.Run(ctx, o)
	if err != nil {
		exitCode = exitFailed
		return fmt.Errorf("the screen failed: %w", err)
	}
	for _, l := range end.Card() {
		fmt.Fprintln(w, l)
	}
	exitCode = code(end)
	return nil
}

func code(o tui.Outcome) int {
	switch {
	case o.Stopped:
		return exitStopped
	case o.Err != nil:
		return exitFailed
	}
	return 0
}

// plain makes the installer without a screen. The drive's name is given twice, as it is typed in the app.
func (f *flags) plain(ctx context.Context, w io.Writer, disk string) error {
	d, err := f.demo()
	if err != nil {
		return err
	}
	disk = engine.Normalize(disk)
	if engine.Normalize(f.erase) != disk {
		exitCode = exitUsage
		return fmt.Errorf("%s will be erased: say so with --erase %s", disk, disk)
	}
	var c tui.Choices
	for _, m := range d.Macs() {
		if m.Model != "" && m.Model == f.model {
			c.Mac = m
		}
	}
	if c.Mac.Model == "" {
		exitCode = exitUsage
		return errors.New("say which Mac the installer is for with --model, for example --model MacBookPro9,2")
	}
	drives, err := d.Drives(ctx)
	if err != nil {
		return err
	}
	for _, x := range drives {
		if x.ID == disk && !x.Own {
			c.Drive = x
		}
	}
	if c.Drive.ID == "" || c.Drive.Refusal != "" {
		exitCode = exitRefused
		return errors.New(strings.TrimSuffix(disk+" cannot be used: "+c.Drive.Refusal, ": "))
	}
	b, err := d.Brief(ctx, c)
	if err != nil {
		exitCode = exitRefused
		return err
	}
	if !tui.Doctor(w, b.Checks) {
		exitCode = exitRefused
		return nil
	}
	exitCode = code(tui.Plain(ctx, w, d.Make(c, b.Target)))
	return nil
}

// findTop is the hao tree that holds tools/hao/data, from the working folder upward.
func findTop() string {
	d, _ := os.Getwd()
	for ; d != "/" && d != "."; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "tools", "hao", "data", "names.json")); err == nil {
			return d
		}
	}
	return "."
}
