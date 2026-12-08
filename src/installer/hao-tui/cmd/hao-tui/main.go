// Command hao-tui is the hao app: make the USB installer, check this Mac, read a release and see how an image is
// built, in one full-screen program. Each command opens the app at its screen in a terminal and prints plainly
// in a pipe. The app asks the questions; hao (the Python command of the same release or checkout) erases, downloads,
// builds and serves, streamed into the app. --dry-run and --demo show the whole flow without touching a disk.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/app"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/ui"
	"github.com/spf13/cobra"
)

// Exit codes, as hao documents them (docs/commands.md).
const (
	exitDone    = 0
	exitFailed  = 1
	exitUsage   = 2
	exitRefused = 5
)

// version and commit are set at build time (-ldflags "-X main.version=... -X main.commit=...").
var version, commit = "dev", ""

// licenses is the licence text of everything linked into the app (the licenses script makes it).
//
//go:embed licenses.txt
var licenses string

// flags shared by every command.
type flags struct {
	release, top, cache, model, themeID string
	dryRun, demo, noMotion, noSplash    bool
	accessible                          bool
	minimum                             int64
	snapshot, press, image, shared      string
	ownCache                            bool
	events                              int
	online                              bool
}

// exitCode is what main returns; commands set it, fang prints errors.
var exitCode = exitDone

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := fang.Execute(ctx, rootCmd(), fang.WithVersion(version), fang.WithCommit(commit), fang.WithColorSchemeFunc(colorScheme),
		fang.WithNotifySignal(os.Interrupt)); err != nil && exitCode == exitDone {
		exitCode = exitUsage
	}
	os.Exit(exitCode)
}

// colorScheme is fang's help and errors in the current theme.
func colorScheme(lipgloss.LightDarkFunc) fang.ColorScheme {
	k := currentTheme().Tokens
	c := func(h string) color.Color { return lipgloss.Color(h) }
	return fang.ColorScheme{
		Base: c(k.Text), Title: c(k.Accent), Description: c(k.Muted), Codeblock: c(k.Surface), Program: c(k.Accent),
		DimmedArgument: c(k.Muted), Comment: c(k.Muted), Flag: c(k.Info), FlagDefault: c(k.Muted), Command: c(k.Accent),
		QuotedString: c(k.Success), Argument: c(k.Text), Help: c(k.Muted), Dash: c(k.Border),
		ErrorHeader: [2]color.Color{c(k.OnAccent), c(k.Error)}, ErrorDetails: c(k.Error),
	}
}

func currentTheme() theme.Theme {
	if id := os.Getenv("HAO_THEME"); id != "" {
		if th, ok := theme.Get(id); ok {
			return th
		}
	}
	if th, ok := theme.Get(app.LoadPrefs(app.PrefsPath()).Theme); ok {
		return th
	}
	return theme.Default()
}

