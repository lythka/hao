# Notices

`netboot-server.py`, the tests and the files in `ipxe/` are original to hao-patcher and covered by the repository's
[MIT license](../../../LICENSE), except as below.

## iPXE (GPL-2.0)

The NetBoot booter `snponly.efi` that `ipxe/build-ipxe.sh` builds is iPXE v2.0.0
(https://github.com/ipxe/ipxe, tag `v2.0.0`, commit 12798ec29aa8a64d8675c4378b99f5fe28447afb), licensed under the
GNU General Public License version 2; individual files carry their own declarations (GPL-2.0-or-later, many also
under iPXE's Unmodified Binary Distribution Licence), see `COPYING`, `COPYING.GPLv2` and `COPYING.UBDL` in the iPXE
source. `ipxe/quiet-banner.patch` modifies iPXE source and
is distributed under the same license; `ipxe/embedded.ipxe` and `ipxe/local-console.h` are built into the booter.
iPXE's source is not in this repository: the build script clones the pinned tag and checks the commit. Whoever
distributes the built booter must also offer that iPXE source, these patches and the build script. A release that
publishes the booter (input row `netboot_booter`) publishes them beside it as `ipxe-v2.0.0-source.tar` (input row
`netboot_booter_source`, made by `ipxe/source-tar.py`: every file of iPXE at the pinned commit, this notice and
`ipxe/`), listed in its release.json "sources" and SHA256SUMS.

## musl `elf.h` (MIT), a build input only

iPXE's host tool `util/elf2efi` needs `<elf.h>`, which macOS lacks. The build script downloads musl v1.2.5's
`include/elf.h` (https://git.musl-libc.org/cgit/musl/tree/include/elf.h?h=v1.2.5, MIT license, Copyright © 2005-2020
Rich Felker, et al.), checks its sha256 and uses it to compile that host tool. It is not part of the booter.
