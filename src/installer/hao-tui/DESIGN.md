# hao: the app's design

The app makes a macOS 27 USB installer for an older Intel Mac. Package `tui` is drawn from the first app (`app`, `ui`) with less in
it. Those two packages go when `tui` is joined to the engine.

## Direction

- **Read.** Make an installer · someone who is not technical, once, with a drive that will be erased · 80×24 to 378×70 · eight
  downloads, nine layers, an hour · keyboard, and a mouse that does the same · Operate.
- **Thesis.** A download manager that ends in an installer: what arrives, what it is for, and macOS 27 growing out of it.
- **Own world.** A cool near-black, one cyan for what can be acted on, and the four colours of the sources: Golden Gate (macOS 27),
  Tahoe (macOS 26), OCLP, hao. Signature: the stack of bricks that fills.
- **Form.** A menu of three pages. Every page has the same shape: at the left what is chosen, at the right what that is, or under
  it in a narrow window. Filled panels, no frames. What is rarely needed is in the command list (ctrl+k).
- **Words.** Labels and facts. A sentence is there when it explains a thing on the screen, and says it once. Nothing is praised.

A gradient is in three places: the wordmark, the large bar, and the edge of what erases something, from amber to red.

## Navigation

The same on every page: the arrows move, enter acts, esc goes back, tab goes to the next pane and the menu is one of them, 1 2 3 open
a page, ? shows every key. The last row has five keys that are useful now and `?`. There is one cursor on the screen.

## The stack

One object on Mac, Drive, Plan, Make and Done: the layers of the image the installer carries, top to bottom as the install
page's graphic has them (First-start caches, Programs, apps and data, hao-runtime, Intel frameworks, Graphics, Wi-Fi, audio,
Intel drivers, Darwin 27 kernel, OpenCore, Recovery), in a panel with its title and total, and a plate under them: the Mac,
or the USB drive while it is erased and written. Every word about a layer, its size, its parts, its facts and the steps of
laying it down are `tools/hao/data/image-layers.json`, by model and macOS build, copied from the page; the app adds none. A
model without measurements is drawn in order only, never with sizes made up.

`v` reads it another way, until the step changes:

| View | Where it opens | What it shows |
| --- | --- | --- |
| By size | Mac, Drive, Plan; Make while files arrive; Done | each layer's rows to scale; the three small ones side by side in one band; the four sources' totals |
| By order | Make once parts are made; failed | a row per layer in its place: a rail at the left with the marker at the layer being made, its mark, its word and a quiet size in GB |
| Build it | Plan and Done, third | how hao install lays the image down on the MacBook Pro later, step by step with ← →: "Layer N of 10", its title and sentence, a bar of the thirteen steps; not this job's progress |

Three tones of a source's colour, computed in `style/tones.go` and tested for every theme: solid is made, pale is its files are
here (or arriving, to the part that has arrived), ghost (an outline in Build it) is waiting. A layer's mark, word and fill
say the same:

| Word | Mark | Fill |
| --- | --- | --- |
| waiting | ○ | ghost |
| downloading | ▸ in its source's colour | pale to the bytes that are here |
| files here | ○ | pale; solid to what is made of it |
| making | ▸, or a spinner and its time when nothing is counted | solid to what is made |
| made | ✓ | solid |
| paused, failed, stopped | ‖ ✗ ! | as far as it is |
| made on the MacBook Pro | ○ | pale: the Intel frameworks' shared cache, when the release rebuilds it during hao install |

A download fills every layer it becomes (`work.Plan.Becomes`): the restore image is the programs, the Intel frameworks and the
kernel. Its percentage is on its download row only.

## Make

The step rail, then how far the whole job is (its title, "8 min · 10 to 22 min left", the large bar), then the work band:

- **Left, the downloads** as a download manager has them: a row for each that can be acted on or explains a wait (running,
  paused, waiting, failed), its source's name with the version quiet behind it ("Golden Gate 27.2.1"), how much of it is here,
  its speed, and its bar with its percentage under it. Finished ones fold into one row ("6 smaller files 3.7 GB") that enter
  opens. The heading row is all of them: space pauses or resumes them. When every file is here the list is one line.
- **Under it, what the chosen thing is**: a download's sentence, who it comes from ("from Apple") and what it becomes, its
  file and server behind enter; a layer's sentence, its steps in this job with their times, where it is from and its facts, its
  parts, and the rest of the graphic's words as far as they fit (enter shows all of it). → goes into a layer's parts; the
  runtime's four show its strip of sixteen blocks between ARM64 and x86_64.
