import importlib.machinery
import importlib.util
from pathlib import Path
import plistlib
import subprocess
import tempfile
import unittest
import os
import signal
import sys
import threading
import time
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]


def load(name):
    loader = importlib.machinery.SourceFileLoader('startup_'+name, str(ROOT/name))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


BUILD, PREPARE = load('installer-boot'), load('prepare')


class StartupTests(unittest.TestCase):
    def test_run_returns_stdout_without_stderr(self):
        """macOS 27's hdiutil prints a deprecation warning on stderr after its -plist output; mixed in, it broke
        attach (ExpatError "junk after document element") and stopped every USB installer build."""
        script = ("import plistlib, sys; sys.stdout.buffer.write(plistlib.dumps({'system-entities': []})); "
                  "sys.stdout.flush(); sys.stderr.write('hdiutil: WARNING: attach is deprecated\\n')")
        with patch.object(PREPARE.sys, 'stderr') as err:
            out = PREPARE.run(sys.executable, '-c', script)
        self.assertEqual(plistlib.loads(out), {'system-entities': []})
        self.assertIn('deprecated', ''.join(call.args[0] for call in err.write.call_args_list))

    def test_control_stdin_watcher_does_not_abort_exit(self):
        """With --control-stdin and the caller's pipe still open, the program's exit must be its own (here 1: not
        root), not SIGABRT from Python 3.14 finalizing while the watcher thread holds stdin's buffered-reader lock.
        That abort turned a finished Recovery preparation into "installer startup could not be prepared"."""
        child = subprocess.Popen([sys.executable, '-I', str(ROOT/'prepare'), '--control-stdin',
                                  '/nonexistent', '/nonexistent', '/nonexistent-out'],
                                 stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            deadline = time.monotonic() + 20
            while child.poll() is None and time.monotonic() < deadline:
                time.sleep(.05)
            self.assertIsNotNone(child.returncode, 'prepare did not exit')
            err = child.stderr.read().decode(errors='replace')
        finally:
            if child.poll() is None:
                child.kill()
            child.stdin.close()
            child.wait()
        self.assertNotIn('Fatal Python error', err)
        self.assertEqual(child.returncode, 0 if os.geteuid() == 0 else 1, err)

    def test_run_failure_carries_stderr(self):
        with patch.object(PREPARE.sys, 'stderr'):
            with self.assertRaises(subprocess.CalledProcessError) as caught:
                PREPARE.run(sys.executable, '-c', 'import sys; sys.stderr.write("no such image"); sys.exit(3)')
        self.assertEqual(caught.exception.returncode, 3)
        self.assertIn(b'no such image', caught.exception.stderr)

    def test_cancel_stops_descendants_after_command_leader_exits(self):
        with tempfile.TemporaryDirectory() as folder:
            pidfile = Path(folder)/'pid'
            inner = ('import signal,time,os,pathlib; signal.signal(signal.SIGTERM,signal.SIG_IGN); '
                     'pathlib.Path(%r).write_text(str(os.getpid())); time.sleep(120)' % str(pidfile))
            outer = ('import subprocess,sys,time,pathlib; subprocess.Popen([sys.executable,"-c",%r]); '
                     'p=pathlib.Path(%r)\nwhile not p.exists(): time.sleep(.01)' % (inner, str(pidfile)))
            def cancel():
                deadline = time.monotonic()+5
                while not pidfile.exists() and time.monotonic() < deadline:
                    time.sleep(.01)
                PREPARE.CANCELLED.set()
            watcher = threading.Thread(target=cancel)
            watcher.start()
            try:
                with self.assertRaises(KeyboardInterrupt):
                    PREPARE.run(sys.executable, '-c', outer)
                self.assertTrue(pidfile.exists())
                pid = int(pidfile.read_text())
                deadline = time.monotonic()+2
                while time.monotonic() < deadline:
                    try:
                        os.kill(pid, 0)
                    except ProcessLookupError:
                        break
                    time.sleep(.02)
                else:
                    self.fail('command descendant survived cancellation')
            finally:
                watcher.join()
                PREPARE.CANCELLED.clear()
                if pidfile.exists():
                    try:
                        os.kill(int(pidfile.read_text()), signal.SIGKILL)
                    except ProcessLookupError:
                        pass

    def test_cleanup_command_has_a_deadline_even_after_cancellation(self):
        PREPARE.CANCELLED.set()
        try:
            with PREPARE.cleanup(), patch.object(PREPARE.time, 'monotonic', side_effect=[0, 6]):
                with self.assertRaises(subprocess.TimeoutExpired):
                    PREPARE.run(sys.executable, '-c', 'import time; time.sleep(120)')
        finally:
            PREPARE.CANCELLED.clear()

    def test_terminal_runs_directly_without_echo_or_shell_prompt(self):
        settings = BUILD.profile()['Window Settings']['hao installer']
        self.assertTrue(settings['RunCommandAsShell'])
        self.assertEqual(settings['ShellExitAction'], 2)
        self.assertEqual(settings['WindowTitle'], 'hao installer')
        self.assertFalse(any(value for key, value in settings.items() if key.startswith('Show')))

    def test_attached_image_detaches_even_after_bad_attach_output(self):
        image = Path('/private/test/writable.dmg')
        commands = []
        def run(*argv):
            commands.append(argv)
            if 'attach' in argv:
                return b'not a plist'
            if 'info' in argv:
                return plistlib.dumps({'images': [
                    {'image-path': '/another/image.dmg', 'system-entities': [{'dev-entry': '/dev/disk8'}]},
                    {'image-path': str(image), 'system-entities': [{'dev-entry': '/dev/disk9'}]}]})
            return b''
        with patch.object(PREPARE, 'run', run), self.assertRaises(plistlib.InvalidFileException):
            with PREPARE.attached_image(image):
                self.fail('malformed attach result reached the caller')
        self.assertEqual(commands[-1], ('/usr/bin/hdiutil', 'detach', '/dev/disk9'))
        self.assertFalse(any('detach' in c and '/dev/disk8' in c for c in commands))

    def test_failed_detach_retries_only_the_private_image(self):
        image = Path('/private/test/writable.dmg')
        commands = []
        def run(*argv):
            commands.append(argv)
            if 'attach' in argv:
                return plistlib.dumps({'system-entities': []})
            if 'info' in argv:
                return plistlib.dumps({'images': [{'image-path': str(image),
                                                   'system-entities': [{'dev-entry': '/dev/disk9'}]}]})
            if 'detach' in argv and '-force' not in argv:
                raise subprocess.CalledProcessError(1, argv)
            return b''
        with patch.object(PREPARE, 'run', run):
            with PREPARE.attached_image(image):
                pass
        self.assertEqual(commands[-1], ('/usr/bin/hdiutil', 'detach', '-force', '/dev/disk9'))

    def test_failed_cleanup_never_recursively_deletes_attached_image(self):
        with tempfile.TemporaryDirectory() as parent:
            active = None
            def run(*argv):
                return plistlib.dumps({'images': [{'image-path': str(active/'writable.dmg')}]})
            with patch.object(PREPARE, 'run', run), patch.object(PREPARE.shutil, 'rmtree') as remove:
                with self.assertRaisesRegex(RuntimeError, 'cleanup could not be confirmed'):
                    with PREPARE.workspace(parent) as work:
                        active = work
                        (work/'keep').write_text('still mounted')
                remove.assert_not_called()
                self.assertTrue((work/'keep').is_file())

    def test_cleanup_unknown_census_retains_workspace(self):
        with tempfile.TemporaryDirectory() as parent:
            with patch.object(PREPARE, 'run', side_effect=OSError('census unavailable')):
                with self.assertRaisesRegex(RuntimeError, 'cleanup could not be confirmed'):
                    with PREPARE.workspace(parent) as work:
                        (work/'output.dmg').write_bytes(b'completed output is not cleanup proof')
                self.assertTrue(work.is_dir())

    def session(self, folder, answers, install_rc=1, locked=False):
        """Run src/session.sh with its fixed paths moved into FOLDER: a USB drive whose install exits INSTALL_RC and
        whose report records that it ran. Returns (output, ran: the drive's commands in order)."""
        folder = Path(folder)
        drive = folder/'HAO'
        drive.mkdir()
        log = folder/'ran'
        (drive/'install').write_text('echo install >> %s\nexit %d\n' % (log, install_rc))
        (drive/'report').write_text('echo report >> %s\necho report written\n' % log)
        text = (ROOT/'src/session.sh').read_text()
        for old, new in (('/Volumes/HAO', str(drive)), ('/private/var/run/hao-installer-session', str(folder/'lock')),
                         ('/System/Library/CoreServices/hao-installer/foreground', 'true'), ('"$(id -u)"', '0')):
            self.assertIn(old, text)
            text = text.replace(old, new)
        if locked:
            (folder/'lock').mkdir()
        script = folder/'session.sh'
        script.write_text(text)
        result = subprocess.run(['/bin/sh', str(script)], input=answers, capture_output=True, text=True, timeout=30)
        return result.stdout, log.read_text().split() if log.exists() else []

    def test_a_stopped_install_offers_the_report_in_the_window(self):
        # Recovery has no plain Terminal (Utilities > Terminal reopens this window): the session saves the report
        with tempfile.TemporaryDirectory() as folder:
            out, ran = self.session(folder, 'R\n')
        self.assertEqual(ran, ['install', 'report'])
        self.assertIn('save a report for developers onto the USB installer', out)
        self.assertIn('report written', out)
        with tempfile.TemporaryDirectory() as folder:
            out, ran = self.session(folder, '\n')                    # Return: try again
        self.assertEqual(ran, ['install', 'install'])
        with tempfile.TemporaryDirectory() as folder:
            out, ran = self.session(folder, 'r\n', locked=True)       # a second window also offers it
        self.assertEqual(ran, ['report'])
        self.assertIn('already open in another window', out)

    def test_recovery_does_not_offer_reinstall_macos(self):
        # beta.2's Recovery listed "Reinstall macOS Tahoe", which downloads a stock macOS these Macs cannot start
        buttons = [dict(TitleKey='Restore from Time Machine', Path='/tm'),
                   dict(BundlePath='/Install macOS Tahoe.app', IsInstallAssistant=True,
                        Path='/Install macOS Tahoe.app/Contents/MacOS/InstallAssistant', Arguments=['-RunInOSIEnv']),
                   dict(TitleKey='Disk Utility', Path='/du')]
        menu = [dict(TitleKey='Terminal', Path='/t')]
        for fmt in (plistlib.FMT_BINARY, plistlib.FMT_XML):
            with tempfile.TemporaryDirectory() as folder:
                path = Path(folder)/PREPARE.UTILITIES
                path.parent.mkdir(parents=True)
                path.write_bytes(plistlib.dumps(dict(Buttons=buttons, Menu=menu), fmt=fmt))
                os.chmod(path, 0o640)
                self.assertEqual(PREPARE.hide_reinstall(path), 1)
                data = plistlib.loads(path.read_bytes())
                self.assertEqual([b.get('TitleKey') for b in data['Buttons']], ['Restore from Time Machine', 'Disk Utility'])
                self.assertEqual(data['Menu'], menu)
                self.assertEqual(path.read_bytes().startswith(b'bplist'), fmt == plistlib.FMT_BINARY)
                self.assertEqual(path.stat().st_mode & 0o777, 0o640)
                self.assertEqual(PREPARE.hide_reinstall(path), 0)
        self.assertEqual(PREPARE.hide_reinstall('/nonexistent/Utilities.plist'), 0)

    def test_prepare_refuses_unprivileged_and_device_inputs(self):
        with patch.object(PREPARE.os, 'geteuid', return_value=501):
            with self.assertRaisesRegex(RuntimeError, 'administrator'):
                PREPARE.prepare('/dev/disk0', 'assets', 'output')
        with patch.object(PREPARE.os, 'geteuid', return_value=0):
            with self.assertRaisesRegex(ValueError, 'regular disk image'):
                PREPARE.prepare('/dev/null', 'assets', 'output')


if __name__ == '__main__':
    unittest.main()


class RecoveryRecipes(unittest.TestCase):
    """prepare --recipes: the recovery recipes' declared files (rec-files.py's files.txt) into the opened BaseSystem."""

    def staged(self, root, recipes):
        staged = Path(root)/'rec'
        for i, (name, lines, files) in enumerate(recipes):
            folder = staged/('%02d-%s' % (i + 1, name))
            folder.mkdir(parents=True)
            (folder/'files.txt').write_text(''.join(l + '\n' for l in lines))
            for rel, data in files.items():
                (folder/rel).parent.mkdir(parents=True, exist_ok=True)
                (folder/rel).write_bytes(data)
        return staged

    def test_move_install_contents(self):
        with tempfile.TemporaryDirectory() as d:
            mount = Path(d)/'mount'
            (mount/'Install macOS Tahoe.app/Contents/MacOS').mkdir(parents=True)
            button = mount/'Install macOS Tahoe.app/Contents/MacOS/InstallAssistant'
            button.write_bytes(b'apple')
            os.chmod(button, 0o751)
            (mount/'usr/bin').mkdir(parents=True)
            (mount/'usr/bin/old').write_bytes(b'old')
            staged = self.staged(d, [
                ('rec-a', ['move|usr/bin/old.orig|usr/bin/old', 'install|usr/local/ssdtools/tool|build/tool|0755'],
                 {'build/tool': b'tool'}),
                ('rec-reinstall', ['contents|Install macOS Tahoe.app/Contents/MacOS/InstallAssistant|build/ia'],
                 {'build/ia': b'ours'})])
            owners = []
            names = PREPARE.install_recipes(mount, staged, chown=lambda p, u, g: owners.append(Path(p)))
            self.assertEqual(names, ['rec-a', 'rec-reinstall'])
            self.assertEqual((mount/'usr/bin/old.orig').read_bytes(), b'old')
            self.assertFalse((mount/'usr/bin/old').exists())
            tool = mount/'usr/local/ssdtools/tool'
            self.assertEqual((tool.read_bytes(), oct(tool.stat().st_mode & 0o777)), (b'tool', '0o755'))
            self.assertIn(mount/'usr/local', owners)               # missing parents made root:wheel
            self.assertEqual((button.read_bytes(), oct(button.stat().st_mode & 0o777)), (b'ours', '0o751'))

    def test_refuses_what_needs_the_vm_and_paths_that_leave(self):
        for recipe, why in ((('rec-wifi', ['system|System/Library/PrivateFrameworks/IO80211.framework'], {}),
                             'root-patched System'),
                            (('rec-x', ['install|../escape|f|0644'], {'f': b'x'}), 'leaves the Recovery'),
                            (('rec-y', ['install|/abs|f|0644'], {'f': b'x'}), 'leaves the Recovery')):
            with tempfile.TemporaryDirectory() as d:
                (Path(d)/'mount').mkdir()
                with self.assertRaises(ValueError) as x:
                    PREPARE.install_recipes(Path(d)/'mount', self.staged(d, [recipe]), chown=lambda *a: None)
                self.assertIn(why, str(x.exception))
        with tempfile.TemporaryDirectory() as d:
            (Path(d)/'mount').mkdir()
            staged = self.staged(d, [('rec-audio', [], {})])
            (next(staged.iterdir())/'kexts.txt').write_text('com.apple.driver.AppleHDA\n')
            with self.assertRaises(ValueError) as x:
                PREPARE.install_recipes(Path(d)/'mount', staged, chown=lambda *a: None)
            self.assertIn('kernel collection', str(x.exception))
