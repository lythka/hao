package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Images keeps the macOS 27 images this Mac has built: each one is a bundle folder (the one format the USB
// installer, the SSD and the NetBoot server carry) in the home folder's hao-images or at the top of a drive, remembered across
// launches with the profile that built it. From here an image is built (hao build-image, streamed, its layers lit
// as the assembler lays them), rebuilt in place, checked chunk by chunk, put on a USB installer, served over NetBoot
// or deleted.
type Images struct {
	list   []engine.Image
	places []engine.Where // where an image can go: this Mac and the external drives, from the last scan
	sel    int
	pane   int // 0 the list, 1 the image
	gen    int // the scan in flight: older results are dropped
	read   bool

	ask     *huh.Form // the questions before a build
	q       buildAnswers
	del     *huh.Form // the typed name before a delete
	typed   string
	run     *HaoRun
	kind    string // "build" or "verify"
	job     buildJob
	seen    int  // run events already read
	settled bool // the run's end has been read
	steps   []engine.State
	layer   int // the layer being laid, -1 before the assembly
	laid    int // layers finished
	failed  bool
	armed   bool // ctrl+c pressed once during a build
	rise    Spring
}

type buildAnswers struct {
	name, where, cache, then string
}

// buildJob is a build as it was asked: where the bundle is made and where it ends up.
type buildJob struct {
	name, root, made, final string
	replace, dry            bool
	rec                     engine.ImageRec
}

// buildSteps are hao build-image's steps for a bundle (builder.STEPS['build-image-bundle']).
var buildSteps = []string{"Prepare the kit", "Assemble the image on this Mac", "Keep the reusable parts", "Make the image bundle"}

type (
	imagesMsg struct {
		gen    int
		places []engine.Where
		list   []engine.Image
	}
	imgAuthMsg struct{ err error }
)

func NewImages() *Images { return &Images{layer: -1, rise: NewSpring(0)} }

func (im *Images) Title() string { return "Images" }
func (im *Images) Typing() bool  { return im.ask != nil || im.del != nil }
func (im *Images) Animating() bool {
	return im.run.Running() || im.rise.Pos != im.rise.To
}
func (im *Images) AtStart() bool {
	return im.pane == 0 && im.ask == nil && im.del == nil && !im.building()
}
func (im *Images) OwnsQuit() {}

func (im *Images) Panes() int { return 2 }
func (im *Images) Pane() int  { return im.pane }
func (im *Images) SetPane(_ *Ctx, i int) {
	im.pane = i
}

func (im *Images) Init(c *Ctx) tea.Cmd { return im.scan(c) }

// building is a build on screen: running, or its outcome until it is put away.
func (im *Images) building() bool { return im.run != nil && im.kind == "build" }

func (im *Images) scan(c *Ctx) tea.Cmd {
	im.gen++
	gen, shelf := im.gen, c.Shelf
	if shelf == nil {
		return nil
	}
	return func() tea.Msg {
		places, list := shelf.Scan()
		return imagesMsg{gen, places, list}
	}
}

func (im *Images) cur() *engine.Image {
	if im.sel >= 0 && im.sel < len(im.list) {
		return &im.list[im.sel]
	}
	return nil
}

// Stop: the first ctrl+c during a build asks, the second stops it (hao is ended; the half-made bundle stays out of
// the list, the image it would replace is untouched).
func (im *Images) Stop(c *Ctx) tea.Cmd {
	if !im.run.Running() {
		return nil
	}
	if !im.armed {
		im.armed = true
		return Toast("warn", "press ctrl+c again to stop the "+im.kind+"; nothing it would replace is touched")
	}
	im.run.Stop()
	return Toast("warn", "stopped")
}

func (im *Images) Status() *tea.ProgramStatus {
	if !im.building() {
		return nil
	}
	st := &tea.ProgramStatus{App: "hao", Title: "Build " + im.job.name}
	switch {
	case im.run.Running():
		st.State = tea.ProgramStateWorking
	case im.run.End != nil && engine.OutcomeOf(im.run.End).OK:
		st.State, st.Message = tea.ProgramStateDone, "image ready: "+im.job.name
	default:
		st.State, st.Message = tea.ProgramStateError, "the build stopped"
	}
	return st
}

func (im *Images) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	if mine, cmd := im.run.Update(msg); mine {
		return tea.Batch(cmd, im.absorb(c))
	}
	switch msg := msg.(type) {
	case animMsg:
		im.rise.Step(c.Motion)
		return nil
	case imagesMsg:
		if msg.gen != im.gen {
			return nil
		}
		im.list, im.places, im.read = msg.list, msg.places, true
		im.sel = max(0, min(im.sel, len(im.list)-1))
		return nil
	case imgAuthMsg:
		if msg.err != nil {
			return Toast("warn", "no administrator password: nothing was built")
		}
		return im.stream(c)
	}
	if im.ask != nil {
		return im.asking(c, msg)
	}
	if im.del != nil {
		return im.deleting(c, msg)
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	if im.building() {
		switch k.String() {
		case "esc", "enter":
			if !im.run.Running() {
				im.run = nil
				return im.scan(c)
			}
		case "q":
			if im.run.Running() {
				return Toast("warn", "a build is running: ctrl+c stops it")
			}
			return func() tea.Msg { return QuitMsg{} }
		case "up", "k":
			im.run.Scroll++
		case "down", "j":
			im.run.Scroll = max(0, im.run.Scroll-1)
		}
		return nil
	}
	if im.run.Running() && strings.Contains("nrvdf", k.String()) && k.String() != "" {
		return Toast("warn", "a check is running")
	}
	img := im.cur()
	switch k.String() {
	case "q":
		return func() tea.Msg { return QuitMsg{} }
	case "up", "k":
		im.sel = max(0, im.sel-1)
	case "down", "j":
		im.sel = min(len(im.list)-1, im.sel+1)
	case "right", "l", "enter":
		if im.pane == 0 && img != nil {
			im.pane = 1
		}
	case "left", "h":
		im.pane = 0
	case "esc":
		if im.pane == 1 {
			im.pane = 0
			return func() tea.Msg { return nil }
		}
	case "g":
		return im.scan(c)
	case "n":
		return im.askBuild(c, nil)
	case "r":
		if img == nil {
			return nil
		}
		return im.askBuild(c, img)
	case "v":
		if img == nil || !img.Present {
			return Toast("warn", "no bundle there to check")
		}
		return im.verify(c, img)
	case "d", "f":
		if img == nil {
			return nil
		}
		if !img.Present { // a record whose folder is gone: forget it, nothing to delete
			if c.Shelf != nil {
				_ = c.Shelf.Drop(img.Path)
			}
			return tea.Batch(im.scan(c), Toast("ok", "forgot "+img.Name))
		}
		im.typed = ""
		want := img.Name
		im.del = huh.NewForm(huh.NewGroup(huh.NewInput().Title("Delete " + want + "?").
			Description("Everything in " + tildePath(img.Path) + " is removed (" + gb(img.Bytes) + "). Type its name to delete it.").
			Value(&im.typed).Validate(func(s string) error {
			if s != want {
				return fmt.Errorf("type %s exactly", want)
			}
			return nil
		}))).WithTheme(c.S.Huh()).WithShowHelp(true)
		return im.del.Init()
	case "i":
		if img == nil || !img.Present {
			return Toast("warn", "choose an image that is here")
		}
		if c.Bundle == img.Path {
			c.Bundle = ""
			return Toast("ok", "the USB installer carries the installation files again")
		}
		c.Bundle = img.Path
		return tea.Batch(Go(ScreenInstaller), Toast("ok", "the USB installer will carry "+img.Name))
	case "s":
		if img == nil || !img.Present {
			return Toast("warn", "choose an image that is here")
		}
		if m := img.Info["model"]; m != "" && m != "MacBookPro9,2" {
			return Toast("warn", "NetBoot serves MacBookPro9,2 images only; this one is for "+m)
		}
		for _, p := range c.NetImages {
			if p == img.Path {
				return Go(ScreenNetBoot)
			}
		}
		c.NetImages = append(c.NetImages, img.Path)
		return tea.Batch(Go(ScreenNetBoot), Toast("ok", "NetBoot offers "+img.Name))
	}
	return nil
}

// askBuild asks for a new image (FROM nil: Configure's choice) or a rebuild of FROM.
func (im *Images) askBuild(c *Ctx, from *engine.Image) tea.Cmd {
	if c.Shelf == nil {
		return Toast("warn", "no place to keep images")
	}
	places := im.places
	if len(places) == 0 {
		places = []engine.Where{{Label: "this Mac", Path: filepath.Join(c.Shelf.Home, "hao-images")}}
	}
	im.q = buildAnswers{where: places[0].Path, cache: "rebuilt", then: "build"}
	var fields []huh.Field
	if from == nil {
		k := c.Comp
		dev := false
		for _, n := range k.Chosen() {
			dev = dev || k.Cat.ByID[n].Layer == "dev"
		}
		build := ""
		if c.Release != nil {
			build = c.Release.GoldenBuild
		}
		taken := map[string]bool{}
		for _, i := range im.list {
			taken[i.Name] = true
		}
		im.q.name = engine.UniqueImageName(engine.SuggestImageName(dev, k.Model.ID, build), func(n string) bool { return taken[n] })
		var opts []huh.Option[string]
		for _, p := range places {
			opts = append(opts, huh.NewOption(p.Label+"  "+tildePath(p.Path), p.Path))
		}
		fields = append(fields,
			huh.NewInput().Title("Name").Description("letters, digits and . _ , + -; NetBoot shows it as it is").
				Value(&im.q.name).Validate(func(s string) error {
				if why := engine.ImageNameProblem(s); why != "" {
					return fmt.Errorf("%s", why)
				}
				if taken[s] {
					return fmt.Errorf("an image is already called %s: rebuild it with r, or choose another name", s)
				}
				return nil
			}),
			huh.NewSelect[string]().Title("Where it goes").Options(opts...).Value(&im.q.where))
	} else {
		im.q.name, im.q.where = from.Name, filepath.Dir(from.Path)
		if from.SharedCache != "" {
			im.q.cache = from.SharedCache
		}
	}
	fields = append(fields,
		huh.NewSelect[string]().Title("Shared cache").Options(
			huh.NewOption("rebuilt: faster apps; about 55 GB more free space while it builds, and more time", "rebuilt"),
			huh.NewOption("stock: Golden Gate's own; smaller and quicker", "stock")).Value(&im.q.cache),
		huh.NewSelect[string]().Title("Then").Options(
			huh.NewOption("Build it (asks for your password once)", "build"),
			huh.NewOption("Show the plan only: nothing is built", "plan")).Value(&im.q.then))
	im.job = buildJob{replace: from != nil}
	if from != nil {
		im.job.rec = from.ImageRec
	}
	im.ask = huh.NewForm(huh.NewGroup(fields...)).WithTheme(c.S.Huh()).WithShowHelp(true)
	return im.ask.Init()
}

func (im *Images) asking(c *Ctx, msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok && k.String() == "esc" {
		im.ask = nil
		return Toast("ok", "nothing was built")
	}
	f, cmd := im.ask.Update(msg)
	im.ask = f.(*huh.Form)
	switch im.ask.State {
	case huh.StateAborted:
		im.ask = nil
		return Toast("ok", "nothing was built")
	case huh.StateCompleted:
		im.ask = nil
		return im.begin(c)
	}
	return cmd
}

func (im *Images) deleting(c *Ctx, msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok && k.String() == "esc" {
		im.del = nil
		return Toast("ok", "nothing was deleted")
	}
	f, cmd := im.del.Update(msg)
	im.del = f.(*huh.Form)
	switch im.del.State {
	case huh.StateAborted:
		im.del = nil
		return Toast("ok", "nothing was deleted")
	case huh.StateCompleted:
		im.del = nil
		img := im.cur()
		if img == nil || im.typed != img.Name {
			return Toast("warn", "nothing was deleted")
		}
		if c.Demo {
			return Toast("warn", "demo: nothing was deleted")
		}
		if err := os.RemoveAll(img.Path); err != nil {
			return Toast("fail", "it could not be deleted: "+err.Error())
		}
		if c.Shelf != nil {
			_ = c.Shelf.Drop(img.Path)
		}
		if c.Bundle == img.Path {
			c.Bundle = ""
		}
		return tea.Batch(im.scan(c), Toast("ok", "deleted "+img.Name))
	}
	return cmd
}

// begin settles the job: which profile, the folder hao makes (NAME.new beside the old one for a rebuild), then
// asks for the password unless only the plan is wanted.
func (im *Images) begin(c *Ctx) tea.Cmd {
	j := &im.job
	j.name, j.root, j.dry = im.q.name, im.q.where, im.q.then == "plan"
	j.final = filepath.Join(j.root, j.name)
	j.made = j.final
	if j.replace {
		j.made = j.final + ".new"
	}
	profile := j.rec.Profile
	if _, err := os.Stat(profile); profile == "" || err != nil {
		path, err := c.Comp.Save()
		if err != nil {
			return Toast("fail", "the profile could not be saved: "+err.Error())
		}
		profile = path
		j.rec.Model, j.rec.Packs = c.Comp.Model.ID, c.Comp.Chosen()
		j.rec.Dev = false
		for _, n := range j.rec.Packs {
			j.rec.Dev = j.rec.Dev || c.Comp.Cat.ByID[n].Layer == "dev"
		}
	}
	if !j.dry && !c.Demo {
		kept, err := c.Shelf.KeepProfile(j.name, profile)
		if err != nil {
			return Toast("fail", "the profile could not be kept: "+err.Error())
		}
		profile = kept
	}
	j.rec.Name, j.rec.Path, j.rec.Profile, j.rec.SharedCache = j.name, j.final, profile, im.q.cache
	if c.Release != nil {
		j.rec.Release = c.Release.Version
	}
	if j.dry || c.Demo || !c.HaveHao {
		return im.stream(c)
	}
	cmd := engine.HaoCreate{}.Authorize()
	cmd.Args[len(cmd.Args)-1] = "Administrator password (hao assembles the image): "
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return imgAuthMsg{err} })
}

