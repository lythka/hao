# hao: the app's design

The app makes a macOS 27 USB installer for an older Intel Mac. Package `tui` is drawn from the first app (`app`, `ui`) with less in
it. Those two packages go when `tui` is joined to the engine.

## Direction

- **Read.** Make an installer · someone who is not technical, once, with a drive that will be erased · 80×24 to 378×70 · eight
  downloads, nine layers, an hour · keyboard, and a mouse that does the same · Operate.
- **Thesis.** A download manager that ends in an installer: what arrives, what it is for, and macOS 27 growing out of it.
- **Own world.** A cool near-black, one cyan for the main action, and the four colours of the sources: Golden Gate (macOS 27) the
  bridge's orange-brown, Tahoe (macOS 26) the lake's blue, OCLP an orchid, hao its cyan. Signature: the stack of bricks that fills.
- **Form.** A menu of five pages: Make installer, Images, NetBoot, then Configure and Update. Every page is the same frame and the
  same three bands on one grid (see Grid). Filled panels, no frames. ctrl+k finds a row of a pane; it lists nothing else.
- **Words.** Labels and facts. A sentence is there when it explains a thing on the screen, and says it once. Nothing is praised.

A gradient is in two places: the wordmark, and the edge of what erases something, from amber to red.

## Colour

The palette is the one the app had; only which source gets which colour changed. Golden Gate is the brown and Tahoe the blue because
those are the colours of the two systems: the bridge's orange-brown and the lake. In every theme each source is a seed of that
theme's own palette, and every colour drawn is what `theme.Derive` makes of it: its lightness raised, hue kept, until it meets its
floor on every ground it is drawn on (the canvas, a panel, a dialog). Nothing is pulled toward one absolute palette.

What a colour means, everywhere:

