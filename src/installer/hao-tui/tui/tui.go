// Package tui is the hao app's screen: one Bubble Tea model over one job. It knows the job only through package work's
// events, and the rest of the engine through the small interfaces below. DESIGN.md is its design.
package tui

import (
	"context"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Task is a job that is ready to begin, and the words around it. Making one does no IO: the IO is in Work.
type Task struct {
	Plan work.Plan
	Work func(*work.Run) error
	// Leaves says what stopping the job now would leave behind. The question before leaving shows it.
	Leaves func(*work.Board) string
	Done   Result
}

// Result is what the screen says when a job has succeeded.
type Result struct {
	Title string       // "The USB installer is ready"
	Facts []engine.Row // what was made
	Next  []string     // what to do now, in order
}

// Choices are the answers of the Make flow.
type Choices struct {
	Mac   engine.Choice
	Drive engine.Drive
	Image *engine.Image // the finished image the installer carries, or nil for the installation files
}

// Brief is what the Plan screen shows before anything happens.
type Brief struct {
	Mac, MacOS string
	Files      int   // still to download
	Download   int64 // their bytes
	Need, Free int64 // free space on this Mac
	Minutes    int   // of work after the downloads; 0 when it is not known
	Statement  string
	Checks     []engine.Check // every check; only the problems are shown
	Target     work.Target    // the drive as it is now: what is confirmed, and compared before it is erased
}

// Preview is what the stack shows while the questions are asked: the layers, and what is downloaded for each.
type Preview struct {
	Plan  work.Plan
	Bytes map[work.LayerID]int64
}

// PreviewOf counts the downloads of PLAN in their layers. SIZE is a step's bytes.
func PreviewOf(plan work.Plan, size func(work.StepID) int64) Preview {
	p := Preview{plan, map[work.LayerID]int64{}}
	for _, s := range plan.Steps {
		if s.ID.IsDownload() {
			p.Bytes[s.Layer] += size(s.ID)
		}
	}
	return p
}

// Installer is the Make flow's side of the engine.
type Installer interface {
	// Preview is the installer before it is made. It does no IO.
	Preview() Preview
	// Macs are the answers to the first question. It does no IO.
	Macs() []engine.Choice
	// Drives are the external drives, each with the reason it cannot be used.
	Drives(ctx context.Context) ([]engine.Drive, error)
	// Brief checks this Mac and the drive, and says what making the installer takes.
	Brief(ctx context.Context, c Choices) (Brief, error)
	// Recheck says why the drive may not be erased any more, or nil: just after the person typed its name.
	Recheck(ctx context.Context, t work.Target) error
	// Make is the job. It checks the drive once more, just before it erases it.
	Make(c Choices, t work.Target) Task
}

// Images is the Images screen's side.
type Images interface {
	List(ctx context.Context) ([]engine.Image, error)
	// Suggest is a name for a new image that none of HAVE has. It does no IO.
	Suggest(have []engine.Image) string
	Build(name string) Task
	Verify(im engine.Image) Task
	Delete(im engine.Image) Task
}

// NetBoot is the NetBoot screen's side. The job asks whether the six digits on the MacBook Pro are the ones it shows
// (work.AskYesNo).
type NetBoot interface {
	Cables(ctx context.Context) ([]engine.Link, error)
	// Serve offers IMAGE, or the installation files when it is nil, to the MacBook Pro on CABLE.
	Serve(cable engine.Link, image *engine.Image) Task
}

// Tools are what only the command list offers.
type Tools interface {
	Release() []engine.Row // the release's details
	About() string         // the rest of what there is to say about it, in Markdown
	Licences() string
	Verify() Task
	Report() Task
}

// Options are what the app is made of.
type Options struct {
	Installer Installer
	Images    Images
	NetBoot   NetBoot
	Tools     Tools

	Version string // the release: "v0.0.1"
	Note    string // said beside it: "demo"
	Theme   theme.Theme
	Glyphs  style.Tier
	NoColor bool
	Motion  bool
	Splash  bool
	Save    func(Prefs) error // keeps the look for next time; nil: it is not kept
	Now     func() time.Time
}

// InstallerLeaves is what stopping the installer's job leaves behind, from how far it is.
func InstallerLeaves(b *work.Board) string {
	if b.Step(work.StepErase).State == work.Waiting {
		return "Nothing is erased yet. Files that are already downloaded are kept for next time."
	}
	return "The USB drive is erased already and will hold no working installer. Downloads and finished parts are kept on this Mac, so making it again takes less time."
}
