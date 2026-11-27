"""patch.json "files" declares what the recipe installs on the Data volume: every regular file of icon-caches.tar, and
the user's index files under PerUserSeed/is/. All are whole files from one row, so each is an origin entry; there is
no edit spec. The list is derived from the artifact's manifest, never written by hand.
python3.14 -I -B -m unittest discover -s patches/golden-gate-icon-caches/tests

Always: the declared entries are well formed.
  ICON_CACHES_ARTIFACT   the icon_caches_golden_gate artifact folder: its manifest (tar members and user/ files)
                         must equal the declared paths, and SHA256SUMS must match its files.
Not declarable: nothing; the store units' names are UUIDs of this harvest, so the declared list is exact for this row
only and goes stale with the row (the test tells you)."""
import hashlib
import json
import os
import tarfile
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
NAME = PATCH.name
ROW, KIND, TARNAME, USERDIR = 'icon_caches_golden_gate', 'icon-caches', 'icon-caches.tar', 'is'
SEED = 'Library/Application Support/PerUserSeed'

PATCH_JSON = json.loads((PATCH / 'patch.json').read_text())
FILES = {f['path']: f for f in PATCH_JSON['files']}


def member_reader(tar_path, name):
    def read():
        with tarfile.open(tar_path) as t:
            return t.extractfile(name).read()
    return read


def manifest(artifact):
    """{installed path: bytes reader} of the files the artifact holds for Data (tar members, user/ files)."""
    out = {}
    with tarfile.open(artifact / TARNAME) as t:
        for m in t:
            if m.isfile():
                out[m.name] = member_reader(artifact / TARNAME, m.name)
    for f in sorted((artifact / 'user').iterdir()):
        out['%s/%s/%s' % (SEED, USERDIR, f.name)] = f.read_bytes
    return out


class Declaration(unittest.TestCase):
    def test_every_file_is_a_whole_file_from_the_row(self):
        self.assertEqual(len(FILES), len(PATCH_JSON['files']))
        for path, f in FILES.items():
            self.assertNotIn('edits', f)
            self.assertEqual(f['origin']['kind'], 'hao')
            self.assertEqual(f['origin']['row'], ROW)
            self.assertIn(ROW, PATCH_JSON['inputs'])
            self.assertFalse(path.startswith('/') or '..' in path.split('/'))

    def test_fixed_paths(self):
        for path in (SEED + '/is/store.index', SEED + '/is/__cache_info__',
                     'Library/Caches/com.apple.iconservices.store/store-info.plist'):
            self.assertIn(path, FILES)
        self.assertTrue(all(p.startswith(('Library/Caches/com.apple.iconservices.store/', SEED + '/is/',
                                          'private/var/folders/zz/')) for p in FILES))


@unittest.skipUnless(os.environ.get('ICON_CACHES_ARTIFACT'), 'set ICON_CACHES_ARTIFACT')
class Real(unittest.TestCase):
    def test_declared_paths_are_the_artifacts_manifest(self):
        artifact = Path(os.environ['ICON_CACHES_ARTIFACT'])
        self.assertEqual(sorted(manifest(artifact)), sorted(FILES))
        for line in (artifact / 'SHA256SUMS').read_text().splitlines():
            digest, rel = line.split(None, 1)
            self.assertEqual(hashlib.sha256((artifact / rel).read_bytes()).hexdigest(), digest, rel)


if __name__ == '__main__':
    unittest.main()
