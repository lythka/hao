# Shader repair

The installer runs one worker per Metal library. It validates the MTLB function
table, embedded hashes, shared AIR modules, metadata ranges and trailers before
starting the repair. Each thread owns an LLVM context. The writer puts the
modules back in their original order, updates the offsets and revalidates the
container. An untouched module keeps its original bytes.

## Building

Use the universal static LLVM build from the pinned `metal-llvm` producer.
With its output folder in `LLVM_OUT`, run these commands from the repository root.

```sh
cmake -S src/workers/shader-repair -B "$BUILD" -DCMAKE_BUILD_TYPE=MinSizeRel \
  -DLLVM_DIR="$LLVM_OUT/work/build/lib/cmake/llvm"
cmake --build "$BUILD" --parallel 4
ctest --test-dir "$BUILD" --output-on-failure
```

The default worker protocol source is `src/worker/lib`. Set the CMake path
`HAO_WORKER_DIR` to the corresponding directory when building the two branches
before integration. The output is an ad-hoc signed arm64/x86_64 executable and
LLVM's `LICENSE.TXT`. The worker uses the static LLVM 15.0.7 reader, writer and
passes, and the system C and C++ libraries. Python and Xcode are producer tools.

## Request

Send one JSON line on standard input. The app keeps the pipe open during the
job and reads status messages from file descriptor 3.

```json
{"source":"/inputs/default.metallib","profile":"golden-gate","library":"VectorKit","threads":4,"out":"/output"}
```

| Field | Meaning |
|---|---|
| `source` | The input MTLB file |
| `out` | The existing private output directory |
| `profile` | `golden-gate` for the 11 library repairs, `hello` for Setup Assistant, or `legacy-sync` for Live Text |
| `library` | Optional library name for the progress display. Defaults to the input filename |
| `threads` | Parallel modules, 1 through 16. Defaults to 4 |

The `repair` phase counts the table's exported functions, including aliases of
a shared module. The result lists `default.metallib`, its checksum and byte
size, and the counts `libraries` and `functions`. An unsupported AIR shape
reports `input-differs` with `library`, the module's first exported `function`
and a machine-readable `reason`. A missing AIR export names the actual missing
table entry, including for shared modules. Detailed diagnostics go to stderr. The worker uses the shared protocol's write and cancellation
errors. A successful result is published into a new file.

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
