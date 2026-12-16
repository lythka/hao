#!/usr/bin/env python3
"""census27: every function of every metallib of a Golden Gate System through the metal27 route, on the host replay.

  census27.py inventory SYSTEM OUT.json
  census27.py run SYSTEM OUT --hostrt HOSTRT --bundle BUNDLE --driver DRIVER --partners PARTNERS [-j N] [--only REGEX]
  census27.py run SYSTEM OUT --control --hostrt CONTROL_RUNTIME --driver DRIVER_CONTROL --partners PARTNERS ...
  census27.py summary OUT [--baseline NEW.json]
  census27.py compare OLD NEW [--reviewed FILE] [--peer] [--json OUT.json] [--strict]   (a baseline or a run folder each)
  census27.py peer RUN_A RUN_B [--json OUT.json]         (two routes' runs of the same inputs, function by function)

inventory: each regular *.metallib under SYSTEM (System, usr, Library), its sha256, container kind and slices
(lib/resource_formats.py), the function count our MTLB parser sees, and every AIR intrinsic name its modules declare.
run: the libraries in N shards, each a census27-driver process in the host replay's environment (the adapter bundle's
Metal27 + shim + stand-ins, the replay runtime's OCLP compilers and HD 4000 driver, a fake IOAccelerator), sandboxed
to write only into OUT; a process that crashes or times out is started again after the function it was on.
--control: the same census through the shipping stack's host replay (control.py: OCLP's wrapper and MetalOld).
summary: one record per function (results.json), classified (classify()); one row per input and variant (rows.jsonl:
library content, symbol, stage, target, constants, descriptors, partner, linked set, route, outcome, diagnostic);
per-library counts and the workload scorecards; --baseline writes the committed form (format 2, below).
compare: a full outer join of two runs' rows (exit 1 on a regression; --strict also on any other unreviewed change).
Nothing Apple's is written into the repository: the baseline holds library paths, function names and counts.
"""
import argparse
import collections
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / 'metallib' / 'lib'))
import resource_formats  # noqa: E402

TOPS = ('System', 'usr', 'Library')


def sha(data):
    return hashlib.sha256(data).hexdigest()


def libraries(system):
    root = Path(system)
    found = []
    for top in TOPS:
        for dirpath, dirnames, filenames in os.walk(root / top, onerror=lambda e: None):
            dirnames.sort()
            for name in sorted(filenames):
                p = Path(dirpath) / name
                if name.endswith('.metallib') and not p.is_symlink() and p.is_file():
                    found.append(p)
    return sorted(found, key=lambda p: str(p.relative_to(root)))


def mtlb_types(data):
    """(name, MTLB type) of every function of an MTLB library, or of the AIR (MTLB) slices of a fat one; reads only the
    function list (NAME and TYPE tags), so libraries our strict parser refuses (no HASH, other global tags) are read too.
    MTLB types: 0 vertex, 1 fragment, 2 kernel, 3 no stage (a function others link), 4 visible, 5 stitchable. VERS: the
    function's Metal language version."""
    blobs = []
    if data[:4] == b'MTLB':
        blobs = [data]
    elif data[:4] == b'\xca\xfe\xba\xbe' and len(data) >= 8:
        count = int.from_bytes(data[4:8], 'big')
        for k in range(min(count, 100)):
            off = 8 + 20 * k
            if off + 20 > len(data):
                break
            start, size = int.from_bytes(data[off + 8:off + 12], 'big'), int.from_bytes(data[off + 12:off + 16], 'big')
            if data[start:start + 4] == b'MTLB':
                blobs.append(data[start:start + size])
    out = []
    for b in blobs:
        if len(b) < 88:
            continue
        flo = int.from_bytes(b[24:32], 'little')
        n = int.from_bytes(b[flo:flo + 4], 'little') if flo + 4 <= len(b) else 0
        at = flo + 4
        for _ in range(min(n, 200000)):
            if at + 4 > len(b):
                break
            size = int.from_bytes(b[at:at + 4], 'little')
            end, t, name, ftype, vers = at + size, at + 4, None, None, None
            while t + 4 <= end and b[t:t + 4] != b'ENDT':
                length = int.from_bytes(b[t + 4:t + 6], 'little')
                if b[t:t + 4] == b'NAME':
                    name = b[t + 6:t + 6 + length].rstrip(b'\0').decode(errors='replace')
                elif b[t:t + 4] == b'TYPE' and length >= 1:
                    ftype = b[t + 6]
                elif b[t:t + 4] == b'VERS' and length >= 8:
                    vers = '%d.%d' % (int.from_bytes(b[t + 10:t + 12], 'little'), int.from_bytes(b[t + 12:t + 14], 'little'))
                t += 6 + length
            if name is not None:
                out.append((name, ftype, vers))
            if size < 8:
                break
            at = end
    return out


TOKEN = re.compile(rb'[A-Za-z_][A-Za-z0-9_]{2,47}')


def partner_hints(data, types):
    """Per fragment function, the library's vertex functions whose modules share the most identifiers with its module
    (a vertex stage writes the struct the fragment reads), best first; for MTLB libraries our parser reads."""
    try:
        decoded = resource_formats.decode(data)
    except ValueError:
        return {}
    tokens = {}
    for module in decoded['modules']:
        toks = {t for t in TOKEN.findall(module['blob']) if not t.startswith((b'air', b'llvm', b'agc'))}
        for name in module['names']:
            tokens[name] = toks
    vertices = [n for n, t, _ in types if t == 0 and n in tokens]
    hints = {}
    for f, t, _ in types:
        if t != 1 or f not in tokens or not vertices:
            continue
        ranked = sorted(vertices, key=lambda v: (-len(tokens[f] & tokens[v]), v))
        hints[f] = ranked[:10]
    return hints


def inventory(system):
    root = Path(system)
    rows = []
    for p in libraries(system):
        data = p.read_bytes()
        row = dict(path='/' + str(p.relative_to(root)), sha256=sha(data), size=len(data), magic=data[:4].hex())
        types = mtlb_types(data)
        hints = partner_hints(data, types)
        if hints:
            row['partner_hints'] = hints
        if types:
            row['types'] = dict(sorted(collections.Counter(str(t) for _, t, _ in types).items()))
            row['language'] = dict(sorted(collections.Counter(str(v) for _, _, v in types).items()))
            row['function_language'] = {n: v for n, _, v in types}
            row['no_stage'] = sorted(n for n, t, _ in types if t == 3)
            row['visible'] = sorted(n for n, t, _ in types if t == 4)
        try:
            decoded = resource_formats.decode(data)
            row['kind'] = decoded['kind']
            row['parser_functions'] = decoded['exports']
            if decoded['kind'] == 'fat':
                row['slices'] = [dict(cpu=s['cpu'], subtype=s['subtype'], kind=s['kind'], size=s['size'])
                                 for s in decoded['slices']]
        except ValueError as error:
            row['kind'] = 'unparsed'
            row['parser_refusal'] = str(error)
        rows.append(row)
    return rows


def system_build(system):
    p = Path(system) / 'System/Library/CoreServices/SystemVersion.plist'
    if not p.exists():
        return None
    m = re.search(r'<key>ProductBuildVersion</key>\s*<string>([^<]+)</string>', p.read_text())
    return m and m.group(1)


PROFILE = '''(version 1)
(allow default)
(deny file-write*)
(allow file-write* (subpath "{out}") (literal "/dev/null") (literal "/dev/tty") (regex #"^/dev/fd/") (literal "/dev/dtracehelper"))'''


