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
the header each fail a mode."""
import json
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
MODES = ('order', 'hold', 'concurrent', 'fail-super', 'fail-sub', 'mismatch', 'reentry', 'unloaded-super')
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
    'reentry waits on itself': ('            return 0;                                   // this thread is registering it: reentry, never wait on itself',
                                '            { hao_class_wait(r); continue; }'),
}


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
                subprocess.run([*clang(), '-arch', 'x86_64', *RUNTIME_FLAGS, '-I', str(tools), '-c',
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
