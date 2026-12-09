# hao-tui: the hao app

One Go program that makes the macOS 27 USB installer: the questions, the job and the screen it is shown on. It also lists images,
looks for a NetBoot cable, and checks the release it came with. `DESIGN.md` is the screen's design.

**How users get it.** `src/build hao-app` makes one program for both architectures (row `hao_app`), a release carries it, and the
release's command opens it when no hao command is given (`pipeline/bootstrap.sh`; `HAO_CLI=1` keeps the plain questions). It finds
the release's `kit` and `runtime` beside itself. `licenses` collects the licence texts of the linked modules into
`cmd/hao-app/licenses.txt`; run it after a change of `go.mod`.

**The job.** `work/installer` is one `work.Job`. Nothing is erased before every file is here and checked.

| Step | By |
| --- | --- |
| The release's signature, before anything in it is read | `work/trust` |
| What the chosen Mac gets: its assembly, the release as that image sees it, the drive's record | `work/detect` |
| Password, erasing, the Recovery, ejecting | `work/root`: the same program once more, as root, with three requests |
| Downloads, whole files, four at once, each can be paused | `work/fetch` |
| hao's parts at the paths of their rows | `work/place` |
| macOS 27's images (straight to their place on the drive), BaseSystem, artwork, kernel | `work/apple27` |
| Tahoe's Intel drivers and tools, and its kernel collection builder | `work/tahoe`, `work/kcbuilder` (libraries cut out of a shared cache: `work/dsc`) |
| OCLP's older drivers; Apple's Kernel Debug Kit | `work/oclp`, `work/kdk` |
| The installer's Python packages | `work/pysite` |
| The parts that are not Go yet, one program each, out of sight | Python: `pipeline/make-on-mac --only ROW`, through `work/program` |
| The installation files, with a list of every file's checksum | `work/kit`: the plan and the recipes' files by `work/recipe`, edits by `work/patch`, OpenCore's files by `work/efi`. A release without the row `efi_record` still uses `pipeline/golden-run --stage-kit` |
| The Recovery's drivers | `work/installer` with `work/recipe` |
| OpenCore, the Recovery and the installation files on the drive, each read back | `work/write` |

Every part is the file its pinned sha256 says, or the job stops. The job's log goes where hao's commands keep theirs
(`~/Library/Logs/hao`), so `hao report` finds it.

**Building the system.** `work/assemble` puts macOS 27 together from the installation files, into an image file or onto a disk: the volumes, Apple's files, the drivers, each recipe's files (`work/overlay`), the snapshot. The app does not call it yet; `cmd/hao-assemble` does, in the builder VM, and
`cmd/hao-volumes` lists and compares volumes. Heavy programs of ours (`src/workers`) are run through `work/worker`. `cmd/hao-patch` makes, lists and applies patch packs.

**Not in the app yet.** Building an image, serving NetBoot and updating say what to type in Terminal. An installer that carries a
finished image cannot be made.

```sh
export GOTOOLCHAIN=go1.27.4
go vet ./... && go test -race ./...
go run ./cmd/hao-next --speed 60                                # every screen on a pretend Mac with a replayed job; password hao
go run ./cmd/hao-next --snapshot 156x41 --at 0.35 --no-color    # one frame as text
hao-app doctor; hao-app licenses                                # plain lines
hao-app make diskN --model MacBookPro9,2 --erase diskN          # the installer without a screen
HAO_IMAGE=FILE hao-app                                          # into a new 64 GB image file: no drive is touched
```

`TestAWholeInstaller` (`work/installer/real_test.go`) makes a whole installer from a real release without an administrator.

## Layout

| Package | What it holds |
| --- | --- |
| `cmd/hao-app` | The program: flags, what the screens ask of the engine, plain output, exit codes (0 done, 1 failed, 2 usage, 5 refused, 130 stopped) |
| `cmd/hao-next` | The same screens on a pretend Mac |
| `tui` | The screen: one Bubble Tea model over one job, known only through `work`'s events |
| `work` | Jobs, steps, events and their parts. No screen code |
| `engine` | What is read and decided without a job: the release, this Mac, which drives may be erased, images, models |
| `style`, `theme` | Eighteen dark themes as seeds, the roles made from them, and the glyphs |

The rules for refusing a drive are those of `tools/hao/src/disks.py`, checked in the app and again by the root helper.
`engine/testdata/release.json` is a shortened release as `pipeline/release-cut` writes it.
