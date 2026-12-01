# IGIL root-filter compiler

`src/build igil-compiler` makes OCLP's Ivy Bridge `libIGIL-Metal.dylib` (the `oclp_hardware` row's, Intel Ivy
Bridge patch set, PatcherSupportPkg 2.0.5) with a conservative root filter in front of
`IGILHelperFunctions::trackArgIndexOfMemInst`. Recipe `golden-gate-igil-filter` installs it (row `igil_compiler`).
Ported from the Tahoe images (701918a and 3a202f0, built on 2026-10-29). This port changes the
packaging and the signing, not the filter. On a 27.2.1 first boot, WindowServer compiles QuartzCore's generic
fragment shader in process through MTLCompiler 3802 and this library. On the host that compile takes 16.3 to
17.8 s with the original and 8.5 to 9.1 s with the filter.


This generator accelerates `IGILHelperFunctions::trackArgIndexOfMemInst` in the
profiled Intel Metal compiler. It changes no shader IR and retains Apple's
original root loop, forward traversal, visited-set implementation, root order,
return value and output argument.

For each query, an iterative backward walk builds a conservative set of values
that could reach the target. The original searches only roots in that set.
False-positive candidates are harmless: Apple's original search still decides
their answer. Allocation or API lookup failure runs the complete original query.
The set lives for one query only, since the compiler changes IR between queries.

## Traversal rules

The target is special. A target load/store accepts only its pointer operand;
other targets accept any operand. For intermediate values, loads/stores are
barriers and instruction GEPs follow operand zero. Other LLVM Users follow all
operands. Constant-expression GEPs therefore retain all operands. Calls are
deliberately overapproximated, including ordinary calls and IGIL intrinsics that
the original traversal rejects. LLVM's own C APIs classify values and read
operands; the patch does not decode their private layouts.

This filter does not replace reachability with argument attribution. The
original inserts users into its visited set *before* testing edge eligibility,
so its answers can depend on use-list order. Even a mathematically reachable
argument may be rejected by that traversal. Keeping it intact preserves that
behavior and globals' precedence over arguments.

## Build

```sh
python3.14 -I src/build igil-payload [--check]       # our code: payload.dylib, payload-differential.dylib (row igil_payload)
python3.14 -I src/build igil-compiler [--check]      # the installed file, from the rows oclp_hardware and igil_payload
python3.14 -I src/cache/igil/igil build SOURCE OUT [--differential]       # payload + splice in one step
python3.14 -I src/cache/igil/igil splice SOURCE PAYLOAD OUT [--differential]
python3.14 -I src/cache/igil/igil relink SOURCE RT/dl/libIGIL-Metal.dylib  # the replay runtime's original
```

There are two steps, so that a Mac without developer tools can make the installed file (`pipeline/make-on-mac`):

- `payload` compiles and links `src/` at the profile's `payload_address`, which is the original's `__LINKEDIT`
  address. The result is our code only. Xcode's clang and ld64 build it, because ld64.lld has no option like
  `-segaddr`. A release publishes it (row `igil_payload`).
- `splice` uses only Python and codesign. It first checks the source's UUID, prologue, both query calls and
  `__LINKEDIT` address against the profile, and refuses anything else. It then inserts the payload, signs the
  result ad hoc with the original identifier (`libIGIL-Metal`) and trims the reservation as
  `src/cache/metallib/lib/adhoc_sign.py` does. Finally it checks the result: strict codesign verification, the
  entry and both query calls reaching `__PATCH`, isValueUsed in place and the UUID unchanged. It writes
  `libIGIL-Metal.dylib` and `igil.json`, which records the source, payload and output sha256, the UUID, the
  profile and the patch size.

For a host replay build, use the replay runtime's relinked original (`igil relink`: the 3802 libLLVM at
`@loader_path/../fw/...`, as `src/cache/shaders/lib/prepare.py` relinks it), and build from that. The code and UUID
are the same as the installed file's; only the dependency path differs.

