"""cache-loop: put a rebuilt x86_64 shared-cache family into an installed dev image's OS cryptex, with no image build.

Developers only. `hao cache install|revert|status` runs it in a hao checkout, and a bundle's own `cache-loop` launcher
runs it from the NetBoot Recovery; a release has neither command. It refuses any image without the dev pack.

Host (`make swiftmeta pack`, or directly):
  cacheloop.py pack FAMILY OUT [--source-inputs FILE] [--python TAR] [--previous FAMILY]
      OUT/family (the family's files as clones, build.json, provider-provenance.json, retired-roots.txt, the runtime
      recipe sidecars), OUT/code (this module, golden-gate-shared-cache's fold.py and providers.txt,
      golden-gate-userspace's src, golden-image.py), OUT/cache-loop.json (every file's sha256, the family digest, the
      source cache the family must come from, the runtime decision) and OUT/cache-loop (the launcher).

Target, live (root, on the booted Mac; like a macOS update: prepare while in use, apply at restart):
  cacheloop.py stage --live --bundle OUT        the new sealed OS cryptex in Preboot/GROUP/cryptex1/hao-staged (APFS
                                                clones of current, folded); nothing live changes
  cacheloop.py apply --live [--restart]         two atomic renames (os.clone.dmg, os.dmg) and the manifests; the
                                                running system keeps its booted image; leaves a one-shot daemon
  cacheloop.py confirm --live [--restart-on-revert]   after that boot (the daemon runs it): keep the family when the
                                                booted cache is the one applied, else put the previous back
  cacheloop.py region --live FILE [--for booted|applied]   a guest-record region file (`<cache UUID>.region`, made by
                                                the producer's `make guest-region`) into Data/Library/Apple/usr/lib/
                                                hao/aot (readable inside App Sandbox and system.sb profiles; read
                                                before /private/var/db/hao and the image's /usr/lib/hao/aot), root:wheel
                                                0644, for the booted cache (default) or the applied one that boots
                                                next; no restart: each process reads it at its next launch. Refused
                                                unless the installed runtime reads that folder. The record names
                                                every copy and the one processes read. The file it replaces is kept
                                                for `region --live --revert`.
  A boot that never reaches macOS still needs the Recovery (install/revert below).
  The bundle's launcher (BUNDLE/cache-loop OP ...) passes --bundle BUNDLE to every operation: apply and confirm then
  also check that the staged or applied family is that bundle's.

Host: cacheloop.py recode BUNDLE OUT      BUNDLE's family, python and record (APFS clones) with this checkout's code
                                          and launcher: a code-only update; the record names the source bundle.

Host, the live loop on a booted target over SSH (what a developer would otherwise type on the target):
  cacheloop.py live BUNDLE --ssh 'ssh -i KEY root@ADDR' [--steps push,stage,apply,restart,confirm,region]
                   [--region FILE [--region-for booted|applied]] [--restart auto|none]
                   [--recovery-ssh CMD] [--record FILE]
      push: the bundle to /private/var/tmp/hao-cache-loop/bundle (its family only when stage runs); stage: the
      bundle's `cache-loop stage --live` as a one-shot launchd job (it outlives a dropped connection; about 21 min
      while the Mac is in use), polled until it ends, then `status --live` must say staged with this bundle's family;
      apply; restart: `shutdown -r`, then wherever it lands (the image from a new boot, or the NetBoot Recovery,
      where the internal disk's OpenCore is blessed for the next boot only); confirm: wait for the image and its
      confirm daemon, then the booted cache must be the bundle's (a reverted confirm stops the run); region: the
      region file through `cache-loop region --live`. Each step's result goes into --record (JSON); --steps resumes.

Target (root, from the NetBoot Recovery; the internal disk is not booted):
  cacheloop.py install --bundle OUT [--disk diskN] [--allow-provider-change] [--dry-run]
  cacheloop.py revert [--disk diskN]           the image's own family back, and the manifests hao verify reads
  cacheloop.py status [--disk diskN]

install checks, before it writes anything: root; the APFS tools the fold uses; one macOS volume group on the disk with a
folded image (golden-gate-shared-cache's record on System); the dev pack among the installed manifests; the bundle's
files against cache-loop.json; the macOS build; the reviewed roots (fold.check_roots) and their bytes against the
ones the image retired (the System record's providers); the family's input caches against the source inventory; no
image of the new family on System (fold.gate); 40 GB free in the container. It then keeps the image's os.dmg (a clone
in Preboot, made once) and the manifests, and builds the new sealed OS cryptex with fold.fold_cryptex, the image
build's own code, fills its holes with golden-image's allocate_cryptex_images (#90), and updates the manifests'
cache entries. The record is Data/private/var/db/hao/cache-loop/current.json; its "ledger" line goes into the host's
swap ledger (pipeline/swaps.py record-cache). revert puts the kept os.dmg and manifests back, which is also the state
hao-runtime's hao-install.py expects (its payload names the image's cache UUID).
"""
import argparse
import contextlib
import datetime
import hashlib
import json
import os
from pathlib import Path
import plistlib
import runpy
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import uuid

HERE = Path(__file__).resolve().parent
TOP = HERE.parents[2]                     # a checkout, or a bundle's code/ folder: the same layout
FOLD = TOP / 'patches/golden-gate-shared-cache/src'
USERSPACE = TOP / 'patches/golden-gate-userspace/src'
WEAKEN = TOP / 'pipeline/stages/weaken-dylibs.py'   # the kit's x86_64 CPython gets the same edit (inputs.sh)
# hdiutil refuses a mountpoint on the internal Data volume in the NetBoot Recovery ("Permission denied"): every image
# and volume is mounted under a folder in the Recovery's own /private/tmp. Large files stay where they are (the new
# cryptex images in Preboot beside os.dmg, the bundle and the state on Data).
MOUNT_ROOT = '/private/tmp'
INVENTORY = TOP / 'pipeline/cache-rebuild/{build}-inputs.json'

BASE = 'dyld_shared_cache_x86_64'
DYLD = 'System/Library/dyld'
CRYPTEX_DYLD = 'System/Volumes/Preboot/Cryptexes/OS/' + DYLD + '/'
LEDGER_PATH = '/' + CRYPTEX_DYLD + BASE + '*'     # the swap ledger's key for the whole family
SYSTEM_RECORD = 'System/Library/CoreServices/golden-gate-shared-cache.json'
MANIFESTS = 'private/var/db/hao/manifests'
STATE = 'private/var/db/hao/cache-loop'
KEPT = 'hao-cache-loop'                   # Preboot/GROUP/KEPT/os.dmg: the image's own OS cryptex, kept for revert
INSTALL_JSON = 'usr/lib/hao/install.json'
BUNDLE_RECORD = 'cache-loop.json'
METADATA = ('build.json', 'provider-provenance.json', 'retired-roots.txt')
SPACE = 40_000_000_000                    # golden-gate-shared-cache-install's budget: a new image, its compact copy
APFS = '/System/Library/Filesystems/apfs.fs/Contents/Resources'
TOOLS = ('/usr/bin/hdiutil', '/usr/sbin/diskutil', '/usr/bin/ditto', '/bin/cp', '/usr/bin/chflags',
         APFS + '/newfs_apfs', APFS + '/apfs_prepare_cryptex')
CODE = (('tools/hao/src/cacheloop.py', None), ('patches/golden-gate-shared-cache/src', ('kc-hook.sh',)),
        ('patches/golden-gate-userspace/src', ('inputs', 'build', 'kc-hook.sh', 'cryptex-cache-alias.sh')))
FLAGS = {0x80000: 'restricted', 0x20000: 'schg', 0x100000: 'sunlnk', 2: 'uchg', 0x8000: 'hidden', 1: 'nodump'}
LAUNCHER = '''#!/bin/sh
# cache-loop (developers), as root: BUNDLE/cache-loop install | revert | status [--disk diskN] [--dry-run] from the
# NetBoot Recovery with the internal disk not booted, or BUNDLE/cache-loop stage | apply | confirm | region FILE |
# status --live on the booted Mac (the live loop). Every operation gets --bundle BUNDLE. Python: the Recovery's hao
# one, else this bundle's (pack unpacked it and weakened its curses libraries, which a Recovery lacks). Keeps the
# Mac awake while it runs.
D=$(cd "$(dirname "$0")" && pwd)
PY=
for p in /usr/local/hao/python/bin/python3 "$D/python/bin/python3"; do
    if [ -x "$p" ]; then PY=$p; break; fi
done
if [ -z "$PY" ]; then echo "cache-loop: no Python here and none in $D (pack it with --python)" >&2; exit 5; fi
export PYTHONDONTWRITEBYTECODE=1
op=${1:?install, revert, status, stage, apply, confirm or region}; shift
if [ -x /usr/bin/caffeinate ]; then /usr/bin/caffeinate -dims -w $$ & fi
exec "$PY" -I -B "$D/code/tools/hao/src/cacheloop.py" "$op" --bundle "$D" "$@"
'''


class Refused(Exception):
    """A check stopped the loop before or while it wrote. CODE: hao's exit codes (3 space, 4 hash, 5 refused)."""
    def __init__(self, message, code=5):
        super().__init__(message)
        self.code = code


def say(text):
    print('cache-loop: ' + text, flush=True)


def sha256(path):
    h = hashlib.sha256()
    with open(path, 'rb') as stream:
        for block in iter(lambda: stream.read(1 << 24), b''):
            h.update(block)
    return h.hexdigest()


def family_digest(files):
    """The family's identity in the swap ledger: sha256 of its SHA256SUMS ("SHA256  NAME" per cache file, sorted)."""
    names = sorted(n for n in files if n.startswith(BASE))
    return hashlib.sha256(''.join('%s  %s\n' % (files[n], n) for n in names).encode()).hexdigest()


def cache_uuid(path):
    """The UUID of the dyld cache file PATH (header bytes 88-104), upper-case with dashes."""
    import uuid
    with open(path, 'rb') as stream:
        header = stream.read(104)
    if len(header) != 104 or not header.startswith(b'dyld_v1'):
        raise Refused('%s is not a dyld cache' % path, code=4)
    return str(uuid.UUID(bytes=header[88:104])).upper()