def environment(hostrt, bundle, out):
    h, b = Path(hostrt), Path(bundle)
    env = dict(
        HOME=os.environ.get('HOME', '/'), PATH='/usr/bin:/bin', TMPDIR=f'{out}/tmp/',
        DYLD_INSERT_LIBRARIES=f'{h}/bin/ip.dylib:{b}/bin/q2log.dylib', DYLD_FRAMEWORK_PATH=f'{b}/fw', DYLD_LIBRARY_PATH=f'{h}/dl',
        RP_ROOT=f'{h}/root', RP_DEVICE_CLASS='MTLIGAccelDevice', RP_STEP0='9', RP_SLEEP='0', RP_OUT=f'{out}/dump',
        RP_CACHE_DIR=f'{out}/cache/', RP_PCI_ID='0x01668086', RP_REGISTRY_ID='0x100000a1f',
        RP_MAX_RESOURCE='1610612736', RP_SHARED_MEMORY='1610612736',
        HAO_ACCEL_PORT='0x4d54', HAO_DEVICE_CLASS='MTLIGAccelDevice',
        HAO_DRIVER_BUNDLE=f'{h}/bundles/AppleIntelHD4000GraphicsMTLDriver.bundle',
        HAO_MTLCOMPILER_3802=f'{h}/fw/MTLCompiler.framework/Versions/3802/MTLCompiler',
        HAO_MTLCOMPILER_31001=f'{h}/fw/MTLCompiler.framework/Versions/31001/MTLCompiler',
        HAO_LLVM_HELPER_31001=f'{h}/fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib',
        HAO_METAL27_INTERNAL='1', MTL_MONOLITHIC_COMPILER='1', HAO_FE_MODULE_CACHE=f'{out}/tmp/metalfe',
        HAO_DOWNGRADE_TEMPLATE=f'{b}/lib/downgrade-template.req7', HAO_REPLY_CACHE='0')
    compat = h / 'dl/libhaoMetalCompilerCompat.dylib'
    if compat.exists():
        env['HAO_METAL_COMPAT'] = str(compat)
    return env


EVENT = re.compile(r'^\[census\] (BEGIN|FN|LINK|VARIANT|END|CRASH|TIMEOUT|LIB|ARCHIVE|DONE|NO-DEVICE|NO-PARTNERS)\b ?(.*)$')
DEVICE = re.compile(r'^\[census\] device (.*)$')


def environment_control(rt, out):
    """The census driver's environment for the shipping stack's host replay (control.py runtime RT): OCLP's wrapper
    and MetalOld (DYLD_FRAMEWORK_PATH), its in-process compile through the driver's MTLCodeGenService* exports to 3802
    (RP_MTLCOMPILER), compat inserted as the compiler service loads it, the same fake device as environment()."""
    h = Path(rt)
    return dict(
        HOME=os.environ.get('HOME', '/'), PATH='/usr/bin:/bin', TMPDIR=f'{out}/tmp/',
        DYLD_INSERT_LIBRARIES=f'{h}/bin/ip.dylib:{h}/bin/q2log.dylib:{h}/dl/libhaoMetalCompilerCompat.dylib',
        DYLD_FRAMEWORK_PATH=f'{h}/fw', DYLD_LIBRARY_PATH=f'{h}/dl', MTL_MONOLITHIC_COMPILER='1',
        RP_MTLCOMPILER=f'{h}/fw/MTLCompiler.framework/Versions/3802/MTLCompiler',
        RP_ROOT=f'{h}/root', RP_DEVICE_CLASS='MTLIGAccelDevice', RP_STEP0='9', RP_SLEEP='0', RP_OUT=f'{out}/dump',
        RP_CACHE_DIR=f'{out}/cache/', RP_PCI_ID='0x01668086', RP_REGISTRY_ID='0x100000a1f',
        RP_MAX_RESOURCE='1610612736', RP_SHARED_MEMORY='1610612736',
        HAO_ACCEL_PORT='0x4d54', HAO_DEVICE_CLASS='MTLIGAccelDevice',
        HAO_DRIVER_BUNDLE=f'{h}/bundles/AppleIntelHD4000GraphicsMTLDriver.bundle')


def run_shard(args, shard, paths):
    out = Path(args.out) / f'shard-{shard:02d}'
    for sub in ('tmp', 'dump', 'cache'):
        (out / sub).mkdir(parents=True, exist_ok=True)
    (out / 'libs.txt').write_text(''.join(p + '\n' for p in paths))
    env = environment_control(args.hostrt, out) if args.control else environment(args.hostrt, args.bundle, out)
    env['CENSUS_TIMEOUT'] = str(args.timeout)
    env['CENSUS_VISIBLE'] = str(Path(args.out) / 'visible.tsv')
    first_lib, first_fn, attempt = 0, 0, 0
    while True:
        log = out / f'attempt-{attempt:03d}.txt'
        with open(log, 'wb') as f:
            # DYLD_* go through /usr/bin/env's argv: SIP strips them from sandbox-exec's own environment
            proc = subprocess.Popen(['/usr/bin/sandbox-exec', '-p', PROFILE.format(out=out), '/usr/bin/env', '-i',
                                     *(f'{k}={v}' for k, v in env.items()), args.driver, str(out / 'libs.txt'),
                                     str(first_lib), str(first_fn), args.partners], cwd=args.bundle or args.hostrt, env={},
                                    stdout=f, stderr=subprocess.STDOUT)
            # the driver's own alarm ends a slow function; a process that writes nothing for longer than that (Rosetta
            # stopped it with signals blocked) is ended from here
            quiet, size = 0, -1
            while True:
                try:
                    proc.wait(timeout=2)
                    break
                except subprocess.TimeoutExpired:
                    now = log.stat().st_size
                    quiet = 0 if now != size else quiet + 2
                    size = now
                    if quiet > args.timeout + 120:
                        proc.kill()
        last = None
        for line in log.read_text(errors='replace').splitlines():
            m = EVENT.match(line)
            if m:
                last = (m.group(1), m.group(2))
        if not last or last[0] in ('DONE', 'NO-DEVICE', 'NO-PARTNERS'):
            return shard, attempt + 1
        if last[0] in ('CRASH', 'TIMEOUT'):
            i, j = (int(x) for x in last[1].split()[:2])
            first_lib, first_fn = (i, j + 1) if j >= 0 else (i + 1, 0)
        elif last[0] in ('BEGIN', 'FN'):  # ended without a CRASH line (killed): resume after that function
            i, j = (int(x) for x in last[1].split()[:2])
            first_lib, first_fn = i, j + 1
        else:  # LIB/ARCHIVE/END as the last line without DONE: resume after it
            fields = last[1].split()
            i = int(fields[0])
            j = int(fields[1]) if last[0] == 'END' else -1
            first_lib, first_fn = (i, j + 1) if j >= 0 else (i + 1, 0)
        attempt += 1


# Failure classes. A function fails in one place: the order below is the order of the checks.
STANDIN_31001 = re.compile(r'\[standin\].*31001.*status=([1-9]\d*)')
LLVM_ERROR = re.compile(r'LLVM ERROR: %s" arg0="([^"]*)|LLVM ERROR: (.*)')
NAMED_INTRINSIC = re.compile(r'(air\.[A-Za-z0-9_]+(?:\.[A-Za-z0-9_]+)*|(?<![A-Za-z0-9_])mtl\.[A-Za-z0-9_]+(?:\.[A-Za-z0-9_]+)*)')
UNDEFINED = re.compile(r'undefined reference to `([A-Za-z0-9_.]+)')


TYPE_TOKEN = re.compile(r'(v\d+)?[fiu]\d+|[su]|p\d+[a-z]*\d*|v\d+[a-z]\d+')


def family(name):
    """An intrinsic's family: its name without the type and address-space suffixes, in IGIL's spelling after `air.`
    (air.simd_max.u.i32 and IGIL's air_simd_max_u_i32 are both air.simd_max; air.load.implicit_imageblock and
    air_load_implicit_imageblock both air.load_implicit_imageblock)."""
    if name.startswith('air_'):
        parts = name.split('_')
        while len(parts) > 2 and TYPE_TOKEN.fullmatch(parts[-1]):
            parts.pop()
        return 'air.' + '_'.join(parts[1:])
    parts = name.split('.')
    keep = [p for p in parts if not re.fullmatch(r'(v\d+)?[fiu]\d+|p\d+[a-z]*\d*|i1|[sul]|v\d+[a-z]\d+|f16|f32|f64|\d+', p)]
    return keep[0] + '.' + '_'.join(keep[1:]) if len(keep) > 1 else '.'.join(keep)


