#!/usr/bin/env python3.14
"""Build a builder build's shared-cache family on this Mac, as the builder VM's build phase would, and keep it in the
family store (golden-gate-shared-cache-install's src/family_store.py) so the guest uses it.

The producer, its inputs and its checks are the staged recipe's own (SHARE/hooks/NN-golden-gate-shared-cache-install):
build/cache (make.sh: cachebuild.py, config.json = the spec, inputs.json = the source inventory, the row pins) and
inputs/ROW (the pinned builder archive and Swift catalog, checked against the pins). cachebuild.build extracts the
pinned archive and runs it, so the family's build.json (git_commit none, the archive's revision) and every field the
fold recipe copies into the image's golden-gate-shared-cache.json are the ones a builder build writes. The family is
used only when it is the spec's: rebuild.py's source audit on these views first, cachebuild.verify_family after, and
family_store.seed (UUID, every pinned hash, the producer's records, no git commit). The guest checks it again.

Views (what the target's build phase reads, before the fold):
- system: a copy of a base image's System (an earlier build of this assembly: its post-fold System holds every file
  the inventory pins except what that build retired or what changed since), completed row by row from the build's
  own sources (CANDIDATES: its staged overlay files, the Golden Gate filesystem, the hardware payload), each file
  taken only when its sha256 is the inventory's; a row no source has stops the host build (the guest then builds);
- data: the base image's Data, read-only;
- os, app: the pre-fold OS and App cryptex images of the cryptex cache entry staged for this build, read-only.

    cache_host.py views INVENTORY SYSTEM_VIEW OS_ROOT RECORD CANDIDATE...   complete a system view (check only)
    cache_host.py compare FAMILY CONFIG RECORD    a family against the spec (CONFIG: a build/cache folder) and a
                                                  builder build's fold record (RECORD: the image's
                                                  System/Library/CoreServices/golden-gate-shared-cache.json, or the
                                                  guest's golden.log, whose "golden-gate-shared-cache: {...}" line it
                                                  is): every field the fold copies from the family
"""
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import stat
import sys
import tempfile
import time


def sha256(path):
    with open(path, 'rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def copy_tree(source, target):
    """Copy a read-only mounted volume to a plain folder: regular files (contents, permission bits), folders and
    symlinks; no flags, ACLs or extended attributes (the producer reads bytes). Returns (copies, skipped)."""
    skipped, copies = [], 0
    source, target = str(source), str(target)
    for folder, dirs, files in os.walk(source, onerror=lambda e: skipped.append(['walk', getattr(e, 'filename', '?'), str(e)])):
        rel = os.path.relpath(folder, source)
        out = os.path.normpath(os.path.join(target, rel))
        os.makedirs(out, exist_ok=True)
        for name in dirs + files:
            src, dst = os.path.join(folder, name), os.path.join(out, name)
            try:
                st = os.lstat(src)
                if stat.S_ISLNK(st.st_mode):
                    if not os.path.lexists(dst):
                        os.symlink(os.readlink(src), dst)
                elif stat.S_ISREG(st.st_mode):
                    shutil.copyfile(src, dst)
                    os.chmod(dst, stat.S_IMODE(st.st_mode) | 0o600)
                    copies += 1
            except OSError as error:
                skipped.append(['copy', os.path.normpath(os.path.join(rel, name)), str(error)])
    return copies, skipped


def complete_view(inventory, system, os_root, candidates, identity=None):
    """Make every 'system' row of INVENTORY hold its pinned bytes in the writable SYSTEM view, from the first of
    CANDIDATES (roots laid out as the System volume) whose file at that path has the row's sha256; 'os' rows must
    already match in the read-only OS_ROOT. A row with a code identity also matches a file IDENTITY(bytes) gives it
    (rebuild.py's audit allows the same). Returns dict(placed, missing, matched)."""
    roots = {'system': Path(system), 'os': Path(os_root)}
    placed, missing, matched = [], [], 0
    for row in inventory['files']:
        view, logical = row['view'], row['path']
        rel = logical.lstrip('/')
        if view not in roots or not logical.startswith('/') or '..' in Path(rel).parts:
            raise ValueError('invalid inventory row: %s:%s' % (view, logical))
        have = roots[view]/rel
        if have.is_file() and not have.is_symlink() and (sha256(have) == row['sha256'] or (
                identity and row.get('code_identity') and identity(have.read_bytes()) == row['code_identity'])):
            matched += 1
            continue
        source = None
        if view == 'system':
            for root in candidates:
                path = Path(root)/rel
                if path.is_file() and sha256(path) == row['sha256']:
                    source = path
                    break
        if source is None:
            missing.append('%s:%s' % (view, logical))
            continue
        if os.path.lexists(have):
            if have.is_dir() and not have.is_symlink():
                shutil.rmtree(have)
            else:
                have.unlink()
        have.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, have)
        os.chmod(have, stat.S_IMODE(source.stat().st_mode) | 0o600)
        placed.append(dict(path=logical, sha256=row['sha256'], source=str(source)))
    return dict(placed=placed, missing=missing, matched=matched)


