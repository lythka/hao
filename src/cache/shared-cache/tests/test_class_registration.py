"""Hao-added class records are registered with Objective-C before a metadata hit returns them (the metadata
contract, section 4.3; tools/swift-class-registration.h, the code the cache runtime's hao_metadata_lookup runs).

tests/swift-class-registration.c against the real Swift and Objective-C runtimes: records copied from Swift's own
KeyPath<URL, Int> and its generic superclass PartialKeyPath<URL>. order: superclass then subclass registered, then
returned, and behaving as Swift's own object; hold: nothing is returned while the registration is held, two
concurrent lookups register each record once; fail: a refused registration returns 0 (Swift constructs the key) for
the record and its subclass, for good. Built for arm64 and x86_64 (Rosetta) from the header, and for x86_64 linked to
the compiled witness runtime (every lookup through hao_metadata_lookup). Mutants of the header (registration
removed, waiters not waiting, superclass not first, failure ignored) must each fail a mode."""
import json
from pathlib import Path
import platform
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
FIXTURE = ROOT / 'tests/swift-class-registration.c'
HEADER = 'swift-class-registration.h'
MODES = ('order', 'hold', 'fail')
RUNTIME_FLAGS = ['-mmacosx-version-min=27.0', '-O2', '-Wall', '-Wextra', '-Werror', '-ffreestanding',
                 '-fno-stack-protector', '-fno-asynchronous-unwind-tables', '-fvisibility=hidden']
MUTANTS = {
    'registration removed': ('    if (index == r->count) return value;',
                             '    if (index == r->count || 1) return value;'),
    'waiters do not wait': ('        hao_class_wait(r);                              // another thread is registering it',
                            '        return 1;'),
    'superclass not first': ('        if (super < r->count) ok = hao_class_register_index(r, super, chain, depth + 1);',
                             '        (void)super;'),
    'failure ignored': ('    if (ok) ok = r->register_class(metadata, r->image_info) == (const void *)metadata;',
                        '    if (ok) { r->register_class(metadata, r->image_info); ok = 1; }'),
}


def clang():
    return shutil.which('xcrun') and ['xcrun', 'clang'] or ['clang']


@unittest.skipUnless(platform.system() == 'Darwin' and (shutil.which('xcrun') or shutil.which('clang')),
                     'needs macOS and clang')
class ClassRegistration(unittest.TestCase):
    def build(self, out, arch, tools, redirect=False):
        binary = out / f'fixture-{arch}{"-redirect" if redirect else ""}'
        objects = []
        if redirect:
            runtime = out / 'runtime.o'
            subprocess.run([*clang(), '-arch', 'x86_64', *RUNTIME_FLAGS, '-I', str(tools), '-c',
                            str(tools / 'swift-witness-runtime.c'), '-o', str(runtime)], check=True)
            objects.append(str(runtime))
        subprocess.run([*clang(), '-arch', arch, '-O1', '-Wall', '-Wextra', '-Werror', '-I', str(tools),
                        *(['-DHAO_REDIRECT'] if redirect else []), str(FIXTURE), *objects, '-o', str(binary)],
                       check=True)
        subprocess.run(['codesign', '-fs', '-', str(binary)], check=True, capture_output=True)
        return binary

    def run_modes(self, binary, arch):
        results = {}
        for mode in MODES:
            run = subprocess.run(['arch', '-' + arch, str(binary), mode], capture_output=True, text=True, timeout=60)
            lines = run.stdout.splitlines()
            results[mode] = (run.returncode, json.loads(lines[-1]) if lines else None)
        return results

    def architectures(self):
        arches = ['x86_64']
        if platform.machine() == 'arm64':
            arches.insert(0, 'arm64')
            if subprocess.run(['arch', '-x86_64', '/usr/bin/true']).returncode:
                arches.remove('x86_64')
        return arches

    def test_registration_precedes_return_on_every_architecture(self):
        outputs = {}
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            builds = [(arch, False) for arch in self.architectures()]
            if 'x86_64' in self.architectures():
                builds.append(('x86_64', True))
            for arch, redirect in builds:
                results = self.run_modes(self.build(out, arch, ROOT / 'tools', redirect), arch)
                for mode, (code, line) in results.items():
                    with self.subTest(arch=arch, redirect=redirect, mode=mode):
                        self.assertEqual(code, 0, line)
                        self.assertEqual(line['mode'], mode)
                outputs[(arch, redirect)] = {m: line for m, (_, line) in results.items()}
        self.assertTrue(outputs)
        self.assertEqual(len({json.dumps(o, sort_keys=True) for o in outputs.values()}), 1, outputs)  # same behaviour

    def test_each_mutant_fails_a_mode(self):
        arch = self.architectures()[0]
        for name, (old, new) in MUTANTS.items():
            with self.subTest(mutant=name), tempfile.TemporaryDirectory() as tmp:
                tools = Path(tmp) / 'tools'
                shutil.copytree(ROOT / 'tools', tools, ignore=shutil.ignore_patterns('*.o'))
                header = (tools / HEADER).read_text()
                self.assertIn(old, header)
                (tools / HEADER).write_text(header.replace(old, new))
                results = self.run_modes(self.build(Path(tmp), arch, tools), arch)
                self.assertTrue(any(code != 0 for code, _ in results.values()), results)


if __name__ == '__main__':
    unittest.main()