- **A source's colour** is on that source's layers, its download bar and a legend that names it; and on the frame's strip of the
  four (the header's rule, the wordmark's strip, the mark at the menu's foot), which is the brand's legend of them. Nowhere else.
- **State colours** are states only: green done, yellow warning, red failed. They are never a source's.
- **Neutral** is what is neither: the overall bar is the text's colour, the cursor `▌` is the bright text in bold, the chosen
  row a neutral fill. Cyan (the theme's accent) is hao's parts, the wordmark and the one key of the step's main action.
- **Never colour alone.** A source is also named; a state also has its mark and its word.
- **Markdown and code** are in the theme's roles too (`style.Styles.MarkdownStyle`): text, quiet, bright, the second accent for
  code and strings, green and red for inserted and deleted. No stock Glamour or Chroma colour is left, and the formatter is
  truecolor, so what is drawn is what was measured.

| Theme | Golden Gate | Tahoe | OCLP | hao |
| --- | --- | --- | --- | --- |
| hao, Lagoon, Tahoe, Ivy Bridge, Aurora, Ember, High contrast | its orange (the former Tahoe colour) | its info blue | as before | its accent, or cyan |
| Golden Gate | its sand orange | its info blue | its violet | International Orange (its accent) |
| Phosphor, Amber CRT | its yellow-green, its orange | its pale text colour: no blue in a one-hue palette | as before | its accent |
| Catppuccin Mocha | Peach | Blue | Pink | Mauve |
| Tokyo Night | orange | cyan (its info) | magenta | blue (its accent) |
| Gruvbox | neutral orange (bright orange is its warning) | blue | purple | yellow |
| Nord | nord12 orange | nord9 | nord15 | nord8 |
| Dracula | orange | cyan | pink | purple |
| Rosé Pine | gold (also its warning) | pine | iris | rose |
| Kanagawa | surimiOrange | springBlue | oniViolet | crystalBlue |
| Charmtone | Tang | Sardine | Dolly | Hazy |

Sources that sit close in OKLab, measured (`go test ./theme -run PrintSources -v`): the brand's Tahoe and hao 0.104, Tahoe and OCLP
0.123, Golden Gate and the warning 0.076. Under 0.08 between two sources: Phosphor (Tahoe, OCLP 0.072), Amber CRT (Golden Gate, hao
0.060), Kanagawa (Tahoe, hao 0.076); `TestSourcesStayApart` lists them and fails for a new one. Their names and marks tell them apart.

The brand theme's pairs as drawn (`scripts/contrast.py --pair`, unrounded values checked; floors from AGENTS.md):

| Pair | Foreground | Ground | Ratio |
| --- | --- | --- | --- |
| text on canvas, panel, dialog | #F3F5F6 | #101417, #1A1F24, #232A31 | 16.93, 15.18, 13.27 |
| quiet on canvas, panel, dialog | #B4BBC3 | #101417, #1A1F24, #232A31 | 9.55, 8.56, 7.49 |
| bright text and cursor on canvas, panel | #FEFFFF | #101417, #1A1F24 | 18.48, 16.57 |
| chosen row | #FEFFFF | #2E3235 | 12.91 |
| the main action's key | #001416 | #4CCFD6 | 10.08 |
| done on canvas, panel | #62D394 | #101417, #1A1F24 | 9.93, 8.90 |
| warning on canvas, panel | #F1C453 | #101417, #1A1F24 | 11.25, 10.08 |
| failed on canvas, panel | #FF7A7A | #101417, #1A1F24 | 7.33, 6.57 |
| code and strings in a dialog | #B9DAFC | #232A31 | 10.02 |
| overall bar against its track | #F3F5F6 | #343C44 | 10.24 |
| strong border (a meaningful edge) | #676A6D | #101417 | 3.40 |
| Golden Gate, Tahoe, OCLP, hao on canvas | #F0A54E, #6DB7FF, #C79DFF, #4CCFD6 | #101417 | 8.99, 8.70, 8.55, 9.88 |
| dark text on a solid brick | #1B0B00, #021020, #130A1E, #001416 | the four | 9.32, 8.99, 8.90, 10.08 |
| light text on a brick's empty part | #DADBDA, #D7DBDE, #D9DADE, #D7DCDD | #362E25, #21303E, #2F2C3E, #1E3438 | 9.61, 9.68, 9.69, 9.46 |

The rule, structural borders and the track have no floor. `theme_test.go`, `sources_test.go` and `style/markdown_test.go` check
every theme on every ground.

## Navigation

The same six keys on every page, in one order on the last row, from the left and two cells apart: `↑↓` move in the pane; `tab` or
`←→` the other pane (tab also the menu); `enter` the step's main action or opens the chosen row, and the last row always names what
it does; `space` pauses, resumes or tries again the chosen thing; `esc` back, close, or lets the cursor follow the work again; `v`
the stack by size, by order, or how the image is built. A key that does nothing here is not on the row; `? keys` is at its right
edge. Everything else is in `?`: `l` the log, `1` to `5` the pages, `ctrl+k` find, `q` quit, `ctrl+c` stop and quit, and a page's
letters. A click does what the arrows and enter do: on a row it chooses it, a second click is enter; a hint of the last row is its
key.

Leaving: `q` while a job runs asks once, with two answers, *Stop the job* (under the cursor) and *Stop and quit*; esc keeps going.
`ctrl+c` asks the same, and a second `ctrl+c` is *Stop and quit*. A closed window stops and quits without asking.

## Marks

One mark for each meaning, the same in every list and question (huh's selector is the app's own; its bar is gone):

| Meaning | Mark |
| --- | --- |
| the cursor: the chosen row, bright and bold | ▌ |
| waiting, running, paused, done, failed, stopped | ○ ▸ ‖ ✓ ✗ ! |
| the step that is open on the rail | ▸ |

The rail between the steps is a thin rule in the border's colour; a bar's glyph means bytes and nothing else.

## Grid

The frame on every page: the header (the small wordmark, the page, the release at the right) on the rule in the four sources'
colours; the menu as a column of 22 from 100 columns of the window, its foot the four sources' mark and the theme's name; the last
row. The page runs from the menu's rule to two cells before the window's edge, on twelve columns with two-cell gutters
(`layout.span`). Its bands, top to bottom, one blank row between two of them (`bandRows`, `column`):

- **Opening** (the first step only, 6 rows): the large wordmark, its strip, the four sources with their versions.
- **Facts** (5 rows): three or four tiles of equal width on the grid, each a panel with a row of padding above and below its
  three lines: a quiet label, a bright value, a line with its mark
  (`factsBand`, `tile`). In a window without the menu column, the first two.
- **Work** (the rest): two panels of one height on 7 and 5 columns that reach the next band (`pair`); in one column the second under
  the first, or the first alone.
- **Next** (3 rows): the step's one action and a line on what follows, framed from amber to red where it erases (`next`).

The opening goes first when rows are short, then the facts; the work keeps at least twelve rows. A tile never cuts its words: a line
that does not fit is left out, and a value that does not fit leaves the band out.

## Panes

Configure and Update are pages like the others.

- **Configure.** Facts: the Mac hao is set up for, where its files are, the theme. Work: the settings (the Mac, where images and
  downloads are kept, theme, motion, mouse), each with a line on what it is, and the chosen one's detail; at the right what the Mac
  gets. The Mac is kept for next time and is the first answer in Make installer, Images and NetBoot, where another can still be
  chosen. A theme shows on the screen as soon as the cursor is on it.
- **Update.** Facts: this release and whether it is signed, whether it is whole, the newer release. Work: this release, the newer one
  (asking, none, a version to update to, could not ask), verify, a report for an issue, the licences; at the right what the release
  is made of. The right panels of both are the stack's place: the stack of layers goes there when it is joined.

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

- **Downloads.** A row for each thing a person would name: its bar in its source's colour, how much of how much, how fast. Files that
  are one thing (Python and its packages) are one row. *space* pauses, resumes or tries again the chosen one. A
  paused one closes its connection, keeps its bytes and gives its place to the next. One that failed waits; the others go on.
- **The chosen thing.** What it is and what it is for, its file, its server and the layer it becomes; or a layer and its steps. The
  cursor goes with the work until it is moved; esc lets it go on.
- **The stack.** A brick for each layer, the first at the bottom, filled by `work.Board`'s fraction and nothing else. Its words are
  dark on what is there and light on what is not. A step that counts no bytes fills nothing: it has a spinner and its time.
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

Everything fills the window, at every size. From 100 columns the menu is a column at the left; under that the pages are in the
header. A page has two columns, seven to five on its grid, from 100 columns of its own. In one column Make shows the downloads, the chosen thing
and the stack under each other, in panels where there is room; in the smallest windows the stack takes the place of the downloads
when the cursor is in it. Bricks are one to seven rows tall, all the same. Paragraphs are at most 72 columns wide.
Everything fills the window from 80x24 to 378x70. From 100 columns of page a step is three bands: tiles for its facts (five
rows), the work band of two panels, seven and five of twelve columns, of one height down to the next band, and the next band
with the action. Under 100 columns there is one column: the tiles two a row (two of them under 34 rows), the left panel, then
the stack, which is a row per layer from 40 rows of work and a strip of one row under that (the layers side by side, the
lowest at the left, to scale by size). By size, the names stand beside the bricks from 70 columns of stack and on them under
that. Bricks are at most 40 rows. Nothing a person reads is cut: a long word gives way to a shorter one or a line is wrapped
with no word left alone on its last row. The work band of every page is `workBand` (`tui/bands.go`). A panel too low for
all it has to say says the same with less
(`richest`), and the downloads are set as a list with a row between two only where every download of the job fits that way, so
the list keeps one form while the job runs.

## Charm parts, and what is drawn by hand

bubbletea (one model, `tui.UI`; the window's title, progress, cursor, mouse, clipboard, focus), bubbles `progress`, `help`, `key`,
`list`, `textinput`, `viewport`, `spinner`; huh `Select`, `Confirm`; lipgloss layout, `table`, `list`, layers, blended edges;
glamour; log; harmonica; ultraviolet.

By hand: the wordmark (there is no part for a logo); the menu and the steps (five and five words); the last row (Bubbles' help
cuts from the right; this row keeps its order and puts ? at the edge); the list of downloads (a row is a
table's, its bar is not); the bricks (no part draws words on a bar). huh `Form` is not used: it ends by sending itself messages,
By hand: the wordmark (there is no part for a logo); the menu and the steps (three and five words); the list of downloads (a row is a
table's, its bar is not); the stack (no part draws proportional blocks in tones). huh `Form` is not used: it ends by sending itself messages,
which would reach whatever dialog is on top by then.

## Motion

The splash once (1.6 seconds, any key skips it), the menu's marker, the filling of bricks, one spinner while something runs. Ticks are
scheduled only while one of these moves. `HAO_REDUCED_MOTION=1` or Motion off in Configure: values change at once, there is no splash, and
the elapsed time still counts.
Motion shows state and nothing else. The splash once (1.6 seconds, any key skips it); the menu's marker; each brick's two
fronts (what is here, what is made) easing to their new value on a critically damped spring, so a layer goes from outline to
pale to solid; the marker gliding along the rail to the layer being made; the sizes and totals counting up to their measured
value once each time the by-size view opens (about 0.8 s); the step bar of Build it; one spinner while something uncounted
runs; and the runtime's strip while one of its parts is chosen (translated ahead: all filled; translator: filling one block
after another; interpreter: one instruction at a time; bridge: a call crossing from ARM to Intel). Ticks are scheduled only
while one of these moves. `HAO_REDUCED_MOTION=1` or *Turn motion off*: values are there at once, there is no splash, the strip
stands still (the translator's blocks filled), and the elapsed time still counts.