func rootCmd() *cobra.Command {
	f := &flags{}
	root := &cobra.Command{
		Use:   "hao-tui",
		Short: "macOS 27 for Intel Macs: make the USB installer, check this Mac, read a release",
		Long: "hao puts macOS 27 on an Intel Mac. hao-tui opens the hao app: make the USB installer, check this Mac,\n" +
			"see what a release installs and where each part comes from, and choose a theme.",
		Example:      "  hao-tui\n  hao-tui create-installer --demo\n  hao-tui doctor\n  hao-tui themes --list",
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return f.open(cmd, app.ScreenHome, "", true)
		},
	}
	p := root.PersistentFlags()
	p.StringVar(&f.release, "release", "", "the release.json to read (default: the one beside hao-tui, or the kit's)")
	p.StringVar(&f.top, "top", "", "the hao tree whose data files name models and macOS builds")
	p.StringVar(&f.cache, "cache", "", "the download cache (default ~/Library/Caches/hao)")
	p.BoolVar(&f.demo, "demo", false, "a pretend Mac and a pretend build, to see every screen; touches nothing")
	p.BoolVar(&f.dryRun, "dry-run", false, "this Mac's real drives; erase and write nothing")
	p.StringVar(&f.themeID, "theme", "", "a theme for this run (hao-tui themes --list names them)")
	p.BoolVar(&f.noMotion, "no-motion", false, "no springs or splash; counts, bars and times stay (also HAO_REDUCED_MOTION=1)")
	p.BoolVar(&f.noSplash, "no-splash", false, "open straight to the screen")
	p.BoolVar(&f.accessible, "accessible", os.Getenv("ACCESSIBLE") != "", "forms ask one plain question at a time, for screen readers (also ACCESSIBLE=1)")
	p.StringVar(&f.snapshot, "snapshot", "", "print the screen at WxH and leave (for reviews and the README)")
	p.StringVar(&f.press, "press", "", "with --snapshot: keys to press first, comma-separated (enter, esc, up, down, tab, =TEXT)")
	p.StringVar(&f.image, "image", "", "write the USB installer into this image file instead of a drive: nothing is erased")
	p.IntVar(&f.events, "events", -1, "with --snapshot: stop a run after N progress events")
	p.Int64Var(&f.minimum, "minimum-bytes", 60*engine.GB, "the smallest drive accepted")
	for _, dev := range []string{"minimum-bytes", "snapshot", "press", "events", "top", "cache", "image"} {
		_ = p.MarkHidden(dev) // for reviews, recordings and tests: not on a user's help screen
	}

	create := &cobra.Command{
		Use:   "create-installer [/dev/diskN]",
		Short: "make the USB installer for an Intel Mac",
		Long: "Asks which Mac and which USB drive, shows the plan, and after you type the drive's name erases it and\n" +
			"builds the installer. This Mac's own disks are never listed.",
		Example: "  hao-tui create-installer\n  hao-tui create-installer /dev/disk4 --model MacBookPro9,2\n" +
			"  hao-tui create-installer --demo",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			disk := ""
			if len(args) == 1 {
				disk = args[0]
				if !strings.HasPrefix(engine.Normalize(disk), "disk") {
					exitCode = exitUsage
					return fmt.Errorf("%s is not a whole disk name (/dev/diskN)", disk)
				}
			}
			return f.open(cmd, app.ScreenInstaller, disk, false)
		},
	}
	create.Flags().StringVar(&f.shared, "shared-cache", "", "rebuilt (faster apps) or stock (smaller, quicker to install); hao's default when left out")
	create.Flags().StringVar(&f.model, "model", "", "the Mac the installer is for, e.g. MacBookPro9,2 (asked when left out)")

	doctor := &cobra.Command{
		Use:   "doctor",
		Short: "is this Mac ready to make the USB installer",
		Long: "Checks macOS, the chip, the release, free space, the download cache, GitHub and the terminal. Read-only.\n" +
			"In a terminal it opens the Check screen; in a pipe it prints one line per check.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isTTY() && f.snapshot == "" {
				return f.doctorPlain(cmd.OutOrStdout())
			}
			return f.open(cmd, app.ScreenCheck, "", false)
		},
	}
	doctor.Flags().BoolVar(&f.online, "online", false, "in a pipe: also ask GitHub for the release")

	var asJSON, list bool
	themes := &cobra.Command{
		Use:   "themes",
		Short: "list hao's themes, or open the gallery",
		Long: "Every theme is dark. hao is the brand; the others are hao's own and well-known community palettes.\n" +
			"In a terminal it opens the gallery; --list prints them; --json prints every derived role.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON {
				b, err := theme.Export()
				if err != nil {
					return err
				}
				_, err = cmd.OutOrStdout().Write(append(b, '\n'))
				return err
			}
			if list || (!isTTY() && f.snapshot == "") {
				listThemes(cmd.OutOrStdout())
				return nil
			}
			return f.open(cmd, app.ScreenThemes, "", false)
		},
	}
	themes.Flags().BoolVar(&asJSON, "json", false, "every theme with its derived roles, as JSON")
	themes.Flags().BoolVar(&list, "list", false, "print the themes")

	layers := &cobra.Command{Use: "explain-layers", Short: "how an image is built, layer by layer", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd, app.ScreenLayers, "", false) }}
	release := &cobra.Command{Use: "release", Short: "what a release installs: packs, recipes, downloads, notes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd, app.ScreenRelease, "", false) }}

	netboot := &cobra.Command{Use: "netboot", Short: "install over an Ethernet cable: this Mac serves the installer (MacBookPro9,2)",
		Long: "Checks the cable and the Mac, shows the dry run, then asks for your password and runs hao\n" +
			"create-installer --netboot in the app, until the MacBook Pro reports a verified install.", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd, app.ScreenNetBoot, "", false) }}
	tools := &cobra.Command{Use: "tools", Short: "the rest of hao, live: status, verify the release, a report for an issue", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return f.open(cmd, app.ScreenTools, "", false) }}
	notices := &cobra.Command{Use: "licenses", Short: "the licences of the software in this app", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := io.WriteString(cmd.OutOrStdout(), licenses)
			return err
		}}
	root.AddCommand(create, netboot, doctor, tools, release, layers, themes, notices)
	return root
}

