"""hao update / hao upgrade: newer definitions for the runtime ("defs"), installed without reinstalling macOS.

  hao update                 what is in use, what is kept for --revert and what is newer for this macOS build and this
                             runtime; changes nothing, asks no password
  hao upgrade                install the newest signed definitions for this macOS build that this runtime reads
  hao upgrade --from FILE    definitions downloaded on another Mac: FILE and FILE.sig (no network)
  hao upgrade --revert       put the previous definitions back (or, with none kept, go back to the release's)

Definitions only: neither command replaces libhao or the runtime. Definitions in a format this runtime does not read
are reported and not installed.

A definitions file (format 1) is one file `<build>-<version>.haodefs`: line 1 `hao-defs 1 build=<kern.osversion>
version=<N>`, line 2 `sha256 <hex of the rest>`, then its text lines (Swift walk rows, the Swift call map, ObjC enum
conversions, `ifunit` lines). hao reads the header only: the file's sha256 is checked against its pin (or its
signature), and the runtime's loader (--defs-check) decides on the rest. Where definitions come from, each checked
before it is used:
  release.json "definitions"  the release's own (its baseline), pinned by sha256 in the signed release.json
  the definitions index       definitions/definitions.json (+ .sig) at data/host.json "definitions_index": SSHSIG,
                              namespace hao-definitions (NAMESPACE), the release keys hao carries (src/signing.py);
                              {"kind": "hao-definitions-index", "format": 1, "definitions": [{build, version, format,
                              sha256, size, url}]}, each entry pinning its file's sha256
  --from FILE                 FILE.sig, an SSHSIG of the file itself, namespace hao-definitions
The owner signs definitions with the release key in their own namespace (`ssh-keygen -Y sign -n hao-definitions`), so
a release signature never passes for definitions and a definitions signature never passes for a release.
The newest entry whose build is this Mac's kern.osversion and whose format this runtime reads (`/usr/libexec/hao
--defs-formats`, one per line; format 1 for a runtime without the option) is taken. A definitions file is installed
under exactly `<build>-<version>.haodefs` from its header, whatever the downloaded file was called.

Installed in /Library/Application Support/hao/definitions, which libhao trusts by who can write it: that folder and
every folder above it are root's, not writable by group or others, carry no ACL that grants writing and are not links;
a definitions file is root:wheel 0644. The file is copied to a temporary name in that folder (root, through sudo -n on
the password asked once: admin.py), its sha256 checked again there, checked by the runtime's own loader
(`/usr/libexec/hao --defs-check FILE`: exit 0 accepts, anything else refuses, with its words) and then renamed into
place. The file it replaces is kept in definitions/previous (one only) for --revert. Programs started afterwards use the
new definitions: open apps are relaunched to use them. The runtime payload's own (baseline) definitions are in
/usr/lib/hao/definitions on the System volume.
"""
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
import urllib.error
import urllib.parse
import urllib.request

from console import Stopped
import frontdoor as FD

TOP = Path(__file__).resolve().parents[1]
HOST = TOP / 'release' / 'data' / 'host.json'
LAUNCHER = '/usr/libexec/hao'
DEFINITIONS = Path('/Library/Application Support/hao/definitions')
BASELINE = Path('/usr/lib/hao/definitions')    # the runtime payload's own definitions, on the System volume (if any)
PREVIOUS = 'previous'
SUFFIX = '.haodefs'
FALLBACK_FORMATS = (1,)                         # a runtime without --defs-formats (older than it) reads format 1
FILE_LIMIT = 64 << 20
INDEX_LIMIT = 1 << 20
NAME = re.compile(r'^([0-9A-Za-z]{4,16})-([0-9]{1,9})\.haodefs$')
HEADER = re.compile(rb'^hao-defs ([0-9]{1,4}) build=([0-9A-Za-z]{4,16}) version=([0-9]{1,9})$')
DIGEST = re.compile(rb'^sha256 ([0-9a-f]{64})$')
HEX = re.compile(r'^[0-9a-f]{64}$')
PASSWORD = 'Password to install the definitions: '
NAMESPACE = 'hao-definitions'                   # the SSHSIG namespace of definitions and their index (not hao-release)
RELAUNCH = 'Quit and reopen the apps that are open to use them; apps started from now on use them already.'
# an ACL entry that lets someone write: ls -le's permission words
WRITE_ACL = re.compile(r'\ballow\b.*\b(write|append|add_file|add_subdirectory|delete_child|delete|writeattr|'
                       r'writeextattr|writesecurity|chown)\b')


