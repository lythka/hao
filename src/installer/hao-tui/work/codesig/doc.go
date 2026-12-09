// Package codesig reads, checks and writes what hao's tools need of Mach-O files, fat files and embedded code
// signatures. It is the Go form of hao-runtime's hao_fat.py, hao_codesig.py and the readers of hao_macho.py, rule for
// rule: the same answer, the same refusal and the same bytes for the same input.
//
// What it promises:
//   - Every reader ends and refuses malformed or cut input with an error, never a panic. A refusal's text is the
//     Python's.
//   - LoadCommands is the one walk of load commands; Slices, Combine, Build and ReplaceSlice are the one reader and
//     writer of fat files (big-endian fat32, 16 KiB alignment, every other slice byte for byte).
//   - Parse and Check decide about a signature as hao's runtime does (src/libval.c): the CodeDirectory of highest hash
//     rank, the sealed blobs, every page hash, nothing used from outside the hashed range.
//   - BindSpecialSlots and TrimSignature change an ad hoc signature in place; nothing here makes a signature.
//     AdHoc starts macOS's own /usr/bin/codesign for that.
//   - Private, DirUnshared and UnsharedDir say whether somebody else could change a folder that codesign is given.
//
// The API only grows: nothing exported here changes its meaning.
package codesig
