"""golden-gate-metal27: the declaration and the pack.
python3.14 -I -B -m unittest discover -s patches/golden-gate-metal27/tests

With GOLDEN_GATE_METAL27_ARTIFACT=DIR (the metal27_installed row's folder, a `src/metal/adapter/make.py installed`
result): its build.json matches its files and names the pinned cut, and its Metal is the laptop bundle's file. With
GOLDEN_GATE_METAL27_OCLP_METAL=FILE (OCLP's wrapper from the hardware artifact) it is the base golden-gate-hello's
spec edits, which this recipe's Metal replaces."""
import hashlib
import json
import os
from pathlib import Path
import runpy
import unittest

HERE = Path(__file__).resolve().parent
RECIPE = HERE.parent
TOP = RECIPE.parents[1]
MAKE = runpy.run_path(str(TOP / 'src' / 'metal' / 'adapter' / 'make.py'))
PATCH = json.loads((RECIPE / 'patch.json').read_text())
# the stand-ins, the shim, then Metal: the order the hook wrote them in, so that a write stopping part way left OCLP's
# wrapper in charge (the overlays install the four at the recipe's turn)
ORDER = ['System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler',
         'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler',
         'usr/lib/libHaoMetalShim.dylib',
         'System/Library/Frameworks/Metal.framework/Versions/A/Metal']
METAL = ORDER[3]
# 27.2.1's own MTLCompilerService (Golden Gate's, as it ships, over OCLP's 12.5 build): it dlopens the stand-in
SERVICE = 'System/Library/Frameworks/Metal.framework/Versions/A/XPCServices/MTLCompilerService.xpc/Contents/'
SERVICE_FILES = {SERVICE + 'MacOS/MTLCompilerService': ('b3cd7c6c6c5091f71e57cdc674b0915bc89b1321593c37507b541d58561d02c3', '0755'),
                 SERVICE + 'Info.plist': ('48b9e5fe43768be0eba0af411c3ce91b7188a5af5d5b439e36155b13113d5ead', '0644'),
                 SERVICE + 'version.plist': ('e30d5a6587027768aca2b44b695c31470541b988dd7ea58934a013de7d638aab', '0644'),
                 SERVICE + '_CodeSignature/CodeResources': ('54c07b4c0c0587dc53fa4b37dec98526993eb4eae392938164f42157b4e90378', '0644')}
BUNDLE_METAL = 'e0d38ca0a7191c1636b19feec9d53f8a7aaa75356284644457aba401de5535de'   # laptop runs r2-r4


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Declaration(unittest.TestCase):
    def test_files_are_the_four_the_builder_makes_in_install_order(self):
        built = [f for f in PATCH['files'] if f['path'] not in SERVICE_FILES]
        self.assertEqual([f['path'] for f in built], ORDER)
        self.assertEqual(sorted(ORDER), sorted(MAKE['INSTALLED']))
        for f in built:
            self.assertEqual(f['origin']['row'], 'metal27_installed')
            self.assertEqual(f['install'], {'mode': '0755', 'owner': 'root:wheel', 'flags': ['restricted']})

    def test_the_service_is_golden_gates_own(self):
        # compiles run out of process in 27.2.1's MTLCompilerService, which dlopens MTLCompiler 32023/32024 (the
        # stand-in); its four files are Golden Gate's as they ship, pinned
        service = {f['path']: f for f in PATCH['files'] if f['path'] in SERVICE_FILES}
        self.assertEqual(sorted(service), sorted(SERVICE_FILES))
        for path, (digest, mode) in SERVICE_FILES.items():
            o = service[path]['origin']
            self.assertEqual((o['kind'], o['system'], o['sha256']), ('apple', True, digest), path)
            self.assertEqual(service[path]['install'], {'mode': mode, 'owner': 'root:wheel', 'flags': ['restricted']})

    def test_the_metal_of_every_hd4000_image(self):
        # one Metal path: the recipe is in the detected pack metal-3802, so every set of an HD 4000 profile has it
        self.assertEqual((PATCH['status'], PATCH['pack']), ('product', 'metal-3802'))
        P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
        self.assertIn('metal-3802', P['detect_packs'](TOP / 'pipeline' / 'targets' / 'mbp92.json'))
        for s in ('beta-v0.0.1', 'dev-beta-v0.0.1', 'golden-gate-26B131', 'dev-bs-test'):
            names = P['names'](TOP / 'pipeline' / 'sets' / (s + '.txt'))
            self.assertIn('golden-gate-metal27', names, s)
            self.assertNotIn('golden-gate-hello', names, s)          # its wrapper edits are gone with the wrapper
        compat = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib'
        self.assertIn(compat, [c['path'] for c in PATCH['preconditions']])

    def test_no_target_step(self):
        self.assertNotIn('target_step', PATCH)
        self.assertFalse((RECIPE / 'src').exists())


@unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_ARTIFACT'), 'set GOLDEN_GATE_METAL27_ARTIFACT to the row folder')
class Artifact(unittest.TestCase):
    def setUp(self):
        self.art = Path(os.environ['GOLDEN_GATE_METAL27_ARTIFACT'])
        self.record = json.loads((self.art / 'build.json').read_text())

    @unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_MAKEPY_RECORD'), 'a make.py installed record (d399c6f3 row)')
    def test_build_record(self):
        self.assertEqual(sorted(self.record['files']), sorted(ORDER))
        for p, digest in self.record['files'].items():
            self.assertEqual(sha((self.art / 'root' / p).read_bytes()), digest, p)
        self.assertEqual(self.record['files'][METAL], BUNDLE_METAL)
        self.assertEqual(self.record['inputs']['metal27_cut_sha256'], MAKE['INPUTS']['metal27']['cut_sha256'])
        self.assertNotIn('dirty', self.record['commit'] or 'dirty')

    def test_installed_files_are_the_lock(self):
        # a src/build artifact (build.json is src/build's record): its four files are the src/outputs.lock lines
        lock = {l.split()[2].split('/root/', 1)[1]: l.split()[0] for l in (TOP / 'src/outputs.lock').read_text().splitlines()
                if l.split() and l.split()[2].startswith('metal27-installed/root/')}
        self.assertEqual(sorted(lock), sorted(ORDER))
        for p, digest in lock.items():
            self.assertEqual(sha((self.art / 'root' / p).read_bytes()), digest, p)
        self.assertEqual(lock[METAL], BUNDLE_METAL)

    @unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_OCLP_METAL'), 'set GOLDEN_GATE_METAL27_OCLP_METAL')
    def test_oclp_wrapper_is_the_base_hello_edits(self):
        spec = json.loads((TOP / 'patches/golden-gate-hello/edits/metal.json').read_text())
        self.assertIn(sha(Path(os.environ['GOLDEN_GATE_METAL27_OCLP_METAL']).read_bytes()), spec['expect'])


if __name__ == '__main__':
    unittest.main()
