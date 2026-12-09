# The core of the cache rebuild

What every phase of `cache-rebuild` reads and writes through. Namespace `cache`; no dependency but the system
(CommonCrypto for SHA-256). The interface is stable: things are added, not changed.

## What it promises

- **Nothing from a file is used unchecked.** Every offset, length and count goes through `Span` (`check.h`), which
  refuses a range outside its bytes; sums and products of file values refuse a wrap. A refusal is a `Refusal` with a
  stable reason id (`"mapping-alignment"`) and a detail that names the thing; it never carries prose.
- **Inputs are opened once and mapped read-only from the file** (`MappedFile`). A mapping costs address space, not
  memory of the worker: the 26B131 family (6.9 GB) is read whole with a peak footprint of 26 MB. `unchanged()`
  checks later that device, inode, size and times are still those of the opened file.
- **A family is read by address** (`Family`, `family.h`): the main file and its subcaches as the header's table
  names them, UUIDs and addresses checked, no two mappings overlapping. `locate` and `read` take an address and a
  size that one mapping must hold whole. `images` is the image array in order (the index is the image index);
  `aliases()` is the path trie, checked against it.
- **A library on disk and an image in the cache are the same kind of thing** (`Image`, `macho.h`): install name,
  dependencies in ordinal order, exports. `readCachedImage` and `readDiskImage` give it; `readImports` gives a
  library's whole import table (classic or chained); `trieFlags` asks one symbol without decoding a trie.
- **A provider** (`Provider`, `provider.h`) is a library to fold in, with its segments, sections, load commands,
  every pointer that needs a fixup (`fixupFields`, `rebases`, `reader.binds`), split-segment information and
  interpose tuples.
- **Slide information** (`SlideInfo`, `slide.h`) reads the version 2 chains of a mapping and encodes a new target
  into an existing slot.
- **No phase writes into a cache.** It makes checked edits (`Edit`: file, offset, width, the value expected there,
  the new value). An `EditSet` is sorted, drops exact repeats and refuses two edits on one byte, whatever order
  they were added in.
- **A family file is written once** (`writer.h`): `Content` describes its bytes (source ranges, overlays, edits),
  `writeSigned` hashes the pages for dyld's ad-hoc signature (`sign.h`), derives the UUID as dyld's builder does,
  and streams the file with its SHA-256 taken on the way. A failed or stopped write leaves no file.
- **The same bytes** from arm64 and from x86_64 under Rosetta, and with 1 or 16 threads: only the page hashes run in
  parallel, each page alone.
- **JSON as Python writes it** (`json.h`): `dump` gives the bytes of `json.dumps(..., indent=2, sort_keys=True)` or
  of the compact form, so a document at a seam is the same from either side. Objects keep insertion order.
  `Stream` writes the same text piece by piece, for documents too large to hold.

Each header says which refusals its functions make. The rules are those of the Python they replace
(`src/cache/shared-cache/src/dyld_rebuild`: `cache`, `candidate`, `exports`, `cache_exports`, `imports`, `slides`,
`codesign`, `provider_identity.x86_slice`, `objc_transfer.DiskReader`, `provider_layout.Provider`); where Python
adds numbers without a limit, the core refuses the wrap.

## Use

```cpp
cache::Family family(path, cache::Contract{3945, 6});        // counts from the capture manifest
cache::Span header = family.read(family.images[7].address, 32);
cache::Image image = cache::readCachedImage(family, family.images[7].address);
cache::MappedFile file(providerPath);
cache::Provider provider("Metal", file.bytes(), "/System/Library/Frameworks/Metal.framework/Versions/A/Metal");

cache::EditSet edits;
edits.add({0, offset, 8, expectedWord, newWord});
edits.seal();
cache::Content content(codeLimit);
content.source(0, family.main().bytes().sub(0, codeLimit));
content.overlay(88, zeroUuid);          // the UUID is derived while writing
content.edits(edits, 0);
content.seal();
cache::Written written = cache::writeSigned(out, content, identifier, textSize, options);
```

A phase is an operation of the worker with a file of its own that registers itself (`operation.h`); the worker's
`worker.h` turns a refusal into the stop `input-differs` (facts: `reason`, `detail`) and publishes result files
only when they are complete.

## Tests

`tests/core_tests.cpp` builds a made-up family (two files, two images, an alias, one slide chain, signatures) and a
made-up provider (`tests/fixture.h`; no Apple bytes) and checks reads, refusals for changed bytes, edits and the
writer. `tests/agree.py` lets the Python readers read the same made-up files and compares everything, and the JSON
text. Both run for arm64 and for x86_64 under Rosetta.

```sh
cmake -S src/workers/cache-rebuild/core -B "$BUILD" && cmake --build "$BUILD" && ctest --test-dir "$BUILD"
cmake -S src/workers/cache-rebuild/core -B "$SAN" -DCMAKE_BUILD_TYPE=Debug -DCACHE_SANITIZE=ON   # address + UB
"$BUILD/core-tests" survey CACHE    # what the core reads from a real family, as JSON
```
