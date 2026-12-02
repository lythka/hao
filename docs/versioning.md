# Versioning and releases

hao versions are `x.y.z`. While `x` is 0, hao is in initial development and anything may change. Like OpenCore Legacy
Patcher and OpenCore, hao started at 0.0.1 and counts up.

| Part | Changes when |
|---|---|
| `x` | updating needs a reinstall |
| `y` | a new macOS build, Mac model, feature or requirement |
| `z` | fixes only |

- **0.1.0** is the first version a user can build and install end to end, proven on hardware.
- **1.0.0** is the first version an end user installs with no developer tools.
- **Pre-release labels** are optional and rare: `-alpha.N` installs end to end on one model with known gaps, `-beta.N` has
  everything planned in, `-rc.N` has no known blocker.
- Development builds of `main` are not tagged.
- Each planned version has a [milestone](https://github.com/lythka/hao-patcher/milestones).

## One release, one name

A release lives in one place: the GitHub release `vX.Y.Z` of hao-patcher. The version is its only name: the tag, the
file names and `release.json`'s `"release"` and `"version"` fields. The macOS build it installs is a field of
`release.json` (`"golden_build"`, e.g. `26B131`), not part of the name. The release page holds:

| File | What it is |
|---|---|
| `hao` | the bootstrap: the command the README's line runs |
| `release.json` | every file the installer uses, each with its origin, size and sha256 |
| `SHA256SUMS` | the sha256 of every other file on the page except the signatures |
| `release.json.sig`, `SHA256SUMS.sig` | the owner's SSH signatures, when the release is signed |
| `hao-vX.Y.Z.tar` | every file of ours: the builder kit, the hao-runtime archives, the compatibility fixes, the build tools |
| `ipxe-v2.0.0-source.tar` | the corresponding source of the NetBoot booter (iPXE, GPL-2.0) in `hao-vX.Y.Z.tar`: iPXE at its pinned commit, our patches and build script (`release.json` `"sources"`); hao never downloads it |

hao-runtime has no release of its own. `release.json` names its commit (`"hao_runtime"`) and its payload archives with
their sha256 (`"hao_runtime_archives"`); the archives are members of `hao-vX.Y.Z.tar`.

Everyone runs the same line:

```sh
curl -fsSL https://github.com/lythka/hao-patcher/releases/latest/download/hao | sh
```

`latest` is the only place that asks GitHub for the newest release. The `hao` it downloads names its own version and
fetches every other file from `releases/download/vX.Y.Z/` (or from the publisher `release.json` pins). A prerelease, or
any other version, runs the same way with its version in place of `latest`:

```sh
curl -fsSL https://github.com/lythka/hao-patcher/releases/download/vX.Y.Z/hao | sh
```

## Cut once, test, publish

1. **Choose the version first.** A version is used once. One that fails is never cut again: the fix is the next
   version. `pipeline/release-cut` refuses a version whose record says it was withdrawn or was cut from another commit,
   or whose tag names another commit.
2. **Cut it once.** `pipeline/candidate-cut COMMIT --version vX.Y.Z` (or `pipeline/release-cut --write ... --version
   vX.Y.Z --stage DIR`) writes the release page's files. There is no candidate cut and no second, final cut: the
   `release.json` that is tested is the one published, byte for byte. A cut from the same commit gives the same bytes.
   Recipes not yet validated are listed in `release.json` (`"unvalidated"`); the cut does not refuse them.
3. **Test it the user's way before it is public.** `pipeline/release-test local DIR --image stick.img` serves the staged
   folder on 127.0.0.1 and runs the README's line against it, ending in `create-installer --image`. The bootstrap takes
   the staged address from `HAO_RELEASE_BASE`, which it accepts only for a loopback address and which nothing else
   reads.
4. **Sign it** (when it is signed): the owner signs `release.json` and `SHA256SUMS` with the offline key. The signatures
   are separate files: the signed bytes do not change.
5. **Publish it** as an immutable prerelease titled "testing, not yet recommended": first as a draft, which the
   publish checks read, then published from that draft. GitHub's `latest` skips a prerelease, so the README's line
   keeps giving the last announced release.
6. **Check what was published.** `pipeline/release-test published vX.Y.Z DIR`: the published `SHA256SUMS` is the staged
   one, byte for byte. It lists every other file.
7. **Walk it through on hardware.** The owner installs it on the target Mac from the published page. The record is
   `docs/releases/vX.Y.Z.md` ([format](releases/README.md)): that walkthrough, not a recipe flag, is the release's proof.
8. **Announce it** after the walkthrough passes: mark it latest. Only then does the README's line give it.

No tag moves and no file is replaced under a published name.

### Publishing and announcing

Upload a draft (the files of the staged folder; add the two `.sig` files when signed):

```sh
gh release create vX.Y.Z --repo lythka/hao-patcher --draft --target COMMIT --prerelease --latest=false --title "hao vX.Y.Z (testing, not yet recommended)" --notes-file NOTES.md DIR/hao DIR/release.json DIR/SHA256SUMS DIR/hao-vX.Y.Z.tar DIR/ipxe-v2.0.0-source.tar
```

Run the publish checks on the draft: the draft must hold exactly the tested stage's files, its signatures must verify,
and every file must rebuild from the release commit (except those
[Reproduce](reproduce.md#what-must-match) lists). Only when they pass, and with the owner's go, publish the draft
(it stays a prerelease):

```sh
gh release edit vX.Y.Z --repo lythka/hao-patcher --draft=false
```

Announce, after the owner's walkthrough:

```sh
gh release edit vX.Y.Z --repo lythka/hao-patcher --prerelease=false --latest --title "hao vX.Y.Z"
```

The repository's immutable-releases setting keeps a published release's tag and files as they were published; its
title and notes stay editable.

### Definitions between releases

Newer runtime definitions (`hao update`, `hao upgrade`) are published between releases, signed with the same key in
their own namespace, `hao-definitions`, so a release signature never passes for definitions or the other way round.
`pipeline/definitions-index OUT FILE.haodefs... [--index CURRENT]` writes the index (`definitions.json`) and the files
under their header names, refuses a changed file under a published version, and prints the signing command. Publish
`definitions.json`, its `.sig` and each new file with its `.sig` where `tools/hao/data/host.json`
`"definitions_index"` points.

### A failed release

A release that fails its walkthrough stays unannounced. Its title becomes "hao vX.Y.Z (withdrawn: WHY)", its notes say
why, and its record says `withdrawn: WHY`. Its files stay as they were published. The fix is the next version.

GitHub's prerelease flag says whether a release is announced. `release.json`'s own `"prerelease"` says something else:
that the version is a pre-release version (every channel, until a final one exists).
