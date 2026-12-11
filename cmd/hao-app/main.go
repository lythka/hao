// Command hao-app is the hao app: it makes the USB installer, and keeps what belongs to it (images, NetBoot, the release) in one
// full-screen program. The release's install command opens it (release/bootstrap.sh). In a pipe, make and doctor print plain
// lines.
package main

import (
	"cmp"
	"context"
	_ "embed" // the licences
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"charm.land/fang/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/disk/priv"
	"github.com/lythka/hao/internal/image/assemble"
	"github.com/lythka/hao/internal/install/job"
	"github.com/lythka/hao/internal/plan/fetch"
	"github.com/lythka/hao/internal/plan/sys"
	"github.com/lythka/hao/internal/plan/trust"
	_ "github.com/lythka/hao/internal/producers/register"
	"github.com/lythka/hao/internal/ui/style"
	"github.com/lythka/hao/internal/ui/theme"
	"github.com/lythka/hao/internal/ui/tui"
)

// Exit codes, as hao documents them (docs/commands.md).
const (
	exitFailed  = 1
	exitUsage   = 2
	exitRefused = 5
	exitStopped = 130
)

// licences is the licence text of everything linked into the app (the licenses script makes it).
//
//go:embed licenses.txt
var licences string

var exitCode int

func main() {
	root.SetAssembleHandler(assemble.RunPrivileged)
	if code, ok := root.Handle(); ok { // this process is the administrator helper of another one
		os.Exit(code)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	if err := fang.Execute(ctx, command()); err != nil && exitCode == 0 {
		exitCode = exitUsage
	}
	stop()
	os.Exit(exitCode)
}

type flags struct {
	top, release, cache, image, theme string
	assembly                          string // a checkout's assembly: images are built from the checkout, with no release
	model, erase                      string
	noColor, noMotion, noSplash       bool
}

func command() *cobra.Command {
	f := &flags{}
	top := &cobra.Command{Use: "hao-app", Short: "macOS 27 for Intel Macs: make the USB installer", SilenceUsage: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd.Context(), cmd.OutOrStdout()) }}
	p := top.PersistentFlags()
	p.StringVar(&f.theme, "theme", os.Getenv("HAO_THEME"), "a theme for this run")
	p.BoolVar(&f.noColor, "no-color", os.Getenv("NO_COLOR") != "", "no colour (also NO_COLOR=1)")
	p.BoolVar(&f.noMotion, "no-motion", os.Getenv("HAO_REDUCED_MOTION") != "", "no springs and no splash (also HAO_REDUCED_MOTION=1)")
	p.BoolVar(&f.noSplash, "no-splash", false, "open straight to the first question")
	p.StringVar(&f.top, "top", "", "the hao folder (default: the kit beside the app)")
	p.StringVar(&f.release, "release", "", "its release.json (default: the one in the hao folder)")
	// The install command starts the app without arguments: a test of it says these two in the environment.
	p.StringVar(&f.cache, "cache", os.Getenv("HAO_CACHE"), "the download folder (default ~/Library/Caches/hao)")
	p.StringVar(&f.image, "image", os.Getenv("HAO_IMAGE"), "write the installer into this new file instead of a drive: nothing is erased")
	p.StringVar(&f.assembly, "assembly", os.Getenv("HAO_ASSEMBLY"), "build images of this assembly from the checkout's own files, with no release")
	for _, name := range []string{"top", "release", "cache", "image", "assembly"} {
		_ = p.MarkHidden(name) // for tests of a release: not on a person's help screen
	}
	run := &cobra.Command{Use: "make diskN --model MODEL --erase diskN", Short: "make the installer without a screen: one line per step", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return f.plain(cmd.Context(), cmd.OutOrStdout(), args[0])
		}}
	run.Flags().StringVar(&f.model, "model", "", "the Mac the installer is for")
	run.Flags().StringVar(&f.erase, "erase", "", "the drive's name again: it is erased")
	var doctorFor, doctorLog string
	doctor := &cobra.Command{Use: "doctor", Short: "is this Mac ready to make the installer", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if doctorFor == "ci" || doctorFor == "release" {
				topDir := f.top
				if topDir == "" {
					topDir = findTop()
				}
				checks := engine.CIDoctor(cmd.Context(), engine.System{}, topDir, doctorFor)
				failed := 0
				for _, c := range checks {
					if c.State == engine.Fail {
						failed++
					}
					if doctorLog == "json" {
						state := "ok"
						switch c.State {
						case engine.Warn:
							state = "warn"
						case engine.Fail:
							state = "fail"
						}
						row := map[string]any{
							"ev":     "doctor.check",
							"name":   c.Name,
							"state":  state,
							"detail": c.Detail,
						}
						if c.Fix != "" {
							row["fix"] = c.Fix
						}
						raw, _ := json.Marshal(row)
						fmt.Fprintln(cmd.OutOrStdout(), string(raw))
					}
				}
				if doctorLog != "json" {
					tui.Doctor(cmd.OutOrStdout(), checks)
				}
				if failed > 0 {
					exitCode = exitRefused
				}
				return nil
			}
			a, err := f.app()
			if err != nil {
				return err
			}
			defer a.close()
			if !tui.Doctor(cmd.OutOrStdout(), a.maker.checks(cmd.Context())) {
				exitCode = exitRefused
			}
			return nil
		}}
	doctor.Flags().StringVar(&doctorFor, "for", "", "check readiness for: ci, release, or create-installer (default)")
	doctor.Flags().StringVar(&doctorLog, "log", "", "output format (json for machine-readable events)")
	notices := &cobra.Command{Use: "licenses", Short: "the licences of the software in this app", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := io.WriteString(cmd.OutOrStdout(), licences)
			return err
		}}
	top.AddCommand(run, doctor, notices, f.installCommand(), f.reportCommand(), f.buildImageCommand(),
		f.statusCommand(), f.aotCommand(), f.runCommand(), f.verifyCommand(), f.updateCommand(), f.upgradeCommand())
	return top
}