- **Right, the stack.**

Done is a band of tiles (Installer, Drive, Took, Release), the three next steps set large beside the stack, and the action. A
failure is titled with the layer's own name ("Graphics, Wi-Fi, audio could not be made"), says why, what is left and what to
do, and the stack shows the layer that failed. The log is behind *l*.

## Words

The one specific thing in a line is bright: a number with its unit, a name, a model identifier; its label is quiet; filler
goes. Three inks only, and colour only for a source or a state. Sizes have no ".0" and the unit once per column; times are
"45 s" in the first minute and "8 min" after it. A model identifier, a disk name or a number is never cut. One term per thing:
the result is macOS 27; the sources are Golden Gate, Tahoe, OCLP and hao, with the version quiet behind the name ("Tahoe
26.7.3", never "macOS 27" beside "macOS Tahoe"); the USB drive that is made is the installer; a built system kept on this Mac
is an image; a version of hao is a release. Versions come from the release and `names.json`, never from the code.

On Plan the facts are tiles (Download, Space, Time, Release); the panel has the problems, the security statement as rows (what
is partly off, relaxed and off, and "Use a Mac that holds nothing you need to protect"; a statement without those facts is shown
as written), the release's warning ("Test release v0.0.1-beta.105") and what is downloaded from each source. The Mac and the
drive are in the step rail. A drive that cannot be used says why in a few words ("16 GB, needs 60 GB", "a disk image, not a
drive").

## Other states

- **Drive.** Looking; none found; drives that cannot be used, each with its reason, never an option; the list could not be read.
  This Mac's own disks are never shown.
- **Plan.** Checking; ready; ready with a warning; blocked, with what to do and *check again*. Checks that pass are not shown. The
  security statement is always whole.
- **Erase.** Typing; not the name; checking the drive again; refused, with the reason.
- **Password.** Asked; being checked; not accepted; closed. The text is masked and leaves the dialog only through `Ask.Answer`.
- **Leaving.** Nothing runs: the app closes. A job runs: a dialog says what stopping leaves behind; the job cleans up, then the app
  closes. A closed window or a signal does the same without the question.
- **Too small.** Under 80×24, a message that fits the window and what ctrl+c does. The job goes on.

## Sizes

Everything fills the window from 80x24 to 378x70. From 100 columns of page a step is three bands: tiles for its facts (four
rows), the work band of two panels, seven and five of twelve columns, of one height down to the next band, and the next band
with the action. Under 100 columns there is one column: the tiles two a row (two of them under 34 rows), the left panel, then
the stack, which is a row per layer from 40 rows of work and a strip of one row under that (the layers side by side, the
lowest at the left, to scale by size). By size, the names stand beside the bricks from 70 columns of stack and on them under
that. Bricks are at most 40 rows. Nothing a person reads is cut: a long word gives way to a shorter one or a line is wrapped
with no word left alone on its last row. These band helpers (`tui/bands.go`) stand in for the frame's grid until the two meet.

## Charm parts, and what is drawn by hand

bubbletea (one model, `tui.UI`; the window's title, progress, cursor, mouse, clipboard, focus), bubbles `progress`, `help`, `key`,
`list`, `textinput`, `viewport`, `spinner`; huh `Select`, `Confirm`; lipgloss layout, `table`, `list`, layers, blended edges;
glamour; log; harmonica; ultraviolet.

By hand: the wordmark (there is no part for a logo); the menu and the steps (three and five words); the list of downloads (a row is a
table's, its bar is not); the stack (no part draws proportional blocks in tones). huh `Form` is not used: it ends by sending itself messages,
which would reach whatever dialog is on top by then.

## Motion

Motion shows state and nothing else. The splash once (1.6 seconds, any key skips it); the menu's marker; each brick's two
fronts (what is here, what is made) easing to their new value on a critically damped spring, so a layer goes from outline to
pale to solid; the marker gliding along the rail to the layer being made; the sizes and totals counting up to their measured
value once each time the by-size view opens (about 0.8 s); the step bar of Build it; one spinner while something uncounted
runs; and the runtime's strip while one of its parts is chosen (translated ahead: all filled; translator: filling one block
after another; interpreter: one instruction at a time; bridge: a call crossing from ARM to Intel). Ticks are scheduled only
while one of these moves. `HAO_REDUCED_MOTION=1` or *Turn motion off*: values are there at once, there is no splash, the strip
stands still (the translator's blocks filled), and the elapsed time still counts.
