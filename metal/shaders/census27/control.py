#!/usr/bin/env python3
"""control.py: a host replay runtime of the shipping HD 4000 Metal stack, the peer the census compares metal27 against.

  control.py runtime OUT --store STORE --ip IP --q2log Q2LOG [--repo REPO]

The shipping stack is OCLP's wrapper in front of Ventura's MetalOld (306.3.5) with OCLP's legacy compilers and HD 4000
driver, and hao's recipes on top, each file the one its release row pins for the Golden Gate image (row file
release/inputs/golden/26B131/ROW when there is one, else release/inputs/ROW.json's 25G342 pin, the donor that image
is made with):

  oclp-metal-3802, oclp-intel-hd4000   row oclp_hardware: wrapper Metal, MetalOld.dylib, MTLCompiler and GPUCompiler
                                       31001/3802, the HD 4000 MTL and GL driver bundles, AppleIntelGraphicsShared
                                       (each file from the PatcherSupportPkg folder OCLP's install map names)
  golden-gate-metal-libraries          row metal_quad_runtime_golden_gate: runtime.igil64.split, the repaired iCBE.dylib
                                       (its repaired metallibs are census inputs: census27.py run --overlay)
  metal-compiler-compat                row metal_compiler_compat: libhaoMetalCompilerCompat.dylib
  metalold-selectors                   row metalold_selectors: libmetalold-selectors.dylib, weak load in the driver
  golden-gate-metal-framebuffer        row metal_framebuffer: libmetal-framebuffer.dylib, weak load in the driver
  golden-gate-metal-argbuf             row metal_argbuf: iCBE.dylib (the wrapper), iCBE-real.dylib, libargbuf.dylib, weak
                                       load in the driver

The driver gets its three weak load commands in the recipes' order (macho.add-dylib: appended in the header padding,
timestamp 2, versions 0) and an ad hoc signature, as the image's. Not taken: golden-gate-hello's edits of the wrapper
(Setup's hello path, no compile), the 31001 libLLVM helper-path edit of metal-compiler-compat (the replay relinks every
compiler path), OCLP's sandbox profile and compiler service (no XPC on the host: below).

Harness facilities, the same as the metal27 host runtime's where both have one: the replay's fake IOAccelerator (IP,
the interposer `make.py host-runtime` builds), q2log, the census driver. Different entry point: on the target MetalOld
sends its compiles to MTLCompilerService (XPC), which loads compat at start and opens 3802's MTLCompiler; here MetalOld
compiles in process (metal/shaders/lib/prepare.py's one-byte patch of its internal-build check, the profile's
metalold_patch) through the census driver's exported MTLCodeGenService* entry points (driver.m CENSUS_CONTROL_EXPORTS)
to the same 3802 MTLCompiler, with compat inserted into the process (its dlsym interposition is process-wide in both).
The weak-loaded libraries are found by leaf name through DYLD_LIBRARY_PATH (dl/), as the metal27 runtime's are.

OUT/control.json names every row, pin and file (sha256)."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path.insert(0, str(REPO / 'metal/shaders/lib'))
DONOR = '25G342'
GOLDEN = '26B131'
MTL = 'System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle'
GL = 'System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle'
SHARED = 'System/Library/Extensions/AppleIntelGraphicsShared.bundle'
DRIVER = f'{MTL}/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver'
# OCLP files the compile path reads, by System path (prefix: a folder)
OCLP_FILES = ['System/Library/Frameworks/Metal.framework/Versions/A/Metal',
              'System/Library/Frameworks/Metal.framework/Versions/A/MetalOld.dylib',
              'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/',
              'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/',
              'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/',
              'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/',
              f'{MTL}/', f'{GL}/', f'{SHARED}/']
# the recipes' weak loads of the driver, in their order (metalold-selectors, golden-gate-metal-framebuffer,
# golden-gate-metal-argbuf)
WEAK = ['/usr/lib/libmetalold-selectors.dylib', '/usr/lib/libmetal-framebuffer.dylib',
        f'/{MTL}/Contents/MacOS/libargbuf.dylib']
RECIPES = ['oclp-metal-3802', 'oclp-intel-hd4000', 'golden-gate-metal-libraries', 'metal-compiler-compat',
           'metalold-selectors', 'golden-gate-metal-framebuffer', 'golden-gate-metal-argbuf']


def sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def pin(repo, row):
    """(sha256, store-relative path) of ROW for the Golden Gate image: its golden row file, else the donor's pin."""
    golden = repo / 'release/inputs/golden' / GOLDEN / row
    if golden.exists():
        lines = [l.split() for l in golden.read_text().splitlines() if l.strip() and not l.startswith('#')]
        digest, path = lines[0][:2]
    else:
        p = json.loads((repo / 'release/inputs' / f'{row}.json').read_text())['pins'][DONOR]
        digest, path = p['sha256'], p['path']
    if not path.startswith('store/'):
        raise SystemExit(f'{row}: pin {path} is not in the store')
    return digest, path[len('store/'):]


