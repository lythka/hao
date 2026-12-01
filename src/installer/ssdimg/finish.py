"""The finish manifest: what the target does after ssdinstall wrote and verified an image, because the Mac that
built the image could not (an everyday macOS keeps System Integrity Protection and AMFI on).

One file, `FINISH.json`, at the top of an image bundle (streamfile.py), its sha256 in the bundle's IMAGE as
`sha256.FINISH.json`, so ssdinstall's checked() and `ssdimg bundle-check` cover it, and over NetBoot the handshake
code covers it through IMAGE. A bundle without it (a builder-VM image) needs no finish.

    {"format": "hao-finish1",
     "volume_group": GROUP_UUID, "system_volume": SYSTEM_VOLUME_UUID, "label": NAME,
     "steps": [{"kind": "firmlinks", "links": [["/Applications", "Applications"], ...]},
               {"kind": "flags", "entries": [["System/Library/...", ["restricted"]], ...]},
               {"kind": "snapshot"}]}

The steps are a closed set of kinds (KINDS), in KINDS order, each at most once; never commands. The bundle is not
signed, so it carries data, and the one runner in the target's Recovery maps each kind to its commands here
(commands()). A step that changes the System volume (firmlinks, flags) needs the snapshot step after it: the boot
root is a snapshot, and a change after it is not in what boots. golden-image.py records what it deferred (its
build.json "finish"); from_build() turns that record into this manifest. The startup disk is not a step:
ssdinstall --startup sets it after the finish.

Python 3.9+, standard library only: the target's Recovery runs it with the kit's or the Recovery's CPython.
"""
import hashlib
import json
import os
import re
from pathlib import Path, PurePosixPath

FORMAT = 'hao-finish1'
NAME = 'FINISH.json'
IMAGE_KEY = 'sha256.' + NAME

# kind -> (what the target's Recovery must allow, why the build Mac cannot do it). Order is the run order.
KINDS = {
    'firmlinks': (('root', 'sip-filesystem-off', 'amfi-relaxed'),
                  'APFS firmlinks are set with a private entitlement (fsctl APFSIOC_FIRMLINK_CTL, the fl tool signed '
                  'ad hoc), which AMFI refuses unless it is relaxed'),
    'flags': (('root', 'sip-filesystem-off'),
              'the restricted flag can be set only with SIP\'s filesystem protection off'),
    'snapshot': (('root',),
                 'the boot snapshot is taken after every change to the System volume, so after the steps above'),
}
SYSTEM_CHANGES = ('firmlinks', 'flags')
# chflags names a flags step may set (tools/hao/src/livepatch.py FLAG_BITS, the system ones and uchg/hidden)
FLAG_NAMES = ('restricted', 'schg', 'sunlnk', 'uchg', 'hidden')
UUID = re.compile(r'^[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}$')


class FinishError(ValueError):
    pass


def _require(ok, message):
    if not ok:
        raise FinishError(message)


def _relative(path, what):
    """A clean relative POSIX path (no leading /, no . or .. parts, no empty parts)."""
    _require(isinstance(path, str) and path and not path.startswith('/'), '%s: not a relative path: %r' % (what, path))
    parts = path.split('/')
    _require(all(p not in ('', '.', '..') for p in parts), '%s: not a clean path: %r' % (what, path))
    return path


def firmlink_line(source, target):
    """golden-pristine.sh's checks of one usr/share/firmlinks line: SOURCE absolute in System, TARGET relative to Data."""
    _require(isinstance(source, str) and source.startswith('/') and source != '/', 'firmlink source not absolute: %r'
             % source)
    _relative(source[1:], 'firmlink source')
    _relative(target, 'firmlink target')
    return [source, target]


def validate(manifest):
    """MANIFEST, checked; FinishError names the first problem."""
    _require(isinstance(manifest, dict), 'not an object')
    _require(manifest.get('format') == FORMAT, 'format is %r, not %s' % (manifest.get('format'), FORMAT))
    for key in ('volume_group', 'system_volume'):
        _require(isinstance(manifest.get(key), str) and UUID.match(manifest[key]), '%s is not an upper-case UUID' % key)
    _require(isinstance(manifest.get('label'), str) and manifest['label'], 'no label')
    steps = manifest.get('steps')
    _require(isinstance(steps, list) and steps, 'no steps')
    kinds = [s.get('kind') if isinstance(s, dict) else None for s in steps]
    unknown = [k for k in kinds if k not in KINDS]
    _require(not unknown, 'unknown step kind %r' % (unknown[:1] or [None])[0])
    _require(len(set(kinds)) == len(kinds), 'a kind appears twice')
    order = list(KINDS)
    _require(kinds == sorted(kinds, key=order.index), 'steps out of order: %s (order: %s)' % (kinds, order))
    if any(k in SYSTEM_CHANGES for k in kinds):
        _require(kinds[-1] == 'snapshot', 'a step changes the System volume but no snapshot step follows it')
    for step in steps:
        allowed = {'kind', 'links'} if step['kind'] == 'firmlinks' else {'kind', 'entries'} if step['kind'] == 'flags' \
            else {'kind'}
        _require(set(step) <= allowed, '%s: unknown keys %s' % (step['kind'], sorted(set(step) - allowed)))
        if step['kind'] == 'firmlinks':
            links = step.get('links')
            _require(isinstance(links, list) and links, 'firmlinks: no links')
            for row in links:
                _require(isinstance(row, list) and len(row) == 2, 'firmlinks: a link is not [source, target]')
                firmlink_line(*row)
        elif step['kind'] == 'flags':
            entries = step.get('entries')
            _require(isinstance(entries, list) and entries, 'flags: no entries')
            for row in entries:
                _require(isinstance(row, list) and len(row) == 2, 'flags: an entry is not [path, [names]]')
                _relative(row[0], 'flags path')
                _require(isinstance(row[1], list) and row[1] and set(row[1]) <= set(FLAG_NAMES),
                         'flags: %s: names must be from %s' % (row[0], ', '.join(FLAG_NAMES)))
    return manifest


