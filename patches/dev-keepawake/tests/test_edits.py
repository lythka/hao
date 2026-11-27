"""patch.json "files" declares the two LaunchDaemons from src/, root 644, and they are system jobs that run at load.
python3.14 -I -B -m unittest discover -s patches/dev-keepawake/tests"""
import json
from pathlib import Path
import plistlib
import unittest

PATCH = Path(__file__).resolve().parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())


class Declaration(unittest.TestCase):
    def test_every_file_is_declared_from_src_root_644(self):
        self.assertNotIn('target_step', PJ)                 # no script: the overlays install the files
        self.assertFalse((PATCH / 'apply.sh').exists())
        names = {'dev.hao.keepawake.plist', 'dev.hao.power.plist'}
        self.assertEqual({f['path'] for f in PJ['files']}, {'Library/LaunchDaemons/' + n for n in names})
        for f in PJ['files']:
            self.assertEqual(f['origin']['file'], 'src/' + Path(f['path']).name)
            self.assertTrue((PATCH / f['origin']['file']).is_file())
            self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})

    def test_daemons_run_at_load_without_a_user(self):
        for name in ('dev.hao.keepawake.plist', 'dev.hao.power.plist'):
            job = plistlib.loads((PATCH / 'src' / name).read_bytes())
            self.assertEqual(job['Label'] + '.plist', name)
            self.assertTrue(job['RunAtLoad'])
            self.assertNotIn('LimitLoadToSessionType', job)   # system domain: before Setup Assistant and any login
            self.assertNotIn('UserName', job)
        self.assertTrue(plistlib.loads((PATCH / 'src/dev.hao.keepawake.plist').read_bytes())['KeepAlive'])
        power = plistlib.loads((PATCH / 'src/dev.hao.power.plist').read_bytes())['ProgramArguments'][2]
        for setting in ('sleep 0', 'displaysleep 0', 'disksleep 0', 'standby 0', 'autopoweroff 0', 'powernap 0', 'womp 1',
                        'disablesleep 1', 'loginWindowIdleTime -int 0'):
            self.assertIn(setting, power)


if __name__ == '__main__':
    unittest.main()
