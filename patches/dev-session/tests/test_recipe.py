"""dev-session: the declared layout, the kcpassword encoding, and no fixed secret.
python3.14 -I -B -m unittest discover -s patches/dev-session/tests"""
import json
import pathlib
import plistlib
import re
import subprocess
import sys
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PATCH.parents[1] / 'pipeline'))
import patches   # noqa: E402

SCRIPT = (PATCH / 'src/dev-session.zsh').read_text()


def reference_kcpassword(pw):
    """the reference encoder: XOR with the loginwindow key, NUL-padded to a multiple of 12, at least one NUL."""
    key = bytes([0x7D, 0x89, 0x52, 0x23, 0xD2, 0xBC, 0xDD, 0xEA, 0xA3, 0xB9, 0x1F])
    n = len(pw) + (12 - len(pw) % 12 if len(pw) % 12 else 12)
    pw = pw.ljust(n, b'\0')
    return bytes(b ^ key[i % len(key)] for i, b in enumerate(pw))


class Recipe(unittest.TestCase):
    def test_kcpassword_matches_reference(self):
        perl = re.search(r"perl -e '(.*?)' \\\n", SCRIPT, re.S).group(1)
        for pw in (b'a', b'abcdefghijk', b'abcdefghijkl', b'A1b2C3d4E5f6G7h8I9j0'):
            out = subprocess.run(['perl', '-e', perl], input=pw, capture_output=True, check=True).stdout
            self.assertEqual(out, reference_kcpassword(pw), pw)

    def test_no_fixed_password(self):
        self.assertIn('/dev/urandom', SCRIPT)
        self.assertNotRegex(SCRIPT, r'-password "[^$]')        # every -password takes the generated file

    def test_declared_layout(self):
        # no script: the overlays make the folder and install each file with its declared mode and owner
        pj = json.loads((PATCH / 'patch.json').read_text())
        self.assertFalse((PATCH / 'apply.sh').exists())
        self.assertNotIn('target_step', pj)
        self.assertEqual(patches.file_problems(str(PATCH), pj), [])
        want = {'private/var/db/hao-dev': (None, '0700'),
                'private/var/db/hao-dev/session.conf': ('row:dev_session_config', '0600'),
                'usr/local/libexec/dev-session': ('src/dev-session.zsh', '0755'),
                'Library/LaunchDaemons/dev.hao.session.plist': ('src/dev.hao.session.plist', '0644'),
                'private/var/db/.AppleSetupDone': ('src/AppleSetupDone', '0644')}
        declared = {f['path']: f for f in pj['files']}
        self.assertEqual(set(declared), set(want))
        for path, (source, mode) in want.items():
            o = declared[path]['origin']
            self.assertEqual(o['kind'], 'hao', path)
            self.assertEqual(declared[path]['install'], {'mode': mode, 'owner': 'root:wheel'}, path)
            if source is None:
                self.assertIs(o.get('folder'), True, path)
            elif source.startswith('row:'):
                self.assertEqual(o['row'], source[4:], path)
                self.assertIn(o['row'], pj['inputs'])
            else:
                self.assertEqual(o['file'], source, path)
                self.assertTrue((PATCH / source).is_file(), source)
        self.assertEqual((PATCH / 'src/AppleSetupDone').read_bytes(), b'')    # the empty marker
        plistlib.loads((PATCH / 'src/dev.hao.session.plist').read_bytes())     # well formed (was plutil -lint)

    def test_dev_pack_only(self):
        self.assertEqual(json.loads((PATCH / 'patch.json').read_text())['pack'], 'dev')


if __name__ == '__main__':
    unittest.main()