SITES = [  # where a crash ended the compile: a backtrace frame or a message, and the class it gives
    ('Cannot lazy load GPUCompiler dylib', 'host-path'),
    ('unable to read PCH file /System/', 'host-path'),
    ('reportUnsupportedFunctionReferenceError', 'igil-unsupported-function'),
    ('reportUnsupportedMaxWorkGroupSizeMetadataError', 'igil-max-workgroup-size'),
    ('IGILErrorMessageHandlers', 'igil-error'),
    ('generateIGIL', 'intel-plugin'),
    ('MTLCompilerBuildRequestWithOptions', 'intel-plugin'),
    ('backendCompileExecutableRequest', '3802-read'),   # 3802 reading the downgraded module
    ('fixIr', '31001-downgrade'),
    ('downgradeAIRModule', '31001-downgrade'),          # 31001's AIR downgrade pass (MetalOld's route)
    ('WriteBitcode31001', '31001-downgrade'),
    ('IGILUniformAnalysis', 'intel-plugin'),
    ('IGILInstructionCleanup', 'intel-plugin'),
    ('getLazyBitcodeModule', 'bitcode-read'),
    ('report_fatal_error', 'llvm-fatal'),
    ('MTLReportFailure', 'metal-validation'),
]


STANDIN_REFUSALS = [  # the stand-in's message, and the class it gives
    ('the downgraded module is not readable', 'refused-unreadable-module'),   # 31001 passed a type through (bfloat)
    ('(a multisample array texture)', 'refused-multisample-array'),
    ('element by element (thread_elements)', 'refused-matrix-elements'),
    ('simdgroup_matrix needs a 32-lane SIMD-group', 'refused-matrix-width'),   # built for 8 or 16 lanes
    ('(ray tracing)', 'refused-ray-tracing'),
    ('(imageblock data: tile memory)', 'refused-imageblock'),
    ('the HD 4000 cannot export stencil', 'refused-stencil-export'),
    ('a device feature the HD 4000 answers NO', 'refused-device-feature'),
    ('an Apple GPU feature with no form on the HD 4000', 'refused-device-feature'),
    ('a write to a texture read from memory', 'refused-argument-buffer-texture-write'),
    ('the generic address space', 'refused-generic-pointer'),
    ('a loop that never exits with a branch inside it', 'refused-endless-loop'),
    ('(a call through a function cast to another parameter list)', 'refused-function-cast'),
    ('(a pointer loaded from device memory in a vertex or fragment function)', 'refused-device-pointer'),
    ('a texel offset known only at run time', 'refused-sample-offset'),   # airpass.c: no translation with mipmaps
    ("this pipeline's function pointers", 'refused-function-pointer'),   # src/fnptr.c: a form it cannot lower
]


def classify(record):
    """(class, detail) for one function record."""
    status, err, notes = record['status'], record.get('err') or '', '\n'.join(record.get('notes', []))
    if status == 'OK':
        return 'ok', ''
    if status == 'SKIP':
        return 'not-a-pipeline-stage', 'no stage' if record.get('stage') == 'no-stage' else f'function type {record.get("type")}'
    if status == 'TIMEOUT':
        return 'timeout', ''
    if status == 'KILLED' and 'rosetta error' not in notes:
        return 'killed', 'the process stopped answering'
    if status == 'BEGIN':
        return 'not-reached', ''
    if 'rosetta error' in notes:
        return 'host-rosetta', 'Rosetta stopped the x86_64 compiler (host replay only)'
    stage = record.get('stage', '')
    if stage == 'fragment-no-partner':
        # 27's Metal compiles the fragment stage first: when 3802 answered it, only the link with a vertex stage is
        # unchecked
        if compiled_alone(record):
            return 'ok-fragment-unlinked', err[:200]
        return 'census-no-partner', err[:200]
    if stage in ('vertex-descriptor', 'stage-input-descriptor'):
        return 'census-vertex-descriptor', err[:200]
    # after a retry with other constants (the stand-in refused an endless loop), only the retry's own lines count;
    # the census's own lines (retries, refused specializations) are not the compiler's
    lines = record.get('notes', [])
    loop = max((k for k, n in enumerate(lines) if n.startswith('[census] LOOP-RETRY')), default=-1)
    text = err + '\n' + '\n'.join(n for n in lines[loop + 1:] if not n.startswith('[census] '))
    named = sorted({family(n) for n in NAMED_INTRINSIC.findall(text) if not n.startswith(('air.version', 'air.language'))}
                   | set(UNDEFINED.findall(text)))
    hint = ''
    if 'unresolved visible function reference' in text:
        return 'visible-function', err.split('reference:', 1)[-1].split('|')[0].strip()[:120]
    if status == 'CRASH':
        site = next((cls for key, cls in SITES if key in text), 'other')
        m = LLVM_ERROR.search(text)
        detail = ','.join(named) if named else ((m.group(1) or m.group(2))[:160] if m else '')
        if site == 'host-path':
            return 'host-rosetta', 'a compiler file at a /System path the host replay lacks'
        return f'crash-{site}', (detail + hint)[:300]
    # the stand-in's own refusals (metal/adapter src/airpass.c): a failed compile with the reason, not sent to 3802
    # (or, for a specialization, to 31001)
    for key, cls in STANDIN_REFUSALS:
        if key in text:
            return cls, ','.join(named) or err.split('function: ', 1)[-1][:160]
    if stage == 'specialize':
        return 'specialize', err[:200]
    if named:
        return 'compile-intrinsic', ','.join(named)
    m = LLVM_ERROR.search(text)
    if m:
        return 'compile-llvm', ((m.group(1) or m.group(2))[:200] + hint)[:300]
    return 'compile-other', (err[:200] + hint)[:300]


DOWNGRADE = re.compile(r'\[standin\] #(\d+) downgrade: type 7 to 31001, .* name (\S+),')
REPLY3802 = re.compile(r'\[standin\] #(\d+) 3802 reply status=(\d+)')


def compiled_alone(record):
    """Whether 3802 answered the record's own function (status 0) in this record's requests."""
    ids = {m.group(1) for n in record.get('trace', []) for m in [DOWNGRADE.search(n)] if m and m.group(2) == record['function']}
    return any(m.group(1) in ids and m.group(2) == '0' for n in record.get('trace', []) for m in [REPLY3802.search(n)] if m)


def relative(path, by_path):
    """The inventory path (System-relative) a listed library path ends with; a repaired copy keeps its System path."""
    return max((p for p in by_path if path.endswith(p)), key=len, default=path)


