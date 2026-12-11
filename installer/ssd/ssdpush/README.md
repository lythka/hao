# ssdpush

The receiving end of image transfers. `ssdpush-agent` runs on the target Mac (as
root for a raw disk), reads the frame stream that `ssdimg push` sends, checks each
chunk's BLAKE2b hash, writes it and reads it back. `ssdinstall` plays an image
bundle into the same agent, from a USB disk or from the build Mac's NetBoot server
over HTTP ([`src/installer/netboot`](../netboot/README.md): a search, a handshake code both
screens show, then the same frames and checks; a dropped connection resumes at the
frame it stopped on). The Recovery's "Reinstall macOS"
([`patches/rec-reinstall`](../../../patches/rec-reinstall)) uses it.

```sh
ssdinstall find-servers                         # servers that answer the search
ssdinstall list-images [DIR... | --find | --server URL | --all]   # --all: volumes, then servers
ssdinstall pull URL                             # the network's rate: read and check, write nothing
ssdinstall install BUNDLE|URL TARGET [--file] [--yes] [--agent PATH] [--startup]
```

Without `--yes`, `install` prints `ASK erase NAME` and writes nothing until NAME
comes back on stdin. `DONE` reports the write rate and the CPU time of `ssdinstall`
and the agent.

## Build

```sh
python3.14 -I release/build/build ssdpush-agent --into src/installer/ssdpush   # or: zsh src/installer/ssdpush/ssdpush-agent [ZSTD_SOURCE]
```

`ZSTD_SOURCE` is an unpacked [zstd](https://github.com/facebook/zstd) 1.5.x release
(default `store/cache/zstd/zstd-1.5.7`); only its decompressor is compiled in, under
zstd's BSD license. The script builds `ssdpush-agent-macos-x86_64` (SSSE3/AVX
BLAKE2b, for the target's macOS Recovery) and `ssdpush-agent-macos` (for local
tests) in this folder; they are not tracked. `ssdinstall` is built by
`patches/rec-reinstall/make.sh`.

## Use

See `tools/bin/ssdimg --help` and `src/installer/ssdimg/push.py`. A push overwrites the
selected disk: run it only against a target booted into a Recovery with SSH, after
confirming the disk. `ssdimg verify` re-reads a disk without writing.

The protocol hash-checks and reads back every chunk, so a completed transfer
proves the disk holds the image. It does not prove that the image boots.