// args is the build-image command for the job.
func (im *Images) args(c *Ctx) []string {
	j := im.job
	a := []string{"build-image", "--profile", j.rec.Profile, "--to", j.root, "--name", filepath.Base(j.made),
		"--deliver", "none", "--shared-cache", im.q.cache}
	if c.ReleasePath != "" {
		a = append(a, "--release", c.ReleasePath)
	}
	if engine.UnsignedFlag(c.Top, c.ReleasePath) {
		a = append(a, "--unsigned")
	}
	if j.dry {
		a = append(a, "--dry-run")
	}
	return a
}

func (im *Images) stream(c *Ctx) tea.Cmd {
	var cmd tea.Cmd
	im.run, cmd = c.RunHao(im.args(c)...)
	im.run.Hide = hideBuildEvents
	im.kind, im.seen, im.layer, im.laid, im.failed, im.armed, im.settled = "build", 0, -1, 0, false, false, false
	im.steps = make([]engine.State, len(buildSteps))
	im.rise = NewSpring(0)
	im.rise.Aim(float64(len(imageLayers)), c.Motion)
	if im.run.End != nil { // hao is not here
		return tea.Batch(cmd, im.absorb(c))
	}
	return cmd
}

// absorb reads the run's new events: hao's steps, the layer the assembler announces, and the end.
func (im *Images) absorb(c *Ctx) tea.Cmd {
	r := im.run
	if r == nil || im.settled {
		return nil
	}
	for ; im.seen < len(r.Evs); im.seen++ {
		e := r.Evs[im.seen]
		switch e.Name() {
		case "step.start":
			i := int(e.Int("index")) - 1
			if i < 0 || i >= len(im.steps) {
				continue
			}
			if plan, _ := e["plan"].(bool); plan { // a dry run lists the steps it would take: none ran
				im.steps[i], im.job.dry = engine.Waiting, true
				continue
			}
			for k := 0; k < i; k++ {
				if im.steps[k] != engine.Fail {
					im.steps[k] = engine.OK
				}
			}
			im.steps[i] = engine.Active
		case "text":
			if name, ok := engine.StepLayer(e.Str("text")); ok {
				if i := layerIndex(name); i >= 0 {
					im.laid = max(im.laid, i)
					im.layer = i
				}
			}
		}
	}
	if r.End == nil || im.kind != "build" {
		if r.End != nil && im.kind == "verify" {
			return im.verified(c)
		}
		return nil
	}
	im.settled = true // the end is read once
	ok := engine.OutcomeOf(r.End).OK
	for i := range im.steps {
		switch {
		case ok && im.steps[i] == engine.Active:
			im.steps[i] = engine.OK
		case !ok && im.steps[i] == engine.Active:
			im.steps[i] = engine.Fail
		}
	}
	if !ok {
		im.failed = im.layer >= 0
		return Toast("fail", "the build stopped: "+engine.OutcomeOf(r.End).Title)
	}
	if im.layer >= 0 {
		im.laid, im.layer = len(imageLayers), -1
	}
	j := im.job
	if j.dry || c.Demo {
		return Toast("ok", "the plan: nothing was built")
	}
	made := j.made
	if b := r.End.Str("bundle"); b != "" {
		made = b
	}
	if j.replace {
		old := j.final + ".old"
		if err := os.Rename(j.final, old); err != nil && !os.IsNotExist(err) {
			return Toast("fail", "the new image is at "+tildePath(made)+"; the old one could not be moved: "+err.Error())
		}
		if err := os.Rename(made, j.final); err != nil {
			_ = os.Rename(old, j.final)
			return Toast("fail", "the new image is at "+tildePath(made)+": "+err.Error())
		}
		_ = os.RemoveAll(old)
	} else if made != j.final {
		j.final = made
	}
	rec := j.rec
	rec.Path, rec.Built, rec.Verified = j.final, c.Now(), nil
	if c.Shelf != nil {
		if err := c.Shelf.Put(rec); err != nil {
			return Toast("warn", "built, but the list could not be saved: "+err.Error())
		}
	}
	return tea.Batch(im.scan(c), Toast("ok", "image ready: "+j.name), tea.Raw(ansi.Notify("hao: image ready: "+j.name)))
}

