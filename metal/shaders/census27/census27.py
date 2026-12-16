#!/usr/bin/env python3
"""census27: every function of every metallib of a Golden Gate System through the metal27 route, on the host replay.

  census27.py inventory SYSTEM OUT.json
  census27.py run SYSTEM OUT --hostrt HOSTRT --bundle BUNDLE --driver DRIVER --partners PARTNERS [-j N] [--only REGEX]
  census27.py summary OUT [--baseline NEW.json]
  census27.py compare BASELINE.json NEW.json

inventory: each regular *.metallib under SYSTEM (System, usr, Library), its sha256, container kind and slices
(lib/resource_formats.py), the function count our MTLB parser sees, and every AIR intrinsic name its modules declare.
run: the libraries in N shards, each a census27-driver process in the host replay's environment (the adapter bundle's
Metal27 + shim + stand-ins, the replay runtime's OCLP compilers and HD 4000 driver, a fake IOAccelerator), sandboxed
to write only into OUT; a process that crashes or times out is started again after the function it was on.
summary: one record per function (results.json), classified (classify()), and per-library counts; --baseline writes
the committed form: per library its counts, and its failing functions with class and intrinsic family.
compare: the libraries, functions and classes that differ between two baselines (exit 1 on a new failure).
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


EVENT = re.compile(r'^\[census\] (BEGIN|FN|LINK|END|CRASH|TIMEOUT|LIB|ARCHIVE|DONE|NO-DEVICE|NO-PARTNERS)\b ?(.*)$')


def run_shard(args, shard, paths):
    out = Path(args.out) / f'shard-{shard:02d}'
    for sub in ('tmp', 'dump', 'cache'):
        (out / sub).mkdir(parents=True, exist_ok=True)
    (out / 'libs.txt').write_text(''.join(p + '\n' for p in paths))
    env = environment(args.hostrt, args.bundle, out)
    env['CENSUS_TIMEOUT'] = str(args.timeout)
    env['CENSUS_VISIBLE'] = str(Path(args.out) / 'visible.tsv')
    first_lib, first_fn, attempt = 0, 0, 0
    while True:
        log = out / f'attempt-{attempt:03d}.txt'
        with open(log, 'wb') as f:
            # DYLD_* go through /usr/bin/env's argv: SIP strips them from sandbox-exec's own environment
            proc = subprocess.Popen(['/usr/bin/sandbox-exec', '-p', PROFILE.format(out=out), '/usr/bin/env', '-i',
                                     *(f'{k}={v}' for k, v in env.items()), args.driver, str(out / 'libs.txt'),
                                     str(first_lib), str(first_fn), args.partners], cwd=args.bundle, env={},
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
        for log in sorted(shard.glob('attempt-*.txt')):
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
                          r'backendCompileExecutableRequest', line)) \
        and not line.startswith('[ip]') or line.startswith(('rosetta error', '[census] ')) or 'PCH file' in line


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
    totals = dict(system_build=inv['system_build'], libraries=len(by_path), functions=len(records),
                  classes=dict(sorted(classes.items())), families=dict(families.most_common()),
                  by_language={v: dict(sorted(c.items())) for v, c in sorted(by_language.items())},
                  loop_retry=dict(sorted(loop_retry.items())))
    lib_status = collections.Counter()
    for path, lib in per_lib.items():
        lib['verdict'] = verdict(lib, path)
        lib_status[lib['verdict']] += 1
    totals['library_verdicts'] = dict(sorted(lib_status.items()))
    print(json.dumps(totals, indent=1))
    if args.baseline:
        base = dict(format=1, tool='metal/shaders/census27', **totals,
                    libraries_detail={p: dict(container=l['container'], load=l['load'], verdict=l['verdict'],
                                              **({'mtlb_types': l['types']} if l.get('types') else {}),
                                              **({'repaired': True} if l.get('repaired') else {}),
                                              counts=dict(sorted(l['counts'].items())),
                                              **({'archive': l['archive'], 'archive_pipeline': l['archive_pipeline']}
                                                 if 'archive' in l else {}),
                                              **({'failing': grouped(l['failing'])} if l['failing'] else {}))
                                      for p, l in sorted(per_lib.items())})
        Path(args.baseline).write_text(json.dumps(base, indent=None, separators=(',', ':'), sort_keys=False)
                                       .replace('},"/', '},\n"/') + '\n')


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
    """{function: class} of a baseline library."""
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


def compare(args):
    old, new = (json.loads(Path(p).read_text()) for p in (args.old, args.new))
    regressions = []
    for path, n in new['libraries_detail'].items():
        o = old['libraries_detail'].get(path)
        if o is None:
            print(f'new library {path}: {n["verdict"]}')
            continue
        nf, of = failing_of(n), failing_of(o)
        for fn, cls in nf.items():
            if fn not in of and cls not in UNCHECKED:
                regressions.append(f'{path} {fn}: {cls}')
            elif fn in of and of[fn] != cls:
                print(f'changed {path} {fn}: {of[fn]} -> {cls}')
        for fn in of:
            if fn not in nf:
                print(f'fixed {path} {fn}')
    for path in old['libraries_detail']:
        if path not in new['libraries_detail']:
            print(f'gone {path}')
    for r in regressions:
        print('REGRESSION', r)
    return 1 if regressions else 0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    a = sub.add_parser('inventory'); a.add_argument('system'); a.add_argument('output')
    a = sub.add_parser('run'); a.add_argument('system'); a.add_argument('out')
    a.add_argument('--hostrt', required=True); a.add_argument('--bundle', required=True)
    a.add_argument('--driver', required=True); a.add_argument('--partners', required=True)
    a.add_argument('-j', '--jobs', type=int, default=8); a.add_argument('--only'); a.add_argument('--timeout', type=int, default=900)
    a.add_argument('--split', type=int, default=1500, help='cut a library with more functions than this into parts')
    a.add_argument('--start', type=int, default=0, help='with --split: the first function (by sorted name) to cover')
    a.add_argument('--overlay', action='append', help='a System-rooted folder (a repair output) whose copy of a library is used')
    a = sub.add_parser('summary'); a.add_argument('out'); a.add_argument('--baseline')
    a.add_argument('--system', help='write the inventory again from SYSTEM first (the same libraries)')
    a = sub.add_parser('compare'); a.add_argument('old'); a.add_argument('new')
    args = ap.parse_args(argv)
    if args.cmd == 'inventory':
        Path(args.output).write_text(json.dumps(inventory(args.system), indent=1) + '\n')
    elif args.cmd == 'run':
        for name in ('hostrt', 'bundle', 'driver', 'partners'):
            setattr(args, name, str(Path(getattr(args, name)).resolve()))
        args.overlay = [str(Path(o).resolve()) for o in (args.overlay or [])]
        args.out = str(Path(args.out).resolve())
        Path(args.out).mkdir(parents=True)
        (Path(args.out) / 'hostrt.txt').write_text(args.hostrt + '\n')
        run(args)
    elif args.cmd == 'summary':
        if args.system:
            old = {r['path'] for r in json.loads((Path(args.out) / 'inventory.json').read_text())['libraries']}
            rows = [r for r in inventory(args.system) if r['path'] in old]
            (Path(args.out) / 'inventory.json').write_text(json.dumps(dict(system_build=system_build(args.system), libraries=rows), indent=1) + '\n')
        summary(args)
    elif args.cmd == 'compare':
        return compare(args)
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
