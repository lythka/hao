package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	lglist "charm.land/lipgloss/v2/list"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// NetBoot is `hao create-installer --netboot`: the installer served from this Mac over an Ethernet cable, no
// drive. The screen checks the cable and the Mac, offers the images chosen in Images (or a folder picked with huh's
// file picker), runs the dry run in place, and serves: the password is asked once with the terminal handed over,
// then hao runs in the app. When the MacBook Pro asks for an image, the six-digit code its screen shows appears here
// and y or n answers it (the server reads the answer on its input).
type NetBoot struct {
	links  []engine.Link
	pick   *huh.Form
	picked string
	run    *HaoRun
	serve  bool           // the run is the server, not the dry run
	in     io.WriteCloser // the server's input: the answer to the code
	code   string         // the code waiting for an answer
	who    string         // who asks
	seen   int
	armed  bool
}

func NewNetBoot() *NetBoot { return &NetBoot{} }

type (
	linksMsg   []engine.Link
	netAuthMsg struct{ err error }
)

func (n *NetBoot) Title() string   { return "NetBoot" }
func (n *NetBoot) Typing() bool    { return n.pick != nil }
func (n *NetBoot) Animating() bool { return n.run.Running() }
func (n *NetBoot) OwnsQuit()       {}

func (n *NetBoot) Init(c *Ctx) tea.Cmd { return n.probe(c) }

func (n *NetBoot) probe(c *Ctx) tea.Cmd {
	return func() tea.Msg { return linksMsg(engine.Ethernet(context.Background(), c.Host)) }
}

// args is the command hao runs: the release beside the app, each image chosen.
func (n *NetBoot) args(c *Ctx, dry bool) []string {
	a := []string{"create-installer", "--netboot"}
	if c.ReleasePath != "" {
		a = append(a, "--release", c.ReleasePath)
	}
	if engine.UnsignedFlag(c.Top, c.ReleasePath) {
		a = append(a, "--unsigned")
	}
	for _, b := range c.NetImages {
		a = append(a, "--bundle", b)
	}
	if dry {
		a = append(a, "--dry-run")
	}
	return a
}

func (n *NetBoot) cable() (engine.Link, bool) {
	for _, l := range n.links {
		if l.Active {
			return l, true
		}
	}
	return engine.Link{}, false
}

// Stop: during serving the first ctrl+c asks, the second ends the server (an interrupt, as in a terminal).
func (n *NetBoot) Stop(c *Ctx) tea.Cmd {
	if !n.run.Running() {
		return nil
	}
	if !n.armed {
		n.armed = true
		return Toast("warn", "press ctrl+c again to stop serving")
	}
	n.run.Stop()
	return Toast("warn", "stopping the server")
}

func (n *NetBoot) Status() *tea.ProgramStatus {
	if !n.serve || n.run == nil {
		return nil
	}
	st := &tea.ProgramStatus{App: "hao", Title: "NetBoot"}
	switch {
	case n.code != "":
		st.State, st.Message = tea.ProgramStateBlocked, "the MacBook Pro shows a code: check it"
	case n.run.Running():
		st.State = tea.ProgramStateWorking
	default:
		return nil
	}
	return st
}

// codeLine is the six-digit code as netboot-server.py prints it (sas: "123 456"), alone on its line.
var codeLine = regexp.MustCompile(`^\s*(\d{3} \d{3})\s*$`)

// absorb reads the server's new lines: who asks, and the code to check.
func (n *NetBoot) absorb() tea.Cmd {
	if n.run == nil {
		return nil
	}
	fresh := false
	for ; n.seen < len(n.run.Evs); n.seen++ {
		t := n.run.Evs[n.seen].Str("text")
		if m := codeLine.FindStringSubmatch(t); m != nil {
			n.code, fresh = m[1], true
			continue
		}
		if i := strings.Index(t, " asks for "); i >= 0 {
			n.who = strings.TrimSpace(t[:i])
		}
	}
	if n.run.End != nil {
		n.code, n.in = "", nil
	}
	if fresh && n.code != "" {
		return tea.Raw("\a") // the terminal's bell: the other Mac waits for an answer
	}
	return nil
}

func (n *NetBoot) answer(yes bool) tea.Cmd {
	if n.in == nil || n.code == "" {
		return nil
	}
	word := "no\n"
	if yes {
		word = "yes\n"
	}
	if _, err := io.WriteString(n.in, word); err != nil {
		return Toast("fail", "the answer could not be sent: "+err.Error())
	}
	n.code = ""
	if yes {
		return Toast("ok", "confirmed: the MacBook Pro may pull the image")
	}
	return Toast("ok", "refused: nothing is sent")
}

func (n *NetBoot) start(c *Ctx) tea.Cmd {
	n.run.Stop()
	n.serve, n.seen, n.code, n.who, n.armed = true, 0, "", "", false
	runIDs++
	ctx, cancel := context.WithCancel(context.Background())
	args := n.args(c, false)
	n.run = &HaoRun{ID: runIDs, Args: args, Started: c.Now(), cancel: cancel}
	var ch <-chan engine.Ev
	ch, n.in = c.Hao.StreamIn(ctx, args...)
	return waitEv(n.run.ID, ch)
}

