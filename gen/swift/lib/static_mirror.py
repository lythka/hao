"""Build upstream Swift Static Mirror and retain its semantic binary inventory."""
import json
from pathlib import Path
import os
import shutil
import subprocess
import sys

from analysis import digest, UNIT, command, provenance, read_jsonl, write_json

SWIFT_COMMIT = 'caab90f7f930e77ac7e460151754f73cb3a848bc'
SOURCE_PARTS = ('include/', 'lib/Demangling/', 'lib/StaticMirror/', 'lib/Basic/',
                'stdlib/public/RemoteInspection/', 'stdlib/public/SwiftShims/',
                'stdlib/public/runtime/', 'tools/swift-reflection-dump/',
                'tools/libStaticMirror/', 'LICENSE.txt')


PATCHES = ('chained-fixups.patch', 'symbol-resolution.patch', 'context-reader.patch',
           'remote-inventory.patch', 'opaque-recursion.patch', 'llvm21-compat.patch')
LLVM_COMPONENTS = ('Object', 'Support', 'Demangle')   # what static-mirror/ links (static-mirror/CMakeLists.txt)
LLVM_HEADERS = ('*.h', '*.def', '*.inc', '*.modulemap')


def compilers():
    """release/host-tools/llvm-toolchain/compilers.py: the compiler, linker and SDK a producer is given."""
    folder = str(UNIT.parents[1] / 'third_party/llvm-toolchain')
    if folder not in sys.path:
        sys.path.insert(0, folder)
    import compilers
    return compilers


def llvm_headers(llvm, destination):
    """DESTINATION/include: the LLVM headers the tools compiled against (third_party's llvm/include and the build's
    generated Config headers) and lib/cmake/llvm/LLVMConfigVersion.cmake, from the llvm-disasm folder LLVM, for
    the producers that compile against this toolchain (the recorder's workers)."""
    source, build = llvm / 'work/llvm-project-21.1.8.src/llvm', llvm / 'work/build/llvm'
    for top in (source / 'include', build / 'include'):
        for p in sorted(top.rglob('*')):
            if p.is_file() and any(p.match(g) for g in LLVM_HEADERS):
                target = destination / 'include' / p.relative_to(top)
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(p, target)
    version = destination / 'lib/cmake/llvm/LLVMConfigVersion.cmake'
    version.parent.mkdir(parents=True)
    shutil.copyfile(build / 'lib/cmake/llvm/LLVMConfigVersion.cmake', version)


def toolchain(out, source, llvm, patches, jobs=8):
    """Build the Static Mirror tools into the folder OUT from SOURCE (a Swift checkout at SWIFT_COMMIT; the parts
    SOURCE_PARTS name are copied to OUT/swift-SWIFT_COMMIT and PATCHES from the folder PATCHES applied), universal
    (arm64 and x86_64), against the static LLVM 21 libraries of LLVM, a release/build/build llvm-disasm folder (its work/
    holds the LLVM build), with compilers.py's compiler and SDK. The tools load no LLVM when they run. Every path
    under OUT and LLVM is mapped in what the compiler writes, archives carry no dates and the linker writes
    reproducible output, so the tools are the same bytes wherever OUT and LLVM are."""
    out = Path(out).resolve()
    prefix = 'swift-' + SWIFT_COMMIT
    tree = out / prefix
    for part in SOURCE_PARTS:
        if part.endswith('/'):
            shutil.copytree(Path(source) / part, tree / part, symlinks=True)
        else:
            tree.mkdir(parents=True, exist_ok=True)
            shutil.copy2(Path(source) / part, tree / part)
    for name in PATCHES:
        with (Path(patches) / name).open() as patch:
            subprocess.run(['patch', '-p1', '--forward', '--batch'], cwd=tree, stdin=patch, check=True)
    recipe = UNIT / 'static-mirror'
    llvm = Path(llvm).resolve()
    tools = compilers()
    env = dict(os.environ, ZERO_AR_DATE='1', MACOSX_DEPLOYMENT_TARGET='13.0')
    flags = ' '.join(['-ffile-prefix-map=%s=/swift-toolchain -ffile-prefix-map=%s=/llvm-build' % (out, llvm / 'work'),
                      *tools.portable_flags()])
    configure = ['cmake', '-S', str(recipe), '-B', str(out / 'build'),
                 '-G', 'Unix Makefiles', '-DSWIFT_SOURCE=' + str(tree),
                 '-DLLVM_DIR=' + str(llvm / 'work/build/llvm/lib/cmake/llvm'),
                 '-DLLVM_COMPONENTS=' + ';'.join(LLVM_COMPONENTS),
                 '-DCMAKE_OSX_ARCHITECTURES=arm64;x86_64', '-DCMAKE_OSX_DEPLOYMENT_TARGET=13.0',
                 *tools.cmake_options(),
                 '-DCMAKE_C_FLAGS=' + flags, '-DCMAKE_CXX_FLAGS=' + flags,
                 '-DCMAKE_SKIP_BUILD_RPATH=ON',
                 '-DCMAKE_EXE_LINKER_FLAGS=-Wl,-reproducible',
                 '-DCMAKE_SHARED_LINKER_FLAGS=-Wl,-reproducible']
    subprocess.run(configure, env=env, check=True, stdout=subprocess.DEVNULL)
    subprocess.run(['cmake', '--build', str(out / 'build'), '-j', str(jobs)], env=env, check=True,
                   stdout=subprocess.DEVNULL)
    for name in ('swift-static-scan', 'swift-reflection-dump', 'swift-type-graph-json',
                 'swift-type-resolve', 'libSwiftStaticMirror.dylib', 'libSwiftMemoryView.dylib'):
        # the linker's ad-hoc signature (arm64) names the build folder; x86_64 has none
        command(['codesign', '--remove-signature', str(out / 'build' / name)])
        command(['codesign', '--force', '-s', '-', '--timestamp=none', str(out / 'build' / name)])
    llvm_headers(llvm, out / 'llvm')
    hidden = (str(out), str(llvm))
    return [str(c).replace(hidden[0], 'OUT').replace(hidden[1], 'LLVM') for c in configure]


