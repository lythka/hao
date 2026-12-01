"""patch.json "files" declares what the recipe installs: the launchd daemon plist and PerUserSeed/build, both files of
the recipe folder (the plist made by src/plist.sh from src/seed.zsh, build the one OS build in requires); there is no
edit spec and no script.
python3.14 -I -B -m unittest discover -s patches/golden-gate-user-seed/tests

Not declarable: what seed.zsh writes into each new account at run time (icon index, Metal trees, font registry in the
account's cache folder). Those paths hold the account's uid and the hash of its cache folder, which exist only once
the account does. The files it reads, PerUserSeed/is, metal and fonts, are declared by the three cache patches."""
import json
import plistlib
import subprocess
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
SEED = 'Library/Application Support/PerUserSeed'
PATCH_JSON = json.loads((PATCH / 'patch.json').read_text())
FILES = {f['path']: f for f in PATCH_JSON['files']}


class Declaration(unittest.TestCase):
    def test_entries_are_files_of_the_folder_root_644(self):
        self.assertEqual(sorted(FILES), [SEED + '/build', 'Library/LaunchDaemons/local.peruser-seed.plist'])
        self.assertEqual(PATCH_JSON['inputs'], [])
        self.assertNotIn('target_step', PATCH_JSON)          # no script: the overlays install the files
        self.assertFalse((PATCH / 'apply.sh').exists())
        for path, f in FILES.items():
            self.assertEqual(f['origin']['kind'], 'hao')
            self.assertEqual(f['origin']['file'], 'src/' + path.rsplit('/', 1)[1])
            self.assertNotIn('row', f['origin'])
            self.assertNotIn('edits', f)
            self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})

    def test_the_payload_folders_the_cache_patches_declare_are_the_ones_seed_zsh_reads(self):
        seed_zsh = (PATCH / 'src/seed.zsh').read_text()
        for name, folder in (('golden-gate-icon-caches', 'is'), ('golden-gate-shader-caches', 'metal'),
                             ('golden-gate-font-registry', 'fonts')):
            declared = [f['path'] for f in json.loads((TOP / 'patches' / name / 'patch.json').read_text())['files']
                        if f['path'].startswith(SEED + '/')]
            self.assertTrue(declared, name)
            self.assertTrue(all(p.startswith('%s/%s/' % (SEED, folder)) for p in declared), name)
            self.assertIn('$SEED/%s' % folder, seed_zsh)

    def test_the_daemon_is_plist_sh_of_seed_zsh(self):
        out = subprocess.run(['sh', str(PATCH / 'src/plist.sh'), str(PATCH / 'src/seed.zsh')], capture_output=True,
                             check=True).stdout
        self.assertEqual(out, (PATCH / 'src/local.peruser-seed.plist').read_bytes(),
                         'run: sh src/plist.sh src/seed.zsh > src/local.peruser-seed.plist')
        job = plistlib.loads(out)
        self.assertEqual(job['ProgramArguments'], ['/bin/zsh', '-c', (PATCH / 'src/seed.zsh').read_text()])
        self.assertEqual(job['WatchPaths'], ['/private/var/db/dslocal/nodes/Default/users'])

    def test_build_is_the_one_os_build_required(self):
        self.assertEqual(PATCH_JSON['requires']['os'], ['26B131'])
        self.assertEqual((PATCH / 'src/build').read_bytes(), b'26B131')     # as printf %s wrote the System's build


if __name__ == '__main__':
    unittest.main()
