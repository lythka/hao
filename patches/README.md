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

Each patch has a `patch.json`, an implementation and a `README.md`.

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
| `files` | Every file it adds or changes, with its origin or edit spec (`edits/*.json`). |
| `make_reads` | Repository paths outside the folder that `make.sh` stages or builds from (hashed by content); a `make.sh` that calls `src/build` lists the target's `src/` folder, `src/build` and `src/targets.json`. |
| `status` | `product`, `experiment`, `dev`, `diagnostic`, `unfinished` or `deprecated`. It says what the patch is for, not whether it works. |
| `proven_on` | Boots that proved the recipe: each names the digest it proved. |

| Stage | Implementation | Runs |
|---|---|---|
| `oclp-hook` | `src/hook.sh`, `src/kc-hook.sh`, or both | `hook.sh` inside OCLP's root patch; each `kc-hook.sh` after it, in set order, on the live System. |
| `post` | `apply.sh` | After userspace installation, on the finished volumes. |
| `recovery` | `apply.sh`, optional `make.sh` and `kexts.txt` | In the Recovery build ([pipeline/recovery](../pipeline/recovery)). |

## Identity and proof

A recipe is identified by the bytes it installs: `python3.14 -I pipeline/patches.py digest NAME` (`--parts` lists
what is hashed). The digest covers the folder's files (hooks, `src/`, `apply.sh`, `make.sh`, `kexts.txt`), the
operative fields of `patch.json` (`stage`, `applies`, `inputs`, `pack`, `variant`, `replaces`, `requires`, `optional`,
`needs_any`, `make_reads`), each `files` entry and edit spec without its `reason` and `note` text, each input row's
sha256, path and `# check:` lines, and the content of the `make_reads` paths. It leaves out documents (`*.md`),
`tests/`, comments in rows, `status`, `proven_on`, the folder name, and source whose output is an input row
(`build/`, a `make` and the compiled sources beside it).

There is no revision to bump and no tracker to regenerate. A boot test adds a `proven_on` entry with the digest it
proved; the entry counts while the recipe has that digest. A change to the bytes makes the recipe unproven (the old
entry stays as history); a change to a README or a test keeps the proof.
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
