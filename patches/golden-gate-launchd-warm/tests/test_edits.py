"""The edits/ specs: the keys each job plist and launchd's job cache get, applied by the engine.
python3.14 -I -B -m unittest discover -s patches/golden-gate-launchd-warm/tests

Real inputs, skipped when unset:
  LAUNCHD_WARM_SYSTEM=PATH   a read-only 26B131 System volume (or a copy of its four files at their paths): the job
                             plists com.apple.kernelmanager_helper (2de9e533...), com.apple.mbsystemadministration
                             (34d524fb...) and com.apple.familycontrols (6248c847...), and the pristine
                             System/Library/xpc/launchd.plist (4b1277b3...); the test
                             first applies golden-gate-userspace's launchd-job-cache.json, which runs earlier in the set"""
import json
import os
from pathlib import Path
import plistlib
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
import engine   # noqa: E402
import spec as S   # noqa: E402

FILES = {f['path']: f for f in json.loads((PATCH / 'patch.json').read_text())['files']}
SPECS = {p: S.load(PATCH / f['changes']) for p, f in FILES.items()}
USERSPACE_CACHE_SPEC = S.load(TOP / 'patches/golden-gate-userspace/changes/launchd-job-cache.json')
CACHE = 'System/Library/xpc/launchd.plist'
KM = 'System/Library/LaunchDaemons/com.apple.kernelmanager_helper.plist'
MB = 'System/Library/LaunchDaemons/com.apple.mbsystemadministration.plist'
FC = 'System/Library/LaunchDaemons/com.apple.familycontrols.plist'
JOBS = (KM, MB, FC)

# Apple's jobs, key for key. kernelmanager_helper: 26B131 and Tahoe 25G332 have the same file (2de9e533...).
# mbsystemadministration: 26B131 (34d524fb...). familycontrols: 26B131 (6248c847...).
APPLE = {
    KM: {'_PanicOnCrash': {'PanicOnConsecutiveCrash': True}, 'EnablePressuredExit': True, 'EnableTransactions': True,
         'Label': 'com.apple.kernelmanager_helper', 'MachServices': {'com.apple.KernelManagementHelperServer': True},
         'POSIXSpawnType': 'Adaptive', 'ProgramArguments': ['/usr/libexec/kernelmanager_helper'],
         'StandardErrorPath': '/dev/console'},
    MB: {'EnablePressuredExit': False, 'EnableTransactions': False, 'Label': 'com.apple.mbsystemadministration',
         'MachServices': {'com.apple.mbsystemadministration': True, 'com.apple.mbsystemadministration.override': True},
         'POSIXSpawnType': 'Adaptive',
         'ProgramArguments': ['/System/Library/CoreServices/Setup Assistant.app/Contents/Resources/mbsystemadministration'],
         'UserName': 'root'},
    FC: {'EnablePressuredExit': False, 'EnableTransactions': True, 'Label': 'com.apple.familycontrols',
         'MachServices': {'com.apple.familycontrols': True, 'com.apple.familycontrols.authorizer': True},
         'ProcessType': 'Adaptive',
         'ProgramArguments': ['/System/Library/PrivateFrameworks/FamilyControls.framework/Resources/parentalcontrolsd'],
         'QueueDirectories': ['/Library/Application Support/Apple/ParentalControls/ALRHelperJobs']},
}
WARMED = {
    KM: dict(APPLE[KM], RunAtLoad=True, POSIXSpawnType='Interactive'),
    MB: dict(APPLE[MB], KeepAlive={'PathState': {'/private/var/db/.AppleSetupDone': False}}, POSIXSpawnType='Interactive'),
    FC: dict(APPLE[FC], RunAtLoad=True),
}


def synthetic_cache():
    return plistlib.dumps({'LaunchDaemons': {
        '/System/Library/LaunchDaemons/com.apple.kernelmanagerd.plist': {'Label': 'com.apple.kernelmanagerd',
                                                                         'RunAtLoad': True},
        '/' + KM: dict(APPLE[KM]),
        '/' + MB: dict(APPLE[MB]),
        '/' + FC: dict(APPLE[FC]),
        '/System/Library/LaunchAgents/com.apple.hybridsearchd.plist': {'Label': 'com.apple.hybridsearchd'}},
        'VersionNumber': 1}, fmt=plistlib.FMT_BINARY, sort_keys=False)


def keys(path):
    return [(e['args']['key'], e['args']['value']) for e in SPECS[path]['edits']]


class Declaration(unittest.TestCase):
    def test_the_jobs_and_the_cache_are_declared(self):
        self.assertEqual(set(FILES), set(JOBS) | {CACHE})
        for path, spec in SPECS.items():
            self.assertEqual(S.validate(spec), [])
            self.assertEqual(spec['path'], path)
            self.assertEqual(FILES[path]['install'], {'mode': '0644', 'owner': 'root:wheel', 'flags': ['restricted']})
            self.assertIsNone(spec['sign'])

    def test_the_cache_entries_carry_the_job_plists_keys(self):
        for path in JOBS:
            self.assertTrue(all(len(k) == 1 for k, _ in keys(path)), path)
        self.assertEqual(keys(CACHE), [(['LaunchDaemons', '/' + path] + k, v) for path in JOBS for k, v in keys(path)])

    def test_setup_service_starts_only_until_setup_is_done(self):
        set_keys = {k[0]: v for k, v in keys(MB)}
        self.assertEqual(set_keys['KeepAlive'], {'PathState': {'/private/var/db/.AppleSetupDone': False}})
        self.assertNotIn('RunAtLoad', set_keys)

    def test_parental_controls_starts_at_load_at_apples_priority(self):
        set_keys = {k[0]: v for k, v in keys(FC)}
        self.assertEqual(set_keys, {'RunAtLoad': True})   # ProcessType stays Adaptive: its start does not compete

    def apply(self, spec, data):
        return engine.apply(spec, data, repo=str(TOP))

    def test_same_bytes_synthetic_jobs_xml(self):
        for path in JOBS:
            out, _ = self.apply(SPECS[path], plistlib.dumps(APPLE[path]))
            self.assertEqual(plistlib.loads(out), WARMED[path])

    def test_same_bytes_synthetic_cache_binary_only_the_jobs_change(self):
        data = synthetic_cache()
        out, _ = self.apply(SPECS[CACHE], data)
        self.assertTrue(out.startswith(b'bplist00'))
        before, after = plistlib.loads(data), plistlib.loads(out)
        for path in JOBS:
            self.assertEqual(after['LaunchDaemons'].pop('/' + path), WARMED[path])
            before['LaunchDaemons'].pop('/' + path)
        self.assertEqual(before, after)

    @unittest.skipUnless(os.environ.get('LAUNCHD_WARM_SYSTEM'), 'set LAUNCHD_WARM_SYSTEM')
    def test_real_files_give_the_expected_outputs(self):
        system = Path(os.environ['LAUNCHD_WARM_SYSTEM'])
        for path in JOBS:
            _, record = self.apply(SPECS[path], (system / path).read_bytes())
            self.assertEqual(record['expected'], 'match', path)
        after_userspace, record = engine.apply(USERSPACE_CACHE_SPEC, (system / CACHE).read_bytes(), repo=str(TOP))
        self.assertEqual(record['expected'], 'match')
        _, record = self.apply(SPECS[CACHE], after_userspace)
        self.assertEqual(record['expected'], 'match')


if __name__ == '__main__':
    unittest.main()
