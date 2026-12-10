#!/usr/bin/env python3
"""Hot-path lint: expensive calls reachable from libhao's per-call entry points.

Reads the built libhao's disassembly (otool -tV) and builds its call graph:
direct calls and tail jumps between functions, calls through symbol stubs, and
for HAO_DLSYM / dlsym sites the looked-up name (a literal the function passes to
dlsym counts as a call of that name, since the code calls what it looked up).
From the per-call roots (guest->native calls, messages, callbacks, the value
walk, the NX fault path) it finds every function that can reach an expensive
call (dladdr, dlsym, class_copy*, mangled-name lookups, Mach messages, malloc,
mutexes) and reports each (function, expensive call) edge with one shortest
path from a root.

Each reported edge must be listed in the allow file with a verdict: memo-miss
(the function runs only when a per-type/address/selector memo misses), cold
(first call, diagnostics, a rare corner) or accepted (per call, measured and
cheap enough). An edge that is not listed fails the lint: someone added an
expensive call on a per-call path, or moved one there, and must say why.

  tools/hotpath_lint.py LIBHAO... [--allow tools/hotpath-allow.txt] [--write-allow FILE] [--paths]

The allow file starts as the reviewed 2026-12-01 state (verdict "unreviewed" for edges not yet
judged); regenerate it with --write-allow in the commit that adds or moves an edge, and give the
new line its verdict.
"""
import argparse
import collections
import re
import subprocess
import sys

ROOTS = [
    # guest -> native calls and traps
    "native_step", "native_call", "run_loop", "hao_native_call",
    # Objective-C messages
    "msgsend", "trap_msgsend",
    # native -> guest callbacks (thunks and the NX fault path)
    "hao_callback", "hao_callback_entry", "callback_plain", "callback_swift", "hao_on_fault",
    # the Swift value walk and its hooks
    "hao_sv_collect_value_patches", "collect", "witness_walk", "hao_swift_value_native",
    "hao_swift_witness_native", "hao_swift_value_begin", "hao_swift_value_end",
    "hao_swift_dyncast_before", "hao_swift_dyncast_after",
    # Swift call map and results
    "hao_swiftcall_before", "hao_swiftcall_after", "hao_swift_genres_call", "hao_swift_genres_result",
    "hao_swift_viewself_call", "hao_swift_body_result", "hao_swift_result_prepare",
    # argument scans
    "hao_thunk_native_args_mask", "hao_thunk_native_blocks",
]

SINKS = re.compile(
    r"^(dladdr|dlsym|dlopen|_dyld_image_count|_dyld_get_image_\w+|dyld_image_header_containing_address|getsectiondata|"
    r"class_copy\w+|method_getTypeEncoding|sel_registerName|objc_getClass|objc_lookUpClass|"
    r"swift_getTypeByMangledName\w*|swift_getMangledTypeName|swift_getTypeName|swift_demangle\w*|__cxa_demangle|"
    r"swift_reflectionMirror\w*|swift_conformsToProtocol\w*|"
    r"mach_vm_read\w*|mach_vm_region\w*|vm_region\w*|mach_vm_map|mach_vm_protect|mach_msg\w*|task_info|thread_info|"
    r"malloc|calloc|realloc|free|posix_memalign|strdup|"
    r"pthread_mutex_lock|os_unfair_lock_lock|"
    r"snprintf|vsnprintf|asprintf|fprintf)$")

FUNC = re.compile(r"^_?([A-Za-z_.$][\w.$]*):\s*$")
CALL = re.compile(r"\t(?:callq|jmp|jmpq)\t(?:_([\w.$]+)|0x[0-9a-f]+\s+## symbol stub for: _([\w.$]+))")
LITERAL = re.compile(r'## literal pool for: "([^"]+)"')


def graph(lib):
    out = subprocess.run(["otool", "-tV", lib], capture_output=True, text=True, check=True).stdout
    edges = collections.defaultdict(set)
    cur = None
    lits = []
    for line in out.splitlines():
        m = FUNC.match(line)
        if m:
            cur = m.group(1)
            lits = []
            continue
        if cur is None:
            continue
        m = LITERAL.search(line)
        if m:
            lits.append(m.group(1))
        m = CALL.search(line)
        if m:
            callee = m.group(1) or m.group(2)
            if callee.startswith("_"):
                callee = callee[1:]
            named = [n for n in lits[-1:] if re.match(r"^[\w$.]+$", n)]
            if callee in ("dlsym", "hao_dlsym_miss") and named:
                # HAO_DLSYM (hao/dlsym_once.h) or a literal lookup: the site keeps a found address (and a
                # miss no loaded image can answer); what counts is the call of what it found
                edges[cur].add(named[0])
                lits = []
            elif callee != cur:
                edges[cur].add(callee)
    return edges


def base(name):
    return name.split(".cold.")[0]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("lib", nargs="+")
    ap.add_argument("--allow")
    ap.add_argument("--write-allow")
    ap.add_argument("--paths", action="store_true")
    a = ap.parse_args()
    edges = collections.defaultdict(set)
    for lib in a.lib:   # several builds (shipped and TEST_SWITCHES): the union of their graphs
        for f, gs in graph(lib).items():
            edges[f] |= gs
    allow = {}
    if a.allow:
        for line in open(a.allow):
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            f = line.split()
            if len(f) >= 3:
                allow[(f[0], f[1])] = f[2]
    # stop traversal at functions the allow file marks memo-miss or cold: what they reach runs only then
    stop = {fn for (fn, sink), v in allow.items() if sink == "*" and v in ("memo-miss", "cold")}
    parent = {}
    q = collections.deque()
    for r in ROOTS:
        if r in edges and r not in parent:
            parent[r] = None
            q.append(r)
    while q:
        f = q.popleft()
        if f in stop:
            continue
        for g in sorted(edges.get(f, ())):
            if g not in parent and (g in edges or SINKS.match(g)):
                parent[g] = f
                if g in edges:
                    q.append(g)
    found = []
    for f in parent:
        if f in stop or f not in edges:
            continue
        for g in sorted(edges[f]):
            if SINKS.match(g):
                found.append((f, g))
    new = [(f, g) for f, g in found if (f, g) not in allow and (base(f), g) not in allow]
    if a.write_allow:
        with open(a.write_allow, "w") as w:
            w.write("# FUNCTION SINK VERDICT [reason]: memo-miss, cold or accepted; FUNCTION * VERDICT stops the walk there\n")
            for f, g in sorted(found):
                w.write(f"{f} {g} {allow.get((f, g), 'unreviewed')}\n")
            for (f, g), v in sorted(allow.items()):
                if g == "*":
                    w.write(f"{f} * {v}\n")

    def path(f):
        p = []
        while f is not None:
            p.append(f)
            f = parent[f]
        return " <- ".join(p)

    sinks = collections.Counter(g for _, g in found)
    print(f"hotpath-lint: {len(parent)} functions reachable from {sum(r in edges for r in ROOTS)} roots; "
          f"{len(found)} expensive call edges, {len(new)} not in the allow file")
    print("hotpath-lint: by call: " + ", ".join(f"{g} {n}" for g, n in sinks.most_common()))
    for f, g in sorted(new, key=lambda e: (e[1], e[0])):
        print(f"NEW {f} -> {g}" + (f"   [{path(f)}]" if a.paths else ""))
    return 1 if new and a.allow else 0


if __name__ == "__main__":
    sys.exit(main())