// verify runs ssdimg bundle-check on the image: every chunk read again and hashed.
func (im *Images) verify(c *Ctx, img *engine.Image) tea.Cmd {
	if c.Demo {
		return Toast("warn", "demo: nothing was checked")
	}
	tool := filepath.Join(c.Top, "tools", "bin", "ssdimg")
	if _, err := os.Stat(tool); c.Top == "" || err != nil {
		return Toast("warn", "ssdimg is not here: run the app from a hao tree")
	}
	runIDs++
	ctx, cancel := context.WithCancel(context.Background())
	im.run = &HaoRun{ID: runIDs, Args: []string{"ssdimg", "bundle-check", img.Path}, Started: c.Now(), cancel: cancel}
	im.kind, im.seen, im.settled, im.job = "verify", 0, false, buildJob{rec: img.ImageRec, name: img.Name, final: img.Path}
	ch, in := engine.StreamProgram(ctx, []string{tool, "bundle-check", img.Path})
	_ = in.Close()
	return waitEv(im.run.ID, ch)
}

func (im *Images) verified(c *Ctx) tea.Cmd {
	r := im.run
	im.seen = len(r.Evs)
	o := engine.OutcomeOf(r.End)
	text := ""
	for i := len(r.Evs) - 1; i >= 0 && text == ""; i-- {
		text = strings.TrimSpace(r.Evs[i].Line())
	}
	rec := im.job.rec
	rec.Verified = &engine.Verdict{At: c.Now(), OK: o.OK, Text: text}
	if c.Shelf != nil {
		_ = c.Shelf.Put(rec)
	}
	im.run = nil
	if o.OK {
		return tea.Batch(im.scan(c), Toast("ok", "every chunk of "+im.job.name+" checks"))
	}
	return tea.Batch(im.scan(c), Toast("fail", im.job.name+": "+o.Title))
}

