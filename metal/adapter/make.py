#!/usr/bin/env python3
"""make.py: build the Metal27 adapter's test bundle, and the host replay runtime it is tested against.

  make.py bundle OUT --cache DIR --metalold FILE [--template FILE] [--tar]
      OUT/metal27-adapter-test/   the bundle (copy it to the target as the tarball, never as a folder: symlinks)
      OUT/metal27-adapter-test.tgz (+ .sha256) with --tar
      OUT/work/                   intermediates (the unsigned Metal cut, cache-dylib's report and check, AIR)
  make.py host-runtime OUT --from RT [--laptop-paths] [--pack PACK]
      a host replay runtime for the adapter, derived from a src/cache/shaders replay runtime RT (see README); with
      --pack, the compile path's files (Intel runtime, iCBE wrapper over the repaired iCBE, compat, IGIL filter) are
      those of a gpu-hd4000-metal27 pack tree (metal/pack), as the pack installs them
  make.py installed OUT --cache DIR --metalold FILE
      OUT/root/System/...         the files an installed trial puts on the System volume (patches/golden-gate-metal27):
                                  Metal27 (the bundle's cut, re-exporting the shim by its absolute path), the installed shim, the installed
                                  stand-in at MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler
      OUT/build.json              inputs, toolchain, every file's sha256 and Metal27's UUID
      OUT/work/                   intermediates, as for bundle
  make.py capture OUT
      OUT/root/System/.../MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler   the installed stand-ins' capture
                                  build (every request written with its reply key; the reply cache off)
  make.py standins OUT
      the same for the product build of the installed stand-ins alone (what make.py installed puts in root/)
  make.py inputs --cache DIR [--metalold FILE] [--template FILE]
      only check the inputs against inputs.json
  make.py ivars --psp DIR [--out FILE]
      src/ivars.inc (or FILE) from the Metal binds of every driver in inputs.json driver_abi (names only)
  make.py driver-abi --psp DIR --cache DIR [--out FILE]
      each pinned driver's Metal binds (ivars, superclasses, classes, symbols), the Metal it was built for against the
      cache's Metal cut: refuses on an error (something 27 lacks, an ivar whose size changed), lists the deltas

Inputs (all read-only, each checked against inputs.json before use; nothing Apple's is in this repository):
  --cache DIR       a pinned build's x86_64 dyld cache folder (the Rosetta cryptex of its IPSW, mounted): 27.2.1
                    (26B131) or 27.3 (26C62); the build is picked by the cache's UUID (inputs.json, builds)
  --metalold FILE   OCLP's MetalOld.dylib (13.2.1-25): abi.py reads its descriptor struct encodings and 27's from
                    the Metal cut and writes OUT/work/layouts.inc, the shim's translation table (generated here,
                    never committed: it carries Apple's private type encodings)
  CACHE_DYLIB       another copy of release/host-tools/cache-dylib (default: this checkout's)
  --template FILE   optional: the captured MetalOld type-7 request r2 shipped; without it the bundle gets the
                    template built from the framing in inputs.json (same requests on the wire, see README)
  --psp DIR         optional for bundle and installed: OCLP's PatcherSupportPkg 2.0.5 (mounted); with it the build
                    also runs driver-abi on its cut and keeps the record in OUT/work/driver-abi.json, and the shim
                    gets the descriptor tables of every donor Metal (263.8: OCLP's 12.5 drivers); without it, only
                    MetalOld's (the HD 4000 driver's), and the shim refuses the 12.5 drivers at their first device
Toolchain: Xcode with the macOS 27 SDK (clang, metal, metallib; check.py's otool, dyld_info, llvm-objdump). Every x86_64
binary built here is signed ad hoc. Nothing is run. The Metal27 cut alone needs no developer tools: on-mac makes it
on the user's Mac (Python and codesign).
"""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import runpy
import shutil
import struct
import subprocess
import sys
import tempfile
import uuid as uuid_module

HERE = Path(__file__).resolve().parent
SRC = HERE / 'src'
INPUTS = json.loads((HERE / 'inputs.json').read_text())
REPO = HERE.parents[1]
CACHE_DYLIB = Path(os.environ.get('CACHE_DYLIB') or REPO / 'release' / 'host-tools' / 'cache-dylib')
METAL = '/System/Library/Frameworks/Metal.framework/Versions/A'
MTLCOMPILER = '/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions'
BUNDLE = 'metal27-adapter-test'
CORE_DISPLAY_METALLIB = '/System/Library/Frameworks/CoreDisplay.framework/Versions/A/Resources/default.metallib'
QUARTZ_CORE_METALLIB = '/System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib'
RENDERBOX_ARCHIVE = '/System/Library/PrivateFrameworks/RenderBox.framework/Versions/A/Resources/archive.metallib'
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall']
SIGNED = ['bin/metal-adapter-test', 'bin/q2log.dylib', 'fw/Metal.framework/Versions/A/libHaoMetalShim.dylib',
          'fw/MTLCompiler.framework/Versions/32023/MTLCompiler', 'fw/MTLCompiler.framework/Versions/32024/MTLCompiler']
