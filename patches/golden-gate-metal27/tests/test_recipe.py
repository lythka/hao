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
         'System/Library/Frameworks/Metal.framework/Versions/A/libHaoMetalShim.dylib',
         'System/Library/Frameworks/Metal.framework/Versions/A/Metal']
METAL = ORDER[3]
BUNDLE_METAL = 'e0d38ca0a7191c1636b19feec9d53f8a7aaa75356284644457aba401de5535de'   # laptop runs r2-r4


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Declaration(unittest.TestCase):
    def test_files_are_the_four_the_builder_makes_in_install_order(self):
        self.assertEqual([f['path'] for f in PATCH['files']], ORDER)
        self.assertEqual(sorted(ORDER), sorted(MAKE['INSTALLED']))
        for f in PATCH['files']:
            self.assertEqual(f['origin']['row'], 'metal27_installed')
            self.assertEqual(f['install'], {'mode': '0755', 'owner': 'root:wheel', 'flags': ['restricted']})

    def test_dev_only_in_one_opt_in_pack_and_no_default_set(self):
        self.assertEqual((PATCH['status'], PATCH.get('proven_on', [])), ('dev', []))
        # docs/layout.md: the recipe declares its pack; the pack's members are collected from the declarations
        self.assertEqual(PATCH['pack'], 'metal27-trial')
        pack = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))['load_packs']()['metal27-trial']
        self.assertEqual((pack['recipes'], pack['opt_in'], pack['phase']), (['golden-gate-metal27'], True, 'live-capable'))
        for s in ('golden-gate-26B131', 'golden-gate', 'dev-bs-test', 'recovery'):
            text = (TOP / 'pipeline' / 'sets' / (s + '.txt')).read_text()
            self.assertNotIn('golden-gate-metal27', [l.split('#')[0].strip() for l in text.splitlines()], s)

    def test_no_target_step(self):
        self.assertNotIn('target_step', PATCH)
        self.assertFalse((RECIPE / 'src').exists())


@unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_ARTIFACT'), 'set GOLDEN_GATE_METAL27_ARTIFACT to the row folder')
class Artifact(unittest.TestCase):
    def setUp(self):
        self.art = Path(os.environ['GOLDEN_GATE_METAL27_ARTIFACT'])
        self.record = json.loads((self.art / 'build.json').read_text())

    def test_build_record(self):
        self.assertEqual(sorted(self.record['files']), sorted(ORDER))
        for p, digest in self.record['files'].items():
            self.assertEqual(sha((self.art / 'root' / p).read_bytes()), digest, p)
        self.assertEqual(self.record['files'][METAL], BUNDLE_METAL)
        self.assertEqual(self.record['inputs']['metal27_cut_sha256'], MAKE['INPUTS']['metal27']['cut_sha256'])
        self.assertNotIn('dirty', self.record['commit'] or 'dirty')

    @unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_OCLP_METAL'), 'set GOLDEN_GATE_METAL27_OCLP_METAL')
    def test_oclp_wrapper_is_the_base_hello_edits(self):
        spec = json.loads((TOP / 'patches/golden-gate-hello/edits/metal.json').read_text())
        self.assertIn(sha(Path(os.environ['GOLDEN_GATE_METAL27_OCLP_METAL']).read_bytes()), spec['expect'])


if __name__ == '__main__':
    unittest.main()