func isTTY() bool { return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) }

// setup is everything the app needs, from the flags.
type setup struct {
	ctx       *app.Ctx
	installer ui.Options
}

func (f *flags) setup() (*setup, error) {
	if f.dryRun && f.demo {
		exitCode = exitUsage
		return nil, errors.New("--dry-run and --demo are two ways of not writing; choose one")
	}
	home, _ := os.UserHomeDir()
	f.ownCache = f.cache != ""
	if f.cache == "" && home != "" {
		f.cache = filepath.Join(home, "Library", "Caches", "hao") // hao's own (tools/hao/hao CACHE)
	}
	if f.top == "" {
		f.top = findTop()
	}
	if f.release == "" {
		f.release = besideExecutable("release.json")
		// the bootstrap keeps the release it checked in the kit
		if in := filepath.Join(f.top, "tools", "hao", "release.json"); !exists(f.release) && exists(in) {
			f.release = in
		}
	}
	r, err := engine.LoadRelease(f.release)
	if err != nil {
		exitCode = exitRefused
		return nil, fmt.Errorf("no release to read: %v; give one with --release FILE", err)
	}
	if f.shared != "" && f.shared != "rebuilt" && f.shared != "stock" {
		exitCode = exitUsage
		return nil, fmt.Errorf("--shared-cache is rebuilt or stock, not %q", f.shared)
	}
	r.UseShared(f.shared)
	th := currentTheme()
	if f.themeID != "" {
		t, ok := theme.Get(f.themeID)
		if !ok {
			exitCode = exitUsage
			return nil, fmt.Errorf("no theme called %q; hao-tui themes --list names them", f.themeID)
		}
		th = t
	}
	tier := style.TierUnicode
	if !utf8() {
		tier = style.TierBox
	}
	motion := !f.noMotion && os.Getenv("HAO_REDUCED_MOTION") == ""
	prefs := app.LoadPrefs(app.PrefsPath())
	if prefs.Motion != nil && !*prefs.Motion {
		motion = false
	}
	if prefs.Glyphs == "box" {
		tier = style.TierBox
	}
	c := &app.Ctx{Release: r, Data: engine.LoadData(f.top), Top: f.top, Cache: f.cache, Now: time.Now, Motion: motion,
		Demo: f.demo, NoColor: os.Getenv("NO_COLOR") != "", Glyphs: tier, Accessible: f.accessible}
	c.ReleasePath, _ = filepath.Abs(f.release)
	c.Hao, c.HaveHao = engine.FindHao(f.top, f.demo)
	c.Shelf = app.NewShelf(app.AppDir(), home, nil)
	c.SetTheme(th)
	c.Comp = app.NewComposition(f.top, r, f.model)
	c.Term = engine.TermInfo{Program: os.Getenv("TERM_PROGRAM"), Profile: profileName(), UTF8: tier == style.TierUnicode}
	o := ui.Options{Release: r, Data: c.Data, Cache: f.cache, Minimum: f.minimum, Model: f.model, Tick: time.Second, Styles: c.S,
		Accessible: f.accessible}
	switch {
	case f.demo:
		c.Host = engine.DemoMac()
		tick := 150 * time.Millisecond
		if d, err := time.ParseDuration(os.Getenv("HAO_DEMO_TICK")); err == nil && d > 0 {
			tick = d // recordings and snapshots run the demo faster
		}
		o.Runner = engine.Demo{Tick: tick}
		c.Mac = engine.ThisMac{MacOS: "27.2", FreeBytes: 812 * engine.GB}
	case f.dryRun:
		c.Host, o.Runner = engine.System{}, engine.DryRun{}
	case c.HaveHao && f.image != "":
		// the whole flow for real, but into a file: the pretend Mac's drives, hao's own run (developers)
		c.Host, o.Runner = engine.DemoMac(), engine.HaoCreate{Hao: c.Hao, Release: c.ReleasePath, Image: f.image,
			Unsigned: engine.UnsignedFlag(f.top, c.ReleasePath), Cache: f.cacheGiven(), Shared: f.shared}
	case c.HaveHao:
		// the real run is hao's, streamed: it erases, downloads and writes; the app asked the questions
		c.Host, o.Runner = engine.System{}, engine.HaoCreate{Hao: c.Hao, Release: c.ReleasePath,
			Unsigned: engine.UnsignedFlag(f.top, c.ReleasePath), Cache: f.cacheGiven(), Shared: f.shared, Bundle: func() string { return c.Bundle }}
	default:
		c.Host, o.Runner = engine.System{}, engine.NoHao{}
	}
	o.Host = c.Host
	c.Shelf.Host = c.Host
	if !f.demo {
		c.Mac = engine.ReadThisMac(context.Background(), c.Host, home)
	}
	o.ThisMac = c.Mac
	return &setup{ctx: c, installer: o}, nil
}

