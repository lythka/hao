# Verify a release

For checking a hao release before making an installer.

The release's `hao` bootstrap carries the owner's SSH public key, fingerprint
`SHA256:HPvLz28RozOa/bJ+7bJ0ha4s27LBEjQ/B3TxSqQCdek`. Verify that fingerprint
through a trusted copy of this project before trusting a newly downloaded bootstrap.

## What a release holds

A release is the GitHub release `vX.Y.Z` of hao-patcher ([Versioning](versioning.md)). Its page lists these files:

| File | What it is |
|---|---|
| `hao` | The command you run: a short shell script you can read |
| `release.json` | Every file the installer uses, each with its origin, size and SHA256 |
| `SHA256SUMS` | Checksums of `hao`, `release.json` and the archive |
| `release.json.sig`, `SHA256SUMS.sig` | SSH signatures of those two files |
| `hao-vX.Y.Z.tar` | Everything of ours in one archive: the installer's files, hao-runtime's archives, the compatibility fixes, the cache builder and the pinned build tools |

`release.json` lists each file inside the archive under `assets`, with its own size, SHA256 and the commit that
built it. Apple's files and third-party tools (Python, the Kernel Debug Kit, OpenCore) are not on the page: hao
downloads them from their publishers, pinned by SHA256 in `release.json`.

## Automatic checks

`sh hao` verifies the SSH signatures on `release.json` and `SHA256SUMS` with
namespace `hao-release`. It then checks the release manifest's checksum, the archive's
SHA256, and the SHA256 of each file it takes from the archive or downloads, before
extracting or executing it. A failed signature,
hash, download or architecture check stops with exit status 4. Finished, verified
downloads are kept for the next run.

The manifest pins the code snapshot, Python for each architecture, LLVM tools,
our binaries, and Apple's inputs. A release is cut once from one clean commit, and
the tag `vX.Y.Z` names that commit (`hao verify-release vX.Y.Z` checks it).
Development after that cut cannot change the pinned files. Fixes ship as a new version;
no published file is ever replaced.

## Check by hand

Download the files of one release. Save the trusted public key as `owner.pub`, then run:

```sh
ssh-keygen -lf owner.pub
{ printf 'hao-release '; cat owner.pub; } > allowed-signers
ssh-keygen -Y verify -f allowed-signers -I hao-release -n hao-release -s release.json.sig < release.json
ssh-keygen -Y verify -f allowed-signers -I hao-release -n hao-release -s SHA256SUMS.sig < SHA256SUMS
shasum -a 256 -c SHA256SUMS --ignore-missing
```

Both signature checks must succeed and every downloaded file must say `OK`.
Files you have not downloaded are skipped. Check the bootstrap itself against the
signed checksum list before running it when verifying manually.

To check one file inside the archive against `release.json`, for example the installer's files (`hao-kit`):

```sh
tar -xOf hao-vX.Y.Z.tar hao-kit-vX.Y.Z.tar.gz | shasum -a 256
plutil -extract assets json -o - release.json | grep -B4 -A4 hao-kit
```

A release that is not signed has no `.sig` files on its page; `hao` says so when it runs, and the checksums are the
only check (skip the two `ssh-keygen -Y verify` lines). Four caches made on a test Mac cannot yet be rebuilt from
source; the [reproduction exception](reproduce.md#what-must-match) covers them.

## The USB installer

`hao create-installer` checks the signed `release.json` before it reads anything in it, and every file it downloads
or takes from the archive against that file's SHA256 there, before it erases the drive. It then writes the drive and
a manifest of every file on it. When `hao install` starts from the drive, it checks `release.json` against its
signature again, checks that it is the one the drive was made with and that the manifest names, and reads every file
on the drive against the manifest before it erases the internal disk.

The check on the target runs hao from the same drive, so it finds damage and changes made after the drive was
written; it cannot prove that a drive someone else made is genuine. Make the installer yourself, on your own Mac,
from a release whose signature holds, and keep the drive in your hands. A hao release accepts no unsigned
`release.json`; a test release that was cut unsigned accepts only itself.
