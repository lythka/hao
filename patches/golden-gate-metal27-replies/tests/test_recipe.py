"""golden-gate-metal27-replies: its check (src/stackcheck.py) agrees with the seed builder's identities
(src/metal/adapter/replyseed.py) and refuses a System the seed was not made for.

  python3.14 -I -B -m unittest discover -s patches/golden-gate-metal27-replies/tests"""
import hashlib
import json
import plistlib
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
RECIPE = HERE.parent
TOP = RECIPE.parents[1]
CHECK = runpy.run_path(str(RECIPE / 'src' / 'stackcheck.py'))
SEED = runpy.run_path(str(TOP / 'src' / 'metal' / 'adapter' / 'replyseed.py'))


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


class Recipe(unittest.TestCase):
    def test_declares_the_seed_and_its_check(self):
        p = json.loads((RECIPE / 'patch.json').read_text())
        self.assertEqual(p['pack'], 'metal-3802')
        self.assertEqual(p['inputs'], ['metal27_replies'])
        f = p['files'][0]
        self.assertEqual(f['path'], SEED['SEED_PATH'])
        self.assertEqual(f['source'], 'metal27-replies.tar!' + SEED['SEED_PATH'])
        self.assertEqual(CHECK['SEED'], SEED['SEED_PATH'])
        reads = set(p['target_step']['reads'])
        for _, path in SEED['stack_table']():
            if not path.startswith('/Library/'):
                self.assertIn(path.lstrip('/'), reads)
        self.assertEqual(p['target_step']['writes'], [])
        h = (TOP / 'src/metal/adapter/src/replycache.h').read_text()
        self.assertIn('#define HAO_RC_SEED "/%s"' % SEED['SEED_PATH'], h)


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Check(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        src = cls.tmp / 'lib.c'
        src.write_text('int value(void) { return 7; }\n')
        cls.lib = cls.tmp / 'lib.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(src), '-o', str(cls.lib)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.lib)], check=True, capture_output=True)
        src.write_text('int value(void) { return 8; }\n')
        cls.other = cls.tmp / 'other.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(src), '-o', str(cls.other)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.other)], check=True, capture_output=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_identities_agree_with_the_seed_builder(self):
        for f in (self.lib, self.other):
            self.assertEqual(CHECK['code_ident'](f.read_bytes()), SEED['code_ident'](f.read_bytes()))
        self.assertIsNone(CHECK['code_ident'](b'not a mach-o' * 10))

    def system(self, name):
        """A System root with one stack file, the stand-ins, SystemVersion.plist and a seed made for it."""
        root = self.tmp / name
        table = dict(SEED['stack_table']())
        dest = root / table['igil'].lstrip('/')
        dest.parent.mkdir(parents=True)
        shutil.copyfile(self.lib, dest)
        st = SEED['stack'](root)
        tmpl = b'TEMPLATE' * 8
        stamp = 'ab' * 32
        for v in ('32023', '32024'):
            s = root / f'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{v}/MTLCompiler'
            s.parent.mkdir(parents=True, exist_ok=True)
            s.write_bytes(b'\0' * 64 + stamp.encode() + b'\0' + tmpl + b'\0' * 64)
        cs = root / 'System/Library/CoreServices'
        cs.mkdir(parents=True)
        (cs / 'SystemVersion.plist').write_bytes(plistlib.dumps({'ProductBuildVersion': '26B131'}))
        seed = root / SEED['SEED_PATH']
        seed.mkdir(parents=True)
        key = hashlib.sha256(b'k').hexdigest()
        (seed / key).write_bytes(b'HAOREPL1' + bytes.fromhex(key) + b'\0' * 48)
        m = {'key': {'translator': stamp, 'template_sha256': hashlib.sha256(tmpl).hexdigest(),
                     'template_hex': tmpl.hex(), 'os': '26B131', 'stack': st['digest']},
             'stack': st['components'], 'entries': [{'key': key}]}
        (seed / 'manifest.json').write_text(json.dumps(m))
        (seed / 'stack.txt').write_text(''.join(f"{c['label']} {c['kind']} {c['identity']}\n" for c in st['components']))
        return root, m

    def test_passes_the_system_it_was_made_for(self):
        root, _ = self.system('ok')
        self.assertEqual(CHECK['problems'](root), [])
        self.assertEqual(CHECK['main'](['stackcheck.py', str(root)]), 0)

    def test_refuses_another_stack_file(self):
        root, _ = self.system('igil')
        shutil.copyfile(self.other, root / dict(SEED['stack_table']())['igil'].lstrip('/'))
        bad = CHECK['problems'](root)
        self.assertEqual(len(bad), 1)
        self.assertIn('igil', bad[0])
        self.assertEqual(CHECK['main'](['stackcheck.py', str(root)]), 1)

    def test_refuses_another_stand_in_os_or_missing_entry(self):
        root, m = self.system('standin')
        p = root / 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler'
        p.write_bytes(p.read_bytes().replace(b'ab' * 32, b'cd' * 32))
        self.assertTrue(any('32024' in b and 'stamp' in b for b in CHECK['problems'](root)))
        root, m = self.system('os')
        (root / 'System/Library/CoreServices/SystemVersion.plist').write_bytes(
            plistlib.dumps({'ProductBuildVersion': '26C5'}))
        self.assertTrue(any('26C5' in b for b in CHECK['problems'](root)))
        root, m = self.system('entry')
        (root / SEED['SEED_PATH'] / m['entries'][0]['key']).unlink()
        self.assertTrue(any('missing' in b for b in CHECK['problems'](root)))
        root, m = self.system('stacktxt')
        (root / SEED['SEED_PATH'] / 'stack.txt').write_text('')
        self.assertTrue(any('stack.txt' in b for b in CHECK['problems'](root)))


if __name__ == '__main__':
    unittest.main()
