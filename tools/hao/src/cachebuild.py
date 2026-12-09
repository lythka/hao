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
    for rel in ('src/cache/shared-cache/make', 'tools/shared-cache/make'):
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


def run_logged(command, *, env, stdout, stderr, console):
    process = subprocess.Popen(command, env=env, stdout=stdout, stderr=stderr, start_new_session=True)
    try:
        while True:
            try:
                code = process.wait(timeout=30)
                return subprocess.CompletedProcess(command, code)
            except subprocess.TimeoutExpired:
                with Path(stdout.name).open('rb') as log:
                    log.seek(max(0, log.seek(0, 2) - 2048))
                    lines = log.read().decode(errors='replace').splitlines()
                console.item('Still rebuilding' + (': ' + safety.text(lines[-1]) if lines else ''))
    except BaseException:
        os.killpg(process.pid, signal.SIGINT)
        try:
            process.wait(timeout=15)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()
        raise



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

def guest_roles(spec):
    """The spec's guest catalog roles, in a fixed order (the family depends on the order)."""
    return sorted(k for k in spec['rows'] if k.startswith('guest_'))


def build(spec, builder, catalog, system, os_root, app, data, workspace, console,
          *, program_files=None, run=None, guest_catalogs=(), verify=True, development=False):
    """Explicit views for the host proof; the user command supplies only the live Mac's roots. VERIFY False (a
    candidate family, whose hashes no spec pins yet): the family is checked by candidate_spec instead."""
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
    console.item('Rebuilding the shared cache; details: ' + str(workspace / 'build.log'))
    with (workspace / 'build.log').open('w') as log:
        if run is None:
            result = run_logged(command, env=env, stdout=log, stderr=subprocess.STDOUT, console=console)
        else:
            result = run(command, env=env, stdout=log, stderr=subprocess.STDOUT)
    if result.returncode:
        raise Stopped('shared-cache rebuild failed', cause='see ' + str(workspace / 'build.log'), code=1)
    if not verify:
        return family
    console.item('Checking the cache UUID and every file against the release')
    hashes = verify_family(family, spec)
    record = dict(state='verified', build=spec['build'], cache_uuid=spec['cache_uuid'], files=hashes,
                  seconds=round(time.monotonic() - started, 3), installed=False)
    (workspace / 'result.json').write_text(json.dumps(record, indent=2) + '\n')
    return family


# Developers: the family on a build Mac from views of the image's volumes, with this checkout's pinned rows ----------

SPEC = 'pipeline/cache-rebuild/{build}.json'
INVENTORY = 'pipeline/cache-rebuild/{build}-inputs.json'
ROWS = 'pipeline/inputs/common'


def checkout_rows(spec, repo=REPO):
    """{role: path} of the builder, catalog and guest catalog rows the spec names, each checked against its pin."""
    out = {}
    for role, name in sorted(spec['rows'].items()):
        lines = [l for l in (Path(repo) / ROWS / name).read_text().splitlines() if l.strip() and not l.startswith('#')]
        digest, rel = lines[0].split()[:2]
        path = Path(repo) / rel
        if not path.is_file() or path.is_symlink() or sha256(path) != digest:
            raise Stopped('row %s: %s is not its pinned %s' % (name, rel, digest[:12]), code=4)
        out[role] = path
    return out


def audit_views(inventory, system, os_root, repo=REPO):
    """Every file of the source inventory (BUILD-inputs.json) in the views SYSTEM and OS_ROOT with its sha256, or its
    code identity where the row gives one (a file the overlays sign on another Mac); returns the count."""
    signing = {}
    roots = dict(system=Path(system).resolve(), os=Path(os_root).resolve())
    problems = []
    for row in inventory['files']:
        if row['view'] not in roots or not row['path'].startswith('/') or '..' in Path(row['path']).parts:
            raise Stopped('invalid cache source inventory row: %s' % row['path'], code=4)
        path = roots[row['view']] / row['path'].lstrip('/')
        if not path.is_file():
            problems.append('missing ' + row['path'])
        elif path.stat().st_size != row['size'] or sha256(path) != row['sha256']:
            if row.get('code_identity') and not signing:
                # the edit engine's signing.py (code identity), by path: tools/hao/src has a signing module of its own
                signing.update(runpy.run_path(str(Path(repo) / 'src/host-tools/edit-engine/src/signing.py')))
            if not row.get('code_identity') or signing['code_identity'](path.read_bytes()) != row['code_identity']:
                problems.append('differs ' + row['path'])
    if problems:
        raise Stopped('the views differ from the source inventory (%d): %s' % (len(problems), '; '.join(problems[:5])),
                      code=4)
    return len(inventory['files'])


