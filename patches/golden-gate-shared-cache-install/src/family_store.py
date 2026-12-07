"""Keep a verified shared-cache family between builder builds (golden-run), so an unchanged cache is built once.

The build phase (rebuild.py prepare) reuses a family only through its own verification: a family stored here is
copied into the build's workspace and checked exactly as a family it built (the UUID and every hash the spec pins,
cachebuild.verify_family), after the target's files passed the source inventory audit. A stored family that does not
check out is discarded with a log line and the family is built. A family the build phase made and verified is offered
back (out/KEY/) for golden-run to check and keep in store/cache/shared-cache/KEY/.

KEY names everything that decides the family: the spec (pipeline/cache-rebuild/BUILD.json: UUIDs, pinned hashes,
features), the source inventory the target is audited against (BUILD-inputs.json), and the builder and Swift catalog
digests (their .pin rows). golden-run computes it on the host from the staged build/cache folder and clones the one
matching entry into SHARE/cache-family/in/KEY/; the guest computes it again from the same files.

Only a builder build sets a store (HAO_CACHE_FAMILY_STORE). A user's install sets none and builds, as before: the
family is Apple-derived and is never shipped.

    family_store.py key CONFIG                 print the key of a build/cache folder (make.sh's output)
    family_store.py seed FAMILY STORE CONFIG [--allow-checkout-record]
                                               check a family built elsewhere (the pinned producer, on the host) and
                                               keep it in STORE for the next builder build
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import time
import uuid

SCHEMA = 1
BASE = 'dyld_shared_cache_x86_64'
# The producer's records beside the cache files: the fold recipe reads them (rebuild.py prepare pins their hashes).
METADATA = ('build.json', 'provider-provenance.json', 'retired-roots.txt')
CHUNK = 1 << 22
PENDING = 'HOST-PENDING'   # in/: golden-run is building this family on the host (pipeline/cache_host.py)
WAIT_LIMIT = 3600          # seconds the build phase waits for it before building the family itself


class Refused(Exception):
    pass


def sha256(path):
    with open(path, 'rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def pinned_digest(pin):
    """The sha256 of a .pin file (a copy of the input row: comments, then SHA256 PATH)."""
    return next(line.split()[0] for line in Path(pin).read_text().splitlines()
                if line.strip() and not line.startswith('#'))


def asset_digests(config, spec):
    """{role: sha256} of the builder and catalog rows the spec names, from CONFIG's ROW.pin files."""
    return {role: pinned_digest(Path(config)/(row + '.pin')) for role, row in sorted(spec['rows'].items())}


def key_of(spec, inventory, digests):
    text = json.dumps(dict(schema=SCHEMA, spec=spec, inventory=inventory, assets=digests), sort_keys=True)
    return hashlib.sha256(text.encode()).hexdigest()[:24]


def config_key(config):
    """The key of a build/cache folder: its config.json (the spec), inputs.json (the inventory) and .pin files."""
    config = Path(config)
    spec = json.loads((config/'config.json').read_text())
    return key_of(spec, json.loads((config/'inputs.json').read_text()), asset_digests(config, spec))


def copy_hashed(source, target):
    """Copy SOURCE to the new file TARGET; dict(sha256, size) of the bytes copied."""
    h = hashlib.sha256()
    with open(source, 'rb') as src, open(target, 'xb') as dst:
        for block in iter(lambda: src.read(CHUNK), b''):
            h.update(block)
            dst.write(block)
        dst.flush()
        os.fsync(dst.fileno())
    return dict(sha256=h.hexdigest(), size=Path(target).stat().st_size)


def identity(path):
    with open(path, 'rb') as stream:
        header = stream.read(104)
    if len(header) != 104 or not header.startswith(b'dyld_v1'):
        raise Refused('not a dyld cache: ' + str(path))
    return str(uuid.UUID(bytes=header[88:104]))


def check_family(files, spec, family=None):
    """Refuse unless FILES ({name: {sha256, size}}) holds exactly the spec's cache files with their pinned hashes and
    the producer's records, and (FAMILY given) the main cache there has the spec's UUID."""
    cache = {name for name in files if name.startswith(BASE)}
    if cache != set(spec['files']):
        raise Refused('cache file list differs from the spec')
    wrong = sorted(name for name in cache if files[name]['sha256'] != spec['files'][name])
    if wrong:
        raise Refused('cache SHA256 differs from the spec: ' + ', '.join(wrong[:3]))
    missing = sorted(set(METADATA) - set(files))
    if missing:
        raise Refused('producer records missing: ' + ', '.join(missing))
    if family is not None and identity(Path(family)/BASE) != str(uuid.UUID(spec['cache_uuid'])):
        raise Refused('cache UUID differs from the spec')


