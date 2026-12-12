"""ci/ci: the checks pass on the committed tree and fail on a planted bad recipe, set or edit spec."""
import contextlib
import io
import json
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
CI = runpy.run_path(str(TOP / 'ci' / 'ci'))


def committed_tree(where):
    """HEAD's tracked files (what ci/ci checks), copied from this checkout's working tree under WHERE."""
    files = subprocess.run(['git', 'ls-files', '-z'], cwd=TOP, capture_output=True, check=True).stdout.split(b'\0')
    for f in filter(None, files):
        src, dst = TOP / f.decode(), Path(where) / f.decode()
        if src.is_file() or src.is_symlink():
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst, follow_symlinks=False)
    return Path(where)


class Planted(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.d = tempfile.TemporaryDirectory()
        cls.tree = committed_tree(cls.d.name)

    @classmethod
    def tearDownClass(cls):
        cls.d.cleanup()

    def planted(self, rel, edit):
        """Run with REL rewritten by EDIT, then restored."""
        p = self.tree / rel
        saved = p.read_bytes()
        p.write_text(edit(saved.decode()))
        self.addCleanup(p.write_bytes, saved)

    def test_clean_tree_passes_schema3_and_sets(self):
        for check in (CI['check_schema3'], CI['check_sets']):
            ok, out = check(self.tree, {})
            self.assertTrue(ok, out)

    def test_patch_without_a_pack_fails_schema3(self):
        def drop_pack(text):
            j = json.loads(text)
            del j['pack']
            return json.dumps(j)
        self.planted('patches/metal/golden-gate-hello.patch.json', drop_pack)
        ok, out = CI['check_schema3'](self.tree, {})
        self.assertFalse(ok)
        self.assertIn('golden-gate-hello', out)

    def test_set_that_differs_from_its_profile_fails_sets(self):
        self.planted('release/sets/golden-gate-26B131.txt',
                     lambda t: ''.join(l for l in t.splitlines(True) if not l.startswith('golden-gate-hello ')))
        ok, out = CI['check_sets'](self.tree, {})
        self.assertFalse(ok)
        self.assertIn('golden-gate-26B131', out)

    def test_bad_schema3_field_fails_schema3(self):
        self.planted('patches/metal/hd4000-planes.patch.json',
                     lambda t: json.dumps(dict(json.loads(t), surprise=1)))
        ok, out = CI['check_schema3'](self.tree, {})
        self.assertFalse(ok, out)

    def test_go_build_passes_and_catches_broken_go(self):
        ok, out = CI['check_go_build'](self.tree, {})
        self.assertTrue(ok, out)
        self.assertIn('darwin/arm64, darwin/amd64', out)
        self.planted('cmd/hao-patch/main.go', lambda t: t + '\nthis is not valid go\n')
        ok, out = CI['check_go_build'](self.tree, {})
        self.assertFalse(ok, out)

    def test_retired_legacy_directory_stays_empty(self):
        files = subprocess.check_output(['git', 'ls-files', '--', 'legacy'], cwd=TOP, text=True)
        self.assertFalse(files, 'Use the owning package instead of restoring legacy/: ' + files)

    def test_every_tracked_go_test_is_under_the_go_module(self):
        files = subprocess.run(['git', 'ls-files'], cwd=TOP, capture_output=True, text=True, check=True).stdout.split()
        go_tests = [f for f in files if f.endswith('_test.go')]
        self.assertTrue(go_tests)
        work = json.loads(subprocess.check_output(['go', 'work', 'edit', '-json'], cwd=TOP))
        mods = [entry['DiskPath'] for entry in work['Use']]
        self.assertIn('.', mods)
        roots = tuple(sorted({'ci/', 'cmd/', 'internal/'} | {m.lstrip('./').rstrip('/') + '/' for m in mods if m != '.'}))
        outside = [f for f in go_tests if not f.startswith(roots)]
        self.assertEqual(outside, [])

    def test_suites_cover_every_test_folder_and_no_store(self):
        found = CI['suites'](self.tree)
        for d in ('release/tests', 'metal/shaders/metallib/lib'):
            self.assertIn(d, found)
        self.assertFalse([d for d in found if d.startswith('store')])

    def test_every_tracked_test_file_is_in_a_suite(self):
        # a test folder no pattern finds would never run while CI passes (tools/*/*/tests were missed)
        found = CI['suites'](self.tree)
        files = subprocess.run(['git', 'ls-files'], cwd=TOP, capture_output=True, text=True, check=True).stdout.split()
        folders = {str(Path(f).parent) for f in files
                   if Path(f).name.startswith('test') and f.endswith('.py') and not f.startswith('runtime/')}
        missed = sorted(d for d in folders if not any(d == s or d.startswith(s + '/') for s in found))
        self.assertEqual(missed, [])
        for d in ('metal/wrapper/spec/tests', 'release/host-tools/tahoe-donors/cache-dylib/tests'):
            self.assertIn(d, found)

    def test_network_is_closed_but_local_servers_are_not(self):
        e = CI['env']()
        self.assertEqual(e['https_proxy'], CI['CLOSED'])
        self.assertIn('127.0.0.1', e['no_proxy'])
        self.assertEqual((e['GOPROXY'], e['GOTOOLCHAIN'], e['GOFLAGS']), ('off', 'local', '-mod=readonly'))
        for k in ('HAO_IMAGE_TESTS', 'HAO_ROOT_TEST', 'HAO_ASSEMBLE_IMAGE'):
            self.assertNotIn(k, e)

    def failing_doctor(self):
        """host.json pins a missing Python version so hao-app doctor --for ci reports a failed check and exits 5."""
        def pin_missing_python(t):
            j = json.loads(t)
            j['python']['build'] = '3.99'
            return json.dumps(j)
        self.planted('release/data/host.json', pin_missing_python)

    def test_doctor_runs_in_the_tree(self):
        ok, out = CI['check_doctor'](self.tree)
        self.assertTrue(ok, out)
        self.assertIn('python', out)
        self.assertIn('go', out)
        self.failing_doctor()
        ok, out = CI['check_doctor'](self.tree)
        self.assertFalse(ok)
        self.assertIn('exit 5', out)
        self.assertIn('FAIL python    python3.99 is not on PATH', out)

    def test_a_failing_doctor_stops_the_run(self):
        self.failing_doctor()
        g = CI['main'].__globals__
        saved = g['export'], g['unexport']
        g['export'], g['unexport'] = (lambda sha, where: self.tree), (lambda where: None)
        self.addCleanup(g.update, export=saved[0], unexport=saved[1])
        with tempfile.TemporaryDirectory() as d:
            log = Path(d) / 'ci.json'
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(CI['main'](['HEAD', '--log', str(log)]), 1)
            self.assertIn('no other check ran', out.getvalue())
            j = json.loads(log.read_text())
        self.assertFalse(j['passed'])
        self.assertEqual(j['failed'], ['doctor'])
        self.assertEqual(list(j['checks']), ['doctor'])          # nothing else ran
        self.assertIn('python3.99 is not on PATH', j['checks']['doctor']['tail'])


    def exported_here(self):
        """main() runs on this test's tree; returns the list unexport() is called with."""
        g = CI['main'].__globals__
        saved, calls = (g['export'], g['unexport']), []
        g['export'], g['unexport'] = (lambda sha, where: self.tree), calls.append
        self.addCleanup(g.update, export=saved[0], unexport=saved[1])
        return calls

    def test_an_only_selector_that_matches_nothing_fails(self):
        calls = self.exported_here()
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(CI['main'](['HEAD', '--only', 'suite:release/test', '--only', 'layuot']), 2)
        self.assertIn('layuot', err.getvalue())
        self.assertNotIn('suite:release/test,', err.getvalue())   # a prefix that matches is fine
        self.assertNotIn('PASS', out.getvalue())
        self.assertEqual(len(calls), 1)                               # its worktree is removed


    def test_list_removes_its_worktree(self):
        calls = self.exported_here()
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(CI['main'](['HEAD', '--list']), 0)
        self.assertIn('suite:release/tests', out.getvalue().splitlines())
        self.assertEqual(len(calls), 1)


if __name__ == '__main__':
    unittest.main()
