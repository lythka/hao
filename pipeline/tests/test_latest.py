"""pipeline/latest: picks the newest finished hao-runtime artifact and rewrites the row; the recipes that use it get a
new digest from the row itself, so nothing else is edited."""
import importlib.machinery, importlib.util, json, os, tempfile, time, unittest, contextlib, io

TOP = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
_loader = importlib.machinery.SourceFileLoader('latest', os.path.join(TOP, 'pipeline', 'latest'))
_spec = importlib.util.spec_from_loader('latest', _loader)
latest = importlib.util.module_from_spec(_spec)
_loader.exec_module(latest)

ROW = ('# hao runtime payload for 26B131 (build.json names its commit: aaaaaaa).\n'
       '# AOT for 969 paths bound to libhao\n# 11111111. Async provider.\n'
       '- store/artifacts/hao-runtime-26B131-20261110-aaaaaaaaaaaa/payload\n')
README = '# p\n\n## Verify\nx\n\n## Validation\ny\n'


class Latest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.top = self.tmp.name
        d = os.path.join(self.top, 'pipeline', 'inputs', 'golden', '26B131')
        os.makedirs(d)
        self.row = os.path.join(d, 'hao_runtime')
        open(self.row, 'w').write(ROW)
        for name, inputs in (('user-a', ['hao_runtime', 'x']), ('user-b', ['hao_runtime']), ('other', ['y'])):
            p = os.path.join(self.top, 'patches', name)
            os.makedirs(p)
            json.dump({'inputs': inputs}, open(os.path.join(p, 'patch.json'), 'w'))
            open(os.path.join(p, 'README.md'), 'w').write(README)

    def tearDown(self):
        self.tmp.cleanup()

    def art(self, name, commit, dirty=False, rc='rc=0', age=0):
        a = os.path.join(self.top, 'store', 'artifacts', name)
        os.makedirs(os.path.join(a, 'payload'))
        bj = os.path.join(a, 'payload', 'build.json')
        json.dump({'hao_commit': commit, 'hao_dirty': dirty}, open(bj, 'w'))
        open(os.path.join(a, 'build.log'), 'w').write('building\n%s\n' % rc)
        t = time.time() - age
        os.utime(bj, (t, t))
        return a

    def run_latest(self, *argv):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = latest.main(list(argv), top=self.top, today='2026-11-12')
        return rc, out.getvalue()

    def test_picks_newest_finished_and_bumps_users(self):
        self.art('hao-runtime-26B131-20261110-aaaaaaaaaaaa', 'aaaaaaa', age=300)
        self.art('hao-runtime-26B131-20261111-bbbbbbbbbbbb', 'bbbbbbb', age=100)
        self.art('hao-runtime-26B131-20261112-cccccccccccc', 'ccccccc', rc='still building', age=0)
        self.art('hao-runtime-26B131-20261112-dddddddddddd', 'ddddddd', dirty=True, age=0)
        rc, out = self.run_latest('hao_runtime', '26B131')
        self.assertEqual(rc, 0)
        row = open(self.row).read()
        self.assertTrue(row.endswith('- store/artifacts/hao-runtime-26B131-20261111-bbbbbbbbbbbb/payload\n'), row)
        self.assertIn('names its commit: bbbbbbb', row)
        self.assertEqual(row.count('\n- '), 1)
        self.assertIn('new digest (proof of the old bytes no longer counts) for user-a, user-b', out)
        for name in ('user-a', 'user-b', 'other'):      # the row is what changed: no recipe file is edited
            self.assertEqual(open(os.path.join(self.top, 'patches', name, 'README.md')).read(), README)
            self.assertEqual(set(json.load(open(os.path.join(self.top, 'patches', name, 'patch.json')))), {'inputs'})

    def test_payload_check_follows_the_new_manifest(self):
        import hashlib
        open(self.row, 'w').write(ROW.replace('- store', '# check: payload os_build=26B131 layout_version=1 '
                                                         'manifest_sha256=' + 'a' * 64 + '\n- store'))
        a = self.art('hao-runtime-26B131-20261111-bbbbbbbbbbbb', 'bbbbbbb')
        manifest = os.path.join(a, 'payload', 'payload-manifest.json')
        open(manifest, 'w').write('{"os_build": "26B131"}')
        self.run_latest('hao_runtime', '26B131')
        want = hashlib.sha256(open(manifest, 'rb').read()).hexdigest()
        self.assertIn('manifest_sha256=%s\n' % want, open(self.row).read())

    def test_up_to_date_changes_nothing(self):
        self.art('hao-runtime-26B131-20261110-aaaaaaaaaaaa', 'aaaaaaa')
        rc, out = self.run_latest('hao_runtime', '26B131')
        self.assertEqual(rc, 0)
        self.assertIn('already names', out)
        self.assertEqual(open(self.row).read(), ROW)

    def test_dry_run_writes_nothing(self):
        self.art('hao-runtime-26B131-20261111-bbbbbbbbbbbb', 'bbbbbbb')
        rc, out = self.run_latest('hao_runtime', '26B131', '--dry-run')
        self.assertEqual(rc, 0)
        self.assertIn('bbbbbbbbbbbb', out)
        self.assertEqual(open(self.row).read(), ROW)

    def test_no_finished_artifact_stops(self):
        self.art('hao-runtime-26B131-20261111-bbbbbbbbbbbb', 'bbbbbbb', rc='failed')
        with self.assertRaises(SystemExit):
            self.run_latest('hao_runtime', '26B131')


if __name__ == '__main__':
    unittest.main()