def parse(out):
    """Every function record of a run, in order; a later attempt's record replaces an earlier one."""
    out = Path(out)
    inv = json.loads((out / 'inventory.json').read_text())
    by_path = {r['path']: r for r in inv['libraries']}
    records, libs = {}, {}
    for shard in sorted(out.glob('shard-*')):
        paths = [relative(l.split('\t')[0], by_path) for l in (shard / 'libs.txt').read_text().split('\n')]
        # in the order they ran (attempt-1000 after attempt-999)
        for log in sorted(shard.glob('attempt-*.txt'), key=lambda p: int(p.stem.split('-')[1])):
            current, notes, crashed = None, [], None
            for line in log.read_text(errors='replace').splitlines():
                m = EVENT.match(line)
                if not m:
                    if current is not None:
                        notes.append(line)
                    elif crashed is not None and keep_note(line):
                        records[crashed]['notes'].append(line)
                    continue
                crashed = None
                kind, rest = m.groups()
                fields = rest.split()
                if kind in ('LIB', 'ARCHIVE'):
                    entry = libs.setdefault(paths[int(fields[0])], {})
                    kv = dict(f.split('=', 1) for f in fields[1:] if '=' in f)
                    if kind == 'LIB':
                        entry['load'] = kv.get('status')
                        entry['functions'] = int(kv.get('functions', 0))
                        if kv.get('status') != 'OK':
                            entry['load_err'] = rest.split('err=', 1)[-1]
                    else:
                        entry['archive'] = kv.get('status')
                        entry['archive_pipeline'] = rest.split('pipeline=', 1)[-1].split(' err=')[0]
                        entry['archive_err'] = rest.split('err=', 1)[-1]
                elif kind == 'BEGIN':
                    i, j, name = int(fields[0]), int(fields[1]), rest.split(' ', 2)[2]
                    current = (paths[i], name)
                    records[current] = dict(library=current[0], function=name, status='BEGIN')
                    notes = []
                elif kind == 'LINK' and current:
                    records[current].setdefault('linked', []).append(
                        dict(name=fields[2], source=rest.split('from=', 1)[-1]))
                elif kind == 'VARIANT' and current:
                    records[current]['variant'] = dict(f.split('=', 1) for f in fields[2:] if '=' in f)
                elif kind == 'FN' and current:
                    kv = dict(f.split('=', 1) for f in fields[2:] if '=' in f)
                    records[current].update(type=int(kv.get('type', 0)), constants=int(kv.get('constants', 0)))
                elif kind == 'END' and current:
                    kv = rest.split(' ', 2)[2] if len(fields) > 2 else ''
                    status = re.search(r'status=(\S+)', kv).group(1)
                    stage = re.search(r'stage=(\S+)', kv).group(1)
                    records[current].update(status=status, stage=stage, err=kv.split('err=', 1)[-1],
                                            notes=[n for n in notes if keep_note(n)][-16:])
                    if stage == 'fragment-no-partner':
                        records[current]['trace'] = [n for n in notes if DOWNGRADE.search(n) or REPLY3802.search(n)][:8]
                    current = None
                elif kind in ('CRASH', 'TIMEOUT') and current:
                    records[current].update(status=kind, stage=kind.lower(), err=rest,
                                            notes=[n for n in notes if keep_note(n)][-16:])
                    crashed, current = current, None
            if current is not None:  # the process was ended from outside on this function (a hang)
                records[current].update(status='KILLED', stage='killed', err='-',
                                        notes=[n for n in notes if keep_note(n)][-16:])
    return inv, libs, records


def keep_note(line):
    return bool(re.search(r'LLVM ERROR|error|Error|air\.|status=[1-9]|abort|ssertion|nsupported|Cannot|fault|q2log|'
                          r'generateIGIL|BuildRequestWithOptions|getLazyBitcodeModule|fixIr|report_fatal|ReportFailure|'
                          r'backendCompileExecutableRequest|downgradeAIRModule|WriteBitcode31001|IGILUniformAnalysis|'
                          r'IGILInstructionCleanup', line)) \
        and not line.startswith('[ip]') or line.startswith(('rosetta error', '[census] ')) or 'PCH file' in line


FUNCTION_TYPES = {1: 'vertex', 2: 'fragment', 3: 'kernel', 5: 'visible', 6: 'intersection', 7: 'mesh', 8: 'object'}
VARIANT_KEYS = ('spec', 'partner', 'raster', 'topology', 'color', 'depth', 'layout', 'linked')
# Workload scorecards: libraries by System path (and the repaired-library overlay as its own); GESS (MLX) apart
WORKLOADS = [('CoreDisplay', r'/CoreDisplay\.framework/'), ('QuartzCore', r'/QuartzCore\.framework/'),
             ('RenderBox', r'/RenderBox\.framework/'), ('VectorKit', r'/VectorKit\.framework/'),
             ('WeatherUI', r'/WeatherUI\.framework/'), ('CoreComposite', r'/CoreComposite\.framework/'),
             ('GESS', r'/GESS\.framework/')]


def rank(cls):
    """How far a function got: 0 pipeline made, 1 fragment compiled with its link unchecked, 2 a clean failure (the
    caller gets an error), 3 the compile ended or stalled the process; None when not decided (no stage, an Apple GPU
    driver's resource, undecided on the host)."""
    if cls == 'ok':
        return 0
    if cls == 'ok-fragment-unlinked':
        return 1
    if cls in ('not-a-pipeline-stage',) + NOT_APPLICABLE + UNCHECKED + ('not-reached',):
        return None
    if cls.startswith('crash-') or cls in ('timeout', 'killed'):
        return 3
    return 2


OUTCOME = {0: 'ok', 1: 'unlinked', 2: 'failed', 3: 'aborted', None: 'undecided'}


def scope(cls):
    if cls == 'not-a-pipeline-stage':
        return 'not-a-stage'
    if cls in NOT_APPLICABLE:
        return 'not-applicable'
    return 'decided' if rank(cls) is not None else 'undecided'


def variant_of(record, where=lambda source: source):
    """The variant a record's stage used: the driver's VARIANT line, else (runs before it) what the log shows, '?' for
    the rest; and the linked set."""
    v = dict(record.get('variant') or {})
    if not v:
        stage, notes = record.get('stage', ''), record.get('notes', [])
        tried = [n.split('constants=', 1)[1].split()[0] for n in notes
                 if n.startswith(('[census] RETRY constants=', '[census] LOOP-RETRY constants='))]
        v = dict(spec='-' if stage == 'specialize' else tried[-1] if tried else ('0' if record.get('constants') else 'none'),
                 # a vertex stage's partner: census_fragment, or none with rasterization off (not in the log)
                 partner=stage.split('+', 1)[1] if stage.startswith('fragment+') else
                 'census_vertex' if stage == 'fragment' else '-' if stage == 'compute' else '?')
        v.update({k: '?' for k in VARIANT_KEYS if k not in v and k != 'linked'})
    # a linked function's library by its System path (the file the run loaded may be an overlay's copy)
    v['linked'] = ','.join(sorted(f'{l["name"]}@{where(l["source"])}' for l in record.get('linked', []))) or '-'
    return v


def variant_text(v):
    return ' '.join(f'{k}={v.get(k, "?")}' for k in VARIANT_KEYS)


def run_meta(out):
    """route, target and inputs of a run (run.json; a run before it was the metal27 route)."""
    out = Path(out)
    meta = json.loads((out / 'run.json').read_text()) if (out / 'run.json').exists() else dict(route='metal27')
    if 'target' not in meta:
        for shard in sorted(out.glob('shard-*')):
            for log in sorted(shard.glob('attempt-*.txt'))[:1]:
                for line in log.read_text(errors='replace').splitlines()[:50]:
                    m = DEVICE.match(line)
                    if m:
                        meta['target'] = f'{m.group(1)} (PCI 0x01668086, MTLIGAccelDevice, host replay)'
                        break
            if 'target' in meta:
                break
    return meta


def contents(out, inv, repaired):
    """{library: sha256 of the file the run loaded}: a repaired copy's own, else the System file's (inventory)."""
    out = Path(out)
    by_path = {r['path']: r for r in inv['libraries']}
    loaded = {}
    for shard in sorted(out.glob('shard-*')):
        for line in (shard / 'libs.txt').read_text().split('\n'):
            f = line.split('\t')[0]
            if f:
                loaded.setdefault(relative(f, by_path), f)
    result = {}
    for path, row in by_path.items():
        f = loaded.get(path)
        result[path] = sha(Path(f).read_bytes()) if path in repaired and f and Path(f).is_file() else row.get('sha256')
    return result


def rows_of(out, inv, records, repaired, content):
    meta = run_meta(out)
    by_path = {r['path']: r for r in inv['libraries']}
    rows = []
    for (path, name), r in sorted(records.items()):
        v = variant_of(r, lambda source: source if source == 'same' else relative(source, by_path))
        cls, detail = r['class'], r['detail']
        decided = ('census' if cls in UNCHECKED or cls == 'census-no-partner' else
                   'stand-in' if cls.startswith('refused-') else
                   'metal' if cls in ('specialize', 'visible-function') or cls.startswith('crash-metal') else
                   'compiler' if rank(cls) is not None else '-')
        rows.append(dict(library=path, content=content.get(path), repaired=path in repaired, symbol=name,
                         stage=FUNCTION_TYPES.get(r.get('type'), 'no-stage' if r.get('stage') == 'no-stage' else str(r.get('type', '-'))),
                         language=by_path.get(path, {}).get('function_language', {}).get(name),
                         target=meta.get('target'), route=meta.get('route'), decided=decided,
                         constants=r.get('constants', 0), **v, outcome=cls, rank=rank(cls), detail=detail,
                         status=r.get('status')))
    return meta, rows


