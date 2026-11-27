"""patch.json "files" declares what the recipe installs, and the job runs the installed tool on App Store changes.
python3.14 -I -B -m unittest discover -s patches/golden-gate-appstore-slices/tests"""
import json
import pathlib
import plistlib
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
JOB = plistlib.loads((PATCH / 'src/org.hao.slice-guard.plist').read_bytes())
TOOL = 'usr/local/libexec/hao-slice-guard'
PLIST = 'Library/LaunchDaemons/org.hao.slice-guard.plist'


class Recipe(unittest.TestCase):
    def test_declares_the_tool_and_the_job(self):
        self.assertNotIn('target_step', PJ)                         # no script: the overlays install both files
        self.assertFalse((PATCH / 'apply.sh').exists())
        files = {f['path']: f for f in PJ['files']}
        self.assertEqual(set(files), {TOOL, PLIST})
        tool, job = files[TOOL], files[PLIST]
        self.assertEqual((tool['origin']['kind'], tool['origin']['row'], tool['source']),
                         ('hao', 'appstore_slice_guard', 'hao-slice-guard'))
        self.assertEqual(tool['install'], {'mode': '0755', 'owner': 'root:wheel'})
        self.assertEqual((job['origin']['kind'], job['origin']['file']), ('hao', 'src/org.hao.slice-guard.plist'))
        self.assertTrue((PATCH / job['origin']['file']).is_file())
        self.assertEqual(job['install'], {'mode': '0644', 'owner': 'root:wheel'})
        self.assertEqual(PJ['inputs'], ['appstore_slice_guard'])

    def test_the_job_runs_the_installed_tool_on_app_changes(self):
        self.assertEqual(JOB['Label'], 'org.hao.slice-guard')
        self.assertEqual(JOB['ProgramArguments'][0], '/' + TOOL)
        self.assertEqual(JOB['WatchPaths'], ['/Applications'])
        self.assertLessEqual(JOB['StartInterval'], 3600)            # in-place updates do not change /Applications
        self.assertEqual(JOB['ProcessType'], 'Background')
        self.assertNotIn('RunAtLoad', JOB)                          # nothing at boot: boot speed


if __name__ == '__main__':
    unittest.main()
