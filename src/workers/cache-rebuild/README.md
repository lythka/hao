# Cache rebuild

The native `read-cache` phase validates the x86_64 cache family, opens the selected Mach-O providers, and records digests, installation names and provenance. The existing producer can consume its three manifests and continue with preparation. Its default intake is Python.

## Build

Use the pinned dyld-1378 checkout, the universal static LLVM 15.0.7 package used by the shader worker, and the shared C worker library. This phase uses dyld's unmodified cache format header, LLVM Support for JSON, the system Mach-O headers, CommonCrypto and CoreFoundation. The CMake target copies the applicable license notices beside the ad-hoc signed universal executable.

```sh
cmake -S src/workers/cache-rebuild -B "$BUILD" -DCMAKE_BUILD_TYPE=Release \
  -DLLVM_DIR="$LLVM_OUT/work/build/lib/cmake/llvm"
cmake --build "$BUILD" --parallel 3
ctest --test-dir "$BUILD" --output-on-failure
```

Use `DYLD_SOURCE` and `HAO_WORKER_DIR` as CMake path overrides if the two sources live in other checkouts. Launch a mixed producer build by adding `--read-cache-worker "$BUILD/cache-rebuild"` to the normal `src/cache/shared-cache/make` command.

## Request and result

Send one JSON line on standard input, keep the pipe open until the worker finishes, and read status messages on descriptor 3.

```json
{"os":"/views/os","system":"/views/system","selection":"/inputs/selection.json","build":"26B131","out":"/work/intake","threads":2}
```

The output directory must already exist and be private. The selection contains the existing `providers` map and optional `sources` overrides with checked hashes. The OS and System views each supply their own build-version evidence. An explicit `pristine-identity` plus `pristine-sha256` can supply the OS identity when its version file is absent. The manifest must cover every original cache and sidecar with its resolved path, size and digest.

The phase reports bytes read for hashes. It uses two readers by default and accepts one through eight. Its result names `capture-manifest.json`, `provider-inputs.json` and `run-provenance.json`, each with a size and SHA-256. Input refusals include machine-readable reason and path facts. The consumer rechecks the files against the result before using them.


## Read-only preparation audit

`--source-audit-worker PATH` verifies the original x86_64 cache members during preparation.
The worker reads the pinned capture manifest, verifies each file and CodeDirectory page, and
counts the members of each supported slide chain. It publishes `source-audit.json`.
The default producer continues to use its Python audit.

```json
{"operation":"source-audit","capture":"/intake/capture-manifest.json","capture-sha256":"<sha256>","out":"/work/audit"}
```

## Objective-C metadata

Pass `--objc-worker PATH` to use native canonical name-pool generation during
`metadata` and native recipe assembly during `package`. The name-pool operation
takes the allocation, missing names, and distinct method type strings. It
returns the three binary pools, their name-to-address maps, and method offsets.
The package operation takes the tables, headers, and name-pool directories plus
the provider recipe and allocation file. It checks hashes, allocation bounds,
image ordering, and overlaps before publishing the global Objective-C recipe.
The recipe records the worker executable's digest as its source identity.


With the same option, `tables` compares each emitted Apple lookup-table bucket
with the logical OTW1 writer input. It checks the canonical name address,
check byte, ordered class/protocol owner records, duplicate ranges, and unused
buckets. The Apple perfect-hash writer also performs lookups. The `bootstrap`
and final `headers` stages pass their decoded image rows to the worker to emit
read-only headers, writable headers and optimized image-info bytes. The Python
reader independently decodes each emitted header set before recording it.
