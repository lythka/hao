"""patch.json "files" declares everything dev-access installs, from the overlays (the recipe has no script): sshd's
folder root:wheel 0700, each file from the row or src file it names, with its mode and owner.
python3.14 -I -B -m unittest discover -s patches/dev-access/tests"""
import json
import plistlib
from pathlib import Path
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PATCH.parents[1] / 'pipeline'))
import patches   # noqa: E402

PJ = json.loads((PATCH / 'patch.json').read_text())
T = 'private/var/root/.testssh'
# what the recipe installs: path -> (source, mode); the folder is None
WANT = {T: (None, '0700'),
        T + '/ssh_host_ed25519_key': ('row:test_host_key', '0600'),
        T + '/authorized_keys': ('row:test_authorized_key', '0600'),
        T + '/sshd_config': ('src/sshd_config', '0644'),
        T + '/screensharing-users': ('row:screensharing_users', '0600'),
        'Library/LaunchDaemons/local.testssh.plist': ('src/local.testssh.plist', '0644'),
        'Library/LaunchDaemons/dev.hao.screensharing.plist': ('src/dev.hao.screensharing.plist', '0644')}


class Declaration(unittest.TestCase):
    def test_no_script(self):
        self.assertFalse((PATCH / 'apply.sh').exists())
        self.assertNotIn('target_step', PJ)
        self.assertEqual(patches.file_problems(str(PATCH), PJ), [])
        self.assertEqual(patches.target_step_problems(str(PATCH), PJ), [])

    def test_every_installed_path_is_declared_from_its_source(self):
        declared = {f['path']: f for f in PJ['files']}
        self.assertEqual(set(declared), set(WANT))
        for path, (source, mode) in WANT.items():
            f = declared[path]
            o = f['origin']
            self.assertEqual(o['kind'], 'hao', path)
            self.assertEqual(f['install'], {'mode': mode, 'owner': 'root:wheel'}, path)
            if source is None:
                self.assertIs(o.get('folder'), True, path)
            elif source.startswith('row:'):
                self.assertEqual(o['row'], source[4:], path)
                self.assertIn(o['row'], PJ['inputs'])
            else:
                self.assertEqual(o['file'], source, path)
                self.assertTrue((PATCH / source).is_file(), source)
        self.assertEqual({f['origin']['row'] for f in PJ['files'] if 'row' in f['origin']}, set(PJ['inputs']))
        self.assertEqual({'src/' + p.name for p in (PATCH / 'src').iterdir()},
                         {f['origin']['file'] for f in PJ['files'] if 'file' in f['origin']})


class ScreenSharing(unittest.TestCase):
    def test_a_system_job_at_every_boot_for_the_listed_accounts(self):
        job = plistlib.loads((PATCH / 'src/dev.hao.screensharing.plist').read_bytes())
        self.assertEqual(job['Label'], 'dev.hao.screensharing')
        self.assertTrue(job['RunAtLoad'])
        for key in ('LimitLoadToSessionType', 'UserName', 'KeepAlive'):
            self.assertNotIn(key, job)          # system domain, once per boot: before Setup Assistant and any login
        script = job['ProgramArguments'][2]
        self.assertEqual(job['ProgramArguments'][:2], ['/bin/sh', '-c'])
        self.assertIn('for u in $(/bin/cat $U)', script)
        self.assertIn('-append $G GroupMembership $u', script)   # by name: works before the account exists
        self.assertIn('U=/private/var/root/.testssh/screensharing-users', script)
        self.assertIn('G=/Groups/com.apple.access_screensharing', script)
        self.assertIn('launchctl enable system/com.apple.screensharing', script)
        self.assertIn('launchctl bootstrap system /System/Library/LaunchDaemons/com.apple.screensharing.plist', script)
        self.assertNotIn('kickstart', script)   # ARD's kickstart needs an arm64e-only Perl bridge; plain Screen Sharing


if __name__ == '__main__':
    unittest.main()