def candidate_spec(spec, family, *, worker=None):
    """SPEC with the UUID and file hashes of FAMILY (a family no spec pins yet), checked like a pinned one."""
    if worker is not None:
        # The opt-in host build runs in a checkout containing the producer.
        sys.path.insert(0, str(REPO / 'src/cache/shared-cache/src'))
        try:
            from dyld_rebuild.native_final import inventory
        finally:
            sys.path.pop(0)
        return configuration({'cache_rebuild': dict(spec, **inventory(worker, family))})
    files = {p.name: sha256(p) for p in sorted(Path(family).glob(BASE + '*'))}
    out = dict(spec, cache_uuid=identity(Path(family) / BASE), files=files)
    verify_family(Path(family), configuration({'cache_rebuild': out}))
    return out


def checkout_identity(repo=REPO):
    def git(*a):
        return subprocess.run(['git', '-C', str(repo), *a], capture_output=True, text=True).stdout.strip()
    return dict(commit=git('rev-parse', 'HEAD') or None, dirty=bool(git('status', '--porcelain', '--untracked-files=no')))


def host_build(views, workspace, console, *, build_name='26B131', repo=REPO, builder=None, catalog=None, new='stop',
               development=False, verify_worker=None):
    """The family of this checkout's spec on a build Mac (no builder VM): VIEWS (system, os, app, data: the image's
    volumes before the fold) audited against the source inventory, the pinned builder and catalog rows (or BUILDER
    and CATALOG, a candidate bundle not pinned yet), the guest catalog rows. A family the spec pins must come out
    byte for byte (verified); for another one NEW says what happens: 'stop', 'pin' (its UUID and hashes go into the
    spec) or 'keep' (a candidate). WORKSPACE/BUILD.json is the spec that pins the family made; WORKSPACE/result.json
    the run record, which is returned.
    DEVELOPMENT: a development family (never shippable; METADATA contract 4.3) from BUILDER, a development builder
    bundle, and CATALOG, both explicit: it may carry hao-added class records; it is kept as a candidate only (no spec
    is written for it, `pin` is refused, and keep() refuses to seed it)."""
    repo, workspace = Path(repo), Path(workspace)
    if development and (not builder or not catalog or new != 'keep'):
        raise Stopped('a development family takes an explicit development builder and catalog and is only kept', code=2)
    spec_path = repo / SPEC.format(build=build_name)
    spec = configuration({'cache_rebuild': json.loads(spec_path.read_text())})
    inventory = json.loads((repo / INVENTORY.format(build=build_name)).read_text())
    if inventory.get('format') != 1 or inventory.get('build') != spec['build']:
        raise Stopped('the cache source inventory belongs to another build', code=4)
    rows = checkout_rows(spec, repo)
    if builder or catalog:
        rows.update(builder=Path(builder or rows['builder']), catalog=Path(catalog or rows['catalog']))
    system, os_root, app, data = (Path(v) for v in views)
    if workspace.exists():
        raise Stopped('%s exists: give a new folder' % workspace, code=2)
    workspace.parent.mkdir(parents=True, exist_ok=True)
    workspace.mkdir(mode=0o700)
    started = time.monotonic()
    console.item('Checking the views against %s' % INVENTORY.format(build=build_name))
    audited = audit_views(inventory, system, os_root, repo)
    family = build(spec, rows['builder'], rows['catalog'], system, os_root, app, data, workspace, console,
                   guest_catalogs=[rows[r] for r in guest_roles(spec)], verify=False, development=development)
    shutil.rmtree(workspace / 'build', ignore_errors=True)
    (workspace / 'catalog.bin').unlink(missing_ok=True)
    made = candidate_spec(spec, family, worker=verify_worker)
    pinned = made['cache_uuid'] == str(uuid.UUID(spec['cache_uuid'])) and made['files'] == spec['files']
    state = 'verified' if pinned else 'new'
    # the spec that pins this family (the pinned one when it is that family), in the spec file's own format
    text = json.dumps(dict(json.loads(spec_path.read_text()), cache_uuid=made['cache_uuid'], files=made['files']),
                      indent=2) + '\n'
    if development:
        state = 'development'
    else:
        (workspace / (build_name + '.json')).write_text(text)
    if development:
        pass
    elif not pinned and new == 'pin':
        spec_path.write_text(text)
        state = 'pinned'
    elif not pinned and new == 'keep':
        state = 'candidate'
    record = dict(state=state, build=spec['build'], cache_uuid=made['cache_uuid'], files=made['files'],
                  spec=dict(path=str(spec_path.relative_to(repo)), cache_uuid=spec['cache_uuid']),
                  rows={role: dict(path=str(p), sha256=sha256(p)) for role, p in sorted(rows.items())},
                  inventory=dict(path=INVENTORY.format(build=build_name), sha256=sha256(repo / INVENTORY.format(build=build_name)),
                                 files=audited),
                  views=dict(system=str(system), os=str(os_root), app=str(app), data=str(data)),
                  checkout=checkout_identity(repo), seconds=round(time.monotonic() - started, 1),
                  family=str(family), installed=False, **({'development': True} if development else {}))
    (workspace / 'result.json').write_text(json.dumps(record, indent=2) + '\n')
    if state == 'new':
        raise Stopped('the family %s is not the one %s pins (%s); --pin writes it there' % (
            made['cache_uuid'], record['spec']['path'], spec['cache_uuid']), cause='record: ' + str(workspace /
                                                                                                'result.json'), code=4)
    return record