def invocation(command=None):
    return 'hao %s' % (command or FD.UPGRADE)


class Defs:
    """A definitions file's header: format, build, version, and the sha256 of its whole file."""

    def __init__(self, fmt, build, version, sha256, size):
        self.format, self.build, self.version, self.sha256, self.size = fmt, build, version, sha256, size

    @property
    def name(self):
        return '%s-%d%s' % (self.build, self.version, SUFFIX)


def parse(data, what='the file'):
    """The Defs of DATA (bytes) from its two header lines; the body is the runtime's to check. ValueError if not."""
    first, nl, rest = data.partition(b'\n')
    second, nl2, _ = rest.partition(b'\n')
    if not nl or not nl2 or not HEADER.match(first) or not DIGEST.match(second):
        raise ValueError('%s is not a hao definitions file (no "hao-defs" header)' % what)
    m = HEADER.match(first)
    return Defs(int(m.group(1)), m.group(2).decode(), int(m.group(3)), hashlib.sha256(data).hexdigest(), len(data))


def entry(e, what):
    """A checked index or release.json entry: {build, version, format, sha256, size, url}."""
    if not isinstance(e, dict):
        raise ValueError('%s is not an object' % what)
    out = {}
    for key, kind in (('build', str), ('version', int), ('format', int), ('sha256', str), ('size', int), ('url', str)):
        v = e.get(key)
        if not isinstance(v, kind) or isinstance(v, bool):
            raise ValueError('%s has no valid "%s"' % (what, key))
        out[key] = v
    if not HEX.match(out['sha256']) or not re.match(r'^[0-9A-Za-z]{4,16}$', out['build']) or out['version'] < 0 \
            or not 0 < out['size'] <= FILE_LIMIT:
        raise ValueError('%s is malformed' % what)
    if urllib.parse.urlsplit(out['url']).scheme != 'https':
        raise ValueError('%s does not download over https' % what)
    return out


def index_url(host=HOST):
    try:
        return json.loads(Path(host).read_text()).get('definitions_index')
    except (OSError, ValueError, AttributeError):
        return None


def fetch(url, limit, opener):
    """URL's bytes (at most LIMIT), or None when it is not there (404: nothing published yet)."""
    try:
        req = urllib.request.Request(url, headers={'User-Agent': 'hao-update/1'})
        with opener(req, timeout=30) as r:
            data = r.read(limit + 1)
    except urllib.error.HTTPError as x:
        x.close()
        if x.code == 404:
            return None
        raise Stopped('the definitions could not be downloaded', cause='%s: HTTP %d' % (url, x.code),
                      untouched='nothing was installed',
                      options=['try again later, or use %s --from FILE' % invocation()])
    except (urllib.error.URLError, OSError) as x:
        raise Stopped('the definitions could not be downloaded', cause='%s: %s' % (url, getattr(x, 'reason', x)),
                      untouched='nothing was installed',
                      options=['check the network and try again, or use %s --from FILE (definitions downloaded '
                               'elsewhere)' % invocation()])
    if len(data) > limit:
        raise Stopped('%s is larger than %d bytes' % (url, limit), untouched='nothing was installed')
    return data


def index_entries(url, keys, opener):
    """The definitions index's entries, after its signature; [] when no index is published."""
    if not url:
        return []
    data = fetch(url, INDEX_LIMIT, opener)
    if data is None:
        return []
    sig = fetch(url + '.sig', 4096, opener)
    import signing as SIGN
    try:
        if sig is None:
            raise SIGN.SignatureError('it has no signature (%s.sig)' % url)
        SIGN.verify(data, sig.decode('utf-8', errors='replace'), keys, NAMESPACE)
    except SIGN.SignatureError as x:
        raise Stopped('the definitions index is not signed by hao: %s' % x, code=4, untouched='nothing was installed',
                      why='hao installs definitions only when hao\'s signing key signed the list that names them')
    try:
        d = json.loads(data)
        if d.get('kind') != 'hao-definitions-index' or d.get('format') != 1 \
                or not isinstance(d.get('definitions'), list):
            raise ValueError('not a hao-definitions-index of format 1')
        return [entry(e, 'definitions index entry %d' % n) for n, e in enumerate(d['definitions'], 1)]
    except (ValueError, AttributeError) as x:
        raise Stopped('the definitions index is malformed: %s' % x, untouched='nothing was installed')


