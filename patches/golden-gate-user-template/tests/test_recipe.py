"""golden-gate-user-template: its declaration is what the removed apply.sh did. ditto -x of user-template.cpio (each
entry's mode and mtime, its AppleDouble entry's extended attributes and Finder info), Mail's eight containers left
out, chown -R 0:0, xattr -r -d com.apple.provenance and com.apple.quarantine; its refusals are preconditions; and the
pinned row (when the store has it) passes the checks apply.sh made of it: build 26B131, no symbolic link, every
container's metadata at schema 0 with the personality flag and no sandbox profile.
python3.14 -I -B -m unittest discover -s patches/golden-gate-user-template/tests"""
import json
from pathlib import Path
import plistlib
import runpy
import subprocess
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
M = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))
NL = 'Library/User Template/Non_localized/Library/'
MAIL = {'com.apple.mail', 'com.apple.mail.DiagnosticExtension', 'com.apple.mail.MailNotificationContentExtension',
        'com.apple.mail.SpotlightIndexExtension', 'com.apple.MailCacheDelete', 'com.apple.MailShareExtension',
        'com.apple.share.Mail.compose', 'com.apple.share.Mail.compose-back-to-sender'}


def row_folder():
    r = subprocess.run(['python3.14', '-I', str(TOP / 'pipeline/lock.py'), 'path',
                        str(TOP / 'pipeline/inputs/golden/26B131'), 'user_template_golden_gate'],
                       capture_output=True, text=True)
    p = Path(r.stdout.strip()) if r.returncode == 0 else None
    return p if p and (p / 'user-template.cpio').is_file() else None


class Recipe(unittest.TestCase):
    def test_no_script_and_its_refusals_are_preconditions(self):
        self.assertFalse((PATCH / 'apply.sh').exists())
        self.assertNotIn('target_step', PJ)
        self.assertEqual([(x['path'], x['present']) for x in PJ['preconditions']],
                         [(NL.rstrip('/'), True), (NL + 'Containers', False), (NL + 'Group Containers', False)])

    def test_each_file_entry_is_the_scripts_extraction(self):
        by = {f['path']: f for f in PJ['files']}
        self.assertEqual(sorted(by), [NL + 'Containers', NL + 'Group Containers', NL + 'Preferences/com.apple.chronod.plist'])
        for path, f in by.items():
            self.assertTrue(f['unpack'])
            self.assertEqual(f['source'], 'user-template.cpio!' + path)
            self.assertEqual(f['install'], {'owner': 'root:wheel',
                                            'drop_xattrs': ['com.apple.provenance', 'com.apple.quarantine']})
        self.assertEqual(set(by[NL + 'Containers']['exclude']), MAIL)

    @unittest.skipUnless(row_folder(), 'the user_template_golden_gate row is not in this store')
    def test_the_pinned_row_passes_the_scripts_checks(self):
        folder = row_folder()
        self.assertEqual(json.loads((folder / 'build.json').read_text())['build'], '26B131')
        self.assertEqual(PJ['requires']['os'], ['26B131'])
        src = M['Sources']({'user_template_golden_gate': str(folder)})
        containers = PJ['files'][0]
        files, meta, dirs, links = src.archive_tree('user_template_golden_gate', containers['path'],
                                                    containers['source'], containers['install'], containers['exclude'])
        self.assertEqual(links, {})                                        # find -type l | wc -l = 0
        names = {p.split('/')[5] for p in dirs if p.count('/') == 5}
        self.assertFalse(names & MAIL)
        self.assertEqual(len(names), 328)
        for p, data in files.items():
            if p.endswith('/.com.apple.containermanagerd.metadata.plist') and p.count('/') == 6:
                m = plistlib.loads(data)
                self.assertEqual(m['MCMMetadataSchemaVersion'], 0, p)
                self.assertIs(m['MCMMetadataInfo']['LSDataContainerPersonalityInfo'], True, p)
                self.assertNotIn('SandboxProfileData', m['MCMMetadataInfo'], p)
        for attrs in list(meta.values()) + list(dirs.values()):
            self.assertEqual(attrs['owner'], 'root:wheel')
            self.assertFalse({'com.apple.provenance', 'com.apple.quarantine'} & set(attrs.get('xattrs', {})))


if __name__ == '__main__':
    unittest.main()
