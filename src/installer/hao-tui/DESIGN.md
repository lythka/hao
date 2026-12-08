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
- **Form.** A menu of three (Make installer, Images, NetBoot) and a page of two columns: at the left what the person does, at the
  right the thing it is about. On Make installer that is the installer itself, from the first question to the end. A rail of
  five steps is over it. Everything rarely needed is in the command list (ctrl+k). Questions that stop the work are dialogs on
  one stack; the page behind one is dimmed.
- **Seed.** `theme/seeds.go`, dark only. Unicode glyphs with an ASCII tier. Rounded edges for dialogs; no other frames.

Calm is the rule: one idea on a screen, few words, nothing that moves or is coloured without a reason. Three things carry the
identity. **The splash**, once. **The line** under the header in the four sources' colours, which is the whole job's progress on
every page while one runs. **The stack.** Mode is Operate everywhere but the splash. One rule of the design language is
overridden: the wordmark carries a gradient, and the edge of what erases something runs from amber to red. Nothing else does.

## The Make screen

The first layer (the drive) is at the bottom, the last (written and checked) on top, as the installer is made. The stack is there
from the first question: empty, then with what is downloaded for each layer in the plan, then filling. It never moves.

- A layer is a block of its source's colour, and beside it its name and what it is. No word is ever on a colour. What is not
  there yet is the same colour, dark, so the whole sandwich can be read at the first second.
- Those words do not change while the layer is made. Only the fill, the mark and one short value at the right do.
- The filled part is the layer's fraction from `work.Board`, and nothing else. A running step without a byte count adds nothing to
  the fill: the layer shows a spinner and how long it has run.
- The left column says what runs now, up to four things side by side, each with its bar, how much of how much and how fast; under
  it, what is finished. A thing is there once, when it has ended. Small downloads are one line together. When the job ends, the
  same column says how, and what to do.
- Blocks are one to four rows tall, by the window's height, with half a row between them from two rows on. In one-row stacks a
  block over one of the same source is a shade darker, so two layers stay two.

| State | Mark | Block | Value |
| --- | --- | --- | --- |
| waiting | none | dark, or what is there of it | in the plan its download, otherwise none |
| running, counted | ▸ | fills | a percentage |
| running, not counted | spinner | keeps what it has | how long it has run |
| done | ✓ | full | how long it took |
| kept | ✓ | full | here |
| failed | ✗ | what it had | failed |
| stopped | ! | what it had | stopped |

Without colour the filled part is drawn with `█` and the rest with `░`; every state also has its mark and its word.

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
| bubbletea | one model, `tui.UI`; the window title, the terminal's own progress and status, the real cursor, the mouse, the clipboard, whether the window is in front (a job that ends behind others sends a notification) |
| bubbles `progress` | every bar: the line under the header, each running step, each row of each block |
| bubbles `help`, `key` | every key hint and the key list; a key that does nothing now is not shown. A hint can be clicked: it presses its key |
| bubbles `list` | the command list, the themes and the images |
| bubbles `textinput` | the drive's name, the password, a Model Identifier, an image's name |
| bubbles `viewport` | the plan when the window is short, the release, the licences |
| bubbles `spinner` | the one spinner |
| huh `Select`, `Confirm` | the Mac and drive questions; yes or no |
| glamour | what there is to read about the release, in the theme's colours |
| log | the log's lines |
| lipgloss | layout; `table` for labels and values; `list` for things to do in order; layers for dialogs and for what can be clicked; blended edges for what erases something |
| harmonica | the springs: the splash, the menu's marker and the filling of layers, all with damping 1.0 |
| ultraviolet | the cell buffer that grounds and dims a screen |

Drawn by hand, and why:

- **The wordmark.** There is no Charm part for a logo.
- **The menu and the rail.** Three and five words. A list would add filtering, paging and a second focus.
- **huh `Form` is not used.** It ends by sending itself messages, which would reach whatever dialog is on top by then. The
  fields are used directly, and the model reads the answer on enter.

The mouse can be turned off in the command list, to select text. A failure is copied with `c`.

## Motion

The splash once (1.6 seconds, any key skips it), the menu's marker, the filling of layers, one spinner while uncounted work runs.
Ticks are scheduled only while one of these moves. `HAO_REDUCED_MOTION=1` or *Turn motion off*: values change at once, there is no
splash, and the elapsed time still counts, once a second.

## Sizes

From 100 columns the menu is a column at the left; under that it is a row in the header. A page has its two columns from 130
columns on; under that a running job has the stack under its words, and the questions are alone. The frame is at most 168 columns
wide and sits in the middle of a wider window. Prose wraps at 72 columns. Checked from 80×24 to 378×70.

## Words

Verb plus object on every action. An error says what failed, why, what state things are in and what to do. One word for a
thing: *installer*, *drive*, *image*, *layer*.
