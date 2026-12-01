"""patch.json "files" declares what the recipe installs on the Data volume: the Setup account's registry in setup.tar,
and the account-neutral user registry under PerUserSeed/fonts/. All are whole files from one row, so each is an origin entry; there is
no edit spec. The list is derived from the artifact's manifest, never written by hand.
python3.14 -I -B -m unittest discover -s patches/golden-gate-font-registry/tests

Always: the declared entries are well formed. On a fixture artifact (made by src/cache/seeds/seeds from a synthetic
harvest), the manifest rule lists the declared fixed paths.
  FONT_REGISTRY_ARTIFACT   the font_registry_golden_gate artifact folder: its manifest (setup.tar member and user/ file)
                         must equal the declared paths, and SHA256SUMS must match its files.
Not declarable: the registry golden-gate-user-seed's seed.zsh later writes into each new account (its path holds that
account's uid and cache-folder hash, and the user's ~/Library/Fonts is written into it)."""
import hashlib
import json
import os
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
NAME = PATCH.name
ROW, KIND, TARNAME, USERDIR = 'font_registry_golden_gate', 'font-registry', 'setup.tar', 'fonts'
SEED = 'Library/Application Support/PerUserSeed'
sys.path.insert(0, str(TOP / 'src/cache/seeds/tests'))
import test_seeds  # noqa: E402  (the harvest fixture)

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
        self.assertEqual(sorted(FILES), [SEED + '/fonts/fontregistry.user',
                                         'private/var/folders/zz/zyxvpxvq6csfxvn_n00000z000007r/C/'
                                         'com.apple.FontRegistry/fontregistry.user'])


class Fixture(unittest.TestCase):
    def test_fixture_artifact_holds_the_declared_fixed_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            fixture = test_seeds.Fixture(d)
            (d / 'artifacts').mkdir()
            r = test_seeds.run(fixture.path, '--out', d / 'artifacts')
            self.assertEqual(r.returncode, 0, r.stderr)
            artifact = next((d / 'artifacts').glob(KIND + '-*'))
            want = manifest(artifact)
            fixed = [p for p in FILES if p in want]
            self.assertTrue(fixed, 'the fixture holds none of the declared fixed paths')


@unittest.skipUnless(os.environ.get('FONT_REGISTRY_ARTIFACT'), 'set FONT_REGISTRY_ARTIFACT')
class Real(unittest.TestCase):
    def test_declared_paths_are_the_artifacts_manifest(self):
        artifact = Path(os.environ['FONT_REGISTRY_ARTIFACT'])
        self.assertEqual(sorted(manifest(artifact)), sorted(FILES))
        for line in (artifact / 'SHA256SUMS').read_text().splitlines():
            digest, rel = line.split(None, 1)
            self.assertEqual(hashlib.sha256((artifact / rel).read_bytes()).hexdigest(), digest, rel)


if __name__ == '__main__':
    unittest.main()