def summary(data):
    properties = [p for f in data['fields'] for p in f['properties']]
    return dict(field_descriptors=len(data['fields']), properties=len(properties),
                unresolved_properties=sum(p['state'] == 'unresolved' for p in properties),
                associated_type_descriptors=len(data['associated_types']),
                associated_types=sum(len(a['aliases']) for a in data['associated_types']),
                conformances=len(data['conformances']), errors=len(data['errors']),
                scope='Upstream reflection-section inventory, not instantiated metadata. '
                      'Upstream may omit undecodable records; full static coverage is OPEN.')


def scan(args):
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    tc = args.toolchain.resolve()
    binaries = [p.resolve() for p in args.binary]
    executable = tc / 'build/swift-static-scan'
    command([str(executable), args.arch, *map(str, binaries)], out / 'types.json')
    # Keep the upstream diagnostic view too, including invalid type references.
    command([str(tc / 'build/swift-reflection-dump'), '--arch', args.arch,
             *map(str, binaries)], out / 'reflection.txt')
    data = json.loads((out / 'types.json').read_text())
    result = summary(data)
    write_json(out / 'summary.json', result)
    write_json(out / 'build.json', provenance(
        [*binaries, tc / 'build.json', executable, tc / 'build/swift-reflection-dump',
         Path(__file__), UNIT / 'lib/analysis.py'], architecture=args.arch,
        binary_inputs=[dict(kind='binary-input', architecture=args.arch, sha256=digest(p)) for p in binaries]))
    print(json.dumps(result, indent=2))


def apply_resolutions(data, resolved):
    changed = 0
    def update(row):
        nonlocal changed
        result = resolved.get(row.get('mangled'), {})
        # Preserve failed and unchanged expressions, including their diagnostics.
        if 'mangled' in result and result['mangled'] != row['mangled']:
            row['unresolved_mangled'] = row['mangled']
            row['unresolved_type'] = row['type']
            row['mangled'], row['type'] = result['mangled'], result['display']
            changed += 1
    for field in data['fields']:
        for prop in field['properties']:
            update(prop)
    for assoc in data['associated_types']:
        for alias in assoc['aliases']:
            update(alias)
    result = dict(requested=len(resolved), changed_expressions=changed,
                  decoded=sum('mangled' in r for r in resolved.values()),
                  errors=sum('error' in r for r in resolved.values()),
                  scope='Upstream type resolution against supplied target data. '
                        'Unresolved opaque types remain in the inventory; no target code is executed.')
    return result