def check_entry(folder, spec, key=None):
    """Hash every file of a stored entry (FOLDER/entry.json and its files) against its record and the spec; returns
    the entry. Refused on any difference, a missing or extra file, or a link."""
    folder = Path(folder)
    entry = json.loads((folder/'entry.json').read_text())
    if entry.get('schema') != SCHEMA or (key is not None and entry.get('key') != key):
        raise Refused('entry does not match the key')
    found = {p.name for p in folder.iterdir() if p.name != 'entry.json'}
    if found != set(entry['files']):
        raise Refused('entry files differ from its record')
    for name, want in sorted(entry['files'].items()):
        path = folder/name
        if path.is_symlink() or not path.is_file():
            raise Refused('not a regular file: ' + name)
        got = dict(sha256=sha256(path), size=path.stat().st_size)
        if got != want:
            raise Refused(f'{name} is {got}, the entry recorded {want}')
    check_family(entry['files'], spec, folder)
    if (folder/'build.json').is_file() and 'development' in json.loads((folder/'build.json').read_text()):
        raise Refused('a development family (never shippable) is not an install input')
    return entry


def family_names(family):
    """The regular files of a family folder (cache files and the producer's records); a link or folder is refused."""
    names = []
    for path in sorted(Path(family).iterdir()):
        if path.is_symlink() or not path.is_file():
            raise Refused('a family holds regular files only: ' + path.name)
        names.append(path.name)
    return names


def write_entry(folder, files, key, **details):
    entry = dict(schema=SCHEMA, key=key, files=files, **details)
    (Path(folder)/'entry.json').write_text(json.dumps(entry, indent=2, sort_keys=True) + '\n')
    return entry


class Store:
    """FOLDER (SHARE/cache-family): in/KEY/ the entry golden-run staged, out/KEY/ a family offered back, result.json."""

    def __init__(self, folder, key, say=print):
        self.folder, self.key, self.say = Path(folder), key, say

    def result(self, outcome, **details):
        record = dict(key=self.key, outcome=outcome, **details)
        (self.folder/'result.json').write_text(json.dumps(record, indent=2, sort_keys=True) + '\n')
        self.say('shared-cache family store: %s %s %s' % (outcome, self.key, json.dumps(details) if details else ''))
        return record

    def wait_for_host(self, poll=15, limit=WAIT_LIMIT, sleep=time.sleep, clock=time.monotonic):
        """While golden-run builds this family on the host (in/HOST-PENDING), wait for it: up to LIMIT seconds, then
        go on (the guest builds it)."""
        pending = self.folder/'in'/PENDING
        if not pending.exists():
            return None
        started = last = clock()
        self.say('shared-cache family store: the host is building this family; waiting')
        while pending.exists() and clock() - started < limit:
            sleep(poll)
            if clock() - last >= 300:
                last = clock()
                self.say('shared-cache family store: still waiting for the host (%d s)' % (clock() - started))
        waited = round(clock() - started, 1)
        if pending.exists():
            self.say('shared-cache family store: the host did not finish in %d s; building here' % limit)
        return waited

    def restore(self, family, verify):
        """Copy the staged entry for this key into FAMILY (a new folder) and VERIFY(FAMILY) it as a built family. True
        on success; False (FAMILY removed, the reason in result.json and the log) when there is none or it differs."""
        waited = self.wait_for_host()
        entry_dir = self.folder/'in'/self.key
        if not (entry_dir/'entry.json').is_file():
            self.result('miss', **({'host_wait_seconds': waited} if waited is not None else {}))
            return False
        started = time.monotonic()
        try:
            entry = json.loads((entry_dir/'entry.json').read_text())
            if entry.get('schema') != SCHEMA or entry.get('key') != self.key:
                raise Refused('entry does not match the key')
            if set(family_names(entry_dir)) != set(entry['files']) | {'entry.json'}:
                raise Refused('entry files differ from its record')
            family.mkdir(mode=0o700)
            for name, want in sorted(entry['files'].items()):
                got = copy_hashed(entry_dir/name, family/name)
                if got != want:
                    raise Refused(f'{name} is {got}, the entry recorded {want}')
            verify(family)
        except Exception as error:     # any difference: discard what was copied and build
            if family.exists():
                shutil.rmtree(family)
            self.result('corrupt', reason=str(error), action='building the family')
            return False
        self.result('hit', seconds=round(time.monotonic() - started, 1), origin=entry.get('origin'),
                    **({'host_wait_seconds': waited} if waited is not None else {}))
        return True

    def offer(self, family):
        """Copy a verified FAMILY into out/KEY/ with its record, for golden-run to check and keep. Failing to offer
        does not fail the build: the family is then simply built again next time."""
        started = time.monotonic()
        out = self.folder/'out'
        partial = out/('.partial-' + self.key)
        try:
            out.mkdir(mode=0o755, exist_ok=True)
            if partial.exists():
                shutil.rmtree(partial)
            partial.mkdir(mode=0o755)
            files = {name: copy_hashed(Path(family)/name, partial/name) for name in family_names(family)}
            write_entry(partial, files, self.key, origin='builder')
            os.rename(partial, out/self.key)
        except (OSError, Refused) as error:
            shutil.rmtree(partial, ignore_errors=True)
            self.result('not stored', reason=str(error))
            return False
        self.result('stored', seconds=round(time.monotonic() - started, 1))
        return True