def write_json(path, value):
    """VALUE as PATH, replaced by rename after an fsync, 0644."""
    path = Path(path)
    temporary = path.with_name('.' + path.name + '.new')
    with temporary.open('w') as stream:
        json.dump(value, stream, indent=2, sort_keys=True)
        stream.write('\n')
        stream.flush()
        os.fsync(stream.fileno())
    os.chmod(temporary, 0o644)
    os.replace(temporary, path)


_CRYPTEX_IMAGES = ('os.dmg', 'app.dmg')
_ZERO_1M = bytes(1 << 20)


def _hole_map(path):
    """[(start, end)] of PATH's holes (SEEK_HOLE/SEEK_DATA); [] when the file system cannot report them."""
    holes = []
    fd = os.open(str(path), os.O_RDONLY)
    try:
        size, at = os.fstat(fd).st_size, 0
        while at < size:
            try:
                start = min(os.lseek(fd, at, os.SEEK_HOLE), size)
            except OSError:
                return []
            if start >= size:
                break
            try:
                end = os.lseek(fd, start, os.SEEK_DATA)
            except OSError as error:
                if getattr(error, 'errno', None) != 6:
                    return []
                end = size
            if end <= start:
                return []
            holes.append((start, end))
            at = end
    finally:
        os.close(fd)
    return holes


def allocate_cryptex_images(current, free=None, run=subprocess.check_call):
    """Fill sparse holes in Preboot's cryptex images (os.dmg, app.dmg) and refresh os.clone.dmg if needed."""
    current = Path(current)
    holes = {name: _hole_map(current / name) for name in _CRYPTEX_IMAGES if (current / name).is_file()}
    need = sum(e - s for h in holes.values() for s, e in h)
    clone = current / 'os.clone.dmg'
    reclone = clone.is_file() and (bool(holes.get('os.dmg')) or bool(_hole_map(clone)))
    if need:
        if free is None:
            st = os.statvfs(str(current))
            free = st.f_bavail * st.f_frsize
        if free < need + (1 << 30):
            raise RuntimeError('%s: the cryptex images have %d bytes of holes to fill (#90) and Preboot has %d bytes '
                               'free; nothing was written' % (current, need, free))
    filled = {}
    for name, ranges in holes.items():
        fd = os.open(str(current / name), os.O_WRONLY)
        try:
            for start, end in ranges:
                at = start
                while at < end:
                    view = memoryview(_ZERO_1M)[:min(len(_ZERO_1M), end - at)]
                    while view:
                        n = os.pwrite(fd, view, at)
                        view, at = view[n:], at + n
            os.fsync(fd)
        finally:
            os.close(fd)
        filled[name] = sum(e - s for s, e in ranges)
    if reclone:
        clone.unlink()
        run(['cp', '-c', str(current / 'os.dmg'), str(clone)])
    left = {name: _hole_map(current / name) for name in _CRYPTEX_IMAGES + ('os.clone.dmg',) if (current / name).is_file()}
    left = {name: h for name, h in left.items() if h}
    if left:
        raise RuntimeError('%s: holes left in %s (#90)' % (current, ', '.join(sorted(left))))
    return filled


def modules():
    """fold (golden-gate-shared-cache) and cryptex hole-allocation helper, from this checkout or bundle."""
    for folder in (FOLD, USERSPACE):
        if str(folder) not in sys.path:
            sys.path.insert(0, str(folder))
    import fold
    image = {'allocate_cryptex_images': allocate_cryptex_images}
    return fold, image


# Host: pack ---------------------------------------------------------------------------------------------------------

def source_inputs(path=None, build=None):
    """{cache file name: sha256} of the cache a family must be made from: a JSON object of names, a build.json (its
    x86_64 OS cryptex inputs) or a cache-rebuild inventory (view os); default the pinned inventory of BUILD."""
    path = Path(path) if path else Path(str(INVENTORY).format(build=build))
    value = json.loads(path.read_text())
    if isinstance(value, dict) and 'files' in value and isinstance(value['files'], list):     # an inventory
        rows = [(r['path'], r['sha256']) for r in value['files'] if r.get('view') == 'os']
    elif isinstance(value, dict) and 'inputs' in value:                                         # a build.json
        rows = [(r['path'], r['sha256']) for r in value['inputs']]
    elif isinstance(value, dict) and all(isinstance(v, str) for v in value.values()):
        rows = list(value.items())
    else:
        raise Refused('%s: not an inventory, a build.json or {name: sha256}' % path, code=2)
    out = {}
    for name, digest in rows:
        p = Path(name)
        if p.name.startswith(BASE) and (len(p.parts) == 1 or (p.parent.as_posix().endswith('/' + DYLD)
                                                              and '/DriverKit/' not in p.as_posix())):
            out[p.name] = digest
    if BASE not in out:
        raise Refused('%s names no %s' % (path, BASE), code=4)
    return out


def clone(source, target):
    """TARGET as a clone of SOURCE where the file system can (APFS), else a copy."""
    if subprocess.run(['/bin/cp', '-c', str(source), str(target)], stderr=subprocess.DEVNULL).returncode:
        shutil.copyfile(source, target)


def copy_code(out):
    """The code the target runs, from this checkout (or bundle), in the same layout under OUT."""
    def ignore(_, names):
        return [n for n in names if n in ('__pycache__', 'tests', '.DS_Store')]
    for rel, skip in CODE:
        source, target = TOP / rel, Path(out) / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        if source.is_dir():
            shutil.copytree(source, target, ignore=lambda d, n: ignore(d, n) + [x for x in n if x in (skip or ())])
        else:
            shutil.copyfile(source, target)


def checkout_identity():
    try:
        commit = subprocess.run(['git', '-C', str(TOP), 'rev-parse', 'HEAD'], capture_output=True, text=True,
                                check=True).stdout.strip()
        dirty = bool(subprocess.run(['git', '-C', str(TOP), 'status', '--porcelain'], capture_output=True,
                                    text=True, check=True).stdout.strip())
        return commit, dirty
    except (OSError, subprocess.CalledProcessError):
        return None, None


def install_names(directory):
    """The install paths of the x86_64 family in DIRECTORY (golden-gate-userspace's prespecialization.image_paths)."""
    modules()
    import prespecialization
    return prespecialization.image_paths(Path(directory))


def runtime_binding(old, new):
    """What the hao runtime needs for a family whose images are NEW after OLD (install paths): nothing when no install
    name is gone (units are looked up by LC_UUID, stubs bind by install name); a fold payload otherwise."""
    dropped, added = sorted(set(old) - set(new)), sorted(set(new) - set(old))
    decision = 'fold-payload' if dropped else 'none'
    return dict(decision=decision, dropped=dropped, added=added,
                why='stubs that link a removed install name fail to launch: build a fold runtime payload for this '
                    'family (hao-runtime)' if dropped else 'same install names: libhao needs no new payload')


def unpack_python(archive, out):
    """OUT/python from the python-build-standalone ARCHIVE (row python_x86_64), its interpreter's libedit, libncurses
    and libpanel loads made weak and the file signed ad hoc (pipeline/stages/weaken-dylibs.py, as for the kit's copy):
    Tahoe's Recovery has none of the three and dyld stopped python3.12 before it ran. Returns the names weakened."""
    import tarfile
    with tarfile.open(archive, 'r:gz') as tar:
        tar.extractall(out, filter='data')
    exe = Path(out) / 'python/bin/python3.12'
    if not exe.is_file():
        raise Refused('%s has no python/bin/python3.12' % archive, code=4)
    weaken = runpy.run_path(str(WEAKEN), run_name='weaken_dylibs')
    with contextlib.redirect_stdout(sys.stderr):
        weaken['main']([str(exe)])
    left = weaken['weaken'](exe)          # a second pass finds nothing left to weaken
    if left:
        raise Refused('%s still loads %s' % (exe, left), code=4)
    return [n for n in weaken['NAMES']]


def pack(family, out, source=None, python=None, previous=None):
    """The bundle OUT for the target from the family folder FAMILY (a rebuild's output). Returns cache-loop.json."""
    fold, _ = modules()
    family, out = Path(family), Path(out)
    if out.exists():
        raise Refused('%s exists; give a new folder' % out, code=2)
    for name in METADATA:
        if not (family / name).is_file():
            raise Refused('%s has no %s: give the family folder of a rebuild' % (family, name), code=2)
    art = fold.load_artifact(family)
    fold.check_roots(art['roots'], *fold.reviewed())
    build = json.loads((family / 'build.json').read_text())
    want = source_inputs(source, build.get('build'))
    if art['inputs'] != want:
        differ = sorted(n for n in set(art['inputs']) | set(want) if art['inputs'].get(n) != want.get(n))
        raise Refused('the family was made from another cache than the source inventory (%d files differ, first %s)'
                      % (len(differ), differ[:3]), code=4)
    out.mkdir(parents=True)
    (out / 'family').mkdir()
    files = {}
    for path in sorted(family.iterdir()):
        if path.is_file() and not path.is_symlink() and not path.name.startswith('.'):
            clone(path, out / 'family' / path.name)
            files[path.name] = sha256(out / 'family' / path.name)
    copy_code(out / 'code')
    (out / 'cache-loop').write_text(LAUNCHER)
    os.chmod(out / 'cache-loop', 0o755)
    weakened = unpack_python(python, out) if python else None
    commit, dirty = checkout_identity()
    record = dict(schema=1, build=build.get('build'), cache_uuid=cache_uuid(family / BASE),
                  family_digest=family_digest(files), files=files, source_inputs=want,
                  generator=dict(revision=art['revision'], commit=art['git_commit'], dirty=art['git_dirty']),
                  code=dict(commit=commit, dirty=dirty),
                  python=dict(archive=sha256(python), interpreter=sha256(out / 'python/bin/python3.12'),
                              weakened=weakened) if python else None,
                  family_from=str(family), packed=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                  runtime=runtime_binding(install_names(previous), install_names(family)) if previous else
                  dict(decision='checked on the target against the installed family'))
    write_json(out / BUNDLE_RECORD, record)
    say('packed %s: cache %s, family %s, %d files; runtime: %s' % (
        out, record['cache_uuid'], record['family_digest'][:12], len(files), record['runtime']['decision']))
    return record


