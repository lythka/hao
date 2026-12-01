"""src/definitions.py: hao update (reports) and hao upgrade (installs). Definitions come from release.json, a signed
index or --from FILE (+ .sig); each is checked by signature or sha256 pin, header build and format (hao does not read
the body), copied under a temporary name, checked by the runtime's --defs-check (a fake launcher here) and renamed; the
file it replaces is kept for --revert. The folder rules refuse links, folders others can write and write ACLs. Root
steps run without sudo here (prefix empty, the test's own user and group)."""
import base64
import grp
import hashlib
import io
import json
import os
from pathlib import Path
import pwd
import shutil
import subprocess
import sys
import tempfile
import types
import unittest
import urllib.error

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import console_ui as CON    # noqa: E402
from console import Stopped  # noqa: E402
import definitions as F           # noqa: E402
import signing as SIGN      # noqa: E402

SECRET = bytes(range(32))
OTHER = bytes(range(1, 33))
BUILD = '26B131'
# the runtime's loader, faked: --defs-formats prints $FORMATS (none: an older runtime); --defs-check refuses a
# name (dot and .part aside) that disagrees with the header, or a body saying REFUSE, else accepts with row counts
CHECKER = '''#!/bin/sh
if [ "$1" = --defs-formats ]; then [ -n "$FORMATS" ] && printf "$FORMATS" && exit 0; echo "unknown option" >&2; exit 2; fi
[ "$1" = --defs-check ] || exit 2
name=$(/usr/bin/basename "$2" .part); name=${name#.}
want=$(/usr/bin/head -1 "$2" | /usr/bin/sed -E 's/^hao-defs [0-9]+ build=([^ ]+) version=([0-9]+)$/\\1-\\2.haodefs/')
[ "$name" = "$want" ] || { echo "refused: the name $name disagrees with its header ($want)"; exit 1; }
if /usr/bin/grep -q REFUSE "$2"; then echo "refused: objc-enum line 3: unknown kind"; exit 1; fi
echo "accepted: 2 Swift walk rows, 1 call map row, 0 ObjC enum conversions, 1 interface unit"
'''


def ssh_string(b):
    return len(b).to_bytes(4, 'big') + b


def sign(secret, data, namespace='hao-definitions'):
    """(public key line, armored SSHSIG) of DATA by SECRET, as ssh-keygen -Y sign writes it."""
    pub = SIGN.secret_to_public(secret)
    key_blob = ssh_string(b'ssh-ed25519') + ssh_string(pub)
    sig = SIGN.sign(secret, SIGN.signed_data(namespace, 'sha512', data))
    blob = (b'SSHSIG' + (1).to_bytes(4, 'big') + ssh_string(key_blob) + ssh_string(namespace.encode())
            + ssh_string(b'') + ssh_string(b'sha512') + ssh_string(ssh_string(b'ssh-ed25519') + ssh_string(sig)))
    b64 = base64.b64encode(blob).decode()
    armor = '\n'.join([SIGN.BEGIN] + [b64[k:k + 70] for k in range(0, len(b64), 70)] + [SIGN.END]) + '\n'
    return 'ssh-ed25519 %s test\n' % base64.b64encode(key_blob).decode(), armor


KEYS = SIGN.parse_keys(sign(SECRET, b'')[0])


def defs(version, build=BUILD, fmt=1, body=None):
    body = body if body is not None else ('type Foo require /usr/lib/libFoo.dylib %s\nifunit %s AAAA\n' % (
        'A' * 32, 'B' * 32)).encode()
    return b'hao-defs %d build=%s version=%d\nsha256 %s\n' % (fmt, build.encode(), version,
                                                             hashlib.sha256(body).hexdigest().encode()) + body


def row(data, version, build=BUILD, fmt=1, url=None):
    return dict(build=build, version=version, format=fmt, sha256=hashlib.sha256(data).hexdigest(), size=len(data),
                url=url or 'https://example.invalid/%s-%d.haodefs' % (build, version))


class Response(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *a):
        self.close()


