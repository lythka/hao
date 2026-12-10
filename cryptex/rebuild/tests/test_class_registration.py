"""Hao-added class records are registered with Objective-C before a metadata hit returns them (the metadata contract,
section 4.3; tools/swift-class-registration.h, the code the cache runtime's hao_metadata_lookup runs).

tests/swift-class-registration.c against the real Swift and Objective-C runtimes, with records for keys Swift has not
built (KeyPath<UUID, Int> and its generic superclass PartialKeyPath<UUID>). Builds:
- the header alone, arm64 native and x86_64 under Rosetta;
- x86_64 linked to the compiled witness runtime (every lookup through hao_metadata_lookup: exact and normalized hits);
- x86_64 where Swift's own getLibPrespecializedMetadata jumps to hao_metadata_lookup (its offset read from this Mac's
  Rosetta cache symbols), so every request is a real Swift allocating owner: a registered record becomes canonical;
  a refused one is never returned and Swift's ordinary construction is canonical.
Modes: order, normalized, hold (registration held: nothing returned), concurrent (owners of the superclass and the
subclass), fail-super, fail-sub, mismatch (a non-null other result), reentry (a nested lookup on the registering
thread is refused, not waited for), unloaded-super (a superclass neither listed nor in a loaded image). Mutants of
the header each fail a mode.

With SWIFT_CLASS_CATALOG (a catalog whose images are this Mac's x86_64 builds), tests/swift-class-lifecycle.c serves
the catalog's own class records of LIFECYCLE_IMAGES the same way and makes, uses and destroys real objects of them
(swift-class-lifecycle.swift) with the field offset globals the registration sets: they must survive it, and
without those writes a record whose completion would have set one must not."""
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
FIXTURE = ROOT / 'tests/swift-class-registration.c'
HEADER = 'swift-class-registration.h'
MODES = ('order', 'hold', 'concurrent', 'fail-super', 'fail-sub', 'mismatch', 'reentry', 'unloaded-super', 'globals')
RUNTIME_MODES = MODES + ('normalized',)
ROSETTA_CACHE = Path('/System/Volumes/Preboot/Cryptexes/Rosetta/System/Library/dyld/dyld_shared_cache_x86_64')
RUNTIME_FLAGS = ['-mmacosx-version-min=27.0', '-O2', '-Wall', '-Wextra', '-Werror', '-ffreestanding',
                 '-fno-stack-protector', '-fno-asynchronous-unwind-tables', '-fvisibility=hidden']
MUTANTS = {
    'registration removed': ('    if (index == r->count) return value;',
                             '    if (index == r->count || 1) return value;'),
    'waiters do not wait': ('        hao_class_wait(r);                              // another thread is registering it',
                            '        return 1;'),
    'superclass not first': ('        if (super < r->count) ok = hao_class_register_index(r, super, depth + 1);',
                             '        if (super < r->count) ok = 1;'),
    'failure ignored': ('    if (ok) ok = r->register_class(metadata, r->image_info) == (const void *)metadata;',
                        '    if (ok) { r->register_class(metadata, r->image_info); ok = 1; }'),
    'superclass not checked': ('        else ok = r->containing && r->containing((const void *)metadata[1]) != 0;',
                               '        else ok = 1;'),
    'field offset globals not written': (
        '            if (__atomic_load_n(global, __ATOMIC_RELAXED) != value) __atomic_store_n(global, value, __ATOMIC_RELAXED);',
        '            (void)global; (void)value;'),
    'reentry waits on itself': ('            return 0;                                   // this thread is registering it: reentry, never wait on itself',
                                '            { hao_class_wait(r); continue; }'),
}


LIFECYCLE_FIXTURE = ROOT / 'tests/swift-class-lifecycle.c'
LIFECYCLE_WORKLOAD = ROOT / 'tests/swift-class-lifecycle.swift'
LIFECYCLE_IMAGES = ('/usr/lib/swift/libswift_StringProcessing.dylib',)