def recode(bundle, out):
    """OUT: BUNDLE's family, python and record as they are (APFS clones), with this checkout's code and launcher: a
    code-only update of a packed family (a region step with newer rules, a fixed operation), not a new family. The
    record keeps the family's files and digest; its code identity becomes this checkout's, and `recoded` names the
    bundle it came from."""
    bundle, out = Path(bundle), Path(out)
    record = load_bundle(bundle)
    if out.exists():
        raise Refused('%s exists; give a new folder' % out, code=2)
    out.mkdir(parents=True)
    for name in ('family', 'python'):
        if (bundle / name).is_dir():
            subprocess.run(['cp', '-c', '-R', str(bundle / name), str(out / name)], check=True)
    copy_code(out / 'code')
    (out / 'cache-loop').write_text(LAUNCHER)
    os.chmod(out / 'cache-loop', 0o755)
    commit, dirty = checkout_identity()
    record = dict(record, code=dict(commit=commit, dirty=dirty),
                  recoded=dict(source=str(bundle), code=record.get('code'),
                               date=datetime.datetime.now(datetime.timezone.utc).isoformat()))
    write_json(out / BUNDLE_RECORD, record)
    load_bundle(out)
    say('recoded %s from %s: cache %s, family %s unchanged; code %s%s' % (
        out, bundle, record['cache_uuid'], record['family_digest'][:12], (commit or '?')[:12], ' (dirty)' if dirty else ''))
    return record


def load_bundle(bundle, verify=True):
    """cache-loop.json of BUNDLE, its family checked file by file (VERIFY)."""
    bundle = Path(bundle)
    try:
        record = json.loads((bundle / BUNDLE_RECORD).read_text())
    except (OSError, ValueError) as error:
        raise Refused('%s is not a cache-loop bundle (%s)' % (bundle, error), code=2)
    if record.get('schema') != 1 or not isinstance(record.get('files'), dict):
        raise Refused('%s: unknown cache-loop.json' % bundle, code=4)
    family = bundle / 'family'
    found = {p.name for p in family.iterdir() if p.is_file() and not p.name.startswith('.')}
    if found != set(record['files']):
        raise Refused('the bundle\'s family differs from cache-loop.json (missing %s, extra %s)' % (
            sorted(set(record['files']) - found)[:3], sorted(found - set(record['files']))[:3]), code=4)
    if verify:
        bad = [n for n, d in sorted(record['files'].items()) if sha256(family / n) != d]
        if bad:
            raise Refused('%d bundle files differ from cache-loop.json (copy it again): %s' % (len(bad), bad[:3]),
                          code=4)
    if family_digest(record['files']) != record['family_digest']:
        raise Refused('cache-loop.json\'s family digest is not its files\'', code=4)
    return record


# Target: discovery --------------------------------------------------------------------------------------------------

def plist(*command, run=None):
    run = run or (lambda c: subprocess.run(c, capture_output=True, check=True).stdout)
    return plistlib.loads(run([str(x) for x in command]))


def discover(disk=None, run=None):
    """{container, system, data, preboot (devices), group} of the one macOS volume group on DISK (default: on an
    internal physical disk); refuses when there is not exactly one."""
    listing = plist('/usr/sbin/diskutil', 'apfs', 'list', '-plist', run=run)
    found = []
    for container in listing.get('Containers', []):
        stores = [s.get('DeviceIdentifier', '') for s in container.get('PhysicalStores', [])]
        if disk:
            if not any(s == disk or (s.startswith(disk + 's') and s[len(disk) + 1:].isdigit()) for s in stores):
                continue
        elif not stores or not all(plist('/usr/sbin/diskutil', 'info', '-plist', s, run=run).get('Internal')
                                   for s in stores):
            continue
        volumes = container.get('Volumes', [])
        preboot = [v['DeviceIdentifier'] for v in volumes if 'Preboot' in v.get('Roles', [])]
        for system in (v for v in volumes if 'System' in v.get('Roles', [])):
            info = plist('/usr/sbin/diskutil', 'info', '-plist', system['DeviceIdentifier'], run=run)
            group = info.get('APFSVolumeGroupID')
            datas = [v['DeviceIdentifier'] for v in volumes if 'Data' in v.get('Roles', [])
                     and plist('/usr/sbin/diskutil', 'info', '-plist', v['DeviceIdentifier'],
                               run=run).get('APFSVolumeGroupID') == group]
            if group and len(datas) == 1 and len(preboot) == 1:
                found.append(dict(container=container.get('ContainerReference'), system=system['DeviceIdentifier'],
                                  data=datas[0], preboot=preboot[0], group=group,
                                  name=system.get('Name')))
    if len(found) != 1:
        raise Refused('%d macOS volume groups on %s (want 1): %s; name the disk with --disk' % (
            len(found), disk or 'the internal disks', [f['name'] for f in found]))
    return found[0]


class Target:
    """The unbooted install's volumes, mounted: SYSTEM (read), DATA (read-write), PREBOOT; CURRENT is
    Preboot/GROUP/cryptex1/current."""
    def __init__(self, system, data, preboot, group):
        self.system, self.data, self.preboot, self.group = Path(system), Path(data), Path(preboot), group
        self.current = self.preboot / group / 'cryptex1/current'
        self.kept = self.preboot / group / KEPT
        self.state = self.data / STATE
        self.manifests = self.data / MANIFESTS


@contextlib.contextmanager
def mounted(found, workspace):
    """The volumes of FOUND (discover) mounted with owners on (golden-gate-userspace's volume_mount)."""
    modules()
    from install import volume_mount
    with contextlib.ExitStack() as stack:
        mounts = {key: stack.enter_context(volume_mount(found[key], Path(workspace) / key))
                  for key in ('system', 'data', 'preboot')}
        yield Target(mounts['system'], mounts['data'], mounts['preboot'], found['group'])


# Target: checks -----------------------------------------------------------------------------------------------------

def installed_manifests(target):
    """{file name: manifest} of the installed manifests hao verify reads (format 1)."""
    out = {}
    for path in sorted(target.manifests.glob('*.json')):
        try:
            value = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if isinstance(value, dict) and value.get('format') == 1 and isinstance(value.get('files'), dict):
            out[path.name] = value
    return out


def require_dev(manifests):
    dev = sorted(n for n, m in manifests.items() if m.get('pack') == 'dev')
    if not dev:
        raise Refused('this image has no dev pack (no installed manifest of pack "dev"): the cache loop is for dev '
                      'images only')
    return dev


def image_family(manifests):
    """{cache file name: sha256} the installed manifests give the OS cryptex's x86_64 family (the image's cache)."""
    out = {}
    for m in manifests.values():
        for path, entry in m['files'].items():
            if path.startswith(CRYPTEX_DYLD + BASE):
                out[path[len(CRYPTEX_DYLD):]] = entry.get('sha256')
    return out


def system_record(target):
    path = target.system / SYSTEM_RECORD
    try:
        return json.loads(path.read_text())
    except (OSError, ValueError):
        raise Refused('/%s is missing: this image has no folded shared cache (a fold or cache-install image is '
                      'needed)' % SYSTEM_RECORD)


def system_build(target):
    try:
        return plistlib.loads((target.system / 'System/Library/CoreServices/SystemVersion.plist').read_bytes())[
            'ProductBuildVersion']
    except (OSError, ValueError, KeyError):
        raise Refused('cannot read the System build of the install')


def runtime_cache(target):
    """The x86_64 cache UUID hao-runtime's install.json names (its payload's), or None."""
    try:
        value = json.loads((target.system / INSTALL_JSON).read_text())
    except (OSError, ValueError):
        return None
    uuid_ = (value.get('payload') or {}).get('cache_uuid') or value.get('cache_uuid')
    return str(uuid_).replace('-', '').upper() if uuid_ else None


def provider_changes(art, image):
    """[root] whose bytes in the family differ from those the image retired (the System record's providers)."""
    have = image.get('providers') or {}
    roots = set(art['roots']) | set(have)
    return sorted(r for r in roots if art['providers'].get(r) != have.get(r))


def preflight(tools=TOOLS, euid=None):
    if (os.geteuid() if euid is None else euid) != 0:
        raise Refused('run it as root (the NetBoot Recovery\'s shell is)')
    missing = [t for t in tools if not os.access(t, os.X_OK)]
    if missing:
        raise Refused('this Recovery lacks %s: the fold cannot build a sealed cryptex here' % ', '.join(missing))


def free_bytes(path):
    st = os.statvfs(str(path))
    return st.f_bavail * st.f_frsize