# files run.sh checks before it runs anything (MANIFEST.sha256), in this order
MANIFEST = ['bin/metal-adapter-test', 'bin/q2log.dylib', 'fw/Metal.framework/Versions/A/libHaoMetalShim.dylib',
            'fw/Metal.framework/Versions/A/Metal', 'fw/MTLCompiler.framework/Versions/32023/MTLCompiler',
            'fw/MTLCompiler.framework/Versions/32024/MTLCompiler', 'lib/downgrade-template.req7',
            'lib/constants-11.metallib', 'lib/constants-27.metallib',
            'lib/kernels-11.metallib', 'lib/kernels-27.metallib', 'lib/render-11.metallib', 'lib/render-27.metallib',
            'lib/stitch-27.metallib', 'lib/linked-27.metallib', 'lib/linkedfn-27.metallib', 'lib/fnptr-27.metallib', 'run.sh']


def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(8 << 20), b''):
            h.update(b)
    return h.hexdigest()


def run(*cmd, **kw):
    print('+', ' '.join(str(c) for c in cmd), file=sys.stderr)
    return subprocess.run([str(c) for c in cmd], check=True, **kw)


def builds():
    """{OS build: {'x86_64_cache', 'metal27'}}: 26B131's pins at the top level of inputs.json (where
    producers/inputs/metal27 reads them), every other build's under 'builds'."""
    return {'26B131': {'x86_64_cache': INPUTS['x86_64_cache'], 'metal27': INPUTS['metal27']}, **INPUTS.get('builds', {})}


BUILDS = builds()


def cache_uuid(cache):
    """The UUID in the main cache file's header (dyld_cache_header.uuid, offset 0x58), or None."""
    try:
        with open(Path(cache) / 'dyld_shared_cache_x86_64', 'rb') as f:
            head = f.read(0x68)
    except OSError:
        return None
    return head[0x58:0x68].hex() if head.startswith(b'dyld_v1') and len(head) == 0x68 else None


def build_of(cache):
    """The pinned build whose x86_64 cache CACHE is (by the UUID in its header); refuses any other."""
    got = cache_uuid(cache)
    for name, b in BUILDS.items():
        if got == b['x86_64_cache']['uuid']:
            return name
    if got is None:
        raise SystemExit(f'input missing: {Path(cache) / "dyld_shared_cache_x86_64"} (an x86_64 dyld cache folder)')
    raise SystemExit(f'{cache}: cache {got} is none of the pinned builds ({", ".join(BUILDS)})')


def metal27_uuids():
    """The UUIDs of every pinned build's Metal cut (the shim accepts any of them: its tables are checked at load)."""
    return [b['metal27']['cut_uuid'] for b in BUILDS.values()]


def check_inputs(cache, template=None, metalold=None):
    """Refuse unless every input is the file inputs.json names. Returns (the cache-dylib directory, the build)."""
    build = build_of(cache)
    want = BUILDS[build]['x86_64_cache']
    for name, digest in want['files'].items():
        p = Path(cache) / name
        if not p.is_file():
            raise SystemExit(f'input missing: {p} ({want["what"]})')
        got = sha(p)
        if got != digest:
            raise SystemExit(f'input {p}: sha256 {got}, expected {digest}')
    cd = INPUTS['cache_dylib']
    for name, digest in cd['files'].items():
        p = CACHE_DYLIB / name
        if not p.is_file():
            raise SystemExit(f'cache-dylib not found at {CACHE_DYLIB}: set CACHE_DYLIB')
        if sha(p) != digest:
            raise SystemExit(f'{p}: not cache-dylib {cd["commit"]} ({cd["revision"]}); sha256 {sha(p)}, expected {digest}')
    if metalold:
        got = sha(metalold)
        if got != INPUTS['metalold']['sha256']:
            raise SystemExit(f'MetalOld {metalold}: sha256 {got}, expected {INPUTS["metalold"]["sha256"]}')
    if template:
        got = sha(template)
        if got != INPUTS['downgrade_template']['captured_sha256']:
            raise SystemExit(f'template {template}: sha256 {got}, expected the captured r2 template')
    return CACHE_DYLIB, build


def template_bytes():
    """The type-7 (AIR downgrade) request template from its framing in inputs.json: MetalOld's 13.2.1 header with
    name "add1" and an 8-byte placeholder module. The stand-in replaces name and module (resplice), so the requests it
    sends are byte-identical to the ones made from the captured template (tests/test_standin.py)."""
    t = INPUTS['downgrade_template']
    return bytes.fromhex(t['framing_hex']) + bytes(t['placeholder_module_size'])


# The shim's name: beside Metal for the test bundle (DYLD_FRAMEWORK_PATH); for the installed build an absolute path
# beside Metal27, in Metal.framework/Versions/A. Every process that loads Metal27 reads and maps that folder, 27's own
# MTLCompilerService profile among them (it reads all of /System and maps /System/Library; it neither reads nor maps
# /usr/lib). The name is short because the cut's header padding (112 bytes) holds the load command (96 bytes for a
# path of at most 71) and codesign's LC_CODE_SIGNATURE (16); libHaoMetalShim.dylib there would be 8 bytes too long.
SHIM_BUNDLE = '@loader_path/libHaoMetalShim.dylib'
SHIM_INSTALLED = METAL + '/libHaoMetal.dylib'


def macho_uuid(path):
    """LC_UUID of a thin 64-bit Mach-O, as dwarfdump --uuid prints it (upper case, dashed)."""
    data = Path(path).read_bytes()
    if data[:4] != b'\xcf\xfa\xed\xfe':
        raise SystemExit(f'{path}: not a thin 64-bit Mach-O')
    ncmds, at = struct.unpack_from('<I', data, 16)[0], 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if cmd == 0x1b:
            return str(uuid_module.UUID(bytes=data[at + 8:at + 24])).upper()
        at += size
    raise SystemExit(f'{path}: no LC_UUID')


