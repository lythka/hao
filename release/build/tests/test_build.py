"""release/build/build: the target table, the output lock and one build from a fixture table."""
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[3]
B = runpy.run_path(str(TOP / 'release' / 'build' / 'build'))


class Table(unittest.TestCase):
    def test_the_tree_table_and_lock_agree(self):
        targets, lock = B['table'](), B['read_lock']()
        self.assertEqual(B['table_problems'](targets, lock), [])
        self.assertTrue(targets)

    def test_every_group_folder_is_named_in_the_readme(self):
        readme = (TOP / 'release' / 'build' / 'README.md').read_text()
        for g in sorted({t['group'] for t in B['table']().values()}):
            self.assertIn('`%s/`' % g, readme)

    def lock(self, text):
        d = tempfile.mkdtemp(); self.addCleanup(shutil.rmtree, d)
        (Path(d) / 'outputs.lock').write_text(text)
        return Path(d) / 'outputs.lock'

    def test_lock_lines(self):
        sha = 'a' * 64
        self.assertEqual(B['read_lock'](self.lock('# c\n%s 12 x/y.dylib\n' % sha)), {'x/y.dylib': (sha, 12)})
        for bad in ('%s x/y\n' % sha, '%s 1 y\n' % sha, 'AA 1 x/y\n', '%s 1 x/y\n%s 2 x/y\n' % (sha, sha)):
            with self.assertRaises(B['Refused']):
                B['read_lock'](self.lock(bad))

    def test_problems(self):
        t = {'a': dict(group='ci', dir='ci/vm/ssdvm', arch='x86_64', outputs=['o'], steps=[['true']]),
             'b': dict(group='nope', dir='src/x', arch='x86_64', outputs=['o'], steps=[['true']],
                       function='f.py:g', sign={'files': ['p']}, rows=['no_such_row'], records=['o'], surprise=1)}
        bad = '\n'.join(B['table_problems'](t, {'a/o': ('0' * 64, 1), 'c/o': ('0' * 64, 1)}))
        for want in ('b: unknown keys surprise', 'b: group is one of', 'b: dir src/x', 'b: steps or function',
                     'b: signs p', 'b: o is an output and a record', 'b: output o has no line', 'b: row no_such_row', 'c/o is no output'):
            self.assertIn(want, bad)
        self.assertNotIn('a:', bad)


@unittest.skipUnless(shutil.which('xcrun') and shutil.which('codesign'), 'needs Xcode')
class Build(unittest.TestCase):
    def test_a_target_builds_signs_records_and_checks(self):
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        out = d / 'out'
        src = d / 'hello.c'
        src.write_text('int main(void){return 0;}\n')
        t = dict(group='ci', dir='ci/vm/ssdvm', arch='x86_64', outputs=['hello'],
                 steps=[['xcrun', 'clang', '-arch', 'x86_64', '-O2', str(src), '-o', '{out}/hello']],
                 sign={'identity': '-', 'identifier': 'org.hao.test-hello', 'files': ['hello']})
        made = B['build']('hello', t, out / 'hello', {})
        self.assertEqual(list(made), ['hello'])
        info = subprocess.run(['codesign', '-dv', str(out / 'hello' / 'hello')], capture_output=True, text=True).stderr
        self.assertIn('Identifier=org.hao.test-hello', info)
        record = json.loads((out / 'hello' / 'build.json').read_text())
        self.assertEqual(record['outputs']['hello'], made['hello'][0])
        self.assertNotIn(str(out), json.dumps(record['commands']))
        again = B['build']('hello', t, out / 'again', {})
        self.assertEqual(made, again)      # same command, same bytes

    def test_a_mac_without_developer_tools_builds_a_target_that_compiles_nothing(self):
        """make-on-mac on a user's Mac: xcrun answers "no developer tools"; the record says no toolchain."""
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        (d / 'bin').mkdir()
        (d / 'bin' / 'xcrun').write_text('#!/bin/sh\necho "xcrun: no developer tools on this Mac" >&2\nexit 1\n')
        (d / 'bin' / 'xcrun').chmod(0o755)
        keep = {k: os.environ.get(k) for k in ('PATH', 'SDKROOT', 'HAO_BUILD_SDK', 'HAO_LLVM_TOOLCHAIN', 'CC')}

        def restore():
            for k, v in keep.items():
                os.environ.pop(k, None) if v is None else os.environ.__setitem__(k, v)
        self.addCleanup(restore)
        for k in keep:
            os.environ.pop(k, None)
        os.environ['PATH'] = '%s:/usr/bin:/bin' % (d / 'bin')     # the failing xcrun comes first
        t = dict(group='ci', dir='ci/vm/ssdvm', arch='x86_64', outputs=['o'],
                 steps=[['/bin/sh', '-c', 'echo x > {out}/o']])
        made = B['build']('plain', t, d / 'out', {})
        self.assertEqual(list(made), ['o'])
        self.assertIsNone(json.loads((d / 'out' / 'build.json').read_text())['toolchain'])

    def test_a_need_must_be_given(self):
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        t = dict(group='ci', dir='ci/vm/ssdvm', arch='x86_64', outputs=['x'], needs={'kit': 'a folder'},
                 steps=[['cp', '{kit}/x', '{out}/x']])
        with self.assertRaises(B['Refused']) as e:
            B['build']('x', t, d / 'x', {})
        self.assertIn('--with kit=PATH', str(e.exception))

    def test_records_go_with_an_artifact_and_are_not_locked(self):
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        t = dict(group='ci', dir='ci/vm/ssdvm', arch='none', outputs=['p/x'], records=['p/build.json'],
                 steps=[['mkdir', '{out}/p'], ['sh', '-c', 'echo x > {out}/p/x; date > {out}/p/build.json']])
        made = B['build']('r', t, d / 'out' / 'r', {})
        self.assertEqual(list(made), ['p/x'])
        dest = B['artifact'](d / 'art', 'r', d / 'out' / 'r', made, t['records'])
        self.assertTrue((dest / 'p' / 'build.json').is_file() and (dest / 'p' / 'x').is_file())
        with self.assertRaises(B['Refused']):      # a record the steps did not make
            B['build']('r', dict(t, steps=[['mkdir', '{out}/p'], ['touch', '{out}/p/x']]), d / 'again' / 'r', {})


if __name__ == '__main__':
    unittest.main()