def scorecards(per_lib, repaired):
    """Per workload (WORKLOADS, the repaired libraries, everything, everything but GESS): libraries, functions, and
    functions per outcome."""
    cards = collections.OrderedDict()
    groups = [(n, lambda p, rx=rx: re.search(rx, p)) for n, rx in WORKLOADS]
    groups += [('repaired', lambda p: p in repaired), ('all', lambda p: True),
               ('all-but-GESS', lambda p: not re.search(r'/GESS\.framework/', p))]
    for name, match in groups:
        c = collections.Counter()
        libs = 0
        for path, lib in per_lib.items():
            if not match(path):
                continue
            libs += 1
            for cls, n in lib['counts'].items():
                key = OUTCOME[rank(cls)] if rank(cls) is not None else scope(cls)
                c[key] += n
                c['functions'] += n
        cards[name] = dict(libraries=libs, **{k: c[k] for k in ('functions', 'ok', 'unlinked', 'failed', 'aborted',
                                                                 'not-a-stage', 'not-applicable', 'undecided')})
    return cards


def summary(args):
    out = Path(args.out)
    inv, libs, records = parse(out)
    by_path = {r['path']: r for r in inv['libraries']}
    # libraries whose results are for the repaired copy the pack installs (a run with --overlay merged in)
    repaired = set((out / 'repaired.txt').read_text().split()) if (out / 'repaired.txt').exists() else set()
    per_lib = collections.OrderedDict()
    classes = collections.Counter()
    families = collections.Counter()
    by_language = collections.defaultdict(collections.Counter)
    loop_retry = collections.Counter()  # final class of the functions retried after an endless-loop refusal
    for (path, name), r in sorted(records.items()):
        cls, detail = classify(r)
        if cls not in PASSING and AGX_DRIVER.match(path):
            cls, detail = 'agx-driver-resource', cls + ': ' + detail
        by_language[by_path.get(path, {}).get('function_language', {}).get(name) or '?'][cls] += 1
        r['class'], r['detail'] = cls, detail
        if any(n.startswith('[census] LOOP-RETRY') for n in r.get('notes', [])):
            loop_retry[cls] += 1
        classes[cls] += 1
        if cls.endswith('-intrinsic') or cls == 'crash-igil-unsupported-function':
            for f in {family(n) for n in detail.split(',') if n.startswith('air')}:
                families[f] += 1
        lib = per_lib.setdefault(path, dict(counts=collections.Counter(), failing={}))
        lib['counts'][cls] += 1
        if cls not in PASSING + NOT_APPLICABLE:
            lib['failing'][name] = [cls, detail]
    for path, row in by_path.items():
        lib = per_lib.setdefault(path, dict(counts=collections.Counter(), failing={}))
        info = libs.get(path, {})
        lib['container'] = row['kind']
        lib['types'] = row.get('types')
        lib['repaired'] = path in repaired
        lib['load'] = info.get('load', 'not-run')
        if info.get('load_err'):
            lib['load_err'] = info['load_err'][:300]
        if 'archive' in info:
            lib['archive'] = info['archive']
            lib['archive_pipeline'] = info.get('archive_pipeline', '-')[:200]
    (out / 'results.json').write_text(json.dumps([dict(r) for r in records.values()], indent=1) + '\n')
    content = contents(out, inv, repaired)
    for path, lib in per_lib.items():
        lib['content'] = content.get(path)
    meta, rows = rows_of(out, inv, records, repaired, content)
    with open(out / 'rows.jsonl', 'w') as f:
        for row in rows:
            f.write(json.dumps(row, separators=(',', ':')) + '\n')
    totals = dict(system_build=inv['system_build'], libraries=len(by_path), functions=len(records),
                  classes=dict(sorted(classes.items())), families=dict(families.most_common()),
                  by_language={v: dict(sorted(c.items())) for v, c in sorted(by_language.items())},
                  loop_retry=dict(sorted(loop_retry.items())))
    lib_status = collections.Counter()
    for path, lib in per_lib.items():
        lib['verdict'] = verdict(lib, path)
        lib_status[lib['verdict']] += 1
    totals['library_verdicts'] = dict(sorted(lib_status.items()))
    totals['scorecards'] = scorecards(per_lib, repaired)
    (out / 'libraries.json').write_text(json.dumps({p: dict(verdict=l['verdict'], load=l['load'], archive=l.get('archive'))
                                                    for p, l in sorted(per_lib.items())}, indent=0) + '\n')
    print(json.dumps(totals, indent=1))
    if args.baseline:
        Path(args.baseline).write_text(baseline_text(meta, totals, per_lib, rows))


# Rows the committed baseline lists by name: every function but those with a pipeline made or no stage, which it
# keeps per library as a count and the sha256 of their sorted "symbol TAB variant" lines (the run's rows.jsonl lists
# them; the repository's 1 MiB file limit does not hold 44,000 names).
DIGESTED = ('ok', 'not-a-pipeline-stage')


def digest_lines(lines):
    return hashlib.sha256(''.join(sorted(l + '\n' for l in lines)).encode()).hexdigest()


def baseline_text(meta, totals, per_lib, rows):
    variants, details = {}, {}
    intern = lambda table, x: table.setdefault(x, len(table))
    by_lib = collections.defaultdict(list)
    for row in rows:
        by_lib[row['library']].append(row)
    libraries = {}
    for p, l in sorted(per_lib.items()):
        entry = dict(container=l['container'], load=l['load'], verdict=l['verdict'],
                     **({'content': l['content']} if l.get('content') else {}),
                     **({'mtlb_types': l['types']} if l.get('types') else {}),
                     **({'repaired': True} if l.get('repaired') else {}),
                     counts=dict(sorted(l['counts'].items())),
                     **({'archive': l['archive'], 'archive_pipeline': l['archive_pipeline']} if 'archive' in l else {}))
        listed, digested = [], collections.defaultdict(list)
        for row in by_lib.get(p, []):
            vt = variant_text(row)
            if row['outcome'] in DIGESTED:
                digested[row['outcome']].append(f'{row["symbol"]}\t{vt}')
            else:
                listed.append([row['symbol'], row['outcome'], intern(details, row['detail'][:160]), intern(variants, vt)])
        if digested:
            entry['digest'] = {k: [len(v), digest_lines(v)] for k, v in sorted(digested.items())}
        if listed:
            entry['rows'] = listed
        libraries[p] = entry
    base = dict(format=2, tool='metal/shaders/census27', route=meta.get('route'), target=meta.get('target'),
                **{k: v for k, v in meta.items() if k in ('hostrt', 'bundle', 'driver', 'partners', 'overlays')},
                **totals, variants=list(variants), details=list(details), libraries_detail=libraries)
    return (json.dumps(base, indent=None, separators=(',', ':'), sort_keys=False)
            .replace(',"libraries_detail":{', ',\n"libraries_detail":{\n').replace('},"/', '},\n"/') + '\n')


PASSING = ('ok', 'not-a-pipeline-stage', 'ok-fragment-unlinked')
# The Apple GPU drivers' own resources (AGXMetal*.bundle/Contents/Resources: their runtimes and archives of driver
# bitcode). In the x86_64 cache only AGXCompilerCore and the AGXMetal* images name these files, no image links
# either, and an AGXMetal* bundle is the Metal driver of an AGXAccelerator (kexts that match only Apple silicon GPU
# nodes, AppleARMIODevice gpu,t8xxx/t60xx): no Intel Mac loads them. Their functions are counted apart, not failing.
AGX_DRIVER = re.compile(r'/System/Library/Extensions/AGXMetal[^/]*\.bundle/')
NOT_APPLICABLE = ('agx-driver-resource',)
# what the census could not decide on the host: no vertex stage found to link with, no vertex descriptor, Rosetta
UNCHECKED = ('census-no-partner', 'census-vertex-descriptor', 'host-rosetta')