def adhoc_sign(path):
    """codesign -f -s - PATH, with the signature's reserved space made macOS 27 codesign's on any macOS
    (src/cache/metallib/lib/adhoc_sign.py), so the bytes do not depend on the Mac. codesign is part of macOS."""
    spec = importlib.util.spec_from_file_location('adhoc_sign', REPO / 'metal/shaders/metallib/lib/adhoc_sign.py')
    tool = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(tool)
    tool.sign(path, lambda cmd: run(*cmd))


def cut_metal(cd, cache, w, dest, shim=SHIM_BUNDLE, check=True, build=None):
    """27's own x86_64 Metal (the pinned BUILD's; default: the cache's), cut from the cache under its own install name,
    + LC_REEXPORT_DYLIB of the shim (SHIM), signed ad hoc, at DEST. Refuses a cut other than the pinned one, a UUID
    other than the pinned one or (CHECK) any check.py error. Python and codesign only, except CHECK (check.py reads the
    result with Xcode's otool, dyld_info and llvm-objdump). Returns its UUID."""
    pins = BUILDS[build or build_of(cache)]['metal27']
    run(sys.executable, '-I', cd / 'cache_dylib.py', 'extract', cache, 'x86_64', f'{METAL}/Metal', w / 'Metal27.cut',
        '--report', w / 'Metal27.report.json')
    report = json.loads((w / 'Metal27.report.json').read_text())
    report['cache']['directory'] = 'cache'      # the --cache input by its role, not where this Mac mounts it
    (w / 'Metal27.report.json').write_text(json.dumps(report, indent=2) + '\n')
    if sha(w / 'Metal27.cut') != pins['cut_sha256']:
        raise SystemExit(f'Metal cut {sha(w / "Metal27.cut")} differs from the pinned cut; cache-dylib changed?')
    run(sys.executable, '-I', SRC / 'add_reexport.py', w / 'Metal27.cut', dest, shim)
    adhoc_sign(dest)
    uuid = macho_uuid(dest)
    print('Metal27 uuid', uuid, file=sys.stderr)
    if uuid != pins['cut_uuid']:
        raise SystemExit(f'Metal27 uuid {uuid}, the pins name {pins["cut_uuid"]}')
    if not check:
        return uuid
    with open(w / 'Metal27.check-full.json', 'w') as f:   # check.py's own record: stays in work/, never an output
        run(sys.executable, '-I', cd / 'check.py', dest, w / 'Metal27.report.json', stdout=f)
    checked = (w / 'Metal27.check-full.json').read_text()
    (w / 'Metal27.check.json').write_text(check_record(checked))
    errors = json.loads(checked)['errors']
    if errors:
        raise SystemExit(f'check.py: {len(errors)} errors in the Metal cut')
    return uuid


def check_record(checked):
    """check.py's record as the row keeps it and a release publishes it: the counts and errors, with the list of
    disassembly lines of Apple's code (decoding_artifacts) replaced by its length."""
    record = json.loads(checked)
    if isinstance(record.get('decoding_artifacts'), list):
        record['decoding_artifacts'] = len(record['decoding_artifacts'])
    return json.dumps(record, indent=2) + '\n'


# The installed shim's weak loads: the Live Text runtime (patches/golden-gate-live-text-shared) attaches to every
# Metal client here, in its initial closure (its interposers need that), as it did through the wrapper's libhelloblur.
WEAK_LOADS = ['/usr/lib/hao-live-text/LiveText.dylib']


def weak_stubs(w):
    """Linker stubs for WEAK_LOADS (empty dylibs under each install name): the shim records only the load command."""
    flags = []
    for i, name in enumerate(WEAK_LOADS):
        stub = w / f'weak-stub-{i}.dylib'
        (w / 'empty.c').write_text('')
        run(*CC, '-dynamiclib', '-install_name', name, w / 'empty.c', '-o', stub)
        flags.append(f'-Wl,-weak_library,{stub}')
    return flags


SHIM_SOURCES = ('shim.c', 'selectors.m', 'fnptr.m')


def layout_donors(metalold, psp=None):
    """[(donor name, Metal)] the descriptor tables are made from: MetalOld (306.3.5, the HD 4000 driver's) always; with
    PSP (checked: check_psp) every donor of inputs.json driver_abi, among them Metal 263.8 for OCLP's 12.5 drivers. A
    shim built without a donor's tables refuses that donor's drivers at their first device."""
    res = [('306.3.5', Path(metalold))]
    if psp:
        res += [(n, Path(psp) / v['path']) for n, v in INPUTS['driver_abi']['donors'].items() if n != '306.3.5']
    return res


def build_shim(metalold, w, dest, installed=False, psp=None):
    """The shim (re-exported by Metal27; does not link Metal), with the descriptor layout tables generated from each
    donor Metal (layout_donors) and the Metal cut (abi.py). It accepts the Metal cut of every pinned build
    (metal27_uuids). INSTALLED: the build every process on the system loads (shim.c), with WEAK_LOADS."""
    if not (w / 'layouts.inc').exists():
        run(sys.executable, '-I', HERE / 'abi.py', 'layouts', w / 'Metal27.cut',
            *(f'{n}={p}' for n, p in layout_donors(metalold, psp)), '--out', w / 'layouts.inc')
    run(*CC, '-dynamiclib', '-install_name', SHIM_INSTALLED if installed else SHIM_BUNDLE, '-compatibility_version', '1.0',
        '-current_version', '1.0', f'-DMETAL27_UUIDS="{",".join(metal27_uuids())}"',
        *(['-DHAO_METAL27_INSTALLED'] if installed else []),
        f'-I{w}', f'-I{SRC}', *(SRC / n for n in SHIM_SOURCES), '-o', dest, '-lobjc', '-framework', 'CoreFoundation',
        *(weak_stubs(w) if installed else []))


