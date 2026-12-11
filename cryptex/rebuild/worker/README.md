# worker

The one API between the hao app (Go) and its heavy programs. A **worker** is a separate program of ours that does one
job and tells the app how far it is in one way. The app's side is `src/installer/hao-tui/work/worker`.

| Folder | What it is |
|---|---|
| `lib/` | the C library every worker is built with: `hao_worker.h`, `hao_worker.c` (C11, the C library and pthreads; for C, C++ and Objective-C) |
| `test-worker/` | the test worker, and a worker that breaks the contract in every way the conformance test knows (`release/build/build test-worker`) |
| `cache-rebuild/` | the layer that gives the Python shared-cache rebuild the same messages, until that rebuild is a worker itself |

## The contract

- **Request.** One JSON object on one line of standard input: what to read, where to write (`"out"`, an absolute
  folder that exists), the settings. No arguments. The environment holds `PATH` and `TMPDIR` (the folder) and nothing
  to read settings from. A field the worker does not know is refused.
- **Messages.** JSON lines on file descriptor 3, and nothing else there. Standard output and standard error go to the
  app's log.
- **Result.** The files it made, each below the folder, with size and sha256, and counts for the note. The app reads
  every file back.
- **Stopping.** Standard input stays open. When it closes, the person stopped or the app is gone: the worker removes
  what is half made, says the stop `stopped` and ends within 10 seconds. After that the app ends it and everything it
  started; when the app is gone the library does.
- **Limits.** No network, no questions, no password, no administrator rights, nothing written outside the folder,
  nothing read that the request does not name. Nothing the worker started is left running when it ends.

The messages, all there are, in the order they come:

```json
{"hao":1,"worker":"cache-rebuild","build":"STAMP"}
{"plan":[{"id":"read","unit":"bytes","total":7400000000,"weight":3},{"id":"layout","unit":"libraries","weight":20},{"id":"sign","weight":1}]}
{"at":"read","done":0}
{"at":"layout","done":0,"total":3400}
{"at":"layout","done":1216,"item":"QuartzCore"}
{"log":"text","level":"info"}
{"result":{"files":[{"path":"dyld_shared_cache_x86_64","size":1,"sha256":"..."}],"counts":{"libraries":3400}}}
{"stop":{"code":"input-differs","facts":{"file":"libobjc.A.dylib"}}}
```

- The first line is the hello, the second the plan with every phase. Then the phases run in the plan's order: none
  is skipped, none comes twice. The last line is one `result` (exit status 0) or one `stop` (any other status).
- A phase's `weight` is its measured share of the time. `unit` is what it counts; a phase without one counts nothing.
  `total` is left out when it is not known and may come once, later, in an `at`. It is never guessed.
- `done` never goes back and never passes the total. A phase with a total is left only at its total.
- **A worker says ids, numbers and names. The app has the words**: for each phase id what a person reads, for each
  stop code what failed and what to do. Ids, units, codes and the names of facts and counts are lower-case letters,
  digits and `-`.
- Sizes: an id 64 bytes, an item 256, a log line 4096, a fact 1024 (32 facts), a path 1024, a line 4 MiB. The library
  sends at most ten `at` lines a second; only the newest counts.

Stop codes every worker uses the same way: `stopped`, `bad-request` (facts `field`, `problem`), `cannot-write`
(`path`, `reason`), `no-space` (`path`), `fault` (`what`). Any other code is the worker's own, and needs its words in
the app.

## Writing a worker

```c
#include "hao_worker.h"

int main(void) {
    if (!hao_begin("shader-repair", "2026-12-08")) return HAO_EXIT_STOP;
    const char *source = hao_req_string("source");      /* read every field, then ask once */
    int64_t limit = hao_req_int_or("limit", 0);
    if (!hao_req_check()) return HAO_EXIT_STOP;

    hao_phase_t plan[] = {{"read", "bytes", size_of(source), 3}, {"repair", "functions", HAO_UNKNOWN, 20}};
    hao_plan(plan, 2);

    hao_phase("read");
    while (...) { ...; hao_add(n); }

    hao_phase("repair");
    hao_total(count);
    for (...) {
        if (hao_stopping()) { remove_what_was_made(); return hao_stop("stopped", NULL); }
        hao_item(name);
        if (!repair(...)) return hao_stop("input-differs", "file", name, NULL);
        hao_add(1);
    }
    if (!write_all(...)) return hao_stop_io(path, errno);

    hao_file("default.metallib");                       /* or hao_file_known(path, size, sha256) */
    hao_count("functions", count);
    return hao_done();
}
```

- Build it with the library's one source file, through `release/build/build` like every output of ours: add
  `{top}/src/worker/lib/hao_worker.c` and `-I {top}/src/worker/lib` to the target's compile step, and
  `/src/worker/lib/hao_worker.h` and `/src/worker/lib/hao_worker.c` to its `sources` (the `test-worker` target in
  `release/build/targets.json` is the example). Sign every x86_64 program before it runs.
- `hao_add`, `hao_item` and `hao_log` may be called from any thread, as often as is convenient.
- The library ends the worker at once, with the stop `fault`, when it is used against the contract (a phase out of
  order, a count past its total, `hao_done` before the last phase): the mistake shows the first time the worker runs.
- Write temporary files below the folder (`TMPDIR` is set to it). Start no program that outlives the worker.
- Then add its words to the app (a `worker.Phase` for each phase, a `work.Stop` for each code of its own) and run
  the conformance test on it.

By hand: `(cat request.json; cat) | ./worker 3>&1`; ctrl-D stops it. Without descriptor 3 the messages go to standard
error.

## The cache rebuild's layer

`cache-rebuild/cache-rebuild` makes the Python shared-cache rebuild a worker without changing it: it reads the
request, runs the release's cache builder the way `tools/hao/src/cachebuild.py` does, and says the rebuild's 27
phases with the weights of the measured run (431 s; the measured run's 28th name, `producer`, is the builder's whole
run and holds 23 of the others). The builder is a pinned artifact (row `shared_cache_builder`) and says nothing
itself, so `cache-rebuild/inside.py` is loaded into its process and marks the functions a phase begins with. Nothing
the builder computes passes through the layer: the family is byte for byte the one without it.

From around the builder only where a phase begins can be told. No phase counts anything (libraries, programs) except
the last, in which the layer takes the checksums itself. A builder that says its own phases
(`dyld_rebuild/phases.py`) is run as it is.

```sh
python3.14 -I src/worker/cache-rebuild/cache-rebuild 3>&1 < request.json     # by hand; the request is in the file's head
```

The app's words for its phases and stops are `work/worker/cacherebuild` in `src/installer/hao-tui`.

## Tests

```sh
python3.14 -I -B -m unittest discover -s src/worker/lib/tests     # no warnings; address, undefined-behaviour and thread sanitizers; C++ and Objective-C
python3.14 -I release/build/build test-worker --check                       # the test worker and the broken one, arm64 and x86_64
python3.14 -I -B -m unittest discover -s src/worker/cache-rebuild/tests   # the layer, with a stand-in builder
cd src/installer/hao-tui && go test ./work/worker/...             # the app's side, and the conformance test on both
go test ./work/worker/conformance -worker PATH -request FILE      # the conformance test on any worker
```
