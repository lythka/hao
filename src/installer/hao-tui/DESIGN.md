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

## Make

Above, how far the whole job is. Under it three things.

- **Downloads.** A row for each thing a person would name: its bar in its source's colour, how much of how much, how fast. Files that
  are one thing (Python and its packages) are one row. *space* pauses, resumes or tries again the chosen one, *p* all of them. A
  paused one closes its connection, keeps its bytes and gives its place to the next. One that failed waits; the others go on.
- **The chosen thing.** What it is and what it is for, its file, its server and the layer it becomes; or a layer and its steps. The
  cursor goes with the work until it is moved; esc lets it go on.
- **The stack.** A brick for each layer, the first at the bottom, filled by `work.Board`'s fraction and nothing else. Its words are
  dark on what is there and light on what is not. A step that counts no bytes fills nothing: it has a spinner and its time.

| State | Mark | Word |
| --- | --- | --- |
| waiting | ○ | |
| running | ▸, or a spinner when nothing is counted | its speed, or its time |
| checking | ▸ | checking |
| paused | ‖ | paused |
| done | ✓ | its time, when it is not a download |
| was there already | ✓ | was here |
| failed | ✗ | failed |
| stopped | ! | stopped |

When the job has ended, what to do next takes the place of the downloads. The log is behind *l*, one line for each thing that ended.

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

Everything fills the window, at every size. From 100 columns the menu is a column at the left; under that the pages are in the
header. A page has two columns, five to four, from 100 columns of its own. In one column Make shows the downloads, the chosen thing
and the stack under each other, in panels where there is room; in the smallest windows the stack takes the place of the downloads
when the cursor is in it. Bricks are one to seven rows tall, all the same. Paragraphs are at most 100 columns wide.

## Charm parts, and what is drawn by hand

bubbletea (one model, `tui.UI`; the window's title, progress, cursor, mouse, clipboard, focus), bubbles `progress`, `help`, `key`,
`list`, `textinput`, `viewport`, `spinner`; huh `Select`, `Confirm`; lipgloss layout, `table`, `list`, layers, blended edges;
glamour; log; harmonica; ultraviolet.

By hand: the wordmark (there is no part for a logo); the menu and the steps (three and five words); the list of downloads (a row is a
table's, its bar is not); the bricks (no part draws words on a bar). huh `Form` is not used: it ends by sending itself messages,
which would reach whatever dialog is on top by then.

## Motion

The splash once (1.6 seconds, any key skips it), the menu's marker, the filling of bricks, one spinner while something runs. Ticks are
scheduled only while one of these moves. `HAO_REDUCED_MOTION=1` or *Turn motion off*: values change at once, there is no splash, and
the elapsed time still counts.
