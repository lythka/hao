"""The worker library: no warnings, clean under the address, undefined-behaviour and thread sanitizers, read by C++
and Objective-C, and it ends a worker that does not stop. Needs Xcode's clang; every program runs on the build Mac's
own processor (the sanitizers do not run under Rosetta)."""
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
import time
import unittest

LIB = Path(__file__).resolve().parents[1]
TEST_WORKER = LIB.parent / 'test-worker' / 'test_worker.c'
WARN = ['-Wall', '-Wextra', '-Werror', '-Wpedantic', '-Wshadow', '-Wconversion', '-Wno-sign-conversion']
BUILT = {}
TMP = None


def setUpModule():
    global TMP
    TMP = Path(tempfile.mkdtemp(prefix='hao-worker-'))


def tearDownModule():
    shutil.rmtree(TMP, ignore_errors=True)


def build(name, sources, *flags, driver='clang', own=()):
    """Compiles SOURCES with the library into TMP/NAME, once. FLAGS are for both, OWN for the program alone."""
    if name not in BUILT:
        out = TMP / name
        obj = TMP / (name + '.lib.o')
        subprocess.run(['xcrun', 'clang', '-std=c11', '-O1', '-g', *WARN, *flags, '-I', str(LIB), '-c',
                        str(LIB / 'hao_worker.c'), '-o', str(obj)], check=True)
        subprocess.run(['xcrun', driver, *(own or ['-std=c11']), '-O1', '-g', '-Wall', '-Wextra', '-Werror', *flags,
                        '-I', str(LIB), *map(str, sources), str(obj), '-o', str(out)], check=True)
        BUILT[name] = out
    return BUILT[name]


def run(program, request, *, close_after=None, session=False, timeout=60):
    """Runs PROGRAM with REQUEST (a dict, or bytes sent as they are). The input is closed when the line that contains
    CLOSE_AFTER has come, or at the end. Returns (messages, exit code, standard error, seconds from closing to end)."""
    out = Path(tempfile.mkdtemp(dir=TMP))
    if isinstance(request, dict):
        request = (json.dumps(dict(request, out=str(out))) + '\n').encode()
    request = request.replace(b'@OUT@', str(out).encode())
    with tempfile.TemporaryFile(dir=TMP) as errors:
        p = subprocess.Popen(['/bin/sh', '-c', 'exec "$0" 3>&1 1>&2', str(program)], stdin=subprocess.PIPE,
                             stdout=subprocess.PIPE, stderr=errors, start_new_session=session)
        p.stdin.write(request)
        p.stdin.flush()
        lines, closed = [], None
        for line in p.stdout:       # the input stays open until the worker has ended, as the app keeps it
            lines.append(line)
            if close_after is not None and closed is None and close_after.encode() in line:
                p.stdin.close()
                closed = time.monotonic()
        p.wait(timeout=timeout)
        took = time.monotonic() - closed if closed else 0
        if closed is None:
            p.stdin.close()
        p.stdout.close()
        errors.seek(0)
        err = errors.read()
    text = b''.join(lines)
    return [json.loads(l) for l in text.splitlines()], p.returncode, err.decode(errors='replace'), took, out