def add_weak_dylib(data, path):
    """macho.add-dylib (weak, timestamp 2, versions 0) of a thin x86_64 image: the command after the last one, in the
    header padding; the old signature stays for codesign to replace."""
    magic, cpu, _, _, ncmds, sizeofcmds = struct.unpack_from('<IiiIII', data, 0)
    if magic != 0xFEEDFACF or cpu != 0x01000007:
        raise SystemExit('the driver is not a thin x86_64 Mach-O')
    at, first = 32, None
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if cmd == 0x19:
            for i in range(struct.unpack_from('<I', data, at + 64)[0]):
                off, = struct.unpack_from('<I', data, at + 72 + i * 80 + 48)
                if off and (first is None or off < first):
                    first = off
        if cmd in (0xC, 0x80000018) and data[at + 24:at + size].split(b'\0')[0] == path.encode():
            raise SystemExit(f'{path} is already loaded')
        at += size
    size = (24 + len(path) + 1 + 7) & ~7
    if at + size > first or any(data[at:at + size]):
        raise SystemExit('no zero header padding for the load command')
    data = bytearray(data)
    data[at:at + size] = struct.pack('<6I', 0x80000018, size, 24, 2, 0, 0) + path.encode() + b'\0' * (size - 24 - len(path))
    struct.pack_into('<II', data, 16, ncmds + 1, sizeofcmds + size)
    return bytes(data)


def copy_tree(src, dst):
    if src.is_dir():
        shutil.copytree(src, dst, symlinks=True, dirs_exist_ok=True)
    else:
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, dst)