def plan(target, bundle, record, art, fold, allow_provider_change=False, free=None, names=None):
    """Every check install makes before it writes; returns the facts the install records."""
    manifests = installed_manifests(target)
    dev = require_dev(manifests)
    image = system_record(target)
    build = system_build(target)
    if record.get('build') and build != record['build']:
        raise Refused('the family is for macOS %s, the install is %s' % (record['build'], build))
    fold.check_roots(art['roots'], *fold.reviewed())
    changed = provider_changes(art, image)
    if changed and not allow_provider_change:
        raise Refused('%d folded provider(s) differ from the bytes this image retired: %s (rebuild the family from '
                      'this image, or --allow-provider-change: those images\' runtime units then need re-keying)'
                      % (len(changed), changed[:5]), code=4)
    state = load_state(target)
    reference = state.get('source_inputs') or record['source_inputs']
    if art['inputs'] != reference:
        raise Refused('the family was made from another source cache than %s' % (
            'the first loop install\'s' if state.get('source_inputs') else 'the bundle\'s source inventory'), code=4)
    if not (target.current / 'os.dmg').is_file():
        raise Refused('%s/os.dmg is missing' % target.current)
    left = fold.gate(target.system, names if names is not None else install_names(Path(bundle) / 'family'))
    free = free_bytes(target.current) if free is None else free
    if free < SPACE:
        raise Refused('%d GB free in the container, the fold needs %d GB' % (free // 10**9, SPACE // 10**9), code=3)
    return dict(dev_manifests=dev, image_record=image, build=build, providers_changed=changed,
                left_on_disk_not_loaded=left, state=state, manifests=manifests)


# Target: state ------------------------------------------------------------------------------------------------------

def load_state(target):
    path = target.state / 'state.json'
    return json.loads(path.read_text()) if path.is_file() else {}


def save_state(target, state):
    target.state.mkdir(mode=0o755, parents=True, exist_ok=True)
    write_json(target.state / 'state.json', state)


def keep_image(target, manifests, image_digest, run):
    """Once per image: its os.dmg as a clone in Preboot/GROUP/KEPT, and the manifests hao verify reads."""
    target.kept.mkdir(mode=0o755, exist_ok=True)
    if not (target.kept / 'os.dmg').is_file():
        temporary = target.kept / '.os.dmg.new'
        if temporary.exists():
            temporary.unlink()
        run(['/bin/cp', '-c', str(target.current / 'os.dmg'), str(temporary)])
        os.replace(temporary, target.kept / 'os.dmg')
    folder = target.state / 'image-manifests'
    if not folder.is_dir():
        staging = target.state / '.image-manifests'
        shutil.rmtree(staging, ignore_errors=True)
        staging.mkdir(mode=0o755, parents=True)
        for name in manifests:
            shutil.copy2(target.manifests / name, staging / name)
        os.replace(staging, folder)
    return dict(kept=str(target.kept / 'os.dmg'), image_family_digest=image_digest)


def entries(dyld, names):
    """{manifest path: {sha256, mode, owner, flags}} of the family files NAMES installed in DYLD."""
    out = {}
    for name in sorted(names):
        path = Path(dyld) / name
        st = os.lstat(path)
        out[CRYPTEX_DYLD + name] = dict(
            sha256=sha256(path), mode='%04o' % stat.S_IMODE(st.st_mode), owner='%d:%d' % (st.st_uid, st.st_gid),
            flags=sorted(label for bit, label in FLAGS.items() if getattr(st, 'st_flags', 0) & bit))
    return out


def rewrite_manifests(target, manifests, installed):
    """Each manifest that lists the x86_64 family gets INSTALLED ({path: entry}) in place of its family entries.
    Returns the names changed."""
    changed = []
    for name, value in sorted(manifests.items()):
        if not any(p.startswith(CRYPTEX_DYLD + BASE) for p in value['files']):
            continue
        files = {p: e for p, e in value['files'].items() if not p.startswith(CRYPTEX_DYLD + BASE)}
        files.update(installed)
        write_json(target.manifests / name, dict(value, files=files))
        changed.append(name)
    return changed


def restore_manifests(target):
    folder = target.state / 'image-manifests'
    restored = []
    for path in sorted(folder.glob('*.json')):
        temporary = target.manifests / ('.' + path.name + '.revert')
        shutil.copy2(path, temporary)
        os.replace(temporary, target.manifests / path.name)
        restored.append(path.name)
    return restored


def tidy(folder):
    """Remove the work FOLDER, unless a volume is still mounted below it (then it stays, and is named): a failed
    detach must never turn into deleting a mounted volume's files."""
    folder = Path(folder)
    if not folder.is_dir():
        return
    for top, dirs, _ in os.walk(folder):
        for d in dirs:
            if os.path.ismount(os.path.join(top, d)):
                say('left %s: %s is still mounted' % (folder, os.path.join(top, d)))
                return
    shutil.rmtree(folder, ignore_errors=True)


def ledger_line(digest, source, action):
    return dict(path=LEDGER_PATH, sha256=digest, source='cache-loop %s %s' % (action, source))


# Target: install, revert, status ------------------------------------------------------------------------------------

def default_run(command):
    subprocess.run([str(c) for c in command], check=True)


def install(target, bundle, record, allow_provider_change=False, dry_run=False, ops=None):
    """The loop install on TARGET (mounted) from BUNDLE (load_bundle's RECORD). OPS (tests): fold, image (golden-image's
    functions), run, image_mount, free, names (the new family's install paths)."""
    ops = ops or {}
    started = time.monotonic()
    fold, image = (ops['fold'], ops['image']) if 'fold' in ops else modules()
    run = ops.get('run', default_run)
    family = Path(bundle) / 'family'
    art = fold.load_artifact(family)
    names = ops.get('names')
    if names is None:
        names = install_names(family)
    facts = plan(target, bundle, record, art, fold, allow_provider_change, ops.get('free'), names)
    state, manifests = facts.pop('state'), facts.pop('manifests')
    listed = image_family(manifests)
    image_digest = state.get('image_family_digest') or (family_digest(listed) if listed else None)
    hao_install = runtime_cache(target)
    say('macOS %s, dev manifests %s; image family %s, installing %s (cache %s)' % (
        facts['build'], ', '.join(facts['dev_manifests']), (image_digest or 'not listed')[:12],
        record['family_digest'][:12],
        record['cache_uuid']))
    if dry_run:
        binding = runtime_binding(state['image_names'], names) if state.get('image_names') else None
        say('dry run: every check passed; nothing was written; runtime: %s' % (
            binding['decision'] if binding else 'decided at install (the image\'s install names are read then)'))
        return dict(facts, dry_run=True, runtime=binding)
    if state.get('phase') == 'installing':
        raise Refused('an earlier loop install stopped part way: run revert first')
    if not state:
        state = dict(image_family_digest=image_digest, source_inputs=record['source_inputs'],
                     image_cache_uuid=None, installs=[])
    state.update(keep_image(target, manifests, image_digest, run), phase='installing',
                 installing=record['family_digest'])
    save_state(target, state)
    timings = dict(checks=round(time.monotonic() - started, 1))
    old_names = []
    fold_record = dict(artifact=Path(bundle).resolve().name, generator_revision=art['revision'],
                       generator_commit=art['git_commit'], generator_dirty=art['git_dirty'],
                       providers={r: art['providers'][r] for r in art['roots']})
    image_input = facts['image_record'].get('input', 'as-built')

    def check_input(dyld):
        # the inputs were checked against the source inventory (plan); the image's own fold decided which later edit
        # groups the source lacked, and the new family relates to that source the same way
        old_names.extend(install_names(dyld) if 'names_of' not in ops else ops['names_of'](dyld))
        if state.get('image_cache_uuid') is None:          # the first loop install: dyld is the image's own family
            state['image_cache_uuid'] = cache_uuid(Path(dyld) / BASE)
            state['image_names'] = list(old_names)
            if not state.get('image_family_digest'):        # no manifest lists it: hash it once, for the ledger
                state['image_family_digest'] = family_digest(
                    {p.name: sha256(p) for p in Path(dyld).iterdir() if p.name.startswith(BASE)})
            save_state(target, state)
        return image_input
    workspace = Path(tempfile.mkdtemp(prefix='cache-loop-', dir=ops.get('mount_root', MOUNT_ROOT)))   # mountpoints
    try:
        t = time.monotonic()
        new_names = fold.fold_cryptex(target.current, family, art, workspace, fold_record, check_input)
        timings['fold'] = round(time.monotonic() - t, 1)
        t = time.monotonic()
        fold_record['holes_filled'] = image['allocate_cryptex_images'](target.current)
        timings['holes'] = round(time.monotonic() - t, 1)
        t = time.monotonic()
        mount = ops.get('image_mount') or image_mount
        with mount(target.current / 'os.dmg', workspace / 'installed-os') as installed:
            files = entries(installed / DYLD, [n for n in art['files']])
        timings['manifests'] = round(time.monotonic() - t, 1)
    finally:
        tidy(workspace)
    changed = rewrite_manifests(target, manifests, files)
    # the ledger names what is on the laptop: the installed bytes (the fold re-signs with 4 KiB pages and renames the
    # model gates when the image needs them), so a family equal to the image's has the image's digest
    installed = {p[len(CRYPTEX_DYLD):]: e['sha256'] for p, e in files.items()}
    installed_digest = family_digest(installed)
    # the runtime payload on the image was built for the image's family: compare with that one's install names
    binding = runtime_binding(state.get('image_names') or old_names, new_names)
    binding['previous_dropped'] = sorted(set(old_names) - set(new_names))
    record_out = dict(
        action='install', date=datetime.datetime.now(datetime.timezone.utc).isoformat(), bundle=str(bundle),
        family_digest=record['family_digest'], cache_uuid=record['cache_uuid'],
        previous_cache_uuid=state.get('current_cache_uuid') or state.get('image_cache_uuid'),
        image_cache_uuid=state.get('image_cache_uuid'), image_family_digest=state.get('image_family_digest'),
        installed=installed, installed_digest=installed_digest,
        manifests_changed=changed, runtime=binding, providers_changed=facts['providers_changed'],
        hao_install=dict(install_json_cache_uuid=hao_install,
                         refuses=bool(hao_install) and hao_install != record['cache_uuid'].replace('-', '')),
        fold=fold_record, timings=dict(timings, total=round(time.monotonic() - started, 1)),
        ledger=ledger_line(installed_digest, Path(bundle).name, 'install'),
        left_on_disk_not_loaded=facts['left_on_disk_not_loaded'])
    state.update(phase='loop', current_family_digest=installed_digest, current_cache_uuid=record['cache_uuid'])
    state.pop('installing', None)
    state['installs'] = (state.get('installs') or [])[-19:] + [dict(date=record_out['date'],
                                                                     family=record['family_digest'],
                                                                     cache_uuid=record['cache_uuid'])]
    write_json(target.state / 'current.json', record_out)
    save_state(target, state)
    report(record_out)
    return record_out


# Live loop: prepare while running, apply at restart, confirm after boot -------------------------------------------
#
# Like a macOS update: the slow part (building and checking the new sealed OS cryptex) runs while the Mac is in use,
# into a staging folder beside cryptex1/current made of APFS clones of it; the live cryptex and the manifests are not
# touched. Applying is two atomic renames (os.clone.dmg, then os.dmg: each a complete sealed image) plus the manifests;
# the running system keeps the image it booted with until the restart grafts the new one. After the boot, confirm
# keeps the new family when the booted cache is the one applied, else puts the previous images and manifests back.

STAGED = 'hao-staged'                      # Preboot/GROUP/cryptex1/STAGED: the prepared cryptex
PREVIOUS = 'hao-previous'                  # Preboot/GROUP/cryptex1/PREVIOUS: what apply replaced, for confirm
IMAGES = ('os.clone.dmg', 'os.dmg')        # replaced by apply, in this order
CONFIRM_LABEL = 'dev.hao.cache-loop.confirm'
CONFIRM_PLIST = 'Library/LaunchDaemons/' + CONFIRM_LABEL + '.plist'   # on Data: runs confirm once after the boot


def confirm_daemon(target, python=None, code=None):
    """The launch daemon that runs `confirm --live --restart-on-revert` once at the next boot, with this bundle's
    Python and code; confirm removes it."""
    path = target.data / CONFIRM_PLIST
    path.parent.mkdir(parents=True, exist_ok=True)
    value = dict(Label=CONFIRM_LABEL, RunAtLoad=True, LaunchOnlyOnce=True,
                 ProgramArguments=[str(python or sys.executable), str(code or Path(__file__).resolve()), 'confirm',
                                   '--live', '--restart-on-revert'],
                 StandardOutPath='/private/var/log/hao-cache-loop-confirm.log',
                 StandardErrorPath='/private/var/log/hao-cache-loop-confirm.log')
    temporary = path.with_name('.' + path.name)
    temporary.write_bytes(plistlib.dumps(value))
    os.chmod(temporary, 0o644)
    os.replace(temporary, path)
    return path


def progress(target, state, phase):
    """Record PHASE with its start time in the loop state (what `status --live` shows while a long step runs)."""
    now = datetime.datetime.now(datetime.timezone.utc).isoformat()
    steps = state.setdefault('progress', [])
    if steps and 'ended' not in steps[-1]:
        steps[-1]['ended'] = now
    steps.append(dict(phase=phase, started=now))
    del steps[:-20]
    save_state(target, state)
    say('%s: %s' % (now[11:19], phase))


def identity_of(path):
    st = os.stat(path)
    return dict(inode=st.st_ino, size=st.st_size, mtime_ns=st.st_mtime_ns)


def stage(target, bundle, record, allow_provider_change=False, ops=None):
    """Prepare BUNDLE's family as a sealed OS cryptex in Preboot/GROUP/cryptex1/STAGED (clones of current, folded),
    with the manifest entries it will need; nothing live is changed. Returns the staged record."""
    ops = ops or {}
    started = time.monotonic()
    fold, image = (ops['fold'], ops['image']) if 'fold' in ops else modules()
    run = ops.get('run', default_run)
    family = Path(bundle) / 'family'
    art = fold.load_artifact(family)
    names = ops.get('names')
    if names is None:
        names = install_names(family)
    facts = plan(target, bundle, record, art, fold, allow_provider_change, ops.get('free'), names)
    state, manifests = facts.pop('state'), facts.pop('manifests')
    if state.get('phase') in ('installing', 'applying', 'pending-confirm'):
        raise Refused('the loop is in phase %s: finish it (confirm or revert) first' % state['phase'])
    listed = image_family(manifests)
    image_digest = state.get('image_family_digest') or (family_digest(listed) if listed else None)
    staging = target.current.parent / STAGED
    if staging.exists():
        shutil.rmtree(staging)
    staging.mkdir(mode=0o755)
    state['progress'] = []
    progress(target, state, 'stage: cloning the live cryptex images')
    for name in IMAGES:                    # only what apply replaces (the fold rebuilds both from os.dmg)
        if not (target.current / name).is_file():
            raise Refused('the live cryptex has no %s' % name)
        run(['/bin/cp', '-c', str(target.current / name), str(staging / name)])
    if not state:
        state = dict(image_family_digest=image_digest, source_inputs=record['source_inputs'],
                     image_cache_uuid=None, installs=[])
    state.update(keep_image(target, manifests, image_digest, run))
    old_names = []
    fold_record = dict(artifact=Path(bundle).resolve().name, generator_revision=art['revision'],
                       generator_commit=art['git_commit'], generator_dirty=art['git_dirty'],
                       providers={r: art['providers'][r] for r in art['roots']})
    image_input = facts['image_record'].get('input', 'as-built')

    def check_input(dyld):
        old_names.extend(install_names(dyld) if 'names_of' not in ops else ops['names_of'](dyld))
        if state.get('image_cache_uuid') is None:
            state['image_cache_uuid'] = cache_uuid(Path(dyld) / BASE)
            state['image_names'] = list(old_names)
        return image_input
    workspace = Path(tempfile.mkdtemp(prefix='cache-loop-', dir=ops.get('mount_root', MOUNT_ROOT)))
    try:
        progress(target, state, 'stage: folding the family into a new sealed os.dmg (copy, replace, compact, seal)')
        new_names = fold.fold_cryptex(staging, family, art, workspace, fold_record, check_input)
        progress(target, state, 'stage: filling image holes')
        fold_record['holes_filled'] = image['allocate_cryptex_images'](staging)
        progress(target, state, 'stage: reading the staged family for the manifests')
        mount = ops.get('image_mount') or image_mount
        with mount(staging / 'os.dmg', workspace / 'staged-os') as staged:
            files = entries(staged / DYLD, [n for n in art['files']])
    finally:
        tidy(workspace)
    installed = {p[len(CRYPTEX_DYLD):]: e['sha256'] for p, e in files.items()}
    out = dict(action='stage', date=datetime.datetime.now(datetime.timezone.utc).isoformat(), bundle=str(bundle),
               family_digest=record['family_digest'], cache_uuid=record['cache_uuid'], files=files,
               installed=installed, installed_digest=family_digest(installed),
               images={n: identity_of(staging / n) for n in IMAGES},
               runtime=runtime_binding(state.get('image_names') or old_names, new_names),
               providers_changed=facts['providers_changed'], fold=fold_record,
               timings=dict(total=round(time.monotonic() - started, 1)))
    state.update(phase='staged', staged=record['family_digest'])
    write_json(target.state / 'staged.json', out)
    progress(target, state, 'staged')
    say('staged %s (cache %s) in %s s: apply it, then restart' % (record['family_digest'][:12], record['cache_uuid'],
                                                                   out['timings']['total']))
    return out


def apply(target, ops=None, bundle=None):
    """Put the staged cryptex in place for the next boot and the manifests with it; keeps what it replaced in
    Preboot/GROUP/cryptex1/PREVIOUS for confirm. The running system keeps its booted image until the restart.
    BUNDLE (the launcher passes its own): the staged family must be that bundle's."""
    ops = ops or {}
    run = ops.get('run', default_run)
    state = load_state(target)
    staged_path = target.state / 'staged.json'
    staging = target.current.parent / STAGED
    if state.get('phase') != 'staged' or not staged_path.is_file() or not staging.is_dir():
        raise Refused('nothing staged to apply (phase %s)' % state.get('phase'))
    staged = json.loads(staged_path.read_text())
    if bundle is not None and load_bundle(bundle, verify=False)['family_digest'] != staged['family_digest']:
        raise Refused('the staged family %s is not this bundle\'s %s: stage this bundle first' % (
            staged['family_digest'][:12], load_bundle(bundle, verify=False)['family_digest'][:12]))
    for name in IMAGES:
        if not (staging / name).is_file() or identity_of(staging / name) != staged['images'][name]:
            raise Refused('the staged %s changed after stage: stage again' % name)
    manifests = installed_manifests(target)
    previous = target.current.parent / PREVIOUS
    if previous.exists():
        shutil.rmtree(previous)
    previous.mkdir(mode=0o755)
    for name in IMAGES:
        run(['/bin/cp', '-c', str(target.current / name), str(previous / name)])
    kept = previous / 'manifests'
    kept.mkdir(mode=0o755)
    for name in manifests:
        shutil.copy2(target.manifests / name, kept / name)
    state.update(phase='applying', applying=staged['family_digest'],
                 previous_cache_uuid=state.get('current_cache_uuid') or state.get('image_cache_uuid'))
    progress(target, state, 'apply: renaming the staged images into place')
    for name in IMAGES:
        os.replace(staging / name, target.current / name)
    changed = rewrite_manifests(target, manifests, staged['files'])
    shutil.rmtree(staging)
    out = dict(staged, action='apply', date=datetime.datetime.now(datetime.timezone.utc).isoformat(),
               previous_cache_uuid=state['previous_cache_uuid'], manifests_changed=changed,
               ledger=ledger_line(staged['installed_digest'], Path(staged['bundle']).name, 'install'))
    out.pop('files', None)
    write_json(target.state / 'current.json', out)
    staged_path.unlink()
    state.update(phase='pending-confirm', expected_cache_uuid=staged['cache_uuid'],
                 current_family_digest=staged['installed_digest'], current_cache_uuid=staged['cache_uuid'])
    state.pop('staged', None)
    state.pop('applying', None)
    progress(target, state, 'applied: restart to boot it')
    if ops.get('daemon', True):
        out['confirm_daemon'] = str(confirm_daemon(target, ops.get('python'), ops.get('code')))
    say('applied %s: restart to boot it; confirm runs after the boot' % staged['family_digest'][:12])
    return out


def booted_cache_uuid():
    """The UUID of the shared cache this process mapped (dyld)."""
    import ctypes
    buffer = (ctypes.c_ubyte * 16)()
    if not ctypes.CDLL(None)._dyld_get_shared_cache_uuid(buffer):
        raise Refused('this process has no shared cache')
    return str(uuid.UUID(bytes=bytes(buffer))).upper()


def confirm(target, booted=None, ops=None, bundle=None):
    """After the boot that followed apply: keep the applied family when the booted cache is it, else put the
    previous images and manifests back (another restart then boots them). Returns the decision. BUNDLE: the applied
    family must be that bundle's (nothing is changed otherwise)."""
    ops = ops or {}
    state = load_state(target)
    if bundle is not None and state.get('phase') == 'pending-confirm' and \
            load_bundle(bundle, verify=False)['cache_uuid'].upper() != state['expected_cache_uuid'].upper():
        raise Refused('the applied cache %s is not this bundle\'s %s' % (
            state['expected_cache_uuid'], load_bundle(bundle, verify=False)['cache_uuid']))
    daemon = target.data / CONFIRM_PLIST
    if daemon.exists():
        daemon.unlink()                    # once: whatever is decided below, the next boot does not run it again
    if state.get('phase') != 'pending-confirm':
        raise Refused('nothing to confirm (phase %s)' % state.get('phase'))
    booted = (booted or booted_cache_uuid()).upper()
    expected = state['expected_cache_uuid'].upper()
    previous = target.current.parent / PREVIOUS
    if booted == expected:
        state.update(phase='loop', confirmed=datetime.datetime.now(datetime.timezone.utc).isoformat())
        state.pop('expected_cache_uuid', None)
        progress(target, state, 'confirmed: booted cache %s' % booted)
        shutil.rmtree(previous, ignore_errors=True)
        say('confirmed: booted cache %s is the applied one' % booted)
        return dict(decision='kept', booted=booted)
    for name in IMAGES:
        os.replace(previous / name, target.current / name)
    for path in sorted((previous / 'manifests').iterdir()):
        os.replace(path, target.manifests / path.name)
    shutil.rmtree(previous, ignore_errors=True)
    state.update(phase='loop', current_cache_uuid=state.get('previous_cache_uuid'),
                 reverted=dict(date=datetime.datetime.now(datetime.timezone.utc).isoformat(), booted=booted,
                               expected=expected))
    state.pop('expected_cache_uuid', None)
    progress(target, state, 'reverted: booted %s, expected %s' % (booted, expected))
    say('NOT confirmed: booted cache %s, applied %s; the previous images and manifests are back: restart' % (
        booted, expected))
    return dict(decision='reverted', booted=booted, expected=expected)


# Where a process looks for <cache UUID>.region, first valid file wins (hao-runtime include/hao/aot.h,
# hao_swmd_region_dirs): the live folder on Data, the older Data folder, then the image's own. A live update goes
# into the first: under /Library/Apple (SIP-restricted, root:wheel), which App Sandbox (application.sb: /Library)
# and every system.sb profile (/Library/Apple) may read; neither may read /private/var/db/hao.
REGION_DIRS = (('data', 'Library/Apple/usr/lib/hao/aot'), ('data', 'private/var/db/hao'), ('system', 'usr/lib/hao/aot'))
REGION_DIR = REGION_DIRS[0][1]
REGION_ANCHOR = 'Library/Apple'           # on every install (Rosetta's folder); the levels below it are made here
REGION_MAGIC = b'HAOREGF\0'
RUNTIME_LIB = 'usr/lib/hao/libhao.dylib'
RUNTIME_LIVE_MARK = b'/Library/Apple/usr/lib/hao/aot\0'   # in a runtime that reads the live folder


def region_header(path):
    """The cache UUID (upper case, dashes) a region file is for: its 32-byte header (magic, version 1, size 32, UUID);
    refused for anything else."""
    with open(path, 'rb') as stream:
        head = stream.read(32)
    if len(head) != 32 or head[:8] != REGION_MAGIC or int.from_bytes(head[8:12], 'little') != 1 or \
            int.from_bytes(head[12:16], 'little') != 32:
        raise Refused('%s is not a guest-record region file (no HAOREGF version 1 header)' % path, code=4)
    return str(uuid.UUID(bytes=head[16:32])).upper()


def owned_folder(path, owner):
    """PATH: a folder (no link), OWNER's, writable by its owner only; Refused otherwise."""
    st = os.lstat(path) if os.path.lexists(path) else None
    if st is None or not stat.S_ISDIR(st.st_mode):
        raise Refused('%s is missing or not a folder' % path)
    if (st.st_uid, st.st_gid) != tuple(owner) or st.st_mode & 0o022:
        raise Refused('%s is %d:%d mode %o: hao reads AOT and region files only from a root:wheel folder no one '
                      'else can write (copy with --no-o --no-g, then fix it)' % (path, st.st_uid, st.st_gid,
                                                                                stat.S_IMODE(st.st_mode)))


def region_folder(target, owner=(0, 0)):
    """Data/Library/Apple/usr/lib/hao/aot, checked the way hao trusts it: /Library/Apple and every level below it a
    folder (no link), root:wheel (OWNER), writable by its owner only; the missing levels made so (a target whose
    SIP forbids it refuses: live updates are for development images)."""
    folder = target.data / REGION_ANCHOR
    owned_folder(folder, owner)
    for part in Path(REGION_DIR).relative_to(REGION_ANCHOR).parts:
        folder = folder / part
        if not os.path.lexists(folder):
            try:
                os.mkdir(folder, 0o755)
            except PermissionError as why:
                raise Refused('cannot make %s (%s): SIP protects /Library/Apple on this install; a live region '
                              'update needs a development image' % (folder, why.strerror))
            os.chmod(folder, 0o755)
            if os.geteuid() == 0:
                os.chown(folder, *owner)
        owned_folder(folder, owner)
    return folder


def runtime_reads_live(target):
    """Does the installed runtime look for region files in the live folder (REGION_DIR)?"""
    path = target.system / RUNTIME_LIB
    return path.is_file() and RUNTIME_LIVE_MARK in path.read_bytes()


def region_copies(target, name):
    """Every copy of region file NAME a process would look at, in its order: [dict(folder, sha256 or None)], and the
    index of the one it reads (the first whose header names the cache), or None."""
    rows, winner = [], None
    cache = None
    for volume, folder in REGION_DIRS:
        path = getattr(target, volume) / folder / name
        digest = sha256(path) if path.is_file() else None
        if digest and winner is None:
            try:
                cache = region_header(path)
            except Refused:
                cache = None
            if cache and cache.replace('-', '').lower() + '.region' == name:
                winner = len(rows)
        rows.append(dict(folder='/' + folder, sha256=digest))
    return rows, winner


def region(target, source, want='booted', booted=None, revert=False, owner=(0, 0)):
    """Install the region file SOURCE for the booted cache (WANT booted) or the applied one (WANT applied, after
    apply and before its restart), keeping the file it replaces; REVERT puts that one back. Returns the record.
    OWNER: what the folder and the file must be (root:wheel; tests run as themselves)."""
    if not revert and not runtime_reads_live(target):
        raise Refused('the installed runtime (%s) does not read %s: install a runtime that does (hao-runtime bac8ddb9 '
                      'or later) before a live region update, or no process will read it' % (
                          '/' + RUNTIME_LIB, '/' + REGION_DIR))
    folder = region_folder(target, owner)
    state = load_state(target)
    if want == 'applied':
        if state.get('phase') != 'pending-confirm':
            raise Refused('no applied family waiting for its boot (phase %s): install for the booted cache' %
                          state.get('phase'))
        cache = state['expected_cache_uuid'].upper()
    else:
        cache = (booted or booted_cache_uuid()).upper()
    name = cache.replace('-', '').lower() + '.region'
    kept = target.state / 'region-previous'
    installed = folder / name
    regions = state.setdefault('regions', {})
    if revert:
        previous = kept / name
        if previous.is_file():
            data = previous.read_bytes()
        elif name in regions and regions[name].get('previous') is None:
            data = None                    # there was none: remove ours
        else:
            raise Refused('no earlier region file for cache %s kept' % cache)
    else:
        file_cache = region_header(source)
        if file_cache != cache:
            raise Refused('%s is for cache %s, the %s cache is %s' % (source, file_cache, want, cache), code=4)
        data = Path(source).read_bytes()
    previous_sha = sha256(installed) if installed.is_file() else None
    if not revert:
        kept.mkdir(mode=0o755, parents=True, exist_ok=True)
        if installed.is_file():
            shutil.copyfile(installed, kept / name)
        elif (kept / name).exists():
            (kept / name).unlink()
    if data is None:
        installed.unlink(missing_ok=True)
        digest = None
    else:
        temporary = folder / ('.' + name + '.new')
        fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o644)
        try:
            os.write(fd, data)
            os.fchmod(fd, 0o644)
            if os.geteuid() == 0:
                os.fchown(fd, *owner)
            os.fsync(fd)
        finally:
            os.close(fd)
        os.replace(temporary, installed)
        digest = sha256(installed)
        if digest != hashlib.sha256(data).hexdigest():
            raise Refused('%s does not read back as written' % installed, code=4)
    out = dict(action='region-revert' if revert else 'region', date=datetime.datetime.now(
        datetime.timezone.utc).isoformat(), cache_uuid=cache, file=str(installed), sha256=digest,
        previous=previous_sha, source=None if revert else str(source))
    copies, winner = region_copies(target, name)
    out.update(copies=copies, read=None if winner is None else copies[winner]['folder'])
    regions[name] = out
    save_state(target, state)
    write_json(target.state / 'region.json', out)
    say('%s %s for cache %s (%s); each process reads %s at its next launch, sandboxed ones included%s' % (
        'restored' if revert else 'installed', installed, cache, (digest or 'removed')[:12],
        'the copy in %s' % out['read'] if out['read'] else 'the region inside the cache (no file)',
        ''.join('; also %s (%s, not read)' % (c['folder'], c['sha256'][:12]) for k, c in enumerate(copies)
                if c['sha256'] and k != winner)))
    return out


def live_target(run_plist=None):
    """The booted install's volumes (the live loop): System /, Data, Preboot and the boot volume group."""
    info = (run_plist or (lambda: plist('/usr/sbin/diskutil', 'info', '-plist', '/')))()
    group = info.get('APFSVolumeGroupID')
    if not group:
        raise Refused('the boot volume has no APFS volume group')
    return Target('/', '/System/Volumes/Data', '/System/Volumes/Preboot', group)


def report(out):
    say('%s done in %s s: cache %s (family %s)' % (out['action'], out['timings'].get('total'), out['cache_uuid'],
                                                    out['family_digest'][:12]))
    binding = out.get('runtime') or {}
    if binding.get('dropped'):
        say('WARNING: %d install names of the installed family are gone (%s ...): stubs that link them fail to '
            'launch; build a fold runtime payload for this family (hao-runtime), then install its root'
            % (len(binding['dropped']), ', '.join(binding['dropped'][:3])))
    if out.get('providers_changed'):
        say('WARNING: folded providers changed: %s; their runtime units need re-keying (or inference binding)'
            % ', '.join(out['providers_changed'][:5]))
    if (out.get('hao_install') or {}).get('refuses'):
        say('NOTE: hao-runtime\'s install.json names cache %s: hao-install.py (payload, --install-live, --overlay) '
            'refuses until `cache-loop revert` or a payload built for %s' % (
                out['hao_install']['install_json_cache_uuid'], out['cache_uuid']))
    say('ledger: %s %s  (host: pipeline/swaps.py record-cache current.json --laptop NAME)' % (
        out['ledger']['path'], out['ledger']['sha256'][:12]))


@contextlib.contextmanager
def image_mount(image, folder):
    modules()
    from cryptex import image_mount as mount
    with mount(Path(image), Path(folder)) as path:
        yield path


def revert(target, ops=None):
    """The image's own OS cryptex and manifests back (what hao verify and hao-install.py expect)."""
    ops = ops or {}
    started = time.monotonic()
    _, image = (ops['fold'], ops['image']) if 'fold' in ops else modules()
    run = ops.get('run', default_run)
    state = load_state(target)
    kept = target.kept / 'os.dmg'
    if not state or not kept.is_file():
        raise Refused('nothing to revert: no loop install on this image (no %s)' % kept)
    temporary = target.current / '.hao-cache-loop-revert.dmg'
    if temporary.exists():
        temporary.unlink()
    run(['/bin/cp', '-c', str(kept), str(temporary)])
    for name in ('os.clone.dmg', 'os.dmg'):
        path = target.current / name
        if path.exists():
            os.chflags(path, 0)
            path.unlink()
    os.replace(temporary, target.current / 'os.dmg')
    run(['/bin/cp', '-c', str(target.current / 'os.dmg'), str(target.current / 'os.clone.dmg')])
    holes = image['allocate_cryptex_images'](target.current)
    restored = restore_manifests(target)
    digest = state.get('image_family_digest')
    out = dict(action='revert', date=datetime.datetime.now(datetime.timezone.utc).isoformat(),
               family_digest=digest, cache_uuid=state.get('image_cache_uuid') or '?',
               manifests_restored=restored, holes_filled=holes,
               reverted_from=dict(family=state.get('current_family_digest'), cache_uuid=state.get('current_cache_uuid')),
               timings=dict(total=round(time.monotonic() - started, 1)),
               ledger=ledger_line(digest, 'image', 'revert'))
    kept.unlink()
    shutil.rmtree(target.state / 'image-manifests', ignore_errors=True)
    history = target.state / 'history'
    history.mkdir(mode=0o755, exist_ok=True)
    os.replace(target.state / 'state.json', history / ('state-%s.json' % time.strftime('%Y%m%d-%H%M%S')))
    write_json(target.state / 'current.json', out)
    report(out)
    return out


def status(target):
    state = load_state(target)
    current = target.state / 'current.json'
    out = dict(state=state or None, last=json.loads(current.read_text()) if current.is_file() else None,
               kept=(target.kept / 'os.dmg').is_file())
    steps = (state or {}).get('progress') or []
    if steps:
        last = steps[-1]
        started = datetime.datetime.fromisoformat(last['started'])
        out['now'] = dict(phase=last['phase'], phase_seconds=round(
            (datetime.datetime.now(datetime.timezone.utc) - started).total_seconds()),
            staged=(state or {}).get('staged'), expected_cache_uuid=(state or {}).get('expected_cache_uuid'))
    print(json.dumps(out, indent=2, sort_keys=True))
    return out


# Host: the live loop over SSH --------------------------------------------------------------------------------------

REMOTE = '/private/var/tmp/hao-cache-loop'   # on the target's Data volume: survives the restarts
STAGE_LABEL = 'dev.hao.cache-loop.stage'
LIVE_STEPS = ('push', 'stage', 'apply', 'restart', 'confirm', 'region')
STATE_FILE = '/' + STATE + '/state.json'    # on the booted image only: a Recovery has the internal Data unmounted
ONE_TIME_BOOT = r"""ESP=$(diskutil list internal physical | awk '/^\/dev\// {print $1; exit}')s1
M=/private/var/tmp/hao-esp; mkdir -p $M
diskutil mount -mountPoint $M $ESP >/dev/null || exit 3
[ -f $M/EFI/OC/OpenCore.efi ] || { diskutil unmount $M >/dev/null; echo 'no EFI/OC/OpenCore.efi on the internal ESP'; exit 3; }
bless --mount $M --file $M/EFI/OC/OpenCore.efi --setBoot --nextonly || exit 3
diskutil unmount $M >/dev/null
nvram efi-boot-device 2>/dev/null | head -c 300; echo
(sleep 2; /sbin/reboot) >/dev/null 2>&1 &
"""


class Remote:
    """A root shell on the target through SSH (an argument list such as ssh -i KEY root@ADDR)."""
    def __init__(self, ssh, run=None, sleep=time.sleep):
        self.ssh = shlex.split(ssh) if isinstance(ssh, str) else list(ssh)
        self.run = run or subprocess.run
        self.sleep = sleep

    def sh(self, script, timeout=300, check=True):
        r = self.run(self.ssh + ['-o', 'ConnectTimeout=20', '/bin/sh -s'], input=script, text=True,
                     capture_output=True, timeout=timeout)
        if check and r.returncode:
            raise Refused('on the target (exit %s): %s' % (r.returncode, (r.stdout + r.stderr).strip()[-600:]))
        return r

    def up(self, test='true'):
        try:
            return self.sh(test, timeout=60, check=False).returncode == 0
        except subprocess.TimeoutExpired:
            return False

    def wait(self, test, what, limit, every=20):
        started = time.monotonic()
        while not self.up(test):
            if time.monotonic() - started > limit:
                raise Refused('%s: not within %d s' % (what, limit))
            self.sleep(every)
        return round(time.monotonic() - started)

    def copy(self, source, target, exclude=()):
        """rsync SOURCE (a folder: its contents) to TARGET on the target; owners are not kept (root owns what it
        gets: a folder hao trusts must stay root:wheel)."""
        rsh = ' '.join(shlex.quote(a) for a in self.ssh[:-1])
        command = ['rsync', '-a', '--delete', '--no-o', '--no-g', *('--exclude=' + e for e in exclude), '-e', rsh,
                   str(source) + ('/' if Path(source).is_dir() else ''), '%s:%s' % (self.ssh[-1], target)]
        r = self.run(command, capture_output=True, text=True)
        if r.returncode:
            raise Refused('copy to the target failed: %s' % r.stderr.strip()[-400:])


def remote_status(remote, launcher):
    """The target's `cache-loop status --live` (JSON)."""
    out = remote.sh('%s status --live' % shlex.quote(launcher), timeout=300).stdout
    return json.loads(out[out.index('{'):])


def stage_job(remote, launcher, log):
    """The stage as a one-shot system launchd job: an SSH drop does not stop it."""
    value = dict(Label=STAGE_LABEL, ProgramArguments=['/usr/bin/caffeinate', '-dims', launcher, 'stage', '--live'],
                 RunAtLoad=True, KeepAlive=False, StandardOutPath=log, StandardErrorPath=log)
    remote.sh("P=%s/stage.plist; cat > $P <<'PLIST'\n%sPLIST\nlaunchctl bootout system/%s 2>/dev/null; : > %s; "
              "launchctl bootstrap system $P" % (REMOTE, plistlib.dumps(value).decode(), STAGE_LABEL, log))


def live(bundle, ssh, steps=LIVE_STEPS, region_file=None, region_for='booted', restart='auto', recovery_ssh=None,
         record_path=None, poll=60, limits=None, remote=None, recovery=None):
    """The live loop on a booted target, from this Mac (see the module help). Returns the run record."""
    bundle = Path(bundle).resolve()
    record = load_bundle(bundle, verify=False)
    unknown = [s for s in steps if s not in LIVE_STEPS]
    if unknown:
        raise Refused('unknown steps %s (%s)' % (unknown, ', '.join(LIVE_STEPS)), code=2)
    if 'region' in steps and region_file is None:
        raise Refused('the region step needs --region FILE', code=2)
    if region_file is not None:
        file_cache = region_header(region_file)
        if region_for == 'applied' and file_cache != record['cache_uuid'].upper():
            raise Refused('%s is for cache %s, the bundle\'s is %s' % (region_file, file_cache, record['cache_uuid']),
                          code=4)
    limits = dict(dict(stage=3 * 3600, recovery=900, boot=1800, confirm=900), **(limits or {}))
    remote = remote or Remote(ssh)
    recovery = recovery or (Remote(recovery_ssh, remote.run, remote.sleep) if recovery_ssh else None)
    path = Path(record_path) if record_path else None
    out = json.loads(path.read_text()) if path and path.is_file() else {}
    out.update(bundle=str(bundle), cache_uuid=record['cache_uuid'], family_digest=record['family_digest'])
    out.setdefault('steps', {})
    launcher = REMOTE + '/bundle/cache-loop'

    def done(step, **facts):
        out['steps'][step] = dict(facts, ended=datetime.datetime.now(datetime.timezone.utc).isoformat())
        if path:
            write_json(path, out)
        say('live %s: %s' % (step, ', '.join('%s %s' % kv for kv in facts.items()) or 'done'))

    if 'push' in steps:
        remote.sh('mkdir -p %s && chmod 700 %s' % (REMOTE, REMOTE))
        remote.copy(bundle, REMOTE + '/bundle', exclude=() if 'stage' in steps else ('family/',))
        done('push', family='stage' in steps)
    if 'stage' in steps:
        log = REMOTE + '/stage.log'
        stage_job(remote, launcher, log)
        started = time.monotonic()
        remote.sleep(poll)
        while True:
            r = None
            try:
                r = remote.sh('launchctl print system/%s 2>/dev/null | grep -c "state = running"' % STAGE_LABEL,
                              timeout=60, check=False)
            except subprocess.TimeoutExpired:
                pass
            if r is not None and r.returncode in (0, 1) and r.stdout.strip() in ('0', ''):
                break                       # no longer running (an SSH failure is "unknown": poll on)
            if time.monotonic() - started > limits['stage']:
                raise Refused('stage still running after %d s: see %s on the target' % (limits['stage'], log))
            remote.sleep(poll)
        remote.sh('launchctl bootout system/%s 2>/dev/null; true' % STAGE_LABEL)
        tail = remote.sh('tail -5 %s' % log, check=False).stdout
        state = remote_status(remote, launcher).get('state') or {}
        if state.get('phase') != 'staged' or state.get('staged') != record['family_digest']:
            raise Refused('stage did not stage this bundle (phase %s): %s' % (state.get('phase'), tail.strip()[-400:]))
        done('stage', seconds=round(time.monotonic() - started), log=log)
    if 'apply' in steps:
        r = remote.sh('%s apply --live' % launcher)
        state = remote_status(remote, launcher).get('state') or {}
        if state.get('phase') != 'pending-confirm' or \
                str(state.get('expected_cache_uuid')).upper() != record['cache_uuid'].upper():
            raise Refused('apply did not leave this family for the next boot: %s' % r.stdout.strip()[-400:])
        done('apply', expected=record['cache_uuid'])
    if 'region' in steps and region_for == 'applied':
        live_region(remote, launcher, region_file, 'applied', done)
    if 'restart' in steps and restart != 'none':
        done('restart', **restart_target(remote, recovery, limits))
    if 'confirm' in steps:
        started = time.monotonic()
        while True:
            state = {}
            try:
                state = remote_status(remote, launcher).get('state') or {}
            except (Refused, subprocess.TimeoutExpired, ValueError):
                pass
            if state.get('phase') == 'loop':
                break
            if time.monotonic() - started > limits['confirm']:
                raise Refused('no confirm within %d s (phase %s): see /private/var/log/hao-cache-loop-confirm.log'
                              % (limits['confirm'], state.get('phase')))
            remote.sleep(20)
        last = (state.get('progress') or [{}])[-1].get('phase', '')
        if str(state.get('current_cache_uuid')).upper() != record['cache_uuid'].upper() or \
                not last.startswith('confirmed'):
            raise Refused('the target did not keep the family: %s (current %s)' % (last, state.get('current_cache_uuid')))
        done('confirm', booted=record['cache_uuid'], phase=last)
    if 'region' in steps and region_for == 'booted':
        live_region(remote, launcher, region_file, 'booted', done)
    return out


def restart_target(remote, recovery, limits, every=20):
    """Restart the target and wait for the image to answer from a new boot, wherever the restart lands: a Mac whose
    firmware default is a NetBoot Recovery may start the internal disk by itself (laptop, 2026-12-07) or the
    Recovery. In the Recovery (its shell RECOVERY answers and the image's loop state is not there) the internal
    disk's OpenCore is blessed for the next boot only and the Recovery restarts. Returns what happened."""
    before = remote.sh('sysctl -n kern.boottime', timeout=60).stdout.strip()
    remote.sh('(sleep 2; shutdown -r now) >/dev/null 2>&1 &', check=False)
    remote.sleep(60)
    image = '[ -f %s ] && [ "$(sysctl -n kern.boottime)" != %s ]' % (STATE_FILE, shlex.quote(before))
    facts, started, blessed = dict(path=[]), time.monotonic(), False
    while True:
        if remote.up(image):
            facts['path'].append('image')
            break
        if recovery is not None and not blessed and recovery.up('[ ! -f %s ]' % STATE_FILE):
            facts['path'].append('recovery')
            facts['boot_device'] = recovery.sh(ONE_TIME_BOOT, timeout=120).stdout.strip()[-300:]
            blessed = True
            remote.sleep(60)
            continue
        if time.monotonic() - started > limits['boot']:
            raise Refused('the image did not answer within %d s after the restart (%s)%s' % (
                limits['boot'], ' -> '.join(facts['path']) or 'no answer',
                '' if recovery is not None else ': if it is in the NetBoot Recovery, give --recovery-ssh'))
        remote.sleep(every)
    facts['seconds'] = round(time.monotonic() - started) + 60
    return facts


def live_region(remote, launcher, region_file, want, done):
    name = Path(region_file).name
    remote.copy(Path(region_file), '%s/%s' % (REMOTE, name))
    r = remote.sh('%s region --live --for %s %s' % (launcher, want, shlex.quote('%s/%s' % (REMOTE, name))))
    done('region', file=name, sha256=sha256(region_file), cache=want, said=r.stdout.strip()[-200:])


# Command ------------------------------------------------------------------------------------------------------------

def parser():
    p = argparse.ArgumentParser(prog='cacheloop.py', description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest='op', required=True)
    q = sub.add_parser('pack', help='host: the bundle for the target')
    q.add_argument('family', type=Path)
    q.add_argument('out', type=Path)
    q.add_argument('--source-inputs', type=Path, help='default: pipeline/cache-rebuild/BUILD-inputs.json')
    q.add_argument('--python', type=Path, help='the x86_64 CPython archive (row python_x86_64) for a Recovery without')
    q.add_argument('--previous', type=Path, help='the installed family folder: decide the runtime binding here')
    q = sub.add_parser('recode', help='host: a packed bundle with this checkout\'s code (the same family)')
    q.add_argument('bundle', type=Path)
    q.add_argument('out', type=Path)
    q = sub.add_parser('live', help='host: the live loop on a booted target over SSH')
    q.add_argument('bundle', type=Path)
    q.add_argument('--ssh', required=True, help="the target's root shell, e.g. 'ssh -i KEY root@ADDR'")
    q.add_argument('--steps', default=','.join(LIVE_STEPS), help='comma-separated, of ' + ','.join(LIVE_STEPS))
    q.add_argument('--region', type=Path, help='the region file for the region step')
    q.add_argument('--region-for', choices=('booted', 'applied'), default='booted')
    q.add_argument('--restart', choices=('auto', 'none'), default='auto',
                   help='auto: restart and continue wherever it lands (the image, or the NetBoot Recovery: one boot '
                        'into the internal OpenCore from there); none: leave the restart to someone else')
    q.add_argument('--recovery-ssh', help="the NetBoot Recovery's root shell (its own host key), for a restart that "
                                          "lands there")
    q.add_argument('--record', type=Path, help='the run record (JSON), updated after each step')
    for name in ('stage', 'apply', 'confirm', 'region'):
        q = sub.add_parser(name, help='target, as root on the booted Mac (the live loop): ' +
                           dict(stage='prepare the family as a cryptex beside the live one',
                                apply='put the staged cryptex in place for the next boot',
                                confirm='after that boot: keep it, or put the previous one back',
                                region='a guest-record region file for the booted (or applied) cache')[name])
        q.add_argument('--live', action='store_true', required=True, help='the booted install (required)')
        q.add_argument('--bundle', type=Path, required=name == 'stage',
                       help='the bundle (the launcher passes its own); apply and confirm check its family')
        if name == 'region':
            q.add_argument('file', type=Path, nargs='?')
            q.add_argument('--for', dest='want', choices=('booted', 'applied'), default='booted')
            q.add_argument('--revert', action='store_true', help='put back the region file the last install replaced')
        if name == 'stage':
            q.add_argument('--allow-provider-change', action='store_true')
            q.add_argument('--no-verify', action='store_true', help='skip hashing the bundle (it was just checked)')
        if name == 'apply':
            q.add_argument('--restart', action='store_true', help='restart once applied')
        if name == 'confirm':
            q.add_argument('--restart-on-revert', action='store_true', help='restart when the previous family is back')
    for name in ('install', 'revert', 'status'):
        q = sub.add_parser(name, help='target, as root from its Recovery')
        q.add_argument('--bundle', type=Path, required=name == 'install')
        q.add_argument('--disk', help='the internal disk (default: the one macOS volume group on an internal disk)')
        if name == 'status':
            q.add_argument('--live', action='store_true', help='the booted install (the live loop)')
        if name == 'install':
            q.add_argument('--allow-provider-change', action='store_true')
            q.add_argument('--dry-run', action='store_true')
            q.add_argument('--no-verify', action='store_true', help='skip hashing the bundle (it was just checked)')
    return p


def main(argv=None):
    a = parser().parse_args(argv)
    try:
        if a.op == 'pack':
            pack(a.family, a.out, a.source_inputs, a.python, a.previous)
            return 0
        if a.op == 'recode':
            recode(a.bundle, a.out)
            return 0
        if a.op == 'live':
            steps = [x for x in a.steps.split(',') if x]
            if 'region' in steps and a.region is None:
                steps.remove('region')
            live(a.bundle, a.ssh, steps, a.region, a.region_for, a.restart, a.recovery_ssh, a.record)
            return 0
        preflight()
        if a.op in ('stage', 'apply', 'confirm') or getattr(a, 'live', False):
            target = live_target()
            if a.op == 'stage':
                stage(target, a.bundle, load_bundle(a.bundle, verify=not a.no_verify), a.allow_provider_change)
            elif a.op == 'apply':
                apply(target, bundle=a.bundle)
                if a.restart:
                    subprocess.run(['/sbin/shutdown', '-r', 'now'], check=True)
            elif a.op == 'confirm':
                if confirm(target, bundle=a.bundle)['decision'] == 'reverted' and a.restart_on_revert:
                    subprocess.run(['/sbin/shutdown', '-r', 'now'], check=True)
            elif a.op == 'region':
                if not a.revert and a.file is None:
                    raise Refused('give the region file (or --revert)', code=2)
                region(target, a.file, a.want, revert=a.revert)
            else:
                status(target)
            return 0
        record = load_bundle(a.bundle, verify=not a.no_verify) if a.op == 'install' else None
        found = discover(a.disk)
        say('volume group %s: System %s, Data %s, Preboot %s' % (found['group'], found['system'], found['data'],
                                                                 found['preboot']))
        workspace = tempfile.mkdtemp(prefix='cache-loop-', dir=MOUNT_ROOT)        # mountpoints only
        try:
            with mounted(found, workspace) as target:
                if a.op == 'install':
                    install(target, a.bundle, record, a.allow_provider_change, a.dry_run)
                elif a.op == 'revert':
                    revert(target)
                else:
                    status(target)
        finally:
            tidy(workspace)
        return 0
    except Refused as error:
        print('cache-loop: stopped: %s' % error, file=sys.stderr)
        return error.code
    except SystemExit as error:                # fold.Refused
        if isinstance(error.code, str):
            print('cache-loop: stopped: %s' % error.code, file=sys.stderr)
            return 5
        raise


if __name__ == '__main__':
    sys.exit(main())