def template_inc(path):
    """The C array the installed stand-in carries as its default type-7 template (template_bytes)."""
    t = template_bytes()
    rows = [', '.join(f'0x{x:02x}' for x in t[i:i + 16]) for i in range(0, len(t), 16)]
    Path(path).write_text('// generated by make.py from inputs.json downgrade_template (framing + placeholder)\n'
                          'static const unsigned char kTemplate[] = {\n  ' + ',\n  '.join(rows) + '\n};\n')


STANDIN_SOURCES = ('standin.c', 'replycache.c', 'replycache.h', 'options31001.inc', 'airpass.c', 'native.c', 'fnptr.c', 'frontend27.c')


def standin_source_sha():
    """The stand-in's identity in its reply-cache key: SHA-256 of STANDIN_SOURCES' bytes, in that order (every build
    of them carries the same stamp; replyseed.py keys the seed with it)."""
    h = hashlib.sha256()
    for name in STANDIN_SOURCES:
        h.update((SRC / name).read_bytes())
    return h.hexdigest()


def source_stamp():
    return f'-DHAO_STANDIN_SOURCE_SHA256="{standin_source_sha()}"'


def build_standins(dest_of, w=None, installed=False, capture=False):
    """The MTLCompiler stand-in at the two paths 27's Metal dlopens (DEST_OF(version) -> file). INSTALLED: silent
    unless HAO_STANDIN_LOG=1, with the template built in (template.inc in W). CAPTURE (installed only): the capture
    build (every request written with its key, the reply cache off; see standin.c)."""
    flags = [source_stamp()]
    if installed:
        template_inc(w / 'template.inc')
        flags += ['-DHAO_STANDIN_INSTALLED', f'-DHAO_TEMPLATE_INC="{w / "template.inc"}"']
        if capture:
            flags.append('-DHAO_STANDIN_CAPTURE')
    for v in (32023, 32024):
        run(*CC, '-dynamiclib', '-install_name', f'{MTLCOMPILER}/{v}/MTLCompiler', *flags, SRC / 'standin.c', '-o',
            dest_of(v))