// app is everything behind the screens.
type app struct {
	maker *maker
	tools *tools
	mac   engine.ThisMac
	close func()
}

func (f *flags) app() (*app, error) {
	refuse := func(err error) (*app, error) { exitCode = exitRefused; return nil, err }
	if f.top == "" {
		f.top = findTop()
	}
	top, err := filepath.Abs(f.top)
	if err == nil {
		top, err = filepath.EvalSymlinks(top)
	}
	if err != nil {
		return refuse(err)
	}
	if f.release == "" {
		f.release = filepath.Join(top, "tools", "hao", "release.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return refuse(err)
	}
	if f.cache == "" {
		f.cache = filepath.Join(home, "Library", "Caches", "hao") // hao's own (tools/hao/hao CACHE)
	}
	if f.cache, err = filepath.Abs(f.cache); err != nil {
		return refuse(err)
	}
	if f.image != "" {
		if f.image, err = filepath.Abs(f.image); err != nil {
			return refuse(err)
		}
	}
	if f.assembly != "" {
		return f.checkoutApp(top, home)
	}
	keys, err := trust.Load(top)
	if err != nil {
		return refuse(err)
	}
	signed, err := keys.Release(f.release) // before anything in it is used
	if err != nil {
		return refuse(err)
	}
	r, err := engine.LoadRelease(signed.Path)
	if err != nil {
		_ = signed.Close()
		return refuse(err)
	}
	// Python is optional: make, doctor, build-image, Images pane, Report, and stick install/report are Go-only.
	python, _ := findPython(top)
	logs := cmp.Or(os.Getenv("HAO_LOGS"), filepath.Join(home, "Library", "Logs", "hao")) // where hao report looks (tools/hao/src/report.py)
	h := installer.Hao{Top: top, Signed: signed, Python: python, Fetch: fetch.FromEnv(f.cache), Logs: logs, Host: engine.System{}}
	mac := engine.ReadThisMac(context.Background(), h.Host, home)
	m := newMaker(h, r, mac, f.image)
	return &app{maker: m, tools: newTools(m, home), mac: mac, close: func() { _ = signed.Close() }}, nil
}

// checkoutApp is the app of a checkout with no release (--assembly): its Images pane builds the assembly from the checkout's own
// files, and NetBoot serves what it built. It makes no installer: that is a release's.
func (f *flags) checkoutApp(top, home string) (*app, error) {
	logs := cmp.Or(os.Getenv("HAO_LOGS"), filepath.Join(home, "Library", "Logs", "hao"))
	python, _ := findPython(top)
	h := installer.Hao{Top: top, Signed: &trust.Release{Unsigned: "a checkout's own files, not a release"}, Python: python,
		Fetch: fetch.FromEnv(f.cache), Logs: logs, Host: engine.System{}}
	o, err := h.CheckoutOrder(f.assembly)
	if err != nil {
		exitCode = exitRefused
		return nil, err
	}
	mac := engine.ReadThisMac(context.Background(), h.Host, home)
	m := newMaker(h, o.Release, mac, f.image)
	m.checkout = f.assembly
	return &app{maker: m, tools: newTools(m, home), mac: mac, close: func() {}}, nil // no private copy to remove
}

func (f *flags) open(ctx context.Context, w io.Writer) error {
	a, err := f.app()
	if err != nil {
		return err
	}
	defer a.close()
	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
		exitCode = exitUsage
		return errors.New("the hao app needs a terminal; hao-app make and hao-app doctor print plain lines")
	}
	prefs := tui.LoadPrefs(tui.PrefsPath())
	if f.theme == "" {
		f.theme = prefs.Theme
	}
	th, _ := theme.Get(f.theme)
	tier := style.TierUnicode
	if !utf8() || prefs.Glyphs == "box" {
		tier = style.TierBox
	}
	r := a.maker.release
	end, err := tui.Run(ctx, tui.Options{Installer: a.maker, Images: a.tools, NetBoot: a.tools, Tools: release{a.tools}, Version: r.Version, Channel: r.Channel,
		This: a.mac, Theme: th, Glyphs: tier, NoColor: f.noColor, Motion: !f.noMotion && (prefs.Motion == nil || *prefs.Motion),
		NoMouse: prefs.Mouse != nil && !*prefs.Mouse, For: prefs.Mac, Splash: !f.noSplash && !f.noMotion,
		Save: func(p tui.Prefs) error { return tui.SavePrefs(tui.PrefsPath(), p) }, Now: time.Now})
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
	a, err := f.app()
	if err != nil {
		return err
	}
	defer a.close()
	disk = engine.Normalize(disk)
	if engine.Normalize(f.erase) != disk {
		exitCode = exitUsage
		return fmt.Errorf("%s will be erased: say so with --erase %s", disk, disk)
	}
	if f.model == "" {
		exitCode = exitUsage
		return errors.New("say which Mac the installer is for with --model, for example --model MacBookPro9,2")
	}
	c := tui.Choices{Mac: engine.Choice{Kind: "other", Model: f.model, Label: f.model}}
	for _, m := range a.maker.Macs() {
		if m.Model == f.model {
			c.Mac = m
		}
	}
	drives, err := a.maker.Drives(ctx)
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
	b, err := a.maker.Brief(ctx, c)
	if err != nil {
		exitCode = exitRefused
		return err
	}
	if !tui.Doctor(w, b.Checks) {
		exitCode = exitRefused
		return nil
	}
	exitCode = code(tui.Plain(ctx, w, a.maker.Make(c, b.Target)))
	return nil
}

