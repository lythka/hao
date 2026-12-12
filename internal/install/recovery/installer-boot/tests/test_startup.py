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
                                  '/nonexistent', '/nonexistent-out'],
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

    def test_the_agent_runs_the_session_with_no_window(self):
        agent = BUILD.agent()
        self.assertEqual(agent['ProgramArguments'], ['/bin/sh', '/System/Library/CoreServices/hao-installer/session.sh'])
        self.assertEqual((agent['RunAtLoad'], agent['LimitLoadToSessionType']), (True, ['Aqua']))
        self.assertNotIn('KeepAlive', agent)
        self.assertEqual(agent['StandardOutPath'], agent['StandardErrorPath'])
        text = (ROOT/'src/session.sh').read_text()
        self.assertIn(agent['StandardOutPath'], text)                 # the session's own log, which hao report reads
        for gone in ('Terminal', 'foreground', 'read -r', '/bin/sh -i', '"$DRIVE/install"\n'):
            self.assertNotIn(gone, text)                              # nothing to see, nothing to answer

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

    def session(self, folder, drive=True, locked=False):
        """Run src/session.sh with its fixed paths moved into FOLDER (an installer drive there or not, the network
        search finding nothing). Returns (exit status, its log, what ran from the drive)."""
        folder = Path(folder)
        disk = folder/'HAO'
        disk.mkdir()
        ran = folder/'ran'
        if drive:
            (disk/'install').write_text('echo install >> %s\n' % ran)
        text = (ROOT/'src/session.sh').read_text()
        for old, new in (('/Volumes/HAO', str(disk)), ('/private/var/run/hao-installer-session', str(folder/'lock')),
                         ('/private/var/log/hao-installer-session.log', str(folder/'log')), ('"$(id -u)"', '0'),
                         ('-lt 60', '-lt 1'), ('/usr/local/ssdtools/ssdinstall', str(folder/'none'))):
            self.assertIn(old, text)
            text = text.replace(old, new)
        if locked:
            (folder/'lock').mkdir()
        script = folder/'session.sh'
        script.write_text(text)
        result = subprocess.run(['/bin/sh', str(script)], capture_output=True, text=True, timeout=30,
                                stdin=subprocess.DEVNULL)
        self.assertEqual((result.stdout, result.stderr), ('', ''))   # nothing on a terminal: all of it in the log
        log = (folder/'log').read_text() if (folder/'log').exists() else ''
        return result.returncode, log, ran.read_text().split() if ran.exists() else []

    def test_the_session_runs_nothing_from_the_drive_and_logs(self):
        with tempfile.TemporaryDirectory() as folder:
            rc, log, ran = self.session(folder)
            self.assertFalse((Path(folder)/'lock').exists())
        self.assertEqual((rc, ran), (0, []))                          # install is the installer window's, on a click
        self.assertIn('Install macOS Golden Gate takes hao and its kit from it', log)
        with tempfile.TemporaryDirectory() as folder:
            rc, log, ran = self.session(folder, drive=False)
        self.assertEqual(rc, 1)
        self.assertIn('no installer drive, and no Mac offers this installer on the network', log)
        with tempfile.TemporaryDirectory() as folder:
            rc, log, ran = self.session(folder, locked=True)
        self.assertEqual((rc, ran), (0, []))
        self.assertIn('already running', log)

    def test_prepare_refuses_unprivileged_and_device_inputs(self):
        with patch.object(PREPARE.os, 'geteuid', return_value=501):
            with self.assertRaisesRegex(RuntimeError, 'administrator'):
                PREPARE.prepare('/dev/disk0', [], 'output')
        with patch.object(PREPARE.os, 'geteuid', return_value=0):
            with self.assertRaisesRegex(ValueError, 'regular disk image'):
                PREPARE.prepare('/dev/null', [], 'output')




class RecoveryOverlay(unittest.TestCase):
    """prepare installs the Recovery's overlays with the one overlay installer (disk/priv) and does no file
    work of its own."""

    def overlay(self, root):
        import hashlib, json
        folder = Path(root)/'recovery'
        files = {'usr/local/ssdtools/tool': b'tool', 'System/Library/LaunchDaemons/x.plist': b'<plist/>'}
        meta = {}
        for rel, data in files.items():
            (folder/'files'/rel).parent.mkdir(parents=True, exist_ok=True)
            (folder/'files'/rel).write_bytes(data)
            meta[rel] = dict(sha256=hashlib.sha256(data).hexdigest(), mode='0755' if 'tool' in rel else '0644',
                             owner='root:wheel', flags=[])
        (folder/'manifest.json').write_text(json.dumps(dict(format=1, pack='recovery', phase='installer', files=meta)))
        return folder

    def test_installs_through_go(self):
        with tempfile.TemporaryDirectory() as d:
            tool = Path(d)/'hao-patch'
            subprocess.run(['go', 'build', '-o', tool, './cmd/hao-patch'], cwd=ROOT.resolve().parents[3], check=True)
            self.enterContext(patch.object(PREPARE, 'PATCH', tool))
            mount = Path(d)/'mount'
            mount.mkdir()
            overlay = self.overlay(d)
            if os.geteuid() == 0:
                PREPARE.install_overlays(mount, [overlay])
            else:       # owners cannot be set without root: the files are written, then prepare stops
                with self.assertRaisesRegex(RuntimeError, 'owners or flags were not set'):
                    PREPARE.install_overlays(mount, [overlay])
            tool = mount/'usr/local/ssdtools/tool'
            self.assertEqual((tool.read_bytes(), oct(tool.stat().st_mode & 0o777)), (b'tool', '0o755'))
            self.assertFalse((mount/'private/var/db/hao').exists())       # the record stays outside the image

    def test_prepare_has_no_file_work_of_its_own(self):
        text = (ROOT/'prepare').read_text()
        for gone in ('hide_reinstall', 'install_recipes', 'tarfile', 'copyfileobj'):
            self.assertNotIn(gone, text)


if __name__ == '__main__':
    unittest.main()


class SessionSearch(unittest.TestCase):
    """No installer drive within 60 s: the session takes hao from the Mac this Recovery started from, checked first."""

    def test_order_and_checks(self):
        text = (ROOT/'src'/'session.sh').read_text()
        wait, net = text.index('while [ ! -f "$DRIVE/install" ] && [ "$n" -lt 60 ]'), text.index('\nif network; then')
        self.assertLess(wait, net)                                  # the drive first, then the network
        body = text[text.index('network() {'):text.index('\n}\n', text.index('network() {'))]
        self.assertLess(body.index('hashlib'), body.index('tar -xf'))     # checked against SHA256SUMS before unpacking
        for need in ('find-servers', '/files/$f', 'hao-$version.tar', '/usr/local/hao/python/bin/python3.12',
                     '/private/var/tmp/hao/server'):
            self.assertIn(need, text)
        self.assertNotIn('ssh-keygen', body)                        # the Recovery has none (release/stages list)
        r = subprocess.run(['sh', '-n', str(ROOT/'src'/'session.sh')], capture_output=True)
        self.assertEqual(r.returncode, 0, r.stderr)
