# hao: the app's design

hao-tui grows from a port of `create-installer` into **the hao app**: one full-screen program where a person makes
the USB installer, checks their Mac, reads what a release installs and where each part comes from. `hao-tui` alone
opens it; `hao-tui create-installer`, `doctor` and `themes` open it at that screen or print it in a pipe.

## Direction contract

- **Thesis.** hao puts macOS 27 on an Intel Mac. The app is the one place to make the installer, check this Mac
  and see exactly what will be installed and why it is safe to run.
- **Own world.** Palette: theme `hao`, a cool near-black with one cyan for what can be acted on (restrained: the
  accent covers well under a tenth of the cells). Density 6/10. **Signature move: the provenance strip.** macOS 27
  on an Intel Mac is built from four sources (Golden Gate, the Tahoe donor, OCLP, hao), and every screen that shows parts
  of the system shows them in those four colours, in that order: under the wordmark, in the plan, in the release
  explorer and in the layer stack. It is the product's own fact drawn as its identity, not a decoration.
- **Story.** Launch, the wordmark rises (600 ms, any key skips it) and settles into Home. Home shows this Mac, the
  release and one primary action: *Make the USB installer*. The wizard asks three questions on a rail (Mac, drive,
  plan), the typed-name erase dialog guards the one irreversible step, the build runs as a live dashboard and ends
  on a card that stays in the scrollback.
- **First viewport.** Home, with the left navigation, the wordmark and its strip, this Mac and the release
  summaries, and `enter` on *Make the USB installer*.
- **Form.** Sidebar navigation + one main region (master-detail). Inside it: a wizard rail (installer), a check
  list (doctor), tabs with a tree, a table and a pager (release), a layer diagram (how it works) and a gallery
  (themes). Global: command palette, theme switcher, help, toasts.
- **Seed.** `theme/seeds.go`; glyph tier Unicode with ASCII and box fallbacks; one border family per screen
  (rounded only for overlays; rules and blank rows everywhere else).

