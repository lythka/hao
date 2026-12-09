# Cache rebuild

One worker for the shared-cache rebuild, phase by phase. Each phase is an operation at the seam of the Python phase it
replaces (the same files in, the same files out), so the Python producer stays the default and a native phase is
switched on by name. `core/` is what every phase reads and writes through ([core/README.md](core/README.md)).

| Operation | Replaces | Switched on with |
|---|---|---|
| `read-cache` | `run_inputs.prepare_inputs` | `make --worker W --native-phases read-cache` |
| `source-audit` | `run_prepare.source_audit` | Included in `prepare` |
| `prepare` | `run_prepare.prepare_producer` but for its report | `make --worker W --native-phases prepare` |
| `emit` | `tools/build-cache.py --stage family` | `make --worker W --native-phases emit` (or `prepare,emit`) |

The native `read-cache` phase validates the x86_64 cache family, opens the selected Mach-O providers, and records digests, installation names and provenance. The existing producer can consume its three manifests and continue with preparation. Its default intake is Python.

## Build

Use the pinned dyld-1378 checkout, the universal static LLVM 15.0.7 package used by the shader worker, and the shared C worker library. This phase uses dyld's unmodified cache format header, LLVM Support for JSON, the system Mach-O headers, CommonCrypto and CoreFoundation. The CMake target copies the applicable license notices beside the ad-hoc signed universal executable.

```sh
cmake -S src/workers/cache-rebuild -B "$BUILD" -DCMAKE_BUILD_TYPE=Release \
  -DLLVM_DIR="$LLVM_OUT/work/build/lib/cmake/llvm"
cmake --build "$BUILD" --parallel 3
ctest --test-dir "$BUILD" --output-on-failure
```

Use `DYLD_SOURCE` and `HAO_WORKER_DIR` as CMake path overrides if the two sources live in other checkouts. Launch a mixed producer build by adding `--worker "$BUILD/cache-rebuild" --native-phases read-cache` to the normal `src/cache/shared-cache/make` command.

## Choosing native phases

The producer accepts one executable with `--worker PATH` and a comma-separated
`--native-phases` list. With neither option it runs the Python producer. Only selected phases use
native code at their supported seams. The opt-in belongs to the current
producer. The release wrapper still starts its pinned builder bundle.

Add `--threads N` (1 through 16) to run the selected operations in one worker
process. The producer lends its private pipes to synchronous table helpers.
The worker reuses verified source inputs and reports phase IDs and counted units.
When `write-family`, `sidecars` and `verify` are all selected, it copies the
binary members, derives both sidecars from those copies and independently hashes
the entire staged family. The producer checks the receipt against the expected
member hashes and UUID before publishing the directory by exclusive rename.

For a development proof with the release helper inputs, extract the pinned
builder in a private work directory. Place the current checkout's `make`,
`src/dyld_rebuild/*.py` and `tools/build-objc-tables.py` into the corresponding
`src/cache/shared-cache` paths of that private copy. Keep the bundle's
`inputs/` and `pipeline/inputs/common/` together so the producer can verify
each helper against the bundled digest. Pass the two switches to that copy of
`make` with its ordinary producer options.

| Selection | Native work |
|---|---|
| read-cache, prepare, emit | Intake, source integrity and baselines, provider plan and structural cache emission |
| metadata, package | Canonical name pools and checked global metadata recipe |
| tables, bootstrap, headers | Image ordering, lookup-table verification, bootstrap and final header emission |
| swift-conformance | Canonical conformance rows for the Apple writer |
| program-inputs, loader-serializer | Original program inventory, dependency closure inputs and serializer inputs |
| sidecars, write-family | Atlas and map serialization, member copies and recipe preservation |
| verify | Finished family UUID and member hashes |

The work directory records the selected phases and worker and producer digests
in `native-selection.json`. The producer prints `native operation OPERATION` after checking each response
and every returned file. Direct producer runs save the finished inventory under
the work directory as `verified-family.json` when `verify` is selected.

## Request and result

Send one JSON line on standard input, keep the pipe open until the worker finishes, and read status messages on descriptor 3.

```json
{"os":"/views/os","system":"/views/system","selection":"/inputs/selection.json","build":"26B131","out":"/work/intake","threads":2}
```