// cacheGiven is --cache when given; hao's default is the same folder otherwise.
func (f *flags) cacheGiven() string {
	if f.ownCache {
		return f.cache
	}
	return ""
}

// build makes the app at a screen.
func build(su *setup, start int, splash bool) (*app.Model, *app.Installer) {
	inst := app.NewInstaller(su.installer, su.ctx)
	scr := []app.Screen{app.NewHome(), app.NewImage(), app.NewImages(), inst, app.NewNetBoot(), app.NewCheck(), app.NewTools(), app.NewRelease(), app.NewLayers(), app.NewThemes(), app.NewSettings()}
	return app.New(app.Options{Ctx: su.ctx, Screens: scr, Start: start, Splash: splash, PrefsPath: app.PrefsPath(), Title: "hao"}), inst
}

// open runs the app at a screen, or prints it for --snapshot.
func (f *flags) open(cmd *cobra.Command, start int, disk string, splash bool) error {
	su, err := f.setup()
	if err != nil {
		return err
	}
	su.installer.Disk = disk
	if f.snapshot != "" {
		su.installer.Tick = 0
		su.ctx.Motion = false
		w, h, ok := size(f.snapshot)
		if !ok {
			exitCode = exitUsage
			return errors.New("--snapshot wants WxH, e.g. 156x41")
		}
		m, _ := build(su, start, false)
		snapshot(m, w, h, f.press, f.events)
		fmt.Fprintln(cmd.OutOrStdout(), m.Render())
		return nil
	}
	if !isTTY() {
		exitCode = exitUsage
		return errors.New("the hao app needs a terminal; run it in Terminal (doctor and themes --list print in a pipe)")
	}
	m, inst := build(su, start, splash && !f.noSplash)
	if _, err := tea.NewProgram(m, tea.WithContext(cmd.Context())).Run(); err != nil && !errors.Is(err, tea.ErrInterrupted) && !errors.Is(err, tea.ErrProgramKilled) {
		exitCode = exitFailed
		return fmt.Errorf("the screen failed: %v", err)
	}
	end := inst.Model().End()
	card(cmd.OutOrStdout(), su.ctx.S, end)
	exitCode = end.Code
	return nil
}

// doctorPlain is hao doctor in a pipe: one line per check, exit 5 when one fails.
func (f *flags) doctorPlain(w io.Writer) error {
	su, err := f.setup()
	if err != nil {
		return err
	}
	c := su.ctx
	s := c.S
	fails := 0
	for _, sp := range engine.Doctor(c.Host, c.Release, c.Top, c.Cache, c.Mac.FreeBytes, f.online, c.Term) {
		r := sp.Run(context.Background())
		mark := s.Mark(r.State)
		line := fmt.Sprintf("%s %-10s %s", mark, r.Name, r.Detail)
		if r.Fix != "" {
			line += s.Muted.Render("  → " + r.Fix)
		}
		lipgloss.Fprintln(w, line)
		if r.State == engine.Fail {
			fails++
		}
	}
	if fails > 0 {
		exitCode = exitRefused
		return fmt.Errorf("%d of the checks stop the installer", fails)
	}
	return nil
}

func listThemes(w io.Writer) {
	for _, th := range theme.All() {
		sw := ""
		for _, o := range th.Origins {
			sw += lipgloss.NewStyle().Foreground(lipgloss.Color(o)).Render("■")
		}
		name := lipgloss.NewStyle().Foreground(lipgloss.Color(th.Tokens.Accent)).Bold(true).Render(fmt.Sprintf("%-18s", th.ID))
		lipgloss.Fprintln(w, sw+"  "+name+fmt.Sprintf("%-10s", th.Kind)+th.Blurb)
	}
}