def build_bundle(out, cache, metalold, template=None, tar=False, psp=None):
    out = Path(out).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    cd, build = check_inputs(cache, template, metalold)
    if psp:
        check_psp(psp)
    b, w = out / BUNDLE, out / 'work'
    md = b / 'fw/Metal.framework/Versions/A'
    for d in (w, b / 'bin', b / 'lib', b / 'src', md, *(b / f'fw/MTLCompiler.framework/Versions/{v}' for v in (32023, 32024))):
        d.mkdir(parents=True)

    # 1. 27's own x86_64 Metal + LC_REEXPORT_DYLIB of the shim
    cut_metal(cd, cache, w, md / 'Metal', build=build)
    if psp:
        driver_abi(psp, w / 'Metal27.cut', w / 'driver-abi.json')
    # 2. shim
    build_shim(metalold, w, md / 'libHaoMetalShim.dylib', psp=psp)
    # 3. MTLCompiler stand-in, at the two paths 27's Metal dlopens
    build_standins(lambda v: b / f'fw/MTLCompiler.framework/Versions/{v}/MTLCompiler')
    # 4. test program (links the system Metal path; DYLD_FRAMEWORK_PATH decides which Metal) and the os_log echo
    run(*CC, '-fobjc-arc', '-framework', 'Foundation', '-framework', 'Metal', '-framework', 'IOKit', '-framework', 'CoreImage', SRC / 'test.m',
        '-o', b / 'bin/metal-adapter-test')
    run(*CC, '-dynamiclib', '-install_name', '@loader_path/q2log.dylib', SRC / 'q2log.c', '-o', b / 'bin/q2log.dylib')
    #    host only, never in the bundle: the same program for the r38 replay runtime's MetalOld (host-control.sh)
    (w / 'host').mkdir()
    run(*CC, '-fobjc-arc', '-DHOST_R38_EXPORTS', '-framework', 'Foundation', '-framework', 'Metal', '-framework', 'IOKit', '-framework', 'CoreImage',
        SRC / 'test.m', '-o', w / 'host/metal-adapter-test-r38')
    run('codesign', '-f', '-s', '-', w / 'host/metal-adapter-test-r38')
    # 5. kernels, render shaders and the function-constant cases: 27.2 default target (what 27's own metallibs look
    #    like) and macOS 11 target
    for src in ('kernels', 'render', 'constants'):
        run('xcrun', 'metal', '-c', SRC / f'{src}.metal', '-o', w / f'{src}-27.air')
        run('xcrun', 'metallib', w / f'{src}-27.air', '-o', b / f'lib/{src}-27.metallib')
        run('xcrun', 'metal', '-mmacos-version-min=11.0', '-c', SRC / f'{src}.metal', '-o', w / f'{src}-11.air')
        run('xcrun', 'metallib', w / f'{src}-11.air', '-o', b / f'lib/{src}-11.metallib')
    run('xcrun', 'metal', '-c', SRC / 'stitch.metal', '-o', w / 'stitch-27.air')   # [[stitchable]]: no macOS 11 target
    run('xcrun', 'metallib', w / 'stitch-27.air', '-o', b / 'lib/stitch-27.metallib')
    for src in ('linked', 'linkedfn', 'fnptr'):   # a kernel and, in a library of its own, the function its pipeline
        #                                            links; function pointers (visible functions, tables)
        run('xcrun', 'metal', '-c', SRC / f'{src}.metal', '-o', w / f'{src}-27.air')
        run('xcrun', 'metallib', w / f'{src}-27.air', '-o', b / f'lib/{src}-27.metallib')
    if template:
        shutil.copyfile(template, b / 'lib/downgrade-template.req7')
    else:
        (b / 'lib/downgrade-template.req7').write_bytes(template_bytes())
    # 6. ad hoc sign every x86_64 binary (unsigned x86_64 code hangs in exec on Apple silicon)
    for f in SIGNED:
        run('codesign', '-f', '-s', '-', b / f)
    # 7. framework layout around Metal27, made after signing (with Info.plist reachable, codesign would sign it as a
    #    bundle and seal the host's Resources). Resources and XPCServices point at the running system's own
    #    Metal.framework (resolved on the target at run time); without them 27's Metal finds no MTLCompilerService.
    for l in ('Resources', 'XPCServices'):
        (md / l).symlink_to(f'{METAL}/{l}')
    (b / 'fw/Metal.framework/Versions/Current').symlink_to('A')
    for l in ('Metal', 'Resources', 'XPCServices'):
        (b / f'fw/Metal.framework/{l}').symlink_to(f'Versions/Current/{l}')
    #    the fc-coredisplay case reads the running system's own CoreDisplay metallib (WindowServer's first pipeline)
    (b / 'lib/coredisplay.metallib').symlink_to(CORE_DISPLAY_METALLIB)
    (b / 'lib/quartzcore.metallib').symlink_to(QUARTZ_CORE_METALLIB)   # fc-all: WindowServer's other specializations
    (b / 'lib/renderbox-archive.metallib').symlink_to(RENDERBOX_ARCHIVE)   # binary-archive: RenderBox's own archive
    # 8. runner, README, sources, manifest
    shutil.copyfile(HERE / 'run.sh', b / 'run.sh')
    os.chmod(b / 'run.sh', 0o755)
    shutil.copyfile(HERE / 'README.md', b / 'README.md')
    for p in sorted(SRC.iterdir()):
        if p.is_file() and p.name != 'layouts.inc':
            shutil.copyfile(p, b / 'src' / p.name)
    shutil.copyfile(w / 'layouts.inc', b / 'src' / 'layouts.inc')   # the bundle never leaves this machine and the target
    for p in ('make.py', 'inputs.json', 'abi.py'):
        shutil.copyfile(HERE / p, b / 'src' / p)
    (b / 'MANIFEST.sha256').write_text(''.join(f'{sha(b / f)}  {f}\n' for f in MANIFEST))
    print('built', b, file=sys.stderr)
    if tar:
        t = out / f'{BUNDLE}.tgz'
        run('tar', '--no-mac-metadata', '--no-xattrs', '--uid', '501', '--gid', '20', '--uname', 'hao', '--gname',
            'staff', '-czf', t, '-C', out, BUNDLE, env={**os.environ, 'COPYFILE_DISABLE': '1'})
        (out / f'{BUNDLE}.tgz.sha256').write_text(f'{sha(t)}  {t.name}\n')
        print(sha(t), t, file=sys.stderr)
    return b


# The installed trial (patches/golden-gate-metal27): System paths of the files it adds or replaces, in install order
# (the shim before the Metal that re-exports it, the stand-ins before the Metal that opens them).
INSTALLED = ['System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler',
             'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler',
             SHIM_INSTALLED.lstrip('/'),
             'System/Library/Frameworks/Metal.framework/Versions/A/Metal']


def git_head():
    r = subprocess.run(['git', '-C', str(REPO), 'rev-parse', 'HEAD'], capture_output=True, text=True)
    d = subprocess.run(['git', '-C', str(REPO), 'status', '--porcelain', '--', str(HERE)], capture_output=True, text=True)
    return r.stdout.strip() + ('-dirty' if d.stdout.strip() else '') if r.returncode == 0 else None


