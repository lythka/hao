"""patch.json "files" declares what the recipe installs on the Data volume: every regular file of data.tar: the system
accounts' Metal caches under private/var/folders/zz/ and the per-user trees under PerUserSeed/metal/. All are whole files from one row, so each is an origin entry; there is
no edit spec. The list is derived from the artifact's manifest, never written by hand.
python3.14 -I -B -m unittest discover -s patches/golden-gate-shader-caches/tests

Always: the declared entries are well formed.
  SHADER_CACHES_ARTIFACT   the shader_caches_golden_gate artifact folder: its manifest (tar members)
                         must equal the declared paths, and SHA256SUMS must match its files.
Not declarable: where golden-gate-user-seed's seed.zsh copies the PerUserSeed/metal trees in each new account (the
path holds that account's uid and cache-folder hash, known only when the account exists). Tar-extracted folders and
owners are not files, so they are not declared. The list is exact for this row only and goes stale with it (the test
tells you)."""
import hashlib
import json
import os
import tarfile
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
NAME = PATCH.name
ROW, KIND, TARNAME = 'shader_caches_golden_gate', 'shader-caches', 'data.tar'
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

    def test_paths_are_system_trees_or_user_seed_trees_without_module_caches(self):
        for path in FILES:
            self.assertTrue(path.startswith(('private/var/folders/zz/', SEED + '/metal/')), path)
            if path.startswith(SEED):
                self.assertNotIn('com.apple.metalfe', path)   # seed.zsh never places path-bound module caches


@unittest.skipUnless(os.environ.get('SHADER_CACHES_ARTIFACT'), 'set SHADER_CACHES_ARTIFACT')
class Real(unittest.TestCase):
    def test_declared_paths_are_the_artifacts_manifest(self):
        artifact = Path(os.environ['SHADER_CACHES_ARTIFACT'])
        self.assertEqual(sorted(manifest(artifact)), sorted(FILES))
        for line in (artifact / 'SHA256SUMS').read_text().splitlines():
            digest, rel = line.split(None, 1)
            self.assertEqual(hashlib.sha256((artifact / rel).read_bytes()).hexdigest(), digest, rel)


if __name__ == '__main__':
    unittest.main()