// hideBuildEvents are the events the build view draws as steps and layers, not as log rows.
func hideBuildEvents(e engine.Ev) bool {
	switch e.Name() {
	case "step.start", "step.end", "detect", "shared-cache": // drawn as steps; the profile and the cache were asked
		return true
	}
	_, layer := engine.StepLayer(e.Str("text"))
	return layer
}

func (im *Images) Hints(c *Ctx) []style.Hint {
	switch {
	case im.ask != nil || im.del != nil:
		return []style.Hint{{Keys: "enter", Action: "next"}, {Keys: "esc", Action: "cancel", Weight: 1}}
	case im.building() && im.run.Running():
		return []style.Hint{{Keys: "↑↓", Action: "log"}, {Keys: "ctrl+c", Action: "stop", Weight: 1}}
	case im.building():
		return []style.Hint{{Keys: "enter", Action: "back to the images"}}
	}
	h := []style.Hint{{Keys: "n", Action: "new image"}}
	if im.cur() != nil {
		h = append(h, style.Hint{Keys: "r", Action: "rebuild", Weight: 1}, style.Hint{Keys: "v", Action: "check", Weight: 2},
			style.Hint{Keys: "i", Action: "installer", Weight: 2}, style.Hint{Keys: "s", Action: "NetBoot", Weight: 3},
			style.Hint{Keys: "d", Action: "delete", Weight: 4})
	}
	return h
}

