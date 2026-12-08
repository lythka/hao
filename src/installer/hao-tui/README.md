# hao-tui: the hao app

The hao app in Go with Bubble Tea: make the USB installer, choose what the image contains, check this Mac, read what a release installs and how an
image is built, and choose one of eighteen dark themes. `create-installer` asks the same questions as the Python
command, applies the same drive refusals and shows the same plan. The installer's questions and decisions are Go;
NetBoot and Tools run the real Python hao with `--log json` and show its events (the demo plays recordings of its
real output). DESIGN.md is the design and the map of Charm tools.

**What runs.** The app asks the questions, checks the drive and shows the plan; hao (the Python command of the same
release or checkout) erases, downloads, builds and serves, streamed into the app. The administrator password is asked
once, before a run: hao never prompts behind the app (`HAO_APP`, `tools/hao/src/admin.py`). `--dry-run` uses this Mac's
real drives and writes nothing; `--demo` is a pretend Mac and a pretend run.

**How users get it.** `src/build hao-app` makes one program for both architectures (row `hao_app`), a release carries
it, and the release's command opens it when no hao command is given (`pipeline/bootstrap.sh`; `HAO_CLI=1` keeps the
plain questions). Beside it are the release's `kit` and `runtime`, which it runs hao from. `licenses` collects the
licence texts of the linked modules into `cmd/hao-tui/licenses.txt`; run it after a change of `go.mod`.

**Packs are shown, not chosen.** hao builds every pack a release has for a Mac, so Configure offers the Mac or the
generic image and says why each pack is fixed.

**Not yet proven:** an image build, a drive written and a NetBoot serve started from the app on real hardware.

```sh
go test ./...
go build -o hao-tui ./cmd/hao-tui && codesign -s - hao-tui
./hao-tui create-installer --release PATH/release.json --demo
./hao-tui create-installer --release PATH/release.json --dry-run [--model MacBookPro9,2] [/dev/diskN]
./hao-tui create-installer --release PATH/release.json --snapshot 156x41     # the first screen, for reviews
./hao-tui --release PATH/release.json --demo                     # the whole app: Home, Check, Release, ...
./hao-tui doctor | cat; ./hao-tui themes --list                  # in a pipe: plain lines
./hao-tui netboot --demo; ./hao-tui tools --demo                # install over a cable; the rest of hao, live
```

`--accessible` (or `ACCESSIBLE=1`) asks huh's plain questions for screen readers. `HAO_THEME=id` picks a theme for one run, `HAO_REDUCED_MOTION=1` turns motion off, `HAO_DEMO_TICK=35ms` speeds the
demo build up for recordings. The choice made in the app is kept in `~/Library/Application Support/hao/tui.json`.

## The new app

`tui`, `tui/dialog` and `cmd/hao-next` are the app that replaces `app`, `ui` and `cmd/hao-tui`: one model over one job of
package `work`. DESIGN.md is its design. Until the engine is joined to it, `hao-next` runs it on a pretend Mac with a
replayed run and touches nothing.

```sh
go run ./cmd/hao-next --speed 60                       # the app; the pretend Mac's password is hao
go run ./cmd/hao-next --snapshot 156x41 --at 0.35      # one frame; --no-color, --press enter,enter, --fail-at make:oclp_hardware
go run ./cmd/hao-next make disk4 --erase disk4 --model MacBookPro9,2 --password "" | cat
go test ./tui -run Golden -update                      # write the golden files again, then read the difference
```

## Layout

| Package | What it holds |
| --- | --- |
| `app` | The shell: header with the provenance rule, sidebar (tabs under 100 columns), footer, the animation clock, splash, command palette, theme picker, help, toasts; the screens Home, Image (the composer: the Mac from OCLP's table, the packs, saved as a profile), NetBoot, Check, Tools, Release, How it works, Themes, Settings, and the installer adapter. `commands.go`: palette, picker and help on Bubbles list and help; `haorun.go`: one run of the Python hao as a table; `panel.go`: panels, tiles and columns. |
| `theme` | Eighteen dark themes as seeds, derived in OKLCH and raised to their contrast floors; `theme_test.go` holds every one to them. |
| `engine` | No UI. Release and data files, the Mac choices, the plan rows, drive listing and refusals (a port of `tools/hao/src/disks.py`), the drive identity re-check before erasing, a plist reader, the runners (`HaoCreate`, `DryRun`, `Demo`, `NoHao`), `Hao` (the Python hao's `--log json` events; `demo/*.jsonl` are recordings of its real output with paths shortened to ~) and `Ethernet` (wired ports and their link). |
| `ui` | The installer: Mac → Drive → Plan → Make → Done, the typed-name erase question, the build dashboard (whole-run bar, per-step times, rate sparkline, log) and the end card. |
| `cmd/hao-tui` | Flags, the terminal check, the end card left in the scrollback, and exit codes (0 done, 1 failed, 2 usage, 5 refused, 130 stopped). |
| `style` | Roles to Lip Gloss styles, glyph tiers, `Ground` (an Ultraviolet pass that gives unstyled cells their surface), `Bar` (Bubbles progress), `Huh` (the huh theme). |

## Parity with the Python command

- `engine.FakeMac` answers `diskutil` exactly like `FakeMac` in `tools/hao/tests/test_installer.py`. The refusal
  strings in `engine/disks_test.go` are the Python ones.
- The plan's Fixes count is one per recipe in the release's set, as `builder.recipes_by_pack` counts them.
- `engine/testdata/release.json` is a trimmed release as `pipeline/release-cut` writes it.
- This Mac's own disks never appear on the drive screen, even if `diskutil` lists one.

The screen fits exactly at every size from 64×18 to 378×70. Below 64×18 it asks for a larger window.