def lifecycle_records(catalog, family):
    """(served, refused, writes): the catalog's class records of LIFECYCLE_IMAGES with their owned closure, split by
    the producer's admission (swift_class.field_offset_writes against FAMILY, this Mac's x86_64 cache), and per served
    class record the field offset globals its registration sets, as image references {id: [(ref, offset)]}."""
    sys.path.insert(0, str(ROOT / 'src'))
    import struct
    from dyld_rebuild.swift_class import class_layout, field_offset_writes
    from dyld_rebuild.swift_metadata import References
    refs = References(family)
    rows = catalog['records'] + catalog.get('witnesses', [])
    by_id = {r['id']: r for r in rows if 'id' in r}
    split, writes = ([], []), {}
    for row in rows:
        if row.get('record_kind') != 'generic-class' or row['key'][0].get('image') not in LIFECYCLE_IMAGES:
            continue
        layout = class_layout(family.read, refs.decode(row['key'][0]))     # refuses another build of the image
        data, point = bytes.fromhex(row['data']), row['metadata_offset']
        offsets = [struct.unpack_from('<Q', data, point + 8 * (layout['field_offset'] + i))[0]
                   for i in range(layout['fields'] if layout['field_offset'] else 0)]
        found, problems = field_offset_writes(family.read, refs.ptr, layout, offsets,
                                              lambda a: refs.encode(a)['segment'])
        split[bool(problems)].append(row['id'])
        if found and not problems:
            writes[row['id']] = [(refs.encode(a), v) for a, v in found]
    def closure(ids):
        out, stack = [], list(ids)
        while stack:
            i = stack.pop()
            if i in out:
                continue
            out.append(i)
            for ref in by_id[i]['key'] + [p['ref'] for p in by_id[i]['pointers']]:
                if 'owned' in ref:
                    stack.append(ref['owned'])
        return [by_id[i] for i in out]
    return closure(split[0]), split[1], writes


def lifecycle_source(records, writes):
    """records.inc for swift-class-lifecycle.c (WRITES: lifecycle_records' field offset globals)."""
    index = {r['id']: i for i, r in enumerate(records)}
    images = []
    def ref(r):
        if 'local' in r:
            return '{1,0,0,0,%d}' % r['local']
        if 'owned' in r:
            return '{2,%d,0,0,%d}' % (index[r['owned']], r.get('addend', 0))
        if 'scalar' in r:
            return '{3,0,0,0,%d}' % r['scalar']
        if r['image'] not in images:
            images.append(r['image'])
        return '{0,%d,"%s","%s",%d}' % (images.index(r['image']), r['segment'], r['section'], r['offset'])
    lines, rows = [], []
    for i, r in enumerate(records):
        lines.append('static const unsigned char data%d[] = {%s};' % (i, ','.join(map(str, bytes.fromhex(r['data'])))))
        lines.append('static const struct Pointer pointers%d[] = {%s};' %
                     (i, ','.join('{%d,%s}' % (p['offset'], ref(p['ref'])) for p in r['pointers']) or '{0}'))
        lines.append('static const struct Ref key%d[] = {%s};' % (i, ','.join(ref(k) for k in r['key'])))
        own = writes.get(r['id'], [])
        lines.append('static const struct Ref globals%d[] = {%s};' % (i, ','.join(ref(g) for g, _ in own) or '{0}'))
        lines.append('static const unsigned long values%d[] = {%s};' % (i, ','.join(str(v) for _, v in own) or '0'))
        rows.append('{%d,%d,data%d,sizeof data%d,pointers%d,%d,key%d,%d,globals%d,values%d,%d}' % (
            r.get('record_kind') == 'generic-class', r['metadata_offset'], i, i, i, len(r['pointers']), i, len(r['key']),
            i, i, len(own)))
    lines.append('static const char *images[] = {%s};' % ','.join('"%s"' % p for p in images))
    lines.append('static const struct Record records[] = {%s};' % ','.join(rows))
    return '\n'.join(lines) + '\n'


def clang():
    return ['xcrun', 'clang'] if shutil.which('xcrun') else ['clang']


def rosetta():
    return platform.machine() != 'arm64' or subprocess.run(['arch', '-x86_64', '/usr/bin/true']).returncode == 0


def lib_prespecialized_offset():
    """getLibPrespecializedMetadata minus swift_getGenericMetadata in this Mac's x86_64 libswiftCore, or None."""
    if not ROSETTA_CACHE.is_file():
        return None
    sys.path.insert(0, str(ROOT / 'src'))
    from dyld_rebuild.loader_generation import LoaderFamily
    from dyld_rebuild.runtime_probes import cached_symbols
    family = LoaderFamily(ROSETTA_CACHE)
    try:
        symbols = cached_symbols(family, '/usr/lib/swift/libswiftCore.dylib')
    finally:
        family.close()
    found = [v for k, v in symbols.items() if 'getLibPrespecializedMetadataEPK' in k and '.cold' not in k]
    return hex(found[0] - symbols['_swift_getGenericMetadata']) if len(found) == 1 else None


@unittest.skipUnless(platform.system() == 'Darwin' and (shutil.which('xcrun') or shutil.which('clang')),
                     'needs macOS and clang')