func (im *Images) View(c *Ctx, w, h int) []string {
	s := c.S
	if im.building() {
		return im.buildView(c, w, h)
	}
	out := []string{s.Title.Render("Images") + s.Muted.Render("   kept across launches: hao-images in your home folder, and your drives"), ""}
	if im.ask != nil || im.del != nil {
		f := im.ask
		title := "Rebuild " + im.q.name
		if f == nil {
			f, title = im.del, "Delete"
		} else if !im.job.replace {
			title = "New image from Configure: " + c.Comp.Model.ID + fmt.Sprintf(", %d packs", len(c.Comp.Chosen()))
		}
		f.WithWidth(min(w-4, 96))
		lines := strings.Split(f.View(), "\n")
		return append(out, Panel(c, title, "", lines, min(w, 100), 0)...)
	}
	var lw, dw int
	wide := w >= 96
	if wide {
		ws := Ratio(w, 2, 1, 1)
		if w >= 140 {
			ws = Ratio(w, 2, 2, 3)
		}
		lw, dw = ws[0], ws[1]
	} else {
		lw, dw = w, w
	}
	room := h - len(out)
	listLines := im.listRows(c, lw-4)
	detail := im.detailRows(c, dw-4)
	if wide {
		hh := min(room, max(len(listLines), len(detail))+3)
		return append(out, Columns(c, 2, []int{lw, dw},
			Panel(c, paneTitle(c, "Your images", im.pane == 0), fmt.Sprintf("%d", len(im.list)), listLines, lw, hh),
			Panel(c, paneTitle(c, im.detailTitle(), im.pane == 1), "", detail, dw, hh))...)
	}
	out = append(out, Panel(c, paneTitle(c, "Your images", im.pane == 0), fmt.Sprintf("%d", len(im.list)), listLines, w, 0)...)
	out = append(out, "")
	return append(out, Panel(c, paneTitle(c, im.detailTitle(), im.pane == 1), "", detail, w, 0)...)
}