func (n *NetBoot) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	if mine, cmd := n.run.Update(msg); mine {
		return tea.Batch(cmd, n.absorb())
	}
	if n.pick != nil {
		if k, ok := msg.(tea.KeyPressMsg); ok && k.String() == "esc" {
			n.pick = nil
			return nil
		}
		f, cmd := n.pick.Update(msg)
		n.pick = f.(*huh.Form)
		if n.pick.State == huh.StateCompleted {
			n.pick = nil
			for _, p := range c.NetImages {
				if p == n.picked {
					return nil
				}
			}
			c.NetImages = append(c.NetImages, n.picked)
			return Toast("ok", "NetBoot offers "+tildePath(n.picked))
		}
		return cmd
	}
	switch msg := msg.(type) {
	case linksMsg:
		n.links = msg
	case netAuthMsg:
		if msg.err != nil {
			return Toast("warn", "no administrator password: nothing is served")
		}
		return n.start(c)
	case tea.KeyPressMsg:
		ks := msg.String()
		if n.serve && n.run.Running() {
			switch ks {
			case "y":
				return n.answer(true)
			case "n":
				return n.answer(false)
			case "up", "k":
				n.run.Scroll++
			case "down", "j":
				n.run.Scroll = max(0, n.run.Scroll-1)
			case "q":
				return Toast("warn", "the server is running: ctrl+c stops it")
			}
			return nil
		}
		switch ks {
		case "q":
			return func() tea.Msg { return QuitMsg{} }
		case "d":
			n.run.Stop()
			var cmd tea.Cmd
			n.run, cmd = c.RunHao(n.args(c, true)...)
			n.serve = false
			return cmd
		case "b":
			home, _ := os.UserHomeDir()
			n.picked = ""
			n.pick = huh.NewForm(huh.NewGroup(huh.NewFilePicker().Title("The image folder hao build-image made").
				Description("an ssdimg bundle, or a folder of them").DirAllowed(true).FileAllowed(false).
				CurrentDirectory(home).Height(12).Value(&n.picked))).WithTheme(c.S.Huh()).WithShowHelp(true)
			return n.pick.Init()
		case "x":
			c.NetImages = nil
			return Toast("ok", "no image: the MacBook Pro builds its own")
		case "i":
			return Go(ScreenImages)
		case "r":
			return n.probe(c)
		case "c":
			line := c.Hao.Line(n.args(c, false)...)
			return tea.Batch(tea.SetClipboard(line), Toast("ok", "copied: "+line))
		case "esc":
			if n.run != nil && !n.run.Running() {
				n.run, n.serve = nil, false
				return func() tea.Msg { return nil }
			}
		case "enter":
			if n.serve && n.run != nil { // the served card: back to the plan
				n.run, n.serve = nil, false
				return nil
			}
			if c.Demo {
				return Toast("warn", "demo: serving needs the password, root and a cable; nothing was served")
			}
			if !c.HaveHao {
				return Toast("warn", "hao is not here to serve")
			}
			cmd := engine.HaoCreate{}.Authorize()
			cmd.Args[len(cmd.Args)-1] = "Administrator password (hao serves the installer over the cable): "
			return tea.ExecProcess(cmd, func(err error) tea.Msg { return netAuthMsg{err} })
		}
	}
	return nil
}

func (n *NetBoot) Hints(c *Ctx) []style.Hint {
	switch {
	case n.pick != nil:
		return []style.Hint{{Keys: "↑↓", Action: "move"}, {Keys: "enter", Action: "open, choose", Weight: 1}, {Keys: "esc", Action: "cancel", Weight: 2}}
	case n.serve && n.run.Running() && n.code != "":
		return []style.Hint{{Keys: "y", Action: "the code matches"}, {Keys: "n", Action: "it does not", Weight: 1}, {Keys: "ctrl+c", Action: "stop", Weight: 3}}
	case n.serve && n.run.Running():
		return []style.Hint{{Keys: "↑↓", Action: "log"}, {Keys: "ctrl+c", Action: "stop serving", Weight: 1}}
	case n.serve && n.run != nil:
		return []style.Hint{{Keys: "enter", Action: "back"}}
	}
	return []style.Hint{{Keys: "enter", Action: "serve"}, {Keys: "d", Action: "dry run", Weight: 1}, {Keys: "i", Action: "choose images", Weight: 2},
		{Keys: "b", Action: "a folder", Weight: 3}, {Keys: "x", Action: "no image", Weight: 3}, {Keys: "c", Action: "copy the command", Weight: 4},
		{Keys: "r", Action: "look for the cable", Weight: 5}}
}