def build_installed(out, cache, metalold, psp=None):
    """OUT/root: the System files of the installed build; OUT/build.json. Metal27 is the bundle's cut with the shim
    re-exported by its absolute path (SHIM_INSTALLED; the bundle's says @loader_path), ad hoc signed; the shim (install
    name SHIM_INSTALLED) and the stand-ins are their installed builds (shim.c, standin.c)."""
    out = Path(out).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    cd, build = check_inputs(cache, None, metalold)
    if psp:
        check_psp(psp)
    w, root = out / 'work', out / 'root'
    w.mkdir(parents=True)
    for p in INSTALLED:
        (root / p).parent.mkdir(parents=True, exist_ok=True)
    metal, shim = root / INSTALLED[3], root / INSTALLED[2]
    uuid = cut_metal(cd, cache, w, metal, SHIM_INSTALLED, build=build)
    if psp:
        driver_abi(psp, w / 'Metal27.cut', w / 'driver-abi.json')
    build_shim(metalold, w, shim, installed=True, psp=psp)
    build_standins(lambda v: root / INSTALLED[0 if v == 32023 else 1], w, installed=True)
    for p in INSTALLED[:3]:
        run('codesign', '-f', '-s', '-', root / p)
    sdk = run('xcrun', '--show-sdk-version', capture_output=True, text=True).stdout.strip()
    clang = run('xcrun', 'clang', '--version', capture_output=True, text=True).stdout.splitlines()[0]
    record = {
        'what': f'metal-adapter installed trial: 27\'s ({build}) Metal on the HD 4000 for every process '
                '(patches/golden-gate-metal27)',
        'tool': 'src/metal/adapter/make.py installed', 'commit': git_head(),
        'inputs': {'build': build, 'x86_64_cache_uuid': BUILDS[build]['x86_64_cache']['uuid'],
                   'metal27_cut_sha256': BUILDS[build]['metal27']['cut_sha256'],
                   'metalold_sha256': INPUTS['metalold']['sha256'],
                   'layout_donors': [n for n, _ in layout_donors(metalold, psp)],
                   'cache_dylib': {k: INPUTS['cache_dylib'][k] for k in ('revision', 'commit')}},
        'toolchain': {'sdk': sdk, 'clang': clang},
        'metal27_uuid': uuid,
        'files': {p: sha(root / p) for p in INSTALLED},
    }
    (out / 'build.json').write_text(json.dumps(record, indent=1) + '\n')
    print('installed trial files in', root, file=sys.stderr)
    return record


def build_capture(out, capture=True):
    """OUT/root: the installed stand-ins (32023, 32024), ad hoc signed: the capture build, or (CAPTURE false) the
    product build alone, as make.py installed makes them; OUT/capture.json. Needs no Apple input: only the stand-in's
    sources and the template framing in inputs.json."""
    out = Path(out).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    w, root = out / 'work', out / 'root'
    w.mkdir(parents=True)
    for p in INSTALLED[:2]:
        (root / p).parent.mkdir(parents=True, exist_ok=True)
    build_standins(lambda v: root / INSTALLED[0 if v == 32023 else 1], w, installed=True, capture=capture)
    for p in INSTALLED[:2]:
        run('codesign', '-f', '-s', '-', root / p)
    record = {'what': 'metal-adapter capture stand-ins: every request of every process written with its reply key'
              if capture else 'metal-adapter installed stand-ins (the reply cache on)',
              'tool': 'src/metal/adapter/make.py ' + ('capture' if capture else 'standins'), 'commit': git_head(), 'standin_source': standin_source_sha(),
              'files': {p: sha(root / p) for p in INSTALLED[:2]}}
    (out / 'capture.json').write_text(json.dumps(record, indent=1) + '\n')
    return record


def change_dylib_in_place(p, old, new):
    """Rename one linked dylib in P's load commands where install_name_tool cannot (an image cut from a dyld cache,
    whose dyld info is out of the order it expects: the pack's IGIL filter): the name is rewritten in its own
    command, padded with NULs; NEW must not be longer than OLD."""
    data = bytearray(Path(p).read_bytes())
    magic, _, _, _, ncmds, sizeofcmds = struct.unpack_from('<6I', data)
    if magic != 0xFEEDFACF or len(new) > len(old):
        raise SystemExit(f'{p}: cannot rename {old} in place')
    off, found = 32, 0
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<2I', data, off)
        if cmd in (0xC, 0x80000018, 0x8000001F, 0x80000023, 0x20):
            name_off = struct.unpack_from('<I', data, off + 8)[0]
            name = bytes(data[off + name_off:off + size]).split(b'\0')[0]
            if name == old.encode():
                data[off + name_off:off + size] = new.encode().ljust(size - name_off, b'\0')
                found += 1
        off += size
    if found != 1:
        raise SystemExit(f'{p}: {old} linked {found} times')
    Path(p).write_bytes(data)


def macho(p):
    if p.is_symlink() or not p.is_file():
        return False
    with open(p, 'rb') as f:
        return f.read(4) in (b'\xcf\xfa\xed\xfe', b'\xca\xfe\xba\xbe')


HELPER_31001 = 'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib'
# what a gpu-hd4000-metal27 pack installs on the compile path, at its System path in the pack's tree, and where the host
# runtime keeps it: root/ (opened by System path through the replay interposer) or dl/ (DYLD_LIBRARY_PATH, by leaf name)
PACK_COMPILE_FILES = (
    ('System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split',
     'root/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split'),
    ('System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib', 'dl/iCBE.dylib'),
    ('System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE-real.dylib',
     'dl/iCBE-real.dylib'),
    ('System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib',
     'dl/libhaoMetalCompilerCompat.dylib'),
    ('System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib',
     'dl/libIGIL-Metal.dylib'),
)
COMPILER_FWS = '/System/Library/PrivateFrameworks/'


def pack_tree(pack):
    """A pack.py build output (the folder holding gpu-hd4000-metal27/) or the pack's tree itself."""
    pack = Path(pack).resolve()
    tree = pack / 'gpu-hd4000-metal27' if (pack / 'gpu-hd4000-metal27').is_dir() else pack
    missing = [src for src, _ in PACK_COMPILE_FILES if not (tree / src).is_file()]
    if missing:
        raise SystemExit(f'{tree}: not a gpu-hd4000-metal27 tree, missing {", ".join(missing)}')
    return tree