// paneTitle marks the pane that has the keys.
func paneTitle(c *Ctx, title string, focused bool) string {
	if focused {
		return c.S.Glyphs.Focus + " " + title
	}
	return title
}

func (im *Images) detailTitle() string {
	if img := im.cur(); img != nil {
		return img.Name
	}
	return "No image yet"
}

func (im *Images) listRows(c *Ctx, w int) []string {
	p := c.On()
	s := p.S
	if !im.read {
		return []string{p.Spinner() + s.Muted.Render(" looking in your home folder and on your drives")}
	}
	if len(im.list) == 0 {
		return append(wrap("None yet. n builds one from what Configure chose; it goes in hao-images in your home folder, or on a drive.", w, s.Base),
			"", s.Muted.Render("Built with the hao CLI? They show here too."))
	}
	var out []string
	for i, img := range im.list {
		mark := s.Muted.Render("·") // here, not checked yet
		switch {
		case !img.Present:
			mark = glyph(s, engine.Warn)
		case img.Verified != nil && img.Verified.OK:
			mark = glyph(s, engine.OK)
		case img.Verified != nil:
			mark = glyph(s, engine.Fail)
		}
		size := gb(img.Bytes)
		if !img.Present {
			size = "missing"
		}
		tag := ""
		if img.Dev {
			tag = " dev"
		}
		name := ansi.Truncate(img.Name, max(8, w-4-len(tag)-len(size)), "…")
		gap := max(1, w-2-ansi.StringWidth(name)-len(tag)-len(size))
		row := " " + name + tag + strings.Repeat(" ", gap) + size
		if i == im.sel {
			if im.pane == 0 {
				out = append(out, mark+s.Selected.Render(fit(row, w-1, s.Selected)))
			} else {
				out = append(out, mark+s.Title.Render(fit(row, w-1, s.Base)))
			}
			continue
		}
		out = append(out, mark+s.Base.Render(fit(row, w-1, s.Base)))
	}
	return out
}

