# hao: the app's design

The app makes a macOS 27 USB installer for a 2012 Intel MacBook Pro. This note is the direction for package `tui` and its
Make screen. The old packages `app` and `ui` follow an older note and go when `tui` replaces them.

## Direction

- **Read.** Make an installer · someone who is not technical, once, with a drive that will be erased · 80×24 to 378×70 ·
  nine layers, forty steps, an hour · keyboard · Operate.
- **Thesis.** One job, done in front of you: choose a Mac and a drive, read what will happen, and watch macOS 27 being put
  together out of the parts it is really made of.
- **Own world.** A cool near-black, one cyan for what can be acted on, and the four colours of the sources: Golden Gate
  (macOS 27), Tahoe (macOS 26), OCLP, hao. Signature: **the stack**. macOS 27 on an Intel Mac is a sandwich of four
  sources, so the progress display is that sandwich. It is the only large colour in the app.
- **Story.** The wordmark draws in once. *Mac*: which one. *Drive*: which one. *Plan*: what happens, what is downloaded,
  how long, how secure, what is erased. Type the drive's name; give the password. *Make*: the stack fills from the sources.
  *Done*: the same stack, full and still, and how to start the MacBook Pro from the drive.
- **First view.** Make installer, at its first question, with the answer most people need already under the cursor.
- **Form.** A menu of three (Make installer, Images, NetBoot) and one region. A wizard rail over that region. Everything
  rarely needed is in the command list (ctrl+k). Questions that stop the work are dialogs on one stack.
- **Seed.** `theme/seeds.go`, dark only. Unicode glyphs with an ASCII tier. Rounded edges for dialogs; no other frames.

Mode is Operate everywhere but the splash. One rule of the design language is overridden: the wordmark carries a gradient. It
is the only gradient, and nothing is hatched.

## The Make screen

The first layer (the drive) is at the bottom, the last (written and checked) on top, as the installer is made.

- A brick is its layer: its name on the left, its source's name on the right, in its source's colour. What is not there yet
  is the same colour, dark, so the whole sandwich can be read at the first second.
- The filled part is the layer's fraction from `work.Board`, and nothing else. A running step without a byte count adds
  nothing to the fill: the layer shows a spinner and how long it has run.
- Words sit beside the running brick when the window is wide enough, under the stack otherwise: what runs, how much of how
  much, how fast, and the time left as a range. When the job ends, the same place says how it ended. The stack never moves.
- Bricks are one to four rows tall, by the window's height. A half row separates bricks of two rows or more. In one-row
  stacks a brick over one of the same source is a shade darker, so two layers stay two.

| State | Mark | Brick | Words |
| --- | --- | --- | --- |
| waiting | none | dark | none, or how many of its parts are ready |
| running, counted | ▸ | fills | a percentage; what, how much, how fast |
| running, not counted | spinner | keeps what it has | how long it has run |
| done | ✓ | full | how long it took |
| kept | ✓ | full | already here |
| failed | ✗ | what it had, with the mark | what failed, why, what state things are in, what to do |
| stopped | ! | what it had | stopped |

Without colour the filled part is drawn with `█` and the rest with `·`; every state also has its mark and its word.

## States of the other screens

- **Drive.** Looking; none found (plug one in, look again); drives that cannot be used, each with its reason, never an option;
  the list could not be read. This Mac's own disks are never shown.
- **Plan.** Checking this Mac; ready; ready with a warning; blocked by a problem, with what to do and *check again*. Checks that
  pass are not shown. The security statement is always whole.
- **Erase.** Typing; not the name; checking the drive again; refused, with the reason. A drive that changed since the plan was
  shown is never accepted.
- **Password.** Asked; being checked; not accepted, asked again; closed. The field is emptied when it is submitted. The text is
  masked, so it is never in a frame; it leaves the dialog only through `Ask.Answer`.
- **Leaving.** Nothing runs: the app closes. A job runs: a dialog says what stopping leaves behind, then the job stops and
  cleans up, and only then the app closes. A closed window or a signal does the same without the question.
- **Too small.** Under 80×24 a message that fits the window, and what ctrl+c will do. The job goes on.

## Charm parts, and what is drawn by hand

| Part | Used for |
| --- | --- |
| bubbletea | one model, `tui.UI`; the window title, the terminal's own progress and status, the real cursor |
| bubbles `help`, `key` | every key hint and the key list; a key that does nothing now is disabled and not shown |
| bubbles `list` | the command list, the themes and the images |
| bubbles `textinput` | the drive's name, the password, a Model Identifier, an image's name |
| bubbles `viewport` | the log, the plan when the window is short, release details, licences |
| bubbles `spinner` | the one spinner |
| huh `Select`, `Confirm` | the Mac and drive questions; yes or no |
| lipgloss | layout, tables, dialogs composed over the screen, `StyleRanges` for the bricks |
| harmonica | the two springs: the menu's marker and the filling of layers, both with damping 1.0 |

Drawn by hand, and why:

- **The bricks.** bubbles `progress` cannot carry a label inside the bar and moves in whole cells. A brick is a row of text
  with `lipgloss.StyleRanges` over it and one of `▏▎▍▌▋▊▉` at its edge.
- **The wordmark and the splash.** There is no Charm part for a logo.
- **The menu and the rail.** Three and five words. A list would add filtering, paging and a second focus.
- **huh `Form` is not used.** It ends by sending itself messages, which would reach whatever dialog is on top by then. The
  fields are used directly, and the model reads the answer on enter.
- **bubbles `progress` is not used.** The stack is the progress display.
- **No mouse.** With mouse reporting on, text in the window can no longer be selected, and an error message is what people copy.

## Motion

The splash once (under a second, any key skips it), the menu's marker, the filling of layers, one spinner while uncounted work
runs. Ticks are scheduled only while one of these moves. `HAO_REDUCED_MOTION=1` or *Turn motion off*: values change at once,
there is no splash, and the elapsed time still counts, once a second.

## Sizes

From 100 columns the menu is a column at the left; under that it is a row in the header. The frame is at most 168 columns wide
and sits in the middle of a wider window. Prose wraps at 76 columns. Checked from 80×24 to 378×70.

## Words

Verb plus object on every action. An error says what failed, why, what state things are in and what to do. One word for a
thing: *installer*, *drive*, *image*, *layer*.
