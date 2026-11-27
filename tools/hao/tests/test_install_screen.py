"""User-facing install screens and truthful counters, without touching disks."""
import contextlib
import io
import os
from pathlib import Path
import runpy
import sys
import tempfile
import unittest
import warnings
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parent / 'src')]
import console_ui as CON
import progress as PROG
from test_progress import Pipe, Tty, render
from test_cli import FakeMac, ns


class InstallScreen(unittest.TestCase):
    def test_default_dry_run_at_80_and_100_columns(self):
        hao = runpy.run_path(str(HERE.parent / 'hao'))
        build = hao['BUILD']
        for width in (80, 100):
            out = Pipe()
            with warnings.catch_warnings(), mock.patch.dict(os.environ, COLUMNS=str(width), NO_COLOR='1'), \
                 mock.patch.object(hao['REP'], 'save_log', return_value=None), \
                 mock.patch.object(build, 'resolve', build.resolve), \
                 mock.patch.object(build, 'show_steps', build.show_steps), \
                 contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
                warnings.simplefilter('ignore', ResourceWarning)
                rc = hao['guarded'](lambda a, c: build.install(a, c, FakeMac(root_device='disk9s1')), log='install')(ns(disk='disk0'))
            self.assertEqual(rc, 0, out.getvalue())
            screen = out.getvalue()
            self.assertIn('[8/8] Making the disk bootable', screen)
            for word in ('Packs', 'recipe', 'BootKC', 'Golden Gate', 'donors', 'Traceback', 'waiver'):
                self.assertNotIn(word, screen)
            self.assertLessEqual(max(map(len, screen.splitlines())), width, repr(max(screen.splitlines(), key=len)))

    def test_failure_and_unknown_substeps_never_echo_backend_text(self):
        _, out, log, _, c = render('STEP cache-build\nSTEP recipe private-name build\nsecret/path error: failed\n', rc=1)
        self.assertNotIn('private-name', out)
        self.assertNotIn('secret/path', out)
        self.assertIn('secret/path', log)
        self.assertFalse([e for e in c.events if e['ev'] == 'task.end'][-1]['ok'])
        self.assertFalse([e for e in c.events if e['ev'] == 'step.end'][-1]['ok'])

    def test_rates_are_measured_and_operations_reset(self):
        now = [0.0]
        c = CON.Console('steps', out=Pipe(), env={}, clock=lambda: now[0])
        r = PROG.Runner(c, 'install')
        view = PROG.Assembly(r)
        view.start()
        view.step('golden-system')
        def event(done):
            view.event(dict(ev='progress', done=done, total=100_000_000, unit='bytes',
                            operation='copy-system', files_done=done // 1_000_000, files_total=100))
        event(0)
        now[0] = 2
        event(2_000_000)
        self.assertNotIn('MB/s', view.task.tail)          # 2 s measured: no rate, no time left yet
        self.assertNotIn('left', view.task.tail)
        now[0] = 10
        event(10_000_000)
        self.assertIn('1.0 MB/s', view.task.tail)
        self.assertIn('1m 30s left', view.task.tail)
        self.assertIn('10 of 100 files', view.task.detail)
        self.assertNotIn('logical', view.task.detail)
        self.assertEqual([e for e in c.events if e['ev'] == 'install.progress'][-1]['rate'], 1_000_000)
        self.assertNotIn('%', view.footer())
        view.step('group-volumes')
        self.assertIsNone(view.task.total)
        view.step('cache-build')
        view.event(dict(ev='progress', done=3, total=10, unit='libraries', operation='Checking Swift libraries'))
        self.assertEqual(view.task.description, 'Checking Swift libraries')
        self.assertNotIn('MB/s', view.task.tail)
        view.end(0)

    def test_a_stalled_or_starting_copy_shows_no_rate_or_days_left(self):
        # beta.2 in a VM showed "0.0 MB/s · about 200h left" while the copy started
        now = [0.0]
        c = CON.Console('steps', out=Pipe(), env={}, clock=lambda: now[0])
        view = PROG.Assembly(PROG.Runner(c, 'install'))
        view.start()
        view.step('golden-system')
        def event(done):
            view.event(dict(ev='progress', done=done, total=21_700_000_000, unit='bytes', operation='copy-system',
                            files_done=1, files_total=329_914))
        event(1_400_000_000)
        for t in (1, 5, 30, 60):
            now[0] = t
            event(1_400_000_000 + t * 1000)
            self.assertNotIn('0.0 MB/s', view.task.tail)
            self.assertNotIn('h left', view.task.tail)
        view.end(0)

    def test_in_the_installer_window_a_failure_points_at_its_report_choice(self):
        # the Recovery has no Terminal to type /Volumes/HAO/report in; the window offers R instead
        import subprocess
        code = ('import sys; sys.path.insert(0, %r); import installer; print(installer.REPORT)'
                % str(HERE.parent / 'src'))
        for env, want, never in (({'HAO_STICK': '/Volumes/HAO', 'HAO_INSTALLER_SESSION': '1'}, 'choose R', '/report'),
                                 ({'HAO_STICK': '/Volumes/HAO'}, '/Volumes/HAO/report', 'choose R')):
            out = subprocess.run([sys.executable, '-I', '-B', '-c', code], capture_output=True, text=True, check=True,
                                 env=dict({k: v for k, v in os.environ.items()
                                           if k not in ('HAO_STICK', 'HAO_INSTALLER_SESSION')}, **env)).stdout
            self.assertIn(want, out)
            self.assertNotIn(never, out)

    def test_validated_recipe_log_messages_drive_progress(self):
        import cachebuild_ui as cachebuild
        c = CON.Console('steps', out=Pipe(), env={})
        view = PROG.Assembly(PROG.Runner(c, 'install'))
        view.start()
        view.step('recipe darwin27-kernel')
        view.line('Linked the Darwin 27 kernel (built): Boot 0123456789abcdef and System collections')
        self.assertEqual(view.counter['done'], 2)
        view.step('cache-build')
        view.line('Shared cache: Rebuilding the shared cache; details: /private/work/build.log')
        self.assertEqual(view.task.description, 'Preparing system libraries')
        self.assertIsNone(view.task.total)
        view.line('Shared cache: Still rebuilding: emit')
        self.assertEqual(view.task.description, 'Laying out system libraries')
        self.assertEqual(cachebuild.cache_activity('emit'), 'Laying out system libraries')
        self.assertIsNone(cachebuild.cache_activity('internal/path: failed'))
        view.end(0)

    def test_old_producer_output_is_translated_without_changing_producer(self):
        import cachebuild_ui as cachebuild
        c = CON.Console('steps', out=Pipe(), env={})
        log = io.StringIO()
        with mock.patch.dict(os.environ, HAO_EVENTS='1'), contextlib.redirect_stdout(io.StringIO()) as events:
            result = cachebuild.run_logged([sys.executable, '-c',
                "print('Read cache and selected providers'); print('emit'); print('private detail')"],
                env=os.environ, stdout=log, stderr=None, console=c)
        self.assertEqual(result.returncode, 0)
        self.assertIn('Reading system libraries', events.getvalue())
        self.assertIn('Laying out system libraries', events.getvalue())
        self.assertNotIn('private detail', events.getvalue())
        self.assertIn('private detail', log.getvalue())

    def test_install_and_report_crashes_keep_traceback_in_log_only(self):
        hao = runpy.run_path(str(HERE.parent / 'hao'))
        for command in ('install', 'report'):
            output, events = Pipe(), []
            def fail(a, c):
                raise OSError('private internal path')
            with mock.patch.dict(hao['guarded'].__globals__, hook_backends=lambda *a: None, finish_line=lambda *a: None), \
                 mock.patch.object(hao['REP'], 'save_log', side_effect=lambda command, argv, rows: events.extend(rows)), \
                 contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                self.assertEqual(hao['guarded'](fail, log=command)(ns()), 1)
            self.assertNotIn('Traceback', output.getvalue())
            self.assertNotIn('private internal path', output.getvalue())
            self.assertTrue(any('Traceback' in e.get('traceback', '') for e in events))

class NestedCancellation(unittest.TestCase):
    def test_cancel_stops_cache_producer_that_ignores_interrupt(self):
        self.check_cancel('cachebuild_ui')

    def test_cancel_stops_frozen_recipe_producer(self):
        self.check_cancel('cachebuild')

    def check_cancel(self, module):
        import signal
        import subprocess
        import time
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            pidfile = root / 'producer.pid'
            inner = ("import os,signal,time,pathlib; signal.signal(signal.SIGINT,signal.SIG_IGN); "
                     "pathlib.Path(%r).write_text(str(os.getpid())); time.sleep(120)" % str(pidfile))
            outer = ("import sys,os; sys.path.insert(0,%r); import %s as cachebuild; "
                     "c=type('C',(),{'item':lambda *a:None})(); "
                     "log=open(%r,'w'); cachebuild.run_logged([sys.executable,'-c',%r],env=os.environ,stdout=log,stderr=None,console=c)"
                     % (str(HERE.parent / 'src'), module, str(root / 'cache.log'), inner))
            if module == 'cachebuild':
                stages = HERE.parents[2] / 'pipeline/stages/golden-image.py'
                outer = ("import runpy,pathlib,sys; m=runpy.run_path(%r); "
                         "m['Commands'](pathlib.Path(%r)).run(['/bin/sh','-c',"
                         "'\"$@\"', 'recipe',sys.executable,'-c',%r])"
                         % (str(stages), str(root), outer))
            driver = ("import sys; sys.path.insert(0,%r); import console_ui as console; import progress; "
                      "c=console.Console('quiet'); r=progress.Runner(c,'install',log=%r)\n"
                      "try: r([sys.executable,'-c',%r])\nexcept KeyboardInterrupt: sys.exit(130)"
                      % (str(HERE.parent / 'src'), str(root / 'install.log'), outer))
            process = subprocess.Popen([sys.executable, '-c', driver], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            producer = None
            try:
                deadline = time.monotonic() + 10
                while not pidfile.exists() and time.monotonic() < deadline:
                    time.sleep(.05)
                self.assertTrue(pidfile.exists())
                producer = int(pidfile.read_text())
                process.send_signal(signal.SIGINT)
                process.communicate(timeout=35)
                self.assertEqual(process.returncode, 130)
                deadline = time.monotonic() + 3
                while time.monotonic() < deadline:
                    try:
                        os.kill(producer, 0)
                    except ProcessLookupError:
                        break
                    time.sleep(.05)
                else:
                    self.fail('cache producer survived cancellation')
            finally:
                if process.poll() is None:
                    process.kill(); process.wait()
                if producer:
                    try:
                        os.kill(producer, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