func (im *Images) detailRows(c *Ctx, w int) []string {
	p := c.On()
	s := p.S
	img := im.cur()
	if img == nil {
		k := c.Comp
		return append(wrap(fmt.Sprintf("A new image takes Configure's choice: %s with %d packs. Change it there first if you want another Mac or other packs.",
			k.Model.ID, len(k.Chosen())), w, s.Base), "", s.Key.Render("n")+s.Muted.Render("  build it"))
	}
	row := func(k, v string) string {
		return label(s, k, 10) + s.Base.Render(ansi.Truncate(v, max(4, w-10), "…"))
	}
	var out []string
	model := img.Model
	if model == "" {
		model = "not recorded"
	}
	out = append(out, row("Mac", model))
	if b := img.Info["macos_build"]; b != "" {
		out = append(out, row("macOS 27", b))
	}
	if img.Present {
		out = append(out, row("Size", gb(img.Bytes)))
	} else {
		out = append(out, label(s, "Size", 10)+s.Warning.Render("the folder is gone"))
	}
	if !img.Built.IsZero() {
		out = append(out, row("Built", img.Built.Format("2 Jan 15:04")+" · "+img.Release))
	} else if img.Known {
		out = append(out, row("Built", "when is not recorded"))
	} else {
		out = append(out, row("Built", "outside the app (the hao CLI)"))
	}
	switch v := img.Verified; {
	case v == nil:
		out = append(out, row("Checked", "not yet: v reads every chunk"))
	case v.OK:
		out = append(out, label(s, "Checked", 10)+glyph(s, engine.OK)+s.Base.Render(" "+v.At.Format("2 Jan 15:04")))
	default:
		out = append(out, label(s, "Checked", 10)+glyph(s, engine.Fail)+s.Base.Render(" "+ansi.Truncate(v.Text, max(4, w-12), "…")))
	}
	if img.SharedCache != "" {
		out = append(out, row("Cache", img.SharedCache))
	}
	if len(img.Packs) > 0 {
		lines := wrap(strings.Join(img.Packs, ", "), w-10, s.Base)
		out = append(out, label(s, "Packs", 10)+lines[0])
		for _, l := range lines[1:] {
			out = append(out, s.Base.Render(strings.Repeat(" ", 10))+l)
		}
	}
	out = append(out, row("Where", tildePath(img.Path)))
	if c.Bundle == img.Path {
		out = append(out, "", glyph(s, engine.OK)+s.Base.Render(" the USB installer carries it"))
	}
	for _, n := range c.NetImages {
		if n == img.Path {
			out = append(out, glyph(s, engine.OK)+s.Base.Render(" NetBoot offers it"))
		}
	}
	if im.run.Running() && im.kind == "verify" {
		out = append(out, "", p.Spinner()+s.Base.Render(" reading every chunk · "+clockSince(c, im.run.Started)))
	}
	out = append(out, "")
	acts := [][2]string{{"r", "rebuild it with the same choice"}, {"v", "read every chunk and check it"},
		{"i", "put it on a USB installer"}, {"s", "serve it over NetBoot (MacBookPro9,2)"}, {"d", "delete it"}}
	if !img.Present {
		acts = [][2]string{{"r", "build it again"}, {"f", "forget it"}}
	}
	for _, a := range acts {
		out = append(out, s.Key.Render(a[0])+s.Muted.Render("  "+a[1]))
	}
	return out
}

