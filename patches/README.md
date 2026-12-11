# Patches

A patch is one ordered change to the image or its Recovery. Each folder here holds one patch: its recipe, the
source it builds, and its tests. A set in `pipeline/sets/` lists the patches an image uses, in order;
`patches.py tracker` lists every patch with its digest, stage, sets and proof.

```sh
python3.14 -I pipeline/patches.py plan pipeline/sets/golden-gate-26B131.txt pipeline/targets/mbp92.json 25G342 \
  --locks pipeline/inputs/golden/26B131:pipeline/inputs/25G342:pipeline/inputs/common
python3.14 -I pipeline/patches.py path golden-gate-corespotlight-compat
python3.14 -I pipeline/patches.py check
```

## Patch format

Each patch has a `patch.json` and a `README.md`. Its files are declared (`files`, with `edits/*.json`) and installed
from the overlays that `pipeline/materialize.py` makes on the build Mac; that is the one patch mechanism. What only
the target can do (link the kernel collections, `kc.bind`, stamps, native identities, generated records, the ESP) is the recipe's one declared target step (`target_step`), the stage's script.

```json
{
  "stage": "oclp-hook",
  "pack": "base",
  "inputs": ["darwin27_kernel"],
  "status": "experiment",
  "requires": {"os": ["26B131"], "donor": ["25G342"], "cpu": "any", "gpu": "any", "firmware": "any"},
  "proven_on": [{"model": "MacBookPro9,2", "os": "26B131", "donor": "25G342", "digest": "735a7b94...",
                 "evidence": "laptop boot 2026-11-19, image 8305fdd"}]
}
```

| Key | Meaning |
|---|---|
| `stage` | When it runs (see below). |
| `pack`, `variant`, `replaces` | Where it belongs ([docs/layout.md](../docs/layout.md)). |
| `requires` | Where it is valid ([docs/requires.md](../docs/requires.md)); older recipes have `applies`. |
| `inputs` | Input row names, resolved from `pipeline/inputs/BUILD/`, then `pipeline/inputs/common/`. The patch sees each as `inputs/NAME`. |
| `optional`, `needs_any` | An optional group: skipped when its inputs are missing. |
| `files` | Every file it adds or changes, with its origin or edit spec (`edits/*.json`). An origin is a row (`row`, with `source` inside it), a file of the recipe folder (`file`), a `make.sh` output (`build`: a file or folder of `build/`, each file with its staged mode), a folder (`"folder": true` with `install` mode and owner, made even when empty), or nothing (made on the target); recovery recipes also have `system` and `moved_from` (`pipeline/stages/rec-files.py`). An archive of a row is unpacked with `"unpack": true` (below). An edit with `after` is applied on the target by the recipe's step (deferred). An entry with `"layer"` (`hardware`, `boot-and-esp`, ...) is a file that a layer before the recipes installs ([docs/building.md](../docs/building.md#layer-order)) and this recipe answers for: the note says what it is for, `row` names what it comes from, and nothing happens at the recipe's turn. `<ESP>/...` is the EFI partition outside its `EFI` folder. |
| `target_step` | Optional: `{"script", "reads", "writes", "why"[, "whole": true]}`. The stage's script (below), the rows (`row:NAME`) and installed paths it reads, every installed path it makes, changes or removes on the target (`row:NAME!FILE`: every path that file of the input lists, e.g. hao-runtime's embed manifest), and why only the target can do it. Without `whole` it runs after the recipe's overlay files and does only that. `patches.py check` requires it exactly when the script exists; a recipe without one has no script. In every generated set, each installed path it reads (and each path a precondition wants present) must be provided before its turn: by an earlier recipe's files or step writes, or by `pipeline/step-reads.json` (paths the layers before the recipes provide, reads a step accepts absent or folded, steps that remove what they write). |
| `preconditions` | Optional: `[{"path", "present": true/false, "why"}]`, installed paths the build checks at the recipe's turn before installing anything of it (a refusal a script used to make on the target's state). |
| `make_reads` | Repository paths outside the folder that `make.sh` stages (hashed by content), and the row file of a donor the step gets from the build instead of `inputs`, so another donor changes the digest; `release/build/targets.json#NAME` is one build-table target. |
| `status` | `product`, `experiment`, `dev`, `diagnostic`, `unfinished` or `deprecated`. It says what the patch is for, not whether it works. |
| `proven_on` | Boots that proved the recipe: each names the digest it proved and, computed, its installed output (`output`). |

| Stage | Target step script | Runs |
|---|---|---|
| `oclp-hook` | `src/kc-hook.sh` | Files from the overlays, or the step on the live System, in set order. |
| `post` | `apply.sh` | Files from the overlays, or the step after the snapshot, on the finished volumes. |
| `recovery` | none: declared files only, optional `make.sh` and `kexts.txt` | In the USB installer's Recovery (`hao create-installer`, [stages/rec-files.py](../pipeline/stages/rec-files.py)). |