def release_entry(release):
    """The release's own definitions (release.json "definitions"), or None; RELEASE is the verified copy (or None)."""
    if not release:
        return None
    try:
        e = json.loads(Path(release).read_text()).get('definitions')
    except (OSError, ValueError, AttributeError):
        return None
    if e is None:
        return None
    try:
        return entry(e, 'release.json "definitions"')
    except ValueError as x:
        raise Stopped('release.json names its definitions wrongly: %s' % x, untouched='nothing was installed')


def files_in(folder, build):
    """{version: path} of FOLDER's definitions files for BUILD (by name; regular files only)."""
    out = {}
    try:
        names = os.listdir(folder)
    except OSError:
        return out
    for n in names:
        m = NAME.match(n)
        if m and m.group(1) == build and stat.S_ISREG(os.lstat(os.path.join(folder, n)).st_mode):
            out[int(m.group(2))] = Path(folder) / n
    return out


def baseline_version(build, folder=BASELINE):
    """The version of the runtime payload's own definitions for BUILD, or 0 when it has none."""
    found = files_in(folder, build)
    return max(found) if found else 0


class Place:
    """The definitions folder: its trust rules, and the root steps that change it (through PREFIX: sudo -n, or nothing
    as root). OWNER and USER:GROUP are root and root:wheel (tests: their own)."""

    def __init__(self, folder=DEFINITIONS, prefix=('sudo', '-n'), owner=0, run=subprocess.run, acl=None,
                 ids=('root', 'wheel')):
        self.folder, self.prefix, self.owner, self.run = Path(folder), list(prefix), owner, run
        self.user, self.group = ids
        self.acl = acl or self.acl_lines

    def root(self, *argv):
        r = self.run(self.prefix + list(argv), stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=120)
        if r.returncode:
            raise Stopped('a step as administrator failed: %s' % ' '.join(argv),
                          cause=(r.stderr or r.stdout or 'exit %d' % r.returncode).strip()[:300],
                          untouched='the definitions in use are unchanged')

    @staticmethod
    def acl_lines(path):
        r = subprocess.run(['/bin/ls', '-lde', str(path)], capture_output=True, text=True, timeout=10)
        return r.stdout.splitlines()[1:] if r.returncode == 0 else ['cannot be read']

    def untrusted(self, path):
        """Why PATH and every folder above it are not root's alone, or None."""
        p = Path(path)
        for d in [p] + list(p.parents):
            try:
                st = os.lstat(d)
            except OSError as x:
                return '%s cannot be read (%s)' % (d, x.strerror)
            if stat.S_ISLNK(st.st_mode):
                return '%s is a link' % d
            if not stat.S_ISDIR(st.st_mode):
                return '%s is not a folder' % d
            if st.st_uid not in (0, self.owner):
                return '%s is not owned by root' % d
            if st.st_mode & 0o022:
                return '%s can be written by others than root' % d
            if any(WRITE_ACL.search(line) or line == 'cannot be read' for line in self.acl(d)):
                return '%s has an ACL that lets others write' % d
        return None

    def prepare(self):
        """The definitions folder and previous/, made root's when missing; each folder above checked before anything is
        made in it, each made one checked after."""
        for d in (self.folder.parent, self.folder, self.folder / PREVIOUS):
            for check in (d.parent, d):
                if check is d and not os.path.lexists(d):
                    self.root('/usr/bin/install', '-d', '-o', self.user, '-g', self.group, '-m', '0755', str(d))
                why = self.untrusted(check)
                if why:
                    raise Stopped('the definitions folder is not root\'s alone: %s' % why, code=5,
                                  untouched='nothing was installed',
                                  why='the runtime reads definitions only from a folder no one but root can change',
                                  options=['remove or repair it as an administrator, then run %s again' % invocation()])

    def checked(self, path, sha256):
        """PATH is a regular file of OWNER, group wheel (as root), 0644, with SHA256."""
        st = os.lstat(path)
        if not stat.S_ISREG(st.st_mode) or st.st_uid != self.owner or (self.owner == 0 and st.st_gid != 0) \
                or stat.S_IMODE(st.st_mode) != 0o644:
            return False
        h = hashlib.sha256()
        with open(path, 'rb') as f:
            for block in iter(lambda: f.read(1 << 20), b''):
                h.update(block)
        return h.hexdigest() == sha256


