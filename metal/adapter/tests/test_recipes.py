"""The schema 3 recipes that install the adapter's builds (patches/metal/golden-gate-metal27.patch.json,
golden-gate-metal27-replies.patch.json) agree with what make.py and replyseed.py make.

  python3.14 -I -B -m unittest discover -s metal/adapter/tests -k recipes

With METAL27_GOLDEN_GATE_SYSTEM=ROOT (a Golden Gate 26B131 System, mounted read-only) the four MTLCompilerService files
golden-gate-metal27 takes from it have the sha256 its notes name. With METAL27_REPLIES_ARTIFACT=DIR (the
metal27_replies row's folder) the replies recipe installs every file of the seed's tar, and only those."""
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import tarfile
import unittest

HERE = Path(__file__).resolve().parent
ADAPTER = HERE.parent
TOP = ADAPTER.parents[1]
MAKE = runpy.run_path(str(ADAPTER / 'make.py'))
SEED = runpy.run_path(str(ADAPTER / 'replyseed.py'))
METAL27 = json.loads((TOP / 'patches/metal/golden-gate-metal27.patch.json').read_text())
REPLIES = json.loads((TOP / 'patches/metal/golden-gate-metal27-replies.patch.json').read_text())
SERVICE = 'System/Library/Frameworks/Metal.framework/Versions/A/XPCServices/MTLCompilerService.xpc/Contents/'


class Metal27(unittest.TestCase):
    def test_installs_the_four_files_make_py_installed_makes(self):
        built = [i for i in METAL27['install'] if i['from'] == 'artifact:metal27_installed']
        self.assertEqual(sorted(i['to'] for i in built), sorted(MAKE['INSTALLED']))
        for i in built:
            self.assertEqual((i['mode'], i['owner'], i['flags']), ('0755', 'root:wheel', ['restricted']))

    def test_the_compiler_service_is_golden_gates_own(self):
        # 27's Metal compiles out of process in 27.2.1's MTLCompilerService, which dlopens MTLCompiler 32023/32024
        # (the stand-in); OCLP's 12.5 service, which metal-compiler-compat edits, knows only 3802 and 31001
        service = [i for i in METAL27['install'] if i['to'].startswith(SERVICE)]
        self.assertEqual(sorted(i['to'][len(SERVICE):] for i in service),
                         ['Info.plist', 'MacOS/MTLCompilerService', '_CodeSignature/CodeResources', 'version.plist'])
        for i in service:
            self.assertEqual(i['from'], 'apple:' + i['to'])
            self.assertEqual(i['origin']['kind'], 'apple')
            self.assertRegex(i['origin']['note'], r'sha256 [0-9a-f]{64} on 26B131')
        self.assertEqual({a['patch'] for a in METAL27['after']}, {'oclp-metal-3802', 'metal-compiler-compat'})

    @unittest.skipUnless(os.environ.get('METAL27_GOLDEN_GATE_SYSTEM'), 'set METAL27_GOLDEN_GATE_SYSTEM to a 26B131 System')
    def test_the_notes_name_golden_gates_bytes(self):
        root = Path(os.environ['METAL27_GOLDEN_GATE_SYSTEM'])
        for i in METAL27['install']:
            if i['to'].startswith(SERVICE):
                want = re.search(r'sha256 ([0-9a-f]{64}) on 26B131', i['origin']['note']).group(1)
                self.assertEqual(hashlib.sha256((root / i['to']).read_bytes()).hexdigest(), want, i['to'])


class Replies(unittest.TestCase):
    def test_installs_the_seed_where_the_stand_in_reads_it(self):
        self.assertEqual(REPLIES['pack'], METAL27['pack'])
        self.assertEqual(REPLIES['inputs'], ['metal27_replies'])
        self.assertIn('golden-gate-metal27', {a['patch'] for a in REPLIES['after']})
        tos = [i['to'] for i in REPLIES['install']]
        self.assertEqual(len(tos), len(set(tos)))
        for i in REPLIES['install']:
            self.assertTrue(i['to'].startswith(SEED['SEED_PATH'] + '/'), i['to'])
            self.assertEqual(i['from'], 'artifact:metal27_replies/metal27-replies.tar!' + i['to'])
            self.assertEqual((i['mode'], i['owner'], i['flags']), ('0644', 'root:wheel', ['restricted']))
        for name in ('manifest.json', 'stack.txt'):
            self.assertIn(SEED['SEED_PATH'] + '/' + name, tos)
        h = (ADAPTER / 'src' / 'replycache.h').read_text()
        self.assertIn('#define HAO_RC_SEED "/%s"' % SEED['SEED_PATH'], h)

    @unittest.skipUnless(os.environ.get('METAL27_REPLIES_ARTIFACT'), 'set METAL27_REPLIES_ARTIFACT to the row folder')
    def test_installs_every_file_of_the_rows_tar(self):
        with tarfile.open(Path(os.environ['METAL27_REPLIES_ARTIFACT']) / 'metal27-replies.tar') as t:
            files = sorted(m.name for m in t.getmembers() if m.isfile())
        self.assertEqual(sorted(i['to'] for i in REPLIES['install']), files)


if __name__ == '__main__':
    unittest.main()