def resolve(args):
    from generation_graph import sources
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    semantic = args.semantic.resolve()
    data = json.loads((semantic / 'types.json').read_text())
    names = sorted({r['name'] for r in sources(data) if r['name']})
    executable = args.toolchain.resolve() / 'build/swift-type-resolve'
    binaries = [p.resolve() for p in args.binary]
    command([str(executable), args.arch, *map(str, binaries)], out / 'resolutions.jsonl',
            stdin=''.join(json.dumps(n)+'\n' for n in names))
    resolved = {r['input']: r for r in read_jsonl(out / 'resolutions.jsonl')}
    result = apply_resolutions(data, resolved)
    write_json(out / 'types.json', data)
    write_json(out / 'summary.json', result)
    write_json(out / 'build.json', provenance(
        [semantic / 'types.json', semantic / 'build.json', executable,
         args.toolchain.resolve() / 'build.json', Path(__file__),
         UNIT / 'static-mirror/type-resolve.cpp', UNIT / 'static-mirror/resolve-type.h',
         *binaries], architecture=args.arch,
        binary_inputs=json.loads((semantic/'build.json').read_text()).get('binary_inputs', [])))
    print(json.dumps(result, indent=2))


def opaque_inputs(trees):
    from generation_graph import walk
    opaque = {}
    for row in trees:
        for node in walk(row.get('tree', {})):
            children = node.get('children', [])
            if node.get('kind') != 'Type' or not children or children[0].get('kind') != 'OpaqueType':
                continue
            expression = children[0]
            if 'descriptor_symbol' not in expression or 'mangled' not in node:
                continue
            parts = expression['children']
            arguments = [a.get('mangled') for level in parts[2]['children'] for a in level['children']]
            opaque[node['mangled']] = dict(name=node['mangled'], symbol=expression['descriptor_symbol'],
                                          ordinal=parts[1]['index'], arguments=arguments)
    return list(opaque.values())


def resolve_cache(args):
    from generation_graph import sources
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    semantic = args.semantic.resolve()
    data = json.loads((semantic / 'types.json').read_text())
    names = sorted({r['name'] for r in sources(data) if r['name']})
    requests = out / 'requests.jsonl'
    requests.write_text(''.join(json.dumps(n)+'\n' for n in names))
    trees = out / 'input-type-trees.jsonl'
    command([str(args.toolchain.resolve() / 'build/swift-type-graph-json')], trees,
            stdin=requests.read_text())
    opaque = opaque_inputs(read_jsonl(trees))
    opaque_path = out / 'opaque-inputs.json'
    write_json(opaque_path, opaque)
    # Share the existing cache reader through its public entry point. This unit
    # neither imports a second unit's internals nor duplicates its format parser.
    producer = UNIT.parent / 'shared-cache/make'
    command([sys.executable, '-I', str(producer), 'swift-cache-resolve',
             str(args.cache.resolve()), str(requests), str(args.toolchain.resolve()),
             str(out / 'cache-view'), '--binary', str(args.binary.resolve()),
             '--opaque-requests', str(opaque_path)], out / 'cache-view.log')
    rows = out / 'cache-view/resolutions.jsonl'
    resolved = {r['input']: r for r in read_jsonl(rows)}
    result = apply_resolutions(data, resolved)
    write_json(out / 'types.json', data)
    write_json(out / 'summary.json', result)
    write_json(out / 'build.json', provenance(
        [semantic / 'types.json', semantic / 'build.json', out / 'cache-view/build.json',
         requests, rows, trees, opaque_path, args.toolchain.resolve() / 'build/swift-type-graph-json',
         Path(__file__), producer], operation='target-cache-type-resolution',
        binary_inputs=json.loads((semantic/'build.json').read_text()).get('binary_inputs', [])))
    print(json.dumps(result, indent=2))


def add_commands(commands):
    sc = commands.add_parser('semantic', help='decode reflection types, conformances and associated types')
    sc.add_argument('toolchain', type=Path)
    sc.add_argument('output', type=Path)
    sc.add_argument('binary', nargs='+', type=Path)
    sc.add_argument('--arch', required=True)
    sc.set_defaults(run=scan)
    rs = commands.add_parser('resolve', help='resolve opaque expressions against supplied dependency binaries')
    for name in ('semantic', 'toolchain', 'output'):
        rs.add_argument(name, type=Path)
    rs.add_argument('binary', nargs='+', type=Path)
    rs.add_argument('--arch', required=True)
    rs.set_defaults(run=resolve)
    rc = commands.add_parser('resolve-cache', help='resolve opaque types using the target shared-cache reader')
    for name in ('semantic', 'toolchain', 'cache', 'output'):
        rc.add_argument(name, type=Path)
    rc.add_argument('--binary', required=True, type=Path, help='binary that defines the linked dependency scope')
    rc.set_defaults(run=resolve_cache)
