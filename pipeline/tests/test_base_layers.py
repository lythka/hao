"""Nothing is put on the target that no recipe and no documented base layer declares.
python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers

What it can see: the files recorded builds put on the EFI partition (base-layers/efi-*.txt, names only) and, with the
build store, every newer build record. It cannot see what a script does to a file outside these lists: patches.py check
and each recipe's target_step "writes" are the rule for that."""
import glob
import json
from pathlib import Path
import runpy
import unittest

TOP = Path(__file__).resolve().parents[2]
P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
LISTS = Path(__file__).resolve().parent / 'base-layers'


def names(path):
    return [line for line in path.read_text().splitlines() if line and not line.startswith('#')]


def declared(profile, layers=None):
    """[(path, is a tree, entry)] of every file the recipes of PROFILE's set declare."""
    out = []
    for name in P['generate'](str(TOP / 'pipeline/profiles' / (profile + '.json'))):
        for f in json.loads((TOP / 'patches' / name / 'patch.json').read_text()).get('files', []):
            out.append((f['path'], bool(f.get('tree')), f))
    return out


def uncovered(paths, files):
    exact = {p for p, _, _ in files}
    trees = tuple(p + '/' for p, tree, _ in files if tree)
    return [p for p in paths if p not in exact and not p.startswith(trees)]


class Efi(unittest.TestCase):
    PROFILES = {'mbp92': 'beta-v0.0.1', 'generic': 'generic'}

    def test_every_file_of_the_partition_is_declared(self):
        for target, profile in self.PROFILES.items():
            listed = names(LISTS / ('efi-%s.txt' % target))
            self.assertGreater(len(listed), 10)
            self.assertEqual(uncovered(listed, declared(profile)), [], target)

    def test_every_declared_base_file_is_there(self):
        for target, profile in self.PROFILES.items():
            listed = names(LISTS / ('efi-%s.txt' % target))
            for path, tree, f in declared(profile):
                if f.get('layer') == 'boot-and-esp':
                    self.assertTrue(path in listed or (tree and any(p.startswith(path + '/') for p in listed)), path)

    @unittest.skipUnless((TOP / 'store/runs').is_dir(), 'no build store')
    def test_the_newest_build_record_is_covered(self):
        for target, operation in (('mbp92', 'oclp-base-efi'), ('generic', 'qemu-reference-base-efi')):
            records = [f for f in glob.glob(str(TOP / 'store/runs/golden-26B131-*/base-efi.json'))
                       if json.loads(Path(f).read_text()).get('operation') == operation]
            if records:
                files = json.loads(Path(max(records)).read_text())['files']
                paths = [p if p.startswith('EFI/') else '<ESP>/' + p for p in files]
                self.assertEqual(uncovered(paths, declared(self.PROFILES[target])), [], records[-1])


if __name__ == '__main__':
    unittest.main()