class Web:
    """A fake opener: URL -> bytes; anything else 404."""

    def __init__(self, files):
        self.files, self.asked = files, []

    def __call__(self, req, timeout=None):
        url = req.full_url
        self.asked.append(url)
        if url not in self.files:
            raise urllib.error.HTTPError(url, 404, 'not found', None, None)
        return Response(self.files[url])


INDEX = 'https://example.invalid/definitions/definitions.json'


def index(*rows, secret=SECRET, extra=None):
    data = json.dumps(dict(kind='hao-definitions-index', format=1, definitions=list(rows))).encode()
    files = {INDEX: data, INDEX + '.sig': sign(secret, data)[1].encode()}
    files.update(extra or {})
    return files


class Pipe(io.StringIO):
    encoding = 'utf-8'

    def isatty(self):
        return False


class Definitions(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.top = Path(self.tmp.name).resolve()
        (self.top / 'AS').mkdir()
        os.chmod(self.top, 0o755)
        os.chmod(self.top / 'AS', 0o755)
        self.folder = self.top / 'AS' / 'hao' / 'definitions'
        self.baseline = self.top / 'baseline'
        self.baseline.mkdir()
        self.launcher = self.top / 'launcher'
        self.launcher.write_text(CHECKER)
        self.launcher.chmod(0o755)
        self.out = Pipe()
        self.c = CON.Console('steps', out=self.out, err=self.out, env={})
        self.commands = []
        self.acl = {}
        self.formats = ''          # the fake runtime has no --defs-formats unless set

    def tearDown(self):
        self.tmp.cleanup()

    def run_(self, argv, **kw):
        self.commands.append(list(argv))
        if argv[:2] == ['/usr/sbin/sysctl', '-n']:
            return subprocess.CompletedProcess(argv, 0, BUILD + '\n', '')
        if argv[1:2] == ['--defs-formats']:
            kw = dict(kw, env=dict(os.environ, FORMATS=self.formats))
        return subprocess.run(argv, **kw)

    def place(self):
        return F.Place(self.folder, prefix=(), owner=os.getuid(), run=self.run_,
                       acl=lambda p: self.acl.get(Path(p), []),
                       ids=(pwd.getpwuid(os.getuid()).pw_name, grp.getgrgid(os.getgid()).gr_name))

    def update(self, web=None, release=None, install=True, env=None, launcher=True, **a):
        launcher = str(self.launcher) if launcher is True else launcher
        a = types.SimpleNamespace(**dict(dict(revert=False, from_=None), **a))
        return F.update(a, self.c, install=install, release=release, env=env or {}, launcher=launcher, euid=501,
                        run=self.run_, opener=web or Web({}), keys=KEYS, place=self.place(), baseline=self.baseline,
                        index=INDEX)

    def installed(self, sub=''):
        d = self.folder / sub if sub else self.folder
        return sorted(p.name for p in d.iterdir() if p.is_file()) if d.is_dir() else []

    def test_a_release_checks_with_the_installed_runtime_only(self):
        # HAO_LAUNCHER (another runtime's loader) counts only in a checkout: a release asks /usr/libexec/hao
        from unittest import mock
        with mock.patch.object(F.FD, 'checkout', return_value=False), \
                mock.patch.object(F, 'LAUNCHER', str(self.folder / 'no-runtime')):
            with self.assertRaises(Stopped) as x:
                self.update(env={'HAO_LAUNCHER': str(self.launcher)}, launcher=None)
        self.assertIn('no-runtime', x.exception.what)
        with mock.patch.object(F.FD, 'checkout', return_value=True):
            self.assertEqual(self.update(Web({}), env={'HAO_LAUNCHER': str(self.launcher)}, launcher=None), 0)

    def test_nothing_published(self):
        self.assertEqual(self.update(), 0)
        self.assertIn('no newer definitions are available', self.out.getvalue())
        self.assertFalse(self.folder.exists())

    def test_installs_newest_for_this_build(self):
        p2, p3, other, fmt2 = defs(2), defs(3), defs(9, build='26C5'), defs(8, fmt=2)
        web = Web(index(row(p2, 2), row(p3, 3), row(other, 9, build='26C5'), row(fmt2, 8, fmt=2),
                        extra={row(p3, 3)['url']: p3}))
        self.assertEqual(self.update(web), 0)
        self.assertEqual(self.installed(), ['26B131-3.haodefs'])
        f = self.folder / '26B131-3.haodefs'
        self.assertEqual(f.read_bytes(), p3)
        self.assertEqual(oct(f.stat().st_mode & 0o7777), '0o644')
        text = self.out.getvalue()
        self.assertIn('definitions installed: version 3', text)
        self.assertIn('Quit and reopen the apps', text)
        self.assertIn('accepted: 2 Swift walk rows', text)
        # copied under a temporary name, checked there, then renamed
        temp = str(self.folder / '.26B131-3.haodefs.part')
        check = [n for n, cmd in enumerate(self.commands) if cmd[1:2] == ['--defs-check']]
        mv = [n for n, cmd in enumerate(self.commands) if cmd[:1] == ['/bin/mv'] and cmd[3] == str(f)]
        self.assertEqual(self.commands[check[0]][2], temp)
        self.assertEqual(self.commands[mv[0]][2], temp)
        self.assertLess(check[0], mv[0])
        self.assertNotIn(row(fmt2, 8, fmt=2)['url'], web.asked)

    def test_update_reports_and_changes_nothing(self):
        p2, p5 = defs(2), defs(5, fmt=2)
        web = Web(index(row(p2, 2), row(p5, 5, fmt=2), extra={row(p2, 2)['url']: p2}))
        self.assertEqual(self.update(web, install=False), 0)
        text = self.out.getvalue()
        self.assertIn('new definitions available: version 2; hao upgrade installs them', text)
        self.assertIn('need a newer hao runtime', text)
        self.assertFalse(self.folder.exists())
        self.assertNotIn(row(p2, 2)['url'], web.asked)
        self.assertFalse([cmd for cmd in self.commands if cmd[:1] != ['/usr/sbin/sysctl']
                          and cmd[1:] != ['--defs-formats']])

    def test_release_entry_and_baseline(self):
        p1 = defs(1)
        rel = self.top / 'release.json'
        rel.write_text(json.dumps({'version': 'v0.0.1', 'definitions': row(p1, 1)}))
        (self.baseline / '26B131-1.haodefs').write_bytes(p1)       # the payload carries it already
        self.assertEqual(self.update(release=rel), 0)
        self.assertIn('no newer definitions are available (in use: version 1 (the release\'s))', self.out.getvalue())
        (self.baseline / '26B131-1.haodefs').unlink()
        self.assertEqual(self.update(Web({row(p1, 1)['url']: p1}), release=rel), 0)
        self.assertEqual(self.installed(), ['26B131-1.haodefs'])

    def test_formats_from_the_runtime(self):
        p5 = defs(5, fmt=2)
        self.formats = '1\\n2\\n'
        web = Web(index(row(p5, 5, fmt=2), extra={row(p5, 5, fmt=2)['url']: p5}))
        self.assertEqual(self.update(web), 0)
        self.assertEqual(self.installed(), ['26B131-5.haodefs'])
        self.assertNotIn('format 1 assumed', self.out.getvalue())

    def test_formats_fallback_said_at_show(self):
        self.c = CON.Console('files', out=self.out, err=self.out, env={})
        self.assertEqual(self.update(install=False), 0)
        self.assertIn('no --defs-formats', self.out.getvalue())

    def test_formats_fallback_quiet_by_default(self):
        self.assertEqual(self.update(install=False), 0)
        self.assertNotIn('no --defs-formats', self.out.getvalue())

    def test_installed_under_the_header_name(self):
        self.assertEqual(self.update(from_=self.from_file(defs(4), name='download (1).haodefs')), 0)
        self.assertEqual(self.installed(), ['26B131-4.haodefs'])

    def test_newer_format_only(self):
        p5 = defs(5, fmt=2)
        self.assertEqual(self.update(Web(index(row(p5, 5, fmt=2)))), 0)
        self.assertIn('need a newer hao runtime', self.out.getvalue())
        self.assertFalse(self.folder.exists())

    def test_bad_index_signature(self):
        p2 = defs(2)
        with self.assertRaises(Stopped) as x:
            self.update(Web(index(row(p2, 2), secret=OTHER)))
        self.assertEqual(x.exception.code, 4)
        self.assertIn('not signed by hao', x.exception.what)
        self.assertFalse(self.folder.exists())

    def test_wrong_sha256(self):
        p2 = defs(2)
        web = Web(index(row(p2, 2), extra={row(p2, 2)['url']: p2.replace(b'Foo', b'Bar')}))
        with self.assertRaises(Stopped) as x:
            self.update(web)
        self.assertEqual(x.exception.code, 4)
        self.assertFalse(self.folder.exists())

    def test_runtime_refuses(self):
        bad = defs(2, body=b'objc-enum A b 0 REFUSE\n')
        with self.assertRaises(Stopped) as x:
            self.update(Web(index(row(bad, 2), extra={row(bad, 2)['url']: bad})))
        self.assertEqual(x.exception.code, 5)
        self.assertIn('refused: objc-enum line 3', x.exception.cause)
        self.assertEqual(self.installed(), [])       # the temporary file is gone

    def from_file(self, data, secret=SECRET, name='26B131-4.haodefs'):
        f = self.top / name
        f.write_bytes(data)
        (self.top / (name + '.sig')).write_text(sign(secret, data)[1])
        return str(f)

    def test_a_release_signature_is_not_a_definitions_signature(self):
        # the same key in the release namespace (hao-release) signs no definitions, in a file or in the index
        f = self.top / '26B131-4.haodefs'
        f.write_bytes(defs(4))
        (self.top / '26B131-4.haodefs.sig').write_text(sign(SECRET, defs(4), namespace='hao-release')[1])
        with self.assertRaises(Stopped) as x:
            self.update(from_=str(f))
        self.assertEqual(x.exception.code, 4)
        data = json.dumps(dict(kind='hao-definitions-index', format=1, definitions=[])).encode()
        with self.assertRaises(Stopped) as x:
            self.update(Web({INDEX: data, INDEX + '.sig': sign(SECRET, data, namespace='hao-release')[1].encode()}))
        self.assertEqual(x.exception.code, 4)
        self.assertEqual(self.installed(), [])

    def test_from_file_and_revert(self):
        self.assertEqual(self.update(from_=self.from_file(defs(4))), 0)
        self.assertEqual(self.update(from_=self.from_file(defs(6), name='26B131-6.haodefs')), 0)
        self.assertEqual(self.installed(), ['26B131-6.haodefs'])
        self.assertEqual(self.installed('previous'), ['26B131-4.haodefs'])
        self.assertEqual(self.update(from_=self.from_file(defs(7), name='26B131-7.haodefs')), 0)
        self.assertEqual(self.installed('previous'), ['26B131-6.haodefs'])     # exactly one kept
        self.assertEqual(self.update(revert=True), 0)
        self.assertEqual(self.installed(), ['26B131-6.haodefs'])
        self.assertEqual(self.installed('previous'), ['26B131-7.haodefs'])
        self.assertIn('definitions version 6 are in use again', self.out.getvalue())

    def test_revert_without_previous_goes_back_to_the_release(self):
        self.assertEqual(self.update(from_=self.from_file(defs(4))), 0)
        self.assertEqual(self.update(revert=True), 0)
        self.assertEqual(self.installed(), [])
        self.assertIn('the release\'s are in use again', self.out.getvalue())

    def test_from_wrong_build_or_format_or_signature(self):
        for data, secret, code, words in ((defs(4, build='26C5'), SECRET, 5, 'for macOS build 26C5'),
                                          (defs(4, fmt=2), SECRET, 5, 'need a newer hao runtime'),
                                          (defs(4), OTHER, 4, 'not signed by hao')):
            with self.assertRaises(Stopped) as x:
                self.update(from_=self.from_file(data, secret))
            self.assertEqual(x.exception.code, code)
            self.assertIn(words, x.exception.what)
        self.assertFalse(self.folder.exists())

    def test_not_definitions(self):
        with self.assertRaises(Stopped) as x:
            self.update(from_=self.from_file(b'PK\x03\x04 not definitions\n'))
        self.assertIn('not a hao definitions file', x.exception.what)

    def test_folder_rules(self):
        self.folder.mkdir(parents=True)
        os.chmod(self.folder, 0o775)
        with self.assertRaises(Stopped) as x:
            self.update(from_=self.from_file(defs(4)))
        self.assertIn('can be written by others', x.exception.what)
        os.chmod(self.folder, 0o755)
        self.acl[self.folder] = [' 0: group:staff allow add_file,search']
        with self.assertRaises(Stopped) as x:
            self.update(from_=self.from_file(defs(4)))
        self.assertIn('ACL', x.exception.what)
        self.acl.clear()
        shutil.rmtree(self.folder)
        real = self.top / 'elsewhere'
        real.mkdir()
        os.chmod(real, 0o755)
        self.folder.symlink_to(real)
        with self.assertRaises(Stopped) as x:
            self.update(from_=self.from_file(defs(4)))
        self.assertIn('is a link', x.exception.what)
        self.assertEqual(list(real.iterdir()), [])

    def test_no_runtime(self):
        self.launcher.unlink()
        with self.assertRaises(Stopped) as x:
            self.update()
        self.assertEqual(x.exception.code, 5)

    def test_parse(self):
        p = F.parse(defs(3))
        self.assertEqual((p.format, p.build, p.version, p.name), (1, BUILD, 3, '26B131-3.haodefs'))
        for bad in (b'', b'hao-defs 1 build=26B131 version=3\n', b'not definitions\nsha256 00\n',
                    b'hao-defs 1 build=26B131 version=3\nsha256 xyz\n'):
            with self.assertRaises(ValueError):
                F.parse(bad)

    def test_index_entry_must_be_https(self):
        with self.assertRaises(ValueError):
            F.entry(row(defs(2), 2, url='http://example.invalid/x'), 'entry')


class IndexTool(unittest.TestCase):
    """pipeline/definitions-index: the index it writes is the one hao update reads once the owner signs it (namespace
    hao-definitions), and a published version never changes."""
    BASE = 'https://example.invalid/definitions'

    def setUp(self):
        import runpy
        self.tool = runpy.run_path(str(HERE.parents[2] / 'pipeline' / 'definitions-index'))
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.top = Path(self.d.name)

    def file(self, name, data):
        (self.top / name).write_bytes(data)
        return self.top / name

    def test_the_signed_index_is_what_hao_reads(self):
        index, new = self.tool['make'](self.top / 'out', [self.file('any-name', defs(1))], url_base=self.BASE)
        self.assertEqual([p.name for p in new], ['26B131-1.haodefs'])
        data = index.read_bytes()
        url = self.BASE + '/definitions.json'
        web = Web({url: data, url + '.sig': sign(SECRET, data)[1].encode()})
        self.assertEqual(F.index_entries(url, KEYS, web), [row(defs(1), 1, url=self.BASE + '/26B131-1.haodefs')])

    def test_a_published_version_never_changes(self):
        index, _ = self.tool['make'](self.top / 'one', [self.file('a', defs(1))], url_base=self.BASE)
        (self.top / 'one' / 'definitions.json.sig').write_text(sign(SECRET, index.read_bytes())[1])
        current = self.tool['current_entries'](index, KEYS)
        with self.assertRaises(ValueError):
            self.tool['make'](self.top / 'two', [self.file('b', defs(1, body=b'changed\n'))], current, self.BASE)
        index, new = self.tool['make'](self.top / 'three', [self.file('c', defs(1)), self.file('d', defs(2))],
                                       current, self.BASE)
        self.assertEqual([p.name for p in new], ['26B131-2.haodefs'])
        self.assertEqual([e['version'] for e in json.loads(index.read_text())['definitions']], [1, 2])

    def test_a_current_index_signed_for_releases_is_refused(self):
        index, _ = self.tool['make'](self.top / 'one', [self.file('a', defs(1))], url_base=self.BASE)
        (self.top / 'one' / 'definitions.json.sig').write_text(sign(SECRET, index.read_bytes(), 'hao-release')[1])
        with self.assertRaises(SIGN.SignatureError):
            self.tool['current_entries'](index, KEYS)


if __name__ == '__main__':
    unittest.main()
