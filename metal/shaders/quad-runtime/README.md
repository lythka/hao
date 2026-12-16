# quad-runtime

The worker the hao app runs to make the row `metal_quad_runtime_golden_gate` (`work/quad`), in one process:

- the 1,237 helpers that `helpers.py` takes from `src/cache/metallib` (`quad-shuffle/*.ll`, `lib/collective_runtime.py`, `lib/air_runtime.py`)
  at build time, assembled by the HD 4000 compiler's own LLVM (OCLP's 3802 `libLLVM.dylib`, loaded once), whose
  bitcode that compiler reads; LLVM 15 writes other bitcode. So the worker is x86_64 (Rosetta on Apple silicon);
- OCLP's `runtime.igil64.split` with the helpers added, every block of its own unchanged (`shader-runtime-helpers/build.py`);
- OCLP's `iCBE.dylib` with two bytes of `Convert_ACTIVE_CHANNEL_MASK` changed (`lib/compiler_mask.py`). The app signs it.

It does what `src/cache/metallib/metallib runtime-build` does; that stays for maintainers. The contract is `src/worker/README.md`.

Request: `llvm`, `runtime`, `compiler`, absolute paths of OCLP's three files. Phases `check`, `assemble` (helpers),
`write`. Its own stop: `input-differs` (facts `file`, `reason`, and `helper` or `symbol`).

```sh
python3.14 -I release/build/build quad-runtime --check                               # build; same bytes as the lock line
python3.14 -I -B -m unittest discover -s metal/shaders/quad-runtime/tests    # refusals; the real run with
#   QUAD_RUNTIME_OCLP=OCLP_HARDWARE_ROW QUAD_RUNTIME_ROW=METAL_QUAD_RUNTIME_ROW
metal/shaders/quad-runtime/tests/fuzz.sh 60 FILE...                         # its two readers, sanitizers on
go test ./work/worker/conformance -worker PATH -request FILE               # in src/installer/hao-tui
```
