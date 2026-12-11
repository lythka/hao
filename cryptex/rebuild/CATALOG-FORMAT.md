# The binary Swift metadata catalog (format version 1)

The cache builder on a user's Mac reads the Swift metadata catalog only in this form (`swift-catalog.bin`, row
`swift_metadata_catalog`, the release's published catalog). It is a deterministic, lossless conversion of the JSON
catalog `make swift-filter` writes (`release/build/build cache-builder`: `catalog/catalog.json` -> `swift-catalog.bin`). The JSON
stays a build input of this repository's own pipeline and is never published. The format is public and plain: no
obfuscation. Reader and writer: `src/dyld_rebuild/swift_catalog_binary.py`
(`python3 -m dyld_rebuild.swift_catalog_binary encode|decode`).

## Header (88 bytes, little-endian)

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | magic `HAOSWCAT` |
| 8 | 4 | format version = 1 |
| 12 | 4 | header size = 88 |
| 16 | 4 | flags = 1 (the body is DEFLATE-compressed, zlib stream) |
| 20 | 4 | reserved = 0 |
| 24 | 8 | stored body size (bytes after the header; the file is exactly header + this) |
| 32 | 8 | plain body size (after inflating) |
| 40 | 16 | source cache UUID (the catalog's `source_cache_uuid`, the Apple cache its references name) |
| 56 | 32 | SHA-256 of the stored body |

A reader refuses: another magic or version, another header size, flags or reserved value, a file that is not exactly
header + stored size, a body whose SHA-256 differs, a body that does not inflate to exactly the plain size, and any
malformed or trailing content below. The builder checks the header's source cache UUID against the build's spec before
it runs the producer; the producer decodes the whole catalog, and the body must name the same source cache.

## Body (after inflating)

Integers in the body are unsigned LEB128 varints. In order:

1. **Strings**: a count, then each string as its UTF-8 byte length and bytes. Strings are numbered from 0 in the order
   the value tree first uses them.
2. **Shapes** (the key sets of objects): a count, then each shape as its key count and that many string numbers, the
   keys in sorted order. Shapes are numbered from 0 in order of first use.
3. **The catalog**: one value.

A value is a tag byte and its content:

| Tag | Value | Content |
|---|---|---|
| 0 | null | - |
| 1 | false | - |
| 2 | true | - |
| 3 | a non-negative integer | varint |
| 4 | a negative integer | varint of (-value - 1) |
| 5 | a string | varint string number |
| 6 | bytes (the JSON's lower-case hex string of a `data` field) | varint length, the bytes |
| 7 | a list | varint count, the values |
| 8 | an object | varint shape number, then one value per key of the shape, in the shape's key order |
| 9 | a number with a fraction | 8 bytes, IEEE 754 double |

The catalog is the JSON catalog's object: `kind` (`swift-dependency-catalog`), `schema`, `source_cache_uuid`, `loads`
(image paths the build loads), `records` (metadata) and `witnesses` (protocol witness tables), each record or witness an
object with its `id`, `name`, `key` (portable references: an image, its UUID, segment, section, offset and whether it is
code; `owned` another record; `local` its own data; `scalar` a value), `data` (its bytes, tag 6),
`metadata_offset`, `pointers` (offset and reference of each relocated pointer) and, by kind, `record_kind`, `owner`,
`type_arguments`. The writer visits object keys in sorted order and numbers strings and shapes by first use, then
compresses at zlib level 9, so one JSON catalog always gives the same bytes. Decoding gives back an object equal to the
JSON (key order aside).

## Versions

A change of layout or meaning bumps the version; a builder reads only the versions it knows and refuses the rest
(no fallback to JSON).