The profile gives the compiler's UUID, the original function symbols, the prologue and the two direct query-call
locations. The generator adds an executable `__PATCH` segment and non-executable data segments. It redirects the
original entry and the two calls, and keeps a trampoline for the original body. A fixed assembly frame carries the
query's ancestor set to those two calls, so no thread-local or global query state is shared. Other callers of
`isValueUsed` are unchanged. The original dyld segment ordinals stay as they were. The generator moves file
offsets, adds the payload's pointer rebases, and extends the original `__TEXT` to hold a merged compact-unwind
table under `__TEXT,__unwind_info`, the name dyld looks for. The added C++ cleanup shares the original C++
personality and frees the query buffers if the original search throws.

Every address except the entry and the two call sites is unchanged, and so are the symbol table and UUID. The
UUID- and offset-bound hooks in `src/cache/metallib/lib/runtime/sampler_query.c` and src/shims/argbuf therefore
still apply.

## Verify

The `--differential` build runs both the filtered and the original query on the same IR, and aborts on any
difference in the index or the out pointer. With `IGIL_FILTER_REPORT=1` set, the library prints aggregate
query and candidate counts at exit.

```sh
clang -arch x86_64 -Wall -Wextra -Werror -O2 src/cache/igil/tests/semantic.c -o SCRATCH/semantic
codesign -s - SCRATCH/semantic
SCRATCH/semantic RT/fw/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib RT/dl/libIGIL-Metal.dylib
IGIL_SOURCE=FILE python3.14 -I -B -m unittest discover -s src/cache/igil/tests   # builds and checks; semantic run too with IGIL_REPLAY_RUNTIME=RT
```

`tests/semantic.c` covers pointer operands, globals, parameter order, ConstantExpr, PHI cycles, call barriers,
and the order-dependent store and GEP cases. `tests/exception.cpp` is both an interposer and a driver. It throws
an exception inside the original traversal, checks that the exception reaches the caller and that the query
buffers are freed, and then runs an ordinary query:

```sh
clang++ -arch x86_64 -std=c++17 -O2 -DEXCEPTION_INTERPOSER=1 -dynamiclib \
  -install_name @rpath/exception-interpose.dylib src/cache/igil/tests/exception.cpp -o SCRATCH/exception-interpose.dylib
clang++ -arch x86_64 -std=c++17 -O2 src/cache/igil/tests/exception.cpp SCRATCH/exception-interpose.dylib \
  -Wl,-rpath,@executable_path -o SCRATCH/exception
codesign -s - SCRATCH/exception-interpose.dylib SCRATCH/exception
SCRATCH/exception LLVM_3802_DYLIB LIBIGIL_DYLIB
```

`tests/raw-replay.c` (from 3a202f0) replays one raw compiler request in its own process.

Real requests: the Metal27 adapter's harness (`src/metal/adapter/tests/standin_harness.c send 1`, with
`HARNESS_PLUGIN` and `HARNESS_TARGETDATA`) sends a captured plugin-bound request through the stand-in to 3802 and
the Intel plugin of a replay runtime, and prints the compile time. Use a fresh, empty cache for each run.
Repeated runs of the original also differ in some reply bytes (heap pointers and a small counter), so compare the
filtered reply with the original's run-to-run differences, not with one run.

## Tested

Host, 2026-12-01: replay runtime copies with the row's original (relinked), the filter build and the
differential build. Requests are from the WindowServer first-boot capture (laptop, Metal27 dump, 42 type-1
requests).

- semantic.c: 24 of 24 cases pass on the original, the filter build and the differential build. exception.cpp
  passes on all three.
- Differential: all 42 requests exit 0. 1,272 queries were checked and none differed from the original.
- Request #30 (QuartzCore FragmentShaderConfig), compile time over 3 alternating runs: original 16.47, 16.34 and
  17.78 s; filter 8.46, 9.08 and 8.88 s. The filter searched 1,033 of 12,537 roots and skipped 11,504.
- Reply bytes: the filtered replies are the same size as the originals. They differ only in fields that also
  differ between repeated runs of the original.

The filter's effect on native GPU output and on the laptop has not been tested yet.