func (n *NetBoot) View(c *Ctx, w, h int) []string {
	s := c.S
	out := []string{s.Title.Render("Install over an Ethernet cable") + s.Muted.Render("   MacBookPro9,2 · ") + s.Warning.Render("not yet tested on hardware"), ""}
	if n.serve && n.run != nil {
		return append(out, n.serving(c, w, h-len(out))...)
	}
	// Three tiles: the cable, the Mac, the image.
	cable, live := n.cable()
	cableV, cableS, cableK := "no live port", "connect the cable to the MacBook Pro", "warn"
	switch {
	case live:
		cableV, cableS, cableK = cable.Port, cable.Device+" · "+cable.Media, "ok"
	case n.links == nil:
		cableV, cableS, cableK = "looking", "", ""
	}
	model := c.Comp.Model.ID
	macS, macK := "proven", "ok"
	if model != "MacBookPro9,2" {
		macS, macK = "NetBoot serves only the MacBookPro9,2", "fail"
	}
	imgV, imgS := "built on the MacBook Pro", "it downloads from this Mac · i chooses built images"
	switch len(c.NetImages) {
	case 0:
	case 1:
		imgV, imgS = filepath.Base(c.NetImages[0]), tildePath(c.NetImages[0])
	default:
		var names []string
		for _, p := range c.NetImages {
			names = append(names, filepath.Base(p))
		}
		imgV, imgS = strings.Join(names, ", "), "the MacBook Pro chooses one"
	}
	tw := Split(w, 3, 2)
	out = append(out, Columns(c, 2, tw,
		Tile(c, "Cable", cableV, cableS, cableK, tw[0]),
		Tile(c, "For", model, macS, macK, tw[1]),
		Tile(c, "Image", imgV, imgS, "info", tw[2]))...)
	out = append(out, "")
	if n.pick != nil {
		n.pick.WithWidth(min(w, 90))
		return append(out, strings.Split(n.pick.View(), "\n")...)
	}
	// How it goes, as a Lip Gloss list numbered by the library, and the command beside it.
	p := c.On()
	steps := lglist.New(
		"Connect an Ethernet cable from this Mac to the MacBook Pro (an adapter works).",
		"Press enter: your password once, then this Mac waits for the MacBook Pro.",
		"Restart the MacBook Pro holding N. Choose Install macOS Golden Gate, the image and the disk, and click Install.",
		"When the MacBook Pro shows a code, this screen shows one too: y if they match. This Mac only offers files, read-only.",
	).Enumerator(lglist.Arabic).EnumeratorStyle(p.S.Focus.PaddingRight(1)).ItemStyle(p.S.Base)
	sw := Ratio(w, 2, 3, 2)
	stepLines := strings.Split(lipgloss.NewStyle().Width(sw[0]-4).Render(steps.String()), "\n")
	cmdLines := strings.Split(p.S.Key.Width(sw[1]-4).Render(c.Hao.Line(n.args(c, false)...)), "\n")
	cmdLines = append(append(cmdLines, ""), wrap("d shows the plan first; nothing is served", sw[1]-4, p.S.Muted)...)
	hh := max(len(stepLines), len(cmdLines)) + 3
	out = append(out, Columns(c, 2, sw,
		Panel(c, "How it goes", "", strings.Split(p.S.Ground(strings.Join(stepLines, "\n"), sw[0]-4, len(stepLines), c.Theme.Tokens.Surface), "\n"), sw[0], hh),
		Panel(c, "The command", "", cmdLines, sw[1], hh))...)
	if n.run != nil {
		out = append(out, "")
		body := n.run.Card(p, w-4)
		body = append(body, n.run.Rows(p, w-4, max(1, h-len(out)-len(body)-4), c.Theme.Tokens.Surface)...)
		out = append(out, Panel(c, "Dry run", c.Hao.Line(n.run.Args...), body, w, 0)...)
	}
	return out
}

// serving is the server at work: the code to check when one waits, then hao's lines.
func (n *NetBoot) serving(c *Ctx, w, h int) []string {
	p := c.On()
	var out []string
	if n.code != "" {
		who := n.who
		if who == "" {
			who = "The MacBook Pro"
		}
		lines := append(wrap(who+" asks for macOS 27. Its screen shows a code.", min(w, 76)-4, p.S.Base), "",
			p.S.Focus.Render("    "+n.code), "",
			p.S.Base.Render("Same code: ")+p.S.Key.Render("y")+p.S.Base.Render(" sends the image.  ")+
				p.S.Key.Render("n")+p.S.Base.Render(" refuses."))
		out = append(out, Panel(c, "Check the code", "", lines, min(w, 76), 0)...)
		out = append(out, "")
	}
	body := n.run.Card(p, w-4)
	body = append(body, n.run.Rows(p, w-4, max(1, h-len(out)-len(body)-4), c.Theme.Tokens.Surface)...)
	title := "Serving"
	if !n.run.Running() {
		title = "Served"
	}
	return append(out, Panel(c, title, clockSince(c, n.run.Started), body, w, 0)...)
}
