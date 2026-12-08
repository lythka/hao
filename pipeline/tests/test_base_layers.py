"""Nothing is put on the target that no recipe and no documented base layer declares.
python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers

What it can see: the operations of OCLP's hardware overlay (profiles/*.json) and, with the store, each file of the pinned
overlay; the files recorded builds put on the EFI partition (base-layers/efi-*.txt, names only) and, with the store,
every newer build record; and the target paths written out in the assembler's stages, the layers' names and the Tahoe
roots, against docs/base-layers.md. It reads code and records, not an image: a path a script builds at run time, or a
file a program it calls writes, is seen only once it is in a build record. Each recipe's target_step "writes" is the rule
for what its step does."""
import glob
import json
from pathlib import Path
import re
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


class Hardware(unittest.TestCase):
    """OCLP's hardware overlay (src/host-tools/oclp-hardware): each operation belongs to the recipe of its pack."""
    PROFILE = json.loads((TOP / 'src/host-tools/oclp-hardware/profiles/mbp92.json').read_text())
    # what installer.py writes with every overlay, beside the profile's operations
    ALWAYS = {'private/etc/rc.server', 'System/Library/CoreServices/OpenCore-Legacy-Patcher.plist', 'Library/Relocated Extensions'}

    def setUp(self):
        self.packs = P['load_packs']()
        self.files = {}                 # pack -> [(path, tree)]
        for name in P['generate'](str(TOP / 'pipeline/profiles/beta-v0.0.1.json')):
            p = json.loads((TOP / 'patches' / name / 'patch.json').read_text())
            for f in p.get('files', []):
                if f.get('layer') == 'hardware':
                    self.files.setdefault(p['pack'], []).append((f['path'], bool(f.get('tree')), f))

    def pack_of(self, patchset):
        return next(n for n, p in self.packs.items() if patchset in p.get('oclp_patchsets', []) and p.get('layer') == 'platform')

    def test_every_operation_is_declared_by_its_pack_and_nothing_else(self):
        used = set()
        for e in self.PROFILE['entries']:
            dest = e['destination'].lstrip('/')
            mine = [p for p, tree, _ in self.files.get(self.pack_of(e['patch']), [])
                    if p == dest or (e['operation'].startswith('Merge') and p.startswith(dest + '/'))]
            self.assertTrue(mine, '%s (%s) is not declared' % (dest, e['patch']))
            used.update(mine)
        self.assertEqual({p for files in self.files.values() for p, _, _ in files} - used, self.ALWAYS)

    def test_the_installer_writes_nothing_else_of_its_own(self):
        text = (TOP / 'src/host-tools/oclp-hardware/lib/installer.py').read_text()
        body = text[text.index('def apply('):]
        self.assertEqual(body.count("data/'"), 1)                                # private/etc/rc.server
        self.assertEqual(body.count("system/'"), 1)                              # OpenCore-Legacy-Patcher.plist
        self.assertIn("data/'private/etc/rc.server'", body)

    def test_every_file_of_the_pinned_overlay_is_declared(self):
        row = [l for l in (TOP / 'pipeline/inputs/25G342/oclp_hardware').read_text().splitlines() if not l.startswith('#')]
        artifact = TOP / row[0].split()[1]
        if not (artifact / 'install-map.json').is_file():
            self.skipTest('the overlay (row oclp_hardware) is not in this checkout\'s store')
        for e in json.loads((artifact / 'install-map.json').read_text())['entries']:
            root, dest = artifact / 'payload' / e['support_package_relative_path'], e['destination'].lstrip('/')
            paths = [dest] if root.is_file() else [dest + '/' + str(p.relative_to(root)) for p in root.rglob('*')
                                                   if p.is_symlink() or p.is_file()]
            self.assertEqual(uncovered(paths, self.files[self.pack_of(e['patch'])]), [], e['patch'])