def defs_check(launcher, path, run=subprocess.run):
    """(accepted, lines) from the runtime's own loader on PATH."""
    try:
        r = run([launcher, '--defs-check', str(path)], stdin=subprocess.DEVNULL, capture_output=True, text=True,
                timeout=120)
    except (OSError, subprocess.SubprocessError) as x:
        return False, ['the runtime could not check them: %s' % x]
    lines = [l.strip() for l in ((r.stdout or '') + '\n' + (r.stderr or '')).splitlines() if l.strip()]
    return r.returncode == 0, lines


def show_check(c, lines):
    import safety as SAFE
    for l in lines[:40]:
        c.item('  ' + SAFE.text(l), 'steps')


def running_build(run=subprocess.run):
    try:
        r = run(['/usr/sbin/sysctl', '-n', 'kern.osversion'], capture_output=True, text=True, timeout=10)
        return r.stdout.strip() if r.returncode == 0 else None
    except (OSError, subprocess.SubprocessError):
        return None


def formats(c, launcher, run=subprocess.run):
    """The definitions formats this runtime reads: `LAUNCHER --defs-formats` prints one per line (exit 0); a runtime
    without the option reads format 1 (said at -v)."""
    try:
        r = run([launcher, '--defs-formats'], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)
        found = [l.strip() for l in (r.stdout or '').splitlines() if l.strip()]
        if r.returncode == 0 and found and all(re.match(r'^[0-9]{1,4}$', l) for l in found):
            return tuple(sorted({int(l) for l in found}))
    except (OSError, subprocess.SubprocessError):
        pass
    c.item('the runtime does not list its definition formats (no --defs-formats): format %s assumed'
           % ', '.join(map(str, FALLBACK_FORMATS)), 'files', ev='definitions.formats', fallback=True)
    return FALLBACK_FORMATS


def choose(entries, build, above, readable_formats=FALLBACK_FORMATS):
    """(newest entry for BUILD of a readable format above version ABOVE, whether a newer one needs a newer runtime)."""
    mine = [e for e in entries if e['build'] == build and e['version'] > above]
    readable = [e for e in mine if e['format'] in readable_formats]
    best = max(readable, key=lambda e: e['version']) if readable else None
    newer = any(e['format'] not in readable_formats and (best is None or e['version'] > best['version']) for e in mine)
    return best, newer


def download(e, opener):
    """E's definitions downloaded: checked by size and sha256 against E."""
    data = fetch(e['url'], FILE_LIMIT, opener)
    if data is None:
        raise Stopped('the definitions %s are listed but not published' % e['url'], untouched='nothing was installed')
    if len(data) != e['size'] or hashlib.sha256(data).hexdigest() != e['sha256']:
        raise Stopped('the downloaded definitions do not match their sha256', code=4, untouched='nothing was installed',
                      cause='%s: %d bytes, sha256 %s; listed %d, %s' % (e['url'], len(data),
                                                                       hashlib.sha256(data).hexdigest(), e['size'],
                                                                       e['sha256']))
    return data


def local(path, keys):
    """--from FILE: FILE's bytes, after FILE.sig (namespace hao-definitions, the release keys)."""
    import signing as SIGN
    try:
        data = SIGN._read(path, FILE_LIMIT, 'definitions file')
        sig = SIGN._read(SIGN.signature_of(path), SIGN.SIG_LIMIT, 'signature beside %s (%s.sig)' % (
            Path(path).name, Path(path).name))
        SIGN.verify(data, sig.decode('utf-8', errors='replace'), keys, NAMESPACE)
    except SIGN.SignatureError as x:
        raise Stopped('%s is not signed by hao: %s' % (path, x), code=4, untouched='nothing was installed',
                      why='hao installs definitions only when hao\'s signing key signed them')
    return data