class Console:
    def __init__(self, say):
        self.say = say

    def item(self, text):
        self.say('host shared cache: ' + text)


def build_family(hook, views, workspace, store, say=print):
    """Build the family from VIEWS (system, os, app, data) with the staged recipe HOOK's producer and pins, in the new
    folder WORKSPACE, and keep it in STORE. Returns the family key."""
    hook, workspace = Path(hook), Path(workspace)
    rebuild = runpy.run_path(str(hook/'rebuild.py'))          # imports cachebuild etc. from HOOK/build/cache
    cache, family_store = rebuild['cache'], rebuild['family_store']
    config = hook/'build/cache'
    spec = cache.configuration({'cache_rebuild': json.loads((config/'config.json').read_text())})
    inventory = json.loads((config/'inputs.json').read_text())
    if inventory.get('format') != 1 or inventory.get('build') != spec['build']:
        raise ValueError('cache source inventory belongs to another build')
    digests = family_store.asset_digests(config, spec)
    assets = {}
    for role, row in spec['rows'].items():
        path = hook/'inputs'/row
        if path.is_symlink() or not path.is_file() or cache.sha256(path) != digests[role]:
            raise ValueError('cache rebuild asset hash differs: ' + role)
        assets[role] = path
    console = Console(say)
    console.item('checking the views against the source inventory')
    rebuild['audit_sources'](inventory, views['system'], views['os'])
    workspace.mkdir(mode=0o700)
    scratch = workspace/'scratch'
    scratch.mkdir(mode=0o700)
    previous = os.environ.get('TMPDIR')
    os.environ['TMPDIR'] = str(scratch)
    try:
        family = cache.build(spec, assets['builder'], assets['catalog'], Path(views['system']), Path(views['os']),
                             Path(views['app']), Path(views['data']), workspace, console,
                             guest_catalogs=[assets[role] for role in cache.guest_roles(spec)])
    finally:
        if previous is None:
            os.environ.pop('TMPDIR', None)
        else:
            os.environ['TMPDIR'] = previous
    cache.verify_family(family, spec)
    return family_store.seed(family, store, config)


PENDING = 'HOST-PENDING'   # in SHARE/cache-family/in/: the guest waits while it is there (family_store.py)


class Skip(Exception):
    """The host cannot build this family (no base image, no cryptex entry, a source the views lack): the guest builds."""


def mounted_roots(plist):
    """Mount points of an hdiutil attach -plist result."""
    import plistlib
    return [Path(e['mount-point']) for e in plistlib.loads(plist)['system-entities'] if e.get('mount-point')]