func isHaoTop(d string) bool {
	_, err := os.Stat(filepath.Join(d, "release", "data", "names.json"))
	return err == nil
}

// findTop is the hao folder: the stick's hao ($HAO_STICK/hao), the kit beside the app, or the checkout the app was built in.
func findTop() string {
	if stick := os.Getenv("HAO_STICK"); stick != "" {
		if d := filepath.Join(stick, "hao"); isHaoTop(d) {
			return d
		}
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "."
	}
	for _, sub := range []string{"kit", "hao"} {
		if d := filepath.Join(filepath.Dir(exe), sub); isHaoTop(d) {
			return d
		}
	}
	cwd, _ := os.Getwd()
	for _, d := range []string{filepath.Dir(exe), cwd} {
		for ; d != filepath.Dir(d); d = filepath.Dir(d) {
			if isHaoTop(d) {
				return d
			}
		}
	}
	return "."
}

// findPython is the Python that runs hao's tools: the release's own beside its folder, so a person's Mac needs no other; in a
// checkout the one its scripts name.
func findPython(top string) (string, error) {
	if p := filepath.Join(filepath.Dir(top), "runtime", "python", "bin", "python3.12"); isFile(p) {
		return p, nil
	}
	p, err := exec.LookPath("python3.14")
	if err != nil {
		return "", &work.Stop{What: "hao's Python is not here", Why: "there is none beside " + top, Left: "nothing was downloaded or erased",
			Do: []string{"run the install command again: it puts hao's files back in place"}, Err: err}
	}
	return filepath.Abs(p)
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// utf8 reports a terminal that shows more than ASCII, as far as the locale says.
func utf8() bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.ToUpper(os.Getenv(k)); v != "" {
			return strings.Contains(v, "UTF-8") || strings.Contains(v, "UTF8")
		}
	}
	return true
}