def install_file(c, place, data, defs, launcher, authorize, run=subprocess.run):
    """DATA (checked definitions) into PLACE: temporary name, sha256 again, the runtime's check, rename; the file it
    replaces to previous/ (one kept)."""
    authorize()
    place.prepare()
    work = Path(tempfile.mkdtemp(prefix='hao-defs-'))
    try:
        src = work / defs.name
        src.write_bytes(data)
        src.chmod(0o644)
        temp = place.folder / ('.%s.part' % defs.name)
        place.root('/bin/rm', '-f', str(temp))
        place.root('/usr/bin/install', '-o', place.user, '-g', place.group, '-m', '0644', str(src), str(temp))
    finally:
        import shutil
        shutil.rmtree(work, ignore_errors=True)
    if not place.checked(temp, defs.sha256):
        place.root('/bin/rm', '-f', str(temp))
        raise Stopped('the copied definitions are not the checked file (owner, mode or sha256)', code=4,
                      untouched='the definitions in use are unchanged')
    ok, lines = defs_check(launcher, temp, run)
    if not ok:
        place.root('/bin/rm', '-f', str(temp))
        raise Stopped('the runtime refused these definitions', cause='; '.join(lines[:6]) or 'no reason given',
                      code=5, untouched='the definitions in use are unchanged',
                      why='hao installs only what the runtime\'s own loader accepts')
    c.item('checked by the runtime', 'steps', ok=True, ev='definitions.check', lines=lines)
    show_check(c, lines)
    current = files_in(place.folder, defs.build)
    for old in files_in(place.folder / PREVIOUS, defs.build).values():
        place.root('/bin/rm', '-f', str(old))
    place.root('/bin/mv', '-f', str(temp), str(place.folder / defs.name))
    olds = sorted(v for v in current if v != defs.version)
    for v in olds[:-1]:
        place.root('/bin/rm', '-f', str(current[v]))
    if olds:
        place.root('/bin/mv', '-f', str(current[olds[-1]]), str(place.folder / PREVIOUS / current[olds[-1]].name))
    return olds[-1] if olds else None


def revert(c, place, build, launcher, authorize, run=subprocess.run):
    """The kept definitions back in place (the ones in use go to previous/, so --revert again undoes this); with none
    kept, the installed definitions removed: the release's definitions are used again."""
    current, previous = files_in(place.folder, build), files_in(place.folder / PREVIOUS, build)
    if not current and not previous:
        c.done('nothing to revert: %s installed no definitions, the release\'s are in use' % invocation())
        return 0
    authorize()
    place.prepare()
    if not previous:
        for path in current.values():
            place.root('/bin/rm', '-f', str(path))
        c.done('the installed definitions were removed: the release\'s are in use again', more=[RELAUNCH],
               version=None)
        return 0
    v = max(previous)
    ok, lines = defs_check(launcher, previous[v], run)
    if not ok:
        raise Stopped('the runtime no longer accepts the kept definitions (version %d)' % v,
                      cause='; '.join(lines[:6]) or 'no reason given', code=5,
                      untouched='the definitions in use are unchanged')
    place.root('/bin/mv', '-f', str(previous[v]), str(place.folder / previous[v].name))
    for n, path in sorted(current.items()):
        if n == v:
            continue
        if n == max(current):
            place.root('/bin/mv', '-f', str(path), str(place.folder / PREVIOUS / path.name))
        else:
            place.root('/bin/rm', '-f', str(path))
    c.done('definitions version %d are in use again' % v, more=[RELAUNCH], version=v)
    return 0


def describe(using, base):
    """The definitions in use: the installed file's, else the runtime payload's own, else its built-in tables."""
    if using > base:
        return 'version %d' % using
    return 'version %d (the release\'s)' % base if base else 'those built into the runtime'