def from_build(record):
    """The manifest for golden-image.py's build record (its build.json): None when the build deferred nothing."""
    deferred = record.get('finish')
    if not deferred:
        return None
    steps = []
    for kind in KINDS:
        if kind not in deferred['kinds']:
            continue
        if kind == 'firmlinks':
            steps.append(dict(kind=kind, links=[firmlink_line(*row) for row in deferred['firmlinks']]))
        elif kind == 'flags':
            steps.append(dict(kind=kind, entries=deferred['flags']))
        else:
            steps.append(dict(kind=kind))
    return validate(dict(format=FORMAT, volume_group=record['group_uuid'], system_volume=deferred['system_volume'],
                         label=deferred['label'], steps=steps))


def dumps(manifest):
    return (json.dumps(validate(manifest), indent=1, sort_keys=True) + '\n').encode()


def write(folder, manifest):
    """Write MANIFEST as FOLDER/FINISH.json; returns its sha256 (hex) for the bundle's IMAGE."""
    data = dumps(manifest)
    with open(os.path.join(folder, NAME), 'wb') as f:
        f.write(data)
    return hashlib.sha256(data).hexdigest()


def image_keys(folder):
    """The key=value lines of FOLDER/IMAGE."""
    with open(os.path.join(folder, 'IMAGE')) as f:
        return dict(line.rstrip('\n').split('=', 1) for line in f if '=' in line)


def load(folder):
    """The bundle's manifest, checked against IMAGE's sha256.FINISH.json; None when IMAGE names none (the bundle
    needs no finish). A FINISH.json that IMAGE does not name is refused: it would be run unchecked."""
    keys = image_keys(folder)
    path = os.path.join(folder, NAME)
    if IMAGE_KEY not in keys:
        _require(not os.path.exists(path), '%s is in the bundle but IMAGE does not name it' % NAME)
        return None
    with open(path, 'rb') as f:
        data = f.read()
    _require(hashlib.sha256(data).hexdigest() == keys[IMAGE_KEY], '%s: sha256 differs from IMAGE' % NAME)
    return validate(json.loads(data))


def snapshot_command(system):
    """The Intel bless that snapshots SYSTEM and makes the snapshot the boot root (golden-image.py snapshot_command
    for x86_64: a test keeps the two equal)."""
    return ('bless', '--folder', str(PurePosixPath(system, 'System/Library/CoreServices')), '--bootefi',
            '--create-snapshot')


def commands(manifest, system, fl):
    """[(kind, argv)] in run order, for the System volume mounted read-write at SYSTEM and the fl tool at FL. The
    runner mounts it (its volume UUID is manifest["system_volume"]), runs these as root, then unmounts."""
    validate(manifest)
    out = []
    for step in manifest['steps']:
        kind = step['kind']
        if kind == 'firmlinks':
            out += [(kind, (fl, 'set', str(system) + source, target)) for source, target in step['links']]
        elif kind == 'flags':
            out += [(kind, ('chflags', '-h', ','.join(names), str(PurePosixPath(system, path))))
                    for path, names in step['entries']]
        elif kind == 'snapshot':
            out.append((kind, snapshot_command(system)))
    return out


def needs(manifest):
    """What the target's Recovery must allow for MANIFEST (sorted names)."""
    return sorted({n for s in validate(manifest)['steps'] for n in KINDS[s['kind']][0]})


def main(argv=None):
    import argparse
    parser = argparse.ArgumentParser(description='Show or check the finish manifest of an image bundle.')
    parser.add_argument('bundle')
    parser.add_argument('--system', default='/SYSTEM', help='where the runner mounts the System volume (for display)')
    parser.add_argument('--fl', default='fl')
    a = parser.parse_args(argv)
    try:
        manifest = load(a.bundle)
    except (FinishError, OSError, ValueError) as e:
        raise SystemExit('finish: %s: %s' % (Path(a.bundle).name, e))
    if manifest is None:
        print('no finish: the image is complete as written')
        return 0
    print('finish for %s (group %s), needs %s' % (manifest['label'], manifest['volume_group'], ', '.join(needs(manifest))))
    for kind, argv in commands(manifest, a.system, a.fl):
        print('%-9s %s' % (kind, ' '.join(argv)))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
