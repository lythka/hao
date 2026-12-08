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
- **Facts** (4 rows): three or four tiles of equal width on the grid, a quiet label, a bright value, a line with its mark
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

## Make

Above, how far the whole job is. Under it three things.

- **Downloads.** A row for each thing a person would name: its bar in its source's colour, how much of how much, how fast. Files that
  are one thing (Python and its packages) are one row. *space* pauses, resumes or tries again the chosen one. A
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
header. A page has two columns, seven to five on its grid, from 100 columns of its own. In one column Make shows the downloads, the chosen thing
and the stack under each other, in panels where there is room; in the smallest windows the stack takes the place of the downloads
when the cursor is in it. Bricks are one to seven rows tall, all the same. Paragraphs are at most 72 columns wide.

## Charm parts, and what is drawn by hand

bubbletea (one model, `tui.UI`; the window's title, progress, cursor, mouse, clipboard, focus), bubbles `progress`, `help`, `key`,
`list`, `textinput`, `viewport`, `spinner`; huh `Select`, `Confirm`; lipgloss layout, `table`, `list`, layers, blended edges;
glamour; log; harmonica; ultraviolet.

By hand: the wordmark (there is no part for a logo); the menu and the steps (five and five words); the last row (Bubbles' help
cuts from the right; this row keeps its order and puts ? at the edge); the list of downloads (a row is a
table's, its bar is not); the bricks (no part draws words on a bar). huh `Form` is not used: it ends by sending itself messages,
which would reach whatever dialog is on top by then.

## Motion

The splash once (1.6 seconds, any key skips it), the menu's marker, the filling of bricks, one spinner while something runs. Ticks are
scheduled only while one of these moves. `HAO_REDUCED_MOTION=1` or Motion off in Configure: values change at once, there is no splash, and
the elapsed time still counts.
