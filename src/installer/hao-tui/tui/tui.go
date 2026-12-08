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
	Plan  work.Plan
	Image *Image // the image the job makes, for the stack; nil: its plan's layers, in order
	Work  func(*work.Run) error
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

// Offer is what the questions show before anything is checked.
type Offer struct {
	Minimum int64    // the smallest drive that can be used
	Sources [5]int64 // the bytes that are downloaded from each source (engine.OriginBytes)
}

// Installer is the Make flow's side of the engine.
type Installer interface {
	// Offer does no IO.
	Offer() Offer
	// Macs are the answers to the first question. It does no IO.
	Macs() []engine.Choice
	// Drivers are the parts of a Mac and whether the release has drivers for them; none for a model nobody knows. It does no IO.
	Drivers(model string) []engine.Check
	// Image is the image an installer for MODEL carries: its layers, their words and sizes where they were measured, and
	// what the Mac makes itself. It does no IO.
	Image(model string) Image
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
	Channel string // "beta, signed"
	Mac     string // this Mac: "macOS 27.2 · Apple silicon · 812 GB free"
	Note    string // said in the header: "demo"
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
		return "Nothing is erased yet. What has been downloaded is kept for next time."
	}
	return "The USB drive is erased already and will hold no installer. Downloads and finished parts are kept on this Mac."
}
