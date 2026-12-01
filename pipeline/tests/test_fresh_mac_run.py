"""pipeline/fresh-mac-run with a fake VM: the share, the result read from a guest's output, the pass rule."""
from pathlib import Path
import json
import os
import runpy
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
F = runpy.run_path(str(TOP / 'pipeline' / 'fresh-mac-run'))

EVENTS = [
    dict(ev='run.start', t=0.0, text='hao create-installer'),
    dict(ev='item', t=2.0, text='release.json signed'),
    dict(ev='step.start', t=10.0, step='Download', index=1, of=3),
    dict(ev='fetch.ok', t=40.0, name='OpenCore-1.0.5-RELEASE.zip'),
    dict(ev='step.start', t=100.0, step='Prepare packs', index=2, of=3),
    dict(ev='command', t=101.0, argv=['/py', '-I', '/x/pipeline/place', 'r.json', 'cache']),
    dict(ev='command', t=110.0, argv=['/py', '-I', '/x/pipeline/make-on-mac', 'r.json']),
    dict(ev='command', t=900.0, argv=['/py', '-I', '/x/pipeline/place', 'r.json', 'cache']),
    dict(ev='step.start', t=1000.0, step='Write the USB installer', index=3, of=3),
    dict(ev='stick.written', t=1290.0, stick={}),
    dict(ev='run.end', t=1300.0, ok=True, text='USB installer image written', seconds=1300.0),
]


def guest_output(out, events=EVENTS, rc=0, commit='c' * 40, stick='ab' * 32, backend=(), err='',
                 served=('hao', 'release.json', 'SHA256SUMS', 'hao-v0.0.1-beta.2.tar')):
    """What the guest job leaves in share/out: release-test's record, typescript and output, hao's log."""
    out.mkdir(parents=True, exist_ok=True)
    (out / 'user-logs').mkdir(exist_ok=True)
    (out / 'user-logs' / 'create-installer-20261127-100000.json').write_text(json.dumps(
        dict(command='create-installer', argv=[], hao='x', events=list(events))))
    (out / 'terminal.log').write_text('\n'.join(backend) + '\n')
    (out / 'release-test.out').write_text(err)
    (out / 'create-installer.rc').write_text('%d\n' % rc)
    test = dict(rc=rc, command='curl -fsSL http://127.0.0.1:5/hao | HAO_RELEASE_BASE=http://127.0.0.1:5 sh -s -- '
                'create-installer', served=list(served))
    if stick:
        test['image'] = dict(path='stick.img', size=64000000000, sha256=stick)
        (out / 'stick.stat').write_text('64000000000 62000000\n')
    (out / 'release-test.json').write_text(json.dumps(test))
    if commit:
        (out / 'commit').write_text(commit + '\n')
    (out / 'user.log').write_text('')
    (out / 'logs').mkdir(exist_ok=True)
    (out / 'stages.txt').write_text('100 job-start\n104 release-test-start\n1500 release-test-end rc=%d\n'
                                    '1502 job-end rc=%d\n' % (rc, rc))
    (out / 'done').write_text('%d\n' % rc)


class Stages(unittest.TestCase):
    def test_steps_and_commands_from_the_event_log(self):
        stages = F['installer_stages'](EVENTS)
        self.assertEqual(stages, [['preflight and setup', 10.0], ['step: Download', 90.0],
                                  ['step: Prepare packs', 900.0], ['  place', 9.0], ['  make-on-mac', 790.0],
                                  ['  place', 100.0], ['step: Write the USB installer', 300.0]])

    def test_a_stopped_run_ends_at_its_last_event(self):
        events = EVENTS[:6] + [dict(ev='run.end', t=150.0, ok=False, what='making the inputs failed')]
        self.assertEqual(F['installer_stages'](events)[-2:], [['step: Prepare packs', 50.0], ['  place', 49.0]])

    def test_guest_stages(self):
        with tempfile.TemporaryDirectory() as d:
            guest_output(Path(d))
            self.assertEqual(F['guest_stages'](Path(d) / 'stages.txt'),
                             [['release-test', 1396, 0], ['job', 1402, 0]])


