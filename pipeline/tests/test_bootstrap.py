"""Bootstrap refusals with real SSH signatures and an offline transport fixture. The bootstrap runs on a terminal
(script(1) gives it one), as under `curl ... | sh` in Terminal; its output is the terminal's."""
import hashlib
import io
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest import mock

TOP = Path(__file__).resolve().parents[2]


@unittest.skipUnless(shutil.which('ssh-keygen') and shutil.which('plutil'), 'macOS signature tools')
class BootstrapTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.mirror = self.root / 'mirror'
        self.mirror.mkdir()
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        self.key = self.root / 'test-key'
        subprocess.run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', str(self.key)], check=True)
        template = (TOP / 'pipeline/bootstrap.sh').read_text()
        self.script = self.root / 'hao'
        # Only the test copy uses a shim PATH; published bootstraps use system tools.
        template = template.replace('PATH=/usr/bin:/bin:/usr/sbin:/sbin',
                                    'PATH=' + shlex.quote(str(self.bin)) + ':/usr/bin:/bin:/usr/sbin:/sbin')
        self.script.write_text(template.replace('@VERSION@', 'fixture').replace('@KEY@', self.key.with_suffix('.pub').read_text().strip()).replace('@UNSIGNED@', 'false'))
        self.shim('curl', '#!/bin/sh\nfor arg do case "$arg" in http://*|https://*) url=$arg;; esac; done\n'
                  + 'printf "%s\\n" "$url" >> ' + shlex.quote(str(self.root / 'urls')) + '\n'
                  + 'for last do :; done\ncp ' + shlex.quote(str(self.mirror)) + '/"${url##*/}" "$last"\n')
        self.shim('uname', '#!/bin/sh\necho arm64\n')
        self.kit = self.archive('kit.tar.gz', {'tools/hao/hao': b'fixture', 'pipeline/SOURCE_COMMIT': b'fixture'})
        self.python = self.archive('python.tar.gz', {'python/bin/python3.12': b'#!/bin/sh\nexit 0\n'})
        self.manifest = {'release': 'fixture', 'version': 'fixture',
                         'bootstrap': {'kit': self.kit, 'python_arm64': self.python}}
        self.sign()

    def shim(self, name, text):
        path = self.bin / name
        path.write_text(text)
        path.chmod(0o755)

    def archive(self, name, files):
        path = self.mirror / name
        with tarfile.open(path, 'w:gz') as archive:
            for name_, data in files.items():
                info = tarfile.TarInfo(name_)
                info.size, info.mode = len(data), 0o755
                archive.addfile(info, io.BytesIO(data))
        return dict(url='https://fixture.invalid/' + name, size=path.stat().st_size,
                    sha256=hashlib.sha256(path.read_bytes()).hexdigest())

    def sign(self):
        release = self.mirror / 'release.json'
        release.write_text(json.dumps(self.manifest))
        (self.mirror / 'SHA256SUMS').write_text(hashlib.sha256(release.read_bytes()).hexdigest() + '  release.json\n')
        for name in ('release.json', 'SHA256SUMS'):
            path = self.mirror / name
            Path(str(path) + '.sig').unlink(missing_ok=True)
            subprocess.run(['ssh-keygen', '-Y', 'sign', '-f', str(self.key), '-n', 'hao-release', str(path)],
                           check=True, capture_output=True)

    def run_bootstrap(self, env=None, terminal=True):
        """The bootstrap with `doctor`, on a terminal (TERMINAL) or with none; .stderr is everything it printed."""
        cmd = ['/bin/sh', str(self.script), 'doctor']
        if terminal:
            cmd = ['/usr/bin/script', '-q', '/dev/null'] + cmd
        r = subprocess.run(cmd, cwd=self.root, capture_output=True, text=True, stdin=subprocess.DEVNULL,
                           start_new_session=True, env=env)
        r.stderr = (r.stdout + r.stderr).replace('\r\n', '\n')
        return r

    def test_success_and_verified_download_resume(self):
        first = self.run_bootstrap()
        self.assertEqual(first.returncode, 0, first.stderr)
        (self.mirror / 'kit.tar.gz').unlink()
        (self.mirror / 'python.tar.gz').unlink()
        second = self.run_bootstrap()
        self.assertEqual(second.returncode, 0, second.stderr)

    def test_kit_files_keep_their_usual_permissions(self):
        # input rows are checked by content and permission bits: the kit must not be unpacked with a private mask
        self.assertEqual(self.run_bootstrap().returncode, 0)
        work = self.root / 'hao-fixture'
        self.assertEqual(work.stat().st_mode & 0o777, 0o700)                     # others stay out of the folder
        self.assertEqual((work / 'kit/tools/hao/hao').stat().st_mode & 0o777, 0o755)
        self.assertEqual((work / 'kit/tools').stat().st_mode & 0o777, 0o755)
        self.assertEqual((work / 'kit/tools/hao/release.json').stat().st_mode & 0o777, 0o644)
        # hao-VERSION/hao: this release's hao for later commands (the report option names it)
        launcher = work / 'hao'
        self.assertEqual(launcher.stat().st_mode & 0o777, 0o755)
        self.assertIn('kit/tools/hao/hao', launcher.read_text())

    def app_release(self):
        """The fixture release with an app that says it ran; a Python that says hao ran, with its arguments."""
        self.python = self.archive('python.tar.gz', {'python/bin/python3.12': b'#!/bin/sh\n[ "$3" != -c ] || exit 0\necho "HAO $*"\n'})
        app = self.mirror / 'hao-app'
        app.write_text('#!/bin/sh\necho "APP args=$# stdin=$([ -t 0 ] && echo tty) kit=$(ls kit/tools/hao/release.json)"\n')
        self.manifest['bootstrap'] = {'kit': self.kit, 'python_arm64': self.python,
                                      'app': dict(url='https://fixture.invalid/hao-app', size=app.stat().st_size,
                                                  sha256=hashlib.sha256(app.read_bytes()).hexdigest())}
        self.sign()

    def on_terminal(self, *argv, **env):
        r = subprocess.run(['/usr/bin/script', '-q', '/dev/null', *map(str, argv)], cwd=self.root, capture_output=True,
                           text=True, stdin=subprocess.DEVNULL, start_new_session=True,
                           env=dict(os.environ, TERM='xterm-256color', **env))
        return r.stdout + r.stderr

    def test_without_a_command_the_app_opens_with_the_release_it_came_with(self):
        self.app_release()
        out = self.on_terminal('/bin/sh', self.script)
        self.assertIn('APP args=0 stdin=tty kit=kit/tools/hao/release.json', out)
        self.assertNotIn('HAO ', out)
        work = self.root / 'hao-fixture'
        self.assertEqual((work / 'hao-app').stat().st_mode & 0o777, 0o755)
        # the launcher it leaves does the same, and runs hao for a command
        self.assertIn('HAO ', self.on_terminal(work / 'hao', 'doctor'))

    def test_a_command_the_plain_questions_and_a_dumb_terminal_stay_with_hao(self):
        self.app_release()
        for argv, env, want in ((['doctor'], {}, 'hao doctor'), ([], {'HAO_CLI': '1'}, 'hao create-installer'),
                                ([], {'TERM': 'dumb'}, 'hao create-installer')):
            env = dict(env)
            term = env.pop('TERM', 'xterm-256color')
            r = subprocess.run(['/usr/bin/script', '-q', '/dev/null', '/bin/sh', str(self.script), *argv], cwd=self.root,
                               capture_output=True, text=True, stdin=subprocess.DEVNULL, start_new_session=True,
                               env=dict(os.environ, TERM=term, **env))
            self.assertIn(want, r.stdout, (argv, env, r.stdout))
            self.assertNotIn('APP ', r.stdout)

    def test_an_app_that_is_not_the_releases_is_refused(self):
        self.app_release()
        (self.mirror / 'hao-app').write_text('#!/bin/sh\necho "APP changed"\n')
        out = self.on_terminal('/bin/sh', self.script)
        self.assertIn('did not match the release', out)
        self.assertNotIn('APP changed', out)

    def test_bad_signature(self):
        (self.mirror / 'release.json').write_text('{}')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('bad signature', result.stderr)

    def test_replacement_failure_preserves_store(self):
        self.assertEqual(self.run_bootstrap().returncode, 0)
        sentinel = self.root/'hao-fixture/store/verified-sentinel'
        sentinel.write_text('keep')
        self.shim('mv', '#!/bin/sh\nfor last do :; done\n[ "$last" != runtime ] || exit 1\nexec /bin/mv "$@"\n')
        self.assertNotEqual(self.run_bootstrap().returncode, 0)
        self.assertEqual(sentinel.read_text(), 'keep')

    def test_symlinked_kit_refused(self):
        work = self.root/'hao-fixture'
        work.mkdir()
        outside = self.root/'outside'
        (outside/'store').mkdir(parents=True)
        sentinel = outside/'store/keep'
        sentinel.write_text('keep')
        (work/'kit').symlink_to(outside, target_is_directory=True)
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertEqual(sentinel.read_text(), 'keep')

    def test_bad_hash(self):
        (self.mirror / 'kit.tar.gz').write_bytes(b'damaged')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('did not match the release', result.stderr)

    def test_interrupted_download(self):
        self.shim('curl', '#!/bin/sh\nexit 18\n')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('interrupted', result.stderr)

    def test_a_cut_download_continues_where_it_stopped(self):
        # a closed lid or a dropped connection part way through the 1.4 GB archive: the next run asks only for the
        # rest (curl -C -), and what it then has is checked whole as before
        kit = self.mirror / 'kit.tar.gz'
        half = kit.stat().st_size // 2
        self.shim('curl', '#!/bin/sh\nfor arg do case "$arg" in http://*|https://*) url=$arg;; esac; done\n'
                  'for last do :; done\n'
                  'case "$url" in *kit.tar.gz) head -c %d %s > "$last"; exit 18;; esac\n'
                  'cp %s/"${url##*/}" "$last"\n' % (half, shlex.quote(str(kit)), shlex.quote(str(self.mirror))))
        first = self.run_bootstrap()
        self.assertEqual(first.returncode, 4, first.stderr)
        self.assertIn('continues where it stopped', first.stderr)
        part = self.root / 'hao-fixture/downloads' / (self.kit['sha256'] + '.part')
        self.assertEqual(part.stat().st_size, half)
        # a curl that continues: -C - appends the bytes after what DESTINATION already holds
        self.shim('curl', '#!/bin/sh\nresume=\nfor arg do case "$arg" in http://*|https://*) url=$arg;; -C) resume=1;; '
                  'esac; done\nfor last do :; done\nsrc=%s/"${url##*/}"\n'
                  'if [ -n "$resume" ] && [ -f "$last" ]; then have=$(stat -f %%z "$last"); '
                  'printf "%%s %%s\\n" "$url" "$have" >> %s; tail -c +$((have + 1)) "$src" >> "$last"; '
                  'else cp "$src" "$last"; fi\n' % (shlex.quote(str(self.mirror)), shlex.quote(str(self.root / 'resumed'))))
        second = self.run_bootstrap()
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertIn('kit.tar.gz %d' % half, (self.root / 'resumed').read_text())
        self.assertFalse(part.exists())
        self.assertTrue((self.root / 'hao-fixture/downloads' / self.kit['sha256']).is_file())

    def test_a_damaged_partial_is_dropped(self):
        part = self.root / 'hao-fixture/downloads' / (self.kit['sha256'] + '.part')
        part.parent.mkdir(parents=True)
        part.write_bytes(b'x' * self.kit['size'])          # whole size, wrong bytes: never used, removed
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('did not match the release', result.stderr)
        self.assertFalse(part.exists())
        self.assertEqual(self.run_bootstrap().returncode, 0)

    def test_wrong_architecture(self):
        self.shim('uname', '#!/bin/sh\necho ppc\n')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 5, result.stderr)        # refused, as hao's own exit codes
        self.assertIn('architecture', result.stderr)

    def test_concurrent_run_refused(self):
        (self.root / 'hao-fixture/.lock').mkdir(parents=True)
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 5, result.stderr)
        self.assertIn('another hao run', result.stderr)

    def test_a_dead_runs_lock_is_taken_over(self):
        # power lost (or the run killed) mid-run: its lock stays, naming a process that is gone; the next run goes on
        lock = self.root / 'hao-fixture/.lock'
        lock.mkdir(parents=True)
        dead = subprocess.Popen(['/usr/bin/true'])
        dead.wait()
        (lock / 'pid').write_text('%d\n' % dead.pid)
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(lock.exists())

    def test_a_live_runs_lock_is_kept(self):
        lock = self.root / 'hao-fixture/.lock'
        lock.mkdir(parents=True)
        (lock / 'pid').write_text('%d\n' % os.getpid())
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 5, result.stderr)
        self.assertIn('another hao run', result.stderr)
        self.assertTrue(lock.exists())

    def test_checksum_signature_refused(self):
        (self.mirror/'SHA256SUMS.sig').write_text('damaged signature')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode,4,result.stderr)
        self.assertIn('bad signature: SHA256SUMS',result.stderr)

    def test_wrong_python_architecture_refused(self):
        self.manifest['bootstrap']['python_arm64'] = self.archive(
            'python.tar.gz', {'python/bin/python3.12': b'#!/bin/sh\nexit 1\n'})
        self.sign()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode,4,result.stderr)
        self.assertIn('wrong Python architecture',result.stderr)

    def bundled(self, members=None, listed=None):
        """Sign a release whose kit is a member of one archive, as release-cut makes it."""
        kit = (self.mirror / 'kit.tar.gz').read_bytes()
        members = members if members is not None else {'kit.tar.gz': kit}
        path = self.mirror / 'hao-fixture.tar'
        with tarfile.open(path, 'w') as archive:
            for name, data in members.items():
                info = tarfile.TarInfo(name)
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))
        (self.mirror / 'kit.tar.gz').unlink()
        url = 'https://fixture.invalid/hao-fixture.tar'
        self.manifest['bundle'] = dict(file='hao-fixture.tar', url=url, size=path.stat().st_size,
                                       sha256=hashlib.sha256(path.read_bytes()).hexdigest(),
                                       members=list(members))
        self.manifest['bootstrap']['kit'] = dict(url=url, file=listed or 'kit.tar.gz', size=len(kit),
                                                 sha256=hashlib.sha256(kit).hexdigest())
        self.sign()

    def test_kit_from_the_release_archive(self):
        self.bundled()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 0, result.stderr)
        work = self.root / 'hao-fixture'
        self.assertEqual((work / 'kit/tools/hao/hao').read_bytes(), b'fixture')
        # the checked archive stays, named by its sha256, and a second run needs no download of it
        self.assertTrue((work / 'downloads' / self.manifest['bundle']['sha256']).is_file())
        (self.mirror / 'hao-fixture.tar').unlink()
        (self.mirror / 'python.tar.gz').unlink()
        self.assertEqual(self.run_bootstrap().returncode, 0)

    def test_hao_is_told_where_the_checked_archive_is(self):
        self.python = self.archive('python.tar.gz', {
            'python/bin/python3.12': b'#!/bin/sh\n[ "$1" = -I ] && [ "$2" = -S ] && exit 0\n'
                                     b'printf %s "$HAO_BUNDLE" > "$PWD/seen"\n'})
        self.manifest['bootstrap']['python_arm64'] = self.python
        self.bundled()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 0, result.stderr)
        work = self.root / 'hao-fixture'
        self.assertEqual((work / 'seen').read_text(),
                         str((work / 'downloads' / self.manifest['bundle']['sha256']).resolve()))

    def test_damaged_release_archive_refused(self):
        self.bundled()
        (self.mirror / 'hao-fixture.tar').write_bytes(b'damaged')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('did not match the release: the release archive', result.stderr)

    def test_changed_member_refused(self):
        # the archive is the pinned one, but the kit in it is not the kit release.json pins
        self.bundled(members={'kit.tar.gz': b'another kit'})
        self.manifest['bootstrap']['kit']['sha256'] = 'a' * 64
        self.sign()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('did not match the release: the installer files', result.stderr)

    def test_member_missing_from_the_archive_refused(self):
        self.bundled(members={'other': b'x'})
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('the release archive lacks kit.tar.gz', result.stderr)

    def test_member_name_with_a_path_refused(self):
        self.bundled(listed='../kit.tar.gz')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('invalid file name', result.stderr)

    def test_unsigned_release_runs_without_signatures_and_says_so(self):
        self.script.write_text(self.script.read_text().replace("unsigned='false'", "unsigned='true'"))
        for name in ('release.json.sig', 'SHA256SUMS.sig'):
            (self.mirror / name).unlink()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('This developer preview is not signed.', result.stderr)
        held = {p.name for p in (self.root / 'hao-fixture/kit/tools/hao').iterdir()}
        self.assertEqual(held, {'hao', 'release.json', 'SHA256SUMS'})
        # the checksum list still decides: a release.json it does not list is refused
        (self.mirror / 'release.json').write_text(json.dumps(dict(self.manifest, extra=1)))
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)
        self.assertIn('release.json does not match its SHA256SUMS', result.stderr)

    def test_signed_release_without_signatures_is_refused(self):
        (self.mirror / 'release.json.sig').unlink()
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 4, result.stderr)

    def test_no_terminal_fails_with_one_plain_sentence_before_any_download(self):
        result = self.run_bootstrap(terminal=False)
        self.assertEqual(result.returncode, 2)                         # usage, as hao's own exit codes
        self.assertEqual(result.stderr, 'hao: it needs a terminal: run the command in Terminal.\n')
        self.assertFalse((self.root / 'urls').exists())
        self.assertFalse((self.root / 'hao-fixture').exists())

    def test_hao_reads_the_terminal_not_the_script(self):
        # under `curl ... | sh` standard input is the script itself: hao is started on /dev/tty
        self.python = self.archive('python.tar.gz', {
            'python/bin/python3.12': b'#!/bin/sh\n[ "$1" = -I ] && [ "$2" = -S ] && exit 0\n'
                                     b'[ -t 0 ] && echo on-a-terminal > "$PWD/seen"\n'})
        self.manifest['bootstrap']['python_arm64'] = self.python
        self.sign()
        piped = subprocess.run(['/usr/bin/script', '-q', '/dev/null', '/bin/sh', '-c',
                                'cat %s | /bin/sh -s -- doctor' % shlex.quote(str(self.script))],
                               cwd=self.root, capture_output=True, text=True, stdin=subprocess.DEVNULL)
        self.assertEqual(piped.returncode, 0, piped.stdout)
        self.assertEqual((self.root / 'hao-fixture/seen').read_text(), 'on-a-terminal\n')

    def test_a_cut_off_download_runs_nothing(self):
        text = self.script.read_text()
        self.assertTrue(text.rstrip('\n').endswith('\nmain "$@"'))
        for cut in (text[:text.rindex('main "$@"')], text[:len(text) // 2]):
            self.script.write_text(cut)
            result = self.run_bootstrap()
            self.assertFalse((self.root / 'urls').exists(), result.stderr)
            self.assertFalse((self.root / 'hao-fixture').exists(), result.stderr)

    def test_only_the_readme_line_asks_for_the_latest_release(self):
        # the bootstrap names its own release; nothing after the README's line may follow "latest"
        for line in (TOP / 'pipeline/bootstrap.sh').read_text().splitlines():
            if not line.lstrip().startswith('#'):
                self.assertNotIn('latest', line)
        self.assertIn("published='https://github.com/lythka/hao-patcher/releases/download/@VERSION@'",
                      (TOP / 'pipeline/bootstrap.sh').read_text())
        self.assertEqual(self.run_bootstrap().returncode, 0)
        urls = (self.root / 'urls').read_text().splitlines()
        self.assertEqual(urls[:4], ['https://github.com/lythka/hao-patcher/releases/download/fixture/' + n
                                    for n in ('release.json', 'release.json.sig', 'SHA256SUMS', 'SHA256SUMS.sig')])
        self.assertFalse([u for u in urls if 'latest' in u], urls)

    def test_a_staged_release_served_on_this_mac(self):
        local = 'http://127.0.0.1:8123'
        self.bundled()
        self.manifest['bundle']['url'] = self.manifest['bootstrap']['kit']['url'] = \
            'https://github.com/lythka/hao-patcher/releases/download/fixture/hao-fixture.tar'
        self.sign()
        result = self.run_bootstrap(env=dict(os.environ, HAO_RELEASE_BASE=local))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('testing the staged release fixture from %s, not the published one' % local, result.stderr)
        urls = (self.root / 'urls').read_text().splitlines()
        self.assertEqual([u for u in urls if 'github.com/lythka' in u], [])          # the release: only from here
        self.assertIn(local + '/hao-fixture.tar', urls)
        self.assertIn(self.python['url'], urls)                                      # a publisher's file: from it

    def test_the_test_base_is_refused_unless_it_is_this_mac(self):
        for base in ('https://github.com/lythka/hao-patcher/releases/download/fixture', 'http://192.168.1.2:8123',
                     'http://127.0.0.1.example.com:8123', 'file:///tmp', 'http://127.0.0.1:1/$(id)'):
            result = self.run_bootstrap(env=dict(os.environ, HAO_RELEASE_BASE=base))
            self.assertEqual(result.returncode, 4, base)
            self.assertIn('HAO_RELEASE_BASE', result.stderr)
            self.assertFalse((self.root / 'urls').exists(), base)

    def test_downloads_have_a_summary_and_archive_progress(self):
        self.shim('curl', '#!/bin/sh\nprintf "%s\\n" "$*" >> ' + shlex.quote(str(self.root/'curl.args')) + '\n'
                  + 'for arg do case "$arg" in https://*) url=$arg;; esac; done\n'
                  + 'for last do :; done\ncp ' + shlex.quote(str(self.mirror)) + '/"${url##*/}" "$last"\n')
        result = self.run_bootstrap()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Downloading the release (', result.stderr)
        self.assertIn('Downloading Python (', result.stderr)
        calls = (self.root/'curl.args').read_text().splitlines()
        for line in calls:
            if '.tar.gz' in line:
                self.assertIn('--progress-bar', line)
                self.assertNotIn('--silent', line)
