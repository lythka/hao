"""Give a user's own OpenCore its boot arguments and NVRAM Delete keys back after hao-opencore.

  merge_back.py CONFIG YOURS

CONFIG is the ESP's config.plist after hao-opencore, YOURS the user's configuration as build-efi (base user) found it.
boot-args: every argument of theirs, in their order, then each of CONFIG's whose name they do not set (hao's; a value
of theirs for the same name wins), then -crypt_force_avx unless set: hao-opencore's arguments do not carry it, and
CryptexFixup does nothing on a CPU with AVX2 without it (a CPU without AVX2 never reads it). NVRAM Delete: theirs and CONFIG's, each once. The protected sections (ACPI, Booter,
DeviceProperties, PlatformInfo, UEFI, Kernel Block/Emulate/Force: tools/hao/data/opencore-merge.json) must still be
byte for byte theirs, or nothing is written and it exits 1.
"""
import json
import plistlib
import sys
from pathlib import Path

GUID = '7C436110-AB2A-4BBB-A880-FE41995C9F82'
AVX2_ARG = '-crypt_force_avx'   # tools/hao/data/opencore-merge.json boot_args_avx2 (a test checks they agree)
PROTECTED = ('ACPI', 'Booter', 'DeviceProperties', 'PlatformInfo', 'UEFI', 'Kernel.Block', 'Kernel.Emulate',
             'Kernel.Force')


def _get(d, dotted):
    for k in dotted.split('.'):
        if not isinstance(d, dict) or k not in d:
            return None
        d = d[k]
    return d


def boot_args(theirs, ours):
    """THEIRS then each of OURS whose name (the part before "=") THEIRS does not set."""
    names = {a.split('=', 1)[0] for a in theirs.split()}
    return ' '.join(theirs.split() + [a for a in ours.split() if a.split('=', 1)[0] not in names])


def merge_back(config, yours):
    """CONFIG with YOURS' boot-args and NVRAM Delete keys back; ValueError when a protected section is not theirs."""
    changed = [k for k in PROTECTED if plistlib.dumps({'v': _get(config, k) or {}}) !=
               plistlib.dumps({'v': _get(yours, k) or {}})]
    if changed:
        raise ValueError('your OpenCore\'s %s changed: refused' % ', '.join(changed))
    add = config.setdefault('NVRAM', {}).setdefault('Add', {}).setdefault(GUID, {})
    theirs = str(_get(yours, 'NVRAM.Add.' + GUID + '.boot-args') or '')
    add['boot-args'] = boot_args(theirs, ' '.join([str(add.get('boot-args', '')), AVX2_ARG]))
    delete = config['NVRAM'].setdefault('Delete', {}).setdefault(GUID, [])
    for key in (_get(yours, 'NVRAM.Delete.' + GUID) or []):
        if key not in delete:
            delete.append(key)
    return config


def main(argv):
    config_path, yours_path = Path(argv[1]), Path(argv[2])
    config = plistlib.loads(config_path.read_bytes())
    yours = plistlib.loads(yours_path.read_bytes())
    try:
        merged = merge_back(config, yours)
    except ValueError as x:
        print('opencore-user: %s' % x, file=sys.stderr)
        return 1
    config_path.write_bytes(plistlib.dumps(merged))
    print('opencore-user: boot-args %s' % json.dumps(merged['NVRAM']['Add'][GUID]['boot-args']))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
