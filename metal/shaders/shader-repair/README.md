# Shader repair

The hao app runs the worker once for all the Metal libraries of a step
(`work/metallib`: the rows `hello_metallib_golden_gate` and
`metallib_repairs_golden_gate`). For each library it validates the MTLB function
table, embedded hashes, shared AIR modules, metadata ranges and trailers before
starting the repair. Each thread owns an LLVM context. The writer puts the
modules back in their original order, updates the offsets and revalidates the
container. An untouched module keeps its original bytes.

## Building

Use the universal static LLVM build from the pinned `metal-llvm` producer.
With its output folder in `LLVM_OUT`, run these commands from the repository root.

```sh
cmake -S metal/shaders/shader-repair -B "$BUILD" -DCMAKE_BUILD_TYPE=MinSizeRel \
  -DLLVM_DIR="$LLVM_OUT/work/build/lib/cmake/llvm"
cmake --build "$BUILD" --parallel 4
ctest --test-dir "$BUILD" --output-on-failure
```

The release's copy is `release/build/build shader-repair --with metal-llvm=$LLVM_OUT`
(release/build/targets.json; its sha256 is in release/build/outputs.lock and the row
`shader_repair`). It links only the LLVM code the worker reaches (`-dead_strip`).

The default worker protocol source is `src/worker/lib`. Set the CMake path
`HAO_WORKER_DIR` to the corresponding directory when building the two branches
before integration. The output is an ad-hoc signed arm64/x86_64 executable and
LLVM's `LICENSE.TXT`. The worker uses the static LLVM 15.0.7 reader, writer,
assembly parser and passes, and the system C and C++ libraries. Python and
Xcode are producer tools.

## Bytes of a repaired module

Metal files a compiled shader under a hash of its function's bitcode, so the
bytes of a repaired module decide whether an existing shader cache is found.
Two rules keep them fixed, and equal to those of the libraries the caches in
use were made from:

- A changed module is printed as LLVM assembly, parsed in a new context,
  verified and written with the use-list order kept, as `llvm-as` writes it
  (`reparsed` in `repair.cpp`). The bytes then depend on the assembly alone and
  not on the order in which the passes built the module in memory.
- A pass names every value it inserts after the instruction it works on, as the
  assembly shows that instruction when the pass begins: by its name, or by its
  number (`names.cpp`). A rewritten store has no name and gives its line in the
  function instead. Counted names (`tcwN`, `sharedmatrixN`, `offsetN`) count in
  the assembly's order from top to bottom. A wanted name that is taken gets
  `.1`, `.2`, the next count, or LLVM's next free name where the pass has no
  rule of its own; no cache was made from such a module.

## Request

Send one JSON line on standard input. The app keeps the pipe open during the
job and reads status messages from file descriptor 3.

```json
{"libraries":[{"source":"/System/Library/PrivateFrameworks/VectorKit.framework/Versions/A/Resources/default.metallib","path":"repairs/System/Library/PrivateFrameworks/VectorKit.framework/Versions/A/Resources/default.metallib","profile":"golden-gate"}],"threads":4,"out":"/output"}
```

| Field | Meaning |
|---|---|
| `libraries` | The libraries, repaired in this order. Each is `source`, the input MTLB file; `path`, where its repair goes below `out` (relative, no `..`, each once); and `profile`: `golden-gate` for the 11 library repairs, `hello` for Setup Assistant, or `legacy-sync` for Live Text |
| `out` | The existing private output directory |
| `threads` | Parallel modules, 1 through 16. Defaults to 4 |

Every library is read and its table checked before the first repair, so the
`repair` phase knows its total: the tables' exported functions, including
aliases of a shared module. The item is the library's framework, or its file
name. The worker makes the folders on the way to each `path` 0755 and each file
0644, whatever the umask, and never replaces a file. The result lists each
`path` with its checksum and byte size, and the counts `libraries` and
`functions`. An unsupported AIR shape reports `input-differs` with `library`,
the module's first exported `function` and a machine-readable `reason`. A
missing AIR export names the actual missing table entry, including for shared
modules. Detailed diagnostics go to stderr. The worker uses the shared
protocol's write and cancellation errors. A stop removes every file and folder
the worker made.

## Relationship to the runtime repairs

| Operation | Offline worker and LLVM 3802 runtime |
|---|---|
| Synchronization ABI | Both preserve scope, flags and volatility and remove only a proved redundant order or fence. The offline pass also recognizes the `xchg` spelling. |
| Half-vector integer operations | Both scalarize integer operations reached from half-to-i16 vector bitcasts. Instruction construction, flag access and module ownership differ between the LLVM 15 C++ API and the resolved 3802 C API. |
| Device-pointer null comparisons | Both avoid a device-pointer comparison and repair memory promises after volatile private storage. The offline worker propagates validity through internal function parameters and SSA. The runtime inlines helpers and performs its private-bit tests in the compiler's module clone. |
| Private storage | The offline worker proves constant tables, widens closed mutable arrays and can inline their helpers. The runtime's private-generic pointer pass has its own provenance rules. |
| Stage-specific passes | Sampler removal, texture coordinate widening, imageblock predicates, RenderBox metadata and Winograd lowering run on the factory AIR before the legacy compiler. Logical SIMD32, resource queries and block-read translation depend on the runtime environment. |

The two LLVM APIs require separate instruction builders and use different
refusal paths. Common semantic fixtures can exercise the shared cases.