def runtime(args):
    repo, store, out = Path(args.repo).resolve(), Path(args.store).resolve(), Path(args.out).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    record = dict(stack='shipping HD 4000: OCLP wrapper + MetalOld 306.3.5, OCLP compilers and driver, hao recipes',
                  image=f'Golden Gate {GOLDEN} (donor {DONOR})', recipes=RECIPES, rows={}, files={})
    rows = {r: pin(repo, r) for r in ('oclp_hardware', 'metal_quad_runtime_golden_gate', 'metal_compiler_compat',
                                      'metalold_selectors', 'metal_framebuffer', 'metal_argbuf')}
    record['rows'] = {r: dict(sha256=d, path=p) for r, (d, p) in rows.items()}
    oclp = store / rows['oclp_hardware'][1]
    entries = json.loads((oclp / 'install-map.json').read_text())['entries']
    root = out / 'sysroot'
    # 1. OCLP's files, each from the PatcherSupportPkg folder the install map names (later entries win, as installed)
    for e in entries:
        dest = e['destination'].lstrip('/')
        for want in OCLP_FILES:
            if dest == want.rstrip('/') or (want.endswith('/') and (dest + '/').startswith(want)) or \
                    (want.startswith(dest + '/')):
                src = oclp / 'payload' / e['support_package_relative_path']
                if want.startswith(dest + '/') and dest + '/' != want:   # a framework merged whole: take the part
                    src, dest_part = src / want[len(dest) + 1:].rstrip('/'), want.rstrip('/')
                else:
                    dest_part = dest
                if src.exists():
                    copy_tree(src, root / dest_part)
    for want in OCLP_FILES:
        if not (root / want.rstrip('/')).exists():
            raise SystemExit(f'oclp_hardware lacks {want}')
    # 2. golden-gate-metal-libraries: the Intel runtime and the repaired iCBE
    quad = store / rows['metal_quad_runtime_golden_gate'][1]
    for rel in (f'{SHARED}/Contents/Resources/runtime.igil64.split', f'{GL}/Contents/MacOS/iCBE.dylib'):
        copy_tree(quad / rel, root / rel)
    # 3. metal-compiler-compat
    compat = store / rows['metal_compiler_compat'][1] / 'replace'
    rel = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib'
    copy_tree(compat / rel, root / rel)
    # 4. metalold-selectors, framebuffer, argbuf
    copy_tree(store / rows['metalold_selectors'][1] / 'libmetalold-selectors.dylib', root / 'usr/lib/libmetalold-selectors.dylib')
    copy_tree(store / rows['metal_framebuffer'][1] / 'libmetal-framebuffer.dylib', root / 'usr/lib/libmetal-framebuffer.dylib')
    argbuf = store / rows['metal_argbuf'][1]
    copy_tree(argbuf / 'libargbuf.dylib', root / f'{MTL}/Contents/MacOS/libargbuf.dylib')
    copy_tree(argbuf / 'iCBE.dylib', root / f'{GL}/Contents/MacOS/iCBE.dylib')
    copy_tree(argbuf / 'iCBE-real.dylib', root / f'{GL}/Contents/MacOS/iCBE-real.dylib')
    # 5. the driver's weak loads, then an ad hoc signature
    drv = root / DRIVER
    record['driver_oclp'] = sha(drv)
    data = drv.read_bytes()
    for p in WEAK:
        data = add_weak_dylib(data, p)
    drv.chmod(0o755)
    drv.write_bytes(data)
    subprocess.run(['codesign', '-f', '-s', '-', '-i', 'AppleIntelHD4000GraphicsMTLDriver', drv], check=True, capture_output=True)
    record['driver_installed'] = sha(drv)
    for p in sorted(root.rglob('*')):
        if p.is_file() and not p.is_symlink():
            record['files'][str(p.relative_to(root))] = sha(p)
    # 6. the replay runtime from that root (profile ivybridge: MetalOld's in-process compile patch, relinks, signatures)
    import prepare
    rt = out / 'runtime'
    with open(out / 'prepare.log', 'w') as log:
        prepare.prepare([str(root)], str(rt), str(repo / 'metal/shaders/profiles/ivybridge.json'), log=log)
    dl = rt / 'dl'
    for rel in (f'{GL}/Contents/MacOS/iCBE-real.dylib', f'{MTL}/Contents/MacOS/libargbuf.dylib', 'usr/lib/libmetalold-selectors.dylib',
                'usr/lib/libmetal-framebuffer.dylib',
                'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib'):
        shutil.copyfile(root / rel, dl / Path(rel).name)
        (dl / Path(rel).name).chmod(0o755)
    # the compilers open their own files by System path (3802's precompiled headers): root/ serves them
    pf = rt / 'root/System/Library/PrivateFrameworks'
    pf.mkdir(parents=True, exist_ok=True)
    for fw in ('GPUCompiler.framework', 'MTLCompiler.framework'):
        (pf / fw).symlink_to(os.path.relpath(rt / 'fw' / fw, pf))
    (rt / 'bin').mkdir()
    shutil.copyfile(args.ip, rt / 'bin/ip.dylib')
    shutil.copyfile(args.q2log, rt / 'bin/q2log.dylib')
    for b in ('ip.dylib', 'q2log.dylib'):
        subprocess.run(['codesign', '-f', '-s', '-', rt / 'bin' / b], check=True, capture_output=True)
    record['harness'] = {'bin/ip.dylib': sha(rt / 'bin/ip.dylib'), 'bin/q2log.dylib': sha(rt / 'bin/q2log.dylib')}
    record['runtime'] = {str(p.relative_to(rt)): sha(p) for p in sorted(rt.rglob('*')) if p.is_file() and not p.is_symlink()}
    (out / 'control.json').write_text(json.dumps(record, indent=1) + '\n')
    print(f'control runtime {rt}: driver {record["driver_oclp"][:12]} -> {record["driver_installed"][:12]}')
    return rt


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    a = sub.add_parser('runtime'); a.add_argument('out'); a.add_argument('--store', required=True)
    a.add_argument('--ip', required=True, help="the metal27 host runtime's bin/ip.dylib (the same fake device)")
    a.add_argument('--q2log', required=True, help="the metal27 bundle's bin/q2log.dylib")
    a.add_argument('--repo', default=str(REPO))
    args = ap.parse_args(argv)
    runtime(args)
    return 0


if __name__ == '__main__':
    sys.exit(main())
