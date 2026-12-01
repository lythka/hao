# golden-gate-metal27-replies

Answers Metal27's first-boot shader compiles from a seed made on the build host, so no process waits for the HD 4000
compiler at first boot (pack `metal-3802`, after [golden-gate-metal27](../golden-gate-metal27/README.md)).

With 27's Metal every compile runs in the calling process, one at a time. QuartzCore's generic fragment shader
(`CA::OGL` FragmentShaderConfig) takes 81.5 s in OCLP's IGIL on the HD 4000, on WindowServer's compile thread, while
WindowServer's main thread waits for the compiler queue; the watchdog ends WindowServer and Setup never finishes.
Under OCLP's MetalOld these shaders came from on-disk shader caches
([golden-gate-shader-caches](../golden-gate-shader-caches/README.md)).

The stand-in ([src/metal/adapter](../../src/metal/adapter/README.md), `src/replycache.c`) keys every request by
SHA-256 over its own source stamp, the downgrade template, the OS build, its switches, the compiler stack's identities
(OCLP's 3802 and 31001 MTLCompiler and GPUCompiler libraries, metal-compiler-compat, the Intel plugin, libIGIL-Metal,
iCBE and the IGIL runtime bitcode), the plugin path and target data, and 27's request bytes. It answers from this
seed first, then from the process's own cache (`DARWIN_USER_CACHE_DIR/org.hao.metal27/replies`), and compiles only
on a miss. An entry that does not check is ignored.

## What it installs

| Path | What |
|---|---|
| `System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies/KEY` | one reply per key (`HAOREPL1`, the key, the reply's SHA-256, the reply) |
| `System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies/manifest.json` | the key parts, every stack component's identity, each entry's request, size and source process |
| `System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies/stack.txt` | the components' identities, which the stand-in uses for a file the shared-cache fold took off disk |

All from row `metal27_replies` (`src/build metal27-replies`): `src/metal/adapter/replyseed.py` builds the image's
compiler stack from this set's rows (`pipeline/materialize.py`), makes a Rosetta runtime of it, and replays every
request of the row `metal27_capture_set` through the stand-in. Request #30 (81.5 s on the laptop, 16 to 24 s on the
host) is answered from the seed in 3.4 ms on the host.

## Its check (target step)

`src/kc-hook.sh` runs `src/stackcheck.py` on the System being built and stops the build unless the seed was made for
it: each stack file's identity, the stand-ins' source stamp and template, and the OS build. A seed made before a
change of any of them (a new stand-in, an IGIL-filter variant, another OCLP payload) must be remade:
`python3.14 -I src/build metal27-replies --artifact store/artifacts`, then seal the row.

## Proof

Host: `src/metal/adapter/tests/test_replycache.py` (key parts, hit and miss, seed then cache, damaged entries,
switches, the C and Python identities agree) and `tests/test_recipe.py`. Not booted yet.
