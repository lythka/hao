"""rec-dev-ssh: what the dev Recovery gets, and that no release can carry it.
python3.14 -I -B -m unittest discover -s patches/rec-dev-ssh/tests"""
import json
from pathlib import Path
import plistlib
import runpy
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())
ENTRIES = runpy.run_path(str(TOP / 'pipeline/stages/rec-files.py'))['entries']
EXPECTED = [
    ('install', 'usr/local/hao-dev-ssh/ssh_host_ed25519_key', 'inputs/test_host_key', '0600'),
    ('install', 'usr/local/hao-dev-ssh/authorized_keys', 'inputs/test_authorized_key', '0600'),
    ('install', 'usr/local/hao-dev-ssh/sshd_config', 'src/sshd_config', '0644'),
    ('install', 'System/Library/LaunchDaemons/local.hao.dev-ssh.plist', 'src/local.hao.dev-ssh.plist', '0644'),
]


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])
        self.assertEqual(ENTRIES(P), EXPECTED)

    def test_sshd_is_key_only_and_reads_what_the_recipe_installs(self):
        conf = dict(l.split(None, 1) for l in (PATCH / 'src/sshd_config').read_text().splitlines()
                    if l.strip() and not l.startswith('#'))
        self.assertEqual(conf['PermitRootLogin'], 'prohibit-password')
        self.assertEqual(conf['PasswordAuthentication'], 'no')
        self.assertEqual(conf['KbdInteractiveAuthentication'], 'no')
        installed = {'/' + f['path'] for f in P['files']}
        self.assertIn(conf['HostKey'], installed)
        self.assertIn(conf['AuthorizedKeysFile'], installed)
        self.assertTrue(conf['PidFile'].startswith('/tmp/'))          # the system volume is read only
        job = plistlib.loads((PATCH / 'src/local.hao.dev-ssh.plist').read_bytes())
        self.assertEqual(job['ProgramArguments'][:4], ['/usr/sbin/sshd', '-D', '-f', '/usr/local/hao-dev-ssh/sshd_config'])
        self.assertTrue(job['RunAtLoad'])


class NeverInARelease(unittest.TestCase):
    def test_only_in_the_dev_recovery_set(self):
        self.assertEqual((P['pack'], P['status'], P['stage']), ('dev', 'dev', 'recovery'))
        self.assertNotIn('rec-dev-ssh', patches.names(str(TOP / 'pipeline/sets/recovery.txt')))
        dev = patches.names(str(TOP / 'pipeline/sets/dev-recovery.txt'))
        self.assertEqual(dev, patches.names(str(TOP / 'pipeline/sets/recovery.txt')) + ['rec-dev-ssh'])

    def test_a_release_installer_set_refuses_it(self):
        packs = patches.load_packs()
        bad = patches.installer_problems('dev-recovery', packs=packs, gate=False)
        self.assertIn('installer dev-recovery: rec-dev-ssh is in a dev-layer pack', bad)
        self.assertNotIn('installer dev-recovery: rec-dev-ssh is in a dev-layer pack',
                         patches.installer_problems('dev-recovery', packs=packs, gate=False, dev=True))

    def test_its_rows_are_never_published(self):
        classes = json.loads((TOP / 'pipeline/release-classes.json').read_text())['rows']
        for row in P['inputs']:
            self.assertEqual(classes[row]['class'], 'dev-local', row)


if __name__ == '__main__':
    unittest.main()