class Attached:
    """Images attached read-only (no owners, not browsed, random mount points under FOLDER) by COMMAND, detached in
    reverse order by close()."""

    def __init__(self, command, folder):
        self.command, self.folder, self.roots = command, Path(folder), []

    def attach(self, image, raw=False):
        self.folder.mkdir(parents=True, exist_ok=True)
        out = self.command(['hdiutil', 'attach', '-readonly', '-nobrowse', '-owners', 'off', '-plist',
                            *(['-imagekey', 'diskimage-class=CRawDiskImage'] if raw else []),
                            '-mountrandom', str(self.folder), str(image)], capture_output=True).stdout
        roots = mounted_roots(out)
        self.roots += roots
        return roots

    def close(self):
        problems = []
        for root in reversed(self.roots):
            try:
                self.command(['hdiutil', 'detach', str(root)], capture_output=True)
            except Exception as error:      # keep detaching the others; never remove a mounted folder
                problems.append('%s: %s' % (root, error))
        self.roots = []
        return problems


def base_image(base, work, command):
    """A read-only source for the base views: an APFS clone (free) of BASE, a raw image file or an image repository's
    working image (work/disk.img), in WORK; the original is never attached or written."""
    base = Path(base)
    image = base/'work/disk.img' if base.is_dir() else base
    if not image.is_file():
        raise Skip('no base image at %s' % base)
    clone = Path(work)/'base.img'
    command(['cp', '-c', str(image), str(clone)])
    return clone


def cryptex_views(share):
    """(os.dmg, app.dmg) of the cryptex cache entry golden-run staged (SHARE/cryptex-cache/in/KEY), the newest when
    several: the OS and App images the guest installs before the cache is built."""
    entries = sorted((Path(share)/'cryptex-cache/in').glob('*/entry.json'), key=lambda p: p.stat().st_mtime)
    if not entries:
        raise Skip('no cryptex cache entry staged: the pre-fold OS image exists only after the guest builds it')
    entry = json.loads(entries[-1].read_text())
    folder = entries[-1].parent
    if entry.get('app_from_payload'):
        payload = next(Path(share).glob('hooks/*-golden-gate-userspace/inputs/golden_gate_userspace'))
        return folder/'os.dmg', payload/'app.dmg'
    return folder/'os.dmg', folder/'app.dmg'


def job(hook, share, store, base, work, command, golden_system=None, say=print):
    """Build the family for the staged recipe HOOK on this Mac from BASE and the build's own sources (SHARE) and keep
    it in STORE; WORK is a new folder for the views and the build. Returns dict(key, seconds, view). Raises Skip when
    the host cannot (the guest then builds as before)."""
    started = time.monotonic()
    work = Path(work)
    work.mkdir(parents=True)
    attached = Attached(command, work/'mnt')
    try:
        os_dmg, app_dmg = cryptex_views(share)
        clone = base_image(base, work, command)
        roots = attached.attach(clone, raw=True)
        system = next((r for r in roots if (r/'System/Library/CoreServices/SystemVersion.plist').is_file()
                       and not (r/'private/var').is_dir()), None)
        data = next((r for r in roots if (r/'private/var').is_dir() and r != system), None)
        if system is None or data is None:
            raise Skip('the base image has no System and Data volumes')
        os_root, = attached.attach(os_dmg)
        app_root, = attached.attach(app_dmg)
        candidates = [Path(share)/'overlay-files']
        if golden_system and Path(golden_system).is_file():
            candidates += attached.attach(golden_system)
        candidates += sorted((Path(share)/'assembly-inputs/hardware/payload').glob('*'))
        view = work/'views/system'
        say('host shared cache: copying the base System view')
        copies, skipped = copy_tree(system, view)
        config = Path(hook)/'build/cache'
        rebuild = runpy.run_path(str(Path(hook)/'rebuild.py'))
        inventory = json.loads((config/'inputs.json').read_text())
        result = complete_view(inventory, view, os_root, candidates, rebuild['signing'].code_identity)
        record = dict(base=str(base), copies=copies, skipped=skipped, **result)
        (work/'view.json').write_text(json.dumps(record, indent=1) + '\n')
        if result['missing']:
            raise Skip('%d inventory files are in no source (%s)' % (len(result['missing']), ', '.join(result['missing'][:3])))
        key = build_family(hook, dict(system=view, os=os_root, app=app_root, data=data), work/'build', store, say)
        return dict(key=key, seconds=round(time.monotonic() - started, 1),
                    view=dict(copies=copies, skipped=len(skipped), matched=result['matched'], placed=len(result['placed'])))
    finally:
        problems = attached.close()
        if problems:
            say('host shared cache: could not detach: ' + '; '.join(problems))


