"""Remove only RestrictEvents' `media` process block from the image's OpenCore config.

OCLP (efi_builder/misc.py, setting disable_mediaanalysisd) writes NVRAM 4D1FDA02-...:revblock=media for Ivy Bridge
and other 3802-compiler GPUs, and RestrictEvents then returns EPERM for every spawn of mediaanalysisd. Photos'
Live Text asks mediaanalysisd (com.apple.mediaanalysisd.analysis) for the text, so it never answers. This edit
keeps every other revblock token, RestrictEvents itself and revpatch, and filters a revblock= boot argument (it
takes precedence over NVRAM). `media` alone becomes `none`; RestrictEvents' default when revblock is absent is
`auto`, which blocks nothing on this model, but an explicit value leaves no doubt. revblock stays in NVRAM/Delete
(OCLP's base config lists it), so OpenCore replaces a stale firmware `media` at the next boot. Refuses unless the
image's System carries the Live Text runtime the daemon needs on the HD 4000: on disk, or folded into the rebuilt
shared cache by golden-gate-shared-cache, whose record then lists both libraries with the bytes it checked. The
startup library that loads the runtime is whichever the set installs: libhelloblur (OCLP's Metal wrapper,
golden-gate-hello) or libHaoMetalShim (Metal27, golden-gate-metal27)."""
import copy
import hashlib
import json
from pathlib import Path
import plistlib
import re
import sys

VENDOR = '4D1FDA02-38C7-4A6A-9CC6-4BCCA8B30102'
APPLE = '7C436110-AB2A-4BBB-A880-FE41995C9F82'
RUNTIME = 'usr/lib/hao-live-text'
# The library that loads the runtime in every Metal client: OCLP's wrapper weakly loads libhelloblur
# (golden-gate-hello), Metal27 re-exports libHaoMetalShim (golden-gate-metal27).
STARTUPS = ('usr/lib/libhelloblur.dylib', 'usr/lib/libHaoMetalShim.dylib')
UMBRELLA = 'LiveText.dylib'
FOLD_RECORD = 'System/Library/CoreServices/golden-gate-shared-cache.json'


def text(value):
    if isinstance(value, bytes):
        value = value.decode('ascii')
    if not isinstance(value, str) or '\0' in value.rstrip('\0'):
        raise ValueError('expected a text NVRAM value')
    return value.rstrip('\0')


def without_media(value):
    tokens = text(value).split(',')
    # RestrictEvents matches substrings: an unknown token containing "media" would still block the daemon.
    if any('media' in item and item != 'media' for item in tokens):
        raise ValueError('ambiguous media substring in revblock: %r' % text(value))
    result = ','.join(item for item in tokens if item and item != 'media') or 'none'
    return result.encode('ascii') if isinstance(value, bytes) else result


def edit(config):
    result = copy.deepcopy(config)
    nvram = result.setdefault('NVRAM', {})
    vendor = nvram.setdefault('Add', {}).setdefault(VENDOR, {})
    vendor['revblock'] = without_media(vendor.get('revblock', 'auto'))
    delete = nvram.setdefault('Delete', {}).setdefault(VENDOR, [])
    if 'revblock' not in delete:
        delete.append('revblock')
    apple = nvram['Add'].get(APPLE, {})
    if 'boot-args' in apple:
        value = apple['boot-args']
        raw = text(value)
        matches = list(re.finditer(r'(?<!\S)revblock=(\S+)', raw))
        if len(matches) > 1:
            raise ValueError('more than one revblock boot argument')
        if matches:
            m = matches[0]
            raw = raw[:m.start(1)] + without_media(m.group(1)) + raw[m.end(1):]
            apple['boot-args'] = raw.encode('ascii') if isinstance(value, bytes) else raw
    return result


def installed_runtime(system):
    """The runtime's install root, if SYSTEM carries an intact Live Text runtime attached to a startup library
    (STARTUPS: either one, on disk or folded, whichever the set installs)."""
    system = Path(system).resolve()
    if system == Path('/'):
        raise ValueError('expected the mounted image System volume, not /')
    manifest = system/RUNTIME/'build.json'
    if not manifest.is_file():
        raise ValueError('MISSING: /%s (golden-gate-live-text-shared must be in the set)' % RUNTIME)
    record = json.loads(manifest.read_text())
    umbrella = '/' + RUNTIME + '/' + UMBRELLA
    if (record.get('unit') != 'src/metal/live-text' or record.get('compiler_mode') != 'shared'
            or record.get('install_root') != '/' + RUNTIME or record.get('load_paths') != [umbrella]):
        raise ValueError('/%s is not a shared-compiler Live Text runtime' % RUNTIME)
    names = ' or '.join('/' + p for p in STARTUPS)
    on_disk = [p for p in STARTUPS if (system/p).is_file()]
    if not (system/umbrella.lstrip('/')).is_file():
        folded = fold_providers(system)
        in_fold = [p for p in STARTUPS if p in folded]
        if on_disk and not in_fold:
            raise ValueError('only /%s is on disk; %s is missing' % (on_disk[0], umbrella))
        if folded.get(umbrella.lstrip('/')) != record['files'][UMBRELLA]:
            raise ValueError('%s is neither on disk nor folded with its manifest bytes' % umbrella)
        if not in_fold:
            raise ValueError('no startup library (%s) is on disk or folded' % names)
        return record['install_root']
    if not on_disk:
        raise ValueError('only %s is on disk; no startup library (%s) is' % (umbrella, names))
    if hashlib.sha256((system/umbrella.lstrip('/')).read_bytes()).hexdigest() != record['files'][UMBRELLA]:
        raise ValueError('%s differs from its manifest' % umbrella)
    for p in on_disk:
        if umbrella.encode() + b'\0' not in (system/p).read_bytes():
            raise ValueError('/%s does not load %s' % (p, umbrella))
    return record['install_root']


def fold_providers(system):
    """{root: sha256} golden-gate-shared-cache folded into the cache and removed (it checked those bytes on disk
    first); empty when the image has no fold."""
    path = system/FOLD_RECORD
    providers = json.loads(path.read_text()).get('providers') if path.is_file() else None
    return providers if isinstance(providers, dict) else {}


def apply(path, system):
    runtime = installed_runtime(system)
    path = Path(path)
    changed = edit(plistlib.loads(path.read_bytes()))
    path.write_bytes(plistlib.dumps(changed, sort_keys=False))
    print(json.dumps({'runtime': runtime, 'revblock': text(changed['NVRAM']['Add'][VENDOR]['revblock']),
                      'effective': 'next OpenCore boot'}))


if __name__ == '__main__':
    apply(*sys.argv[1:])