def config_folder(out, build='26B131', repo=REPO):
    """The build/cache configuration the family store keys on (golden-gate-shared-cache-install/make.sh's cache/
    folder, its spec, inventory and row pins), from this checkout."""
    out = Path(out)
    out.mkdir(parents=True)
    spec = json.loads((Path(repo) / SPEC.format(build=build)).read_text())
    shutil.copyfile(Path(repo) / SPEC.format(build=build), out / 'config.json')
    shutil.copyfile(Path(repo) / INVENTORY.format(build=build), out / 'inputs.json')
    for name in spec['rows'].values():
        shutil.copyfile(Path(repo) / ROWS / name, out / (name + '.pin'))
    return out


def host_command(args, console):
    """hao cache build --views SYSTEM OS APP DATA (developers, a checkout): host_build, then --seed (the family store
    golden-run and build-image use) and --pack (the cache-loop bundle for a live install)."""
    if not (REPO / '.git').exists():
        raise Stopped('--views builds from a checkout\'s pinned rows; a release has none', code=5)
    if not args.work or str(args.work).startswith('/private/var/db/hao'):
        raise Stopped('give --work: a new folder of yours for the build (the default is the installed Mac\'s)', code=2)
    work = Path(args.work)
    record = host_build(args.views, work, console, build_name=args.build, new='pin' if args.pin else 'stop',
                        verify_worker=getattr(args, 'verify_worker', None))
    console.item('Family %s: %s (%d files)' % (record['cache_uuid'].upper(), record['state'], len(record['files'])))
    keep(record, work, console, seed=args.seed, pack=args.pack, build_name=args.build)
    console.item('Record: ' + str(work / 'result.json'))
    return 0


def development_family(family):
    """FAMILY's build.json says a development builder made it (never shippable)."""
    record = Path(family) / 'build.json'
    return record.is_file() and 'development' in json.loads(record.read_text())


def keep(record, work, console, *, seed=None, pack=None, build_name='26B131', repo=REPO):
    """After host_build: SEED, the family store golden-run and build-image take a family from (it checks the family
    against the spec, so only a verified or pinned family goes in), and PACK, the cache-loop bundle (with the
    python_x86_64 row) a live install or `hao cache install` takes. Adds both to RECORD and WORK/result.json."""
    family = Path(record['family'])
    if seed and (record.get('development') or development_family(family)):
        raise Stopped('a development family is never kept in the family store', code=4)
    if seed:
        sys.path.insert(0, str(Path(repo) / 'patches/golden-gate-shared-cache-install/src'))
        import family_store
        with tempfile.TemporaryDirectory() as tmp:
            key = family_store.seed(family, Path(seed), config_folder(Path(tmp) / 'cache', build_name, repo))
        record['seeded'] = dict(store=str(seed), key=key)
        console.item('Kept in the family store %s as %s' % (seed, key))
    if pack:
        import cacheloop
        line = next(l for l in (Path(repo) / ROWS / 'python_x86_64').read_text().splitlines()
                    if l.strip() and not l.startswith('#'))
        digest, rel = line.split()[:2]
        if sha256(Path(repo) / rel) != digest:
            raise Stopped('row python_x86_64: %s is not its pinned %s' % (rel, digest[:12]), code=4)
        packed = cacheloop.pack(family, Path(pack), python=Path(repo) / rel)
        record['bundle'] = dict(path=str(pack), family_digest=packed['family_digest'], cache_uuid=packed['cache_uuid'])
    (Path(work) / 'result.json').write_text(json.dumps(record, indent=2) + '\n')
    return record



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
    console.item('Build ' + spec['build'] + '; expected cache ' + spec['cache_uuid'])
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
    console.item('Workspace: ' + str(workspace))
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
