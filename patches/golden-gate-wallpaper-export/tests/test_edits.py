"""patch.json "files" declares the two files the recipe installs (whole files from the row, root 644), and every set
lists it after golden-gate-user-seed.
python3.14 -I -B -m unittest discover -s patches/golden-gate-wallpaper-export/tests
  WALLPAPER_EXPORT_ARTIFACT   the wallpaper_export_golden_gate artifact folder: SHA256SUMS must match its files."""
import hashlib
import json
import os
import plistlib
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
ROW = 'wallpaper_export_golden_gate'
SEED = 'Library/Application Support/PerUserSeed'
PATCH_JSON = json.loads((PATCH / 'patch.json').read_text())
FILES = {f['path']: f for f in PATCH_JSON['files']}


class Declaration(unittest.TestCase):
    def test_whole_files_from_the_row(self):
        self.assertEqual(sorted(FILES), [SEED + '/wallpaper/Metadata.plist', SEED + '/wallpaper/Wallpaper.png'])
        for path, f in FILES.items():
            self.assertEqual((f['origin']['kind'], f['origin']['row']), ('hao', ROW))
            self.assertEqual(f['source'], path[len(SEED) + 1:])
            self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})
        self.assertEqual(PATCH_JSON['inputs'], [ROW])
        self.assertNotIn('target_step', PATCH_JSON)          # no script: the overlays install the files
        self.assertFalse((PATCH / 'apply.sh').exists())


class Order(unittest.TestCase):
    def test_after_golden_gate_user_seed_in_every_set(self):
        """seed.zsh (golden-gate-user-seed) places PerUserSeed/wallpaper, and lists PerUserSeed first: the order the
        old hook refused to break, checked here on pipeline/order.txt (every set's order) and on the sets that hold it."""
        sets = TOP / 'pipeline/sets'
        found = 0
        for s in [TOP / 'pipeline/order.txt'] + sorted(sets.glob('*.txt')):
            names = [l.split()[0] for l in s.read_text().splitlines() if l.strip() and not l.startswith('#')]
            if PATCH.name in names:
                found += 1
                self.assertIn('golden-gate-user-seed', names[:names.index(PATCH.name)], s.name)
        self.assertGreater(found, 0)


@unittest.skipUnless(os.environ.get('WALLPAPER_EXPORT_ARTIFACT'), 'set WALLPAPER_EXPORT_ARTIFACT')
class Real(unittest.TestCase):
    def test_artifact(self):
        a = Path(os.environ['WALLPAPER_EXPORT_ARTIFACT'])
        for line in (a / 'SHA256SUMS').read_text().splitlines():
            digest, rel = line.split(None, 1)
            self.assertEqual(hashlib.sha256((a / rel).read_bytes()).hexdigest(), digest, rel)
        meta = plistlib.loads((a / 'wallpaper/Metadata.plist').read_bytes())
        self.assertEqual((meta['BuildVersion'], meta['IsSystemDefault']), ('26B131', True))
        self.assertEqual(sorted(str(p.relative_to(a)) for p in (a / 'wallpaper').iterdir()),
                         sorted(f['source'] for f in FILES.values()))


if __name__ == '__main__':
    unittest.main()