// buildView is a build as the layers of the image: hao's four steps, then the stack lighting as the assembler lays
// each layer, the log beside it.
func (im *Images) buildView(c *Ctx, w, h int) []string {
	s := c.S
	r := im.run
	title := "Building " + im.job.name
	if im.job.dry {
		title = "The plan for " + im.job.name
	}
	head := s.Title.Render(title) + s.Muted.Render("   "+clockSince(c, r.Started))
	if r.Running() {
		head += s.Muted.Render(" · ctrl+c stops")
	}
	out := []string{head, ""}
	if r.End != nil {
		out = append(out, r.Card(c, w)...)
		out = append(out, "")
	}
	// hao's steps on one line each.
	for i, n := range buildSteps {
		st := im.steps[i]
		mark := glyph(s, st)
		if st == engine.Active {
			mark = c.Spinner()
		}
		if st == engine.Waiting {
			mark = s.Muted.Render("·")
		}
		out = append(out, mark+s.Base.Render(fmt.Sprintf(" %d  %s", i+1, n)))
	}
	out = append(out, "")
	room := h - len(out) - 1
	stackW := min(32, max(20, w/3))
	tall := room >= len(imageLayers)*2
	drawn := int(im.rise.Pos + 0.5)
	bricks := stack(c, stackW, drawn, -1, tall, func(i int) brick {
		switch {
		case im.failed && i == im.layer:
			return brickFailed
		case i == im.layer && r.Running():
			return brickRunning
		case i < im.laid || (im.layer < 0 && im.laid >= len(imageLayers)):
			return brickBuilt
		}
		return brickWaiting
	})
	lw := w - stackW - 6
	now := "the layers light as the assembler lays them"
	switch {
	case im.layer >= 0:
		now = "now: " + imageLayers[im.layer].name + " · " + imageLayers[im.layer].does
	case im.laid >= len(imageLayers):
		now = "every layer laid"
	}
	if lw < 30 {
		out = append(out, bricks...)
		out = append(out, wrap(now, w, s.Muted)...)
		return out
	}
	logH := max(1, len(bricks)-2)
	right := wrap(now, lw, s.Muted)
	right = append(right, "")
	right = append(right, r.Rows(c, lw, max(1, logH-len(right)), c.Theme.Tokens.BG)...)
	for i := 0; i < max(len(bricks), len(right)) && len(out) < h-1; i++ {
		left, rr := "", ""
		if i < len(bricks) {
			left = bricks[i]
		}
		if i < len(right) {
			rr = right[i]
		}
		out = append(out, fit(left, stackW+4, s.Base)+s.Base.Render("  ")+rr)
	}
	return append(out, legend(c))
}
