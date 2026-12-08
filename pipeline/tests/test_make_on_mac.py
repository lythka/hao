"""pipeline/make-on-mac: a local download is used only with its row's sha256 (and keeps the release's pins), the first
failed producer or output check stops the run, and the runtime tool is the archive's or an explicit flag's."""
import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import tempfile
import unittest
from contextlib import redirect_stdout
from unittest import mock

TOP = Path(__file__).resolve().parents[2]
M = runpy.run_path(str(TOP / 'pipeline/make-on-mac'))


class MakeOnMac(unittest.TestCase):
    def setUp(self):
        self.t = tempfile.TemporaryDirectory(); self.d = Path(self.t.name)
        self.lock = self.d / 'lock'; self.lock.mkdir()
        self.work = self.d / 'work'; self.work.mkdir()
        self.ipsw = self.d / 'x.ipsw'; self.ipsw.write_bytes(b'ipsw bytes')
        self.row('ipsw_27_0', self.ipsw, b'ipsw bytes')
        self.pins = {'members': {'a': {'size': 1, 'sha256': '0' * 64}}}
        self.release = {'downloads': [{'row': 'ipsw_27_0', 'stream': True, 'url': 'https://example.invalid/x.ipsw',
                                       'pins': self.pins}]}

    def test_runtime_variants_complete_their_own_payload(self):
        import types
        top=self.d/'fold';payload=top/'payload';payload.mkdir(parents=True)
        self.row('hao_runtime_fold_catalog',payload,None)
        r=types.SimpleNamespace(input=lambda row:self.d/'userspace',work=self.work,dry=True,
                                runtime_tool=None,mount=lambda path,name:self.d/name)
        functions=M['steps'](r,[self.lock],dict(donor_build='TEST'))
        call=next(fn for rows,fn in functions if rows==['hao_runtime_fold_catalog'])
        g=call.__globals__
        with mock.patch.dict(g,find_runtime_tool=mock.Mock(return_value=top/'tools/hao-runtime-on-mac'),
                             runtime_tool=mock.Mock()) as unused:
            call()
            g['runtime_tool'].assert_called_once_with(r,top/'tools/hao-runtime-on-mac',
                self.work/'root-view-hao_runtime_fold_catalog',self.d/'rosetta/System/Library/dyld',top)

    def tearDown(self):
        self.t.cleanup()

    def row(self, name, p, data):
        (self.lock / name).write_text('%s %s\n' % (hashlib.sha256(data).hexdigest() if data is not None else '-', p))

    def run_(self, release=None):
        return M['Run']([self.lock], self.work, io.StringIO(), False, release)

    def stream(self, release=None):
        with redirect_stdout(io.StringIO()):
            return self.run_(release).stream('ipsw_27_0')

    def test_local_file_with_the_rows_sha256_keeps_the_pins(self):
        src, extra = self.stream(self.release)
        self.assertNotEqual(src, self.ipsw)
        self.assertEqual(src.read_bytes(), b'ipsw bytes')
        self.assertEqual(extra[0], '--pins')
        self.assertEqual(json.loads(Path(extra[1]).read_text()), self.pins)
        src, extra = self.stream()
        self.assertEqual((src.read_bytes(), extra), (b'ipsw bytes', []))

    def test_pins_are_kept_for_a_download_that_is_not_streamed(self):
        release = {'downloads': [dict(self.release['downloads'][0], stream=False)]}
        src, extra = self.stream(release)
        self.assertEqual(src.read_bytes(), b'ipsw bytes')
        self.assertEqual(json.loads(Path(extra[1]).read_text()), self.pins)
        self.ipsw.write_bytes(b'other bytes')
        with self.assertRaises(M['Failed']):
            self.stream(release)      # never by its URL: only a streamed download is read by range

    def test_the_producer_reads_the_checked_snapshot_not_the_local_path(self):
        r = self.run_(self.release)
        with redirect_stdout(io.StringIO()):
            src, extra = r.stream('ipsw_27_0')
        with open(self.ipsw, 'r+b') as f:      # whoever can write the local file changes it after the check
            f.write(b'evil')
        self.assertEqual(self.ipsw.read_bytes(), b'evil bytes')
        self.assertEqual(src.read_bytes(), b'ipsw bytes')
        st = src.lstat()
        self.assertEqual((st.st_uid, st.st_nlink, st.st_mode & 0o777), (os.geteuid(), 1, 0o400))
        self.assertTrue(src.parent.is_relative_to(os.path.realpath(self.work)))
        r.close()
        self.assertFalse(src.parent.exists())

    def test_a_snapshot_is_copied_where_no_clone_can_be_made(self):
        r = self.run_(self.release)
        g = M['Run'].snapshot.__globals__
        failed = mock.Mock(return_value=mock.Mock(returncode=1))
        with mock.patch.dict(g, subprocess=mock.Mock(run=failed)), redirect_stdout(io.StringIO()):
            src, extra = r.stream('ipsw_27_0')
        self.assertTrue(failed.called)
        self.assertEqual(src.read_bytes(), b'ipsw bytes')
        r.close()

    def test_a_snapshot_is_made_only_in_a_folder_no_one_else_can_write(self):
        work = Path(os.path.realpath(self.work))
        self.assertTrue(M['private_base'](work))
        os.chmod(self.work, 0o777)
        self.assertFalse(M['private_base'](work))
        os.chmod(self.work, 0o1777)
        self.assertTrue(M['private_base'](work))
        os.chmod(self.work, 0o700)
        os.chmod(self.d, 0o777)
        try:
            self.assertFalse(M['private_base'](work), 'a folder above that others can write')
            r = self.run_(self.release)
            with redirect_stdout(io.StringIO()):
                src, extra = r.stream('ipsw_27_0')
            self.assertFalse(src.is_relative_to(self.d))
            self.assertTrue(src.is_relative_to(os.path.realpath(tempfile.gettempdir())) or
                            src.is_relative_to(tempfile.gettempdir()))
            r.close()
        finally:
            os.chmod(self.d, 0o700)

    def test_changed_local_file_is_not_used(self):
        self.ipsw.write_bytes(b'other bytes')
        src, extra = self.stream(self.release)
        self.assertEqual(src, 'https://example.invalid/x.ipsw')
        self.assertEqual(extra[0], '--pins')
        with self.assertRaises(M['Failed']):
            self.stream()

    def test_local_file_of_a_row_without_sha256_is_not_used(self):
        self.row('ipsw_27_0', self.ipsw, None)
        with self.assertRaises(M['Failed']):
            self.stream()
        self.assertEqual(self.stream(self.release)[0], 'https://example.invalid/x.ipsw')

    def test_a_folder_named_through_a_link_is_never_checked_or_used_by_that_name(self):
        real = Path(os.path.realpath(self.work))
        self.assertFalse(M['private_base'](Path('relative')))
        alias = self.d / 'alias'
        alias.symlink_to(real)
        self.assertFalse(M['private_base'](alias), 'a link is not a folder')
        r = M['Run']([self.lock], alias, io.StringIO(), False, self.release)
        with redirect_stdout(io.StringIO()):
            src, extra = r.stream('ipsw_27_0')
        self.assertEqual(os.path.realpath(src), str(src), 'the path handed on has no link in it')
        self.assertEqual(os.path.realpath(extra[1]), str(extra[1]), 'nor the pins')
        self.assertTrue(src.is_relative_to(real))
        elsewhere = self.d / 'elsewhere'
        (elsewhere / src.parent.name).mkdir(parents=True)
        (elsewhere / src.parent.name / src.name).write_bytes(b'evil bytes')
        alias.unlink(); alias.symlink_to(elsewhere)          # the link is pointed elsewhere after the check
        self.assertEqual(src.read_bytes(), b'ipsw bytes')
        r.close()
        self.assertFalse(src.parent.exists())
        self.assertTrue((elsewhere / src.parent.name / src.name).exists(), 'close() deletes only what it made')

    def test_an_input_row_is_read_from_a_checked_private_copy(self):
        kdk = self.d / 'kdk.dmg'; kdk.write_bytes(b'kdk')
        self.row('kdk', kdk, b'kdk')
        r = self.run_()
        got = r.input('kdk')
        self.assertNotEqual(got, kdk)
        self.assertIs(r.input('kdk'), got, 'one copy per run')
        kdk.write_bytes(b'evil')                  # whoever can write the store changes it after the check
        self.assertEqual(got.read_bytes(), b'kdk')
        self.assertEqual(got.stat().st_mode & 0o777, 0o400)
        r.close()
        self.assertFalse(got.exists())
        with self.assertRaises(M['Failed']):
            self.run_().input('kdk')              # does not have the row's sha256
        self.row('kdk', kdk, None)
        with self.assertRaises(M['Failed']):
            self.run_().input('kdk')              # a row without a sha256 is never an input
        self.assertEqual(M['Run']([self.lock], self.work, io.StringIO(), True).input('kdk'), kdk)

    def test_a_folder_input_row_is_a_checked_private_copy(self):
        tree = self.d / 'oclp-hardware'; (tree / 'payload').mkdir(parents=True)
        (tree / 'payload' / 'x').write_bytes(b'x')
        (tree / 'link').symlink_to('payload/x')
        want = M['lock'].row_sha256(str(tree))
        (self.lock / 'oclp_hardware').write_text('%s %s\n' % (want, tree))
        r = self.run_()
        got = r.input('oclp_hardware')
        self.assertNotEqual(got, tree)
        self.assertEqual(M['lock'].row_sha256(str(got)), want)
        self.assertTrue((got / 'link').is_symlink())
        (tree / 'payload' / 'x').write_bytes(b'evil')
        self.assertEqual((got / 'payload' / 'x').read_bytes(), b'x')
        r.close()
        with self.assertRaises(M['Failed']):
            self.run_().input('oclp_hardware')

    def userspace_row(self):
        payload = self.d / 'artifact' / 'payload'; payload.mkdir(parents=True)
        (payload / 'filesystem.dmg').write_bytes(b'system image')
        (payload / 'userspace.json').write_text('{}')      # the producer's record, outside the row's hash
        want = M['lock'].row_sha256(str(payload), without=('userspace.json',))
        (self.lock / 'golden_gate_userspace').write_text('# hash: without userspace.json\n%s %s\n' % (want, payload))
        self.row('darwin27_kernel', self.d / 'kernel' / 'out' / 'kernel', None)
        return payload

    def test_the_folder_the_app_wrote_to_the_drive_is_read_there(self):
        payload = self.userspace_row()
        place = self.d / 'USB drive' / 'kit/hooks/01-x/inputs/golden_gate_userspace'; place.parent.mkdir(parents=True)
        payload.rename(place); payload.symlink_to(place)          # work/write's LinkFrom
        place = Path(os.path.realpath(place))
        with mock.patch.dict(os.environ, KIT_IN_PLACE=str(place)):
            r = self.run_()
            self.assertEqual(r.input('golden_gate_userspace'), place)
            self.assertEqual(r.private, [], 'nothing is copied')
            r.close()
            self.assertTrue((place / 'filesystem.dmg').exists())
            place.chmod(0o775)
            with self.assertRaisesRegex(M['Failed'], 'only this user can write'):
                self.run_().input('golden_gate_userspace')
            place.chmod(0o755)
        with mock.patch.dict(os.environ, KIT_IN_PLACE=str(place.parent)), self.assertRaises((M['Failed'], OSError)):
            self.run_().input('golden_gate_userspace')            # only that very folder

    def test_images_are_mounted_from_a_checked_copy_of_the_userspace_row(self):
        payload = self.userspace_row()
        r = self.run_()
        mounted = []

        def mount(image, name, passphrase=None):
            mounted.append((image, image.read_bytes()))
            return self.d / 'mnt'
        r.mount, r.sh = mount, lambda *a, **k: None
        todo = dict((rows[0], fn) for rows, fn in M['steps'](r, [self.lock], {'golden_build': 'G', 'donor_build': 'D'}))
        (payload / 'filesystem.dmg').write_bytes(b'evil image')    # changed after the row checked: not the copy
        with self.assertRaises(M['Failed']):
            todo['darwin27_kernel']()
        (payload / 'filesystem.dmg').write_bytes(b'system image')
        todo['darwin27_kernel']()
        image, data = mounted[0]
        self.assertEqual(data, b'system image')
        self.assertFalse(image.is_relative_to(payload), 'never the store path')
        self.assertFalse((image.parent / 'userspace.json').exists(), 'only the checked entries are copied')
        (payload / 'filesystem.dmg').write_bytes(b'evil image')
        self.assertEqual(image.read_bytes(), b'system image')
        r.close()

    def test_the_userspace_copy_goes_on_its_drive_when_that_is_private(self):
        self.userspace_row()
        drive = self.d / 'drive'; drive.mkdir(mode=0o700)
        r = M['Run']([self.lock], self.work, io.StringIO(), False, self.release, drive)
        got = r.input('golden_gate_userspace')
        self.assertTrue(got.is_relative_to(os.path.realpath(drive)))
        self.assertEqual((got / 'filesystem.dmg').read_bytes(), b'system image')
        r.close()

    def test_a_snapshot_keeps_no_acl_of_its_source(self):
        import subprocess
        subprocess.run(['/bin/chmod', '+a', 'everyone allow write,append,writeattr', str(self.ipsw)], check=True)
        acl = lambda p: [l for l in subprocess.run(['/bin/ls', '-lde', str(p)], capture_output=True,
                                                  text=True).stdout.splitlines()[1:] if l.strip()[:1].isdigit()]
        self.assertTrue(acl(self.ipsw))
        r = self.run_(self.release)
        with redirect_stdout(io.StringIO()):
            src, extra = r.stream('ipsw_27_0')
        self.assertEqual((acl(src), acl(src.parent)), ([], []))
        r.close()

    def steps(self, a_bytes, b_fails=False):
        ran = []
        out = {n: self.d / n for n in 'abc'}
        for n in 'abc':
            self.row(n, out[n], n.encode())

        def make(n, data, fail=False):
            def fn():
                ran.append(n)
                if fail:
                    raise M['Failed']('producer %s failed' % n)
                out[n].write_bytes(data)
            return fn
        todo = [(['a'], make('a', a_bytes)), (['b'], make('b', b'b', b_fails)), (['c'], make('c', b'c'))]
        with redirect_stdout(io.StringIO()):
            failed = M['run_steps'](todo, [self.lock], ['a', 'b', 'c'])
        return ran, failed

    def test_every_step_runs_when_each_checks(self):
        self.assertEqual(self.steps(b'a'), (['a', 'b', 'c'], []))

    def test_a_row_that_does_not_check_stops_the_rest(self):
        self.assertEqual(self.steps(b'not a'), (['a'], ['a']))

    def test_progress_counts_reference_minutes_and_skips_rows_in_place(self):
        out = {n: self.d / n for n in 'abc'}
        for n in 'abc':
            self.row(n, out[n], n.encode())
        out['a'].write_bytes(b'a')                                   # already in place: takes no time
        make = lambda n: lambda: out[n].write_bytes(n.encode())
        todo = [(['a'], make('a')), (['b'], make('b')), (['c'], make('c'))]
        weigh = dict(rows=dict(a=5, b=30), default=2, kit=3, write=4)
        printed = io.StringIO()
        with redirect_stdout(printed), mock.patch.dict(os.environ, HAO_EVENTS='1'):
            self.assertEqual(M['run_steps'](todo, [self.lock], ['a', 'b', 'c'], weigh=weigh), [])
        every = [json.loads(l[5:]) for l in printed.getvalue().splitlines() if l.startswith('@hao ')]
        events = [e for e in every if e['ev'] == 'build.row']
        self.assertEqual([(e['done'], e['total'], e['count']) for e in events], [(0, 32, 30), (30, 32, 2), (32, 32, 0)])
        self.assertEqual(events[0]['reserve'], [3, 4])
        # each step by name for hao's screen: kept from before, then start and done (with its seconds)
        steps = [(e['state'], e['rows']) for e in every if e['ev'] == 'build.step']
        self.assertEqual(steps, [('kept', ['a']), ('start', ['b']), ('done', ['b']), ('start', ['c']), ('done', ['c'])])
        self.assertTrue(all('seconds' in e for e in every if e.get('state') == 'done'))

    def test_a_failed_step_says_which_and_why(self):
        out = self.d / 'x'
        self.row('x', out, b'x')
        printed = io.StringIO()
        with redirect_stdout(printed), mock.patch.dict(os.environ, HAO_EVENTS='1'):
            self.assertEqual(M['run_steps']([(['x'], lambda: out.write_bytes(b'other'))], [self.lock], ['x'],
                                            weigh=dict(rows={}, default=1, kit=1, write=1)), ['x'])
        failed = [json.loads(l[5:]) for l in printed.getvalue().splitlines()
                  if l.startswith('@hao ') and '"failed"' in l]
        self.assertEqual(len(failed), 1)
        self.assertEqual(failed[0]['rows'], ['x'])
        self.assertIn('did not match the release', failed[0]['why'])

    def test_the_weights_name_every_made_on_mac_row(self):
        w = M['weights']()
        classes = json.loads((TOP / 'pipeline/release-classes.json').read_text())
        rows = {r for r, c in classes.get('rows', classes).items() if isinstance(c, dict) and c.get('class') == 'made-on-mac'}
        self.assertTrue(rows)
        self.assertEqual(sorted(rows - set(w['rows'])), [])
        self.assertTrue(all(isinstance(v, (int, float)) and v >= 0 for v in w['rows'].values()))

    def test_a_failed_producer_stops_the_rest(self):
        self.assertEqual(self.steps(b'a', b_fails=True), (['a', 'b'], ['b']))

    def test_the_installer_art_is_made_from_the_basesystem_the_ipsw_stream_decodes(self):
        import types
        calls = []
        r = types.SimpleNamespace(input=lambda row: self.d / ('input-' + row), work=self.work, dry=True,
                                  stream=lambda row: ('ipsw-of-' + row, ['--pins', 'p.json']),
                                  sh=lambda *cmd, **k: calls.append([str(c) for c in cmd]))
        self.row('golden_gate_basesystem', self.d / 'bs.dmg', None)
        self.row('golden_gate_installer_art', self.d / 'art.tar', None)
        todo = M['steps'](r, [self.lock], {'golden_build': 'G', 'donor_build': 'D'})
        order = [rows[0] for rows, _ in todo]
        self.assertLess(order.index('golden_gate_basesystem'), order.index('golden_gate_installer_art'))
        fns = dict((rows[0], fn) for rows, fn in todo)
        fns['golden_gate_basesystem']()
        fns['golden_gate_installer_art']()
        stream, art = calls
        self.assertIn('pipeline/unpack/ipsw-stream', stream)
        self.assertEqual(stream[stream.index('--roles') + 1], 'basesystem')
        self.assertEqual(stream[stream.index('--ipsw') + 1], 'ipsw-of-ipsw_27_0')
        self.assertIn('--pins', stream)
        self.assertEqual(art[-3:], ['pipeline/unpack/installer-art', str(self.d / 'input-golden_gate_basesystem'),
                                    str(self.d / 'art.tar')])
        self.assertIn('golden_gate_installer_art', M['step_rows']())

    def test_ipsw_stream_refuses_an_unknown_role(self):
        import subprocess, sys
        p = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/unpack/ipsw-stream'), '--ipsw', 'x.ipsw',
                            '--board', 'j293ap', '--out', str(self.d / 'out'), '--trust-local', '--roles', 'kernel'],
                           capture_output=True, text=True)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn('--roles', p.stderr)
        self.assertFalse((self.d / 'out').exists())

    def test_runtime_tool(self):
        top = self.d / 'runtime'; (top / 'tools').mkdir(parents=True)
        dev = self.d / 'dev-tool'; dev.write_text('#!/bin/sh\n')
        with mock.patch.dict(os.environ, {'HAO_RUNTIME_ON_MAC': str(dev)}):
            with self.assertRaises(M['Failed']) as e:
                M['find_runtime_tool'](top)
            self.assertIn('--dev-runtime-tool', str(e.exception))
            self.assertEqual(M['find_runtime_tool'](top, dev), dev)
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop('HAO_RUNTIME_ON_MAC', None)
            with self.assertRaises(M['Failed']):
                M['find_runtime_tool'](top)
            with self.assertRaises(M['Failed']):
                M['find_runtime_tool'](top, self.d / 'missing')
            placed = top / 'tools/hao-runtime-on-mac'; placed.write_text('#!/bin/sh\n')
            self.assertEqual(M['find_runtime_tool'](top, dev), placed)


if __name__ == '__main__':
    unittest.main()


class ProducerConsole(unittest.TestCase):
    def test_child_diagnostics_and_progress_are_forwarded(self):
        import sys
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, HAO_EVENTS='1'):
            log, screen = io.StringIO(), io.StringIO()
            run = M['Run']([], Path(d), log, False)
            with redirect_stdout(screen):
                run.sh(sys.executable, '-c', 'print("child diagnostic"); print(\'@hao {"ev":"progress","done":1,"total":2,"unit":"bytes"}\')')
            self.assertIn('child diagnostic', log.getvalue())
            self.assertIn('child diagnostic', screen.getvalue())
            self.assertIn('@hao {"ev":"progress"', screen.getvalue())