@unittest.skipUnless(shutil.which('xcrun'), 'needs Xcode')
class Library(unittest.TestCase):
    def clean(self, err):
        for word in ('Sanitizer', 'runtime error', 'hao_worker:'):
            self.assertNotIn(word, err)

    def check_run(self, program):
        msgs, code, err, _, out = run(program, dict(files=40, size=70000, seed=3, threads=8))
        self.clean(err)
        self.assertEqual(code, 0, err)
        self.assertEqual(msgs[0], {'hao': 1, 'worker': 'test-worker', 'build': '1'})
        self.assertEqual([p['id'] for p in msgs[1]['plan']], ['list', 'write', 'check', 'finish'])
        result = msgs[-1]['result']
        self.assertEqual(len(result['files']), 41)
        self.assertEqual(result['counts'], {'files': 40, 'bytes': 2800000})
        self.assertTrue(all((out / f['path']).stat().st_size == f['size'] for f in result['files']))
        done = [m['done'] for m in msgs if m.get('at') == 'write']
        self.assertEqual(done, sorted(done))
        self.assertEqual(done[-1], 2800000)
        return result

    def test_address_and_undefined_behaviour(self):
        program = build('asan', [TEST_WORKER], '-fsanitize=address,undefined', '-fno-sanitize-recover=undefined')
        first = self.check_run(program)
        self.assertEqual(first, self.check_run(program))
        for request, field, problem in (
                (b'nothing like json\n', '', 'not-an-object'),
                (b'{"out":"@OUT@","files":1,"size":1,"more":[1,{"a":null}]}\n', 'more', 'unknown'),
                (b'{"out":"@OUT@","size":1}\n', 'files', 'missing'),
                (b'{"out":"@OUT@","files":"1","size":1}\n', 'files', 'not-a-whole-number'),
                (b'{"out":"@OUT@","files":1.5,"size":1}\n', 'files', 'not-a-whole-number'),
                (b'{"out":"@OUT@","files":99999999999999999999,"size":1}\n', 'files', 'not-a-whole-number'),
                (b'{"out":"@OUT@","files":1,"files":1,"size":1}\n', '', 'field-twice'),
                (b'{"out":"@OUT@","files":1,"size":1,"wait":"\xff"}\n', '', 'not-json'),
                (b'{"out":"@OUT@","files":1,"size":1,"wait":"\\ud800"}\n', '', 'not-json'),
                (b'{"out":"@OUT@","files":1,"size":1} trailing\n', '', 'not-json'),
                (b'{"out":"@OUT@","files":1,"size":1,"deep":' + b'[' * 100 + b']' * 100 + b'}\n', '', 'not-json'),
                (b'{"out":"relative","files":1,"size":1}\n', 'out', 'not-a-folder'),
                (b'{"files":1,"size":1}\n', 'out', 'missing'),
                (b'{"out":"@OUT@","files":-1,"size":1}\n', 'files', 'out-of-range')):
            msgs, code, err, _, _ = run(program, request)
            self.clean(err)
            self.assertEqual(code, 1, request)
            self.assertEqual(msgs[-1], {'stop': {'code': 'bad-request', 'facts': {'field': field, 'problem': problem}}},
                             request)
        msgs, code, err, _, _ = run(program, b'', close_after='"hao"')
        self.assertEqual((msgs[-1], code), ({'stop': {'code': 'stopped', 'facts': {}}}, 1))
        self.clean(err)

    def test_what_is_not_text_still_makes_a_line(self):
        program = build('asan', [TEST_WORKER], '-fsanitize=address,undefined', '-fno-sanitize-recover=undefined')
        name = 'caf\\u00e9 \\"q\\" \\\\ \\u0007 ' + 'x' * 2000
        msgs, code, err, _, _ = run(program, ('{"out":"@OUT@","files":1,"size":1,"differs":"%s"}\n' % name).encode())
        self.clean(err)
        self.assertEqual(code, 1)
        fact = msgs[-1]['stop']['facts']['file']
        self.assertTrue(fact.startswith('caf\u00e9 "q" \\ \u0007 xxx'))
        self.assertEqual(len(fact.encode()), 1024)

    def test_threads(self):
        program = build('tsan', [TEST_WORKER], '-fsanitize=thread')
        self.check_run(program)
        msgs, code, err, took, out = run(program, dict(files=4, size=1000, wait='write'), close_after='"at":"write"')
        self.clean(err)
        self.assertEqual((msgs[-1], code), ({'stop': {'code': 'stopped', 'facts': {}}}, 1))
        self.assertEqual(list(out.iterdir()), [])
        self.assertLess(took, 5)

    def test_a_folder_it_cannot_write(self):
        program = build('asan', [TEST_WORKER], '-fsanitize=address,undefined', '-fno-sanitize-recover=undefined')
        out = Path(tempfile.mkdtemp(dir=TMP))
        os.chmod(out, 0o555)
        try:
            msgs, code, err, _, _ = run(program, (json.dumps(dict(out=str(out), files=1, size=1)) + '\n').encode())
        finally:
            os.chmod(out, 0o755)
        self.clean(err)
        stop = msgs[-1]['stop']
        self.assertEqual((stop['code'], stop['facts']['path'], code), ('cannot-write', str(out / 'made'), 1))

    def test_cxx_and_objective_c(self):
        for name, source, driver, flags in (('cxx', 'header.cc', 'clang++', ['-std=c++17']),
                                            ('objc', 'header.m', 'clang', ['-fobjc-arc', '-framework', 'Foundation'])):
            program = build(name, [LIB / 'tests' / source], driver=driver, own=flags)
            msgs, code, err, _, _ = run(program, dict())
            self.assertEqual((code, msgs[-1]), (0, {'result': {'files': [], 'counts': {}}}), err)

    def test_a_worker_that_does_not_stop_is_ended_with_what_it_started(self):
        program = build('stubborn', [LIB / 'tests' / 'stubborn.c'], '-DHAO_TEST_GRACE_MS=300')
        msgs, code, err, took, _ = run(program, dict(), close_after='"log"', session=True)
        self.assertEqual(code, -signal.SIGKILL)
        self.assertEqual(msgs[-1], {'stop': {'code': 'stopped', 'facts': {'late': 'yes'}}})
        self.assertLess(took, 5)
        child = int(next(m['log'] for m in msgs if 'log' in m).split()[1])
        for _ in range(100):      # the child is launchd's now, which takes a moment to bury it
            try:
                os.kill(child, 0)
            except ProcessLookupError:
                break
            time.sleep(0.02)
        else:
            self.fail('the program the worker started is still there')


if __name__ == '__main__':
    unittest.main()
