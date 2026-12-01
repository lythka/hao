"""The declared files that make DiskArbitration mount FAT and exFAT with the kernel drivers: two feature flag overrides
and diskarbitrationd's DAMountMethod preference. The build's Data volume has none of these files, so they are fixed.
python3.14 -I -B -m unittest discover -s patches/golden-gate-fat-kext-mount/tests"""
import json
import pathlib
import plistlib
import shutil
import subprocess
import tempfile
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
FLAGS = 'Library/Preferences/FeatureFlags/Domain/'
DA = 'Library/Preferences/SystemConfiguration/com.apple.DiskArbitration.diskarbitrationd.plist'
WANT = {
    FLAGS + 'FSKit.plist': {'msdosUseFSKitModule': {'Enabled': False}},
    FLAGS + 'DiskArbitration.plist': {'FSKitModulesProbe': {'Enabled': False}},
    DA: {'DAMountMethod': 'kext'},
}


class Declaration(unittest.TestCase):
    def test_declares_the_three_files_from_its_folder_as_seeds(self):
        self.assertNotIn('target_step', PJ)                 # no script: the overlays install the files
        self.assertEqual(sorted(f['path'] for f in PJ['files']), sorted(WANT))
        for f in PJ['files']:
            with self.subTest(path=f['path']):
                self.assertEqual((f['origin']['kind'], f['origin']['file']),
                                 ('hao', 'src/' + pathlib.PurePath(f['path']).name))
                self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})
                self.assertEqual(f['content'], 'seed')

    def test_contents(self):
        for f in PJ['files']:
            with self.subTest(path=f['path']):
                self.assertEqual(plistlib.loads((PATCH / f['origin']['file']).read_bytes()), WANT[f['path']])

    @unittest.skipUnless(shutil.which('plutil'), 'needs plutil (macOS)')
    def test_the_files_are_what_plutil_writes(self):
        with tempfile.TemporaryDirectory() as d:
            for f in PJ['files']:
                out = pathlib.Path(d) / pathlib.PurePath(f['path']).name
                subprocess.run(['plutil', '-create', 'xml1', str(out)], check=True)
                for key, value in WANT[f['path']].items():
                    if isinstance(value, dict):
                        subprocess.run(['plutil', '-insert', key, '-dictionary', str(out)], check=True)
                        subprocess.run(['plutil', '-insert', key + '.Enabled', '-bool', 'NO', str(out)], check=True)
                    else:
                        subprocess.run(['plutil', '-insert', key, '-string', value, str(out)], check=True)
                with self.subTest(path=f['path']):
                    self.assertEqual(out.read_bytes(), (PATCH / f['origin']['file']).read_bytes())

    def test_scope_and_pack(self):
        self.assertEqual(PJ['stage'], 'post')
        self.assertEqual(PJ['pack'], 'base')                  # every image of every Intel Mac, release profiles too
        self.assertEqual(PJ['requires']['os'], ['26B131'])     # the keys are 26B131's diskarbitrationd's


if __name__ == '__main__':
    unittest.main()
