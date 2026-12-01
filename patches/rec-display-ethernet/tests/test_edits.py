"""The Recovery's kexts are files on the installer's EFI partition, taken whole from their rows (OCLP's payload or the
the build's KDK, expanded), and OpenCore adds them (Kernel Add) in kexts.txt's order: no Recovery kernel collection is
rebuilt. Every bundle id in kexts.txt is a declared kext or a plug-in inside one (checked against the rows when this
checkout's store has them).
python3.14 -I -B -m unittest discover -s patches/NAME/tests"""
import json
from pathlib import Path
import plistlib
import subprocess
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())
KEXTS = [f for f in P['files'] if f['path'].startswith('EFI/')]
ORDER = [l.strip() for l in (PATCH / 'kexts.txt').read_text().splitlines() if l.strip() and not l.startswith('#')]


def row(name):
    if name == 'kdk':           # the KDK dmg, expanded at build time (installer.recovery_overlay): an expanded copy
        import os
        given = os.environ.get('HAO_TEST_KDK_EXPANDED')
        return Path(given) if given else None
    for folder in ('25G342', 'common'):
        r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/lock.py'), 'path',
                            str(TOP / 'pipeline/inputs' / folder), name], capture_output=True, text=True)
        if r.returncode == 0:
            return Path(r.stdout.strip())
    return None


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])

    def test_kexts_are_efi_trees_from_rows(self):
        self.assertTrue(KEXTS)
        for f in KEXTS:
            self.assertTrue(f['path'].startswith('EFI/OC/Kexts/') and f['path'].endswith('.kext'), f['path'])
            self.assertTrue(f.get('tree') and f['origin'].get('row') in P['inputs'], f['path'])
            self.assertTrue(f['source'].endswith('/' + f['path'].rsplit('/', 1)[1]), f['source'])
        self.assertFalse([f for f in P['files'] if (f.get('origin') or {}).get('system') or 'edits' in f])

    def test_kexts_txt_names_the_declared_bundles(self):
        found = {}
        for f in KEXTS:
            src = row(f['origin']['row'])
            if src is None:
                self.skipTest('row %s is not in this checkout\'s store' % f['origin']['row'])
            bundle = src / f['source']
            for info in [bundle / 'Contents/Info.plist'] + sorted(bundle.glob('Contents/PlugIns/*.kext/Contents/Info.plist')):
                found[plistlib.loads(info.read_bytes())['CFBundleIdentifier']] = info
        self.assertEqual([i for i in ORDER if i not in found], [])


if __name__ == '__main__':
    unittest.main()
