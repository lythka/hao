"""Build and verify a release's shared cache from the installed Mac's own files."""
from contextlib import contextmanager
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import plistlib
import re
import runpy
import signal
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import uuid

from console import Stopped
import safety

REPO = Path(__file__).resolve().parents[3]
BASE = 'dyld_shared_cache_x86_64'
VERSION = 'System/Library/CoreServices/SystemVersion.plist'


def sha256(path):
    with Path(path).open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def identity(path):
    try:
        with Path(path).open('rb') as stream:
            header = stream.read(104)
    except OSError as exc:
        raise Stopped('cannot read the dyld cache: ' + str(path), cause=str(exc), code=4) from exc
    if len(header) != 104 or not header.startswith(b'dyld_v1'):
        raise Stopped('not a dyld cache: ' + str(path), code=4)
    return str(uuid.UUID(bytes=header[88:104]))


def configuration(release):
    spec = release.get('cache_rebuild') if isinstance(release, dict) else None
    if not isinstance(spec, dict) or spec.get('format') != 1:
        raise Stopped('this release has no user cache rebuild', code=5)
    required = ('build', 'source_cache_uuid', 'cache_uuid', 'files', 'rows', 'features', 'space_bytes')
    if any(k not in spec for k in required):
        raise Stopped('incomplete cache rebuild release record', code=4)
    if not isinstance(spec['build'], str) or not re.fullmatch('[A-Za-z0-9]+', spec['build']):
        raise Stopped('invalid System build in release', code=4)
    for key in ('source_cache_uuid', 'cache_uuid'):
        try:
            uuid.UUID(spec[key])
        except (ValueError, TypeError, AttributeError):
            raise Stopped('invalid cache UUID in release', code=4) from None
    if not isinstance(spec['files'], dict) or BASE not in spec['files']:
        raise Stopped('missing cache family hashes in release', code=4)
    for name, digest in spec['files'].items():
        if not isinstance(name, str) or not isinstance(digest, str) or not re.fullmatch(r'dyld_shared_cache_x86_64(?:\.[A-Za-z0-9_-]+)*', name) or not re.fullmatch('[0-9a-f]{64}', digest):
            raise Stopped('invalid cache family hash entry', code=4)
    # builder and catalog, plus optional guest_NAME rows: guest metadata catalogs the producer puts in the family's
    # guest region (--swift-guest-catalog), one per app
    rows = spec['rows']
    if not isinstance(rows, dict) or not {'builder', 'catalog'} <= set(rows) \
            or any(not (k in ('builder', 'catalog') or re.fullmatch('guest_[a-z0-9_]+', k)) for k in rows) \
            or not all(isinstance(v, str) for v in rows.values()):
        raise Stopped('invalid cache rebuild asset rows', code=4)
    if len(set(rows.values())) != len(rows):
        raise Stopped('cache builder, catalog and guest catalogs must use separate rows', code=4)
    if type(spec['space_bytes']) is not int or spec['space_bytes'] < 38_000_000_000:
        raise Stopped('invalid cache rebuild space budget', code=4)
    if not isinstance(spec['features'], str) or not re.fullmatch('[A-Za-z0-9_-]+', spec['features']):
        raise Stopped('invalid cache feature name', code=4)
    return spec


