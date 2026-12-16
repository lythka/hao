#!/usr/bin/env python3
"""native.py: the files the stand-in's native route and OCLP's 12.5 drivers need on metal27 (src/native.c).

  native.py build OUT --cache DIR
      OUT/root/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{32023,32024}/Libraries/MTLCompilerOS.dylib
                  macOS 27's own MTLCompiler of each version, cut from the build's own x86_64 dyld cache with its install
                  name set to that path (the stand-in occupies Versions/3202x/MTLCompiler), checked, signed ad hoc
      OUT/root/System/Library/Extensions/<driver>.bundle/Contents/MacOS/impostor.dylib
                  for each of OCLP's 12.5 MTL drivers (IMPOSTORS): a dylib under the driver's impostor install name that
                  only re-exports IOKit, in place of OCLP's (which also swizzles the descriptor getters and
                  supportsFamily: the shim already translates, and checks process names); the drivers bind only IOKit
                  functions from it
      OUT/build.json  inputs (the build, its cache UUID), toolchain, every file's sha256
      OUT/work/       cache-dylib's reports and check.py's records

--cache is a pinned build's x86_64 dyld cache folder (make.py inputs.json, by the cache's UUID), checked as make.py
checks it. Every x86_64 binary is signed ad hoc (codesign -s -). Nothing is run.
"""
import argparse
import json
from pathlib import Path
import runpy
import subprocess
import sys

HERE = Path(__file__).resolve().parent
MAKE = runpy.run_path(str(HERE / 'make.py'))
MTLCOMPILER = '/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions'
NATIVE = MTLCOMPILER + '/{v}/Libraries/MTLCompilerOS.dylib'     # src/native.c NATIVE_PATH
VERSIONS = (32023, 32024)
IMPOSTORS = ('AppleIntelSKLGraphicsMTLDriver', 'AppleIntelBDWGraphicsMTLDriver', 'AMDMTLBronzeDriver',
             'AMDRadeonX5000MTLDriver', 'AMDRadeonX6000MTLDriver')
IMPOSTOR = '/System/Library/Extensions/{d}.bundle/Contents/MacOS/impostor.dylib'
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=12.0', '-O1', '-Wall']


def cut_compiler(cd, cache, w, v, dest):
    """27's own MTLCompiler of version V, cut under the install name NATIVE, check.py clean, ad hoc signed."""
    run, sha = MAKE['run'], MAKE['sha']
    run(sys.executable, '-I', cd / 'cache_dylib.py', 'extract', cache, 'x86_64', f'{MTLCOMPILER}/{v}/MTLCompiler', dest,
        '--install-name', NATIVE.format(v=v), '--report', w / f'MTLCompiler{v}.report.json', stdout=subprocess.DEVNULL)
    report = json.loads((w / f'MTLCompiler{v}.report.json').read_text())
    report['cache']['directory'] = 'cache'
    (w / f'MTLCompiler{v}.report.json').write_text(json.dumps(report, indent=2) + '\n')
    with open(w / f'MTLCompiler{v}.check-full.json', 'w') as f:
        run(sys.executable, '-I', cd / 'check.py', dest, w / f'MTLCompiler{v}.report.json', stdout=f)
    checked = (w / f'MTLCompiler{v}.check-full.json').read_text()
    (w / f'MTLCompiler{v}.check.json').write_text(MAKE['check_record'](checked))
    errors = json.loads(checked)['errors']
    if errors:
        raise SystemExit(f'check.py: {len(errors)} errors in the MTLCompiler {v} cut')
    unsigned = sha(dest)
    run('codesign', '-f', '-s', '-', dest)
    return unsigned


def impostor(w, driver, dest):
    """A dylib under DRIVER's impostor install name whose only content is IOKit, re-exported."""
    src = w / 'impostor.c'
    src.write_text('// re-exports IOKit under an OCLP 12.5 MTL driver\'s impostor install name (metal/adapter native.py)\n'
                   'int hao_impostor_reexport_only;\n')
    MAKE['run'](*CC, '-dynamiclib', '-install_name', IMPOSTOR.format(d=driver), '-Wl,-reexport_framework,IOKit', src,
                '-o', dest)
    MAKE['run']('codesign', '-f', '-s', '-', dest)


def build(out, cache):
    out = Path(out).resolve()
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    cd, bld = MAKE['check_inputs'](cache)
    w, root = out / 'work', out / 'root'
    w.mkdir(parents=True)
    files, cuts = {}, {}
    for v in VERSIONS:
        rel = NATIVE.format(v=v).lstrip('/')
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        cuts[rel] = cut_compiler(cd, cache, w, v, root / rel)
    for d in IMPOSTORS:
        rel = IMPOSTOR.format(d=d).lstrip('/')
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        impostor(w, d, root / rel)
    for p in sorted(x for x in root.rglob('*') if x.is_file()):
        files[str(p.relative_to(root))] = MAKE['sha'](p)
    sdk = MAKE['run']('xcrun', '--show-sdk-version', capture_output=True, text=True).stdout.strip()
    record = {
        'what': f"metal-adapter native route: 27's own MTLCompiler ({bld}) at a path of its own, and the IOKit "
                "re-export for OCLP's 12.5 MTL drivers' impostor.dylib",
        'tool': 'metal/adapter/native.py build', 'commit': MAKE['git_head'](),
        'inputs': {'build': bld, 'x86_64_cache_uuid': MAKE['BUILDS'][bld]['x86_64_cache']['uuid'],
                   'cache_dylib': {k: MAKE['INPUTS']['cache_dylib'][k] for k in ('revision', 'commit')}},
        'toolchain': {'sdk': sdk},
        'cut_sha256_unsigned': cuts,
        'files': files,
    }
    (out / 'build.json').write_text(json.dumps(record, indent=1) + '\n')
    print(f'native route files for {bld} in {root}', file=sys.stderr)
    return record


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('build')
    b.add_argument('out')
    b.add_argument('--cache', required=True)
    a = ap.parse_args(argv)
    print(json.dumps(build(a.out, a.cache)['files'], indent=1))


if __name__ == '__main__':
    main()