// snapshot runs commands the way Bubble Tea would and feeds their messages back until none are left, so a
// snapshot shows the screen after scans and checks. Timers that re-arm themselves (blink, the clock) are dropped.
func snapshot(m *app.Model, w, h int, presses string, events int) {
	budget := events
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	drive := func(cmd tea.Cmd) {
		queue := []tea.Cmd{cmd}
		for steps := 0; len(queue) > 0 && budget != 0 && steps < 20000; steps++ {
			c := queue[0]
			queue = queue[1:]
			if c == nil {
				continue
			}
			msg := c()
			if batch, ok := msg.(tea.BatchMsg); ok {
				queue = append(queue, batch...)
				continue
			}
			t := fmt.Sprintf("%T", msg)
			if msg == nil || strings.HasPrefix(t, "cursor.") || t == "app.animMsg" || t == "spinner.TickMsg" || t == "stopwatch.TickMsg" || t == "progress.FrameMsg" || t == "app.toastDone" {
				continue
			}
			if t == "ui.eventMsg" && budget > 0 {
				budget--
			}
			_, next := m.Update(msg)
			queue = append(queue, next)
		}
	}
	drive(m.Init())
	for _, k := range strings.Split(presses, ",") {
		for _, msg := range keyMsgs(strings.TrimSpace(k)) {
			_, cmd := m.Update(msg)
			drive(cmd)
		}
	}
}

// keyMsgs is one --press token as key presses.
func keyMsgs(k string) []tea.Msg {
	named := map[string]tea.Key{
		"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown},
		"left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight}, "tab": {Code: tea.KeyTab}, "shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift},
		"ctrl+k": {Code: 'k', Mod: tea.ModCtrl}, "ctrl+t": {Code: 't', Mod: tea.ModCtrl}, "space": {Code: tea.KeySpace, Text: " "},
	}
	if k == "" {
		return nil
	}
	if key, ok := named[k]; ok {
		return []tea.Msg{tea.KeyPressMsg(key)}
	}
	var out []tea.Msg
	for _, r := range strings.TrimPrefix(k, "=") {
		out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return out
}

// card is what stays in the terminal after the alternate screen closes: the outcome and its rows.
// card prints how the run ended into the terminal's scrollback: the one outcome card, as the app drew it.
func card(w io.Writer, s style.Styles, o engine.Outcome) {
	if o.Title == "" {
		return
	}
	width := 100
	if cw, _, err := term.GetSize(os.Stdout.Fd()); err == nil && cw > 20 {
		width = min(cw, 100)
	}
	lipgloss.Fprintln(w, strings.Join(s.Card(o, width), "\n"))
}

func size(s string) (int, int, bool) {
	a, b, found := strings.Cut(strings.ToLower(s), "x")
	w, e1 := strconv.Atoi(a)
	h, e2 := strconv.Atoi(b)
	return w, h, found && e1 == nil && e2 == nil && w > 0 && h > 0
}

func utf8() bool {
	for _, v := range []string{os.Getenv("LC_ALL"), os.Getenv("LC_CTYPE"), os.Getenv("LANG")} {
		if v != "" {
			u := strings.ToUpper(v)
			return strings.Contains(u, "UTF-8") || strings.Contains(u, "UTF8")
		}
	}
	return true
}

func profileName() string {
	switch {
	case os.Getenv("NO_COLOR") != "":
		return "no colour"
	case os.Getenv("COLORTERM") == "truecolor" || os.Getenv("COLORTERM") == "24bit":
		return "true colour"
	case strings.Contains(os.Getenv("TERM"), "256"):
		return "256 colours"
	}
	return "16 colours"
}

func besideExecutable(name string) string {
	exe, err := os.Executable()
	if err != nil {
		return name
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), name)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// findTop is the hao tree holding tools/hao/data: the kit beside the executable (a release's hao-VERSION folder),
// else from the working folder upward, then from the executable's.
func findTop() string {
	if kit := besideExecutable("kit"); exists(filepath.Join(kit, "tools", "hao", "data", "names.json")) {
		return kit
	}
	starts := []string{}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	starts = append(starts, filepath.Dir(besideExecutable("x")))
	for _, d := range starts {
		for {
			if _, err := os.Stat(filepath.Join(d, "tools", "hao", "data", "names.json")); err == nil {
				return d
			}
			up := filepath.Dir(d)
			if up == d {
				break
			}
			d = up
		}
	}
	return "."
}