A recipe with a target step installs its other files from the overlays first; a step marked `whole` (each says why)
still installs every file it declares.

### Unpacked archives

`"unpack": true` with `"source": "ARCHIVE!MEMBER"` installs what unpacking that archive of the row puts at the entry's
path: every member at or under MEMBER (with `"tree": true`), or the one member. ARCHIVE empty means the row file is the
archive. Read by `pipeline/materialize.py` (`archive_members`):

| Archive | As | Each member keeps |
|---|---|---|
| tar, `.tar.gz` | `tar -xp --numeric-owner` | mode, numeric owner, mtime, flags (`SCHILY.fflags`), extended attributes (`LIBARCHIVE.xattr.*`, else `SCHILY.xattr.*`), symbolic links; a member archived `compressed` is stored compressed again |
| ditto cpio (`070707`) | `ditto -x` | mode, numeric owner, mtime; each `._NAME` AppleDouble entry becomes NAME's extended attributes (its Finder info as `com.apple.FinderInfo`, a resource fork as `com.apple.ResourceFork`) and is not installed |

Every folder entry of the archive is made, or given its attributes when it is already there, as `tar -xp` does.
`exclude` lists paths under the tree left out with everything below them (what a script removed after unpacking);
`install` holds what a script changed after unpacking: `owner` (chown -R), `flags` (added to every file and folder,
not to a link: chflags -R), `mode_clear` (`"0022"`: chmod -R go-w) and `drop_xattrs` (xattr -r -d), never `mode`.
The manifest carries each file's and folder's `xattrs` (hex), folders' `"set": true` and the links (`links`: target,
mode, owner, mtime); the installed output (`patches.py outputs`) hashes all of them.

## Identity and proof

A recipe is identified by the bytes it installs: `python3.14 -I pipeline/patches.py digest NAME` (`--parts` lists
what is hashed). The digest covers the folder's files (hooks, `src/`, `apply.sh`, `make.sh`, `kexts.txt`), the
operative fields of `patch.json` (`stage`, `applies`, `inputs`, `pack`, `variant`, `replaces`, `requires`, `optional`,
`needs_any`, `make_reads`, `target_step`), each `files` entry and edit spec without its `reason` and `note` text, each input row's
sha256, path and `# check:` lines, and the content of the `make_reads` paths. It leaves out documents (`*.md`),
`tests/`, comments in rows, `status`, `proven_on`, the folder name, and source whose output is an input row
(`build/`, a `make` and the compiled sources beside it).

There is no revision to bump and no tracker to regenerate. A boot test adds a `proven_on` entry with the digest it
proved; the entry counts while the recipe has that digest. A change to the bytes makes the recipe unproven (the old
entry stays as history: entries are never deleted); a change to a README or a test keeps the proof.

A proof also carries over by installed output. `patches.py outputs --overlays DIR... --write` (from a
`materialize.py` run with the store) records each recipe's installed-output hash in `pipeline/proof-outputs.json`,
keyed on its current digest: every declared file as made (path, sha256, mode, owner, flags), each file made on the
target by its declaration, the content of its input rows and, for a recipe with a target step, that step's content.
Where a proof's `output` equals the recorded output of today's digest, the recipe counts as proven (`check`,
`release-gate`, the tracker), citing that proof: a source move, a deleted hook or a new declaration key keeps the
proof; a different output does not. `--backfill-from COMMIT` adds the output to the proofs (and owner waivers) of
COMMIT's digests. `patches.py proofs NAME` lists the current, carried and archived proofs.
Re-run `patches.py outputs --write` after a change that alters digests; an output recorded for another digest is
not used.
`python3.14 -I pipeline/patches.py diff A B` (two commits or two `release.json` files) lists the recipes whose digest
changed: those need testing again.

The README says what the patch does and why, how it works and what it needs, how to check it on a built image and
what has been tested. It is a document: `patches.py check` asks only that it exists.

`patches.py tracker OUT` and `patches.py catalog OUT` write the tracker and the file catalog at cut time; they are not
committed. [docs/MANIFEST.md](../docs/MANIFEST.md) is committed and the pipeline tests fail when it is stale
(`patches.py manifest`).

[CONTRIBUTING.md](../CONTRIBUTING.md#worked-example-one-recipe-change-clone-to-pull-request) walks one change from
clone to pull request.

## Sets

`golden-gate` holds the compatibility patches of the default image; development agents, captured account state and
warm-up caches are not part of it. `recovery` holds the Recovery patches (`rec-*`). Patches that modify disks or the
operating system run only in the builder VM, never on the host.