def grouped(failing):
    """{class: {detail: [function, ...]}}: the committed form of a library's failing functions."""
    out = {}
    for fn, (cls, detail) in sorted(failing.items()):
        out.setdefault(cls, {}).setdefault(detail[:160], []).append(fn)
    return out


def failing_of(lib):
    """{function: class} of a baseline library's failing functions (format 1: grouped; format 2: its rows)."""
    if 'rows' in lib or 'failing' not in lib:
        return {fn: cls for fn, cls, _, _ in lib.get('rows', []) if cls not in PASSING + NOT_APPLICABLE}
    return {fn: cls for cls, details in lib.get('failing', {}).items() for fns in details.values() for fn in fns}


def verdict(lib, path=''):
    counts = lib['counts']
    if AGX_DRIVER.match(path):
        return 'agx-driver-resource'  # loaded by an Apple GPU's driver only; nothing on this GPU reaches it
    if lib.get('container') == 'indexed-LLVM':
        return 'llvm-module-index'  # LLVM modules by name, for a framework's own linking; no Metal function in it
    if lib.get('load') == 'OK' and not counts and lib.get('types') and set(lib['types']) <= {'4', '5'}:
        return 'stitchable-only'  # visible/stitchable functions only: reached through function stitching, not pipelines
    bad = sum(v for k, v in counts.items() if k not in UNCHECKED + PASSING + NOT_APPLICABLE)
    if lib.get('load') != 'OK':
        if lib.get('archive') == 'OK':
            return 'binary-archive'
        return 'not-loaded'
    if not counts:
        return 'no-functions' if lib.get('archive') != 'OK' else 'binary-archive'
    if bad:
        return 'fails'
    if any(k in UNCHECKED or k == 'ok-fragment-unlinked' for k in counts):
        return 'passes-checked-part'
    return 'passes'


class Side:
    """One side of a comparison: rows by (library, symbol) and libraries, from a run folder (rows.jsonl: every row),
    a format 2 baseline (listed rows; the passing and no-stage ones as digests) or a format 1 baseline (failing
    functions and per-class counts)."""

    def __init__(self, where):
        where = Path(where)
        self.rows, self.libs, self.digests = {}, {}, {}
        if where.is_dir():
            if not (where / 'rows.jsonl').exists():
                summary(argparse.Namespace(out=where, baseline=None))
            inv = json.loads((where / 'inventory.json').read_text())
            meta = run_meta(where)
            self.format, self.build, self.route, self.target = 'run', inv['system_build'], meta.get('route'), meta.get('target')
            for row in inv['libraries']:
                self.libs[row['path']] = dict(counts=collections.Counter(), content=row.get('sha256'))
            verdicts = json.loads((where / 'libraries.json').read_text()) if (where / 'libraries.json').exists() else {}
            for path, v in verdicts.items():
                self.libs.setdefault(path, dict(counts=collections.Counter()))['verdict'] = v['verdict']
            for line in (where / 'rows.jsonl').read_text().splitlines():
                r = json.loads(line)
                self.rows[r['library'], r['symbol']] = r
                lib = self.libs.setdefault(r['library'], dict(counts=collections.Counter()))
                lib.setdefault('counts', collections.Counter())[r['outcome']] += 1
                lib['content'] = r['content']
            return
        b = json.loads(where.read_text())
        self.format, self.build = b['format'], b['system_build']
        self.route, self.target = b.get('route', 'metal27'), b.get('target')
        for path, lib in b['libraries_detail'].items():
            self.libs[path] = dict(counts=collections.Counter(lib['counts']), content=lib.get('content'), verdict=lib.get('verdict'))
            if b['format'] == 1:
                for fn, cls in failing_of(lib).items():
                    self.rows[path, fn] = dict(library=path, symbol=fn, outcome=cls, rank=rank(cls), detail=None,
                                               **{k: '?' for k in VARIANT_KEYS})
                continue
            self.digests[path] = lib.get('digest', {})
            for name, cls, d, v in lib.get('rows', []):
                vt = dict(x.split('=', 1) for x in b['variants'][v].split(' '))
                self.rows[path, name] = dict(library=path, symbol=name, outcome=cls, rank=rank(cls),
                                             detail=b['details'][d], content=lib.get('content'), **vt)

    def lists(self, outcome):
        """Whether this side names every function of OUTCOME (a run names all; baselines name failing ones only)."""
        return self.format == 'run' or (self.format == 2 and outcome not in DIGESTED) or \
            (self.format == 1 and outcome not in PASSING + NOT_APPLICABLE)

    def digest_of(self, path):
        """{outcome: [count, sha256]} of the digested outcomes of PATH."""
        if self.format == 2:
            return self.digests.get(path, {})
        lines = collections.defaultdict(list)
        for (lib, name), r in self.rows.items():
            if lib == path and r['outcome'] in DIGESTED:
                lines[r['outcome']].append(f'{name}\t{variant_text(r)}')
        return {k: [len(v), digest_lines(v)] for k, v in sorted(lines.items())}


def same_variant(a, b):
    """The fields both sides know agree (a '?' is not known: a run before the VARIANT line)."""
    return all(a.get(k, '?') == b.get(k, '?') or '?' in (a.get(k, '?'), b.get(k, '?')) for k in VARIANT_KEYS)


def change_of(o, n, peer=False):
    """The category of a row present on both sides, or None when nothing differs."""
    ro, rn = o['rank'], n['rank']
    so, sn = scope(o['outcome']), scope(n['outcome'])
    if so != sn and 'decided' in (so, sn):
        return 'scope-loss' if so == 'decided' else 'scope-gain'
    if ro is not None and rn is not None and ro != rn:
        return 'regression' if rn > ro else 'improvement'
    if o['outcome'] != n['outcome']:
        return None if peer and ro == rn else 'class-changed'
    if not same_variant(o, n):
        return 'variant-changed'
    if not peer and None not in (o.get('detail'), n.get('detail')) and o['detail'][:160] != n['detail'][:160]:
        return 'detail-changed'
    return None


# what counts against a comparison: a regression exits 1; --strict also every other unreviewed change
REGRESSIONS = ('regression', 'scope-loss', 'missing', 'new-failure', 'missing-library')
INFORMATIONAL = ('detail-changed',)


def reviewed_entries(path, old, new):
    if not path or not Path(path).exists():
        return []
    out = []
    for e in json.loads(Path(path).read_text())['entries']:
        if e.get('builds') and e['builds'] != [old.build, new.build]:
            continue
        out.append(e)
    return out


def is_reviewed(entries, library, symbol, category, changed=()):
    """The reviewed entry covering a change: its library (a trailing * matches a prefix), symbol and category (a list
    of categories; '*' any); an entry with "content_changed": true covers only libraries whose file differs between the two sides."""
    for e in entries:
        if e.get('content_changed') and library not in changed:
            continue
        if e['library'] != library and not (e['library'].endswith('*') and library.startswith(e['library'][:-1])):
            continue
        if e.get('symbol', '*') not in ('*', symbol):
            continue
        change = e.get('change', '*')
        if change != '*' and category not in ([change] if isinstance(change, str) else change):
            continue
        return e
    return None