def host_runtime(out, rt, laptop_paths=False, pack=None):
    """A host replay runtime for the adapter from a src/cache/shaders replay runtime RT (src/cache/shaders/lib/prepare.py):
    RT's OCLP compilers, HD 4000 driver, plugin chain and IGIL runtime, with every link to RT's own Metal (OCLP's
    wrapper + MetalOld) pointed back at /System/.../Metal, so that the process's Metal (the bundle's Metal27 through
    DYLD_FRAMEWORK_PATH) serves them as on the target. --laptop-paths also restores OCLP 31001 libLLVM's relative
    libLLVM_helper load path (target run 1). RT/bin/replay is copied and bin/ip.dylib is built from this checkout's
    replay interposer (metal/shaders/src/interpose.c: it serves root/'s System files; RT's own copy predates that);
    RT/fw/Metal.framework is not copied.

    --pack PACK (a gpu-hd4000-metal27 tree from metal/pack): the compile path's files are the pack's, as installed:
    the Intel runtime (runtime.igil64.split, under root/), argbuf's iCBE wrapper as dl/iCBE.dylib over the repaired
    iCBE as dl/iCBE-real.dylib (the wrapper re-exports it by System path; DYLD_LIBRARY_PATH finds it by leaf name),
    libhaoMetalCompilerCompat.dylib and the IGIL filter (libIGIL-Metal.dylib, its 3802 libLLVM link pointed at fw/'s
    copy as RT's own is). OUT/pack.txt names each file's sha256 and the pack it came from."""
    out, rt = Path(out).resolve(), Path(rt).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    tree = pack_tree(pack) if pack else None
    for top in ('fw/GPUCompiler.framework', 'fw/MTLCompiler.framework', 'dl', 'bundles', 'root', 'bin'):
        shutil.copytree(rt / top, out / top, symlinks=True)
    if tree:
        record = [f'pack {tree}']
        for src, dest in PACK_COMPILE_FILES:
            (out / dest).unlink(missing_ok=True)
            (out / dest).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(tree / src, out / dest)
            record.append(f'{sha(out / dest)}  {dest}  <- {src}')
        (out / 'pack.txt').write_text('\n'.join(record) + '\n')
    # the compilers also open their own files by System path (3802's frontend its precompiled headers, libGPUCompiler
    # libGPUCompilerImplLazy.dylib): root/ holds every System file of the runtime, and the replay interposer maps a
    # /System path to root/'s copy when there is one
    pf = out / 'root/System/Library/PrivateFrameworks'
    pf.mkdir(parents=True, exist_ok=True)
    for fw in ('GPUCompiler.framework', 'MTLCompiler.framework'):
        if not (pf / fw).exists():
            (pf / fw).symlink_to(os.path.relpath(out / 'fw' / fw, pf))
    log = []
    ip = out / 'bin/ip.dylib'
    if ip.exists():
        ip.unlink()
    runpy.run_path(str(HERE / 'replyseed.py'))['interposer'](ip)
    for p in sorted(x for x in out.rglob('*') if macho(x)):
        deps = subprocess.run(['otool', '-L', p], capture_output=True, text=True, check=True).stdout.splitlines()[1:]
        changes = []
        for line in deps:
            dep = line.strip().split(' (')[0]
            if '/Metal.framework/' in dep and not dep.startswith('/System/') or dep.endswith('MetalAdapter.dylib'):
                changes.append((dep, f'{METAL}/Metal'))
            if laptop_paths and dep == '@loader_path/libLLVM_helper.dylib' and '31001' in str(p):
                changes.append((dep, HELPER_31001))
            # a dl/ library linking a compiler framework's file by System path (the pack's IGIL filter: 3802's
            # libLLVM) gets fw/'s copy, as RT's own dl/ files do
            if p.parent == out / 'dl' and dep.startswith(COMPILER_FWS) and (out / 'fw' / dep[len(COMPILER_FWS):]).exists():
                changes.append((dep, '@loader_path/../fw/' + dep[len(COMPILER_FWS):]))
        for old, new in changes:
            if subprocess.run(['install_name_tool', '-change', old, new, p], capture_output=True).returncode:
                change_dylib_in_place(p, old, new)
            log.append(f'{p.relative_to(out)}: {old} -> {new}')
        if changes or p.parent.name == 'bin':
            subprocess.run(['codesign', '-f', '-s', '-', p], check=True, capture_output=True)
    (out / 'relink.log').write_text('\n'.join(log) + '\n')
    print(f'host runtime {out}: {len(log)} links changed', file=sys.stderr)
    return out


# ---- the drivers' Metal ABI (inputs.json driver_abi: OCLP's MTL drivers in PatcherSupportPkg 2.0.5) -----------------
def psp_importers(psp):
    """[(match, label, [files], donor file, donor name)] of inputs.json driver_abi, under the PatcherSupportPkg folder
    PSP."""
    d, psp = INPUTS['driver_abi'], Path(psp)
    return [(x['match'], f'{x["name"]} {x["payload"]}', [psp / x['payload'] / f for f in x['files']],
             psp / d['donors'][x['donor']]['path'], x['donor']) for x in d['importers']]


def check_psp(psp):
    """Refuse unless every importer file and donor Metal of inputs.json driver_abi is in PSP with its pinned sha256."""
    d, psp = INPUTS['driver_abi'], Path(psp)
    want = {psp / v['path']: v['sha256'] for v in d['donors'].values()}
    for x in d['importers']:
        want.update({psp / x['payload'] / f: digest for f, digest in x['files'].items()})
    for p, digest in want.items():
        if not p.is_file():
            raise SystemExit(f'input missing: {p} ({d["what"]})')
        if sha(p) != digest:
            raise SystemExit(f'input {p}: sha256 {sha(p)}, expected {digest}')