def preflight(spec, system, os_root, work_parent, *, machine=None, euid=None, free=None, offline=False):
    machine = platform.machine() if machine is None else machine
    euid = os.geteuid() if euid is None else euid
    architectures = ('x86_64', 'arm64') if offline else ('x86_64',)
    if machine not in architectures or euid != 0:
        raise Stopped('cache build runs as root on the installed Intel Mac', code=5)
    try:
        build = plistlib.loads((system / VERSION).read_bytes())['ProductBuildVersion']
    except (OSError, ValueError, KeyError):
        raise Stopped('cannot read the installed System build', code=5) from None
    if build != spec['build']:
        raise Stopped('this cache rebuild needs macOS build ' + spec['build'] + ', found ' + build, code=5)
    if identity(os_root / 'System/Library/dyld' / BASE) != str(uuid.UUID(spec['source_cache_uuid'])):
        raise Stopped('the installed source cache UUID differs from this release', code=4)
    parent = work_parent
    while not parent.exists():
        parent = parent.parent
    available = shutil.disk_usage(parent).free if free is None else free
    if available < spec['space_bytes']:
        raise Stopped('not enough space to rebuild the cache', cause='%d GB free; %d GB required' %
                      (available // 10**9, spec['space_bytes'] // 10**9), code=3)


def builder_entry(source):
    """The cache builder's command in an extracted bundle: src/cache/shared-cache/make, or tools/shared-cache/make in a
    bundle made before the source tree moved (the row's builder is the one the release pins)."""
    for rel in ('cryptex/rebuild/make', 'src/cache/shared-cache/make', 'tools/shared-cache/make'):
        if (Path(source) / rel).is_file():
            return Path(source) / rel
    raise Stopped('the cache builder archive holds no shared-cache/make', code=4)


def extract(archive, destination):
    """Only regular files/directories from our pinned producer archive; no links or devices."""
    destination.mkdir(mode=0o700)
    with tarfile.open(archive, 'r:gz') as tar:
        members = tar.getmembers()
        names = set()
        for m in members:
            parts = Path(m.name).parts
            if (not parts or m.name.startswith('/') or '..' in parts or m.name in names
                    or not (m.isfile() or m.isdir())):
                raise Stopped('unsafe cache builder archive entry', code=4)
            names.add(m.name)
        tar.extractall(destination, members=members, filter='data')


def verify_family(family, spec):
    found = {p.name for p in family.glob(BASE + '*')}
    if found != set(spec['files']):
        raise Stopped('rebuilt cache file list differs from the release', code=4)
    if identity(family / BASE) != str(uuid.UUID(spec['cache_uuid'])):
        raise Stopped('rebuilt cache UUID differs from the release', code=4)
    for name, expected in sorted(spec['files'].items()):
        path = family / name
        if path.is_symlink() or not path.is_file() or sha256(path) != expected:
            raise Stopped('rebuilt cache SHA256 differs: ' + name, code=4)
    return {name: digest for name, digest in sorted(spec['files'].items())}


@contextmanager
def awake():
    process = subprocess.Popen(['/usr/bin/caffeinate', '-dims', '-w', str(os.getpid())],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        yield
    finally:
        process.terminate()
        process.wait()


# Exact messages from the validated producer. These are activity boundaries,
# not a count of libraries or a prediction of the time left.
CACHE_ACTIVITIES = {
    'Building system libraries': 'Preparing system libraries',
    'Read cache and selected providers': 'Reading system libraries',
    'emit': 'Laying out system libraries',
    'tables': 'Connecting system libraries',
    'bootstrap': 'Preparing library startup information',
    'package': 'Preparing library metadata',
    'assemble': 'Assembling system libraries',
    'Rebuild Swift conformance lookups': 'Preparing Swift libraries',
    'Build host loader serializer': 'Preparing app launch information',
    'program-finalize': 'Finishing app launch information',
    'Finish without prebuilt loaders': 'Finishing system libraries',
    'no-loaders': 'Finishing system libraries',
    'Checking the finished system libraries': 'Checking system libraries',
}


def cache_activity(line):
    line = line.strip()
    if line.startswith('Still rebuilding: '):
        line = line[len('Still rebuilding: '):]
    if line.startswith('Rebuilding the shared cache; details: '):
        return 'Preparing system libraries'
    if line == 'Checking the cache UUID and every file against the release':
        return 'Checking system libraries'
    return CACHE_ACTIVITIES.get(line)


def run_logged(command, *, env, stdout, stderr, console):
    import queue
    import threading
    own_session = not os.environ.get('HAO_EVENTS')
    process = subprocess.Popen(command, env=dict(env, HAO_EVENTS='1'), stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, start_new_session=own_session)
    pending = queue.Queue()
    def read():
        for raw in iter(process.stdout.readline, b''):
            pending.put(raw)
        pending.put(None)
    threading.Thread(target=read, daemon=True).start()
    task = console.task('Building system libraries') if hasattr(console, 'task') else None
    code = 1
    try:
        while True:
            try:
                raw = pending.get(timeout=1)
            except queue.Empty:
                if task:
                    task.update()
                continue
            if raw is None:
                break
            text = raw.decode(errors='replace')
            stdout.write(text)
            stdout.flush()
            if hasattr(console, 'event'):
                console.event('backend.output', text=text.rstrip())
            activity = cache_activity(text)
            if activity:
                ev = dict(ev='activity', text=activity)
                if os.environ.get('HAO_EVENTS'):
                    print('@hao ' + json.dumps(ev), flush=True)
                if task:
                    task.total = None
                    task.update(text=activity, tail='')
                if hasattr(console, 'event'):
                    console.event('cache.activity', text=activity)
            if not text.startswith('@hao '):
                continue
            try:
                ev = json.loads(text[5:])
            except ValueError:
                continue
            if os.environ.get('HAO_EVENTS'):
                print(text, end='', flush=True)
            if task and ev.get('ev') == 'activity':
                task.total = None
                task.update(text=safety.text(ev.get('text', 'Building system libraries')), tail='')
            elif task and ev.get('ev') == 'progress':
                task.unit = ev.get('unit')
                task.update(done=ev.get('done'), total=ev.get('total'))
                console.event('cache.progress', **{k: v for k, v in ev.items() if k != 'ev'})
        code = process.wait()
        return subprocess.CompletedProcess(command, code)
    except BaseException:
        if own_session:
            os.killpg(process.pid, signal.SIGINT)
        else:
            process.send_signal(signal.SIGINT)
        try:
            process.wait(timeout=15)
        except subprocess.TimeoutExpired:
            if own_session:
                os.killpg(process.pid, signal.SIGKILL)
            else:
                process.kill()
            process.wait()
        raise
    finally:
        process.stdout.close()
        if task:
            task.total = None
            task.end(code == 0)


def guest_roles(spec):
    """The spec's guest catalog roles, in a fixed order (the family depends on the order)."""
    return sorted(k for k in spec['rows'] if k.startswith('guest_'))


def catalog_source(path):
    """The source cache UUID a binary Swift catalog's header names (the builder reads only that form:
    src/cache/shared-cache/CATALOG-FORMAT.md; the producer checks its body hash). Stopped for anything else."""
    with Path(path).open('rb') as stream:
        head = stream.read(88)
    if len(head) < 88 or head[:8] != b'HAOSWCAT':
        raise Stopped('the Swift catalog is not the binary catalog this builder reads', code=4)
    if int.from_bytes(head[8:12], 'little') != 1:
        raise Stopped('the Swift catalog has a version this builder does not read', code=4)
    return str(uuid.UUID(bytes=head[40:56]))

def build(spec, builder, catalog, system, os_root, app, data, workspace, console,
          *, program_files=None, run=None, guest_catalogs=(), development=False):
    """Explicit views for the host proof; the user command supplies only the live Mac's roots."""
    source = workspace / 'producer'
    extract(builder, source)
    # A development builder (DEVELOPMENT.json: its own runtime object, maybe class records) builds only when asked
    # for one (host_build development=True), and an ordinary builder never builds a development family.
    if (source / 'DEVELOPMENT.json').is_file() != bool(development):
        raise Stopped('a development builder builds only a development family, and only it does', code=4)
    catalog_path = workspace / 'catalog.bin'
    shutil.copyfile(catalog, catalog_path)
    if catalog_source(catalog_path) != str(uuid.UUID(spec['source_cache_uuid'])):
        raise Stopped('Swift catalog belongs to another source cache', code=4)
    family = workspace / 'family'
    command = [sys.executable, '-I', '-B', str(builder_entry(source)),
               '--system', str(system), '--os', str(os_root), '--app', str(app), '--data', str(data),
               '--features', spec['features'], '--swift-catalog', str(catalog_path),
               '--work', str(workspace / 'build'), '--output', str(family)]
    if program_files is not None:
        command += ['--program-files', str(program_files)]
    if development:
        command += ['--development-class-records']
    for guest in guest_catalogs:
        command += ['--swift-guest-catalog', str(guest)]
    # A user environment cannot select alternate compiler tools or bypass pinned helpers.
    env = {k: v for k, v in os.environ.items() if not k.startswith(('SHARED_CACHE_', 'CACHE_TOOLCHAIN'))}
    env['DEVELOPER_DIR'] = str(workspace / 'no-developer-tools')
    env['PATH'] = '/usr/bin:/bin:/usr/sbin:/sbin'
    started = time.monotonic()
    console.item('Building system libraries')
    with (workspace / 'build.log').open('w') as log:
        if run is None:
            result = run_logged(command, env=env, stdout=log, stderr=subprocess.STDOUT, console=console)
        else:
            result = run(command, env=env, stdout=log, stderr=subprocess.STDOUT)
    if result.returncode:
        raise Stopped('shared-cache rebuild failed', cause='see ' + str(workspace / 'build.log'), code=1)
    console.item('Checking the finished system libraries')
    hashes = verify_family(family, spec)
    record = dict(state='verified', build=spec['build'], cache_uuid=spec['cache_uuid'], files=hashes,
                  seconds=round(time.monotonic() - started, 3), installed=False)
    (workspace / 'result.json').write_text(json.dumps(record, indent=2) + '\n')
    return family


def command(args, console, release_path):
    release = json.loads(Path(release_path).read_text())
    spec = configuration(release)
    system = Path('/')
    os_root = Path('/System/Volumes/Preboot/Cryptexes/OS')
    app = Path('/System/Volumes/Preboot/Cryptexes/App')
    data = Path('/System/Volumes/Data')
    work_parent = Path(args.work)
    preflight(spec, system, os_root, work_parent)
    acquire = runpy.run_path(str(REPO / 'tools/acquire/acquire'))
    rows = [r for r in acquire['load'](release_path, assets_from=args.assets_from)
            if r.get('row') in spec['rows'].values()]
    if len(rows) != len(spec['rows']) or {r['row'] for r in rows} != set(spec['rows'].values()):
        raise Stopped('release is missing cache rebuild assets', code=4)
    console.item('Preparing system libraries for macOS ' + spec['build'])
    console.item('%d MB of rebuild inputs; at least %d GB free' %
                 (sum(r['size'] for r in rows) // 10**6, spec['space_bytes'] // 10**9))
    if args.dry_run:
        console.item('Dry run: download pinned inputs, read this System, rebuild, verify every cache file')
        return 0
    unsafe = safety.others_can_change(work_parent, env={}, euid=0)
    if unsafe:
        raise Stopped('cache workspace must be owned by root and not writable by others: ' + str(unsafe), code=5)
    work_parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    workspace = Path(tempfile.mkdtemp(prefix='rebuild-', dir=work_parent))
    console.event('cache.workspace', path=str(workspace))
    with awake():
        try:
            acquire['fetch'](rows, workspace / 'downloads')
            inputs = {r['row']: acquire['final_path'](workspace / 'downloads', r) for r in rows}
            family = build(spec, inputs[spec['rows']['builder']], inputs[spec['rows']['catalog']],
                           system, os_root, app, data, workspace, console,
                           guest_catalogs=[inputs[spec['rows'][role]] for role in guest_roles(spec)])
        except (OSError, ValueError, acquire['AcquireError']) as exc:
            raise Stopped('cache rebuild stopped safely', cause=str(exc), code=1) from exc
        finally:
            if not (workspace / 'result.json').exists():
                # This attempt owns this fresh directory; keep its top-level log, not partial caches.
                for log in (workspace / 'build').rglob('*.log'):
                    target = workspace / 'failure-logs' / log.relative_to(workspace / 'build')
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(log, target)
                for name in ('build', 'family'):
                    if (workspace / name).is_dir():
                        shutil.rmtree(workspace / name)

    console.item('Verified cache: ' + str(family))
    console.item('The running system has not been changed.')
    return 0