The output directory must already exist and be private. The selection contains the existing `providers` map and optional `sources` overrides with checked hashes. The OS and System views each supply their own build-version evidence. An explicit `pristine-identity` plus `pristine-sha256` can supply the OS identity when its version file is absent. The manifest must cover every original cache and sidecar with its resolved path, size and digest.

The phase reports bytes read for hashes. One-shot intake uses two readers by default and accepts one through eight. A session accepts one through sixteen. Its result names `capture-manifest.json`, `provider-inputs.json` and `run-provenance.json`, each with a size and SHA-256. Input refusals include machine-readable reason and path facts. The consumer rechecks the files against the result before using them.


## Read-only preparation audit

Selecting `prepare` verifies the original x86_64 cache members during preparation.
The worker reads the pinned capture manifest, verifies each file and CodeDirectory page, and
counts the members of each supported slide chain. It publishes `source-audit.json`.
The default producer continues to use its Python audit.

```json
{"operation":"source-audit","capture":"/intake/capture-manifest.json","capture-sha256":"<sha256>","out":"/work/audit"}
```

## Objective-C metadata

Select `metadata` for native canonical name-pool generation and `package` for native recipe assembly. The name-pool operation
takes the allocation, missing names, and distinct method type strings. It
returns the three binary pools, their name-to-address maps, and method offsets.
The package operation takes the tables, headers, and name-pool directories plus
the provider recipe and allocation file. It checks hashes, allocation bounds,
image ordering, and overlaps before publishing the global Objective-C recipe.
The recipe records the worker executable's digest as its source identity.


Selecting `tables` compares each emitted Apple lookup-table bucket
with the logical OTW1 writer input. It checks the canonical name address,
check byte, ordered class/protocol owner records, duplicate ranges, and unused
buckets. The Apple perfect-hash writer also performs lookups. The `bootstrap`
and final `headers` stages pass their decoded image rows to the worker to emit
read-only headers, writable headers and optimized image-info bytes. The Python
reader independently decodes each emitted header set before recording it.

With an explicit pinned source manifest, these three selections also invoke
`objc-source`. It reads the original optimization root, header order and
three original lookup tables through the shared cache reader. For `tables`
it produces the Apple writer's OTW1 logical inputs, preserving all original
name addresses and ordered owners. The Python caller uses those decoded
records for its existing selection and layout. The two header stages request
only header data; the worker still validates all three original lookup tables.

## Prepare

`prepare` reads the three intake documents, checks every source file against its pin (before reading it, and again at
the end), reads the providers, and writes into its output folder what `prepare_producer` writes:
`producer-inputs/KEY` (a provider whose install name had to be rewritten), `import-closure.json`,
`provider-plan.json`, `objc-transfer.json` and `source-metadata/` (Apple's ObjC and Swift tables and loader sets
decoded, and the source audit). Only the report over the folder (`preparation.json`) is still written by Python,
which reads the worker's files back by size and SHA-256 first.

```json
{"operation":"prepare","intake":"/work/intake","intake-pins":{"capture-manifest.json":{"path":"...","size":1,"sha256":"..."},
 "provider-inputs.json":{},"run-provenance.json":{}},"build":"26B131","out":"/work/prepare","threads":4}
```

The output folder must exist and be empty. `threads` is 1 to 16; the files do not depend on it. Two optional fields:
`published-at` names the folder the documents say their files are in (default: the output folder; the plan names
rewritten provider inputs and program baselines by path), and `baselines: false` leaves out `source-metadata/` and `objc-transfer.json` (for
a made-up cache without ObjC, Swift and loader tables, as in the tests). Refusals are the stop `input-differs` with a
`reason` id and a `detail`; nothing is left in the output folder.

## Emit

`emit` writes the structural family: the main file grown by its extension, the original subcaches with the final
image lists, one subcache per provider, `build-report.json` and `image-records.json`, as
`tools/build-cache.py --stage family` does. Each file is described from the read-only source mapping and written
once with its signature; the written files are then read back and checked.

```json
{"operation":"emit","plan":"/work/prepare/provider-plan.json","plan-sha256":"...","source-manifest":"/work/intake/capture-manifest.json",
 "source-manifest-sha256":"...","out":"/work/structural/family","threads":4}
```

Unlike Python, which clones the original subcaches and edits them in place, the worker writes every file whole: a
native family takes its full size on disk (about 7 GB for 26B131).