class ClassRegistration(unittest.TestCase):
    def build(self, out, arch, tools, define=None):
        binary = out / f'fixture-{arch}-{define or "header"}'
        objects = []
        if define:
            runtime = out / 'runtime.o'
            if not runtime.exists():
                subprocess.run([*clang(), '-arch', 'x86_64', *RUNTIME_FLAGS, '-I', str(tools),
                                '-I', str(ROOT.parent / 'swift'), '-c',
                                str(tools / 'swift-witness-runtime.c'), '-o', str(runtime)], check=True)
            objects.append(str(runtime))
        subprocess.run([*clang(), '-arch', arch, '-O1', '-Wall', '-Wextra', '-Werror', '-I', str(tools),
                        *(['-D' + define] if define else []), str(FIXTURE), *objects, '-o', str(binary)], check=True)
        subprocess.run(['codesign', '-fs', '-', str(binary)], check=True, capture_output=True)
        return binary

    def run_modes(self, binary, arch, modes, extra=()):
        results = {}
        for mode in modes:
            try:
                run = subprocess.run(['arch', '-' + arch, str(binary), mode, *extra], capture_output=True, text=True,
                                     timeout=60)
            except subprocess.TimeoutExpired:
                results[mode] = (-1, None)
                continue
            lines = run.stdout.splitlines()
            results[mode] = (run.returncode, json.loads(lines[-1]) if lines else None)
        return results

    def check(self, results, label):
        for mode, (code, line) in results.items():
            with self.subTest(build=label, mode=mode):
                self.assertEqual(code, 0, line)
                self.assertEqual(line['mode'], mode)
        return {m: line for m, (_, line) in results.items()}

    def test_header_on_both_architectures(self):
        outputs = {}
        with tempfile.TemporaryDirectory() as tmp:
            arches = (['arm64'] if platform.machine() == 'arm64' else []) + (['x86_64'] if rosetta() else [])
            for arch in arches:
                outputs[arch] = self.check(self.run_modes(self.build(Path(tmp), arch, ROOT / 'tools'), arch, MODES),
                                           arch)
        self.assertTrue(outputs)
        self.assertEqual(len({json.dumps(o, sort_keys=True) for o in outputs.values()}), 1, outputs)

    @unittest.skipUnless(rosetta(), 'needs x86_64 execution')
    def test_compiled_redirect(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = self.build(Path(tmp), 'x86_64', ROOT / 'tools', 'HAO_REDIRECT')
            lines = self.check(self.run_modes(binary, 'x86_64', RUNTIME_MODES), 'redirect')
        self.assertEqual(lines['normalized']['registered'], ['superclass', 'subclass'])

    @unittest.skipUnless(rosetta() and lib_prespecialized_offset(), "needs this Mac's x86_64 Swift runtime symbols")
    def test_real_swift_owners(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = self.build(Path(tmp), 'x86_64', ROOT / 'tools', 'HAO_SWIFT')
            lines = self.check(self.run_modes(binary, 'x86_64', RUNTIME_MODES, (lib_prespecialized_offset(),)),
                               'swift')
        for mode in ('fail-super', 'fail-sub', 'mismatch'):
            self.assertTrue(lines[mode]['ordinary_canonical'])        # Swift's own object won, the record never returned
        self.assertTrue(lines['order']['canonical'] and lines['normalized']['canonical'])
        self.assertEqual(lines['hold']['waiter_evidence'], "blocked in Swift's wait")   # observed, not timed
        self.assertEqual(lines['concurrent']['waiter_evidence'], 'yield')

    @unittest.skipUnless(os.environ.get('SWIFT_CLASS_CATALOG') and rosetta() and shutil.which('xcrun'),
                         'set SWIFT_CLASS_CATALOG to a catalog of this Mac\'s x86_64 builds')
    def test_catalog_records_lifecycle(self):
        offset = lib_prespecialized_offset()
        self.assertTrue(offset)
        sys.path.insert(0, str(ROOT / 'src'))
        from dyld_rebuild.loader_generation import LoaderFamily
        catalog = json.loads(Path(os.environ['SWIFT_CLASS_CATALOG']).read_text())
        family = LoaderFamily(ROSETTA_CACHE)
        try:
            served_records, refused, writes = lifecycle_records(catalog, family)
        finally:
            family.close()
        self.assertTrue(served_records, 'the catalog has no admitted class records of ' + ', '.join(LIFECYCLE_IMAGES))
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            runtime = out / 'runtime.o'
            subprocess.run([*clang(), '-arch', 'x86_64', *RUNTIME_FLAGS, '-I', str(ROOT / 'tools'),
                            '-I', str(ROOT.parent / 'swift'), '-c',
                            str(ROOT / 'tools/swift-witness-runtime.c'), '-o', str(runtime)], check=True)
            workload = out / 'libworkload.dylib'
            subprocess.run(['xcrun', 'swiftc', '-target', 'x86_64-apple-macos27.0', '-O', '-emit-library',
                            str(LIFECYCLE_WORKLOAD), '-o', str(workload)], check=True, capture_output=True)
            subprocess.run(['codesign', '-fs', '-', str(workload)], check=True, capture_output=True)
            (out / 'records.inc').write_text(lifecycle_source(served_records, writes))
            binary = out / 'swift-class-lifecycle'
            subprocess.run([*clang(), '-arch', 'x86_64', '-O1', '-Wall', '-Werror', '-I', str(out), '-I',
                            str(ROOT / 'tools'), str(LIFECYCLE_FIXTURE), str(runtime), '-o', str(binary)], check=True)
            subprocess.run(['codesign', '-fs', '-', str(binary)], check=True, capture_output=True)
            def run(mode):
                try:
                    done = subprocess.run(['arch', '-x86_64', str(binary), offset, mode, '50'], capture_output=True,
                                          text=True, timeout=90)
                except subprocess.TimeoutExpired:
                    return -1, None
                lines = done.stdout.splitlines()
                return done.returncode, json.loads(lines[-1]) if lines else None
            code, plain = run('plain')
            self.assertEqual(code, 0, plain)
            code, served = run('served')
            self.assertEqual(code, 0, served)                    # real objects made and destroyed from the records
            self.assertTrue(served['hits'] and served['registered'], served)
            self.assertEqual(served['result'], plain['result'])
            if writes:
                self.assertEqual(served['globals'], sum(len(v) for v in writes.values()))
                code, line = run('served-without-globals')        # the registration's writes are what makes it work
                self.assertNotEqual(code, 0, line)

    def test_each_mutant_fails_a_mode(self):
        arch = 'arm64' if platform.machine() == 'arm64' else 'x86_64'
        for name, (old, new) in MUTANTS.items():
            with self.subTest(mutant=name), tempfile.TemporaryDirectory() as tmp:
                tools = Path(tmp) / 'tools'
                shutil.copytree(ROOT / 'tools', tools, ignore=shutil.ignore_patterns('*.o'))
                header = (tools / HEADER).read_text()
                self.assertIn(old, header)
                (tools / HEADER).write_text(header.replace(old, new))
                results = self.run_modes(self.build(Path(tmp), arch, tools), arch, MODES)
                self.assertTrue(any(code != 0 for code, _ in results.values()), results)


if __name__ == '__main__':
    unittest.main()


PACKS_FIXTURE = ROOT / 'tests/swift-metadata-packs.c'
PACK_MUTANTS = {
    'normalized lookup removed': ('  if (!found && keyed && keyed!=arguments) found=runtime->original(descriptor,keyed);\n', ''),
    'count not compared': ('  if (own[-1]!=n) return own[-1]<n ? -1 : 1;\n', ''),
}


class MetadataPacks(unittest.TestCase):
    """hao_metadata_lookup with a pack-generic key (swift-witness-runtime.c hao_metadata_pack_arguments): a caller's
    own pack finds the record kept under the static pack of the same elements; other elements or another length miss;
    a key without packs is looked up once with the caller's words. Each mutant of the runtime fails the fixture."""

    def run_fixture(self, tmp, source=None):
        tools = Path(tmp) / 'tools'
        shutil.copytree(ROOT / 'tools', tools)
        if source:
            (tools / 'swift-witness-runtime.c').write_text(source)
        runtime, binary = Path(tmp) / 'runtime.o', Path(tmp) / 'packs'
        subprocess.run([*clang(), '-arch', 'x86_64', *RUNTIME_FLAGS, '-I', str(tools),
                        '-I', str(ROOT.parent / 'swift'), '-c',
                        str(tools / 'swift-witness-runtime.c'), '-o', str(runtime)], check=True)
        subprocess.run([*clang(), '-arch', 'x86_64', '-O1', '-Wall', '-Wextra', '-Werror', '-I', str(tools),
                        str(PACKS_FIXTURE), str(runtime), '-o', str(binary)], check=True)
        subprocess.run(['codesign', '-fs', '-', str(binary)], check=True, capture_output=True)
        return subprocess.run(['arch', '-x86_64', str(binary)], capture_output=True, text=True, timeout=60)

    @unittest.skipUnless(rosetta(), 'needs x86_64 execution')
    def test_pack_keyed_lookup(self):
        with tempfile.TemporaryDirectory() as tmp:
            run = self.run_fixture(tmp)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertTrue(json.loads(run.stdout.splitlines()[-1])['packs'])

    @unittest.skipUnless(rosetta(), 'needs x86_64 execution')
    def test_mutants_fail(self):
        original = (ROOT / 'tools/swift-witness-runtime.c').read_text()
        for name, (old, new) in PACK_MUTANTS.items():
            with self.subTest(mutant=name), tempfile.TemporaryDirectory() as tmp:
                self.assertIn(old, original)
                run = self.run_fixture(tmp, original.replace(old, new, 1))
                self.assertNotEqual(run.returncode, 0, name)