Mode is **Operate** everywhere except the release notes and how-it-works pages (**Read**) and the splash (the one
**Persuade** moment). The brief overrides one rule from `design-language.md`: the wordmark carries a gradient
(the theme's glow). It is the only gradient text in the app.

## From CLI to app: every Charm tool and where it lands

| Tool | Where it is used | Why it earns its place |
| --- | --- | --- |
| **bubbletea v2** | one root model (`app.Model`), declarative `tea.View`: alt screen, mouse, window title, OSC 9;4 progress in the tab and Dock, terminal background and foreground set to the theme, `ProgramStatus` (OSC 7501: working with progress, blocked on the erase question, done or failed), `ReportFocus` (the clock rests in the background), `KeyboardEnhancements`, the real `Cursor` in the palette's filter; `ExecProcess` hands the terminal to hao (NetBoot serving) or `$EDITOR`; `SetClipboard` copies commands and sha256s; `WithContext` | the terminal integration the Python CLI did by hand |
| **lipgloss v2** | every style from theme roles; `Compositor`/`Layer`/`Canvas` for every overlay with a one-cell canvas ring; the compositor's `Hit` answers every click (sidebar, tabs, palette and picker rows) from invisible hit layers drawn with the frame; `Blend1D` for the wordmark; `BorderForegroundBlend` for two gradient frames (the erase question, amber into red; the chosen theme card, through that theme's glow); `Style` padding, width and height for every panel and tile, `JoinHorizontal` for columns, `Place` for the slate and centring; `StyleRunes` lights filter matches; `Hyperlink` for download URLs; `table` for Check, the Release facts and packs, hao's `status` (one `Grid` helper); `list` for NetBoot's steps and Home's hardware (each item's verdict as its enumerator) | real compositing and hit-testing replace string splicing and coordinate maths |
| **bubbles v2** | `list` (the sidebar, the command palette, the theme picker, the Mac chooser over OCLP's 124 models, the Tools list; fuzzy filter, paging, wrap-around), `help` (the footer and `?`), `table` (Release → Downloads), `progress` (every bar: the run, its steps, the largest files, the theme cards), `spinner` (frames on the app's clock), `tree` (Release → Packs), `viewport` (Notes), `textinput` (inside list and huh), `paginator` (Themes), `key` | standard controls, themed: about 1,000 lines of hand-written controls replaced (palette, picker, hint bar, chrome, bars, the Mac chooser, the downloads list) |
| **harmonica** | critically damped springs on one animation clock (`app/ctx.go`): the splash, the sidebar marker, the origin bars, the layer stack | motion that settles without bounce |
| **glamour v2** | Release → Notes, with a style built from the active theme | documents read like the rest of the app in every theme |
| **huh v2** | Settings (theme preview, motion, glyphs); the erase question (an input that validates the typed drive name); NetBoot's image folder (`FilePicker`); one huh theme from our roles (`style.Huh`); `--accessible` (or `ACCESSIBLE=1`) turns on huh's screen-reader mode | validated forms and an accessible path without re-inventing them |
| **fang v2 + cobra** | `hao-tui [create-installer\|netboot\|doctor\|tools\|release\|explain-layers\|themes\|serve]`, help and errors in the current theme (`WithColorSchemeFunc`), `--version` with the commit, completions, man page | the CLI surface matches the app |
| **log v2** | the installer's log pane (time, level, message, step), styled from the theme; `serve`'s log | one log format in the app and on the server |
| **tone** | the Charmtone theme reads Charm's palette from Charm's own module | upstream values, not copied hex |
| **colorprofile** | through Bubble Tea and charm log: every theme is downsampled to 256 or 16 colours | the brand degrades gracefully |
| **ultraviolet, x/ansi** | the cell buffer under lipgloss; `layout` (the constraint solver: `Fill` weights) splits every row of panels; `style.Ground` draws a block into an Ultraviolet buffer and gives every cell without a background the surface it sits on (library components leave gaps unstyled) | the screen is always exactly w×h, every cell on its ground |
| **freeze** | PNG stills of `--snapshot` frames for reviews | no headless Chrome |
| **the real hao** | `engine.Hao` runs the Python CLI with `--log json` (Tools: status, verify-release, report, doctor; NetBoot: the dry run) and the demo plays recordings of its real output | parity for free: what the app has not ported, it runs |
| crush | the reference for the shell | proven architecture, not copied code |
| gum, glow, sequin, cvt | not in the binary: huh, bubbles and glamour cover gum and glow; sequin and cvt are test aids not yet used | one dependency surface |

Kept hand-written, on purpose: the Image pack list (group headers, selection and scrolling together: a Bubbles list
has no section headers and a Lip Gloss list no selection), chip rows such as the pack names (Lip Gloss and x/ansi
word-wrap break at hyphens, which splits `wifi-broadcom-modern`), the wordmark, the layer stack and the rate
sparkline (no Charm equivalent). Not wired yet: textarea, timer, `OnMouse`, inline mode with `Println`.

## The owner's second brief (2026-12-04, evening)

"More contrast in text and less walls of it; far more impressive; use space more efficiently; give the users a lot of
control over what the image contains." What changed:

- **Contrast.** Body text is held to 10:1 and secondary text to 6.5:1 on canvas, surface and overlay in every theme
  (WCAG asks 4.5:1). Secondary text is for labels only; facts and descriptions are body text.
- **No walls.** Home has no paragraph: a one-line statement, four tiles and two panels. The security statement keeps
  every word (the Python plan shows it whole) under a warning heading, in body text. Descriptions in the composer
  show their first sentence.
- **Space.** Content sits on filled panels (the raised surface, no borders) set side by side: tiles across the width,
  two or three columns from 100 columns, the plan's image panel beside or under the plan. Panels in a row end on the
  same row.