class Result(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.out = Path(self.d.name) / 'out'

    def tearDown(self):
        self.d.cleanup()

    def result(self, **kw):
        guest_output(self.out, **kw)
        r = F['collect'](self.out, dict(commit='c' * 40))
        return r, F['verdict'](r)

    def test_a_clean_run_passes(self):
        r, (passed, why) = self.result()
        self.assertTrue(passed, why)
        self.assertEqual(r['stick_sha256'], 'ab' * 32)
        self.assertEqual(r['stick_allocated_bytes'], 62000000 * 512)
        self.assertEqual(r['seconds'], 1402)
        self.assertEqual(r['mirror_misses'], [])
        self.assertEqual(r['rc'], 0)
        self.assertIn('make-on-mac', json.dumps(r['stages']['create_installer']))

    def test_a_release_not_read_from_the_local_serve_fails(self):
        r, (passed, why) = self.result(served=('hao',))
        self.assertFalse(passed)
        self.assertIn('release.json was not read from the staged release', why)

    def test_a_mirror_miss_fails_the_run(self):
        r, (passed, why) = self.result(err='mirror miss UniversalMac_27.2.1_26B131_Restore.ipsw ' + '0' * 64 + '\n')
        self.assertFalse(passed)
        self.assertEqual(len(r['mirror_misses']), 1)
        self.assertIn('1 mirror misses', why)

    def test_a_failed_fetch_from_the_mirror_is_a_miss(self):
        events = EVENTS[:4] + [dict(ev='fetch.mirror-failed', t=41.0, name='x', url='u', error='404')] + EVENTS[4:]
        r, (passed, _) = self.result(events=events)
        self.assertFalse(passed)

    def test_a_nonzero_exit_fails(self):
        events = EVENTS[:5] + [dict(ev='run.end', t=150.0, ok=False, what='making the inputs failed', why='w',
                                    cause='c')]
        r, (passed, why) = self.result(events=events, rc=1, stick=None)
        self.assertFalse(passed)
        self.assertEqual(r['stopped']['what'], 'making the inputs failed')
        self.assertIn("the README's command exited 1", why)
        self.assertIn('no stick was written and hashed', why)

    def test_a_kit_of_another_commit_fails(self):
        r, (passed, why) = self.result(commit='d' * 40)
        self.assertFalse(passed)
        self.assertIn("the release's kit is from %s, not %s" % ('d' * 40, 'c' * 40), why)

    def test_nothing_from_the_guest_fails(self):
        r = F['collect'](self.out, dict(commit='c' * 40))
        passed, why = F['verdict'](r)
        self.assertFalse(passed)
        self.assertIsNone(r['rc'])


def release_dir(path, signed=True, version='v0.0.1-beta.2'):
    """A staged release as release-cut --stage writes it."""
    path.mkdir(parents=True)
    for name in F['RELEASE_FILES'] + (F['SIGNATURE_FILES'] if signed else ()):
        (path / name).write_text('%s\n' % name)
    tar = 'hao-%s.tar' % version
    (path / 'release.json').write_text(json.dumps(dict(version=version, release=version,
                                                       bundle=dict(file=tar, size=3, sha256='0' * 64))))
    (path / tar).write_bytes(b'tar')
    (path / 'stray.txt').write_text('not a release file')
    return path


class Share(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.root = Path(self.d.name).resolve()
        self.head = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=TOP, capture_output=True,
                                   text=True).stdout.strip()

    def tearDown(self):
        self.d.cleanup()

    def test_the_share_holds_the_staged_release_and_release_test(self):
        # no clone and no HAO_BOOTSTRAP_FILES (nothing reads it): the README's command runs against the staged
        # release, served by release-test on the guest's loopback
        rel = release_dir(self.root / 'release')
        share = self.root / 'share'
        info = F['prepare_share'](share, rel, self.head, TOP,
                                  dict(COMMIT=self.head, MIRROR='http://192.168.64.1:8765', MODEL='MacBookPro9,2',
                                       GUSER='tester', GPY='/usr/local/bin/python3.14'))
        self.assertEqual(sorted(p.name for p in (share / 'in/release').iterdir()),
                         sorted(F['RELEASE_FILES'] + F['SIGNATURE_FILES'] + ('hao-v0.0.1-beta.2.tar',)))
        self.assertFalse((share / 'in/hao-patcher.bundle').exists())
        self.assertEqual(info['version'], 'v0.0.1-beta.2')
        self.assertEqual(info['release_sha256'], F['sha256'](rel / 'release.json'))
        self.assertEqual((share / 'in/release-test').read_text(), (TOP / 'pipeline/release-test').read_text())
        params = (share / 'in/params').read_text()
        self.assertIn('VERSION=v0.0.1-beta.2\n', params)
        self.assertIn('MIRROR=http://192.168.64.1:8765\n', params)
        self.assertTrue((share / 'out').is_dir())
        user = (share / 'in/user.sh').read_text()
        self.assertIn('HAO_MIRROR="$MIRROR" HAO_MIRROR_STRICT=1 "$GPY" -I -B "$I/release-test" local "$I/release"', user)
        self.assertIn('hao-$VERSION/kit/pipeline/SOURCE_COMMIT', user)
        for gone in ('HAO_BOOTSTRAP_FILES', 'git clone', 'candidate-keys'):
            self.assertNotIn(gone, user)
        self.assertIn('su -l "$GUSER"', (share / 'in/job.sh').read_text())
        for script in ('user.sh', 'job.sh'):
            subprocess.run(['sh', '-n', str(share / 'in' / script)], check=True)
        F['prepare_share'](share, rel, self.head, TOP, {})          # made again over a read-only in/

    def test_an_unsigned_release_goes_without_signatures(self):
        share = self.root / 'share'
        F['prepare_share'](share, release_dir(self.root / 'release', signed=False), self.head, TOP, {})
        self.assertEqual(sorted(p.name for p in (share / 'in/release').iterdir()),
                         ['SHA256SUMS', 'hao', 'hao-v0.0.1-beta.2.tar', 'release.json'])

    def test_a_stage_without_its_files_is_refused(self):
        for name in ('SHA256SUMS', 'hao', 'hao-v0.0.1-beta.2.tar'):
            rel = release_dir(self.root / name / 'release', signed=False)
            (rel / name).unlink()
            with self.assertRaises(SystemExit):
                F['prepare_share'](self.root / name / 'share', rel, self.head, TOP, {})

    def test_reset_removes_earlier_work(self):
        cmd = F['reset_command']('tester')
        home = '/'.join(('', 'Users', 'tester'))
        self.assertIn(home + '/e2e', cmd)
        self.assertIn(home + '/stick.img', cmd)
        self.assertIn('launchctl bootout system/$l', cmd)
        self.assertNotIn('Python.framework', cmd)
        subprocess.run(['sh', '-n', '-c', cmd], check=True)
        with self.assertRaises(SystemExit):
            F['reset_command']('tester; rm -rf /')


class FakeVM:
    def __init__(self, share_out=None, **guest):
        self.calls, self.guest, self.up = [], guest, False

    def running(self):
        return self.up

    def start(self, share):
        self.calls.append(('start', str(share)))
        self.up, self.share = True, Path(share)
        return 0

    def exec(self, cmd, timeout=600):
        self.calls.append(('exec', cmd.split()[0]))
        if 'RESET-OK' in cmd:
            return 0, 'RESET-OK free_kb=1\n'
        if 'bootstrap' in cmd:
            guest_output(self.share / 'out', **self.guest)
            return 0, 'JOB-STARTED\n'
        return 0, 'JOB-OUT\n'

    def stop(self):
        self.calls.append(('stop',))
        self.up = False
        return 0


class Run(unittest.TestCase):
    """main() end to end: a real git commit (this checkout's HEAD), a fake mirror and a fake VM."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.root = Path(self.d.name).resolve()
        self.rel = release_dir(self.root / 'release')
        self.head = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=TOP, capture_output=True,
                                   text=True).stdout.strip()
        self.lines = ['%s 5 https://example.invalid/dss_shim.dylib dss_shim.dylib' % ('1' * 64),
                      '%s 9 https://example.invalid/kdk.dmg KDK.dmg' % ('2' * 64)]
        self.patch = {}

    def tearDown(self):
        self.d.cleanup()

    def main(self, vm, have=None, *extra):
        have = set(have if have is not None else (l.split()[0] for l in self.lines))
        self.filled = []

        def fill(cmd, input=None, **kw):
            self.filled.append((cmd, input))
            have.update(l.split()[0] for l in input.splitlines())
        out = self.root / 'out'
        rc = F['main']([str(self.rel), self.head, '--out', str(out), '--vm', str(self.root / 'vm'), *extra],
                       vm=vm, store=self.root, check=lambda url, h: h in have, run=fill,
                       needs=lambda release: self.lines)
        return rc, json.loads((out / 'fresh-mac.json').read_text())

    def test_a_passing_run(self):
        vm = FakeVM(commit=self.head)
        rc, r = self.main(vm)
        self.assertEqual(rc, 0, r.get('reasons'))
        self.assertTrue(r['passed'])
        self.assertEqual(r['commit'], self.head)
        self.assertEqual(r['release_sha256'], F['sha256'](self.rel / 'release.json'))
        self.assertEqual(vm.calls[0][0], 'start')
        self.assertEqual(vm.calls[-1], ('stop',))
        self.assertFalse(vm.up)
        for key in ('seconds', 'stages', 'mirror_misses', 'stick_sha256', 'stick_allocated_bytes', 'logs'):
            self.assertIn(key, r)
        self.assertTrue(os.access(Path(r['share']) / 'in/params', os.W_OK))     # removable again

    def test_a_failing_guest_still_stops_the_vm(self):
        vm = FakeVM(commit=self.head, rc=1, stick=None)
        rc, r = self.main(vm)
        self.assertEqual(rc, 1)
        self.assertFalse(r['passed'])
        self.assertEqual(vm.calls[-1], ('stop',))

    def test_a_mirror_without_the_files_stops_before_the_vm(self):
        vm = FakeVM(commit=self.head)
        rc, r = self.main(vm, have=())
        self.assertEqual(rc, 1)
        self.assertEqual(vm.calls, [])
        self.assertEqual(len(r['mirror_missing']), 2)

    def test_missing_files_are_filled_before_the_vm_starts(self):
        vm = FakeVM(commit=self.head)
        rc, r = self.main(vm, set(), '--mirror-fill', '/bin/false')
        self.assertEqual(rc, 0, r.get('reasons'))
        self.assertEqual(r['mirror_filled'], ['dss_shim.dylib', 'KDK.dmg'])
        self.assertEqual(self.filled[0][0], ['/bin/false', 'fill', '-', '--from', str(self.rel)])
        self.assertEqual(vm.calls[0][0], 'start')

    def test_a_file_without_an_origin_is_not_filled(self):
        self.lines.append('%s 3 ? unknown.bin' % ('3' * 64))
        vm = FakeVM(commit=self.head)
        rc, r = self.main(vm, set(), '--mirror-fill', '/bin/false')
        self.assertEqual(rc, 1)
        self.assertNotIn('unknown.bin', self.filled[0][1])
        self.assertEqual([l.split()[-1] for l in r['mirror_missing']], ['unknown.bin'])
        self.assertEqual(vm.calls, [])

    def test_a_running_vm_is_left_alone(self):
        vm = FakeVM(commit=self.head)
        vm.up = True
        rc, r = self.main(vm)
        self.assertEqual(rc, 1)
        self.assertEqual(vm.calls, [])


if __name__ == '__main__':
    unittest.main()