def compare(args):
    old, new = Side(args.old), Side(args.new)
    peer = getattr(args, 'peer', False)
    entries = reviewed_entries(getattr(args, 'reviewed', None), old, new)
    found = []   # (category, library, symbol, old outcome, new outcome, note)
    for path in sorted(set(old.libs) | set(new.libs)):
        if path not in new.libs:
            found.append(('missing-library', path, '*', '-', '-', ''))
            continue
        if path not in old.libs:
            found.append(('new-library', path, '*', '-', '-', ''))
        elif old.libs[path].get('content') and new.libs[path].get('content') and \
                old.libs[path]['content'] != new.libs[path]['content']:
            found.append(('content-changed', path, '*', old.libs[path]['content'][:12], new.libs[path]['content'][:12], ''))
    for key in sorted(set(old.rows) | set(new.rows)):
        path, name = key
        o, n = old.rows.get(key), new.rows.get(key)
        if path not in old.libs or path not in new.libs:
            continue   # a library one side lacks: listed above
        if o and n:
            c = change_of(o, n, peer)
            if c:
                note = '' if same_variant(o, n) else 'variant: ' + ' '.join(
                    f'{k}={o.get(k)}->{n.get(k)}' for k in VARIANT_KEYS if o.get(k) != n.get(k) and '?' not in (o.get(k), n.get(k)))
                found.append((c, path, name, o['outcome'], n['outcome'], note))
        elif o:
            if not new.lists(o['outcome']):
                continue   # the new side counts it without naming it: the counts and digests below
            found.append(('missing', path, name, o['outcome'], '-', '') if new.format == 'run' else
                         ('unlisted', path, name, o['outcome'], '?', ''))
        else:
            if not old.lists(n['outcome']):
                continue
            if old.format == 'run':   # a new input
                cat = 'new-failure' if (n['rank'] or 0) >= 2 else 'new-input'
            else:   # the old side counted it without naming it: a pipeline made or no stage
                cat = ('new-failure' if n['rank'] >= 2 else 'regression') if n['rank'] is not None else 'scope-loss'
            found.append((cat, path, name, '-' if old.format == 'run' else '?', n['outcome'], ''))
    # what a baseline counts without naming: format 1 every passing or not-applicable class, format 2 the digests
    for path in sorted(set(old.libs) & set(new.libs)):
        if 1 in (old.format, new.format):
            oc, nc = old.libs[path]['counts'], new.libs[path]['counts']
            for cls in sorted(set(oc) | set(nc)):
                if oc.get(cls, 0) != nc.get(cls, 0):
                    found.append(('count-changed', path, cls, str(oc.get(cls, 0)), str(nc.get(cls, 0)), ''))
            continue
        if old.format == 'run' and new.format == 'run':
            continue   # every row was joined
        od, nd = old.digest_of(path), new.digest_of(path)
        for cls in sorted(set(od) | set(nd)):
            x, y = od.get(cls, [0, '']), nd.get(cls, [0, ''])
            if x[0] != y[0]:
                found.append(('count-changed', path, cls, str(x[0]), str(y[0]), ''))
            elif x[1] != y[1] and not peer:
                found.append(('digest-changed', path, cls, str(x[0]), str(y[0]), 'names or variants differ'))
    # print, with the reviewed entries applied
    totals = collections.Counter()
    unexplained = collections.Counter()
    listing = []
    changed = {path for cat, path, *_ in found if cat == 'content-changed'}
    for cat, path, name, a, b, note in found:
        e = is_reviewed(entries, path, name, cat, changed)
        tag = 'reviewed' if e else 'REGRESSION' if cat in REGRESSIONS else 'info' if cat in INFORMATIONAL or cat == 'improvement' else 'CHANGE'
        totals[cat, tag] += 1
        if not e and cat not in INFORMATIONAL:
            unexplained[cat] += 1
        listing.append(dict(category=cat, tag=tag, library=path, symbol=name, old=a, new=b, note=note,
                            reason=e.get('reason') if e else None))
        if not getattr(args, 'quiet', False):
            print(f'{tag} {cat} {path} {name}: {a} -> {b}' + (f' ({note})' if note else '') + (f' [{e["reason"]}]' if e else ''))
    print(f'compare {old.route}/{old.build} -> {new.route}/{new.build}: {len(old.rows)} and {len(new.rows)} rows listed')
    for (cat, tag), k in sorted(totals.items()):
        print(f'  {cat} ({tag}): {k}')
    regressions = sum(k for (cat, tag), k in totals.items() if tag == 'REGRESSION')
    print(f'  unexplained: {sum(unexplained.values())}, regressions: {regressions}')
    if getattr(args, 'json', None):
        Path(args.json).write_text(json.dumps(dict(old=dict(build=old.build, route=old.route),
                                                   new=dict(build=new.build, route=new.route),
                                                   totals={f'{c} ({t})': k for (c, t), k in sorted(totals.items())},
                                                   changes=listing), indent=1) + '\n')
    if regressions:
        return 1
    return 1 if getattr(args, 'strict', False) and sum(unexplained.values()) else 0