# what the shim defines for an importer besides the ivar offsets (src/shim.c)
SHIM_PROVIDES = ('_copyAndNullifyRefsInDescriptor',)


def abi_module():
    return runpy.run_path(str(HERE / 'abi.py'))


def write_ivars(psp, out=SRC / 'ivars.inc'):
    """src/ivars.inc from the Metal binds of every pinned importer (names only: interface facts, committed)."""
    check_psp(psp)
    n = abi_module()['write_ivars']([(m, label, [str(f) for f in files], name)
                                     for m, label, files, _, name in psp_importers(psp)], out)
    print(f'{out}: {n[0]} ivars, {n[1]} superclasses, {len(INPUTS["driver_abi"]["importers"])} importers', file=sys.stderr)
    return n


def driver_abi(psp, cut, out=None):
    """Each pinned importer's Metal binds, in the Metal it was built for against CUT (a pinned build's Metal cut):
    refuses (after writing OUT) on any error, prints the deltas. OUT: the record, as JSON."""
    if sha(cut) not in {b['metal27']['cut_sha256'] for b in BUILDS.values()}:
        raise SystemExit(f'{cut}: not a pinned Metal cut')
    check_psp(psp)
    abi = abi_module()
    record, errors = {'metal27_cut_sha256': sha(cut), 'drivers': {}}, 0
    for _, label, files, donor, _ in psp_importers(psp):
        e, d = abi['drift'](str(donor), str(cut), [str(f) for f in files], SHIM_PROVIDES)
        record['drivers'][label] = {'errors': [list(x) for x in e], 'deltas': [list(x) for x in d]}
        errors += len(e)
        print(f'driver-abi: {label}: {len(e)} errors, {len(d)} deltas', file=sys.stderr)
        for kind, name, text in e:
            print(f'  ERROR {kind} {name}: {text}', file=sys.stderr)
    if out:
        Path(out).write_text(json.dumps(record, indent=1) + '\n')
    if errors:
        raise SystemExit(f'driver-abi: {errors} errors (a driver binds what this Metal does not have)')
    return record


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('bundle')
    b.add_argument('out')
    b.add_argument('--cache', required=True)
    b.add_argument('--metalold', required=True)
    b.add_argument('--template')
    b.add_argument('--tar', action='store_true')
    b.add_argument('--psp')
    h = sub.add_parser('host-runtime')
    h.add_argument('out')
    h.add_argument('--from', dest='rt', required=True)
    h.add_argument('--laptop-paths', action='store_true')
    h.add_argument('--pack')
    n = sub.add_parser('installed')
    n.add_argument('out')
    n.add_argument('--cache', required=True)
    n.add_argument('--metalold', required=True)
    n.add_argument('--psp')
    c = sub.add_parser('capture')
    c.add_argument('out')
    c2 = sub.add_parser('standins')
    c2.add_argument('out')
    i = sub.add_parser('inputs')
    i.add_argument('--cache', required=True)
    i.add_argument('--metalold')
    i.add_argument('--template')
    v = sub.add_parser('ivars')
    v.add_argument('--psp', required=True)
    v.add_argument('--out', default=str(SRC / 'ivars.inc'))
    d = sub.add_parser('driver-abi')
    d.add_argument('--psp', required=True)
    d.add_argument('--cache', required=True)
    d.add_argument('--out')
    a = ap.parse_args(argv)
    if a.cmd == 'bundle':
        build_bundle(a.out, a.cache, a.metalold, a.template, a.tar, a.psp)
    elif a.cmd == 'installed':
        build_installed(a.out, a.cache, a.metalold, a.psp)
    elif a.cmd == 'ivars':
        write_ivars(a.psp, a.out)
    elif a.cmd == 'driver-abi':
        cd, build = check_inputs(a.cache)
        with tempfile.TemporaryDirectory(prefix='metal27-driver-abi-') as t:
            run(sys.executable, '-I', cd / 'cache_dylib.py', 'extract', a.cache, 'x86_64', f'{METAL}/Metal',
                Path(t) / 'Metal27.cut', '--report', Path(t) / 'report.json', stdout=subprocess.DEVNULL)
            driver_abi(a.psp, Path(t) / 'Metal27.cut', a.out)
    elif a.cmd in ('capture', 'standins'):
        print(json.dumps(build_capture(a.out, a.cmd == 'capture'), indent=1))
    elif a.cmd == 'host-runtime':
        host_runtime(a.out, a.rt, a.laptop_paths, a.pack)
    else:
        cd, build = check_inputs(a.cache, a.template, a.metalold)
        print('inputs OK; build', build, '; cache-dylib', cd)


def target(out, rosetta_cache):
    """release/build/build metal27-installed: the installed trial into the empty folder OUT from the 26B131 x86_64 dyld cache
    folder ROSETTA_CACHE and OCLP's MetalOld in the row oclp_hardware (OUT/build.json is the driver's record)."""
    row = runpy.run_path(str(REPO / 'release' / 'build' / 'build'))['row']
    metalold = Path(row('oclp_hardware')) / 'payload/13.2.1-25' / METAL.lstrip('/') / 'MetalOld.dylib'
    Path(out).rmdir()
    build_installed(out, rosetta_cache, metalold)


if __name__ == '__main__':
    main()