def fold_fields(family):
    """What golden-gate-shared-cache's fold.install copies from a family into the image's record: the generator's
    revision, commit and dirty flag (build.json), the installed cache file names, and (from provider-provenance.json)
    each retired root's sha256."""
    family = Path(family)
    build = json.loads((family/'build.json').read_text())
    provenance = json.loads((family/'provider-provenance.json').read_text())
    return dict(generator_revision=build.get('revision'), generator_commit=build.get('git_commit'),
                generator_dirty=build.get('git_dirty'),
                installed=sorted(p.name for p in family.iterdir() if p.name.startswith('dyld_shared_cache_x86_64')),
                providers={e['install_path'].lstrip('/'): e['sha256'] for e in provenance['provider_sources'].values()})


def fold_record(path):
    """A fold record: the JSON file, or the last "golden-gate-shared-cache: {...}" line of a guest log."""
    text = Path(path).read_text()
    if text.lstrip().startswith('{'):
        return json.loads(text)
    lines = [l for l in text.splitlines() if l.startswith('golden-gate-shared-cache: {')]
    if not lines:
        raise ValueError('%s holds no fold record' % path)
    return json.loads(lines[-1].split(': ', 1)[1])


def compare(family, config, record_path):
    """[(field, family value, record value, equal)] for the fold's fields the record has, after the spec check."""
    import uuid
    config = Path(config)
    family = Path(family)
    spec = json.loads((config/'config.json').read_text())
    files = {p.name: dict(sha256=sha256(p), size=p.stat().st_size) for p in family.iterdir() if p.is_file()}
    for name, want in (spec.get('files') or {}).items():
        if name not in files or files[name]['sha256'] != want:
            raise ValueError('family file %s does not match spec' % name)
    if spec.get('cache_uuid'):
        main = family/'dyld_shared_cache_x86_64'
        if main.is_file():
            got_uuid = str(uuid.UUID(bytes=main.read_bytes()[88:104]))
            if got_uuid.lower() != spec['cache_uuid'].lower():
                raise ValueError('cache UUID %s != %s' % (got_uuid, spec['cache_uuid']))
    ours, theirs = fold_fields(family), fold_record(record_path)
    if 'installed' in theirs:
        theirs = dict(theirs, installed=sorted(theirs['installed']))
    return [(k, ours[k], theirs[k], ours[k] == theirs[k]) for k in ours if k in theirs]


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) >= 4 and argv[0] == 'views':
        inventory = json.loads(Path(argv[1]).read_text())
        result = complete_view(inventory, argv[2], argv[3], argv[5:])   # by sha256 only
        Path(argv[4]).write_text(json.dumps(result, indent=1) + '\n')
        print('matched %d placed %d missing %d' % (result['matched'], len(result['placed']), len(result['missing'])))
        return 1 if result['missing'] else 0
    if len(argv) == 4 and argv[0] == 'compare':
        rows = compare(*argv[1:])
        for field, ours, theirs, equal in rows:
            print('%-20s %s' % (field, 'equal' if equal else 'DIFFERS: family %r, record %r' % (ours, theirs)))
        print('spec: UUID and every pinned hash equal')
        return 0 if all(r[3] for r in rows) else 1
    sys.exit(__doc__)


if __name__ == '__main__':
    sys.exit(main())