def peer(args):
    """Two routes' runs of the same inputs, function by function (run folders): where each made the pipeline the other
    did not (by rank: a pipeline made, a fragment compiled with its link unchecked, a clean failure, an end of the
    process), with the variant each used. A function whose variants differ (another specialization, partner stage,
    attachment or vertex layout) was not given the same entry on both and is listed apart. Per library and per
    workload scorecard the same counts. --json writes everything."""
    a, b = Side(args.a), Side(args.b)
    names = (a.route or 'a', b.route or 'b')
    if names[0] == names[1]:
        names = (f'{names[0]}:{a.build}', f'{names[1]}:{b.build}')
    groups = [(n, lambda p, rx=rx: re.search(rx, p)) for n, rx in WORKLOADS]
    repaired = {r['library'] for r in list(a.rows.values()) + list(b.rows.values()) if r.get('repaired')}
    groups += [('repaired', lambda p: p in repaired), ('all', lambda p: True),
               ('all-but-GESS', lambda p: not re.search(r'/GESS\.framework/', p))]
    functions, per_lib = [], collections.defaultdict(collections.Counter)
    cards = {n: collections.Counter() for n, _ in groups}
    for key in sorted(set(a.rows) | set(b.rows)):
        x, y = a.rows.get(key), b.rows.get(key)
        path, name = key
        if not x or not y:
            cat = f'only-{names[0]}' if x else f'only-{names[1]}'
        else:
            sx, sy = scope(x['outcome']), scope(y['outcome'])
            entry = 'same-entry' if same_variant(x, y) else 'different-entry'
            if (x.get('content') or '') != (y.get('content') or ''):
                entry = 'different-input'
            if sx != 'decided' or sy != 'decided':
                cat = f'both {sx}' if sx == sy else f'scope {sx}/{sy}'
            elif x['rank'] == y['rank']:
                cat = f'same {OUTCOME[x["rank"]]}'
            else:
                cat = f'{names[0]}-better' if x['rank'] < y['rank'] else f'{names[1]}-better'
            cat = f'{cat} ({entry})'
        for n, match in groups:
            if match(path):
                cards[n][cat] += 1
        per_lib[path][cat] += 1
        if not cat.startswith(('same ', 'both ')):
            functions.append(dict(library=path, symbol=name, category=cat,
                                  **{names[0]: x and dict(outcome=x['outcome'], detail=(x.get('detail') or '')[:200],
                                                          variant=variant_text(x))},
                                  **{names[1]: y and dict(outcome=y['outcome'], detail=(y.get('detail') or '')[:200],
                                                          variant=variant_text(y))}))
    total = cards['all']
    print(f'peer {names[0]} ({a.build}) vs {names[1]} ({b.build}): {len(a.rows)} and {len(b.rows)} functions')
    for cat, k in sorted(total.items()):
        print(f'  {cat}: {k}')
    print('scorecards (functions per category):')
    for n, c in cards.items():
        print(f'  {n}: ' + ', '.join(f'{k} {v}' for k, v in sorted(c.items())))
    print('libraries where the routes differ:')
    for path, c in sorted(per_lib.items()):
        diff = {k: v for k, v in c.items() if not k.startswith(('same ', 'both '))}
        if diff:
            print(f'  {path}: ' + ', '.join(f'{k} {v}' for k, v in sorted(diff.items())))
    verdicts = {p: (a.libs.get(p, {}).get('verdict'), b.libs.get(p, {}).get('verdict')) for p in sorted(set(a.libs) | set(b.libs))}
    verdicts = {p: v for p, v in verdicts.items() if v[0] != v[1]}
    print('libraries whose verdict differs:')
    for p, (x, y) in verdicts.items():
        print(f'  {p}: {x} / {y}')
    if args.json:
        Path(args.json).write_text(json.dumps(dict(
            verdicts={p: {names[0]: x, names[1]: y} for p, (x, y) in verdicts.items()},
            sides={names[0]: dict(build=a.build, route=a.route, target=a.target),
                   names[1]: dict(build=b.build, route=b.route, target=b.target)},
            totals=dict(sorted(total.items())), scorecards={n: dict(sorted(c.items())) for n, c in cards.items()},
            libraries={p: dict(sorted(c.items())) for p, c in sorted(per_lib.items())},
            functions=functions), indent=1) + '\n')
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    a = sub.add_parser('inventory'); a.add_argument('system'); a.add_argument('output')
    a = sub.add_parser('run'); a.add_argument('system'); a.add_argument('out')
    a.add_argument('--hostrt', required=True); a.add_argument('--bundle')
    a.add_argument('--control', action='store_true', help="HOSTRT is control.py's runtime of the shipping stack (MetalOld)")
    a.add_argument('--driver', required=True); a.add_argument('--partners', required=True)
    a.add_argument('-j', '--jobs', type=int, default=8); a.add_argument('--only'); a.add_argument('--timeout', type=int, default=900)
    a.add_argument('--split', type=int, default=1500, help='cut a library with more functions than this into parts')
    a.add_argument('--start', type=int, default=0, help='with --split: the first function (by sorted name) to cover')
    a.add_argument('--overlay', action='append', help='a System-rooted folder (a repair output) whose copy of a library is used')
    a = sub.add_parser('summary'); a.add_argument('out'); a.add_argument('--baseline')
    a.add_argument('--system', help='write the inventory again from SYSTEM first (the same libraries)')
    a = sub.add_parser('compare'); a.add_argument('old'); a.add_argument('new')
    a.add_argument('--reviewed', default=str(Path(__file__).resolve().parent / 'reviewed.json'),
                   help='reviewed OS-input changes (entries for this pair of builds apply)')
    a.add_argument('--peer', action='store_true', help='two routes: outcomes by rank, classes not compared')
    a.add_argument('--strict', action='store_true', help='exit 1 on any unreviewed change, not only a regression')
    a.add_argument('--json', help='write every change found here'); a.add_argument('--quiet', action='store_true')
    a = sub.add_parser('peer'); a.add_argument('a'); a.add_argument('b'); a.add_argument('--json')
    args = ap.parse_args(argv)
    if args.cmd == 'inventory':
        Path(args.output).write_text(json.dumps(inventory(args.system), indent=1) + '\n')
    elif args.cmd == 'run':
        if not args.control and not args.bundle:
            ap.error('--bundle is required without --control')
        for name in ('hostrt', 'bundle', 'driver', 'partners'):
            if getattr(args, name):
                setattr(args, name, str(Path(getattr(args, name)).resolve()))
        args.overlay = [str(Path(o).resolve()) for o in (args.overlay or [])]
        args.out = str(Path(args.out).resolve())
        Path(args.out).mkdir(parents=True)
        (Path(args.out) / 'hostrt.txt').write_text(args.hostrt + '\n')
        files = lambda d, names: {n: sha((Path(d) / n).read_bytes()) for n in names if (Path(d) / n).is_file()}
        meta = dict(route='metalold-control' if args.control else 'metal27', hostrt=args.hostrt, bundle=args.bundle,
                    driver=sha(Path(args.driver).read_bytes()), partners=sha(Path(args.partners).read_bytes()),
                    overlays=args.overlay, timeout=args.timeout,
                    files=files(args.hostrt, ('pack.txt', 'bin/ip.dylib', 'dl/iCBE.dylib', 'dl/iCBE-real.dylib',
                                              'dl/libhaoMetalCompilerCompat.dylib', 'dl/libIGIL-Metal.dylib',
                                              'fw/Metal.framework/Versions/A/Metal', 'fw/Metal.framework/Versions/A/MetalOld.dylib',
                                              'bundles/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver',
                                              'root/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split')))
        if args.bundle:
            meta['files'].update(files(args.bundle, ('fw/Metal.framework/Versions/A/Metal', 'fw/Metal.framework/Versions/A/libHaoMetalShim.dylib',
                                                     'fw/MTLCompiler.framework/Versions/32023/MTLCompiler')))
        (Path(args.out) / 'run.json').write_text(json.dumps(meta, indent=1) + '\n')
        run(args)
    elif args.cmd == 'summary':
        if args.system:
            old = {r['path'] for r in json.loads((Path(args.out) / 'inventory.json').read_text())['libraries']}
            rows = [r for r in inventory(args.system) if r['path'] in old]
            (Path(args.out) / 'inventory.json').write_text(json.dumps(dict(system_build=system_build(args.system), libraries=rows), indent=1) + '\n')
        summary(args)
    elif args.cmd == 'compare':
        return compare(args)
    elif args.cmd == 'peer':
        return peer(args)
    return 0


def write_inventory(system, out, only=None, every=None):
    rows = inventory(system)
    if every is not None:
        every.extend(rows)
    if only:
        rows = [r for r in rows if re.search(only, r['path'])]
    (Path(out) / 'inventory.json').write_text(json.dumps(dict(system_build=system_build(system), libraries=rows), indent=1) + '\n')
    return rows


def run(args):
    system = Path(args.system)
    every = []
    rows = write_inventory(system, args.out, args.only, every)
    # a library with more than --split functions is cut into parts by sorted name, each a line of its own
    lines = []
    overlay = [Path(o) for o in (args.overlay or [])]
    for r in rows:
        n = sum((r.get('types') or {}).values())
        source = next((o / r['path'].lstrip('/') for o in reversed(overlay) if (o / r['path'].lstrip('/')).is_file()), None)
        if source is not None:  # a repaired copy: its types and hints are the original's, its functions the same
            r['source'] = str(source)
        hints = '\x1d'.join(f + '\x1e' + '\x1f'.join(v) for f, v in r.get('partner_hints', {}).items())
        line = (r.get('source') or str(system) + r['path']) + '\t' + '\x1f'.join(r.get('no_stage', [])) + '\t' + hints
        if args.split and n > args.split:
            for a in range(args.start, n, args.split):
                lines.append((r['size'] * args.split // n, line + f'\t{a}:{a + args.split}'))
        else:
            lines.append((r['size'], line))
    # every visible function of the System (all libraries, whatever --only), for the stages that name one: the driver
    # links it as an app would (CENSUS_VISIBLE)
    with open(Path(args.out) / 'visible.tsv', 'w') as f:
        for r in every:
            path = next((str(o / r['path'].lstrip('/')) for o in reversed(overlay) if (o / r['path'].lstrip('/')).is_file()),
                        str(system) + r['path'])
            for name in r.get('visible', []):
                if '\t' not in name and '\n' not in name:
                    f.write(f'{name}\t{path}\n')
    # the libraries an overlay serves: summary marks them `repaired` (counted as the pack installs them)
    (Path(args.out) / 'repaired.txt').write_text(''.join(r['path'] + '\n' for r in rows if r.get('source')))
    shards = [[] for _ in range(args.jobs)]
    loads = [0] * args.jobs
    for size, line in sorted(lines, key=lambda x: -x[0]):  # largest first onto the least loaded shard
        k = loads.index(min(loads))
        shards[k].append(line)
        loads[k] += size + 200000
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.jobs) as pool:
        for shard, attempts in pool.map(lambda k: run_shard(args, k, shards[k]), range(args.jobs)):
            print(f'shard {shard}: {attempts} process(es)', flush=True)
    summary(argparse.Namespace(out=args.out, baseline=None))


if __name__ == '__main__':
    sys.exit(main())