def open_store(folder, spec, inventory, digests, say=print):
    """The Store for FOLDER (HAO_CACHE_FAMILY_STORE), or None when no builder staged one: then the family is built."""
    if not folder or not (Path(folder)/'in').is_dir():
        return None
    return Store(folder, key_of(spec, inventory, digests), say)


def seed(family, store, config, allow_checkout_record=False):
    """Check a family built outside the builder VM and keep it in STORE under CONFIG's key (golden-run then stages
    it). It must hold exactly the spec's files with their pinned hashes and UUID, and its build.json must be the
    pinned producer's (no git commit): the fold recipe copies the generator's commit into the image's record, and a
    builder build records none. ALLOW_CHECKOUT_RECORD (--allow-checkout-record, an explicit owner choice) takes such a
    family anyway; the cache bytes are still the spec's, the image record then names that commit and revision."""
    family, store, config = Path(family), Path(store), Path(config)
    spec = json.loads((config/'config.json').read_text())
    key = config_key(config)
    build = json.loads((family/'build.json').read_text()) if (family/'build.json').is_file() else {}
    if 'development' in build:
        raise Refused('a development family (never shippable) is never kept in the family store')
    checkout = build.get('git_commit') is not None or build.get('git_dirty') is not None
    if checkout and allow_checkout_record:
        print('family_store: --allow-checkout-record: build.json names git commit %s, revision %s; the image record '
              'will name them (a builder build records none)' % (build.get('git_commit'), build.get('revision')),
              file=sys.stderr)
    elif checkout:
        raise Refused('build.json names git commit %s: built from a checkout, not the pinned builder archive; a '
                      'builder build records none, so the image record would differ' % build.get('git_commit'))
    if build.get('build') != spec['build']:
        raise Refused('build.json is for build %s, the spec for %s' % (build.get('build'), spec['build']))
    names = family_names(family)
    files = {name: dict(sha256=sha256(family/name), size=(family/name).stat().st_size) for name in names}
    check_family(files, spec, family)
    store.mkdir(parents=True, exist_ok=True)
    partial = store/('.partial-' + key)
    if partial.exists():
        shutil.rmtree(partial)
    partial.mkdir()
    for name in names:
        clone(family/name, partial/name)
    write_entry(partial, files, key, origin='seed-checkout' if checkout else 'seed',
                **({'git_commit': build.get('git_commit'), 'revision': build.get('revision')} if checkout else {}))
    check_entry(partial, spec, key)
    target = store/key
    if target.exists():
        shutil.rmtree(target)
    os.rename(partial, target)
    return key


def clone(source, target):
    """An APFS clone where the file system has them (free, and later writes never reach SOURCE); else a copy."""
    import subprocess
    if subprocess.run(['cp', '-c', str(source), str(target)], capture_output=True).returncode:
        shutil.copyfile(source, target)


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    try:
        if len(argv) == 2 and argv[0] == 'key':
            print(config_key(argv[1]))
        elif len(argv) in (4, 5) and argv[0] == 'seed' and argv[4:] in ([], ['--allow-checkout-record']):
            print('stored', seed(*argv[1:4], allow_checkout_record=argv[4:] == ['--allow-checkout-record']))
        else:
            sys.exit(__doc__)
    except (Refused, OSError, ValueError, KeyError) as error:
        sys.exit('family_store: ' + str(error))


if __name__ == '__main__':
    main()