def update(a, c, install=False, release=None, env=None, euid=None, run=subprocess.run,
           opener=urllib.request.urlopen, keys=None, place=None, authorization=None, baseline=BASELINE, index=None,
           launcher=None):
    """hao update (INSTALL false: report only) and hao upgrade (INSTALL true; A.revert, A.from_). RELEASE: the
    verified release.json copy, or None. LAUNCHER: the runtime whose loader checks the definitions (tests)."""
    import signing as SIGN
    env = os.environ if env is None else env
    euid = os.geteuid() if euid is None else euid
    # the runtime whose loader accepts what is installed into root's folder: another one (HAO_LAUNCHER) only in a
    # checkout, never in a release
    launcher = launcher or (env.get('HAO_LAUNCHER') if FD.checkout() else None) or LAUNCHER
    if not os.access(launcher, os.X_OK):
        raise Stopped('there is no hao runtime at %s' % launcher, code=5, untouched='nothing was installed',
                      why='definitions are for the runtime that macOS 27 with hao installs')
    build = running_build(run)
    if not build:
        raise Stopped('this Mac\'s macOS build (kern.osversion) could not be read', untouched='nothing was installed')
    place = place or Place(prefix=() if euid == 0 else ('sudo', '-n'), run=run)

    def authorize():
        if euid != 0 and authorization is not None:
            authorization.authorize(PASSWORD)

    installed = files_in(place.folder, build)
    using = max(installed) if installed else 0
    base = baseline_version(build, baseline)
    kept = files_in(place.folder / PREVIOUS, build)
    c.item('macOS build %s; definitions in use: %s%s' % (
        build, describe(using, base), '; kept for --revert: version %d' % max(kept) if kept else ''), 'steps', ok=True,
        ev='definitions.state', build=build, installed=using or None, baseline=base or None,
        kept=max(kept) if kept else None)
    if install and getattr(a, 'revert', False):
        return revert(c, place, build, launcher, authorize, run)
    readable = formats(c, launcher, run)
    if keys is None:
        try:
            keys = SIGN.load_keys()
        except SIGN.SignatureError as x:
            raise Stopped(str(x), code=4, untouched='nothing was installed')
    if install and getattr(a, 'from_', None):
        data = local(a.from_, keys)
        try:
            defs = parse(data, a.from_)
        except ValueError as x:
            raise Stopped(str(x), code=4, untouched='nothing was installed')
        if defs.build != build:
            raise Stopped('these definitions are for macOS build %s; this Mac runs %s' % (defs.build, build), code=5,
                          untouched='nothing was installed')
        if defs.format not in readable:
            raise Stopped('these definitions need a newer hao runtime (format %d)' % defs.format, code=5,
                          untouched='nothing was installed', options=['install a newer hao release first'])
        if defs.version <= max(using, base):
            c.done('no newer definitions: %s is not newer than %s' % (Path(a.from_).name, describe(using, base)))
            return 0
        install_file(c, place, data, defs, launcher, authorize, run)
        c.done('definitions installed: version %d' % defs.version, more=[RELAUNCH], version=defs.version)
        return 0
    entries = []
    rel = release_entry(release)
    if rel:
        entries.append(rel)
    entries += index_entries(index_url() if index is None else index, keys, opener)
    best, newer = choose(entries, build, max(using, base), readable)
    if best is None:
        more = ['newer definitions need a newer hao runtime: install a newer hao release first'] if newer else []
        c.done('no newer definitions are available (in use: %s)' % describe(using, base), more=more, available=None)
        return 0
    if not install:
        c.done('new definitions available: version %d; %s installs them' % (best['version'], invocation()),
               more=['newer definitions also exist that need a newer hao runtime'] if newer else [],
               available=best['version'])
        return 0
    c.item('downloading definitions version %d (%d KB)' % (best['version'], (best['size'] + 1023) // 1024), 'steps',
           ev='definitions.download', url=best['url'])
    data = download(best, opener)
    try:
        defs = parse(data, best['url'])
    except ValueError as x:
        raise Stopped(str(x), code=4, untouched='nothing was installed')
    if (defs.build, defs.version, defs.format) != (best['build'], best['version'], best['format']):
        raise Stopped('the downloaded definitions are not the ones listed (header %s)' % defs.name, code=4,
                      untouched='nothing was installed')
    install_file(c, place, data, defs, launcher, authorize, run)
    c.done('definitions installed: version %d' % defs.version, more=[RELAUNCH], version=defs.version)
    return 0
