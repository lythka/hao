"""Native phases run on the x86_64 target: packets are deterministic, results replay, Rosetta is refused."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE / 'src'))
from dyld_rebuild.exports import Refusal
from dyld_rebuild.metadata_expand import PENDING, execute, main, native_host, pending
from dyld_rebuild.runtime_capture import capture

TARGET = HERE / 'tools/metadata-target-runner'
LOCAL = HERE / 'tools/metadata-local-runner'
X86 = dict(os_build='26B131', machine='x86_64', arm64_hardware='0', translated='0')
ARM = dict(os_build='26B131', machine='arm64', arm64_hardware='1', translated='0')
WORKER = ('#!/bin/sh\n'
          'while IFS= read -r line; do printf \'{"name":"%s"}\\n\' "$line"; done\n'
          'echo "worker diagnostic" >&2\n'
          'printf \'{"complete":true}\\n\'\n')


def apple_silicon():
    result = subprocess.run(['sysctl', '-n', 'hw.optional.arm64'], capture_output=True, text=True)
    return result.stdout.strip() == '1'


class TargetRunnerTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.root = Path(self.folder.name)
        self.bundle = self.root / 'bundle'
        self.bundle.mkdir()
        self.worker(WORKER)
        (self.bundle / 'names.tsv').write_text('@type 1 Si\n@type 2 SS\n')
        self.exchange = self.root / 'exchange'

    def tearDown(self):
        self.folder.cleanup()

    def worker(self, text):
        path = self.bundle / 'swift-capture'
        path.write_text(text)
        path.chmod(0o755)

    def run_runner(self, phase='capture', **env):
        environment = {k: v for k, v in os.environ.items() if not k.startswith('METADATA_TARGET_')}
        environment.update(env)
        return subprocess.run([sys.executable, '-I', str(TARGET), phase, str(self.bundle)],
                              capture_output=True, text=True, env=environment)

    def on_target(self, identity):
        """Run the only packet as the target would, then give its result the target's identity."""
        packet, = [p for p in self.exchange.iterdir() if p.is_dir() and not p.name.endswith('.result')]
        subprocess.run(['sh', str(packet / 'run.sh')], check=True)
        result = self.exchange / (packet.name + '.result')
        (result / 'identity.json').write_text(json.dumps(identity))
        return packet

    def test_deferred_packet_is_pending_then_replays_the_target_result(self):
        first = self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.assertEqual(first.returncode, PENDING)
        self.assertIn('run.sh', first.stderr)
        packets = sorted(p.name for p in self.exchange.iterdir())
        self.assertEqual(len(packets), 1)
        self.assertEqual(self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange)).returncode, PENDING)
        self.assertEqual(sorted(p.name for p in self.exchange.iterdir()), packets, 'same inputs, same packet')
        packet = self.on_target(X86)
        record = json.loads((packet / 'packet.json').read_text())
        self.assertEqual(sorted(record['files']), ['names.tsv', 'swift-capture'])
        done = self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, '{"name":"@type 1 Si"}\n{"name":"@type 2 SS"}\n{"complete":true}\n')
        self.assertIn('worker diagnostic', done.stderr)
        host = json.loads((self.bundle / 'runner.json').read_text())
        self.assertEqual((host['adapter'], host['machine'], host['packet']), ('target', 'x86_64', packet.name))

    def test_rosetta_result_is_refused_unless_allowed_for_development(self):
        self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.on_target(ARM)
        refused = self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.assertEqual(refused.returncode, 77)
        self.assertEqual(refused.stdout, '')
        self.assertIn('Rosetta', refused.stderr)
        allowed = self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange), METADATA_TARGET_ALLOW_ROSETTA='1')
        self.assertEqual(allowed.returncode, 0)

    def test_worker_signal_is_returned_for_the_capture_restart(self):
        self.worker('#!/bin/sh\nprintf \'{"constructor_begin":2}\\n\'\nkill -SEGV $$\n')
        self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.on_target(X86)
        faulted = self.run_runner(METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.assertEqual(faulted.returncode, 128 + 11)
        self.assertEqual(json.loads(faulted.stdout), {'constructor_begin': 2})

    def test_environment_is_part_of_the_packet_and_validated(self):
        self.run_runner('capture', METADATA_TARGET_EXCHANGE=str(self.exchange))
        self.run_runner('capture', METADATA_TARGET_EXCHANGE=str(self.exchange), METADATA_TARGET_ENV='REPLAY_CONTINUE=1')
        self.assertEqual(len(list(self.exchange.iterdir())), 2)
        bad = self.run_runner('capture', METADATA_TARGET_EXCHANGE=str(self.exchange),
                              METADATA_TARGET_ENV='X=$(reboot)')
        self.assertEqual(bad.returncode, 2)
        self.assertEqual(self.run_runner('capture').returncode, 2, 'a transport is required')

    def test_ssh_transport_sends_runs_and_fetches_in_one_call(self):
        ssh = self.root / 'fake-ssh'
        ssh.write_text('#!/bin/sh\nexec /bin/sh -c "$1"\n')    # runs its last argument "on the target"
        ssh.chmod(0o755)
        remote = self.root / 'remote'
        done = self.run_runner(METADATA_TARGET_SSH=str(ssh), METADATA_TARGET_REMOTE=str(remote),
                               METADATA_TARGET_ALLOW_ROSETTA='1')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(json.loads(done.stdout.splitlines()[-1]), {'complete': True})
        self.assertEqual(list(remote.iterdir()), [], 'the target folder is cleaned')
        self.assertTrue((self.bundle / 'runner.json').is_file())

    def test_capture_restart_works_through_deferred_rounds(self):
        worker = self.root / 'worker'
        worker.mkdir()
        (worker / 'swift-capture').write_text(WORKER)
        (worker / 'swift-capture').chmod(0o755)
        (worker / 'names.tsv').write_text('@cache\tuuid\n@type\t1\tSi\n')
        runner = self.root / 'runner'
        runner.write_text(f'#!/bin/sh\nMETADATA_TARGET_EXCHANGE={self.exchange} exec {sys.executable} -I {TARGET} "$@"\n')
        runner.chmod(0o755)
        with self.assertRaises(subprocess.CalledProcessError) as stop:
            capture(runner, worker, self.root / 'first/capture.jsonl', execute)
        self.assertEqual(stop.exception.returncode, PENDING)
        self.on_target(X86)
        failures = capture(runner, worker, self.root / 'second/capture.jsonl', execute)
        self.assertEqual(failures, [])
        self.assertIn('"complete":true', (self.root / 'second/capture.jsonl').read_text())
        self.assertEqual(native_host(self.root / 'second/capture-attempts/0')['machine'], 'x86_64')


class LocalRunnerTests(unittest.TestCase):
    @unittest.skipUnless(apple_silicon(), 'the refusal needs Apple-silicon hardware')
    def test_local_runner_refuses_rosetta_and_records_the_host(self):
        with tempfile.TemporaryDirectory() as folder:
            bundle = Path(folder)
            (bundle / 'swift-capture').write_text(WORKER)
            (bundle / 'swift-capture').chmod(0o755)
            (bundle / 'names.tsv').write_text('@type\t1\tSi\n')
            env = {k: v for k, v in os.environ.items() if k != 'METADATA_TARGET_ALLOW_ROSETTA'}
            refused = subprocess.run([str(LOCAL), 'capture', str(bundle)], capture_output=True, text=True, env=env)
            self.assertEqual(refused.returncode, 77)
            self.assertEqual(json.loads((bundle / 'runner.json').read_text())['arm64_hardware'], '1')
            env['METADATA_TARGET_ALLOW_ROSETTA'] = '1'
            allowed = subprocess.run([str(LOCAL), 'capture', str(bundle)], capture_output=True, text=True, env=env)
            self.assertEqual(allowed.returncode, 0)
            with self.assertRaisesRegex(Refusal, 'Rosetta'):
                native_host(bundle)
            self.assertTrue(native_host(bundle, allow_rosetta=True)['rosetta'])


class AdapterTests(unittest.TestCase):
    def test_identity_is_optional_but_a_translated_one_is_refused(self):
        with tempfile.TemporaryDirectory() as folder:
            bundle = Path(folder)
            self.assertIsNone(native_host(bundle))
            (bundle / 'runner.json').write_text(json.dumps(dict(X86, translated='1')))
            with self.assertRaisesRegex(Refusal, 'Rosetta'):
                native_host(bundle)
            (bundle / 'runner.json').write_text(json.dumps(X86))
            self.assertFalse(native_host(bundle)['rosetta'])

    def test_pending_names_the_runner_instructions(self):
        with tempfile.TemporaryDirectory() as folder:
            log = Path(folder) / 'verification.stderr'
            log.write_text('sh verify-0123/run.sh\n')
            with self.assertRaisesRegex(Refusal, 'pending.*verify-0123'):
                pending('verify', log)

    def test_saved_requests_need_no_developer_toolchains(self):
        base = ['--cache', 'cache', '--catalog', 'catalog', '--output', 'out', '--inventory', 'names.json']
        with patch('dyld_rebuild.metadata_expand.expand') as expand:
            self.assertEqual(main(base + ['--request-graph', 'requests.json', '--saved-capture', 'c.jsonl']), 0)
        args = expand.call_args.args[0]
        self.assertIsNone(args.toolchain)
        self.assertIsNone(args.dyld_toolchain)
        with patch('sys.stderr'), self.assertRaises(SystemExit) as failure:
            main(base + ['--saved-capture', 'c.jsonl'])
        self.assertEqual(failure.exception.code, 2)
        with patch.dict(os.environ, SHARED_CACHE_DEVELOPER_BUILD='1'), patch('sys.stderr'), \
                self.assertRaises(SystemExit):
            main(base + ['--request-graph', 'requests.json', '--runner', 'runner'])


if __name__ == '__main__':
    unittest.main()