- **Control: the Image screen** (the composer). Choose the Mac from OCLP's model table (124 Intel Macs, typed to
  filter), then add or remove packs: system, model files (choose one), this Mac's hardware, extras by choice. The
  rules are the build's own: base is always in; one model pack; hardware packs only for hardware the Mac has; dev
  and the installer's recovery packs never in the image; packs the release does not carry unavailable. Every change
  recomputes the image at once: packs, recipes and files it installs, files by origin (from each recipe's declared
  `files` origins), the Mac's hardware items it covers (`compose.split`: a GPU without its pack runs in software
  graphics, Wi-Fi without its pack leaves Ethernet), and what is not proven on that Mac. `s` saves the choice as a
  hao detect profile (format 1) that `hao create-installer --profile` and `build-image --profile` read; the
  installer's plan shows the image row and panel, and choosing a Mac there moves the composer to it.

## Screens

| Screen | Holds | Real or pretend |
| --- | --- | --- |
| Splash | wordmark (block letters, theme glow), the provenance strip, version | real |
| Home | the wordmark and one line; tiles for this Mac, the release, the image and the time; the composed image (hardware covered, files by origin, packs) and the four actions | real |
| Image | the composer: the Mac (OCLP's 124 models), packs by group with their recipes, the image as chosen, save as a profile | real (reads packs/, patches/, models.json and release.json) |
| Make installer | Mac → Drive → Plan → Make → Done; typed-name erase dialog; run dashboard (steps, spring bars, throughput sparkline, log, stopwatch) | questions, refusals and plan real; erase/download/write run `--demo` or `--dry-run` until ported |
| Check | doctor checks, each with a live spinner then ✓ ! ✗ and its reason | real (macOS, chip, free space against the release's peak, release file, signature state, terminal) |
| NetBoot | the cable (a live wired port), the Mac (MacBookPro9,2 only), the image (built on the MacBook Pro, or a folder chosen with huh's file picker); the steps; the command; `d` runs hao's own dry run in place, enter hands the terminal to `hao create-installer --netboot` | real; serving is hao's, not yet tested on hardware |
| Tools | the rest of hao as a list: status, verify the release, a report for an issue, the Python doctor, the settings file in `$EDITOR`; each runs the real hao and shows its events as they arrive | real (the demo plays recordings of real output) |
| Release | Overview, Packs (tree of packs → recipes with digests), Downloads (a Bubbles table: file, size, sha256, origin, host; `c` copies a sha256), Notes | real, from release.json |
| How it works | the image's layers as a stack in origin colours, with what each layer does | real (the layer order from `docs/building.md`) |
| Themes | every theme as a live mini-screen; enter applies, saved for next time | real |
| Settings | theme, motion and glyphs in a huh form | real |

Global keys: `ctrl+k` command palette, `ctrl+t` themes (`ctrl+]` next), `?` help, `esc`/`shift+tab` back to the
sidebar, `1`–`9` and `0` jump to a screen, `q` quits outside a run, `ctrl+c` stops. Mouse: click navigation and buttons,
wheel scrolls logs and pages.

## Layout and sizes

- Header row (wordmark small + context), sidebar 22 columns from 100 columns wide, footer key bar. Below 100
  columns the sidebar folds into the header as tabs; below 64×18 a slate asks for more room.
- Prose wraps at 76 columns; tables may run wider. Checked at 80×24, 120×36, 156×41 and 214×47 (the owner's
  Terminal).

## Motion

One clock (30 fps) runs only while something moves. Splash 600 ms; bars and the nav marker settle in about
200 ms (harmonica, damping 1.0); spinners only while work runs. Screens change at once, and a build's layers change
colour only when the build reaches them. `HAO_REDUCED_MOTION=1` or Settings → Motion: off
keeps counts, bars and times and drops springs and the splash.

## Themes

Eighteen dark themes (`theme/seeds.go`): **hao** (the brand), Lagoon, Golden Gate, Tahoe, Ivy Bridge, Aurora,
Ember, Phosphor, Amber CRT, High contrast, and the community palettes Charmtone, Catppuccin Mocha, Tokyo Night,
Gruvbox, Nord, Dracula, Rosé Pine and Kanagawa (credited). Each is seeds plus derivation; `theme_test.go` holds
every theme to text 10:1, secondary text 6.5:1, status roles 4.5:1 and marks 3:1 on all three surfaces. The choice is stored in
`~/Library/Application Support/hao/tui.json`; `HAO_THEME=id` overrides it for one run.