class Documented(unittest.TestCase):
    """docs/base-layers.md against the stages and the donors: what is put on the image that no recipe declares."""
    DOC = (TOP / 'docs/base-layers.md').read_text()
    DONORS = json.loads((TOP / 'src/host-tools/tahoe-donors/recipes/intel-donors.json').read_text())
    # words of the stages that look like target paths and are not written by them
    READ = {'System/Library/KernelCollections', 'System/Library/KernelCollections/BootKernelExtensions.kc'}

    def roots(self):
        table = self.DOC.split('### Tahoe native roots', 1)[1].split('\n## ', 1)[0]
        return re.findall(r'^\| `([^`]+)` \| \S', table, re.M), table

    def test_every_layer_of_the_assembler_is_known(self):
        text = (TOP / 'pipeline/stages/golden-image.py').read_text()
        layers = re.findall(r"^    \('([a-z-]+)', '", text[text.index('LAYERS = ['):], re.M)
        self.assertEqual(layers, ['layout', 'golden-system', 'group-volumes', 'golden-finalize', 'boot-and-esp', 'hardware',
                                  'recipes', 'cache-build', 'cache-install', 'snapshot', 'posts', 'efi-bundle'],
                         'a new layer needs docs/base-layers.md or recipes that declare its files')
        steps = re.findall(r"echo 'STEP ([a-z0-9-]+)'", (TOP / 'pipeline/stages/golden-pristine.sh').read_text())
        self.assertEqual(steps, ['golden-system', 'golden-data', 'golden-firmlinks', 'tahoe-extensions', 'intel-kdk',
                                 'darwin27-kernel-file', 'tahoe-native'])

    def test_every_target_path_the_stages_name_is_documented_or_declared(self):
        files = declared('beta-v0.0.1')
        image = (TOP / 'pipeline/stages/golden-image.py').read_text()
        named = {x for x in re.findall(r"'([A-Za-z.][A-Za-z0-9_./ -]*)'", image)
                 if re.match(r'(System|Library|private|usr|boot|cryptex1)/|\.(root_uuid|disk_label|Spotlight)', x)}
        named |= set(re.findall(r'"\$(?:SYSTEM|DATA)/([^"$]+)"', (TOP / 'pipeline/stages/golden-pristine.sh').read_text()))
        self.assertGreater(len(named), 10)
        missing = [p for p in sorted(named - self.READ) if '`%s`' % p not in self.DOC and uncovered([p], files)
                   and not any(f.startswith(p + '/') for f, _, _ in files)]
        self.assertEqual(missing, [])

    def test_the_native_roots_are_the_donors(self):
        listed, table = self.roots()
        self.assertEqual(len(listed), len(set(listed)))
        wanted = self.DONORS['system_roots'] + [c['path'] for c in self.DONORS['cache_images']]
        kept = [r for r in self.DONORS['system_roots'] if '`%s`' % r.split('/')[-1] in table.split('so they stay 27', 1)[1]]
        self.assertEqual(sorted(listed + kept), sorted(wanted))

    def test_the_pinned_donor_has_exactly_these_roots(self):
        row = (TOP / 'pipeline/inputs/golden/26B131/tahoe_native_donors').read_text().splitlines()[-1]
        manifest = TOP / row.split()[1] / 'manifest.json'
        if not manifest.is_file():
            self.skipTest('row tahoe_native_donors is not in this checkout\'s store')
        listed, _ = self.roots()
        paths = [e['path'] for e in json.loads(manifest.read_text())['entries'] if e['path'] != 'usr/bin/kmutil']   # a build tool
        self.assertEqual([p for p in paths if not any(p == r or p.startswith(r + '/') or r.startswith(p + '/') for r in listed)], [])
        self.assertEqual([r for r in listed if not any(p == r or p.startswith(r + '/') for p in paths)], [])


class FixTable(unittest.TestCase):
    def test_every_shipping_recipe_is_in_the_fix_table(self):
        table = (TOP / 'docs/progress.md').read_text().split('## Fixes', 1)[1]
        ships = set(P['names'](str(TOP / 'pipeline/sets/recovery.txt')))
        for f in (TOP / 'pipeline/profiles').glob('*.json'):
            if json.loads(f.read_text()).get('release'):
                ships.update(P['generate'](str(f)))
        self.assertEqual(sorted(n for n in ships if '`%s`' % n not in table), [])
        named = set(re.findall(r'`((?:golden-gate|oclp|rec|opencore|hao|generic)-[a-z0-9-]+)`', table))
        self.assertEqual(sorted(n for n in named if not (TOP / 'patches' / n).is_dir()), [])


if __name__ == '__main__':
    unittest.main()
